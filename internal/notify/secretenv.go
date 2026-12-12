package notify

// 通知渠道密钥的环境变量注入（T53）。
//
// 背景：渠道配置（token / webhook URL / SMTP 密码）默认落在
// <数据目录>/notify-channels.json。T37/T60 用 ACL 收紧了文件读权限，T67 起密钥字段
// 又加了一层静态加密（见 sealed.go + internal/secretfile）；但在无人值守/CI/临时实例
// 场景，仍然可能不想把密钥落进文件。本文件提供一条**只读注入通道**：环境变量优先于
// 文件，且绝不会把环境变量值写回文件。
//
// 命名约定（大小写不敏感，但环境变量名统一大写）：
//
//	ARBITER_NOTIFY_SECRET_<CHANNEL_ID>_<CONFIG_KEY>
//
// 其中 CHANNEL_ID 把非字母数字字符（如 '-' '.'）换成 '_'，CONFIG_KEY 是 provider
// 的配置键（url/token/bottoken/pass/...，见各 provider 的 Validate 白名单）。
//
// 例：渠道 id=ch-ab12cd34、类型=pushplus、想注入 token：
//
//	set ARBITER_NOTIFY_SECRET_CH_AB12CD34_TOKEN=xxxx
//
// 优先级（文档 docs/OPERATIONS.md / docs/NOTIFICATIONS.md 写清）：
//
//	环境变量 > notify-channels.json 里的加密封装值（T67：DPAPI 机器范围）
//
// 安全影响：
//   - 环境变量值不落盘、不进日志/审计/API 响应；只在发送与「已配置」判定时使用；
//   - 环境变量对能读服务进程环境的身份可见（管理员/同会话进程），不是比文件更强的
//     隔离手段，只是换了一条注入通道；
//   - 管理 API（新增/编辑/删除渠道）仍然只改文件：环境变量注入的字段在 UI 里可能显示
//     「未配置」，这是预期行为（环境变量是运维侧覆盖，不是渠道存储的一部分）。

import (
	"os"
	"strings"
)

// EnvSecretPrefix 是渠道密钥环境变量的公共前缀。
const EnvSecretPrefix = "ARBITER_NOTIFY_SECRET_" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据

// envSecretPrefixForChannel 返回某个渠道的环境变量前缀（末尾带下划线）。
//
// 渠道 id 已由 ValidateChannelID 限制为小写字母/数字/. _ -，这里统一转大写并
// 把非字母数字换成 '_'，例如 ch-ab12cd34 → ARBITER_NOTIFY_SECRET_CH_AB12CD34_。
func envSecretPrefixForChannel(id string) string {
	var b strings.Builder
	b.WriteString(EnvSecretPrefix)
	for _, r := range strings.ToUpper(strings.TrimSpace(id)) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	b.WriteByte('_')
	return b.String()
}

// ApplyEnvSecrets 返回「环境变量覆盖后」的渠道副本（不改入参、不写文件）。
//
// 只覆盖 provider 配置文件里已有的同名键或环境变量显式给出的键；空值视为未设置
// （避免误把空环境变量当「清空密钥」）。未知键由 provider.Validate 的键白名单拒绝。
func ApplyEnvSecrets(ch Channel) Channel {
	prefix := envSecretPrefixForChannel(ch.ID)
	if ch.ID == "" || prefix == EnvSecretPrefix {
		return ch
	}
	overrides := make(map[string]string)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, prefix) {
			continue
		}
		rest := kv[len(prefix):]
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rest[:eq]))
		value := rest[eq+1:]
		if key == "" || strings.TrimSpace(value) == "" {
			continue
		}
		overrides[key] = value
	}
	if len(overrides) == 0 {
		return ch
	}
	out := ch
	out.Config = make(map[string]string, len(ch.Config)+len(overrides))
	for k, v := range ch.Config {
		out.Config[k] = v
	}
	for k, v := range overrides {
		out.Config[k] = v
	}
	return out
}

// ChannelsWithEnvSecrets 对渠道列表逐个应用环境变量覆盖（保持顺序）。
func ChannelsWithEnvSecrets(in []Channel) []Channel {
	if len(in) == 0 {
		return in
	}
	out := make([]Channel, len(in))
	for i, ch := range in {
		out[i] = ApplyEnvSecrets(ch)
	}
	return out
}
