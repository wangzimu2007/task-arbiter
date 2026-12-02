package api

import (
	"errors"
	"io/fs"
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/metrics"
)

// handleMetricsHistory 返回资源趋势的历史点序列（T34）。
//
// GET /api/metrics/history?range=24h|7d|30d&bucket=1m|5m|15m|1h
//
//   - range 默认 24h；bucket 为空时按 range 自动（24h→5m、7d→15m、30d→1h）；
//   - 分桶聚合：每桶给平均值（cpu/ramPct/ramUsedMB/vramPct/vramUsedMB/gpuUtil）
//     与最大值（cpuMax/ramMax/vramMax/gpuMax），samples 是该桶的采样行数；
//   - 没有数据（文件不存在 / 时间窗内没有采样）返回 200 + 空数组 points:[]；
//   - 非法参数返回 400 {"error":"invalid_param","detail":...}。
//
// 这是**新增**端点，v1 没有；不影响任何既有响应（A/B 49 步不包含它）。
// 只读档下 GET 天然放行（AccessMiddleware 只拦写方法），桌面端与脚本都能读。
func (s *Server) handleMetricsHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	q, err := metrics.ParseQuery(r.URL.Query().Get("range"), r.URL.Query().Get("bucket"))
	if err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", err.Error()))
		return
	}

	path := s.MetricsLogPath()
	samples, err := metrics.Read(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			// 权限/IO 错误不能假装成功（读失败时别让界面以为「没有历史」）
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("io_error", err.Error()))
			return
		}
		samples = nil // 文件不存在：按空历史处理
	}

	now := s.CurTime()
	points := metrics.Aggregate(samples, q, now)
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"range":  q.Range,
		"bucket": q.Bucket,
		"from":   now.Add(-q.Duration).Format(time.RFC3339),
		"to":     now.Format(time.RFC3339),
		"source": path,
		"points": points, // 空时是 []，不是 null
	})
}
