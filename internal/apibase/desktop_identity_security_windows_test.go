//go:build windows

package apibase

// T22 加固第五轮（复审 P1-1）回归：身份校验**不依赖可伪造的文件属性**。
//
// 复审实测：Windows 的 SetFileInformationByHandle(FileBasicInfo) **可以写 ChangeTime**，
// 所以「原地改写 + 恢复 size/mtime/fileID/ChangeTime」能骗过任何属性缓存。第五轮取消
// 哈希缓存：每次身份校验都在同一句柄上重新读完内容算 SHA-256。
//
// 本文件用真实文件 + 真实 Windows API（SetFileInformationByHandle 恢复属性）覆盖：
//  1. 原地改写 + 恢复 mtime/ChangeTime → 403（image_hash_mismatch）；
//  2. 同尺寸替换 + 恢复 mtime/ChangeTime → 403；
//  3. 每次校验都重新打开文件读内容（注入 OpenFile 计数器）；
//  4. 真实 ACL 自检：普通用户目录文件可写 → true；系统文件（owner TrustedInstaller、
//     Users 只读）→ false。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tFileBasicInfo 对应 FILE_BASIC_INFO（四个 FILETIME 是 100ns 计数）。
type tFileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              [4]byte
}

// readFileBasicInfo 读文件的完整基本属性（含 ChangeTime）。
func readFileBasicInfo(t *testing.T, path string) tFileBasicInfo {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("打开文件失败：%v", err)
	}
	defer f.Close()
	var bi tFileBasicInfo
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&bi)), uint32(unsafe.Sizeof(bi))); err != nil {
		t.Fatalf("读 FILE_BASIC_INFO 失败：%v", err)
	}
	return bi
}

// writeFileBasicInfo 写回完整基本属性（攻击者用 SetFileInformationByHandle 伪造 ChangeTime）。
func writeFileBasicInfo(t *testing.T, path string, bi tFileBasicInfo) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("打开文件失败：%v", err)
	}
	defer f.Close()
	if err := windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&bi)), uint32(unsafe.Sizeof(bi))); err != nil {
		t.Fatalf("写 FILE_BASIC_INFO 失败：%v", err)
	}
}

// identityReqForTest 构造带桌面标记、固定回环来源的身份校验请求。
func identityReqForTest() *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(HeaderClient, ClientDesktop)
	return req
}

// mustHashMismatch 断言身份被拒且原因是「内容哈希不匹配」。
func mustHashMismatch(t *testing.T, s *Server, when string) {
	t.Helper()
	ok, reason := s.VerifyDesktopIdentity(identityReqForTest())
	if ok {
		t.Fatalf("%s：身份必须 fail-closed（属性伪造不应造成缓存命中）", when)
	}
	if reason != "image_hash_mismatch" {
		t.Fatalf("%s：失败原因应为 image_hash_mismatch，实际 %s", when, reason)
	}
}

// TestDesktopIdentityInPlaceRewriteRestoredBasicInfo：原地改写（同 fileID）+ 恢复
// mtime/ChangeTime 后，每次重新哈希 → 403。
func TestDesktopIdentityInPlaceRewriteRestoredBasicInfo(t *testing.T) {
	const size = 2048
	exe, hash := writeTestExe(t, "arbiter.exe", strings.Repeat("A", size))
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)
	s := identityTestServer(t, pinPath, exe, 4242)
	if ok, reason := s.VerifyDesktopIdentity(identityReqForTest()); !ok {
		t.Fatalf("初始身份应通过：%s", reason)
	}
	orig := readFileBasicInfo(t, exe)

	// 原地改写（同尺寸），然后把完整 FILE_BASIC_INFO（含 ChangeTime）恢复原值。
	f, err := os.OpenFile(exe, os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatalf("打开 exe 失败：%v", err)
	}
	if _, err := f.Write([]byte(strings.Repeat("B", size))); err != nil {
		_ = f.Close()
		t.Fatalf("原地写入失败：%v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("关闭 exe 失败：%v", err)
	}
	writeFileBasicInfo(t, exe, orig)
	if got := readFileBasicInfo(t, exe); got != orig {
		t.Fatalf("测试前置条件：属性应完全恢复（orig=%+v got=%+v）", orig, got)
	}
	mustHashMismatch(t, s, "原地改写 + 恢复 mtime/ChangeTime 后")
}

// TestDesktopIdentitySameSizeReplacementRestoredBasicInfo：同尺寸替换（新 fileID）+
// 恢复 mtime/ChangeTime 后 → 403。
func TestDesktopIdentitySameSizeReplacementRestoredBasicInfo(t *testing.T) {
	const size = 4096
	exe, hash := writeTestExe(t, "arbiter.exe", strings.Repeat("A", size))
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)
	s := identityTestServer(t, pinPath, exe, 4242)
	if ok, reason := s.VerifyDesktopIdentity(identityReqForTest()); !ok {
		t.Fatalf("初始身份应通过：%s", reason)
	}
	orig := readFileBasicInfo(t, exe)

	payload := filepath.Join(filepath.Dir(exe), "payload.exe")
	if err := os.WriteFile(payload, []byte(strings.Repeat("B", size)), 0o755); err != nil {
		t.Fatalf("写 payload 失败：%v", err)
	}
	if err := os.Rename(payload, exe); err != nil {
		t.Fatalf("替换 exe 失败：%v", err)
	}
	writeFileBasicInfo(t, exe, orig) // 攻击者恢复 mtime/ChangeTime
	// 前置条件：size 与 mtime 都和原来一致（旧实现会误命中缓存）。
	if got := readFileBasicInfo(t, exe); got.LastWriteTime != orig.LastWriteTime || got.ChangeTime != orig.ChangeTime {
		t.Fatalf("测试前置条件：mtime/ChangeTime 应已恢复（orig=%+v got=%+v）", orig, got)
	}
	mustHashMismatch(t, s, "同尺寸替换 + 恢复 mtime/ChangeTime 后")
}

// TestDesktopIdentityRehashesEveryCheck：没有缓存 —— 每次校验都重新打开文件读内容。
func TestDesktopIdentityRehashesEveryCheck(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", strings.Repeat("A", 1024))
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)
	s := identityTestServer(t, pinPath, exe, 4242)
	opens := 0
	s.DesktopIdentity.OpenFile = func(path string) (*os.File, error) {
		opens++
		return os.Open(path)
	}
	if ok, reason := s.VerifyDesktopIdentity(identityReqForTest()); !ok {
		t.Fatalf("第一次校验应通过：%s", reason)
	}
	if ok, reason := s.VerifyDesktopIdentity(identityReqForTest()); !ok {
		t.Fatalf("第二次校验应通过：%s", reason)
	}
	if opens != 2 {
		t.Fatalf("每次校验都应重新打开并读文件算哈希（2 次校验应 open 2 次），实际 %d", opens)
	}
	// 内容变化 → 下一次校验必须失败（第三次仍会重新读盘）。
	if err := os.WriteFile(exe, []byte(strings.Repeat("C", 1024)), 0o755); err != nil {
		t.Fatalf("改写 exe 失败：%v", err)
	}
	mustHashMismatch(t, s, "内容变化后")
	if opens != 3 {
		t.Fatalf("内容变化后的校验也应重新读盘（应 open 3 次），实际 %d", opens)
	}
}

// TestDesktopFileWritableRealACL：真实 ACL 自检双向验证。
//
//   - 普通用户 temp 文件：owner 是用户本人，DACL 含用户写权限 → 可写（不可信）；
//   - Windows 系统文件（powershell.exe）：owner TrustedInstaller、Users 只读 → 不可写（可信）。
func TestDesktopFileWritableRealACL(t *testing.T) {
	// 1) 用户 temp 文件 → 可写。
	tmp, err := os.CreateTemp(t.TempDir(), "acl-*.exe")
	if err != nil {
		t.Fatalf("建临时文件失败：%v", err)
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		t.Fatalf("关闭临时文件失败：%v", err)
	}
	if writable, err := desktopFileWritable(tmpPath); err != nil || !writable {
		t.Fatalf("用户目录文件应判定可写：writable=%v err=%v", writable, err)
	}
	// 2) 不存在的路径 → 返回错误或判定不可信（调用方 fail-closed）。
	if writable, err := desktopFileWritable(filepath.Join(t.TempDir(), "missing.exe")); err == nil && !writable {
		t.Fatalf("不存在的文件必须 fail-closed（error 或 writable=true）")
	}
	// 3) Program Files 风格「祖先链全部受保护 + 叶子单链接」→ 可信。
	trustedExe := findTrustedProgramFilesExe(t)
	if trustedExe == "" {
		t.Skip("本机 Program Files 下找不到单硬链接可执行文件，跳过受信链检查")
	}
	if writable, err := desktopFileWritable(trustedExe); err != nil || writable {
		t.Fatalf("受信链文件应判定不可写：writable=%v err=%v path=%s", writable, err, trustedExe)
	}
}

// findTrustedProgramFilesExe 找一个 Program Files 下、祖先链受保护且**单硬链接**的可执行文件。
//
// 说明：System32 下文件普遍带 WinSxS 硬链接（NumberOfLinks>1），按第七轮规则会被判 untrusted；
// 真实安装的桌面端在 Program Files 下是单链接文件，用这里模拟生产安装位置。
func findTrustedProgramFilesExe(t *testing.T) string {
	t.Helper()
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(pf, `GitHub CLI\gh.exe`),
		filepath.Join(pf, `dotnet\dotnet.exe`),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err != nil {
			continue
		}
		bad, err := hardLinkedOrNotFile(c)
		if err != nil || bad {
			continue
		}
		return c
	}
	return ""
}

// TestDesktopPathUntrustedWritableAncestor（第七轮 P1-B）：叶子文件看起来正常，但**祖先目录**
// 可被当前用户改写 → 整条路径不可信（distrust），对应 reviewer 的「改名安装目录放 payload」绕过。
func TestDesktopPathUntrustedWritableAncestor(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "arbiter")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatalf("建子目录失败：%v", err)
	}
	target := filepath.Join(child, "arbiter.exe")
	if err := os.WriteFile(target, []byte("trusted-looking-binary"), 0o755); err != nil {
		t.Fatalf("写目标文件失败：%v", err)
	}
	untrusted, err := desktopFileWritable(target)
	if err != nil {
		t.Fatalf("祖先链判定返回错误：%v", err)
	}
	if !untrusted {
		t.Fatalf("祖先目录当前用户可写时，pin 路径必须判定不可信（阻止改名/替换安装目录）")
	}
}

// TestDesktopPathTrustedChainSystem32（第七轮 P1-B）：Program Files/System32 风格「祖先链全部
// 受保护」的路径 → 可信（可用于生产安装位置）。
func TestDesktopPathTrustedChainSystem32(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		t.Skip("没有 SystemRoot")
	}
	sysExe := filepath.Join(sysRoot, `System32\WindowsPowerShell\v1.0\powershell.exe`)
	if _, err := os.Stat(sysExe); err != nil {
		t.Skipf("找不到系统 powershell.exe：%v", err)
	}
	// System32 文件普遍带 WinSxS 硬链接（NumberOfLinks>1）→ 整条路径按硬链接规则 untrusted；
	// 但**每一级的目录/文件 ACL** 都应判定受信 —— 这条覆盖「Program Files 风格不可写链」。
	levels := ancestorChain(sysExe)
	for i, lvl := range levels {
		untrusted, err := pathLevelUntrusted(lvl, i == len(levels)-1)
		if err != nil {
			t.Fatalf("系统路径级别判定错误（%s）：%v", lvl, err)
		}
		if untrusted {
			t.Fatalf("System32 祖先链每一级都应判定可信：%s", lvl)
		}
	}
}

// TestDesktopHardLinkRejected（第七轮 P1-B）：叶子文件存在硬链接（NumberOfLinks>1）→ 不可信。
func TestDesktopHardLinkRejected(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "a.exe")
	if err := os.WriteFile(orig, []byte("hardlink-content"), 0o755); err != nil {
		t.Fatalf("写文件失败：%v", err)
	}
	link := filepath.Join(dir, "b.exe")
	if err := os.Link(orig, link); err != nil {
		t.Skipf("本机/卷不支持硬链接，跳过：%v", err)
	}
	bad, err := hardLinkedOrNotFile(link)
	if err != nil {
		t.Fatalf("硬链接判定错误：%v", err)
	}
	if !bad {
		t.Fatalf("NumberOfLinks>1 的叶子文件必须判定不可信")
	}
	single := filepath.Join(dir, "c.exe")
	if err := os.WriteFile(single, []byte("single-link"), 0o755); err != nil {
		t.Fatalf("写单链接文件失败：%v", err)
	}
	if bad, err := hardLinkedOrNotFile(single); err != nil || bad {
		t.Fatalf("普通单链接文件不应被误判：bad=%v err=%v", bad, err)
	}
	// 原文件在建立硬链接后 NumberOfLinks=2，同样不可信（任一入口都可被改写）。
	if bad, err := hardLinkedOrNotFile(orig); err != nil || !bad {
		t.Fatalf("建立硬链接后的原文件也应判定不可信：bad=%v err=%v", bad, err)
	}
}
