package api

// 资源趋势历史（T34）与一键健康/版本/计数器（T71）。
//
// GET /api/metrics/history —— T34：CPU/内存/显存历史采样按桶聚合，给前端画折线。
// GET /api/metrics         —— T71：排障用的一屏快照（构建信息 + 进程 uptime +
// 任务/租约/通知/备份/审计/存储/goroutine 计数）。**只读**；访问控制与 /api/state
// 完全一致（同一条 AccessMiddleware：本机默认放行，局域网需令牌，off 档拒绝）。
//
// 安全约定（T71）：/api/metrics 的响应里不含 token、渠道密钥、渠道 URL、本机绝对
// 路径与错误原文 —— 只有版本/计数/大小这类数字，路径只以「大小」形式出现。

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/metrics"
)

// processStart 是包初始化时刻，作为 uptime 的兜底起点。
//
// 正常路径用 Server.StartedAt（api.New 填 time.Now()）；单测/嵌入式场景没设时
// 这里给出「至少从第一次加载本包开始」的近似值，保证 uptimeSec 永远不是负数。
var processStart = time.Now()

// taskStatusesOrdered 是 byStatus 的稳定输出顺序：即使某个状态一个任务都没有也报 0，
// 让「pending=0」与「字段不存在」区分开（抓取端不需要猜缺省值）。
var taskStatusesOrdered = []core.TaskStatus{
	core.TaskPending,
	core.TaskApproved,
	core.TaskRunning,
	core.TaskPreempted,
	core.TaskDone,
	core.TaskFailed,
}

// handleMetricsOverview 处理 GET /api/metrics（T71，只读）。
func (s *Server) handleMetricsOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}

	now := s.CurTime()
	started := s.StartedAt
	if started.IsZero() {
		started = processStart
	}
	uptime := now.Sub(started)
	if uptime < 0 {
		uptime = 0
	}

	dbHealthy := true
	if err := s.Store.Healthy(); err != nil {
		dbHealthy = false
	}

	// 与 /api/state 用同一把锁：避免读到「写了一半」的状态快照。
	s.Lock()
	st, loadErr := s.Store.Load()
	s.Unlock()

	byStatus := make(map[string]int, len(taskStatusesOrdered))
	for _, status := range taskStatusesOrdered {
		byStatus[string(status)] = 0
	}
	tasksTotal := 0
	leaseCount, pendingCount, expiredCount := 0, 0, 0
	if loadErr == nil {
		tasksTotal = len(st.Tasks)
		for _, t := range st.Tasks {
			byStatus[string(t.Status)]++
		}
		leaseCount = len(st.Leases)
		pendingCount = len(pendingTasks(st))
		expiredCount = len(expiredLeases(st))
	}

	notifyStats := s.NotifyStats()
	backupStats := s.BackupManager().Stats()

	auditOut := map[string]any{"status": "ok", "total": 0}
	if res, err := s.Store.VerifyAuditChain(); err != nil {
		auditOut["status"] = "error"
	} else if res.OK {
		auditOut["total"] = res.Total
	} else {
		auditOut["status"] = "broken"
		auditOut["badIndex"] = res.BadIndex
		auditOut["reason"] = res.Reason
	}

	// 日志目录与 trends CSV 同一约定（apibase.MetricsLogPath 的父目录 = logs/）。
	logDir := filepath.Dir(s.MetricsLogPath())
	logBytes, logFiles := dirStats(logDir)

	counters := map[string]any{
		"tasks": map[string]any{
			"total":    tasksTotal,
			"byStatus": byStatus,
		},
		"leases":        leaseCount,
		"pending":       pendingCount,
		"expiredLeases": expiredCount,
		"notify": map[string]any{
			"sent":     notifyStats.Sent,
			"failed":   notifyStats.Failed,
			"skipped":  notifyStats.Skipped,
			"byReason": notifyStats.ByReason,
		},
		"backup": map[string]any{
			"ok":     backupStats.SnapshotOK,
			"failed": backupStats.SnapshotFailed,
		},
		"audit":      auditOut,
		"dbBytes":    fileSize(s.Store.Path()),
		"logBytes":   logBytes,
		"logFiles":   logFiles,
		"goroutines": runtime.NumGoroutine(),
	}

	resp := map[string]any{
		"ok":    true,
		"build": buildinfo.Snapshot(),
		"process": map[string]any{
			"pid":       os.Getpid(),
			"startedAt": started.Format(time.RFC3339),
			"uptimeSec": int64(uptime / time.Second),
		},
		"stateReadable": loadErr == nil,
		"dbHealthy":     dbHealthy,
		"counters":      counters,
	}
	if loadErr != nil {
		// 不把错误原文带出去（可能含本机绝对路径）；只给出可行动的事实。
		resp["stateError"] = "读取状态失败"
	}
	apibase.WriteJSON(w, http.StatusOK, resp)
}

// fileSize 返回文件大小；不存在/stat 失败返回 0（排障端点不因一个数字缺失失败）。
func fileSize(path string) int64 {
	if path == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0
	}
	return fi.Size()
}

// dirStats 返回目录下普通文件的总字节数与文件数（不递归；不存在返回 0,0）。
//
// 只看一层：logs/ 下是 service.log / metrics.csv / durations.csv 这类平铺文件，
// 递归统计会把备份之类的大目录算进来，反而不符合「日志大小」的语义。
func dirStats(dir string) (bytes int64, files int) {
	if dir == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		bytes += info.Size()
		files++
	}
	return bytes, files
}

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
	samples, err := metrics.ReadAll(path)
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
