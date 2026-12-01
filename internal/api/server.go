// Package api 实现 HTTP 层，逐字节兼容 v1 契约（见 docs/API-v1.md）。
package api

import (
	"net/http"
	"os"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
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

// 路由表在 routes.go（Handler）；本文件只留基础端点的 handler 与 /api/state 组装。

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	readable := s.Store.Healthy() == nil
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"pid":           os.Getpid(),
		"stateReadable": readable,
		"version":       core.Version,
	})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	body, err := s.StateSnapshot()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, body)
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

	// T20 任务优先级：**读时计算**，不落库、也不重排 tasks 数组（A/B 契约只允许加字段）。
	//   - 原 tasks 数组保持库里顺序（任务域的历史顺序）；
	//   - tasksByPriority 是「按优先级排好的 id 数组」，给界面做列表排序用；
	//   - st 是 Store.Load() 现读出来的，这里原地填充不会写回（StateSnapshot 不 Save）。
	prioCtx := apibase.PriorityContext(st, now)
	scores := make(map[string]int, len(st.Tasks))
	for i := range st.Tasks {
		st.Tasks[i] = priority.Enrich(st.Tasks[i], prioCtx)
		scores[st.Tasks[i].ID] = st.Tasks[i].PriorityScore
	}
	sortedByPriority := priority.SortTasks(st.Tasks, scores)
	tasksByPriority := make([]string, len(sortedByPriority))
	for i := range sortedByPriority {
		tasksByPriority[i] = sortedByPriority[i].ID
	}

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
		"restoreFloorVramGB":  apibase.RestoreFloorVramGB,
		"restoreFloorRamGB":   apibase.RestoreFloorRamGB,
		"restoreLeaseMin":     apibase.RestoreLeaseMin,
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
		"tasksByPriority": tasksByPriority,
		"leases":          apibase.OrEmpty(st.Leases),
		"debts":           apibase.OrEmpty(st.Debts),
		"registry":        apibase.OrEmpty(st.Registry),
		"protected":       apibase.OrEmpty(st.Protected),
		"calendar":        apibase.OrEmpty(cal),
		"reserved":        apibase.OrEmpty(st.Reserved),
		"signinWindows":   apibase.OrEmpty(st.SigninWindows),
		"signinDone":      apibase.SigninDoneToday(st, now),
		"currentSignin":   apibase.CurrentSignin(st, now),
		"currentAway":     apibase.CurrentBlockInfo(st, now, core.PolicyFree),
		"currentReserved": apibase.CurrentBlockInfo(st, now, core.PolicyBusy),
		"awayWindows":     apibase.AwayWindows(st, now),
		"pending":         apibase.OrEmpty(pendingTasks(st)),
		"expiredLeases":   apibase.OrEmpty(expiredLeases(st)),
		"timetable":       map[string]any{"defaultPolicy": st.Timetable.DefaultPolicy, "termStart": st.Timetable.TermStart, "blocks": apibase.OrEmpty(st.Timetable.Blocks)},
		"policy":          policyOut,
		"reservedLegacy":  resv,
	}, nil
}
