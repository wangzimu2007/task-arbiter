//go:build windows

package apibase

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// readBackDACL 读回文件的 DACL：返回每条 ACE 的 SID 字符串与"是否已切断继承"。
//
// 为什么不用 icacls 文本：测试要的是可断言的 SID 集合，直接读安全描述符比解析
// 本地化输出（中文系统上"BUILTIN\\Administrators"可能显示成别的）稳。
func readBackDACL(t *testing.T, path string) (sids []string, protected bool) {
	t.Helper()

	sd, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		t.Fatalf("读回 %s 的安全描述符失败：%v", path, err)
	}

	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("读取安全描述符控制位失败：%v", err)
	}
	protected = control&windows.SE_DACL_PROTECTED != 0

	dacl, defaulted, err := sd.DACL()
	if err != nil {
		t.Fatalf("读取 DACL 失败：%v", err)
	}
	if defaulted {
		t.Fatalf("DACL 是默认 NULL DACL（等于对所有人放开）：%s", path)
	}
	if dacl == nil {
		t.Fatalf("DACL 为空：%s", path)
	}

	for i := uint16(0); i < dacl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			t.Fatalf("读取第 %d 条 ACE 失败：%v", i, err)
		}
		// ACCESS_ALLOWED_ACE 的 SidStart 就是紧随其后的 SID 的第一个字段；
		// x/sys/windows 没导出 ACE→SID 的方法，这里按结构体内存布局取（与 go-winio 同法）。
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		sids = append(sids, sid.String())
	}
	return sids, protected
}

// wantSecretSIDs 返回按 hardenSecretFile 的规则推出的期望 SID 集合（T60）。
//
// 期望值全部来自"运行身份 + Windows 内置 SID"，函数里没有任何写死的用户名：
// 这正是本任务要保证的性质（换机器/换用户后测试照常通过）。
// 3 条 ACE：SYSTEM / Administrators / 当前进程用户（与前面重复则去重）；
// T60 起**不含 BUILTIN\Users**（数据目录秘密文件对普通用户不可读）。
func wantSecretSIDs(t *testing.T) map[string]bool {
	t.Helper()

	userSID, err := currentProcessUserSIDForTest()
	if err != nil {
		t.Fatalf("取当前进程用户 SID 失败：%v", err)
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatalf("生成 SYSTEM SID 失败：%v", err)
	}
	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatalf("生成 Administrators SID 失败：%v", err)
	}
	return map[string]bool{
		userSID.String():   true,
		systemSID.String(): true,
		adminSID.String():  true,
	}
}

// wantSharedSIDs 返回机器级共享副本（ProgramData 下）的期望 SID 集合：
// SYSTEM / Administrators / BUILTIN\Users（共享副本必须对交互用户可读）。
func wantSharedSIDs(t *testing.T) map[string]bool {
	t.Helper()
	system, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	admin, _ := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	users, _ := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	return map[string]bool{system.String(): true, admin.String(): true, users.String(): true}
}

// currentProcessUserSIDForTest 返回当前进程运行身份 SID。
//
// T50 起 ACL 加固实现搬到 internal/secretfile（apibase 只留薄封装），包内不再有
// currentProcessUserSID；测试需要「期望 SID 集合」时用这个测试专用小工具，
// 语义与原实现一致（不是登录用户，服务以 SYSTEM 运行时就是 S-1-5-18）。
func currentProcessUserSIDForTest() (*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if tu == nil || tu.User.Sid == nil {
		return nil, errors.New("当前进程用户 SID 为空")
	}
	return tu.User.Sid, nil
}

// mustCurrentUserSID 返回当前进程用户 SID 字符串。
func mustCurrentUserSID(t *testing.T) string {
	t.Helper()
	userSID, err := currentProcessUserSIDForTest()
	if err != nil {
		t.Fatalf("取当前进程用户 SID 失败：%v", err)
	}
	return userSID.String()
}

// assertHardenedACL 断言 ACL 形如「无继承 + 恰好 want 里那几条 ACE」。
//
// 当前进程以 LocalSystem 运行时，"当前用户"和 SYSTEM 是同一个 SID 会被去重，
// 所以按 want 集合的实际大小断言（不写死 3 或 4）。
func assertHardenedACL(t *testing.T, path string, want map[string]bool) {
	t.Helper()

	got, protected := readBackDACL(t, path)
	if !protected {
		t.Fatalf("DACL 应带 SE_DACL_PROTECTED（切断继承），实际没有：%v", got)
	}
	if len(got) != len(want) {
		t.Fatalf("ACE 数量不符：期望 %d 条（%v），实际 %d 条（%v）", len(want), want, len(got), got)
	}
	for _, sid := range got {
		if !want[sid] {
			t.Fatalf("出现了不该有的 ACE：%s（期望集合 %v，实际 %v）", sid, want, got)
		}
	}
}

// wantSecretACL 是数据目录秘密文件的期望集合（T60：不含 BUILTIN\Users；
// 以 LocalSystem 运行时当前用户与 SYSTEM 去重成 2 条）。
func wantSecretACL(t *testing.T) map[string]bool {
	t.Helper()
	return wantSecretSIDs(t)
}

// TestHardenSecretFile：普通文件经 hardenSecretFile 后应无继承、且恰好是
// SYSTEM / Administrators / 当前用户（去重后 2 或 3 条），**不能有 BUILTIN\Users**。
func TestHardenSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), lanTokenFileName)
	if err := os.WriteFile(path, []byte("deadbeef\n"), 0o600); err != nil {
		t.Fatalf("建测试文件失败：%v", err)
	}

	if err := hardenSecretFile(path); err != nil {
		t.Fatalf("收紧 ACL 失败：%v", err)
	}
	assertHardenedACL(t, path, wantSecretACL(t))

	// 文件内容不该被 ACL 操作改动。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("收紧 ACL 后文件应仍可读（当前用户有 R）：%v", err)
	}
	if strings.TrimSpace(string(raw)) != "deadbeef" {
		t.Fatalf("文件内容被改动：%q", string(raw))
	}
}

// TestHardenSecretFileMissingFile：文件不存在时返回 error，不 panic，也不创建文件。
func TestHardenSecretFileMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-exist-token.txt")
	if err := hardenSecretFile(path); err == nil {
		t.Fatalf("文件不存在时应返回 error：%s", path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("收紧失败不该顺手创建文件：%v", err)
	}
}

// TestLANTokenCreationHardensACL：LANToken() 首次生成令牌后，落盘文件应自动收紧。
func TestLANTokenCreationHardensACL(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	tok := s.LANToken()
	if !isLANToken(tok) {
		t.Fatalf("令牌应是 64 个 hex 字符：%q", tok)
	}

	path := filepath.Join(s.DataDir, lanTokenFileName)
	assertHardenedACL(t, path, wantSecretACL(t))

	// 令牌功能不变：文件内容仍是同一份令牌，可读。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("令牌文件应仍可读：%v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != tok {
		t.Fatalf("文件内容应等于令牌：%q != %q", got, tok)
	}
}

// TestLANTokenLoadHardensACL：已有令牌文件（升级前手工设过 ACL 的老文件）在加载后也应被收紧，
// 且令牌内容沿用、不重新生成。
func TestLANTokenLoadHardensACL(t *testing.T) {
	dir := t.TempDir()
	// 先按"老文件"落一份合法令牌：继承自临时目录的 ACL，不是收紧后的状态。
	oldToken := strings.Repeat("ab", lanTokenBytes)
	path := filepath.Join(dir, lanTokenFileName)
	if err := os.WriteFile(path, []byte(oldToken+"\n"), 0o600); err != nil {
		t.Fatalf("预置旧令牌文件失败：%v", err)
	}

	// 只给 DataDir：dataDir() 会用它，不碰数据库。
	s := &Server{DataDir: dir}
	if got := s.LANToken(); got != oldToken {
		t.Fatalf("应沿用已落盘令牌而不是重新生成：%q != %q", got, oldToken)
	}
	assertHardenedACL(t, path, wantSecretACL(t))
}

// TestHardenSharedFileAndDir：ProgramData 机器级共享副本的 ACL 规则 =
// 无继承 + SYSTEM/Administrators + 当前登录用户（不给 BUILTIN\Users）。
func TestHardenSharedFileAndDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "arbiter")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	file := filepath.Join(dir, lanTokenFileName)
	if err := os.WriteFile(file, []byte("deadbeef\n"), 0o600); err != nil {
		t.Fatalf("建测试文件失败：%v", err)
	}

	if err := hardenSharedFile(file); err != nil {
		t.Fatalf("收紧共享文件 ACL 失败：%v", err)
	}
	assertHardenedACL(t, file, wantSharedSIDs(t))

	t.Cleanup(func() { relaxTestDirACL(t, dir) }) // 否则 t.TempDir 删不掉收紧后的文件
	if err := hardenSharedDir(dir); err != nil {
		t.Fatalf("收紧共享目录 ACL 失败：%v", err)
	}
	assertHardenedACL(t, dir, wantSharedSIDs(t))

	// 收紧后当前用户仍应能读（登录用户 R + 目录 RX；证明没把交互用户锁在外面）
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("收紧后应仍能读共享副本：%v", err)
	}
	if strings.TrimSpace(string(raw)) != "deadbeef" {
		t.Fatalf("文件内容被改动：%q", string(raw))
	}
}

// TestPublishProgramDataACL：公布文件落到 ProgramData 时，目录与文件都应自动收紧。
func TestPublishProgramDataACL(t *testing.T) {
	useProgramData(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())

	path, err := PublishServiceAddr("http://127.0.0.1:8787", 1)
	if err != nil {
		t.Fatalf("公布失败：%v", err)
	}
	if path != ProgramDataServiceAddrPath() {
		t.Fatalf("应写到 ProgramData：%q", path)
	}
	assertHardenedACL(t, path, wantSharedSIDs(t))
	assertHardenedACL(t, filepath.Dir(path), wantSharedSIDs(t))
}

// TestLANTokenMetaHardenedACL（T52）：令牌轮换元数据（含过期时间）同样按秘密文件
// 收紧 —— 它不含令牌值，但过期时间是主机安全信息，不该给普通交互用户读。
//
// 「非提权读不到」的口径：DACL 里**不存在 BUILTIN\Users** 的 ACE（assertHardenedACL
// 断言的是精确 SID 集合，多一条 Users 就会红）；当前进程用户只保留 R。
func TestLANTokenMetaHardenedACL(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	s.LANToken() // 首次生成会同时写元数据

	metaPath := filepath.Join(s.DataDir, lanTokenMetaFileName)
	assertHardenedACL(t, metaPath, wantSecretACL(t))

	// 轮换（带 TTL）后元数据被重写：ACL 必须仍然是收紧状态
	if _, _, err := s.RotateLANTokenWithTTL(time.Hour); err != nil {
		t.Fatalf("带 TTL 轮换失败：%v", err)
	}
	assertHardenedACL(t, metaPath, wantSecretACL(t))

	// 元数据内容只有时间，不含令牌值（防止哪天把令牌顺手写进去）
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("读令牌元数据失败：%v", err)
	}
	if strings.Contains(string(raw), s.LANToken()) {
		t.Fatalf("令牌元数据不得包含令牌值：%s", raw)
	}
	if !strings.Contains(string(raw), "expiresAt") {
		t.Fatalf("元数据应带 expiresAt：%s", raw)
	}
}

// TestLANTokenSharedCopyACL：LANToken 写到 ProgramData 的令牌副本同样 3 条 ACE。
func TestLANTokenSharedCopyACL(t *testing.T) {
	useProgramData(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	s := newAccessServer(t, core.Settings{})
	tok := s.LANToken()
	if !isLANToken(tok) {
		t.Fatalf("令牌不合法：%q", tok)
	}

	shared := ProgramDataLANTokenPath()
	if shared == "" {
		t.Skip("PROGRAMDATA 未设置，跳过共享副本 ACL 用例")
	}
	raw, err := os.ReadFile(shared)
	if err != nil {
		t.Fatalf("共享令牌副本应存在 %s：%v", shared, err)
	}
	if got := strings.TrimSpace(string(raw)); got != tok {
		t.Fatalf("共享副本内容应等于令牌：%q != %q", got, tok)
	}
	assertHardenedACL(t, shared, wantSharedSIDs(t))
	assertHardenedACL(t, filepath.Dir(shared), wantSharedSIDs(t))
}
