// Package notify 是通知功能的纯规则层（T35）。
//
// 只放不依赖文件 / 网络 / 桌面 API 的纯函数：免打扰时段解析与判定、推送 URL 校验。
// 桌面绑定（cmd/desktop/notify.go）按这些规则决定「到底发不发」，前端
// （cmd/desktop/frontend/dist/index.html 的 notify 纯函数段）用同一套规则做镜像，
// 两边规则由各自的测试钉住 —— 改规则必须同时改这三处。
package notify

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Format 是免打扰时段的输入格式（HH:MM，24 小时制）。
	Format = "15:04"
	// MaxWechatURLLen 是推送 URL 的长度上限（需求：≤500）。
	MaxWechatURLLen = 500
)

// ParseClock 把 "HH:MM" 解析成当天分钟数（0..1439）。
//
// 只接受 00:00–23:59（不接受 "24:00"：免打扰是每日循环，结束点写 00:00 即可）。
//
// 空串、缺前导零（"9:00"）、24:00、越界一律返回 (0, false)：调用方据此判断
// 「未配置」而不是静默当成 00:00。
func ParseClock(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	h, okH := digits(s[0], s[1])
	m, okM := digits(s[3], s[4])
	if !okH || !okM || h > 23 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// digits 把两位数字字符转成整数（非数字返回 false）。
func digits(a, b byte) (int, bool) {
	if a < '0' || a > '9' || b < '0' || b > '9' {
		return 0, false
	}
	return int(a-'0')*10 + int(b-'0'), true
}

// FormatClock 把分钟数格式化成 "HH:MM"（越界值夹到 0..1439）。
func FormatClock(minutes int) string {
	if minutes < 0 {
		minutes = 0
	}
	if minutes > 23*60+59 {
		minutes = 23*60 + 59
	}
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// ValidateQuietRange 校验免打扰时段：
//
//   - 两端都空 = 不启用免打扰（合法）；
//   - 只填一端 = 非法（用户会看不出到底算不算免打扰）；
//   - 两端都必须是 HH:MM；相等视为「不启用」（见 InQuietHours 的说明）。
//
// 返回规范化后的两端（去掉首尾空格，格式统一为 HH:MM）。
func ValidateQuietRange(from, to string) (string, string, error) {
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if from == "" && to == "" {
		return "", "", nil
	}
	if from == "" || to == "" {
		return "", "", errors.New("免打扰开始与结束时间需要同时填写或同时留空")
	}
	start, ok := ParseClock(from)
	if !ok {
		return "", "", fmt.Errorf("免打扰开始时间 %q 不是合法的 HH:MM（如 23:00）", from)
	}
	end, ok := ParseClock(to)
	if !ok {
		return "", "", fmt.Errorf("免打扰结束时间 %q 不是合法的 HH:MM（如 07:00）", to)
	}
	return FormatClock(start), FormatClock(end), nil
}

// InQuietHours 判断 now 是否落在免打扰时段内。
//
// 规则：
//   - 任一端为空或格式非法 → false（宁可不静音，也不误把通知全关死）；
//   - 两端相等 → false（起止相同没有可判定的区间；用户想「全天静音」应关掉通知开关）；
//   - start < end → 同日区间 [start, end)；
//   - start > end → 跨零点区间 [start, 24:00) ∪ [00:00, end)，例如 23:00–07:00。
//
// 端点左闭右开：23:00 起算静音，07:00 整点恢复通知。
func InQuietHours(from, to string, now time.Time) bool {
	start, okStart := ParseClock(from)
	end, okEnd := ParseClock(to)
	if !okStart || !okEnd || start == end {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if start < end {
		return cur >= start && cur < end
	}
	return cur >= start || cur < end
}

// ValidateWechatURL 校验微信推送 URL（Server酱等）：空串 = 未配置（合法）；
// 非空必须是 https:// 开头、带主机名、长度 ≤ 500。
//
// 不用 http://：推送正文里可能有任务标题与内部状态，明文外发不可接受。
func ValidateWechatURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > MaxWechatURLLen {
		return fmt.Errorf("推送 URL 太长（上限 %d 字符）", MaxWechatURLLen)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("推送 URL 格式不正确：%v", err)
	}
	if u.Scheme != "https" {
		return errors.New("推送 URL 必须是 https:// 开头")
	}
	if u.Hostname() == "" {
		return errors.New("推送 URL 缺少主机名")
	}
	return nil
}
