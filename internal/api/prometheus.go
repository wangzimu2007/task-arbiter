package api

// T70：GET /metrics —— Prometheus 文本格式抓取端点。
//
// 与 GET /api/metrics（T71 的 JSON 一屏快照）并存，职责不同：
//   - /api/metrics：人/排障脚本看的一屏快照（含 build/process/counters 嵌套结构）；
//   - /metrics：Prometheus/采集器直接抓的 exposition 文本（时序 + 直方图）。
//
// 访问控制：**与 /api/state 完全一致**（同一条 AccessMiddleware）：本机默认放行，
// 局域网要令牌，off 档拒绝；不做令牌豁免（/api/health 才是豁免端点）。
//
// 只读：不写库、不改状态、不触发通知。唯一副作用是读取状态/统计（与 /api/metrics
// 相同的读路径），以及 Prometheus 抓取本身不计入「业务请求」以外的任何状态。
//
// 不泄漏：标签只有 method/路由模板/status/result/reason/probe/status 这类低基数维度；
// 不含 token、渠道密钥、渠道 URL、本机绝对路径、任务 id（会高基数）。

import (
	"bytes"
	"net/http"
	"runtime"
	"sort"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/prom"
)

// handlePrometheus 处理 GET/HEAD /metrics。
func (s *Server) handlePrometheus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}

	var buf bytes.Buffer
	if err := prom.Serve(&buf, s.prometheusMetrics()); err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", "指标导出失败"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// prometheusMetrics 汇总本次抓取的全部指标：进程内累积指标 + 抓取时现算的 gauge。
//
// 契约（docs/OBSERVABILITY.md 的指标表是唯一权威，改这里要同步文档）：
//   - 指标名 arbiter_ 前缀；计数器 _total 结尾；时长 _seconds 结尾；
//   - gauge 值来自 /api/metrics 同一套读路径（同一把业务锁读状态），两个端点口径一致。
func (s *Server) prometheusMetrics() []prom.Metric {
	out := s.httpMetricsRegistry().Snapshot()

	now := s.CurTime()
	started := s.StartedAt
	if started.IsZero() {
		started = processStart
	}
	uptime := now.Sub(started)
	if uptime < 0 {
		uptime = 0
	}

	build := buildinfo.Snapshot()
	out = append(out,
		prom.Gauge("arbiter_build_info", "构建信息（值为 1，版本/commit 在标签里）。", 1,
			prom.Label{Name: "version", Value: build.Version},
			prom.Label{Name: "commit", Value: build.Commit},
			prom.Label{Name: "build_time", Value: build.BuildTime},
			prom.Label{Name: "go_version", Value: runtime.Version()}),
		prom.Gauge("arbiter_start_time_seconds", "进程启动时刻（Unix 秒）。", float64(started.Unix())),
		prom.Gauge("arbiter_uptime_seconds", "进程已运行秒数。", uptime.Seconds()),
		prom.Gauge("arbiter_goroutines", "当前 goroutine 数。", float64(runtime.NumGoroutine())),
		prom.Gauge("arbiter_http_requests_in_flight", "当前在途 HTTP 请求数。", float64(s.inFlight.Load())),
	)

	// 与 /api/metrics 同一把锁：避免读到「写了一半」的状态快照。
	s.Lock()
	st, loadErr := s.Store.Load()
	s.Unlock()

	stateReadable := loadErr == nil
	stateVal := 0.0
	if stateReadable {
		stateVal = 1
	}
	out = append(out, prom.Gauge("arbiter_state_readable", "能否完整读出状态库（1=可读）。", stateVal))

	if stateReadable {
		byStatus := make(map[string]int, len(taskStatusesOrdered))
		for _, status := range taskStatusesOrdered {
			byStatus[string(status)] = 0
		}
		for _, t := range st.Tasks {
			byStatus[string(t.Status)]++
		}
		samples := make([]prom.Sample, 0, len(taskStatusesOrdered))
		for _, status := range taskStatusesOrdered {
			samples = append(samples, prom.Sample{
				Labels: []prom.Label{{Name: "status", Value: string(status)}},
				Value:  float64(byStatus[string(status)]),
			})
		}
		out = append(out,
			prom.GaugeFamily("arbiter_tasks", "任务数（按状态）。", samples),
			prom.Gauge("arbiter_leases", "当前租约数。", float64(len(st.Leases))),
			prom.Gauge("arbiter_pending_approvals", "待批准任务数。", float64(len(pendingTasks(st)))),
			prom.Gauge("arbiter_expired_leases", "已过期但仍占槽的租约数。", float64(len(expiredLeases(st)))),
		)
	}

	// 通知/备份：进程启动以来的累计值（与 /api/metrics 的 counters 同源）。
	notifyStats := s.NotifyStats()
	out = append(out,
		prom.Counter("arbiter_notify_sent_total", "通知投递成功次数（进程启动以来）。", float64(notifyStats.Sent)),
		prom.Counter("arbiter_notify_failed_total", "通知投递失败次数（进程启动以来）。", float64(notifyStats.Failed)),
		prom.Counter("arbiter_notify_skipped_total", "通知被渠道级跳过次数（进程启动以来）。", float64(notifyStats.Skipped)),
	)
	if len(notifyStats.ByReason) > 0 {
		reasons := make([]string, 0, len(notifyStats.ByReason))
		for reason := range notifyStats.ByReason {
			reasons = append(reasons, reason)
		}
		sort.Strings(reasons)
		samples := make([]prom.Sample, 0, len(reasons))
		for _, reason := range reasons {
			samples = append(samples, prom.Sample{
				Labels: []prom.Label{{Name: "reason", Value: reason}},
				Value:  float64(notifyStats.ByReason[reason]),
			})
		}
		out = append(out, prom.GaugeFamily("arbiter_notify_skip_reason_total",
			"通知被跳过次数（按原因；含整体跳过如 notify_disabled/quiet_hours）。", samples))
	}

	backupStats := s.BackupManager().Stats()
	out = append(out,
		prom.GaugeFamily("arbiter_backup_snapshots_total", "备份快照尝试次数（按结果）。", []prom.Sample{
			{Labels: []prom.Label{{Name: "result", Value: "ok"}}, Value: float64(backupStats.SnapshotOK)},
			{Labels: []prom.Label{{Name: "result", Value: "failed"}}, Value: float64(backupStats.SnapshotFailed)},
		}),
	)

	// 审计哈希链：ok=1 / broken=0 / 校验失败=0（与 /api/metrics.counters.audit 同源）。
	auditOK := 0.0
	auditTotal := 0.0
	if res, err := s.Store.VerifyAuditChain(); err == nil {
		auditTotal = float64(res.Total)
		if res.OK {
			auditOK = 1
		}
	}
	out = append(out,
		prom.Gauge("arbiter_audit_chain_ok", "审计哈希链完整（1=完整，0=损坏/校验失败）。", auditOK),
		prom.Gauge("arbiter_audit_events", "审计事件总数（校验时读到的行数）。", auditTotal),
	)

	// 存储与日志大小（字节；与 /api/metrics 的 dbBytes/logBytes/logFiles 同源）。
	logBytes, logFiles := dirStats(prometheusLogDir(s.MetricsLogPath()))
	out = append(out,
		prom.Gauge("arbiter_db_size_bytes", "SQLite 主文件大小（字节；0=不存在/读不到）。", float64(fileSize(s.Store.Path()))),
		prom.Gauge("arbiter_log_size_bytes", "数据目录 logs/ 下一层普通文件合计大小（字节）。", float64(logBytes)),
		prom.Gauge("arbiter_log_files", "数据目录 logs/ 下一层普通文件个数。", float64(logFiles)),
	)

	// 探针可用性（1=可用）：与准入/fail-closed 判定同一事实来源。
	if s.Probes != nil {
		p := s.Probes.Snapshot()
		out = append(out, prom.GaugeFamily("arbiter_probe_up", "探针可用性（1=可用，0=不可用）。", []prom.Sample{
			probeSample("cpu", p.CPUOK),
			probeSample("ram", p.RamOK),
			probeSample("vram", p.VramOK),
		}))
	}

	return out
}

// probeSample 构造一条探针可用性样本。
func probeSample(name string, ok bool) prom.Sample {
	v := 0.0
	if ok {
		v = 1
	}
	return prom.Sample{Labels: []prom.Label{{Name: "probe", Value: name}}, Value: v}
}

// prometheusLogDir 返回日志目录（与 metrics.go 的 dirStats 同一约定：logs/ 是
// MetricsLogPath 的父目录）；空路径返回空串。
func prometheusLogDir(p string) string {
	if p == "" {
		return ""
	}
	if i := strings.LastIndexAny(p, `\/`); i > 0 {
		return p[:i]
	}
	return ""
}
