package api

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/schedule"
)

// GET /api/schedule/suggestions —— 基于实测耗时的自动排期建议（只读）。
//
// 这是**新增**端点，v1 没有；只增不改。语义边界（重要）：
//   - 只返回建议：不建任务、不改课表、不动租约、不写库；同一份输入反复调用结果稳定。
//   - 可解释：每条建议带样本数、中位/最长耗时、预计预留分钟数、置信度与时间窗；
//     没有样本时明确 insufficient=true + reasonCode=no_samples（不拿计划值冒充实测）。
//   - 时间窗按「工作时段内 + 课表可用 + 无保留段 + 无租约」扫描，多个任务按顺序
//     贪心分配、建议窗互不重叠；不保证一定可执行，够用户手工排期时参考。
//
// 参数：
//
//	days=7           覆盖天数（1..60，默认 7）
//	hourFrom=08:00   每天工作时间起点（HH:MM）
//	hourTo=23:00     每天工作时间终点（HH:MM，允许 24:00）
//	maxWindows=2     每个任务最多返回几个建议窗（1..5，默认 2）
//
// 响应：{"ok":true,"generatedAt","horizonStart","horizonEnd","dayStart","dayEnd",
// "source","items":[...],"total","insufficient","unscheduled"}
func (s *Server) handleScheduleSuggestions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	opts, err := parseScheduleOptions(r)
	if err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", err.Error()))
		return
	}
	now := s.CurTime()
	opts.Now = now

	s.Lock()
	st, err := s.Store.Load()
	s.Unlock()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}

	path := s.DurationLogPath()
	stats, ioErr := s.scheduleDurationStats()
	if ioErr != nil {
		// 文件不存在 = 还没有实测样本（正常，按「样本不足」返回）；
		// 权限/IO 错误则必须报错，不能把读不到历史伪装成样本不足。
		if !os.IsNotExist(ioErr) {
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("io_error", ioErr.Error()))
			return
		}
	}

	res := schedule.Build(st, stats, opts)
	body := map[string]any{
		"ok":           true,
		"generatedAt":  res.GeneratedAt.Format("2006-01-02T15:04:05-07:00"),
		"horizonStart": res.HorizonStart.Format("2006-01-02T15:04:05-07:00"),
		"horizonEnd":   res.HorizonEnd.Format("2006-01-02T15:04:05-07:00"),
		"dayStart":     formatClock(res.DayStartMin),
		"dayEnd":       formatClock(res.DayEndMin),
		"source":       path,
		"items":        res.Items,
		"total":        len(res.Items),
		"insufficient": res.Insufficient,
		"unscheduled":  res.Unscheduled,
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, body)
}

// scheduleDurationStats 读取实测耗时聚合并转成 schedule.Stat（键小写）。
//
// 与 ICS 的属性读取共用同一份转换；区别是这里把 IO 错误交给调用方决定（建议端点
// 需要如实报 500，订阅端点则降级继续服务）。
func (s *Server) scheduleDurationStats() (map[string]schedule.Stat, error) {
	items, _, _, err := readDurationStats(s.DurationLogPath())
	if err != nil {
		return map[string]schedule.Stat{}, err
	}
	return durationStatsToScheduleStats(items), nil
}

// parseScheduleOptions 解析并校验查询参数（缺省值在 internal/schedule 里也有一份兜底，
// 但这里把两个边界都填满再交给 Build，避免只传一个时另一个被 normalize 回默认）。
func parseScheduleOptions(r *http.Request) (schedule.Options, error) {
	var opts schedule.Options
	q := r.URL.Query()

	if raw := strings.TrimSpace(q.Get("days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 60 {
			return opts, fmt.Errorf("days 必须是 1..60 的整数")
		}
		opts.Days = n
	}
	fromMin, toMin := 8*60, 23*60 // 默认工作时段 08:00–23:00
	if raw := strings.TrimSpace(q.Get("hourFrom")); raw != "" {
		mins, err := core.ParseClock(raw)
		if err != nil {
			return opts, fmt.Errorf("hourFrom 必须是 HH:MM（%v）", err)
		}
		fromMin = mins
	}
	if raw := strings.TrimSpace(q.Get("hourTo")); raw != "" {
		mins, err := core.ParseClock(raw)
		if err != nil {
			return opts, fmt.Errorf("hourTo 必须是 HH:MM（%v）", err)
		}
		toMin = mins
	}
	if toMin <= fromMin {
		return opts, fmt.Errorf("hourTo 必须晚于 hourFrom")
	}
	opts.HourFrom, opts.HourTo = fromMin, toMin

	if raw := strings.TrimSpace(q.Get("maxWindows")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 5 {
			return opts, fmt.Errorf("maxWindows 必须是 1..5 的整数")
		}
		opts.MaxWindows = n
	}
	return opts, nil
}

// formatClock 把当天分钟数格式化回 "HH:MM"（24:00 保留成 24:00）。
func formatClock(mins int) string {
	if mins == 24*60 {
		return "24:00"
	}
	return fmt.Sprintf("%02d:%02d", mins/60, mins%60)
}
