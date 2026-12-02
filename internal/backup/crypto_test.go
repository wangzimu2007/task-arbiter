package backup

// T50 备份加密专项测试。
//
// 覆盖验收要求：
//   - 默认加密（机器密钥）的快照/导出可恢复；关闭加密时仍是明文；
//   - 明文旧备份兼容恢复（不需要迁移）；
//   - 错误密钥/错误口令/密钥丢失给出明确错误，且不产生半成品、不动主库；
//   - GCM 篡改检测（密文/文件头/截断/尾部垃圾）；
//   - 大文件（多分块 + 恰好整块边界）与并发备份；
//   - 口令加密可跨机恢复（A 机导出、B 机用口令恢复）；
//   - 密钥内容不出现在错误文本与返回信息里。

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// stateWithDefaultEncryption 返回「没设置过 backupEncrypted」的状态（= 默认加密）。
func stateWithDefaultEncryption(title string) *core.State {
	st := stateWithTask(title)
	st.Settings.BackupEncrypted = nil
	return st
}

// boolPtr 返回 bool 指针（设置三态字段用）。
func boolPtr(v bool) *bool { return &v }

// machineKeyForTest 读取机器密钥的**逻辑 32 字节**。
//
// T67 起 backup-key.bin 落盘是 `arbiter-secret:v1:dpapim:...` 封装文本（长度不等于
// 密钥长度），所以测试里不能再用 os.ReadFile + 当密钥材料用；统一走 readMachineKeyFile。
func machineKeyForTest(t *testing.T, m *Manager) []byte {
	t.Helper()
	key, err := readMachineKeyFile(m.MachineKeyPath())
	if err != nil {
		t.Fatalf("读取机器密钥失败：%v", err)
	}
	if len(key) != MachineKeyLen {
		t.Fatalf("机器密钥长度应为 %d：%d", MachineKeyLen, len(key))
	}
	return key
}

// randomBytes 生成 n 字节随机内容（测试夹具）。
func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("生成随机测试数据失败：%v", err)
	}
	return b
}

// encryptDecryptRoundTrip 用指定密钥材料完成一次「文件加密 → 解密」并比对内容。
func encryptDecryptRoundTrip(t *testing.T, size int, mode KeyMode, material []byte, decryptMachine, decryptPass []byte) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	if size > 0 {
		if err := os.WriteFile(src, randomBytes(t, size), 0o600); err != nil {
			t.Fatalf("写明文测试文件失败：%v", err)
		}
	} else if err := os.WriteFile(src, nil, 0o600); err != nil {
		t.Fatalf("写空文件失败：%v", err)
	}
	header, err := EncryptFile(dst, src, mode, material)
	if err != nil {
		t.Fatalf("加密失败（size=%d mode=%s）：%v", size, mode, err)
	}
	if header.Version != cryptVersion || header.KeyMode != mode || header.ChunkSize != cryptChunkSize {
		t.Fatalf("返回的文件头不对：%+v", header)
	}
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("读加密文件失败：%v", err)
	}
	if len(raw) < cryptHeaderLen || string(raw[:4]) != cryptMagic {
		t.Fatalf("加密文件缺少 ABK1 头：len=%d head=%q", len(raw), raw[:min(4, len(raw))])
	}
	if size == 0 {
		// 空文件：头 + 结束标记（4 字节长度 + 16 字节 tag）。
		if want := cryptHeaderLen + 4 + cryptTagLen; len(raw) != want {
			t.Fatalf("空文件密文长度不对：got=%d want=%d", len(raw), want)
		}
	}

	opened, err := os.OpenFile(dst, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("打开加密文件失败：%v", err)
	}
	_ = opened.Close()
	if _, err := DecryptFile(dst+".out", dst, decryptMachine, decryptPass); err != nil {
		t.Fatalf("解密失败（size=%d mode=%s）：%v", size, mode, err)
	}
	got, err := os.ReadFile(dst + ".out")
	if err != nil {
		t.Fatalf("读解密结果失败：%v", err)
	}
	want, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("读明文失败：%v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("解密内容与原文不一致（size=%d mode=%s）：got=%d bytes want=%d bytes", size, mode, len(got), len(want))
	}
}

// TestCryptoRoundTripChunkBoundaries：机器密钥模式在分块边界/大文件上的 roundtrip。
//
// 覆盖 0 字节、1 字节、chunk 边界前后、恰好 2 块、以及 3 块多（约 3.2MiB，多分块流式）。
func TestCryptoRoundTripChunkBoundaries(t *testing.T) {
	master := randomBytes(t, MachineKeyLen)
	sizes := []int{0, 1, cryptChunkSize - 1, cryptChunkSize, cryptChunkSize + 1, 2 * cryptChunkSize, 3*cryptChunkSize + 12288}
	for _, size := range sizes {
		encryptDecryptRoundTrip(t, size, KeyModeMachine, master, master, nil)
	}
}

// TestCryptoPassphraseRoundTrip：口令模式 roundtrip；错口令/缺口令明确报错。
func TestCryptoPassphraseRoundTrip(t *testing.T) {
	const passphrase = "correct horse battery staple"
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	if err := os.WriteFile(src, []byte("悄悄是别离的笙箫"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModePassphrase, []byte(passphrase)); err != nil {
		t.Fatalf("口令加密失败：%v", err)
	}
	header, err := ReadHeader(enc)
	if err != nil || header.KeyMode != KeyModePassphrase {
		t.Fatalf("文件头密钥模式应为 passphrase：%+v err=%v", header, err)
	}
	if _, err := DecryptFile(filepath.Join(dir, "ok.bin"), enc, nil, []byte(passphrase)); err != nil {
		t.Fatalf("口令解密失败：%v", err)
	}
	// 错口令：GCM 认证失败，错误文本里不得出现口令本身。
	if _, err := DecryptFile(filepath.Join(dir, "bad.bin"), enc, nil, []byte("wrong passphrase")); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("错口令应返回 ErrDecryptFailed：%v", err)
	} else if strings.Contains(err.Error(), passphrase) || strings.Contains(err.Error(), "wrong passphrase") {
		t.Fatalf("错误文本泄露了口令：%v", err)
	}
	// 缺口令：明确要求提供 passphrase。
	if _, err := DecryptFile(filepath.Join(dir, "nopass.bin"), enc, nil, nil); !errors.Is(err, ErrPassphraseRequired) {
		t.Fatalf("缺口令应返回 ErrPassphraseRequired：%v", err)
	}
}

// TestCryptoWrongMachineKey：机器密钥不对 → 认证失败；错误文本不含任何密钥的 hex。
func TestCryptoWrongMachineKey(t *testing.T) {
	master := randomBytes(t, MachineKeyLen)
	wrong := randomBytes(t, MachineKeyLen)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModeMachine, master); err != nil {
		t.Fatal(err)
	}
	_, err := DecryptFile(filepath.Join(dir, "out.bin"), enc, wrong, nil)
	if !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("错误机器密钥应返回 ErrDecryptFailed：%v", err)
	}
	msg := err.Error()
	for _, secret := range []string{
		hex.EncodeToString(master), hex.EncodeToString(wrong),
		base64.StdEncoding.EncodeToString(master), base64.StdEncoding.EncodeToString(wrong),
	} {
		if strings.Contains(msg, secret) {
			t.Fatalf("错误文本泄露密钥材料：%v", err)
		}
	}
	// 失败不留半成品。
	if _, statErr := os.Stat(filepath.Join(dir, "out.bin")); !os.IsNotExist(statErr) {
		t.Fatalf("解密失败不应留下输出文件：%v", statErr)
	}
}

// TestCryptoTamperDetected：密文/文件头被改、截断、尾部拼垃圾都必须失败且不留输出。
func TestCryptoTamperDetected(t *testing.T) {
	master := randomBytes(t, MachineKeyLen)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	// 用 > 1 块的内容，保证密文区不止一条记录。
	if err := os.WriteFile(src, randomBytes(t, cryptChunkSize+4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModeMachine, master); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(enc)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		make func([]byte) []byte
		want error // nil = 只要求失败（不限定哨兵错误）
	}{
		{
			name: "密文字节翻转",
			make: func(b []byte) []byte {
				out := append([]byte(nil), b...)
				out[cryptHeaderLen+4+100] ^= 0xFF // 第一条记录里的密文
				return out
			},
			want: ErrDecryptFailed,
		},
		{
			name: "文件头 salt 篡改",
			make: func(b []byte) []byte {
				out := append([]byte(nil), b...)
				out[12] ^= 0x01 // salt 在 AAD 里，改了必须认证失败
				return out
			},
			want: ErrDecryptFailed,
		},
		{
			name: "文件头版本篡改",
			make: func(b []byte) []byte {
				out := append([]byte(nil), b...)
				out[4] = 99
				return out
			},
			want: ErrCorruptEncryptedBackup,
		},
		{
			name: "截断（丢结束标记）",
			make: func(b []byte) []byte { return b[:len(b)-8] },
			want: ErrCorruptEncryptedBackup,
		},
		{
			name: "结束标记后拼垃圾",
			make: func(b []byte) []byte { return append(append([]byte(nil), b...), 0xDE, 0xAD) },
			want: ErrCorruptEncryptedBackup,
		},
		{
			name: "只留一半文件头",
			make: func(b []byte) []byte { return b[:10] },
			want: ErrCorruptEncryptedBackup,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := filepath.Join(dir, "bad.bin")
			if err := os.WriteFile(bad, tc.make(good), 0o600); err != nil {
				t.Fatal(err)
			}
			outPath := filepath.Join(dir, "bad.out")
			_, derr := DecryptFile(outPath, bad, master, nil)
			if derr == nil {
				t.Fatalf("篡改后的文件不应解密成功")
			}
			if tc.want != nil && !errors.Is(derr, tc.want) {
				t.Fatalf("错误类型不对：got=%v want=%v", derr, tc.want)
			}
			if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
				t.Fatalf("解密失败不应留下半成品：%v", statErr)
			}
		})
	}
}

// TestReadHeaderClassification：明文/加密/残缺 magic 的识别。
func TestReadHeaderClassification(t *testing.T) {
	dir := t.TempDir()
	// 明文 SQLite 头。
	plain := filepath.Join(dir, "plain.db")
	if err := os.WriteFile(plain, []byte("SQLite format 3\x00rest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h, err := ReadHeader(plain); !errors.Is(err, ErrNotEncrypted) || h.KeyMode != 0 {
		t.Fatalf("明文文件应返回 ErrNotEncrypted：h=%+v err=%v", h, err)
	}
	if IsEncryptedFile(plain) {
		t.Fatalf("明文文件不应被判定为加密")
	}
	// 普通 zip（导出 zip 的明文形态）。
	zipPath := filepath.Join(dir, "a.zip")
	if err := os.WriteFile(zipPath, []byte("PK\x03\x04xxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadHeader(zipPath); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("zip 文件应返回 ErrNotEncrypted：%v", err)
	}
	// 只有 magic 前缀（写了一半）：按损坏处理，绝不能当明文去恢复。
	partial := filepath.Join(dir, "partial.db")
	if err := os.WriteFile(partial, []byte("ABK"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadHeader(partial); !errors.Is(err, ErrCorruptEncryptedBackup) {
		t.Fatalf("残缺 magic 应按损坏处理：%v", err)
	}
	// 空文件按明文（不是加密）。
	empty := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadHeader(empty); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("空文件应按明文处理：%v", err)
	}
	// 加密文件：IsEncryptedFile=true、头部字段符合 v1 布局。
	src := filepath.Join(dir, "x.bin")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	enc := filepath.Join(dir, "x.enc")
	key := randomBytes(t, MachineKeyLen)
	if _, err := EncryptFile(enc, src, KeyModeMachine, key); err != nil {
		t.Fatal(err)
	}
	h, err := ReadHeader(enc)
	if err != nil {
		t.Fatalf("读加密文件头失败：%v", err)
	}
	if h.Version != cryptVersion || h.KeyMode != KeyModeMachine || len(h.Salt) != cryptSaltLen ||
		len(h.NoncePrefix) != cryptNoncePrefixLen || h.ChunkSize != cryptChunkSize {
		t.Fatalf("文件头字段不对：%+v", h)
	}
	if !IsEncryptedFile(enc) {
		t.Fatalf("加密文件应被判定为加密")
	}
}

// TestDefaultEncryptedSnapshotAndRestore：默认（没设置过）快照加密且能恢复。
func TestDefaultEncryptedSnapshotAndRestore(t *testing.T) {
	m, db := newTestManager(t, stateWithDefaultEncryption("加密快照"))
	settings, serr := db.Settings()
	if serr != nil {
		t.Fatalf("读取设置失败：%v", serr)
	}
	if !settings.EffectiveBackupEncrypted() {
		t.Fatalf("默认应为加密")
	}
	info, err := m.Snapshot()
	if err != nil {
		t.Fatalf("默认加密快照失败：%v", err)
	}
	if !info.Encrypted {
		t.Fatalf("默认快照应加密：%+v", info)
	}
	raw, err := os.ReadFile(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw[:4]) != cryptMagic {
		t.Fatalf("加密快照文件头应是 ABK1：%q", raw[:4])
	}
	// 明文 SQLite 头不能出现在文件开头（否则等于没加密）。
	if bytes.HasPrefix(raw, []byte("SQLite format 3\x00")) {
		t.Fatalf("加密快照不应是明文 SQLite")
	}
	// 机器密钥文件已生成：T67 起落盘是 DPAPI 封装文本，解封后 32 字节。
	keyPath := m.MachineKeyPath()
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("机器密钥文件未生成：%v", err)
	}
	keyRaw := machineKeyForTest(t, m)
	infoJSON, _ := json.Marshal(info)
	keyHex := hex.EncodeToString(keyRaw)
	keyB64 := base64.StdEncoding.EncodeToString(keyRaw)
	if strings.Contains(string(infoJSON), keyHex) || strings.Contains(string(infoJSON), keyB64) {
		t.Fatalf("快照信息泄露了机器密钥：%s", infoJSON)
	}

	// 列表 encrypted 为真值。
	list, err := m.List()
	if err != nil || len(list) != 1 || !list[0].Encrypted {
		t.Fatalf("列表应显示 encrypted=true：%+v err=%v", list, err)
	}

	// 快照后改数据 → 恢复回快照时刻；恢复前自动快照也应是加密的。
	if err := db.Save(stateWithDefaultEncryption("恢复前改动")); err != nil {
		t.Fatal(err)
	}
	pre, err := m.Restore(info.Name)
	if err != nil {
		t.Fatalf("恢复加密快照失败：%v", err)
	}
	prePath := filepath.Join(m.BackupDir(), pre)
	if !IsEncryptedFile(prePath) {
		t.Fatalf("恢复前自动快照也应加密：%s", pre)
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Tasks) != 1 || st.Tasks[0].Title != "加密快照" {
		t.Fatalf("恢复后数据不对：%+v", st.Tasks)
	}
}

// TestEncryptionSettingOffProducesPlaintext：设置关闭 → 快照/导出都是明文（旧行为）。
func TestEncryptionSettingOffProducesPlaintext(t *testing.T) {
	off := false
	st := stateWithTask("明文")
	st.Settings.BackupEncrypted = &off
	m, _ := newTestManager(t, st)

	info, err := m.Snapshot()
	if err != nil {
		t.Fatalf("明文快照失败：%v", err)
	}
	if info.Encrypted {
		t.Fatalf("设置关闭时快照不应加密：%+v", info)
	}
	raw, _ := os.ReadFile(info.Path)
	if !bytes.HasPrefix(raw, []byte("SQLite format 3\x00")) {
		t.Fatalf("设置关闭时快照应是明文 SQLite：%q", raw[:16])
	}
	if _, err := os.Stat(m.MachineKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("关闭加密时不应生成机器密钥文件：%v", err)
	}

	exp, err := m.Export()
	if err != nil {
		t.Fatalf("明文导出失败：%v", err)
	}
	if exp.Encrypted {
		t.Fatalf("设置关闭时导出不应加密：%+v", exp)
	}
	zr, err := zip.OpenReader(exp.Path)
	if err != nil {
		t.Fatalf("设置关闭时导出应是可直接打开的 zip：%v", err)
	}
	_ = zr.Close()
}

// TestLegacyPlaintextBackupCompat：T50 前的明文备份（含手工放进来的库文件）仍可恢复。
func TestLegacyPlaintextBackupCompat(t *testing.T) {
	m, db := newTestManager(t, stateWithDefaultEncryption("旧备份内容"))
	// 手工造一份「旧版本留下的明文快照」：用另一个库 VACUUM INTO 到 backups 目录，
	// 名字符合本功能命名规则。
	oldDBPath := filepath.Join(t.TempDir(), "old.db")
	oldDB, err := store.Open(oldDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := oldDB.Save(stateWithDefaultEncryption("旧备份内容")); err != nil {
		_ = oldDB.Close()
		t.Fatal(err)
	}
	legacyName := "arbiter-20260101-010101.db"
	legacyPath := filepath.Join(m.BackupDir(), legacyName)
	if err := os.MkdirAll(m.BackupDir(), 0o755); err != nil {
		_ = oldDB.Close()
		t.Fatal(err)
	}
	if err := oldDB.SnapshotTo(legacyPath); err != nil {
		_ = oldDB.Close()
		t.Fatalf("造旧明文快照失败：%v", err)
	}
	_ = oldDB.Close()
	if IsEncryptedFile(legacyPath) {
		t.Fatalf("旧明文快照不应被判定为加密")
	}
	list, err := m.List()
	if err != nil || len(list) != 1 || list[0].Encrypted {
		t.Fatalf("旧明文快照列表应显示 encrypted=false：%+v err=%v", list, err)
	}
	// 当前设置是加密（默认开），但恢复旧明文备份照样工作。
	if err := db.Save(stateWithDefaultEncryption("当前内容")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Restore(legacyName); err != nil {
		t.Fatalf("明文旧备份应能恢复：%v", err)
	}
	got, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Title != "旧备份内容" {
		t.Fatalf("恢复旧明文备份后数据不对：%+v", got.Tasks)
	}
}

// TestPassphraseSnapshotCrossMachine：A 机口令加密快照 → B 机用口令恢复（不同机器密钥）。
func TestPassphraseSnapshotCrossMachine(t *testing.T) {
	const passphrase = "跨机恢复口令-2026"
	a, dbA := newTestManager(t, stateWithDefaultEncryption("A机数据"))
	info, err := a.SnapshotWith(EncryptOptions{Passphrase: passphrase})
	if err != nil {
		t.Fatalf("口令加密快照失败：%v", err)
	}
	if !info.Encrypted {
		t.Fatalf("口令快照应加密：%+v", info)
	}
	header, err := ReadHeader(info.Path)
	if err != nil || header.KeyMode != KeyModePassphrase {
		t.Fatalf("口令快照应为 passphrase 模式：%+v err=%v", header, err)
	}

	// 模拟 B 机：独立数据目录 + 独立机器密钥（先做一份普通备份触发机器密钥生成）。
	b, dbB := newTestManager(t, stateWithDefaultEncryption("B机数据"))
	if _, err := b.Snapshot(); err != nil {
		t.Fatalf("B 机普通快照失败：%v", err)
	}
	// A 机只做过口令备份 → 不应生成机器密钥（口令模式与机器密钥/DPAPI 无关，
	// 这正是它能跨机恢复的原因）；B 机的机器密钥解封后必须是 32 字节。
	if _, err := os.Stat(a.MachineKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("口令加密不应生成机器密钥文件：%v", err)
	}
	keyB := machineKeyForTest(t, b)
	if len(keyB) != MachineKeyLen {
		t.Fatalf("B 机机器密钥长度应为 %d：%d", MachineKeyLen, len(keyB))
	}
	// 把 A 机的口令加密快照复制到 B 机的备份目录。
	copied := filepath.Join(b.BackupDir(), info.Name)
	raw, err := os.ReadFile(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 不带口令 → 明确要求 passphrase。
	if _, err := b.Restore(info.Name); !errors.Is(err, ErrPassphraseRequired) {
		t.Fatalf("缺口令应返回 ErrPassphraseRequired：%v", err)
	}
	// 错口令 → ErrWrongPassphrase。
	if _, err := b.RestoreWith(info.Name, "错误的跨机口令-000"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("错口令应返回 ErrWrongPassphrase：%v", err)
	}
	// 对的口令 → 恢复成功（跨机不需要 A 的机器密钥）。
	if _, err := b.RestoreWith(info.Name, passphrase); err != nil {
		t.Fatalf("口令跨机恢复失败：%v", err)
	}
	stB, err := dbB.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(stB.Tasks) != 1 || stB.Tasks[0].Title != "A机数据" {
		t.Fatalf("B 机恢复后数据不对：%+v", stB.Tasks)
	}
	_ = dbA.Close()
}

// TestMachineKeyMissingRestoreFailsCleanly：机器密钥被删 → 明确报错、主库不变、无半成品。
func TestMachineKeyMissingRestoreFailsCleanly(t *testing.T) {
	m, db := newTestManager(t, stateWithDefaultEncryption("密钥丢失前"))
	info, err := m.Snapshot()
	if err != nil {
		t.Fatalf("加密快照失败：%v", err)
	}
	if err := db.Save(stateWithDefaultEncryption("主库当前数据")); err != nil {
		t.Fatal(err)
	}
	keyRaw := machineKeyForTest(t, m)
	// 删除机器密钥（模拟换机/误删/磁盘损坏）。
	if err := os.Remove(m.MachineKeyPath()); err != nil {
		t.Fatalf("删除机器密钥失败：%v", err)
	}
	before, _ := m.List()
	pre, err := m.Restore(info.Name)
	if !errors.Is(err, ErrMachineKeyMissing) {
		t.Fatalf("密钥缺失应返回 ErrMachineKeyMissing：%v", err)
	}
	// 错误文本必须可操作（说明是密钥问题）且不得泄漏密钥材料。
	if msg := err.Error(); !strings.Contains(msg, "密钥") {
		t.Fatalf("密钥缺失错误文本应说明密钥问题：%v", err)
	} else {
		for _, secret := range []string{hex.EncodeToString(keyRaw), base64.StdEncoding.EncodeToString(keyRaw)} {
			if strings.Contains(msg, secret) {
				t.Fatalf("密钥缺失错误文本泄露了密钥材料：%v", err)
			}
		}
	}
	if pre != "" {
		t.Fatalf("密钥缺失时不应生成 pre-restore：%s", pre)
	}
	// 主库一个字节没改。
	got, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Title != "主库当前数据" {
		t.Fatalf("密钥缺失时主库不应被修改：%+v", got.Tasks)
	}
	after, _ := m.List()
	if len(after) != len(before) {
		t.Fatalf("失败恢复不应新增备份文件：before=%d after=%d", len(before), len(after))
	}
	// 错误文本不含密钥路径以外的敏感信息，也不应自动重建密钥文件。
	if _, statErr := os.Stat(m.MachineKeyPath()); !os.IsNotExist(statErr) {
		t.Fatalf("恢复路径不应自动重建机器密钥文件：%v", statErr)
	}
}

// TestConcurrentEncryptedSnapshots：并发备份（同一 Manager）不互踩、密钥只建一份、全部可解。
func TestConcurrentEncryptedSnapshots(t *testing.T) {
	m, db := newTestManager(t, stateWithDefaultEncryption("并发"))
	// 固定时钟会让文件名同秒带 -2/-3 后缀；用递增时钟模拟真实时间。
	var clockMu sync.Mutex
	base := testNow
	next := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		base = base.Add(time.Second)
		return base
	}
	m.Now = next

	const n = 8
	var wg sync.WaitGroup
	infos := make([]Info, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			infos[i], errs[i] = m.Snapshot()
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("第 %d 个并发快照失败：%v", i, errs[i])
		}
		if !infos[i].Encrypted {
			t.Fatalf("并发快照应加密：%+v", infos[i])
		}
	}
	// 机器密钥只建一份且解封后长度正确。
	keyRaw := machineKeyForTest(t, m)
	// 全部快照都能解密成合法 SQLite。
	names := map[string]bool{}
	for _, info := range infos {
		if names[info.Name] {
			t.Fatalf("并发快照出现重名：%s", info.Name)
		}
		names[info.Name] = true
		out := filepath.Join(t.TempDir(), "dec.db")
		if _, err := DecryptFile(out, info.Path, keyRaw, nil); err != nil {
			t.Fatalf("快照 %s 解密失败：%v", info.Name, err)
		}
		db2, err := store.Open(out)
		if err != nil {
			t.Fatalf("解密出的快照打不开：%v", err)
		}
		_ = db2.Close()
	}
	if list, _ := m.List(); len(list) != n {
		t.Fatalf("列表应有 %d 份：%d", n, len(list))
	}
	_ = db
}

// TestEncryptedExportAndDecrypt：导出默认加密；解密后是含 4 个条目的合法 zip；
// 口令导出可用口令解密。
func TestEncryptedExportAndDecrypt(t *testing.T) {
	m, db := newTestManager(t, stateWithDefaultEncryption("导出加密"))
	if err := db.InsertEvent("backup_created", "test", `{"name":"x"}`, "2026-12-02T01:00:00"); err != nil {
		t.Fatal(err)
	}
	info, err := m.Export()
	if err != nil {
		t.Fatalf("加密导出失败：%v", err)
	}
	if !info.Encrypted {
		t.Fatalf("默认导出应加密：%+v", info)
	}
	if !IsEncryptedFile(info.Path) {
		t.Fatalf("加密导出物应是 ABK1：%s", info.Path)
	}
	// 加密导出物不是 zip（必须先解密）。
	if _, zerr := zip.OpenReader(info.Path); zerr == nil {
		t.Fatalf("加密导出物不应能直接当 zip 打开")
	}
	// 用机器密钥解密 → 合法 zip，含 4 个条目。
	keyRaw := machineKeyForTest(t, m)
	plainZip := filepath.Join(t.TempDir(), "export.zip")
	if _, err := DecryptFile(plainZip, info.Path, keyRaw, nil); err != nil {
		t.Fatalf("解密导出物失败：%v", err)
	}
	zr, err := zip.OpenReader(plainZip)
	if err != nil {
		t.Fatalf("解密后的导出物应是合法 zip：%v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	_ = zr.Close()
	for _, want := range []string{"arbiter.db", "settings.json", "calendar.json", "events.json"} {
		if !names[want] {
			t.Fatalf("解密后的 zip 缺条目 %s：%v", want, names)
		}
	}

	// 口令导出：响应 encrypted=true，文件头 passphrase，可用口令解密。
	const passphrase = "导出到别的机器-2026"
	expPass, err := m.ExportWith(EncryptOptions{Passphrase: passphrase})
	if err != nil {
		t.Fatalf("口令导出失败：%v", err)
	}
	if !expPass.Encrypted {
		t.Fatalf("口令导出应加密：%+v", expPass)
	}
	header, err := ReadHeader(expPass.Path)
	if err != nil || header.KeyMode != KeyModePassphrase {
		t.Fatalf("口令导出应为 passphrase 模式：%+v err=%v", header, err)
	}
	plainPass := filepath.Join(t.TempDir(), "pass.zip")
	if _, err := DecryptFile(plainPass, expPass.Path, nil, []byte(passphrase)); err != nil {
		t.Fatalf("口令解密导出物失败：%v", err)
	}
	if zr, err := zip.OpenReader(plainPass); err != nil {
		t.Fatalf("口令解密后应是合法 zip：%v", err)
	} else {
		_ = zr.Close()
	}
}

// TestEncryptionDoesNotLeakIntoStateJSON：加密后的快照/密钥不出现在返回的 JSON 里，
// 且默认加密状态可以被 /api/state 的 settings 生效值表达（core.RedactSettings 单测在 core/api）。
func TestEncryptionDoesNotLeakIntoStateJSON(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("脱敏"))
	info, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	keyRaw := machineKeyForTest(t, m)
	list, _ := m.List()
	// 所有对外结构（Info/Item）JSON 里不得出现密钥材料。
	for _, payload := range []any{info, Items(list)} {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{hex.EncodeToString(keyRaw), base64.StdEncoding.EncodeToString(keyRaw)} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("对外 JSON 泄露机器密钥：%s", raw)
			}
		}
	}
	// 机器密钥文件本身不在备份目录/导出目录里（避免被当备份拷走）。
	if strings.HasPrefix(m.MachineKeyPath(), m.BackupDir()) || strings.HasPrefix(m.MachineKeyPath(), m.ExportDir()) {
		t.Fatalf("机器密钥不应放在备份/导出目录：%s", m.MachineKeyPath())
	}
}

// ---------- T50 复审（REJECT）补充测试 ----------

// splitCryptRecords 把 ABK1 文件拆成「文件头 + 记录列表」（测试用，不参与生产逻辑）。
func splitCryptRecords(t *testing.T, raw []byte) (header []byte, records [][]byte) {
	t.Helper()
	if len(raw) < cryptHeaderLen {
		t.Fatalf("加密文件太短：%d", len(raw))
	}
	header = append([]byte(nil), raw[:cryptHeaderLen]...)
	rest := raw[cryptHeaderLen:]
	for len(rest) > 0 {
		if len(rest) < 4 {
			t.Fatalf("记录长度字段不完整：剩 %d 字节", len(rest))
		}
		n := int(binary.BigEndian.Uint32(rest[:4]))
		if n < cryptTagLen || len(rest) < 4+n {
			t.Fatalf("记录声明长度不合法：n=%d 剩 %d", n, len(rest))
		}
		records = append(records, append([]byte(nil), rest[:4+n]...))
		rest = rest[4+n:]
	}
	return header, records
}

// joinCryptRecords 把文件头与记录列表拼回 ABK1 文件字节。
func joinCryptRecords(header []byte, records [][]byte) []byte {
	out := append([]byte(nil), header...)
	for _, rec := range records {
		out = append(out, rec...)
	}
	return out
}

// TestDecryptSameFileRejected：in-place 解密必须在打开/截断之前被拒绝（复审 P0：
// 实测 `-in X -out X -force` 会把 1MB+ 源文件截成 0 字节）。
func TestDecryptSameFileRejected(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	key := randomBytes(t, MachineKeyLen)
	if err := os.WriteFile(src, randomBytes(t, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModeMachine, key); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(enc)
	if err != nil {
		t.Fatal(err)
	}
	if _, derr := DecryptFile(enc, enc, key, nil); !errors.Is(derr, ErrSameFile) {
		t.Fatalf("同文件解密应返回 ErrSameFile：%v", derr)
	}
	after, err := os.ReadFile(enc)
	if err != nil {
		t.Fatalf("同文件解密把源文件弄没了：%v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("同文件解密改变了源文件内容：before=%d bytes after=%d bytes", len(before), len(after))
	}
	// 库层兜底：加密同样拒绝 in-place。
	if _, err := EncryptFile(enc, enc, KeyModeMachine, key); !errors.Is(err, ErrSameFile) {
		t.Fatalf("同文件加密应返回 ErrSameFile：%v", err)
	}

	// SameFilePath：同一路径、不同文件、硬链接。
	same, err := SameFilePath(enc, enc)
	if err != nil || !same {
		t.Fatalf("SameFilePath 同路径应为 true：%v %v", same, err)
	}
	same, err = SameFilePath(src, enc)
	if err != nil || same {
		t.Fatalf("不同文件应为 false：%v %v", same, err)
	}
	link := filepath.Join(dir, "hardlink.bin")
	if lerr := os.Link(enc, link); lerr == nil {
		same, err = SameFilePath(enc, link)
		if err != nil || !same {
			t.Fatalf("硬链接应识别为同一文件：%v %v", same, err)
		}
	}
}

// TestCryptoChunkSwapDetected：互换两个分块记录必须认证失败（AAD 绑定块序号）。
func TestCryptoChunkSwapDetected(t *testing.T) {
	key := randomBytes(t, MachineKeyLen)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	if err := os.WriteFile(src, randomBytes(t, cryptChunkSize+1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModeMachine, key); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(enc)
	header, records := splitCryptRecords(t, raw)
	if len(records) < 3 { // 2 个数据块 + 结束标记
		t.Fatalf("分块数不足：%d", len(records))
	}
	records[0], records[1] = records[1], records[0]
	bad := filepath.Join(dir, "swap.bin")
	if err := os.WriteFile(bad, joinCryptRecords(header, records), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "swap.out")
	if _, derr := DecryptFile(out, bad, key, nil); !errors.Is(derr, ErrDecryptFailed) {
		t.Fatalf("分块互换应认证失败：%v", derr)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("失败不应留下输出文件：%v", statErr)
	}
}

// TestCryptoCrossFileReplayDetected：把 A 文件的密文块拼到 B 文件的头后面（跨文件重放）
// 必须失败——不同 salt 派生的文件密钥不同。
func TestCryptoCrossFileReplayDetected(t *testing.T) {
	key := randomBytes(t, MachineKeyLen)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(src, randomBytes(t, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(dir, "a.bin")
	b := filepath.Join(dir, "b.bin")
	if _, err := EncryptFile(a, src, KeyModeMachine, key); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(b, src, KeyModeMachine, key); err != nil {
		t.Fatal(err)
	}
	rawA, _ := os.ReadFile(a)
	rawB, _ := os.ReadFile(b)
	headerA, _ := splitCryptRecords(t, rawA)
	_, recB := splitCryptRecords(t, rawB)
	replay := filepath.Join(dir, "replay.bin")
	if err := os.WriteFile(replay, joinCryptRecords(headerA, recB), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, derr := DecryptFile(filepath.Join(dir, "replay.out"), replay, key, nil); !errors.Is(derr, ErrDecryptFailed) {
		t.Fatalf("跨文件重放应认证失败：%v", derr)
	}
}

// TestCryptoMissingEOFRecordDetected：整条结束标记被删（不是块内截断）也必须报错。
func TestCryptoMissingEOFRecordDetected(t *testing.T) {
	key := randomBytes(t, MachineKeyLen)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	if err := os.WriteFile(src, randomBytes(t, 256), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModeMachine, key); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(enc)
	header, records := splitCryptRecords(t, raw)
	if len(records) < 2 {
		t.Fatalf("记录数不足：%d", len(records))
	}
	// 去掉最后一条（结束标记）：文件在记录边界处干净结束，但缺 EOF 标记。
	truncated := joinCryptRecords(header, records[:len(records)-1])
	bad := filepath.Join(dir, "noeof.bin")
	if err := os.WriteFile(bad, truncated, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "noeof.out")
	if _, derr := DecryptFile(out, bad, key, nil); !errors.Is(derr, ErrCorruptEncryptedBackup) {
		t.Fatalf("缺整条结束标记应返回 ErrCorruptEncryptedBackup：%v", derr)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("失败不应留下输出文件：%v", statErr)
	}
}

// TestCryptoPassphraseTamperDetected：口令模式密文被改一个字节也必须认证失败。
func TestCryptoPassphraseTamperDetected(t *testing.T) {
	const pass = "passphrase-tamper-2026"
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	enc := filepath.Join(dir, "enc.bin")
	if err := os.WriteFile(src, randomBytes(t, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EncryptFile(enc, src, KeyModePassphrase, []byte(pass)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(enc)
	raw[cryptHeaderLen+4+3] ^= 0xFF
	bad := filepath.Join(dir, "bad.bin")
	if err := os.WriteFile(bad, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, derr := DecryptFile(filepath.Join(dir, "bad.out"), bad, nil, []byte(pass)); !errors.Is(derr, ErrDecryptFailed) {
		t.Fatalf("口令模式密文篡改应认证失败：%v", derr)
	}
}

// TestRestoreEncryptedBackupAfterSettingOff：关掉加密开关后，旧的加密备份仍可恢复；
// 恢复前自动快照跟随当前设置（明文）。
func TestRestoreEncryptedBackupAfterSettingOff(t *testing.T) {
	m, db := newTestManager(t, stateWithDefaultEncryption("旧加密快照"))
	info, err := m.Snapshot()
	if err != nil || !info.Encrypted {
		t.Fatalf("加密快照失败：%+v %v", info, err)
	}
	off := false
	st := stateWithDefaultEncryption("关闭开关后改动")
	st.Settings.BackupEncrypted = &off
	if err := db.Save(st); err != nil {
		t.Fatalf("关闭加密开关失败：%v", err)
	}
	pre, err := m.Restore(info.Name)
	if err != nil {
		t.Fatalf("关闭开关后恢复旧加密备份失败：%v", err)
	}
	if IsEncryptedFile(filepath.Join(m.BackupDir(), pre)) {
		t.Fatalf("关闭开关后 pre-restore 应为明文：%s", pre)
	}
	got, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].Title != "旧加密快照" {
		t.Fatalf("恢复后数据不对：%+v", got.Tasks)
	}
}

// TestTempFilesStayOutOfExportsDir：明文临时文件不得落在 exports 目录（T60 那里 Users 可读）。
func TestTempFilesStayOutOfExportsDir(t *testing.T) {
	m, _ := newTestManager(t, stateWithDefaultEncryption("临时件位置"))
	if _, err := m.Export(); err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	entries, err := os.ReadDir(m.ExportDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("exports 目录应只剩最终导出物：%v", entries)
	}
	if !strings.HasPrefix(entries[0].Name(), ExportPrefix) || !strings.HasSuffix(entries[0].Name(), ".zip") {
		t.Fatalf("exports 里出现了非最终文件：%s", entries[0].Name())
	}
	// 秘密临时目录存在且跑完为空。
	tmpDirPath := filepath.Join(m.dataDir(), TempDirName)
	tmpEntries, err := os.ReadDir(tmpDirPath)
	if err != nil {
		t.Fatalf("秘密临时目录不存在：%v", err)
	}
	if len(tmpEntries) != 0 {
		t.Fatalf("临时目录跑完应清空：%v", tmpEntries)
	}
	// 加密快照同样不残留临时文件。
	if _, err := m.Snapshot(); err != nil {
		t.Fatalf("加密快照失败：%v", err)
	}
	if tmpEntries, _ = os.ReadDir(tmpDirPath); len(tmpEntries) != 0 {
		t.Fatalf("加密快照后临时目录应清空：%v", tmpEntries)
	}
}
