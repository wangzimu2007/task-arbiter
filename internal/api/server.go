// Package api 实现 HTTP 层，逐字节兼容 v1 契约（见 docs/API-v1.md）。
package api

import (
	"net/http"
	"os"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// Server = 领域处理器 + 共享基座。
//
// 共享设施（依赖容器、WithState/Decode/CurTime、JSON 写回、账本、耗时日志）已抽到
// internal/apibase；这里内嵌它，靠字段/方法提升让 s.Store、s.Now、s.CurTime()、
// s.WithState(...) 等旧写法继续可用。领域处理器（handleXxx）留在本包。
type Server struct {
	apibase.Server
}

// New 创建 Server。
func New(db *store.DB, probes core.Probes) *Server {
	return &Server{Server: apibase.Server{Store: db, Probes: probes, Policy: core.DefaultAdmitConfig(), Now: time.Now}}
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
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return nil, err
	}
	now := s.CurTime()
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
		"ledger":          s.Ledger(st, p),
		"tasks":           apibase.OrEmpty(st.Tasks),
		"leases":          apibase.OrEmpty(st.Leases),
		"debts":           apibase.OrEmpty(st.Debts),
		"registry":        apibase.OrEmpty(st.Registry),
		"protected":       apibase.OrEmpty(st.Protected),
		"calendar":        apibase.OrEmpty(cal),
		"reserved":        apibase.OrEmpty(st.Reserved),
		"signinWindows":   apibase.OrEmpty(st.SigninWindows),
		"signinDone":      signinDoneToday(st, now),
		"currentSignin":   currentSignin(st, now),
		"currentAway":     apibase.CurrentBlockInfo(st, now, core.PolicyFree),
		"currentReserved": apibase.CurrentBlockInfo(st, now, core.PolicyBusy),
		"awayWindows":     awayWindows(st, now),
		"pending":         apibase.OrEmpty(pendingTasks(st)),
		"expiredLeases":   apibase.OrEmpty(expiredLeases(st)),
		"timetable":       map[string]any{"defaultPolicy": st.Timetable.DefaultPolicy, "termStart": st.Timetable.TermStart, "blocks": apibase.OrEmpty(st.Timetable.Blocks)},
		"policy":          policyOut,
		"reservedLegacy":  resv,
	}, nil
}
