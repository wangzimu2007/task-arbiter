package notify

// 渠道持久化（T42）：data/notify-channels.json。
//
// 为什么单独一个文件而不是塞进 core.Settings / SQLite：
//   - 渠道配置含密钥（token / SMTP 密码 / webhook URL），需要和「业务状态」分开管理，
//     写坏一个渠道不应影响调度库；
//   - 文件在数据目录（T37 已收紧 ACL），密钥只有服务端进程读得到；
//   - 原子写（临时文件 + rename）保证崩溃时不会留下半份 JSON。
//
// 并发：ChannelStore 内部一把 mutex 串行化「读-改-写」，管理 API 不会互相覆盖。
// 迁移：启动时若 legacy settings.notifyWechatURL 非空且渠道文件不存在，自动建一条
// serverchan 渠道（幂等：文件一旦存在就不再迁移）。
//
// T67（静态加密）：秘密字段（url/token/SMTP 密码/…，见 sealed.go）**写盘前逐个封装**，
// 读盘时解封；读到旧明文文件时一次性迁移回写（幂等）。加密在 secretfile 包里实现，
// Windows 用 DPAPI 机器作用域，非 Windows 用 AES-GCM 本机 keyfile 兜底。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

const (
	// ChannelsFileName 是渠道配置文件名（相对数据目录）。
	ChannelsFileName = "notify-channels.json"
	// channelsSchemaVersion 是文件结构版本（为以后字段迁移留位）。
	channelsSchemaVersion = 1
	// LegacyChannelID / LegacyChannelName 是 legacy 微信 URL 迁移出的渠道。
	LegacyChannelID   = "serverchan-legacy"
	LegacyChannelName = "微信（Server酱）"
)

// channelsFile 是 notify-channels.json 的磁盘结构。
type channelsFile struct {
	Version  int       `json:"version"`
	Channels []Channel `json:"channels"`
}

// ChannelStore 是渠道配置的并发安全存储（懒加载 + 原子写）。
type ChannelStore struct {
	mu       sync.Mutex
	path     string
	channels []Channel
	loaded   bool
	// exists 记录最近一次加载时文件是否存在：迁移逻辑靠它判断「有没有渠道文件」。
	exists bool
}

// NewChannelStore 创建渠道存储（path 通常为 <数据目录>/notify-channels.json）。
func NewChannelStore(path string) *ChannelStore {
	return &ChannelStore{path: path}
}

// Path 返回渠道文件路径（只用于日志/测试，不要把内容打出去）。
func (s *ChannelStore) Path() string { return s.path }

// List 返回当前渠道列表的副本（懒加载；文件不存在视为空列表）。
func (s *ChannelStore) List() ([]Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	return cloneChannels(s.channels), nil
}

// Get 按 id 取渠道。
func (s *ChannelStore) Get(id string) (Channel, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return Channel{}, false, err
	}
	for _, ch := range s.channels {
		if ch.ID == id {
			return cloneChannel(ch), true, nil
		}
	}
	return Channel{}, false, nil
}

// Create 新建渠道：id 已存在返回 ErrChannelExists，校验失败返回字段错误。
func (s *ChannelStore) Create(ch Channel) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return Channel{}, err
	}
	normalized, err := ch.Validate()
	if err != nil {
		return Channel{}, err
	}
	for _, existing := range s.channels {
		if existing.ID == normalized.ID {
			return Channel{}, ErrChannelExists
		}
	}
	next := append(cloneChannels(s.channels), normalized)
	if err := s.saveLocked(next); err != nil {
		return Channel{}, err
	}
	return cloneChannel(normalized), nil
}

// Update 更新渠道：不存在返回 ErrChannelNotFound。
func (s *ChannelStore) Update(ch Channel) (Channel, error) {
	return s.updateWith(ch, func(c Channel) (Channel, error) { return c.Validate() })
}

// UpdateAllowingEnvSecrets 更新渠道，但完整性校验允许「环境变量补齐密钥」（T53）。
//
// 语义：文件配置本身不完整（例如 token 只在 ARBITER_NOTIFY_SECRET_* 里）时，
// 用「环境变量注入后的有效配置」做 provider 校验；通过后**只落盘文件配置**
// （不含环境变量值）—— 这样 env-only 密钥的渠道也能在管理 API 里改名字/地址，
// 又不会把密钥写进 notify-channels.json。
func (s *ChannelStore) UpdateAllowingEnvSecrets(ch Channel) (Channel, error) {
	return s.updateWith(ch, func(c Channel) (Channel, error) {
		normalized, err := c.normalize()
		if err != nil {
			return Channel{}, err
		}
		provider, ok := ProviderFor(normalized.Type)
		if !ok {
			return Channel{}, fmt.Errorf("不支持的通知渠道类型 %q（支持：%s）",
				normalized.Type, strings.Join(SupportedTypes(), " / "))
		}
		rawErr := provider.Validate(normalizeConfig(normalized.Config))
		if rawErr == nil {
			return normalized, nil
		}
		// 文件配置不全：用 env 注入后的有效配置再判一次（错误仍按文件字段报）。
		if effErr := provider.Validate(normalizeConfig(ApplyEnvSecrets(normalized).Config)); effErr != nil {
			return Channel{}, rawErr
		}
		return normalized, nil
	})
}

// updateWith 是 Update/UpdateAllowingEnvSecrets 的共同实现：加载 → 归一化/校验 → 落盘。
func (s *ChannelStore) updateWith(ch Channel, prepare func(Channel) (Channel, error)) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return Channel{}, err
	}
	normalized, err := prepare(ch)
	if err != nil {
		return Channel{}, err
	}
	found := false
	next := make([]Channel, 0, len(s.channels))
	for _, existing := range s.channels {
		if existing.ID == normalized.ID {
			next = append(next, normalized)
			found = true
			continue
		}
		next = append(next, cloneChannel(existing))
	}
	if !found {
		return Channel{}, ErrChannelNotFound
	}
	if err := s.saveLocked(next); err != nil {
		return Channel{}, err
	}
	return cloneChannel(normalized), nil
}

// Delete 删除渠道：返回是否真的删掉了。
func (s *ChannelStore) Delete(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return false, err
	}
	next := make([]Channel, 0, len(s.channels))
	removed := false
	for _, existing := range s.channels {
		if existing.ID == id {
			removed = true
			continue
		}
		next = append(next, cloneChannel(existing))
	}
	if !removed {
		return false, nil
	}
	if err := s.saveLocked(next); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureLegacyWechat 在「渠道文件不存在 + legacy URL 非空」时自动建一条 serverchan 渠道。
//
// 幂等：文件存在（即使 channels 是空数组）就不再迁移 —— 用户清空渠道是明确意图，
// 不能在下次启动又把 legacy URL 塞回来。
//
// 返回 (迁移出的渠道, 是否发生迁移, 错误)。
func (s *ChannelStore) EnsureLegacyWechat(legacyURL string) (Channel, bool, error) {
	legacyURL = strings.TrimSpace(legacyURL)
	if legacyURL == "" {
		return Channel{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		// 文件损坏时**不覆盖**（可能有人手工改坏，覆盖会丢配置），交给调用方记日志。
		return Channel{}, false, err
	}
	if s.exists {
		return Channel{}, false, nil
	}
	ch := Channel{
		ID:          LegacyChannelID,
		Type:        "serverchan",
		Name:        LegacyChannelName,
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      map[string]string{"url": legacyURL},
	}
	normalized, err := ch.Validate()
	if err != nil {
		return Channel{}, false, err
	}
	if err := s.saveLocked([]Channel{normalized}); err != nil {
		return Channel{}, false, err
	}
	return cloneChannel(normalized), true, nil
}

// HasFile 返回渠道文件是否存在（不加载内容；错误时按不存在处理）。
func (s *ChannelStore) HasFile() bool {
	_, err := os.Stat(s.path)
	return err == nil
}

// loadLocked 懒加载文件（调用方已持锁）。
//
// 只有「读成功」或「文件不存在」才把 loaded 置 true：解析失败时保持未加载状态，
// 后续调用会继续报同一个错，绝不会因为一次读失败就当成空列表去覆盖文件。
func (s *ChannelStore) loadLocked() error {
	if s.loaded {
		return nil
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.channels = nil
			s.exists = false
			s.loaded = true
			return nil
		}
		return fmt.Errorf("读取渠道配置文件失败：%v", err)
	}
	var f channelsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("渠道配置文件不是合法 JSON（请检查 %s）", filepath.Base(s.path))
	}
	// 迁移判定必须用**磁盘视图**（f.Channels 还是封装值/原始字符串）；内存视图是
	// 解封后的明文，拿它判定会让每次启动都重封一遍文件（幂等性被破坏）。
	needsMigration := countPlaintextSecretFields(f.Channels)
	// T67：解封秘密字段（旧明文原样返回，交给下面的迁移逻辑）。
	channels := make([]Channel, 0, len(f.Channels))
	for _, ch := range f.Channels {
		opened, err := unsealChannelSecrets(ch)
		if err != nil {
			// 换机器/换用户/密文损坏都会走到这里：明确报错而不是当成「未配置」，
			// 否则用户会看到渠道「配置不完整」却找不到原因。
			return fmt.Errorf("渠道配置文件里的密钥无法解封（请检查是否换了机器/用户，或重新录入渠道密钥）：%w", err)
		}
		channels = append(channels, opened)
	}
	s.channels = channels
	s.exists = true
	s.loaded = true
	// 旧明文一次性迁移：没有待迁移字段时不会写盘（幂等）。
	s.migratePlaintextSecretsLocked(needsMigration)
	return nil
}

// saveLocked 原子写整份渠道文件（调用方已持锁）。
//
// T67：秘密字段必须先封装成功才允许写盘 —— 封装失败直接报错并放弃本次写入，
// **绝不**退回明文（那会让「文件里没有明文密钥」的承诺失效）。
func (s *ChannelStore) saveLocked(channels []Channel) error {
	sealed := make([]Channel, 0, len(channels))
	for _, ch := range channels {
		one, err := sealChannelSecrets(ch)
		if err != nil {
			return fmt.Errorf("写入渠道配置文件已中止（密钥封装失败，拒绝明文落盘）：%w", err)
		}
		sealed = append(sealed, one)
	}
	f := channelsFile{Version: channelsSchemaVersion, Channels: sealed}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化渠道配置失败：%v", err)
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(s.path, raw, 0o600); err != nil {
		return fmt.Errorf("写入渠道配置文件失败：%v", err)
	}
	// T60/T67 纵深防御：ACL 是外层（挡住普通交互用户），DPAPI/本机加密是内层
	// （挡住同身份进程与整盘拷贝）。ACL 收紧失败不改写盘结果，只记日志。
	if herr := secretfile.HardenSecretFile(s.path); herr != nil {
		log.Printf("警告：收紧通知渠道文件 ACL 失败（不影响功能，密钥仍已加密封装）：%v", herr)
	}
	s.channels = cloneChannels(channels)
	s.exists = true
	return nil
}

// writeFileAtomic 原子写文件：同目录临时文件 → fsync → rename。
//
// 与 apibase.WriteFileAtomic 同一套语义，但 notify 包不能反向依赖 apibase（会成环），
// 所以这里保留一份等价实现（只多一个显式权限参数）。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".notify-*.tmp")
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

// cloneChannels 深拷贝渠道切片（含 Config map），避免调用方改到存储内部状态。
func cloneChannels(in []Channel) []Channel {
	if in == nil {
		return nil
	}
	out := make([]Channel, len(in))
	for i, ch := range in {
		out[i] = cloneChannel(ch)
	}
	return out
}

// cloneChannel 深拷贝单个渠道。
func cloneChannel(ch Channel) Channel {
	out := ch
	if ch.Config != nil {
		out.Config = make(map[string]string, len(ch.Config))
		for k, v := range ch.Config {
			out.Config[k] = v
		}
	}
	return out
}
