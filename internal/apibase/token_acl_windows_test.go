//go:build windows

package apibase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// wantHardenSIDs 返回按 hardenSecretFile 的规则推出的期望 SID 集合。
//
// 期望值全部来自"运行身份 + Windows 内置 SID"，函数里没有任何写死的用户名：
// 这正是本任务要保证的性质（换机器/换用户后测试照常通过）。
func wantHardenSIDs(t *testing.T) map[string]bool {
	t.Helper()

	userSID, err := currentProcessUserSID()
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

// assertHardenedACL 断言 ACL 形如「无继承 + 只有 SYSTEM/Administrators/当前用户 三条 ACE」。
func assertHardenedACL(t *testing.T, path string) {
	t.Helper()

	got, protected := readBackDACL(t, path)
	if !protected {
		t.Fatalf("DACL 应带 SE_DACL_PROTECTED（切断继承），实际没有：%v", got)
	}

	want := wantHardenSIDs(t)
	// 正常交互用户下期望就是 3 条；若进程本身以 LocalSystem 运行，"当前用户"与
	// SYSTEM 是同一个 SID，SetEntriesInAcl 会合并成一条，此时按去重后的条数断言。
	if len(want) == 3 && len(got) != 3 {
		t.Fatalf("ACE 数量应为 3 条（SYSTEM/Administrators/当前用户），实际 %d 条：%v", len(got), got)
	}
	if len(got) != len(want) {
		t.Fatalf("ACE 数量不符：期望 SID 集合 %v，实际 %v", want, got)
	}
	for _, sid := range got {
		if !want[sid] {
			t.Fatalf("出现了不该有的 ACE：%s（期望集合 %v，实际 %v）", sid, want, got)
		}
	}
}

// TestHardenSecretFile：普通文件经 hardenSecretFile 后应无继承、恰好三条 ACE。
func TestHardenSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), lanTokenFileName)
	if err := os.WriteFile(path, []byte("deadbeef\n"), 0o600); err != nil {
		t.Fatalf("建测试文件失败：%v", err)
	}

	if err := hardenSecretFile(path); err != nil {
		t.Fatalf("收紧 ACL 失败：%v", err)
	}
	assertHardenedACL(t, path)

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
	assertHardenedACL(t, path)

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
	assertHardenedACL(t, path)
}
