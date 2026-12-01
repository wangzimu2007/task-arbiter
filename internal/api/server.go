// Package api 实现 HTTP 层，逐字节兼容 v1 契约（见 docs/API-v1.md）。
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// orEmpty 保证空切片序列化成 [] 而不是 null（v1 的 Python 列表就是这个语义）。
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Server 持有依赖，便于测试注入。
type Server struct {
	Store  *store.DB
	Probes core.Probes
	Policy core.AdmitConfig
	Now    func() time.Time
	// DurationLog 是实测耗时的追加日志（CSV）。空则写 logs/durations.csv。
	DurationLog string

	mu sync.Mutex // 串行化写操作（SQLite 单连接，简单可靠）
}

// New 创建 Server。
func New(db *store.DB, probes core.Probes) *Server {
	return &Server{Store: db, Probes: probes, Policy: core.DefaultAdmitConfig(), Now: time.Now}
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Handler 返回路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	// 新增：实测耗时聚合（v1 没有这个端点，只增不改）
	mux.HandleFunc("/api/duration-stats", s.handleDurationStats)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/tasks", s.handleTasks)
	mux.HandleFunc("/api/tasks/delete", s.handleTaskDelete)
	mux.HandleFunc("/api/approve", s.handleApprove)
	mux.HandleFunc("/api/acquire", s.handleAcquire)
	mux.HandleFunc("/api/release", s.handleRelease)
	mux.HandleFunc("/api/renew", s.handleRenew)
	mux.HandleFunc("/api/calendar", s.handleCalendar)
	mux.HandleFunc("/api/calendar/delete", s.handleCalendarDelete)
	mux.HandleFunc("/api/reserved", s.handleReserved)
	mux.HandleFunc("/api/reserved/delete", s.handleReservedDelete)
	mux.HandleFunc("/api/yield", s.handleYield)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/registry", s.handleRegistry)
	mux.HandleFunc("/api/registry/delete", s.handleRegistryDelete)
	mux.HandleFunc("/api/protected", s.handleProtected)
	mux.HandleFunc("/api/protected/delete", s.handleProtectedDelete)
	mux.HandleFunc("/api/protected/defaults", s.handleProtectedDefaults)
	mux.HandleFunc("/api/signin", s.handleSignin)
	mux.HandleFunc("/api/signin/delete", s.handleSigninDelete)
	mux.HandleFunc("/api/signin/done", s.handleSigninDone)
	mux.HandleFunc("/api/signin/reset", s.handleSigninReset)
	mux.HandleFunc("/api/debts", s.handleDebtCreate)
	mux.HandleFunc("/api/debts/done", s.handleDebtDone)
	mux.HandleFunc("/api/debts/delete", s.handleDebtDelete)
	mux.HandleFunc("/api/debts/due", s.handleDebtDue)
	mux.HandleFunc("/api/debts/take", s.handleDebtTake)
	mux.HandleFunc("/api/debts/repay-start", s.handleDebtRepayStart)
	mux.HandleFunc("/api/debts/request-repay", s.handleDebtRequestRepay)
	mux.HandleFunc("/api/free-slots", s.handleFreeSlots)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	readable := s.Store.Healthy() == nil
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"pid":           os.Getpid(),
		"stateReadable": readable,
		"version":       core.Version,
	})
}

// ledger 计算三态账本（与 v1 的 ledger() 字段对齐）。
func (s *Server) ledger(st *core.State, p core.ProbeResult) map[string]any {
	var reservedVram, reservedRam float64
	for _, d := range st.Debts {
		if d.State != core.DebtOpen && d.State != core.DebtRepaying {
			continue
		}
		switch d.Resource.Kind {
		case "vram":
			reservedVram += d.Resource.AmountGB
		case "ram":
			reservedRam += d.Resource.AmountGB
		}
	}
	round := func(v float64) float64 { return float64(int(v*100+0.5)) / 100 }

	vram := map[string]any{
		"totalGB": nil, "usedGB": nil, "reservedGB": round(reservedVram),
		"freeNowGB": nil, "freeRealGB": nil, "utilPct": nil,
		"ok": p.VramOK, "degraded": !p.VramOK,
	}
	if p.VramOK {
		vram["totalGB"] = round(p.VramTotalGB)
		vram["usedGB"] = round(p.VramUsedGB)
		vram["freeNowGB"] = round(p.VramTotalGB - p.VramUsedGB)
		vram["freeRealGB"] = round(p.VramTotalGB - p.VramUsedGB - reservedVram)
		vram["utilPct"] = p.VramUtilPct
	}

	ram := map[string]any{
		"totalGB": nil, "usedGB": nil, "reservedGB": round(reservedRam),
		"freeNowGB": nil, "freeRealGB": nil, "loadPct": nil,
		"ok": p.RamOK, "degraded": !p.RamOK,
	}
	if p.RamOK {
		ram["totalGB"] = round(p.RamTotalGB)
		ram["usedGB"] = round(p.RamTotalGB - p.RamFreeGB)
		ram["freeNowGB"] = round(p.RamFreeGB)
		ram["freeRealGB"] = round(p.RamFreeGB - reservedRam)
		ram["loadPct"] = p.RamLoadPct
	}

	return map[string]any{
		"vram": vram,
		"ram":  ram,
		"cpu":  map[string]any{"ok": p.CPUOK, "utilPct": p.CPUUtilPct},
		"foreground": map[string]any{"ok": p.ForegroundOK, "detected": p.Foreground,
			"busy": len(p.Foreground) > 0},
		"openDebts": len(st.Debts),
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	body, err := s.StateSnapshot()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// StateSnapshot 组装 /api/state 的响应（HTTP 与 Wails 外壳共用）。
func (s *Server) StateSnapshot() (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return nil, err
	}
	now := s.now()
	p := core.ProbeResult{}
	if s.Probes != nil {
		p = s.Probes.Snapshot()
	}

	usage := core.Usage(st.Leases)
	cal, resv := core.BlocksToLegacy(st.Timetable)

	mode := st.Timetable.ModeAt(now)
	needDefaults := map[string]any{}
	for k, v := range s.Policy.NeedDefaults {
		needDefaults[k] = map[string]any{"vramGB": v.VramGB, "ramGB": v.RamGB}
	}
	policyOut := map[string]any{
		"vramHeadroomGB":      s.Policy.VramHeadroomGB,
		"ramHeadroomGB":       s.Policy.RamHeadroomGB,
		"gpuExclusiveLinePct": s.Policy.GPUExclusiveLinePct,
		"gpuShareCeilingPct":  s.Policy.GPUShareCeilingPct,
		"smallTaskMaxVramGB":  s.Policy.SmallTaskMaxVramGB,
		"cpuGatePct":          s.Policy.CPUGatePct,
		"needDefaultsGB":      needDefaults,
		"expiredGraceMin":     60,
		"maxOverrunMin":       180,
		"restoreFloorVramGB":  restoreFloorVramGB,
		"restoreFloorRamGB":   restoreFloorRamGB,
		"restoreLeaseMin":     restoreLeaseMin,
		"foregroundProcesses": []string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail"},
	}

	return map[string]any{
		"schemaVersion":   st.SchemaVersion,
		"now":             core.TimeOf(now),
		"mode":            string(mode),
		"currentWeek":     core.WeekOf(st.Timetable.TermStart, now),
		"termStart":       st.Timetable.TermStart,
		"settings":        st.Settings,
		"resources":       st.Resources,
		"usage":           usage,
		"ledger":          s.ledger(st, p),
		"tasks":           orEmpty(st.Tasks),
		"leases":          orEmpty(st.Leases),
		"debts":           orEmpty(st.Debts),
		"registry":        orEmpty(st.Registry),
		"protected":       orEmpty(st.Protected),
		"calendar":        orEmpty(cal),
		"reserved":        orEmpty(st.Reserved),
		"signinWindows":   orEmpty(st.SigninWindows),
		"signinDone":      signinDoneToday(st, now),
		"currentSignin":   currentSignin(st, now),
		"currentAway":     currentBlockInfo(st, now, core.PolicyFree),
		"currentReserved": currentBlockInfo(st, now, core.PolicyBusy),
		"awayWindows":     awayWindows(st, now),
		"pending":         orEmpty(pendingTasks(st)),
		"expiredLeases":   orEmpty(expiredLeases(st)),
		"timetable":       map[string]any{"defaultPolicy": st.Timetable.DefaultPolicy, "termStart": st.Timetable.TermStart, "blocks": orEmpty(st.Timetable.Blocks)},
		"policy":          policyOut,
		"reservedLegacy":  resv,
	}, nil
}

// recordDuration 把一次"实测耗时"追加到 CSV，供校准脚本统计中位数。
// 失败只记录不报错：统计是旁路，不能影响释放租约这条主路径。
func (s *Server) recordDuration(title, taskID string, started, ended time.Time, actualMin float64, result string) {
	path := s.DurationLog
	if path == "" {
		base := os.Getenv("ARBITER_LOG_DIR")
		if base == "" {
			base = "logs"
		}
		path = filepath.Join(base, "durations.csv")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if statErr != nil {
		fmt.Fprintln(f, "at,title,taskId,startedAt,endedAt,actualMin,result")
	}
	fmt.Fprintf(f, "%s,%q,%s,%s,%s,%.2f,%s\n",
		ended.Format("2006-01-02 15:04:05"), title, taskID,
		started.Format("2006-01-02 15:04:05"), ended.Format("2006-01-02 15:04:05"),
		actualMin, result)
}
