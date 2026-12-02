package api

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/schedule"
)

// GET /api/schedule/forecast —— T88 两层时间排期预测（只读）。
//
// 与同域 GET /api/schedule/suggestions（T25 排期建议）的分工见
// docs/SCHEDULE-FORECAST.md：
//   - suggestions 只按实测耗时给每个任务一个建议窗，不模拟互相排队；
//   - forecast 分两层：fixed[] 是「已经写进配置/课表/规则、时间确定」的事实，
//     projected[] 是按优先级 + DAG 拓扑 + 资源槽位 + 可用窗口推演出的预计起止。
//
// 安全/契约边界（重要）：
//   - **只读**：不建任务、不改课表/保留段/租约、不写库、不落审计；同一输入反复调用
//     结果稳定（时间以 s.CurTime() 为准，测试可注入固定时钟）；
//   - **不自动排期**：estimatedStart 是预测，不是排期承诺；不会触发 acquire；
//   - 访问控制与 /api/state 完全一致：走同一个 AccessMiddleware（本机默认放行、
//     局域网令牌、严格模式、AI 访问模式都相同），本 handler 不另做鉴权；
//   - 时间格式与 v1 契约一致：本地 naive ISO8601（core.Time），不带时区偏移。
//
// 参数：days=7（1..30，默认 7；非法值 400 invalid_param）。
//
// 响应：{"ok":true,generatedAt,days,horizonStart,horizonEnd,
// fixed[],projected[],windows[],conflicts[],summary{}}
func (s *Server) handleScheduleForecast(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	days, err := parseForecastDays(r)
	if err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", err.Error()))
		return
	}
	now := s.CurTime()

	// 与 StateSnapshot 一致：读状态与探针都在同一把锁内；随后释放锁再做文件 IO，
	// 避免读耗时 CSV 时长时间占住写锁。
	s.Lock()
	st, loadErr := s.Store.Load()
	probes := core.ProbeResult{}
	if s.Probes != nil {
		probes = s.Probes.Snapshot()
	}
	s.Unlock()
	if loadErr != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", loadErr.Error()))
		return
	}

	// 与 /api/schedule/suggestions 同一份耗时聚合来源与错误口径：
	// 文件不存在 = 还没有实测样本（正常，按 fallback 估算）；权限/IO 错误必须 500，
	// 不能把「读不到历史」伪装成「没有历史」。
	stats, ioErr := s.scheduleDurationStats()
	if ioErr != nil && !errors.Is(ioErr, fs.ErrNotExist) {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("io_error", ioErr.Error()))
		return
	}

	res := schedule.BuildForecast(st, probes, stats, now, days)

	// 新增端点、只增不改：ok 放在最外层与其它 v2 端点一致，其余字段由 schedule.Forecast
	// 直接序列化（匿名内嵌会被 json 展开到顶层）。
	type forecastResponse struct {
		OK bool `json:"ok"`
		schedule.Forecast
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, forecastResponse{OK: true, Forecast: res})
}

// parseForecastDays 解析 days 参数：缺省 7，合法范围 1..30，其它一律报错。
//
// 为什么不像纯函数那样 clamp：HTTP 契约里非法参数必须 400（同 suggestions），
// clamp 只作为纯函数被直接调用时的兜底（例如将来的 CLI/定时任务复用）。
func parseForecastDays(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("days"))
	if raw == "" {
		return schedule.ForecastDefaultDays, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > schedule.ForecastMaxDays {
		return 0, fmt.Errorf("days 必须是 1..%d 的整数", schedule.ForecastMaxDays)
	}
	return n, nil
}
