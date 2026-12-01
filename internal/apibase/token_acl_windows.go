//go:build windows

package apibase

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/windows"
)

// 秘密文件/共享目录的 ACL 规则：全部按**运行身份 + Windows 内置 SID** 动态派生，
// 不写死用户名/机器名（换机器、换服务账号、换登录用户都自洽）。
//
// 1) 数据目录里的令牌 <数据目录>\lan-token.txt —— 4 条 ACE、无继承：
//
//	SYSTEM(F)                    —— 服务以 LocalSystem 运行时自己读写
//	BUILTIN\Administrators(F)    —— 管理员可修复/轮换
//	BUILTIN\Users(R)             —— 机器上任何交互用户都能读（严格模式下桌面端/脚本要用）
//	当前进程用户(R)              —— 跑服务/桌面端的那个账号；与前面重复时去重
//
// 2) %PROGRAMDATA%\arbiter 下的机器级共享副本 —— 3 条 ACE、无继承：
//
//	service-addr.json / lan-token.txt：SYSTEM(F) + Administrators(F) + Users(R)
//	目录：                            SYSTEM(F) + Administrators(F) + Users(RX)
//	                                  （Users 要能进入/列出目录，缺 traverse 会"文件存在但读不到"）
//
// 失败只返回 error，由调用方记日志——ACL 收紧失败不该让令牌功能（本运行内仍可用）跟着坏。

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

// hardenSecretFile 把文件 ACL 收紧为「无继承 + 4 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / BUILTIN\Users(R) / 当前进程用户(R)。
//
// 为什么加 Users(R)：服务以 LocalSystem 运行时「当前进程用户」就是 SYSTEM，
// 升级前只有 SYSTEM/Administrators/当前用户三条 —— 交互用户读不到令牌，
// 严格模式和桌面端服务模式全废。加一条 Users(R) 让机器上任何登录用户都能读
// （令牌本来就发给局域网客户端，本机用户读到不扩大攻击面；写权限仍然没有）。
// 文件不存在、读当前用户 SID 失败等情况下返回 error，不做任何兜底授权。
func hardenSecretFile(path string) error {
	systemSID, adminSID, usersSID, userSID, err := secretSIDs()
	if err != nil {
		return err
	}
	grants := []aclGrant{
		{systemSID, windows.TRUSTEE_IS_USER, fileAllAccess},
		{adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess},
		{usersSID, windows.TRUSTEE_IS_GROUP, windows.FILE_GENERIC_READ},
		{userSID, windows.TRUSTEE_IS_USER, windows.FILE_GENERIC_READ},
	}
	err = applyProtectedDACL(path, grants)
	// TrusteeValue 里存的是 SID 的裸指针（GC 看不见），显式保活到系统调用之后，
	// 避免编译器把 SID 变量的生命周期提前收掉。
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	runtime.KeepAlive(usersSID)
	runtime.KeepAlive(userSID)
	return err
}

// hardenSharedFile 把机器级共享文件收紧为「无继承 + 3 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / BUILTIN\Users(R)。
func hardenSharedFile(path string) error {
	systemSID, adminSID, usersSID, err := sharedSIDs()
	if err != nil {
		return err
	}
	grants := []aclGrant{
		{systemSID, windows.TRUSTEE_IS_USER, fileAllAccess},
		{adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess},
		{usersSID, windows.TRUSTEE_IS_GROUP, windows.FILE_GENERIC_READ},
	}
	err = applyProtectedDACL(path, grants)
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	runtime.KeepAlive(usersSID)
	return err
}

// hardenSharedDir 建目录（不存在时）并收紧为「无继承 + 3 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / BUILTIN\Users(RX)。
//
// 目录必须先存在才能设 DACL；调用方一般先写文件再收紧目录（否则目录只读后
// 非管理员进程没法在里面建临时文件做原子写）。
func hardenSharedDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	systemSID, adminSID, usersSID, err := sharedSIDs()
	if err != nil {
		return err
	}
	grants := []aclGrant{
		{systemSID, windows.TRUSTEE_IS_USER, fileAllAccess},
		{adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess},
		{usersSID, windows.TRUSTEE_IS_GROUP, dirReadExec},
	}
	err = applyProtectedDACL(dir, grants)
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	runtime.KeepAlive(usersSID)
	return err
}

// secretSIDs 返回秘密文件需要的四个 SID（SYSTEM / Administrators / Users / 当前进程用户）。
func secretSIDs() (system, admins, users, current *windows.SID, err error) {
	system, admins, users, err = sharedSIDs()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	current, err = currentProcessUserSID()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return system, admins, users, current, nil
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
	return windows.EXPLICIT_ACCESS{
		AccessPermissions: mask,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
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
