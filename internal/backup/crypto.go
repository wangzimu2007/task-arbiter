package backup

// T50：备份/导出的可选加密（ABK1 文件格式）。
//
// 设计目标（见 docs/BACKUP.md「加密」章）：
//   - **离线可读风险止血**：arbiter.db 快照含微信推送 URL 等密钥明文（T36 只脱敏
//     导出里的 JSON，改不了库结构），备份文件被拷走 = 泄漏。加密后拿到文件也打不开；
//   - **流式**：快照/导出 zip 可能几十上百 MB，绝不一次性读进内存；按固定大小分块
//     AES-256-GCM，加解密都是 io.Copy 级别的内存占用（≈ 2 个块缓冲）；
//   - **向后兼容**：明文旧备份（SQLite 头 "SQLi" / zip 头 "PK"）靠 magic 自动识别，
//     恢复路径不变，不需要迁移；
//   - **只依赖标准库**：crypto/aes、crypto/cipher、crypto/hmac、crypto/sha256；
//     PBKDF2 按 RFC 2898 手写（HMAC 迭代，200,000 轮），不引入第三方依赖。
//
// 文件格式（v1）：
//
//	偏移  长度  内容
//	0     4     magic "ABK1"
//	4     1     version = 1
//	5     1     flags：bit0-1 密钥模式（0=机器密钥，1=口令）；其余位必须为 0
//	6     1     saltLen = 16
//	7     1     nonceLen = 8
//	8     4     chunkSize（大端，明文字节数；默认 1 MiB）
//	12    16    salt（每文件随机）
//	28    8     noncePrefix（每文件随机）
//	36    ...   记录序列：[uint32 大端 sealedLen][sealed]
//
// 每条记录是一个分块密文（sealedLen = 明文长度 + 16 字节 GCM tag），按顺序用
// nonce = noncePrefix(8B) + 块序号(4B 大端) 加密；AAD = 文件头(36B) + 块序号。
// 最后一个记录是「结束标记」：明文长度 0（sealedLen = 16）。这样：
//   - 任何密文字节被篡改 → GCM 认证失败（ErrDecryptFailed）；
//   - 文件头被篡改（比如把 flags/盐换掉）→ AAD 对不上 → 认证失败；
//   - 在块边界截断 → 读不到结束标记 → ErrCorruptEncryptedBackup；
//   - 乱序/重放分块 → nonce 与 AAD 里的块序号对不上 → 认证失败。
//
// 密钥派生：
//   - 机器密钥模式：文件密钥 = HMAC-SHA256(机器主密钥, "arbiter-backup-file-key-v1" || salt)。
//     每个文件用自己的 salt 派生不同密钥；机器主密钥是 data\backup-key.bin 里的 32B；
//   - 口令模式：文件密钥 = PBKDF2-HMAC-SHA256(口令, salt, 200000, 32B)（跨机恢复用）。
//
// 安全边界：任何错误文本都**不含密钥/口令/主密钥**，只描述「解密失败/文件损坏」。

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

const (
	// cryptMagic 是加密备份文件头的前 4 个字节。
	//
	// 明文旧备份不会以它开头：SQLite 文件头是 "SQLite format 3\000"，导出 zip 是
	// "PK\x03\x04"，所以「读 4 字节判 magic」即可自动区分新旧格式。
	cryptMagic = "ABK1"

	// cryptVersion 是当前文件格式版本（未来换算法/布局时递增，旧版本明确报错）。
	cryptVersion byte = 1

	// flags 的密钥模式位（低 2 位）；其余位必须为 0（未来扩展预留，读到未知位报错）。
	cryptKeyModeMask byte = 0x03

	cryptSaltLen        = 16
	cryptNoncePrefixLen = 8
	cryptChunkSize      = 1 << 20 // 1 MiB
	cryptKeyLen         = 32
	cryptTagLen         = 16 // GCM tag 长度（cipher.NewGCM 默认）
	cryptNonceLen       = 12 // GCM 标准 nonce（noncePrefix 8 + 块序号 4）
	// cryptChunkSizeMin/Max 是读文件头时接受的块大小范围（防恶意头把内存吃爆）。
	cryptChunkSizeMin = 1 << 10  // 1 KiB
	cryptChunkSizeMax = 64 << 20 // 64 MiB

	// cryptPBKDF2Iterations 是口令模式的 PBKDF2 迭代轮数（RFC 2898）。
	// 200,000 轮在常见机器上约几十到上百毫秒：对「导出一次」可接受，对暴力破解够贵。
	cryptPBKDF2Iterations = 200000

	// cryptHeaderLen 是文件头总长度。
	cryptHeaderLen = 4 + 1 + 1 + 1 + 1 + 4 + cryptSaltLen + cryptNoncePrefixLen // 36
)

// KeyMode 是加密备份的密钥来源模式（文件头 flags 低 2 位）。
type KeyMode byte

const (
	// KeyModeMachine 用本机机器密钥（data\backup-key.bin，默认）加解密；换机器后旧备份
	// 打不开（除非口令模式导出）。
	KeyModeMachine KeyMode = 0
	// KeyModePassphrase 用用户口令（PBKDF2 派生）加解密；用于导出到别的机器/长期离线。
	KeyModePassphrase KeyMode = 1
)

// String 返回人类可读的模式名（给 CLI/文档用，不含任何密钥信息）。
func (m KeyMode) String() string {
	switch m {
	case KeyModeMachine:
		return "machine"
	case KeyModePassphrase:
		return "passphrase"
	default:
		return "unknown"
	}
}

// valid 判断模式是否合法。
func (m KeyMode) valid() bool { return m == KeyModeMachine || m == KeyModePassphrase }

// 加密备份相关的哨兵错误（API/CLI 用 errors.Is 映射成明确的中文提示与退出码）。
var (
	// ErrNotEncrypted 表示文件不是 ABK1 加密备份（明文旧备份/普通文件）。
	ErrNotEncrypted = errors.New("不是加密备份")
	// ErrCorruptEncryptedBackup 表示加密备份的文件头/分块结构损坏（含截断）。
	ErrCorruptEncryptedBackup = errors.New("加密备份文件已损坏")
	// ErrDecryptFailed 表示 GCM 认证失败：密钥/口令不对，或密文被篡改。
	// **不区分**这两种情况（区分只会给攻击者更多信息），错误文本也不含密钥。
	ErrDecryptFailed = errors.New("解密失败（密钥/口令不正确，或备份文件已被篡改）")
	// ErrPassphraseRequired 表示这个备份是口令加密的，但没有提供口令。
	ErrPassphraseRequired = errors.New("该备份用口令加密，必须提供 passphrase")
	// ErrWrongPassphrase 表示提供了口令但解不开（口令错或文件损坏）。
	// 与 ErrDecryptFailed 一起用 errors.Is 判断；错误文本不含口令。
	ErrWrongPassphrase = errors.New("备份口令不正确（或该备份文件已损坏）")
	// ErrSameFile 表示输入与输出指向同一个文件：先截断 dst 再读 src 会把源数据
	// 清成 0 字节（review 实测 CLI -in X -out X -force 丢数据），必须直接拒绝。
	ErrSameFile = errors.New("输入与输出不能是同一个文件（会先截断源文件导致数据丢失）")
)

// SameFilePath 判断两个路径是否指向同一个文件（用于拒绝 in-place 加/解密）。
//
// 判断顺序：
//  1. 空路径 → false；
//  2. 绝对路径归一后按大小写不敏感比较（Windows 语义；本项目生产目标 Windows）；
//  3. 两个路径都存在时用 os.SameFile（能识别硬链接/短路径/符号链接目标相同）。
//
// 返回 error 只在 path 无法归一（极少见）时出现；调用方可把 error 当作「无法确认，
// 按不安全处理」或直接向上报错（两种实现都在 EncryptFile/DecryptFile 里做了拒绝）。
func SameFilePath(a, b string) (bool, error) {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false, nil
	}
	absA, err := filepath.Abs(a)
	if err != nil {
		return false, fmt.Errorf("解析输入路径失败：%w", err)
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		return false, fmt.Errorf("解析输出路径失败：%w", err)
	}
	if strings.EqualFold(absA, absB) {
		return true, nil
	}
	fa, errA := os.Stat(absA)
	fb, errB := os.Stat(absB)
	if errA == nil && errB == nil && os.SameFile(fa, fb) {
		return true, nil
	}
	return false, nil
}

// rejectSameFile 在加/解密前拒绝 in-place 操作（dst 与 src 同一个文件）。
func rejectSameFile(dst, src string) error {
	same, err := SameFilePath(dst, src)
	if err != nil {
		return err
	}
	if same {
		return ErrSameFile
	}
	return nil
}

// Header 是加密备份文件的明文头（不含密钥材料，可以安全地展示/记日志）。
type Header struct {
	Version     byte
	KeyMode     KeyMode
	Salt        []byte
	NoncePrefix []byte
	ChunkSize   uint32
}

// IsEncryptedFile 判断文件是否是 ABK1 加密备份（只读前 4 字节，best-effort）。
//
// 读不到/太短/不是 magic 一律返回 false：列表展示用，不因单个坏文件打断整张列表；
// 真正恢复时用 ReadHeader 做严格校验并给出明确错误。
func IsEncryptedFile(path string) bool {
	f, err := os.Open(path) //nolint:gosec // 审计：path 仅由 infoFromFile 传入（List 遍历 BackupDir 且 backupNameRe 过滤后的文件），只读 4 字节 magic，非请求输入
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return string(magic[:]) == cryptMagic
}

// ReadHeader 严格读取并校验加密备份文件头。
//
// 返回 ErrNotEncrypted（明文旧备份）或 ErrCorruptEncryptedBackup（头损坏/截断）
// 或其它 IO 错误；成功时返回的 Header 不含密钥，可安全记录。
func ReadHeader(path string) (Header, error) {
	f, err := os.Open(path) //nolint:gosec // 审计：path=BackupDir/name（name 经 ValidName 正则且无分隔符、Base 复核）或 CLI backup info/decrypt 的 -in，非网络输入
	if err != nil {
		return Header{}, fmt.Errorf("打开备份文件失败：%w", err)
	}
	defer f.Close()
	raw := make([]byte, cryptHeaderLen)
	n, rerr := io.ReadFull(f, raw)
	if rerr != nil && rerr != io.ErrUnexpectedEOF && rerr != io.EOF {
		return Header{}, fmt.Errorf("读取备份文件头失败：%w", rerr)
	}
	if n == 0 {
		return Header{}, ErrNotEncrypted
	}
	if n < 4 || string(raw[:4]) != cryptMagic {
		// 前缀恰好是 magic 的一部分（比如只写了 "ABK" 就被中断）时按损坏处理，
		// 免得被当成明文 SQLite 去恢复。
		if n < 4 && bytes.HasPrefix([]byte(cryptMagic), raw[:n]) {
			return Header{}, fmt.Errorf("%w：文件头不完整（%d 字节）", ErrCorruptEncryptedBackup, n)
		}
		return Header{}, ErrNotEncrypted
	}
	if n != cryptHeaderLen {
		return Header{}, fmt.Errorf("%w：文件头不完整（%d/%d 字节）", ErrCorruptEncryptedBackup, n, cryptHeaderLen)
	}
	return parseHeader(raw)
}

// parseHeader 解析并校验 36 字节文件头。
func parseHeader(raw []byte) (Header, error) {
	if len(raw) != cryptHeaderLen {
		return Header{}, fmt.Errorf("%w：文件头长度 %d（应为 %d）", ErrCorruptEncryptedBackup, len(raw), cryptHeaderLen)
	}
	if string(raw[:4]) != cryptMagic {
		return Header{}, ErrNotEncrypted
	}
	version := raw[4]
	if version != cryptVersion {
		return Header{}, fmt.Errorf("%w：版本 %d 不受支持（当前支持 %d）", ErrCorruptEncryptedBackup, version, cryptVersion)
	}
	flags := raw[5]
	if flags&^cryptKeyModeMask != 0 {
		return Header{}, fmt.Errorf("%w：文件头 flags 含未知位（0x%02x）", ErrCorruptEncryptedBackup, flags)
	}
	mode := KeyMode(flags & cryptKeyModeMask)
	if !mode.valid() {
		return Header{}, fmt.Errorf("%w：未知密钥模式 %d", ErrCorruptEncryptedBackup, flags&cryptKeyModeMask)
	}
	// 布局里的 saltLen/nonceLen 是格式的一部分：v1 固定 16/8，不匹配就是损坏。
	if int(raw[6]) != cryptSaltLen || int(raw[7]) != cryptNoncePrefixLen {
		return Header{}, fmt.Errorf("%w：salt/nonce 长度不符合 v1 格式", ErrCorruptEncryptedBackup)
	}
	chunkSize := binary.BigEndian.Uint32(raw[8:12])
	if chunkSize < cryptChunkSizeMin || chunkSize > cryptChunkSizeMax {
		return Header{}, fmt.Errorf("%w：分块大小 %d 超出范围", ErrCorruptEncryptedBackup, chunkSize)
	}
	salt := make([]byte, cryptSaltLen)
	copy(salt, raw[12:12+cryptSaltLen])
	nonce := make([]byte, cryptNoncePrefixLen)
	copy(nonce, raw[12+cryptSaltLen:])
	return Header{Version: version, KeyMode: mode, Salt: salt, NoncePrefix: nonce, ChunkSize: chunkSize}, nil
}

// marshalHeader 按 v1 布局序列化文件头。
func marshalHeader(mode KeyMode, salt, noncePrefix []byte, chunkSize uint32) []byte {
	raw := make([]byte, 0, cryptHeaderLen)
	raw = append(raw, cryptMagic...)
	// v1 头部里 saltLen/nonceLen 是定长字段（16/8）：用格式常量写入。
	// 写侧唯一调用方 EncryptFile 按 make([]byte, cryptSaltLen/cryptNoncePrefixLen)
	// 构造；若长度不符，头部字节数与常量不一致，读侧 parseHeader 会判文件损坏，
	// 不会静默解出错误明文。
	raw = append(raw, cryptVersion, byte(mode), byte(cryptSaltLen), byte(cryptNoncePrefixLen))
	var chunk [4]byte
	binary.BigEndian.PutUint32(chunk[:], chunkSize)
	raw = append(raw, chunk[:]...)
	raw = append(raw, salt...)
	raw = append(raw, noncePrefix...)
	return raw
}

// EncryptFile 把 src 流式加密到 dst，返回写入的文件头（不含密钥）。
//
// mode/material：
//   - KeyModeMachine：material 必须是 32 字节机器主密钥（data\backup-key.bin 的内容）；
//   - KeyModePassphrase：material 是 UTF-8 口令字节（长度由调用方校验）。
//
// 失败时**删除 dst**（不留半成品），错误文本不含密钥/口令。
func EncryptFile(dst, src string, mode KeyMode, material []byte) (Header, error) {
	if err := rejectSameFile(dst, src); err != nil {
		return Header{}, err
	}
	if !mode.valid() {
		return Header{}, fmt.Errorf("未知的备份加密模式：%d", mode)
	}
	if err := validateKeyMaterial(mode, material); err != nil {
		return Header{}, err
	}

	// 每文件随机 salt（派生不同文件密钥）与 nonce 前缀（防跨文件 nonce 复用）。
	salt := make([]byte, cryptSaltLen)
	noncePrefix := make([]byte, cryptNoncePrefixLen)
	if _, err := rand.Read(salt); err != nil {
		return Header{}, fmt.Errorf("生成备份加密随机数失败：%w", err)
	}
	if _, err := rand.Read(noncePrefix); err != nil {
		return Header{}, fmt.Errorf("生成备份加密随机数失败：%w", err)
	}
	headerRaw := marshalHeader(mode, salt, noncePrefix, cryptChunkSize)
	header := Header{
		Version:     cryptVersion,
		KeyMode:     mode,
		Salt:        salt,
		NoncePrefix: noncePrefix,
		ChunkSize:   cryptChunkSize,
	}
	aead, err := newAEAD(deriveFileKey(mode, material, salt))
	if err != nil {
		return Header{}, err
	}

	in, err := os.Open(src) //nolint:gosec // 审计：src 为本进程生成的临时快照（uniquePath 在 tempDir 下）或导出临时 zip，非请求输入
	if err != nil {
		return Header{}, fmt.Errorf("打开待加密文件失败：%w", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // 审计：dst 为 uniquePath 在 backups/exports 目录生成的最终文件名，非请求输入
	if err != nil {
		return Header{}, fmt.Errorf("创建加密备份文件失败：%w", err)
	}
	// 失败路径统一删半成品（只在成功返回前不删）。
	success := false
	defer func() {
		_ = out.Close()
		if !success {
			_ = os.Remove(dst)
		}
	}()

	if _, err := out.Write(headerRaw); err != nil {
		return Header{}, fmt.Errorf("写入加密备份文件头失败：%w", err)
	}

	chunk := make([]byte, cryptChunkSize)
	sealedBuf := make([]byte, 0, cryptChunkSize+cryptTagLen)
	idx := uint32(0)
	for {
		n, rerr := io.ReadFull(in, chunk)
		if rerr == io.EOF {
			// 空文件或正好整块读完：写结束标记（明文长度 0）。
			if err := writeRecord(out, aead, maskNonce(noncePrefix, idx), headerRaw, idx, nil, sealedBuf); err != nil {
				return Header{}, err
			}
			break
		}
		if rerr != nil && rerr != io.ErrUnexpectedEOF {
			return Header{}, fmt.Errorf("读取待加密文件失败：%w", rerr)
		}
		if err := writeRecord(out, aead, maskNonce(noncePrefix, idx), headerRaw, idx, chunk[:n], sealedBuf); err != nil {
			return Header{}, err
		}
		idx++
		if rerr == io.ErrUnexpectedEOF { // 最后一块不足 chunkSize
			if err := writeRecord(out, aead, maskNonce(noncePrefix, idx), headerRaw, idx, nil, sealedBuf); err != nil {
				return Header{}, err
			}
			break
		}
	}
	if err := out.Sync(); err != nil {
		return Header{}, fmt.Errorf("落盘加密备份失败：%w", err)
	}
	if err := out.Close(); err != nil {
		return Header{}, fmt.Errorf("写入加密备份文件失败：%w", err)
	}
	success = true
	return header, nil
}

// writeRecord 加密并写一条分块记录：[uint32 sealedLen][sealed]。
//
// plaintext 为 nil 时写「结束标记」：明文长度 0、sealedLen = 16（只有 GCM tag）。
func writeRecord(w io.Writer, aead cipher.AEAD, nonce, aad []byte, idx uint32, plaintext, buf []byte) error {
	sealed := aead.Seal(buf[:0], nonce, plaintext, chunkAAD(aad, idx))
	sealedLen := len(sealed)
	if sealedLen > math.MaxUint32 {
		// 记录长度字段是 uint32：超界说明分块明文大小失控，明确报错而不是截断长度写入。
		return fmt.Errorf("加密记录长度 %d 超出 uint32 上限", sealedLen)
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(sealedLen))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return fmt.Errorf("写入加密备份失败：%w", err)
	}
	if _, err := w.Write(sealed); err != nil {
		return fmt.Errorf("写入加密备份失败：%w", err)
	}
	return nil
}

// DecryptFile 把加密备份 src 流式解密到 dst，返回读到的文件头。
//
// 两个 key material 参数按文件头里的模式二选一：
//   - 机器密钥模式：machineMaster 必须是 32 字节机器主密钥（passphrase 忽略）；
//   - 口令模式：passphrase 必须非空（machineMaster 忽略）。
//
// 认证失败（错密钥/口令/密文被篡改/分块错序）统一返回 ErrDecryptFailed；
// 结构损坏（头坏/截断）返回 ErrCorruptEncryptedBackup；失败时删除 dst。
func DecryptFile(dst, src string, machineMaster, passphrase []byte) (Header, error) {
	// P0 复审：先校验 in/out 不是同一个文件，再 os.Open(src)+O_TRUNC(dst)——
	// 否则 dst==src 时会在读之前把源文件截成 0 字节（数据永久丢失）。
	if err := rejectSameFile(dst, src); err != nil {
		return Header{}, err
	}
	f, err := os.Open(src) //nolint:gosec // 审计：src 同上——RestoreWith 经 ValidName 校验的备份名或 CLI decrypt 的 -in，非网络输入
	if err != nil {
		return Header{}, fmt.Errorf("打开备份文件失败：%w", err)
	}
	defer f.Close()

	headerRaw := make([]byte, cryptHeaderLen)
	if _, err := io.ReadFull(f, headerRaw); err != nil {
		return Header{}, fmt.Errorf("%w：文件头不完整", ErrCorruptEncryptedBackup)
	}
	header, err := parseHeader(headerRaw)
	if err != nil {
		return Header{}, err
	}

	var material []byte
	switch header.KeyMode {
	case KeyModeMachine:
		if len(machineMaster) != cryptMachineKeyLenForMode {
			return Header{}, fmt.Errorf("%w：机器密钥缺失或长度不对", ErrMachineKeyMissing)
		}
		material = machineMaster
	case KeyModePassphrase:
		if len(passphrase) == 0 {
			return Header{}, ErrPassphraseRequired
		}
		material = passphrase
	default: // parseHeader 已排除，防御性兜底
		return Header{}, fmt.Errorf("%w：未知密钥模式", ErrCorruptEncryptedBackup)
	}
	aead, err := newAEAD(deriveFileKey(header.KeyMode, material, header.Salt))
	if err != nil {
		return Header{}, err
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // 审计：dst 为 RestoreWith 的 tempDir 临时文件或 CLI decrypt 的 -out（操作者本机参数），非网络输入
	if err != nil {
		return Header{}, fmt.Errorf("创建解密临时文件失败：%w", err)
	}
	success := false
	defer func() {
		_ = out.Close()
		if !success {
			_ = os.Remove(dst)
		}
	}()

	// 读缓冲按文件头里的 chunkSize 分配（上限 64MiB 已在 parseHeader 校验）。
	sealed := make([]byte, int(header.ChunkSize)+cryptTagLen)
	plain := make([]byte, 0, int(header.ChunkSize))
	var lenBuf [4]byte
	for idx := uint32(0); ; idx++ {
		if _, err := io.ReadFull(f, lenBuf[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				// 始终会写结束标记；读不到 = 被截断（不是正常的明文数据结束）。
				return Header{}, fmt.Errorf("%w：缺少结束标记（文件被截断）", ErrCorruptEncryptedBackup)
			}
			return Header{}, fmt.Errorf("读取加密备份失败：%w", err)
		}
		recLen := binary.BigEndian.Uint32(lenBuf[:])
		if recLen < cryptTagLen || recLen > header.ChunkSize+cryptTagLen {
			return Header{}, fmt.Errorf("%w：分块长度 %d 不合法", ErrCorruptEncryptedBackup, recLen)
		}
		if _, err := io.ReadFull(f, sealed[:recLen]); err != nil {
			return Header{}, fmt.Errorf("%w：分块数据不完整", ErrCorruptEncryptedBackup)
		}
		opened, oerr := aead.Open(plain[:0], maskNonce(header.NoncePrefix, idx), sealed[:recLen], chunkAAD(headerRaw, idx))
		if oerr != nil {
			return Header{}, ErrDecryptFailed
		}
		if len(opened) == 0 {
			// 结束标记：后面不允许再有数据（防止在结束标记后拼接垃圾/重放块）。
			var tail [1]byte
			if n, _ := f.Read(tail[:]); n != 0 {
				return Header{}, fmt.Errorf("%w：结束标记后还有多余数据", ErrCorruptEncryptedBackup)
			}
			break
		}
		if _, werr := out.Write(opened); werr != nil {
			return Header{}, fmt.Errorf("写入解密数据失败：%w", werr)
		}
	}
	if err := out.Sync(); err != nil {
		return Header{}, fmt.Errorf("落盘解密数据失败：%w", err)
	}
	if err := out.Close(); err != nil {
		return Header{}, fmt.Errorf("写入解密数据失败：%w", err)
	}
	success = true
	return header, nil
}

// cryptMachineKeyLenForMode 是机器密钥模式要求的 material 长度（32 字节）。
// 单独起这个包装常量只是为了在错误信息里表达「机器密钥」语义，值即 cryptKeyLen。
const cryptMachineKeyLenForMode = cryptKeyLen

// validateKeyMaterial 校验加密所需的密钥材料长度（不打印内容）。
func validateKeyMaterial(mode KeyMode, material []byte) error {
	switch mode {
	case KeyModeMachine:
		if len(material) != cryptKeyLen {
			return fmt.Errorf("%w：机器密钥长度 %d（应为 %d 字节）", ErrMachineKeyInvalid, len(material), cryptKeyLen)
		}
	case KeyModePassphrase:
		if len(material) == 0 {
			return ErrPassphraseRequired
		}
	}
	return nil
}

// deriveFileKey 由「机器主密钥/口令 + 文件 salt」派生文件级 32 字节密钥。
func deriveFileKey(mode KeyMode, material, salt []byte) []byte {
	switch mode {
	case KeyModeMachine:
		// HMAC 当 KDF 用：主密钥保密、salt 每文件随机 → 各文件密钥不同。
		mac := hmac.New(sha256.New, material)
		mac.Write([]byte("arbiter-backup-file-key-v1"))
		mac.Write(salt)
		return mac.Sum(nil)
	default: // KeyModePassphrase
		return pbkdf2SHA256(material, salt, cryptPBKDF2Iterations, cryptKeyLen)
	}
}

// newAEAD 构建 AES-256-GCM。
func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化备份加密算法失败：%w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化备份加密模式失败：%w", err)
	}
	return aead, nil
}

// maskNonce 由 8 字节随机前缀 + 4 字节块序号拼出 12 字节 GCM nonce。
func maskNonce(prefix []byte, idx uint32) []byte {
	nonce := make([]byte, cryptNonceLen)
	copy(nonce, prefix)
	binary.BigEndian.PutUint32(nonce[len(prefix):], idx)
	return nonce
}

// chunkAAD 构造分块附加认证数据：文件头（含 magic/flags/salt/nonce 前缀） + 块序号。
//
// 绑定文件头可以防篡改 flags/盐（否则攻击者可换 salt 让解密走错密钥路径）；
// 绑定块序号可以防乱序/重放。
func chunkAAD(headerRaw []byte, idx uint32) []byte {
	aad := make([]byte, 0, len(headerRaw)+4)
	aad = append(aad, headerRaw...)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], idx)
	aad = append(aad, b[:]...)
	return aad
}

// pbkdf2SHA256 是 RFC 2898 的 PBKDF2-HMAC-SHA256 实现（标准库没有，不引第三方依赖）。
//
// 只用于口令派生文件密钥（输出 32 字节），实现按标准逐块 XOR：
//
//	U1 = HMAC(口令, salt || INT(i))；Uj = HMAC(口令, Uj-1)；T_i = U1 xor U2 xor … xor Uc。
func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	if iterations <= 0 {
		iterations = 1
	}
	if keyLen <= 0 {
		return nil
	}
	hLen := sha256.Size
	numBlocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, numBlocks*hLen)
	var blockIdx [4]byte
	u := make([]byte, 0, hLen)
	t := make([]byte, hLen)
	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac.Write(blockIdx[:])
		u = mac.Sum(u[:0])
		copy(t, u)
		for i := 1; i < iterations; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
