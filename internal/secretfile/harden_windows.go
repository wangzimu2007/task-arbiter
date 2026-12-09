//go:build windows

// Package secretfile 统一「秘密文件 / 共享副本」的 Windows DACL 收紧规则。
//
// 背景：数据目录里的局域网令牌、强制终止密码哈希、通知渠道密钥，以及 T50 的备份
// 加密机器密钥（data\backup-key.bin），都要求「断继承 + 只给受信主体权限」。
// 这段逻辑原来在 internal/apibase（hardenSecretFile / hardenSharedFile /
// hardenSharedDir）；T50 备份加密也要用同一套规则，于是抽到这里，apibase 保留同名
// 薄封装，行为不变。
//
// 规则（全部按**运行身份 + Windows 内置 SID** 动态派生，不写死用户名/机器名）：
//
//  1. 数据目录里的秘密/凭据文件（lan-token.txt、force-kill-auth.json、
//     notify-channels.json、backup-key.bin 等）—— T60 起无继承、**不给
//     BUILTIN\Users**，3 条 ACE（当前进程用户与 SYSTEM 重复时去重）：
//
//     SYSTEM(F)                —— 服务以 LocalSystem 运行时自己读写
//     BUILTIN\Administrators(F) —— 管理员可修复/轮换
//     当前进程用户(R)          —— 以普通用户跑 serve/桌面本地库时自己读
//
//     T60 前这里有第四条第 BUILTIN\Users(R)：交互用户能读数据目录里的令牌。T60
//     收紧读权限后普通用户不再能读 data 下的任何秘密文件；需要令牌的交互程序/脚本
//     改读 %PROGRAMDATA%\arbiter\lan-token.txt 那份机器级只读副本（见下）。
//
//  2. %PROGRAMDATA%\arbiter 下的机器级共享副本 —— 3 条 ACE、无继承：
//     service-addr.json / lan-token.txt：SYSTEM(F) + Administrators(F) + 登录用户(R)
//     目录：                            SYSTEM(F) + Administrators(F) + 登录用户(RX)
//     登录用户从当前控制台会话动态解析（WTSQueryUserToken），不再给 BUILTIN\Users；
//     没有交互会话时退回当前进程用户（服务是 LocalSystem 时即 SYSTEM，去重）。
//
// 失败只返回 error，由调用方决定记日志还是失败（ACL 失败不该把功能本身弄坏）。
package secretfile

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/windows"
)

// fileAllAccess 是 winnt.h 里 FILE_ALL_ACCESS 的访问掩码。
//
// 不直接写 windows.FILE_ALL_ACCESS：x/sys/windows 只导出了 FILE_GENERIC_READ/
// FILE_GENERIC_WRITE 这类细分常量，没有导出 FILE_ALL_ACCESS，写出来会编译失败。
// 这里按 winnt.h 的定义就地算：
//
//	FILE_ALL_ACCESS = STANDARD_RIGHTS_REQUIRED | SYNCHRONIZE | 0x1FF
//
// 都是 Windows 公开常量，不引入新依赖、不写死任何账号。
const fileAllAccess = windows.ACCESS_MASK(windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF)

// dirReadExec 是 Users 对目录的权限：读 + 执行（= 进入/遍历/列出子项）。
//
// 只给 FILE_GENERIC_READ 的话，目录能列出但进不去（缺 FILE_TRAVERSE = FILE_EXECUTE），
// 用户读 ProgramData\arbiter\lan-token.txt 会得到"拒绝访问"而不是文件内容。
const dirReadExec = windows.ACCESS_MASK(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE)

// aclGrant 描述一条要授予的 ACE：给哪个 SID、什么权限。
type aclGrant struct {
	sid  *windows.SID
	typ  windows.TRUSTEE_TYPE
	mask windows.ACCESS_MASK
}

// HardenSecretFile 把数据目录里的秘密/凭据文件 ACL 收紧为「无继承 + 最多 3 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / 当前进程用户(R)。
//
// 为什么不给 BUILTIN\Users(R)（T60）：数据目录里的 lan-token.txt / force-kill-auth.json /
// notify-channels.json / backup-key.bin 等同密码，普通交互用户不应读到；模拟「服务以
// LocalSystem 运行」时这里就是 SYSTEM(F) + Administrators(F) 两条，正好和
// scripts\check-data-acl.ps1 的 T60 基线一致。交互程序需要令牌时读
// %PROGRAMDATA%\arbiter\lan-token.txt 那份（HardenSharedFile 保留 Users R）。
// 当前进程用户 ACE 只在非 SYSTEM 服务/用户模式 serve 时出现，属预期。
// 文件不存在、读当前用户 SID 失败等情况下返回 error，不做任何兜底授权。
func HardenSecretFile(path string) error {
	systemSID, adminSID, userSID, err := secretSIDs()
	if err != nil {
		return err
	}
	grants := []aclGrant{
		{systemSID, windows.TRUSTEE_IS_USER, fileAllAccess},
		{adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess},
	}
	// 服务以 LocalSystem 运行时 userSID == systemSID：再加一条 R ACE 会产生重复 SID
	// （T50 复审 N2：授权相同、无安全影响，但 ACL 断言/可读性变差）。
	if !sameSID(userSID, systemSID) && !sameSID(userSID, adminSID) {
		grants = append(grants, aclGrant{userSID, windows.TRUSTEE_IS_USER, windows.FILE_GENERIC_READ})
	}
	err = applyProtectedDACL(path, grants)
	// TrusteeValue 里存的是 SID 的裸指针（GC 看不见），显式保活到系统调用之后，
	// 避免编译器把 SID 变量的生命周期提前收掉。
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	runtime.KeepAlive(userSID)
	return err
}

// HardenSharedFile 把机器级共享文件收紧为「无继承 + 最多 3 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / 当前登录用户(R)。
func HardenSharedFile(path string) error {
	systemSID, adminSID, _, err := sharedSIDs()
	if err != nil {
		return err
	}
	grants := []aclGrant{
		{systemSID, windows.TRUSTEE_IS_USER, fileAllAccess},
		{adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess},
	}
	if reader := interactiveUserSID(); reader != nil && !reader.Equals(systemSID) && !reader.Equals(adminSID) {
		grants = append(grants, aclGrant{reader, windows.TRUSTEE_IS_USER, windows.FILE_GENERIC_READ})
		runtime.KeepAlive(reader)
	}
	err = applyProtectedDACL(path, grants)
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	return err
}

// HardenSharedDir 建目录（不存在时）并收紧为「无继承 + 最多 3 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / 当前登录用户(RX)。
//
// 目录必须先存在才能设 DACL；调用方一般先写文件再收紧目录（否则目录只读后
// 非管理员进程没法在里面建临时文件做原子写）。
func HardenSharedDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	systemSID, adminSID, _, err := sharedSIDs()
	if err != nil {
		return err
	}
	grants := []aclGrant{
		{systemSID, windows.TRUSTEE_IS_USER, fileAllAccess},
		{adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess},
	}
	if reader := interactiveUserSID(); reader != nil && !reader.Equals(systemSID) && !reader.Equals(adminSID) {
		grants = append(grants, aclGrant{reader, windows.TRUSTEE_IS_USER, dirReadExec})
		runtime.KeepAlive(reader)
	}
	err = applyProtectedDACL(dir, grants)
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	return err
}

// HardenSecretDir 把目录 ACL 收紧为「无继承 + 3 条可继承 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / 当前进程用户(F)，**不给 BUILTIN\Users**。
//
// 与 HardenSharedDir 的区别：
//   - 这是**秘密**目录（T50 备份临时明文目录 `data\.backup-tmp`）：目录里的文件是
//     明文库快照/导出 zip，不能让本机其它用户读到，所以没有 Users；
//   - ACE 带 SUB_CONTAINERS_AND_OBJECTS_INHERIT：目录里**新创建的文件**自动继承
//     这三条（否则子文件会得到空 DACL，连服务自己都读不了）；
//   - 当前进程用户给 F（不是 R）：临时文件要由本进程创建、读取、删除。
//
// 目录不存在时先创建；总是返回 (createErr, hardenErr) 合并后的 error。
func HardenSecretDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	systemSID, adminSID, userSID, err := secretSIDs()
	if err != nil {
		return err
	}
	entries := []windows.EXPLICIT_ACCESS{
		grantACEEntryWithInherit(systemSID, windows.TRUSTEE_IS_USER, fileAllAccess, inheritAll),
		grantACEEntryWithInherit(adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess, inheritAll),
	}
	// 服务以 LocalSystem 运行时 userSID == systemSID：重复 SID 会产生两条相同 ACE
	// （T50 复审 N2），按 SID 去重。
	if !sameSID(userSID, systemSID) && !sameSID(userSID, adminSID) {
		entries = append(entries, grantACEEntryWithInherit(userSID, windows.TRUSTEE_IS_USER, fileAllAccess, inheritAll))
	}
	err = applyProtectedEntries(dir, entries)
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	runtime.KeepAlive(userSID)
	return err
}

// secretSIDs 返回秘密文件需要的三个 SID（SYSTEM / Administrators / 当前进程用户）。
//
// T60 起**不再包含 BUILTIN\Users**：数据目录里的秘密文件对普通交互用户不可读；
// 需要令牌的交互程序走 ProgramData 的共享副本（HardenSharedFile，仍保留 Users R）。
func secretSIDs() (system, admins, current *windows.SID, err error) {
	system, admins, _, err = sharedSIDs()
	if err != nil {
		return nil, nil, nil, err
	}
	current, err = currentProcessUserSID()
	if err != nil {
		return nil, nil, nil, err
	}
	return system, admins, current, nil
}

// interactiveUserSID 返回当前控制台登录用户的 SID；服务是 LocalSystem，
// 不能直接拿进程用户，必须查活动会话。查不到时退回当前进程用户。
//
// 只在 Windows 上可用；不写死用户名/机器名。调用方需 runtime.KeepAlive。
func interactiveUserSID() *windows.SID {
	session := windows.WTSGetActiveConsoleSessionId()
	if session != 0xFFFFFFFF {
		var token windows.Token
		if err := windows.WTSQueryUserToken(session, &token); err == nil {
			defer token.Close()
			if u, err := token.GetTokenUser(); err == nil {
				if sid, err := u.User.Sid.Copy(); err == nil {
					return sid
				}
			}
		}
	}
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err == nil {
		defer token.Close()
		if u, err := token.GetTokenUser(); err == nil {
			if sid, err := u.User.Sid.Copy(); err == nil {
				return sid
			}
		}
	}
	return nil
}

// sharedSIDs 返回机器级共享副本需要的三个 Windows 内置 SID。
//
// WinLocalSystemSid / WinBuiltinAdministratorsSid / WinBuiltinUsersSid 是 Windows
// 内置 SID（S-1-5-18 / S-1-5-32-544 / S-1-5-32-545），属系统常量，不算"写死账号"。
func sharedSIDs() (system, admins, users *windows.SID, err error) {
	system, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("生成 SYSTEM SID 失败：%w", err)
	}
	admins, err = windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("生成 Administrators SID 失败：%w", err)
	}
	users, err = windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("生成 Users SID 失败：%w", err)
	}
	return system, admins, users, nil
}

// inheritAll 是「子容器与子对象都继承」标志：秘密目录里的新文件自动继承目录 ACL。
const inheritAll = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT

// applyProtectedDACL 用 grants 重建 DACL：同 SID 只留第一条（去重），并切断继承。
//
// PROTECTED_DACL_SECURITY_INFORMATION 切断继承：父目录里"Authenticated Users 可写"
// 之类的 ACE 不会顺着继承漏进这个秘密文件。
func applyProtectedDACL(path string, grants []aclGrant) error {
	seen := make(map[string]bool, len(grants))
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(grants))
	for _, g := range grants {
		if g.sid == nil {
			continue
		}
		key := g.sid.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, grantACEEntry(g.sid, g.typ, g.mask))
	}
	return applyProtectedEntries(path, entries)
}

// applyProtectedEntries 用已构造好的 EXPLICIT_ACCESS 列表重建 DACL 并切断继承。
//
// 单独拆出来是因为秘密目录需要「可继承」的 ACE，而文件 ACE 都是 NO_INHERITANCE，
// 两者授权语义不同但落盘方式一致（SetNamedSecurityInfo + PROTECTED_DACL）。
func applyProtectedEntries(path string, entries []windows.EXPLICIT_ACCESS) error {
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("构造 ACL 失败：%w", err)
	}
	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil,
	); err != nil {
		return fmt.Errorf("写入 ACL 失败：%w", err)
	}
	return nil
}

// grantACEEntry 构造一条"允许"型 ACE：不做继承，权限取 mask。
func grantACEEntry(sid *windows.SID, trusteeType windows.TRUSTEE_TYPE, mask windows.ACCESS_MASK) windows.EXPLICIT_ACCESS {
	return grantACEEntryWithInherit(sid, trusteeType, mask, windows.NO_INHERITANCE)
}

// grantACEEntryWithInherit 构造一条"允许"型 ACE：继承标志由调用方指定。
func grantACEEntryWithInherit(sid *windows.SID, trusteeType windows.TRUSTEE_TYPE, mask windows.ACCESS_MASK, inherit uint32) windows.EXPLICIT_ACCESS {
	return windows.EXPLICIT_ACCESS{
		AccessPermissions: mask,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inherit,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  trusteeType,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}
}

// currentProcessUserSID 返回当前进程运行身份的 SID（不是登录用户：服务以 LocalSystem 运行
// 时这里就是 S-1-5-18，桌面端以用户身份运行时就是该用户）。
func currentProcessUserSID() (*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("读取当前进程用户 SID 失败：%w", err)
	}
	if tu == nil || tu.User.Sid == nil {
		return nil, fmt.Errorf("当前进程用户 SID 为空")
	}
	return tu.User.Sid, nil
}

// sameSID 判断两个 SID 是否相同（含 nil 安全）。
func sameSID(a, b *windows.SID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equals(b)
}
