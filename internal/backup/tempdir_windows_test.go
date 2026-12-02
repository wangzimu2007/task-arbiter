//go:build windows

package backup

// T50 复审 P0 修复的 Windows 专项断言：
//   - 明文临时目录（<数据目录>\.backup-tmp）必须是秘密目录：断继承、无 BUILTIN\Users；
//   - 目录里新建的临时文件继承这套 ACL（否则明文库快照/导出 zip 会被本机任意用户读走）。

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// expectedTempDirSIDs 返回秘密临时目录的期望 SID 集合：
// SYSTEM / Administrators / 当前进程用户（SYSTEM 运行时去重为 2 条）。
func expectedTempDirSIDs(t *testing.T) map[string]bool {
	t.Helper()
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		t.Fatalf("取当前进程用户 SID 失败：%v", err)
	}
	want := map[string]bool{tu.User.Sid.String(): true}
	if sid, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid); err == nil && sid != nil {
		want[sid.String()] = true
	}
	if sid, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); err == nil && sid != nil {
		want[sid.String()] = true
	}
	return want
}

// assertNoUsers 断言 SID 列表里没有 BUILTIN\Users。
func assertNoUsers(t *testing.T, sids []string) {
	t.Helper()
	usersSID, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatalf("生成 Users SID 失败：%v", err)
	}
	for _, sid := range sids {
		if sid == usersSID.String() {
			t.Fatalf("ACL 不得授予 BUILTIN\\Users（明文临时文件会让本机用户读走整库）：%v", sids)
		}
	}
}

// TestSecretTempDirACL：明文临时目录的 ACL 无 Users、断继承，且新文件继承同一套 ACL。
func TestSecretTempDirACL(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("临时目录 ACL"))
	dir, err := m.tempDir()
	if err != nil {
		t.Fatalf("创建秘密临时目录失败：%v", err)
	}

	sids, protected := readBackDACL(t, dir)
	if !protected {
		t.Fatalf("秘密临时目录必须切断继承（SE_DACL_PROTECTED）：%v", sids)
	}
	assertNoUsers(t, sids)
	want := expectedTempDirSIDs(t)
	if len(sids) != len(want) {
		t.Fatalf("临时目录 ACE 数量不对：期望 %d（%v），实际 %d（%v）", len(want), want, len(sids), sids)
	}
	for _, sid := range sids {
		if !want[sid] {
			t.Fatalf("临时目录出现了不该有的 ACE：%s（期望 %v，实际 %v）", sid, want, sids)
		}
	}

	// 目录里新建的临时文件必须继承「无 Users」的 ACL（这是明文临时件的实际保护层）。
	f, err := os.CreateTemp(dir, ".acl-probe-*.db")
	if err != nil {
		t.Fatalf("在临时目录创建文件失败：%v", err)
	}
	name := f.Name()
	_ = f.Close()
	fileSIDs, _ := readBackDACL(t, name)
	assertNoUsers(t, fileSIDs)
	if len(fileSIDs) == 0 {
		t.Fatalf("临时文件的 DACL 为空（服务自己也会读不了）：%v", fileSIDs)
	}
	if err := os.Remove(name); err != nil {
		t.Fatalf("当前用户应能删除自己创建的临时文件：%v", err)
	}
}
