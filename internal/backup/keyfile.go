package backup

// T50：机器备份密钥（data\backup-key.bin）。
//
// 设计：
//   - **首次加密时惰性创建**：32 字节 crypto/rand 随机数，O_CREATE|O_EXCL 原子创建，
//     文件权限 0600，再按 T60 秘密文件规则收紧 ACL（SYSTEM/Administrators F，
//     Users 不可读；见 internal/secretfile）。ACL 收紧失败只记日志不拦备份——与
//     lan-token.txt / force-kill-auth.json 同一套既有约定，管理员可用
//     scripts\harden-data-acl.ps1 补收紧；
//   - **T67：落盘内容改成 DPAPI 机器作用域密文**（`arbiter-secret:v1:dpapim:...`）。
//     原因是这个文件就是「备份的解密钥匙」：只靠 ACL 的话，读得到数据目录的身份
//     （管理员/备份工具/被注入进程）拿走它就能解开全部机器密钥模式的备份；包一层
//     DPAPI 后文件字节离开这台机器/这个系统就解不开。代价必须写进文档：
//     **机器密钥模式 = 本机恢复**；跨机/长期离线请用口令模式（口令模式不经过
//     机器密钥，完全不受影响）；
//   - **兼容旧明文并就地迁移**：升级前留下的 32 字节裸密钥仍能读（否则升级后旧加密
//     备份全废）。读到裸密钥时就地封装回写：临时文件 → 自检解封 → rename，任一步
//     失败都保留原文件（本次仍用读到的密钥，不影响解密）。幂等：第二次读到的是
//     封装值，不会再迁移；
//   - **绝不外泄**：密钥内容不进日志、不进 /api/state、不进审计、不进任何错误文本；
//     错误只描述「缺失/长度不对/解封失败」；
//   - **缺失时不重新生成**：恢复/解密路径只读取、不创建。若机器密钥丢失，加密备份
//     无法解密（这是加密的本来语义，文档必须明确警告），绝不能悄悄生成新密钥让用户
//     误以为恢复成功；
//   - **并发安全**：同一个 Manager 内用 keyMu 串行化「读/创建」；服务是单写者
//     （T75），不存在多进程同时创建的正常路径。

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

const (
	// MachineKeyFileName 是机器备份密钥文件名（放在数据目录根下，与 arbiter.db 同级）。
	// scripts\check-data-acl.ps1 / harden-data-acl.ps1 的 T60 秘密文件清单已包含它。
	MachineKeyFileName = "backup-key.bin"
	// MachineKeyLen 是机器密钥长度（AES-256 主密钥）；与**落盘文件长度**无关：
	// T67 起文件里是 DPAPI 密文文本，解封后才是这 32 字节。
	MachineKeyLen = 32
)

var (
	// ErrMachineKeyMissing 表示机器备份密钥文件不存在，无法解密「机器密钥模式」的备份。
	ErrMachineKeyMissing = errors.New("机器备份密钥缺失，无法解密该备份")
	// ErrMachineKeyInvalid 表示机器备份密钥文件存在但内容不是 32 字节裸密钥、
	// 也不是可解封的 DPAPI 密文。**不会**自动重建（重建会让所有旧加密备份永久无法解密）。
	ErrMachineKeyInvalid = errors.New("机器备份密钥文件损坏（应为 32 字节密钥或 DPAPI 封装密文）")
)

// EncryptOptions 控制一次备份/导出的加密方式。
//
// Passphrase 为空 = 按 settings.backupEncrypted 决定：开（默认）→ 用机器密钥加密，
// 关 → 明文；非空 = **强制口令加密**（即使设置里关掉也加密），用于导出到别的机器/
// 长期离线保存——换机器后只要记住口令就能恢复。
type EncryptOptions struct {
	// Passphrase 是用户口令（UTF-8 明文，只在本次请求内使用，绝不落盘/记日志）。
	Passphrase string
}

// encChoice 是一次加密决策的结果（机器密钥已加载 / 口令已就绪 / 明文）。
type encChoice struct {
	// Encrypted 为 false 表示本次不加密（设置关闭且没给口令）。
	Encrypted bool
	Mode      KeyMode
	Material  []byte
}

// MachineKeyPath 返回机器备份密钥文件路径（<数据目录>\backup-key.bin）。
func (m *Manager) MachineKeyPath() string {
	return filepath.Join(m.dataDir(), MachineKeyFileName)
}

// LoadMachineKey 读取 dataDir 下的机器备份密钥（只读，不创建）。
//
// T67 起文件内容可能是 DPAPI 封装文本（也可能还是升级前的 32 字节裸密钥，读到会
// 尽力就地迁移）；两种形态都返回**逻辑 32 字节主密钥**。给 CLI（arbiter backup
// decrypt）与恢复路径用：密钥不存在时返回 ErrMachineKeyMissing，内容不合法返回
// ErrMachineKeyInvalid；错误文本不含密钥内容。
func LoadMachineKey(dataDir string) ([]byte, error) {
	return readMachineKeyFile(filepath.Join(strings.TrimSpace(dataDir), MachineKeyFileName))
}

// readMachineKeyFile 读取并校验机器密钥文件（不创建）。
//
// 两种合法形态：
//   - T67 之后：`arbiter-secret:v1:...` 封装文本，解封后必须是 MachineKeyLen 字节；
//   - 旧明文：恰好 MachineKeyLen 字节的裸随机密钥（读到时就地迁移成封装值）。
//
// 裸密钥**不做 TrimSpace 判定**：32 字节随机密钥有可能以空格/换行/tab 开头或结尾
// （约 3% 概率），trim 会把密钥改坏；只按「原始长度恰好 32」识别。
func readMachineKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 审计：path 由 MachineKeyPath() 拼出（数据目录/backup-key.bin 固定名）或来自 LoadMachineKey 的 -data-dir，非请求输入
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w：%s", ErrMachineKeyMissing, path)
		}
		return nil, fmt.Errorf("读取机器备份密钥失败：%w", err)
	}
	if sealed := strings.TrimSpace(string(raw)); secretfile.IsSealed(sealed) {
		plain, openErr := secretfile.Open(sealed)
		if openErr != nil {
			// 换机器/换系统用户/文件被改都会走到这里；不重新生成（否则旧备份全废）。
			return nil, fmt.Errorf("%w：%s（DPAPI 密文解封失败：可能换了机器/用户，或文件已损坏）", ErrMachineKeyInvalid, path)
		}
		if len(plain) != MachineKeyLen {
			return nil, fmt.Errorf("%w：%s（解封后 %d 字节，应为 %d）", ErrMachineKeyInvalid, path, len(plain), MachineKeyLen)
		}
		return plain, nil
	}
	if len(raw) == MachineKeyLen {
		// 旧明文兼容：先在本次使用它，再尽力就地迁移（迁移失败不影响本次解密）。
		migrateLegacyMachineKeyFile(path, raw)
		return raw, nil
	}
	return nil, fmt.Errorf("%w：%s（实际 %d 字节，应为 %d 字节裸密钥或 DPAPI 封装文本）",
		ErrMachineKeyInvalid, path, len(raw), MachineKeyLen)
}

// migrateLegacyMachineKeyFile 把旧明文 32 字节密钥就地封装成 DPAPI 密文。
//
// 顺序刻意是「先封装 + 自检解封 → 再原子替换」：自检失败或写盘失败时原文件原样保留，
// 绝不出现「密钥文件被改成解不开的内容」。幂等由调用方判定（只有裸 32 字节才走到这里）。
// ACL/日志失败都不影响密钥可用性。
func migrateLegacyMachineKeyFile(path string, key []byte) {
	sealed, err := secretfile.Seal(key)
	if err != nil {
		// 平台不支持（如非 Windows 兜底不可用）或随机源故障：保留明文继续用，
		// 下次服务运行再试；不拦备份/恢复。
		log.Printf("警告：备份机器密钥暂未能就地封装（继续使用明文密钥，不影响加密/恢复）：%v", err)
		return
	}
	back, err := secretfile.Open(sealed)
	if err != nil || !bytes.Equal(back, key) {
		log.Printf("警告：备份机器密钥封装自检失败，保留原明文文件（不影响加密/恢复）")
		return
	}
	if err := writeFileAtomicMode(path, []byte(sealed+"\n"), 0o600); err != nil {
		log.Printf("警告：备份机器密钥就地封装写盘失败，保留原明文文件（不影响加密/恢复）：%v", err)
		return
	}
	if herr := secretfile.HardenSecretFile(path); herr != nil {
		log.Printf("警告：收紧备份机器密钥 ACL 失败（建议运行 scripts\\harden-data-acl.ps1）：%v", herr)
	}
	// 只记路径与结论：不含密钥、不含密文。
	log.Printf("备份机器密钥已就地封装为 DPAPI 机器作用域密文：%s（此后仅本机可恢复；跨机请用口令模式）", path)
}

// writeFileAtomicMode 原子写文件：同目录临时文件 → fsync → rename，并设置权限。
func writeFileAtomicMode(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".backup-key-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// machineKey 返回机器主密钥；create=true 时文件不存在就生成。
//
// 加密（快照/导出）用 create=true；解密/恢复必须 create=false —— 密钥缺失时明确
// 报错，绝不生成新密钥（否则旧备份永远解不开，还会掩盖问题）。
func (m *Manager) machineKey(create bool) ([]byte, error) {
	m.keyMu.Lock()
	defer m.keyMu.Unlock()
	path := m.MachineKeyPath()
	key, err := readMachineKeyFile(path)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, ErrMachineKeyMissing) || !create {
		return nil, err
	}
	return createMachineKeyFile(path)
}

// createMachineKeyFile 原子创建机器密钥文件（32B 随机）并立刻封装，再收紧 ACL。
//
// 落盘的是 `arbiter-secret:v1:...` 封装文本而不是裸密钥：即使文件被拷走/被读到，
// 也解不开（DPAPI 机器作用域）。封装失败直接放弃创建（绝不退回明文落盘）。
func createMachineKeyFile(path string) ([]byte, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("创建数据目录失败：%w", err)
		}
	}
	key := make([]byte, MachineKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成机器备份密钥失败：%w", err)
	}
	sealed, err := secretfile.Seal(key)
	if err != nil {
		return nil, fmt.Errorf("封装机器备份密钥失败（拒绝明文落盘）：%w", err)
	}
	payload := []byte(sealed + "\n")
	// O_EXCL：并发/重复调用不会覆盖已有密钥（覆盖 = 旧加密备份全部报废）。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // 审计：path 仅由 MachineKeyPath() 给出（数据目录/backup-key.bin 固定名），O_EXCL 创建，非请求输入
	if err != nil {
		if os.IsExist(err) {
			// 防御性分支：调用方持 keyMu 时不会走到；读到别人刚建好的那份即可。
			return readMachineKeyFile(path)
		}
		return nil, fmt.Errorf("创建机器备份密钥文件失败：%w", err)
	}
	fail := func(format string, args ...any) ([]byte, error) {
		_ = f.Close()
		_ = os.Remove(path) // 半成品密钥文件不留在数据目录
		return nil, fmt.Errorf(format, args...)
	}
	if _, err := f.Write(payload); err != nil {
		return fail("写入机器备份密钥失败：%w", err)
	}
	if err := f.Sync(); err != nil {
		return fail("落盘机器备份密钥失败：%w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("关闭机器备份密钥文件失败：%w", err)
	}
	_ = os.Chmod(path, 0o600) // Windows 上主要靠 DACL；POSIX 生效
	// T60：秘密文件 ACL —— SYSTEM/Administrators F，Users 不可读。
	// 收紧失败只记日志（与既有秘密文件一致），但绝不影响「密钥已可用」这个事实。
	if herr := secretfile.HardenSecretFile(path); herr != nil {
		log.Printf("警告：收紧备份机器密钥 ACL 失败（密钥仍按 0600 使用；建议管理员运行 scripts\\harden-data-acl.ps1）：%v", herr)
	}
	log.Printf("已生成备份机器密钥：%s（%d 字节，DPAPI 机器作用域封装；仅本机可恢复，跨机请用口令模式）",
		path, MachineKeyLen)
	return key, nil
}

// encryptionChoice 决定本次备份/导出是否加密、用哪种密钥。
//
// 优先级：显式口令 > settings.backupEncrypted。
// 该函数可能创建机器密钥文件（首次加密），错误文本不含密钥。
func (m *Manager) encryptionChoice(opts EncryptOptions) (encChoice, error) {
	if strings.TrimSpace(opts.Passphrase) != "" {
		// 显式口令：强制加密（跨机恢复场景，不受本机设置影响）。
		return encChoice{Encrypted: true, Mode: KeyModePassphrase, Material: []byte(opts.Passphrase)}, nil
	}
	settings, err := m.DB.Settings()
	if err != nil {
		return encChoice{}, fmt.Errorf("读取备份加密设置失败：%w", err)
	}
	if !settings.EffectiveBackupEncrypted() {
		return encChoice{}, nil
	}
	key, err := m.machineKey(true)
	if err != nil {
		return encChoice{}, err
	}
	return encChoice{Encrypted: true, Mode: KeyModeMachine, Material: key}, nil
}
