package backup

// T67：备份机器密钥（backup-key.bin）静态加密的专项测试。
//
// 验收点：
//   - 新生成的密钥文件是 DPAPI/本机加密封装文本，原始字节里找不到明文密钥；
//   - 旧明文（恰好 32 字节裸密钥）可读、并就地迁移为封装值，幂等且不改变密钥本身；
//   - 迁移后加密快照仍可恢复（迁移不能把「钥匙」换掉）；
//   - 长度不对的文件仍按 ErrMachineKeyInvalid 处理，且不会自动重建。

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

// TestMachineKeySealedOnDisk：新生成的机器密钥必须是封装文本，且解封后是 32 字节。
func TestMachineKeySealedOnDisk(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("T67 密钥封装"))
	if _, err := m.Snapshot(); err != nil {
		t.Fatalf("加密快照失败：%v", err)
	}
	path := m.MachineKeyPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读机器密钥文件失败：%v", err)
	}
	if !secretfile.IsSealed(string(raw)) {
		t.Fatalf("backup-key.bin 必须是 arbier-secret 封装文本：%q", raw)
	}
	key, err := readMachineKeyFile(path)
	if err != nil {
		t.Fatalf("解封机器密钥失败：%v", err)
	}
	if len(key) != MachineKeyLen {
		t.Fatalf("机器密钥解封后长度应为 %d：%d", MachineKeyLen, len(key))
	}
	if bytes.Contains(raw, key) {
		t.Fatalf("密钥文件原始字节里出现了明文密钥")
	}
	// 对外接口（CLI/恢复路径）读到的也是同一个逻辑密钥。
	loaded, err := LoadMachineKey(m.dataDir())
	if err != nil || !bytes.Equal(loaded, key) {
		t.Fatalf("LoadMachineKey 与 readMachineKeyFile 结果不一致：%v", err)
	}
}

// TestMachineKeyLegacyPlaintextMigrated：旧 32 字节裸密钥可读并就地迁移（幂等）。
func TestMachineKeyLegacyPlaintextMigrated(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("T67 旧明文迁移"))
	path := m.MachineKeyPath()
	legacyKey := make([]byte, MachineKeyLen)
	for i := range legacyKey {
		legacyKey[i] = byte(0x30 + i) // 确定性夹具
	}
	if err := os.WriteFile(path, legacyKey, 0o600); err != nil {
		t.Fatalf("写入旧明文密钥失败：%v", err)
	}

	// 第一次读：拿到原密钥，同时触发迁移。
	got, err := readMachineKeyFile(path)
	if err != nil {
		t.Fatalf("读旧明文密钥失败：%v", err)
	}
	if !bytes.Equal(got, legacyKey) {
		t.Fatalf("旧明文密钥读出不一致")
	}
	raw1, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !secretfile.IsSealed(string(raw1)) {
		t.Fatalf("旧明文密钥应已就地迁移为封装文本：%q", raw1)
	}
	if bytes.Contains(raw1, legacyKey) {
		t.Fatalf("迁移后的文件里仍含明文密钥")
	}

	// 第二次读：同一把逻辑密钥，且文件字节不变（幂等，不重复封装）。
	got2, err := readMachineKeyFile(path)
	if err != nil {
		t.Fatalf("迁移后二次读取失败：%v", err)
	}
	if !bytes.Equal(got2, legacyKey) {
		t.Fatalf("迁移改变了机器密钥（旧加密备份会全部作废）")
	}
	raw2, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("二次读取不应重复迁移/改写文件")
	}
}

// TestMachineKeyLegacyWhitespaceBytes：裸密钥首尾是空白字节时也不能被 TrimSpace 改坏。
//
// 32 字节随机密钥以空格/换行/tab 开头或结尾的概率约 3%，如果实现里用 TrimSpace 判断
// 旧格式，会把这些密钥悄悄改坏（旧加密备份永久解不开）。这里用确定性夹具钉死。
func TestMachineKeyLegacyWhitespaceBytes(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("T67 空白字节密钥"))
	path := m.MachineKeyPath()
	key := make([]byte, MachineKeyLen)
	copy(key, []byte{' ', '\n', '\t', '\r'})
	for i := 4; i < MachineKeyLen; i++ {
		key[i] = byte(i * 7)
	}
	key[MachineKeyLen-1] = ' ' // 末尾空格
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatalf("写入密钥失败：%v", err)
	}
	got, err := readMachineKeyFile(path)
	if err != nil {
		t.Fatalf("读取首尾空白字节的旧密钥失败：%v", err)
	}
	if !bytes.Equal(got, key) {
		t.Fatalf("旧密钥被改坏了（首尾空白字节不能被 trim）：got=%v want=%v", got, key)
	}
}

// TestMachineKeyLegacyMigrationKeepsBackupsDecryptable：迁移前后旧加密备份仍可恢复。
func TestMachineKeyLegacyMigrationKeepsBackupsDecryptable(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("T67 迁移兼容"))
	// 先用「已有明文密钥」的形态：写入裸密钥，然后快照（machineKey(true) 会读到并迁移）。
	legacyKey := make([]byte, MachineKeyLen)
	for i := range legacyKey {
		legacyKey[i] = byte(0xA5 ^ i)
	}
	if err := os.WriteFile(m.MachineKeyPath(), legacyKey, 0o600); err != nil {
		t.Fatalf("写入旧明文密钥失败：%v", err)
	}
	info, err := m.Snapshot()
	if err != nil {
		t.Fatalf("用旧密钥加密快照失败：%v", err)
	}
	if !info.Encrypted {
		t.Fatalf("默认应加密")
	}
	// 迁移动作已发生：文件变成封装文本，但逻辑密钥必须与旧的一致。
	raw, _ := os.ReadFile(m.MachineKeyPath())
	if !secretfile.IsSealed(string(raw)) {
		t.Fatalf("快照后密钥文件应已封装")
	}
	after, err := LoadMachineKey(m.dataDir())
	if err != nil || !bytes.Equal(after, legacyKey) {
		t.Fatalf("迁移后逻辑密钥变了：err=%v", err)
	}
	// 恢复：必须能用迁移后的密钥解开迁移前用同一密钥加密的快照。
	if _, err := m.Restore(info.Name); err != nil {
		t.Fatalf("迁移后恢复加密备份失败：%v", err)
	}
}

// TestMachineKeyInvalidLengthStillFailsCleanly：非 32 字节/非封装文本仍明确报错，不重建。
func TestMachineKeyInvalidLengthStillFailsCleanly(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("T67 坏密钥"))
	path := m.MachineKeyPath()
	bad := []byte("not-a-key-not-a-key")
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := readMachineKeyFile(path)
	if !errors.Is(err, ErrMachineKeyInvalid) {
		t.Fatalf("长度不对应返回 ErrMachineKeyInvalid：%v", err)
	}
	// 不自动重建、错误文本不含文件内容。
	raw, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(raw, bad) {
		t.Fatalf("坏密钥文件不应被改写：%v", readErr)
	}
	if bytes.Contains([]byte(err.Error()), bad) {
		t.Fatalf("错误文本不应回显文件内容：%v", err)
	}
}
