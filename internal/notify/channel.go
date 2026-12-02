package notify

// 通知渠道模型（T42：从「单一微信推送」升级为多渠道框架）。
//
// 本文件只放**不依赖网络/文件**的纯规则：取值域校验、严重级别排序、脱敏视图、
// 配置提示。渠道的持久化在 store.go，发送在 providers*.go，分发在 manager.go。
//
// 安全边界（重要）：
//   - Channel.Config 里可能有 token / webhook URL / SMTP 密码，**只能**落在
//     数据目录的 notify-channels.json 里；绝不出现在 /api/state、日志、审计 detail。
//   - T67 起这些「等同凭据」的配置键在落盘前会被逐个封装（Windows DPAPI 机器范围 /
//     非 Windows AES-GCM 兜底，见 sealed.go）：文件字节被读走也解不出明文；
//     内存视图仍是明文（provider 发送要用），所以不要把 Config 原样回给客户端。
//   - 对外的可公开副本只用 ChannelSummary（本文件），只含 id/type/name/enabled/
//     minSeverity/quietHours/configured/hint。

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Severity 是通知严重级别（渠道可按 MinSeverity 只接收重要通知）。
const (
	SeverityInfo     = "info"
	SeverityWarn     = "warn"
	SeverityCritical = "critical"
)

// MaxChannelIDLen / MaxChannelNameLen 是渠道标识/名称上限（防呆，也防超长字段进审计）。
const (
	MaxChannelIDLen   = 64
	MaxChannelNameLen = 64
)

// ErrChannelNotFound / ErrChannelExists 是渠道存储层的业务错误（调用方映射 404/409）。
var (
	ErrChannelNotFound = errors.New("通知渠道不存在")
	ErrChannelExists   = errors.New("通知渠道已存在")
)

// QuietHours 是渠道级免打扰时段（与全局 quietFrom/quietTo 同一套 HH:MM 语义）。
//
// MuteAll 目前只影响「应用内轻提示」的全局语义；对**外部渠道**而言进入免打扰时段
// 一律不发送（与既有微信推送一致），该字段保留在模型里供前端展示/后续扩展。
type QuietHours struct {
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	MuteAll bool   `json:"muteAll,omitempty"`
}

// Channel 是一个通知渠道（服务端持久化在 data/notify-channels.json）。
type Channel struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"`
	Name        string            `json:"name"`
	Enabled     bool              `json:"enabled"`
	MinSeverity string            `json:"minSeverity"`
	QuietHours  QuietHours        `json:"quietHours"`
	Config      map[string]string `json:"config,omitempty"`
}

// ChannelSummary 是渠道的**可公开副本**：API/前端/state 只能看到这个形状。
//
// 刻意不提供把 Config 序列化出去的捷径：加字段时先想清楚「它算不算密钥」。
type ChannelSummary struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	Name        string     `json:"name"`
	Enabled     bool       `json:"enabled"`
	MinSeverity string     `json:"minSeverity"`
	QuietHours  QuietHours `json:"quietHours"`
	// Configured 表示「必需配置已填且能通过校验」，前端据此提示未完成配置的渠道。
	Configured bool `json:"configured"`
	// Hint 是核对用提示（主机名 / token 末 4 位），不含完整密钥。
	Hint string `json:"hint,omitempty"`
}

// ValidSeverity 判断严重级别是否合法（大小写不敏感，空串视为未设置）。
func ValidSeverity(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", SeverityInfo, SeverityWarn, SeverityCritical:
		return true
	}
	return false
}

// NormalizeSeverity 归一化严重级别：空串/未知值一律退回 info（未知值在写入前已被
// ValidateChannel 拦掉；这里是发送路径的兜底，宁可当 info 也不要丢消息）。
func NormalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SeverityWarn:
		return SeverityWarn
	case SeverityCritical:
		return SeverityCritical
	default:
		return SeverityInfo
	}
}

// SeverityRank 返回严重级别的可比较秩（info=1 / warn=2 / critical=3；未知=0）。
func SeverityRank(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SeverityInfo:
		return 1
	case SeverityWarn:
		return 2
	case SeverityCritical:
		return 3
	}
	return 0
}

// ValidateQuietHours 校验渠道级免打扰时段，返回规范化后的值。
//
// 语义与全局通知一致（见 ValidateQuietRange）：两端都空 = 不启用；只填一端 = 非法。
func (q QuietHours) Validate() (QuietHours, error) {
	from, to, err := ValidateQuietRange(q.From, q.To)
	if err != nil {
		return QuietHours{}, err
	}
	return QuietHours{From: from, To: to, MuteAll: q.MuteAll}, nil
}

// Active 判断 now 是否落在该渠道的免打扰时段内。
func (q QuietHours) Active(now time.Time) bool {
	return InQuietHours(q.From, q.To, now)
}

// ValidateChannelID 校验渠道 id：小写字母/数字开头，其余允许 . _ -，最长 64。
//
// 不允许大写与空格是为了让 id 能安全地出现在 URL 路径、审计 detail 和文件名里。
func ValidateChannelID(id string) error {
	if id == "" {
		return errors.New("渠道 id 不能为空")
	}
	if len(id) > MaxChannelIDLen {
		return fmt.Errorf("渠道 id 太长（上限 %d 字符）", MaxChannelIDLen)
	}
	for i, r := range id {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
		if i > 0 {
			ok = ok || r == '-' || r == '_' || r == '.'
		}
		if !ok {
			return errors.New("渠道 id 只能用小写字母、数字与 . _ -（不能以符号开头）")
		}
	}
	return nil
}

// NewChannelID 生成一个随机渠道 id（ch- + 8 个 hex 字符）。
func NewChannelID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 随机源不可用时退回时间戳：id 只用于本机标识，不承担安全职责。
		return fmt.Sprintf("ch-%08x", time.Now().UnixNano()&0xffffffff)
	}
	return "ch-" + hex.EncodeToString(b[:])
}

// Validate 校验并规范化渠道：类型必须已实现、名称/id 合法、严重级别合法、免打扰合法，
// 且 Config 能通过对应 provider 的校验。
//
// 返回规范化后的副本（Type 小写、严重级别归一、免打扰格式统一、空配置转 nil）。
// 错误文本**只描述字段问题**，绝不回显配置值（值可能是 token）。
func (c Channel) Validate() (Channel, error) {
	out, err := c.normalize()
	if err != nil {
		return Channel{}, err
	}
	provider, ok := ProviderFor(out.Type)
	if !ok {
		return Channel{}, fmt.Errorf("不支持的通知渠道类型 %q（支持：%s）", out.Type, strings.Join(SupportedTypes(), " / "))
	}
	if err := provider.Validate(normalizeConfig(out.Config)); err != nil {
		return Channel{}, err
	}
	return out, nil
}

// normalize 做字段归一化与基础校验（不含 provider 的配置完整性校验）。
//
// 拆出来的原因（T53）：环境变量可以只给密钥（文件里没有该字段），此时文件配置
// 自身过不了 provider.Validate，但它**加上 env 注入后是完整的**。管理 API 的更新
// 需要「用有效配置判定能不能存、但只落盘文件配置」，所以把归一化与完整性校验拆开。
func (c Channel) normalize() (Channel, error) {
	out := c
	out.Type = strings.ToLower(strings.TrimSpace(c.Type))
	out.Name = strings.TrimSpace(c.Name)
	out.MinSeverity = NormalizeSeverity(c.MinSeverity)
	if err := ValidateChannelID(out.ID); err != nil {
		return Channel{}, err
	}
	if out.Name == "" {
		return Channel{}, errors.New("渠道名称不能为空")
	}
	if len([]rune(out.Name)) > MaxChannelNameLen {
		return Channel{}, fmt.Errorf("渠道名称太长（上限 %d 字符）", MaxChannelNameLen)
	}
	if !ValidSeverity(c.MinSeverity) {
		return Channel{}, errors.New("minSeverity 只能是 info / warn / critical")
	}
	quiet, err := c.QuietHours.Validate()
	if err != nil {
		return Channel{}, err
	}
	out.QuietHours = quiet

	if out.Config == nil {
		out.Config = map[string]string{}
	}
	cfg := make(map[string]string, len(out.Config))
	for k, v := range out.Config {
		key := strings.TrimSpace(strings.ToLower(k))
		cfg[key] = strings.TrimSpace(v)
	}
	// type 里可能内嵌 preset（如 type=wecom）：把手写 preset 收敛到同一份配置。
	if preset := strings.ToLower(strings.TrimSpace(cfg["preset"])); preset != "" {
		if err := ensurePresetMatchesType(out.Type, preset); err != nil {
			return Channel{}, err
		}
	}
	out.Config = cfg
	return out, nil
}

// Summary 生成渠道的可公开副本（脱敏）。
func (c Channel) Summary() ChannelSummary {
	provider, ok := ProviderFor(c.Type)
	configured := false
	if ok {
		configured = provider.Validate(normalizeConfig(c.Config)) == nil
	}
	return ChannelSummary{
		ID:          c.ID,
		Type:        c.Type,
		Name:        c.Name,
		Enabled:     c.Enabled,
		MinSeverity: NormalizeSeverity(c.MinSeverity),
		QuietHours:  c.QuietHours,
		Configured:  configured,
		Hint:        channelHint(c),
	}
}

// ChannelSummaries 批量转可公开副本（保持顺序）。
func ChannelSummaries(channels []Channel) []ChannelSummary {
	out := make([]ChannelSummary, 0, len(channels))
	for _, ch := range channels {
		out = append(out, ch.Summary())
	}
	return out
}

// normalizeConfig 统一配置键的小写/去空格（Summary / Validate / Send 共用）。
func normalizeConfig(cfg map[string]string) map[string]string {
	out := make(map[string]string, len(cfg))
	for k, v := range cfg {
		out[strings.TrimSpace(strings.ToLower(k))] = strings.TrimSpace(v)
	}
	return out
}

// channelHint 生成核对提示：URL 类给主机名（+ 路径末段末 4 位），token 类给末 4 位。
//
// 只用于「用户核对配的是哪一条」，不足以还原密钥；宁可少给也不多给。
func channelHint(c Channel) string {
	cfg := normalizeConfig(c.Config)
	switch canonicalType(c.Type) {
	case "serverchan", "webhook":
		if hint := urlHint(cfg["url"]); hint != "" {
			return hint
		}
	case "smtp":
		host := cfg["host"]
		if host != "" {
			if port := cfg["port"]; port != "" {
				return host + ":" + port
			}
			return host
		}
	case "pushplus":
		return secretHint(cfg["token"])
	case "ntfy":
		if host := urlHost(cfg["server"]); host != "" {
			if topic := cfg["topic"]; topic != "" {
				return host + "/" + maskTail(topic)
			}
			return host
		}
	case "gotify":
		return urlHost(cfg["server"])
	case "bark":
		if host := urlHost(cfg["server"]); host != "" {
			if key := cfg["key"]; key != "" {
				return host + secretHint(key)
			}
			return host
		}
	case "telegram":
		return "bot" + secretHint(cfg["bottoken"])
	case "huaweipush":
		// appId 是公开的应用标识（会出现在推送 URL 路径里），可用来核对是哪个 AGC 应用；
		// appSecret / deviceToken 一律不出现。
		if appID := cfg["appid"]; appID != "" {
			return "appId " + appID
		}
	}
	return ""
}

// canonicalType 把类型别名映射到 provider 实现名：webhook 预设名都归到 webhook。
func canonicalType(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "wecom", "dingtalk", "feishu", "slack", "discord":
		return "webhook"
	}
	return strings.ToLower(strings.TrimSpace(typ))
}

// urlHint 返回 URL 的「主机名 + 路径末段末 4 位」提示；解析失败返回 "…"（不泄漏原值）。
func urlHint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "…"
	}
	hint := u.Hostname()
	path := strings.Trim(u.Path, "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		path = path[i+1:]
	}
	path = strings.TrimSuffix(path, ".send")
	if path != "" {
		hint += "…" + tailRunes(path, 4)
	}
	return hint
}

// urlHost 只返回主机名（解析失败/空返回 ""）。
func urlHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// secretHint 返回密钥的「前导省略号 + 末 4 位」；太短的值只给 "…"。
func secretHint(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	if len([]rune(secret)) <= 4 {
		return "…"
	}
	return "…" + tailRunes(secret, 4)
}

// maskTail 返回「… + 末 4 位」（与 secretHint 同形，语义上用于非密钥标识）。
func maskTail(v string) string { return secretHint(v) }

// tailRunes 取末尾 n 个字符（不切坏多字节字符）。
func tailRunes(s string, n int) string {
	r := []rune(s)
	if n <= 0 || len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
