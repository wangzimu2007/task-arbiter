package calendar

import (
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 校验 ----------

// ValidDays 校验 days 非空且每个值在 1..7。
func ValidDays(days []int) bool {
	if len(days) == 0 {
		return false
	}
	for _, d := range days {
		if d < 1 || d > 7 {
			return false
		}
	}
	return true
}

// CheckClock 校验 HH:MM；allow24 决定 24:00 是否合法（v1 里只有 reserved 允许）。
func CheckClock(s string, allow24 bool) bool {
	s = strings.TrimSpace(s)
	if s == "24:00" {
		return allow24
	}
	_, err := core.ParseClock(s)
	return err == nil
}

// NormHexColor 校验桌面课表的自定义配色：允许空（自动配色），否则必须是 #rrggbb。
// 只做防注入的最小校验：前端想用哪个颜色都行，但绝不让它变成任意 CSS 值。
func NormHexColor(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", true
	}
	if len(s) != 7 || s[0] != '#' {
		return "", false
	}
	body := strings.ToLower(s[1:])
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return "#" + body, true
}

// BlockReq 是课表块/保留段/签到窗口共用的请求体。
//
// 导出的原因：签到窗口（internal/api/mutate3.go）复用同一套字段与校验，
// 跨包只能用导出名。
type BlockReq struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Date 是一次性事件的 YYYY-MM-DD；非空时忽略 Days/Weeks。
	Date  string       `json:"date"`
	Days  []int        `json:"days"`
	Start string       `json:"start"`
	End   string       `json:"end"`
	Weeks core.WeekSet `json:"weeks"`
	// 指针：区分"没传"（用 settings 默认）和"显式 0"（真的不要缓冲）
	BufferBefore *int           `json:"bufferBefore"`
	BufferAfter  *int           `json:"bufferAfter"`
	Enabled      *bool          `json:"enabled"`
	Extra        map[string]any `json:"-"`
	// Color：桌面课表的自定义底色，#rrggbb 或空（空=按课程名自动配色）。
	// 只影响显示，不参与调度；v1 没有这个字段，属于"只增不改"。
	Color string `json:"color"`
	// Priority：重叠裁决的显式优先级（-100..100，越大越优先）。
	// 指针：区分"没传"（新建=0；同 id 更新=沿用原值）和"显式 0"（清回默认规则）。
	Priority *int `json:"priority"`
	// Automation 可选：inherit/open/light/ask/closed；nil=更新时保持原值。
	Automation *string `json:"automation"`
}

// PriorityMin / PriorityMax 是 Block.Priority 的合法范围（含两端）。
// 0 = 未设置（按默认规则裁决）；正数越大越优先，负数用于"显式让路"。
const (
	PriorityMin = -100
	PriorityMax = 100
)

// ValidPriority 判断优先级是否落在 -100..100。
func ValidPriority(p int) bool { return p >= PriorityMin && p <= PriorityMax }

// defaultBuffer 取"设置里的默认缓冲"，设置没配时用 v1 的出厂默认。
func defaultBuffer(v, fallback int) int {
	if v <= 0 {
		return fallback
	}
	return v
}
