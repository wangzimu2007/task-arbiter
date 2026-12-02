//go:build windows

package backup

// T50 密钥文件权限专项测试（Windows）。
//
// 验收基线来自 T60：数据目录里的秘密文件（含 backup-key.bin）必须是
// 「断继承 + SYSTEM(F) / Administrators(F) / 当前进程用户(R)」，
// **不含 BUILTIN\Users**（普通交互用户读不到密钥，否则加密备份形同虚设）。
// 这里直接读回 DACL 的 SID 集合断言，不依赖 icacls 的本地化文本。

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
	"golang.org/x/sys/windows"
)

// firstBytes 返回不超过 n 字节的前缀（只用于失败信息，不含完整秘密）。
func firstBytes(b []byte, n int) []byte {
	if len(b) < n {
		return b
	}
	return b[:n]
}

// readBackDACL 读回文件的 DACL：返回每条 ACE 的 SID 字符串与是否切断继承。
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
	if defaulted || dacl == nil {
		t.Fatalf("DACL 异常（defaulted=%v dacl=%v）：%s", defaulted, dacl, path)
	}
	for i := uint16(0); i < dacl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			t.Fatalf("读取第 %d 条 ACE 失败：%v", i, err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		sids = append(sids, sid.String())
	}
	return sids, protected
}

// TestMachineKeyFileACL：备份机器密钥创建后 ACL 符合 T60 秘密文件基线，Users 不可读。
func TestMachineKeyFileACL(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("密钥权限"))
	if _, err := m.Snapshot(); err != nil {
		t.Fatalf("加密快照失败：%v", err)
	}
	keyPath := m.MachineKeyPath()
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("机器密钥文件未生成：%v", err)
	}
	// T67：落盘是 DPAPI 机器作用域封装文本（长度 != 32B），解封后才是 32B 密钥。
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("读机器密钥文件失败：%v", err)
	}
	if !secretfile.IsSealed(strings.TrimSpace(string(raw))) {
		t.Fatalf("机器密钥必须以 DPAPI 封装落盘（前 48 字节：%q）", firstBytes(raw, 48))
	}
	key, err := readMachineKeyFile(keyPath)
	if err != nil {
		t.Fatalf("解封机器密钥失败：%v", err)
	}
	if len(key) != MachineKeyLen {
		t.Fatalf("机器密钥解封后长度应为 %d：%d", MachineKeyLen, len(key))
	}
	// 原始文件字节里不能出现明文密钥（含 hex/base64 形式）。
	for _, leak := range []string{string(key), hex.EncodeToString(key)} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("机器密钥文件里出现了明文密钥材料（文件大小 %d 字节）", fi.Size())
		}
	}

	sids, protected := readBackDACL(t, keyPath)
	if !protected {
		t.Fatalf("机器密钥文件 ACL 必须切断继承（SE_DACL_PROTECTED）：%v", sids)
	}

	// 期望集合：SYSTEM / Administrators / 当前进程用户（SYSTEM 运行时去重为 2 条）。
	userSID, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || userSID == nil || userSID.User.Sid == nil {
		t.Fatalf("取当前进程用户 SID 失败：%v", err)
	}
	want := map[string]bool{userSID.User.Sid.String(): true}
	systemSID, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if systemSID != nil {
		want[systemSID.String()] = true
	}
	adminSID, _ := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if adminSID != nil {
		want[adminSID.String()] = true
	}
	if len(sids) != len(want) {
		t.Fatalf("机器密钥 ACE 数量不对：期望 %d（%v），实际 %d（%v）", len(want), want, len(sids), sids)
	}
	for _, sid := range sids {
		if !want[sid] {
			t.Fatalf("机器密钥出现了不该有的 ACE：%s（期望 %v，实际 %v）", sid, want, sids)
		}
	}

	// T60 硬要求：BUILTIN\Users 不得出现在密钥文件 DACL 里（普通用户不可读）。
	usersSID, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatalf("生成 Users SID 失败：%v", err)
	}
	for _, sid := range sids {
		if sid == usersSID.String() {
			t.Fatalf("机器密钥 ACL 不得授予 BUILTIN\\Users：%v", sids)
		}
	}

	// 重复快照不应改写/轮换密钥（旧加密备份必须还能解）。
	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Snapshot(); err != nil {
		t.Fatalf("第二次加密快照失败：%v", err)
	}
	after, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("重复备份不应轮换机器密钥")
	}

	// 密钥不在备份目录里（不会被当备份拷走）。
	if strings.HasPrefix(filepath.Clean(keyPath), filepath.Clean(m.BackupDir())) {
		t.Fatalf("机器密钥不应放在备份目录：%s", keyPath)
	}
}
