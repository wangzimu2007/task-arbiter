//go:build windows

package apibase

// T22 加固第七轮（复审 P1-B）：pin 路径**整条祖先链**可信性自检。
//
// 第六轮复审的确定性绕过：pin 路径的**祖先目录**可被同用户改写。攻击者把已收紧的
// `%LOCALAPPDATA%\Programs\arbiter` 改名、在原路径放 payload 启动进程、再把原目录改回来 ——
// 进程的镜像路径仍是 pin 路径，服务端哈希/属性校验全过（文件系统视角路径指向受信 exe），
// 但实际运行的是 payload。
//
// 因此「pin 目标文件本身不可写」不够，**从盘根到叶子的每一级都不可被非管理员改写**：
//   - 每一级 owner 必须是 SYSTEM / Administrators / TrustedInstaller；
//   - 每一级无 reparse point（junction/symlink 重定向）；
//   - 对目录级（含根）：不允许非受信主体持有 DELETE / WRITE_DAC / WRITE_OWNER /
//     FILE_DELETE_CHILD（这些能让攻击者改名/删除/重设 ACL 该目录或其中的 pin 路径）；
//   - 对叶子文件：不允许非受信主体持有内容/属性/ACL/DELETE 类写权限；
//   - 叶子文件 NumberOfLinks > 1（硬链接）→ 不可信（可指向别处 content）。
//
// 豁免 CREATOR OWNER( S-1-3-0 ) / OWNER RIGHTS( S-1-3-4 )：这两个占位主体只对
// 「创建者/所有者」生效，而各级 owner 已被要求可信；它们不赋予其他人本对象写权限。
//
// 结论：生产桌面端必须安装在 **Program Files**（祖先链全部受保护）；LOCALAPPDATA 安装
// 因 `%LOCALAPPDATA%` 对用户可写，会被这里判定 untrusted（fail-closed）。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// trustedPathTrusteeSIDs 是可以拥有写权限而不削弱防护的内置主体。
var trustedPathTrusteeSIDs = map[string]bool{
	"S-1-5-18":     true, // NT AUTHORITY\SYSTEM
	"S-1-5-32-544": true, // BUILTIN\Administrators
	// TrustedInstaller（Windows 资源保护服务）
	"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464": true,
}

// conditionalTrusteeSIDs 是 CREATOR OWNER / OWNER RIGHTS：只对创建者/所有者生效，
// 由「owner 必须受信」兜底，不在此重复判定。
var conditionalTrusteeSIDs = map[string]bool{
	"S-1-3-0": true,
	"S-1-3-4": true,
}

const (
	// leafWriteMask：文件级「能改写内容/属性/ACL/删除」的权限。
	leafWriteMask = uint32(windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
		windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | windows.DELETE |
		windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL)
	// dirRenameMask：目录级「能改名/删除/重设 ACL/删子项」的权限。
	dirRenameMask = uint32(windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.GENERIC_WRITE | windows.GENERIC_ALL | 0x40 /* FILE_DELETE_CHILD */)
)

// desktopFileWritable 判断 pin 路径（含所有祖先）是否可能被非管理员身份改写
// （true = 不可信）。第五轮起用于「目标可写」自检；第七轮扩展为整条祖先链。
func desktopFileWritable(path string) (bool, error) {
	return desktopPathUntrusted(path)
}

// desktopPathUntrusted 逐级校验 path 的祖先链与叶子文件；任一不可信返回 true。
func desktopPathUntrusted(path string) (bool, error) {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return false, err
	}
	levels := ancestorChain(abs)
	if len(levels) == 0 {
		return true, errors.New("无法解析 pin 路径祖先链")
	}
	for i, level := range levels {
		isLeaf := i == len(levels)-1
		attrs, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(level))
		if err != nil {
			return false, err
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return true, nil // 任一级是 junction/symlink → 路径可被重定向
		}
		untrusted, err := pathLevelUntrusted(level, isLeaf)
		if err != nil {
			return false, err
		}
		if untrusted {
			return true, nil
		}
	}
	// 叶子必须是普通文件且不是硬链接（硬链接可指向别处内容）。
	untrustedLink, err := hardLinkedOrNotFile(abs)
	if err != nil {
		return false, err
	}
	if untrustedLink {
		return true, nil
	}
	return false, nil
}

// ancestorChain 返回从盘根到叶子的路径链（每级绝对路径）。
//
// 例（盘符根 → Program Files → arbiter → 可执行文件）：
// 依次为：盘符根、Program Files、Program Files\arbiter、Program Files\arbiter\arbiter.exe
func ancestorChain(abs string) []string {
	abs = filepath.Clean(abs)
	volume := filepath.VolumeName(abs)
	if volume == "" {
		return nil
	}
	rest := strings.TrimPrefix(abs, volume)
	rest = strings.TrimLeft(rest, `\/`)
	parts := strings.Split(rest, `\`)
	out := make([]string, 0, len(parts)+1)
	cur := volume + `\`
	out = append(out, cur)
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if strings.HasSuffix(cur, `\`) {
			cur = cur + p
		} else {
			cur = cur + `\` + p
		}
		out = append(out, cur)
	}
	return out
}

// pathLevelUntrusted 校验单级路径的 owner 与 DACL。
func pathLevelUntrusted(path string, isLeaf bool) (bool, error) {
	// 1) owner 必须受信（Windows 上 owner 隐式拥有 WRITE_DAC）。
	ownerSD, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	ownerSID, _, err := ownerSD.Owner()
	if err != nil || ownerSID == nil {
		return false, errors.New("无法解析 owner")
	}
	if !trustedPathTrusteeSIDs[ownerSID.String()] {
		return true, nil
	}
	// 2) DACL：按「目录改名/删除」或「文件内容/属性」口径找非受信写 ACE。
	daclSD, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	dacl, _, err := daclSD.DACL()
	if err != nil {
		if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
			return true, nil // 没有 DACL = 完全放行
		}
		return false, err
	}
	if dacl == nil || dacl.AceCount == 0 {
		return true, nil
	}
	mask := dirRenameMask
	if isLeaf {
		mask = leafWriteMask
	}
	for i := 0; i < int(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil || ace == nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue // Deny 只会收紧
		}
		// INHERIT_ONLY_ACE 只作用于**将来创建的子对象**，不赋予本对象任何权限；
		// 例：盘符根目录上 Authenticated Users (OI)(CI)(IO)(M)，不参与「本目录能否被改名」判定。
		// 子对象各自的 DACL 由本函数逐级单独校验（Program Files 等系统目录均断继承）。
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		if uint32(ace.Mask)&mask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) //nolint:gosec // GetAce 返回的 ACCESS_ALLOWED_ACE 内嵌变长 SID：&SidStart 即 SID 首地址（x/sys 公开用法）
		if sid == nil {
			continue
		}
		sidStr := sid.String()
		if trustedPathTrusteeSIDs[sidStr] || conditionalTrusteeSIDs[sidStr] {
			continue
		}
		return true, nil
	}
	return false, nil
}

// hardLinkedOrNotFile 判定叶子是否不是普通文件或存在硬链接（NumberOfLinks>1）。
func hardLinkedOrNotFile(path string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // 受控路径：path 来自 pin 文件的 pin.Path（pin 在 PROGRAMDATA/LOCALAPPDATA，提权部署写入），本函数正是为校验该路径 ACL/硬链接而打开它，非 HTTP 请求输入
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	if st.IsDir() {
		return true, nil
	}
	var bh windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &bh); err != nil {
		return false, err
	}
	return bh.NumberOfLinks > 1, nil
}

// desktopFileIdentity 返回用于「读取期间文件是否被替换/改写」的同句柄身份串：
// fileID（卷+索引）+ size+mtime 的 100ns 计数 + ChangeTime + NumberOfLinks。
//
// T22 第七轮 P3：哈希读前后各取一次，不一致则判定读取期间文件在变（重试一次后 fail-closed）。
func desktopFileIdentity(f *os.File) (string, error) {
	var bh windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &bh); err != nil {
		return "", err
	}
	var basic struct {
		CreationTime   int64
		LastAccessTime int64
		LastWriteTime  int64
		ChangeTime     int64
		FileAttributes uint32
		_              [4]byte
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil { //nolint:gosec // FILE_BASIC_INFO 出参：basic 为栈上定长结构（40 字节含保留位），Sizeof 与 API 布局一致
		return "", err
	}
	size := int64(bh.FileSizeHigh)<<32 | int64(bh.FileSizeLow)
	return fmt.Sprintf("%d:%d:%d|%d|%d|%d|%d", bh.VolumeSerialNumber,
		bh.FileIndexHigh, bh.FileIndexLow, size,
		bh.LastWriteTime.Nanoseconds(), basic.ChangeTime, bh.NumberOfLinks), nil
}
