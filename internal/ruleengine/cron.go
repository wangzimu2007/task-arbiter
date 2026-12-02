package ruleengine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cron-lite 解析与匹配（规则引擎的时间触发用）。
//
// 刻意只支持一个**小而明确**的子集，避免为了 cron 引入完整库/复杂语义：
//
//	分 时 日 月 星期        （5 段，空白分隔）
//
//	分：* / a / a,b / a-b / */N
//	时：* / a / a,b / a-b / */N
//	日：只允许 *（不支持「每月几号」）
//	月：只允许 *（不支持「几月」）
//	星期：* / a / a,b / a-b（1=周一 … 7=周日；也接受 0=周日）
//
// 触发判定精确到「分钟」：同一分钟内反复推进只算一次（引擎另有同分钟去重）。
// 需要「每天 HH:MM」或「每 N 分钟」这种常见需求时也可以用 Trigger.At / Trigger.EveryMin 简写。

// cronSpec 是解析后的 cron-lite：分/时/星期三个集合。
type cronSpec struct {
	minute map[int]bool
	hour   map[int]bool
	dow    map[int]bool
}

// ParseCron 校验并解析 cron-lite 表达式。
func ParseCron(expr string) (*cronSpec, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 必须是 5 段（分 时 日 月 星期）：%q", expr)
	}
	if fields[2] != "*" {
		return nil, fmt.Errorf("cron-lite 不支持「日」字段（只允许 *）：%q", expr)
	}
	if fields[3] != "*" {
		return nil, fmt.Errorf("cron-lite 不支持「月」字段（只允许 *）：%q", expr)
	}
	minute, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("cron 分字段非法：%w", err)
	}
	hour, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("cron 时字段非法：%w", err)
	}
	dowRaw, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("cron 星期字段非法：%w", err)
	}
	dow := map[int]bool{}
	for d := range dowRaw {
		if d == 0 {
			d = 7 // 0 = 周日，统一成 1..7（周一=1）
		}
		dow[d] = true
	}
	return &cronSpec{minute: minute, hour: hour, dow: dow}, nil
}

// parseCronField 解析单个字段（*、a、a,b、a-b、*/N）。
func parseCronField(field string, min, max int) (map[int]bool, error) {
	out := map[int]bool{}
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("空字段")
		}
		if part == "*" {
			for v := min; v <= max; v++ {
				out[v] = true
			}
			continue
		}
		if strings.HasPrefix(part, "*/") {
			step, err := strconv.Atoi(strings.TrimPrefix(part, "*/"))
			if err != nil || step <= 0 {
				return nil, fmt.Errorf("步长非法：%q", part)
			}
			for v := min; v <= max; v += step {
				out[v] = true
			}
			continue
		}
		if i := strings.Index(part, "-"); i > 0 {
			lo, err1 := strconv.Atoi(part[:i])
			hi, err2 := strconv.Atoi(part[i+1:])
			if err1 != nil || err2 != nil || lo < min || hi > max || lo > hi {
				return nil, fmt.Errorf("范围非法：%q", part)
			}
			for v := lo; v <= hi; v++ {
				out[v] = true
			}
			continue
		}
		v, err := strconv.Atoi(part)
		if err != nil || v < min || v > max {
			return nil, fmt.Errorf("取值非法：%q", part)
		}
		out[v] = true
	}
	return out, nil
}

// Match 判断 t 这一分钟是否命中表达式。
func (c *cronSpec) Match(t time.Time) bool {
	if c == nil {
		return false
	}
	day := int(t.Weekday()+6)%7 + 1 // 周一=1
	return c.minute[t.Minute()] && c.hour[t.Hour()] && c.dow[day]
}
