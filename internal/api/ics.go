package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	ical "github.com/wangzimu2007/task-arbiter/internal/ics"
	"github.com/wangzimu2007/task-arbiter/internal/schedule"
)

// GET /api/ics —— 只读日历订阅（RFC 5545）。
//
// 这是**新增**端点，v1 没有；只增不改。设计取舍：
//   - 只读：本文件不调用 Store.Save，也不改任何内存状态；订阅端反复拉取是幂等的。
//   - 令牌：允许 ?token=（日历客户端没法加自定义请求头），门禁在 apibase 中间件里，
//     失败限流；本文件本身不判权（中间件已保证只有授权的请求能到）。
//   - 内容：课表（free 块）/ 保留段（busy 块）/ 运行中的租约 / 排期建议（TENTATIVE，
//     标成"建议"而不是排期承诺）。全部来自当前 state，不额外落库。
//   - 时间一律输出 UTC；本地时区换算由 time.Time 完成，不需要 VTIMEZONE。
//   - 时间区间参数 from / to（RFC3339 或 YYYY-MM-DD）+ days（默认 14 天，最多 366 天）。

const (
	// icsDefaultDays 是默认覆盖天数（今天起两周，够手机日历看两屏）。
	icsDefaultDays = 14
	// icsMaxRangeDays 是单次订阅允许的最大天数：再大响应会很大，订阅端也没必要。
	icsMaxRangeDays = 366
	// icsMaxTaskEvents 是排期建议事件上限：避免订阅里塞几百条 TENTATIVE。
	icsMaxTaskEvents = 50
	// icsRefreshHint 让订阅端约每小时来拉一次（RFC 5545 REFRESH-INTERVAL）。
	icsRefreshHint = time.Hour
)

// icsIncludeCalendar / Reserved / Tasks 是 ?include= 的取值。
const (
	icsIncludeCalendar = "calendar"
	icsIncludeReserved = "reserved"
	icsIncludeTasks    = "tasks"
)

// handleICS 处理 GET /api/ics。
func (s *Server) handleICS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}

	now := s.CurTime()
	from, to, err := parseICSRange(r.URL.Query(), now)
	if err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", err.Error()))
		return
	}
	include, err := parseICSInclude(r.URL.Query().Get("include"))
	if err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", err.Error()))
		return
	}

	s.Lock()
	st, err := s.Store.Load()
	s.Unlock()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}

	// 实测耗时只影响「排期建议」事件：CSV 读失败（权限/IO）时日历本身照样要能订阅，
	// 所以这里降级成空统计（没有建议事件），不把整个 feed 打成 500。
	stats := s.icsDurationStats()

	events := buildICSEvents(st, from, to, include, stats, now)
	text := ical.Build(events, ical.Options{
		Name:        "任务仲裁 · 日程",
		Timezone:    icsTimezone(st),
		RefreshHint: icsRefreshHint,
		Now:         now,
	})

	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="task-arbiter.ics"`)
	// 私有订阅：不缓存（令牌 URL 不应被共享代理缓存下来），也不允许被搜索引擎收录。
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text)) //nolint:gosec // 响应固定 text/calendar + attachment + nosniff，text 是 ical.Build 生成的 iCalendar 文本，非 HTML
}

// icsTimezone 返回订阅提示用的时区名：优先设置里的 timezone，其次服务器本地时区。
func icsTimezone(st *core.State) string {
	if st != nil {
		if tz := strings.TrimSpace(st.Settings.Timezone); tz != "" {
			return tz
		}
	}
	name := time.Local.String()
	if name == "Local" {
		// 部分平台 time.Local.String() 是字面量 "Local"，对订阅端没有意义，
		// 用 UTC 偏移拼一个可读名（事件时间本身仍是 UTC，这里只是提示）。
		_, offset := time.Now().Zone()
		return fmt.Sprintf("UTC%+d", offset/3600)
	}
	return name
}

// parseICSRange 解析 from / to / days。
//
// 规则：
//   - from 缺省 = 现在；to 缺省 = from + days。
//   - 给了 to 时 days 只用于缺省 from；给了 from+to 时 days 忽略。
//   - 区间必须 to > from，且跨度 ≤ 366 天（防止一个请求拉出几年的日历）。
//   - 日期只写 YYYY-MM-DD 时按服务器本地时区当天 0 点解释。
func parseICSRange(q url.Values, now time.Time) (from, to time.Time, err error) {
	days := icsDefaultDays
	if raw := strings.TrimSpace(q.Get("days")); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 1 || n > icsMaxRangeDays {
			return time.Time{}, time.Time{}, fmt.Errorf("days 必须是 1..%d 的整数", icsMaxRangeDays)
		}
		days = n
	}

	from, hasFrom, err := parseICSStamp(q.Get("from"), now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("from 必须是 RFC3339 或 YYYY-MM-DD：%w", err)
	}
	if !hasFrom {
		from = now
	}
	to, hasTo, err := parseICSStamp(q.Get("to"), now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("to 必须是 RFC3339 或 YYYY-MM-DD：%w", err)
	}
	if !hasTo {
		to = from.AddDate(0, 0, days)
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, errors.New("to 必须晚于 from")
	}
	if to.Sub(from) > icsMaxRangeDays*24*time.Hour {
		return time.Time{}, time.Time{}, fmt.Errorf("时间区间不能超过 %d 天", icsMaxRangeDays)
	}
	return from, to, nil
}

// parseICSStamp 解析单个时间参数。空串返回 ok=false；纯日期用本地时区 0 点。
func parseICSStamp(raw string, now time.Time) (t time.Time, ok bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false, nil
	}
	loc := now.Location()
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if parsed, e := time.ParseInLocation(layout, raw, loc); e == nil {
			return parsed, true, nil
		}
	}
	for _, layout := range []string{"2006-01-02", "2006/01/02"} {
		if parsed, e := time.ParseInLocation(layout, raw, loc); e == nil {
			return parsed, true, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("无法解析 %q", raw)
}

// parseICSInclude 解析 ?include=（逗号分隔）。
//
// 缺省 = 三者全要；未知取值直接 400（不静默忽略，否则用户以为导航/订阅有数据）。
func parseICSInclude(raw string) (map[string]bool, error) {
	all := map[string]bool{icsIncludeCalendar: true, icsIncludeReserved: true, icsIncludeTasks: true}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return all, nil
	}
	known := map[string]bool{icsIncludeCalendar: true, icsIncludeReserved: true, icsIncludeTasks: true}
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		if !known[part] {
			return nil, fmt.Errorf("include 只支持 calendar / reserved / tasks（逗号分隔），不认识 %q", part)
		}
		out[part] = true
	}
	if len(out) == 0 {
		return nil, errors.New("include 不能为空（可选 calendar / reserved / tasks）")
	}
	return out, nil
}

// icsDurationStats 读取实测耗时聚合并转成排期建议用的统计表（键：小写标题）。
//
// 读失败返回空表：订阅日历的课表/保留段不依赖耗时，没必要因为 CSV 权限问题 500。
func (s *Server) icsDurationStats() map[string]schedule.Stat {
	items, _, _, err := readDurationStats(s.DurationLogPath())
	if err != nil {
		// 文件不存在（还没跑过任务）与权限/IO 错误都在这里降级：订阅日历的
		// 课表/保留段不依赖耗时历史，没必要因为 CSV 问题把整个 feed 打成 500。
		return map[string]schedule.Stat{}
	}
	return durationStatsToScheduleStats(items)
}

// durationStatsToScheduleStats 把 HTTP 层的聚合项转成 schedule.Stat，按键小写去空白。
func durationStatsToScheduleStats(items []durationStatsItem) map[string]schedule.Stat {
	out := make(map[string]schedule.Stat, len(items))
	for _, it := range items {
		key := strings.ToLower(strings.TrimSpace(it.Name))
		if key == "" || it.Samples <= 0 {
			continue
		}
		out[key] = schedule.Stat{
			Name:      it.Name,
			Samples:   it.Samples,
			MedianMin: it.MedianMin,
			MaxMin:    it.MaxMin,
		}
	}
	return out
}

// buildICSEvents 组装 VCALENDAR 里的事件。
//
// 顺序先按 include 开关分四类收集，最后统一按开始时间排序（订阅端展示更稳定）。
func buildICSEvents(st *core.State, from, to time.Time, include map[string]bool, stats map[string]schedule.Stat, now time.Time) []ical.Event {
	if st == nil {
		return nil
	}
	out := make([]ical.Event, 0, 32)
	if include[icsIncludeCalendar] || include[icsIncludeReserved] {
		out = append(out, icsTimetableEvents(st, from, to, include)...)
	}
	if include[icsIncludeTasks] {
		out = append(out, icsLeaseEvents(st, from, to)...)
		out = append(out, icsSuggestionEvents(st, stats, from, to, now)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].UID < out[j].UID
	})
	return out
}

// icsTimetableEvents 把课表块展开成事件：free → 课表，busy → 保留段。
//
// 一个块（按 days + weeks）可能在一个区间里出现多次，所以按天展开而不是用
// RRULE：跨天、周次筛选、区间裁剪都已在 core.Block 里算好，输出的事件数量也可控。
func icsTimetableEvents(st *core.State, from, to time.Time, include map[string]bool) []ical.Event {
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, from.Location())
	last := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, to.Location())
	var out []ical.Event
	for ; !day.After(last); day = day.AddDate(0, 0, 1) {
		for i, block := range st.Timetable.Blocks {
			policy := block.Policy
			if policy == "" {
				policy = core.PolicyFree
			}
			if policy == core.PolicyFree && !include[icsIncludeCalendar] {
				continue
			}
			if policy == core.PolicyBusy && !include[icsIncludeReserved] {
				continue
			}
			if !block.ActiveOnDay(&st.Timetable, day) {
				continue
			}
			// 事件展示真实上课/保留时间，不把前后缓冲算进去（缓冲只是调度安全边际）。
			b := block
			b.BufferBefore, b.BufferAfter = 0, 0
			start, end, ok := b.SpanOn(day)
			if !ok {
				continue
			}
			start, end, ok = clipICSWindow(start, end, from, to)
			if !ok {
				continue
			}
			summary := strings.TrimSpace(block.Label)
			kind := icsIncludeCalendar
			category := "课表"
			if policy == core.PolicyBusy {
				kind = icsIncludeReserved
				category = "保留段"
				if summary == "" {
					summary = "保留"
				}
			}
			if summary == "" {
				summary = "课表"
			}
			uid := fmt.Sprintf("block-%s-%s@task-arbiter", icsUIDPart(block.ID, i), day.Format("20060102"))
			desc := fmt.Sprintf("类型：%s（来源 %s）", kind, icsSourceOr(block.Source))
			out = append(out, ical.Event{
				UID:         uid,
				Summary:     summary,
				Description: desc,
				Start:       start,
				End:         end,
				Status:      "CONFIRMED",
				Categories:  []string{category},
				// free 块表示「可用时间」，标成透明不影响用户的忙闲判断。
				Transparent: policy == core.PolicyFree,
			})
		}
	}
	return out
}

// icsLeaseEvents 把「运行中」的租约画成事件（任务排期里的已发生部分）。
func icsLeaseEvents(st *core.State, from, to time.Time) []ical.Event {
	out := make([]ical.Event, 0, len(st.Leases))
	for i, lease := range st.Leases {
		start, end, ok := clipICSWindow(lease.StartedAt.Time, lease.ExpiresAt.Time, from, to)
		if !ok {
			continue
		}
		title := strings.TrimSpace(lease.Title)
		if title == "" {
			title = lease.TaskID
		}
		if title == "" {
			title = "任务"
		}
		uid := fmt.Sprintf("lease-%s@task-arbiter", icsUIDPart(lease.ID, i))
		out = append(out, ical.Event{
			UID:         uid,
			Summary:     "运行中：" + title,
			Description: fmt.Sprintf("租约 %s 占用至 %s", icsUIDPart(lease.ID, i), lease.ExpiresAt.Std().Format("2006-01-02 15:04")),
			Start:       start,
			End:         end,
			Status:      "CONFIRMED",
			Categories:  []string{"运行中"},
		})
	}
	return out
}

// icsSuggestionEvents 把排期建议渲染成 TENTATIVE 事件（只读建议，不代表已排期）。
func icsSuggestionEvents(st *core.State, stats map[string]schedule.Stat, from, to time.Time, now time.Time) []ical.Event {
	if len(st.Registry) == 0 && len(st.Tasks) == 0 {
		return nil
	}
	if !to.After(now) {
		return nil // 区间全在过去：不会再有建议窗落在里面
	}
	// 扫描范围只取「现在 → 区间结束」，别为一个短区间白扫 366 天。
	days := int(to.Sub(now).Hours()/24) + 1
	if days < 1 {
		days = 1
	}
	if days > icsMaxRangeDays {
		days = icsMaxRangeDays
	}
	opts := schedule.Options{Now: now, Days: days, MaxWindows: 1}
	res := schedule.Build(st, stats, opts)
	out := make([]ical.Event, 0, len(res.Items))
	for _, item := range res.Items {
		if len(item.Windows) == 0 {
			continue
		}
		for wi, win := range item.Windows {
			start, end, ok := clipICSWindow(win.Start, win.End, from, to)
			if !ok {
				continue
			}
			uid := fmt.Sprintf("suggest-%s-%d@task-arbiter", icsUIDPart(item.TaskID, 0), wi)
			out = append(out, ical.Event{
				UID:         uid,
				Summary:     "建议：" + item.Title,
				Description: fmt.Sprintf("排期建议（只读）：预计 %d 分钟 · 历史中位 %v 分钟 · %d 个样本 · 置信度 %s", item.EstimateMin, item.MedianMin, item.Samples, item.Confidence),
				Start:       start,
				End:         end,
				Status:      "TENTATIVE",
				Categories:  []string{"排期建议"},
				Transparent: true,
			})
			if len(out) >= icsMaxTaskEvents {
				return out
			}
			break // 每个任务只放第一个建议窗，避免订阅里同一条任务占好几格
		}
	}
	return out
}

// clipICSWindow 把事件裁剪到订阅区间内（不完全重叠就丢掉）。
func clipICSWindow(start, end, from, to time.Time) (time.Time, time.Time, bool) {
	if !end.After(start) {
		return time.Time{}, time.Time{}, false
	}
	if !end.After(from) || !start.Before(to) {
		return time.Time{}, time.Time{}, false
	}
	if start.Before(from) {
		start = from
	}
	if end.After(to) {
		end = to
	}
	return start, end, true
}

// icsUIDPart 取一个能安全放进 UID 的片段：ID 为空时用序号兜底，去掉空白。
func icsUIDPart(id string, index int) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return strconv.Itoa(index)
	}
	id = strings.ReplaceAll(id, " ", "-")
	return id
}

// icsSourceOr 返回块的来源（空 → manual）：订阅里显示来源便于排查"这条哪来的"。
func icsSourceOr(source string) string {
	if s := strings.TrimSpace(source); s != "" {
		return s
	}
	return "manual"
}
