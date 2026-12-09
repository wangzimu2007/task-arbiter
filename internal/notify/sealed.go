package notify

// T67：通知渠道「密钥字段」的静态加密封装。
//
// 背景：渠道配置落 data/notify-channels.json，其中 url / token / SMTP 密码等本身就是
// 凭据。T37/T60 用 ACL 收紧后，普通交互用户读不到；但同身份进程（管理员、备份/同步
// 工具、被注入的桌面进程）仍能读，整个数据目录被拷走也等于密钥泄漏。本文件在
// **文件读写层**给这些字段套一层与机器绑定的加密（实现见 internal/secretfile）：
//
//   - 写盘：秘密字段逐个封装成 `arbiter-secret:v1:...` 字符串再序列化；
//   - 读盘：逐个解封回明文（内存里仍是明文，provider 发送逻辑不用改）；
//   - 兼容：读到旧明文（尚未封装）时**一次性迁移**回写，幂等（第二次读到全是封装值就
//     不再写盘）；迁移失败只记日志、不拦加载（下次写盘会再试）。
//
// 哪些字段算秘密（宁多勿少）：
//
//	url        Server酱/webhook URL —— URL 本身带 key（/SCTxxx.send、webhook token）
//	token      PushPlus / Gotify 等访问令牌
//	bottoken   Telegram Bot Token
//	pass       SMTP / ntfy 密码
//	key        Bark key
//	appsecret  / devicetoken  华为 Push Kit 应用密钥与设备令牌
//	headers    webhook 自定义请求头（常放 Authorization）
//	topic      ntfy topic —— 知道它就能订阅/推送，等同能力凭据
//
// 刻意不封装：id/type/name/enabled/minSeverity/quietHours（非秘密，需要可读排障）、
// host/port/user/from/to/chatid/server/appid/method/tls/preset/body（主机名、邮箱、
// 机器人 id 之类，单独拿到不足以冒充发送方；user 是 SMTP 用户名，不含密码）。
//
// 环境变量注入（T53）的密钥不在文件里，因此不参与封装；优先级仍是
// **环境变量 > 文件（封装值）**，见 secretenv.go。

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

// secretConfigKeys 是「等同凭据」的配置键集合（小写；normalize 已统一小写）。
var secretConfigKeys = map[string]struct{}{
	"url":         {},
	"token":       {},
	"bottoken":    {},
	"pass":        {},
	"key":         {},
	"appsecret":   {},
	"devicetoken": {},
	"apptoken":    {},
	"uids":        {},
	"headers":     {},
	"topic":       {},
}

// IsSecretConfigKey 判断某个配置键的值是否必须加密封装后落盘。
func IsSecretConfigKey(key string) bool {
	_, ok := secretConfigKeys[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

// sealChannelSecrets 返回「落盘视图」：秘密字段逐个封装，其余字段原样。
//
// 空值保持空（未配置就是未配置，不封装空串）；封装失败返回 error —— 调用方必须
// 放弃写盘，不允许退回明文。
func sealChannelSecrets(ch Channel) (Channel, error) {
	out := cloneChannel(ch)
	for key, value := range out.Config {
		if !IsSecretConfigKey(key) || strings.TrimSpace(value) == "" {
			continue
		}
		if secretfile.IsSealed(value) {
			// 已经是封装值（例如调用方直接传了从文件读出的原始串）：原样保留，
			// 避免双重封装（double-wrap 会让「迁移是否幂等」变得不可判定）。
			continue
		}
		sealed, err := secretfile.SealString(value)
		if err != nil {
			return Channel{}, fmt.Errorf("渠道 %s 的配置字段 %q 封装失败：%w", ch.ID, key, err)
		}
		out.Config[key] = sealed
	}
	return out, nil
}

// unsealChannelSecrets 返回「内存视图」：秘密字段解封回明文，其余字段原样。
//
// 非封装值（旧明文）原样返回，交给 migrate 逻辑处理；封装值解不开时返回 error
// （换机器/换用户/密文损坏的典型症状），错误只带渠道 id 与字段名，不带值。
func unsealChannelSecrets(ch Channel) (Channel, error) {
	out := cloneChannel(ch)
	for key, value := range out.Config {
		if !IsSecretConfigKey(key) || !secretfile.IsSealed(value) {
			continue
		}
		plain, err := secretfile.OpenString(value)
		if err != nil {
			return Channel{}, fmt.Errorf("渠道 %s 的配置字段 %q 解封失败：%w", ch.ID, key, err)
		}
		out.Config[key] = plain
	}
	return out, nil
}

// channelHasPlaintextSecrets 判断是否有「尚未封装的秘密字段」。
//
// 只用于迁移判定：返回 true 表示这份配置是旧明文写法，需要一次性封装回写。
func channelHasPlaintextSecrets(ch Channel) bool {
	for key, value := range ch.Config {
		if !IsSecretConfigKey(key) {
			continue
		}
		if strings.TrimSpace(value) == "" {
			continue
		}
		if !secretfile.IsSealed(value) {
			return true
		}
	}
	return false
}

// countPlaintextSecretFields 统计「磁盘视图」里待迁移的字段数。
//
// 必须传**从文件里读出来的原始渠道**（封装值还是原始字符串），不能传内存视图
// （内存里已是明文）—— 否则每次启动都会把已封装的文件再重封一遍，幂等性被破坏。
// 只用于迁移判定与日志，不含字段值。
func countPlaintextSecretFields(channels []Channel) int {
	n := 0
	for _, ch := range channels {
		for key, value := range ch.Config {
			if IsSecretConfigKey(key) && strings.TrimSpace(value) != "" && !secretfile.IsSealed(value) {
				n++
			}
		}
	}
	return n
}

// migratePlaintextSecretsLocked 把旧明文秘密字段一次性封装回写（调用方已持锁）。
//
// 参数 n 是**加载时**在磁盘视图上统计的待迁移字段数（>0 才会调用）。这里必须用
// 加载前的判定：内存视图是明文，拿它再判会永远「需要迁移」，导致每次启动都重写文件。
//
// 迁移失败只记日志（下次写盘再试）：一个平台级加密故障不该让整个通知功能在启动时
// 不可用；但**新写入绝不允许明文**。
func (s *ChannelStore) migratePlaintextSecretsLocked(n int) {
	if n <= 0 || s.channels == nil {
		return
	}
	if err := s.saveLocked(s.channels); err != nil {
		log.Printf("警告：通知渠道密钥迁移（旧明文 → 加密封装）失败，本次仍按明文读取，下次写盘会重试：%v", err)
		return
	}
	// 只记文件名与字段数：不含渠道配置内容，更不含密钥。
	log.Printf("通知渠道密钥已迁移为静态加密封装：%s（%d 个字段，机器绑定；换机/换用户后需重新录入密钥）",
		filepath.Base(s.path), n)
}
