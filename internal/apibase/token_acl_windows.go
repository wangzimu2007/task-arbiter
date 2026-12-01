//go:build windows

package apibase

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/windows"
)

// 令牌文件是"等同密码"的秘密：内容一旦被同机其它非管理员账号读到，局域网入口就形同虚设。
// 这里在令牌落盘（或读到已有令牌）之后把 DACL 收紧成固定三条、且切断继承：
//
//	SYSTEM(F)                    —— 服务以 LocalSystem 运行时自己读写
//	BUILTIN\Administrators(F)    —— 管理员可修复/轮换
//	当前进程用户(R)               —— 跑服务/桌面端的那个账号能读，不能改
//
// 全部按**运行身份动态派生**，不写死用户名/机器名：换机器、换服务账号、换登录用户都自洽。
// 失败只返回 error，由调用方记日志——ACL 收紧失败不该让令牌功能（本运行内仍可用）跟着坏。

// fileAllAccess 是 winnt.h 里 FILE_ALL_ACCESS 的访问掩码。
//
// 不直接写 windows.FILE_ALL_ACCESS：x/sys/windows v0.49.0 只导出了
// FILE_GENERIC_READ/FILE_GENERIC_WRITE 这类细分常量，没有导出 FILE_ALL_ACCESS，
// 写出来会编译失败。这里按 winnt.h 的定义就地算：
//
//	FILE_ALL_ACCESS = STANDARD_RIGHTS_REQUIRED | SYNCHRONIZE | 0x1FF
//
// 都是 Windows 公开常量，不引入新依赖、不写死任何账号。
const fileAllAccess = windows.ACCESS_MASK(windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF)

// hardenSecretFile 把文件 ACL 收紧为「无继承 + 3 条 ACE」：
// SYSTEM(F) / BUILTIN\Administrators(F) / 当前进程用户(R)。
// 文件不存在、读当前用户 SID 失败等情况下返回 error，不做任何兜底授权（宁可收紧失败也不放宽）。
func hardenSecretFile(path string) error {
	userSID, err := currentProcessUserSID()
	if err != nil {
		return err
	}
	// WinLocalSystemSid / WinBuiltinAdministratorsSid 是 Windows 内置 SID（S-1-5-18 / S-1-5-32-544），
	// 属于系统常量，不算"写死账号"。
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return fmt.Errorf("生成 SYSTEM SID 失败：%w", err)
	}
	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return fmt.Errorf("生成 Administrators SID 失败：%w", err)
	}

	entries := []windows.EXPLICIT_ACCESS{
		grantACEEntry(systemSID, windows.TRUSTEE_IS_USER, fileAllAccess),
		grantACEEntry(adminSID, windows.TRUSTEE_IS_GROUP, fileAllAccess),
		grantACEEntry(userSID, windows.TRUSTEE_IS_USER, windows.FILE_GENERIC_READ),
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("构造 ACL 失败：%w", err)
	}
	// TrusteeValue 里存的是 SID 的裸指针（GC 看不见），显式保活到系统调用之后，
	// 避免编译器把 SID 变量的生命周期提前收掉。
	runtime.KeepAlive(systemSID)
	runtime.KeepAlive(adminSID)
	runtime.KeepAlive(userSID)

	// PROTECTED_DACL_SECURITY_INFORMATION 切断继承：父目录里"Authenticated Users 可写"之类
	// 的 ACE 不会顺着继承漏进这个秘密文件。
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
