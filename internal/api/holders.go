package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

type holderReq struct {
	HolderKind  string   `json:"holderKind"`
	Engine      string   `json:"engine"`
	OwnerDomain string   `json:"ownerDomain"`
	Port        int      `json:"port"`
	PID         int      `json:"pid"`
	Resources   []string `json:"resources"`
	VramGB      *float64 `json:"vramGB"`
	RamGB       *float64 `json:"ramGB"`
	TTLMin      int      `json:"ttlMin"`
	BatchID     string   `json:"batchId"`
}

// HoldersView 生成 /api/state 与 /api/holders 共用的 holder 视图。
func (s *Server) HoldersView(st *core.State) []map[string]any {
	out := []map[string]any{}
	if st == nil {
		return out
	}
	catalog, _ := s.loadModelCatalog()
	tasks := map[string]*core.Task{}
	for i := range st.Tasks {
		tasks[st.Tasks[i].ID] = &st.Tasks[i]
	}
	for i := range st.Leases {
		l := &st.Leases[i]
		t := tasks[l.TaskID]
		if t == nil {
			continue
		}
		kind := ""
		engine, owner, modelID := t.Engine, t.OwnerDomain, ""
		port := t.Port
		preemptible := false
		switch {
		case t.HolderKind == "manual-engine":
			kind = "manual-engine"
		case core.IsLocalModelHolder(t):
			kind = "local-model"
			modelID = strings.TrimPrefix(t.BatchID, "local-model:")
			if catalog != nil {
				if m, ok := catalog.ByID(modelID); ok {
					if engine == "" {
						engine = m.Backend
					}
					owner = m.OwnerDomain
					if owner == "" {
						owner = "llm"
					}
					port = m.Port
					preemptible = m.Preemptible
				}
			}
		case core.IsQueueBatchTask(t):
			kind = "queue-batch"
		default:
			continue
		}
		pid := l.HolderPID
		if pid == 0 {
			pid = t.TargetPID
		}
		out = append(out, map[string]any{
			"holderId": t.ID, "taskId": t.ID, "leaseId": l.ID,
			"holderKind": kind, "engine": engine, "ownerDomain": owner,
			"port": port, "pid": pid, "model": modelID,
			"resources": l.Resources, "expiresAt": l.ExpiresAt,
			"preemptible": preemptible,
		})
	}
	return out
}

// ServeHolders 处理 GET/POST /api/holders。
func (s *Server) ServeHolders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		st, err := s.Store.Load()
		if err != nil {
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
			return
		}
		apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "holders": s.HoldersView(st)})
	case http.MethodPost:
		var req holderReq
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
			return
		}
		req.HolderKind = strings.TrimSpace(req.HolderKind)
		req.Engine = strings.TrimSpace(req.Engine)
		req.OwnerDomain = strings.TrimSpace(req.OwnerDomain)
		if req.HolderKind != "manual-engine" {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_holder_kind", "本接口当前只接受 manual-engine"))
			return
		}
		if req.Engine == "" {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "engine 必填"))
			return
		}
		if req.OwnerDomain == "" {
			req.OwnerDomain = "user/manual"
		}
		if req.Port < 0 || req.Port > 65535 || req.PID < 0 {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "port/pid 非法"))
			return
		}
		if req.VramGB == nil || *req.VramGB <= 0 {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "vramGB 必须 >0"))
			return
		}
		ttl := req.TTLMin
		if ttl <= 0 {
			ttl = 30
		}
		if ttl < 5 {
			ttl = 5
		}
		if ttl > 240 {
			ttl = 240
		}
		hasGPU := false
		res := map[string]int{}
		for _, rn := range req.Resources {
			rn = strings.TrimSpace(rn)
			if rn == "" {
				continue
			}
			if rn != "gpu" && rn != "cpu" {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "manual-engine 只支持 gpu/cpu 资源"))
				return
			}
			if rn == "gpu" {
				hasGPU = true
			}
			res[rn] = 1
		}
		if !hasGPU {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "manual-engine 必须声明 gpu 资源"))
			return
		}
		now := s.CurTime()
		holderID := "task-holder-" + core.NewID(8)
		leaseID := "lease-holder-" + core.NewID(8)
		err := s.Store.Update(func(st *core.State) error {
			if core.HasQueueBatchLease(st) {
				return fmt.Errorf("queue_active: queue lease is active")
			}
			if core.HasManualEngineHolder(st) {
				return fmt.Errorf("resource_busy: manual-engine holder already active")
			}
			if core.HasLocalModelHolder(st) {
				return fmt.Errorf("external_model_holder: local-model holder active")
			}
			for i := range st.Leases {
				if st.Leases[i].Resources["gpu"] > 0 {
					return fmt.Errorf("resource_busy: GPU lease active")
				}
			}
			ram := 0.0
			if req.RamGB != nil {
				ram = *req.RamGB
			}
			st.Tasks = append(st.Tasks, core.Task{
				ID: holderID, LeaseID: leaseID, Title: "manual-engine:" + req.Engine, Kind: "manual-engine",
				HolderKind: "manual-engine", Engine: req.Engine, OwnerDomain: req.OwnerDomain,
				Port: req.Port, TargetPID: req.PID, ExclusiveGPU: true,
				Resources: res, VramGB: req.VramGB, RamGB: &ram,
				Status: core.TaskRunning, CreatedAt: core.TimeOf(now),
			})
			st.Leases = append(st.Leases, core.Lease{
				ID: leaseID, TaskID: holderID, Title: "manual-engine:" + req.Engine,
				Resources: res, HolderPID: req.PID,
				StartedAt: core.TimeOf(now), ExpiresAt: core.TimeOf(now.Add(time.Duration(ttl) * time.Minute)),
				GPUCard: "gpu", GPUCardName: "NVIDIA GPU",
			})
			return nil
		})
		if err != nil {
			msg := err.Error()
			code := "resource_busy"
			if strings.HasPrefix(msg, "queue_active:") {
				code = "queue_active"
			} else if strings.HasPrefix(msg, "external_model_holder:") {
				code = "external_model_holder"
			}
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody(code, msg))
			return
		}
		apibase.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "holderId": holderID, "leaseId": leaseID,
			"expiresAt": core.TimeOf(now.Add(time.Duration(ttl) * time.Minute)),
		})
	default:
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET/POST"))
	}
}

// ServeHolderByID 处理 POST /api/holders/{id}/release；幂等，只释放 manual-engine。
func (s *Server) ServeHolderByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/holders/")
	id := strings.TrimSuffix(strings.Trim(rest, "/"), "/release")
	if id == "" || strings.Contains(id, "/") {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "holder id 非法"))
		return
	}
	released := false
	err := s.Store.Update(func(st *core.State) error {
		var taskID string
		for i := range st.Tasks {
			if st.Tasks[i].ID == id || st.Tasks[i].BatchID == id {
				if st.Tasks[i].HolderKind != "manual-engine" {
					return fmt.Errorf("not_holder: 只允许释放 manual-engine holder")
				}
				taskID = st.Tasks[i].ID
				break
			}
		}
		if taskID == "" {
			for i := range st.Leases {
				if st.Leases[i].ID == id {
					return fmt.Errorf("not_holder: 只允许释放 manual-engine holder")
				}
			}
			return nil // 幂等：已不存在视为已释放
		}
		out := st.Tasks[:0]
		for _, t := range st.Tasks {
			if t.ID != taskID {
				out = append(out, t)
			}
		}
		st.Tasks = out
		outL := st.Leases[:0]
		for _, l := range st.Leases {
			if l.TaskID != taskID {
				outL = append(outL, l)
			}
		}
		st.Leases = outL
		released = true
		return nil
	})
	if err != nil {
		code := "not_holder"
		if strings.HasPrefix(err.Error(), "not_holder") {
			code = "not_holder"
		}
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody(code, err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "holderId": id, "released": released})
}

// MaintainGenericHolders 回收过期的 manual-engine holder；只清账本，不杀进程。
func (s *Server) MaintainGenericHolders(now time.Time) int {
	released := 0
	_ = s.Store.Update(func(st *core.State) error {
		expired := map[string]bool{}
		tasks := map[string]*core.Task{}
		for i := range st.Tasks {
			tasks[st.Tasks[i].ID] = &st.Tasks[i]
		}
		for i := range st.Leases {
			l := &st.Leases[i]
			t := tasks[l.TaskID]
			if t != nil && t.HolderKind == "manual-engine" && !l.ExpiresAt.Std().After(now) {
				expired[t.ID] = true
			}
		}
		if len(expired) == 0 {
			return nil
		}
		out := st.Tasks[:0]
		for _, t := range st.Tasks {
			if expired[t.ID] {
				released++
				continue
			}
			out = append(out, t)
		}
		st.Tasks = out
		outL := st.Leases[:0]
		for _, l := range st.Leases {
			if expired[l.TaskID] {
				continue
			}
			outL = append(outL, l)
		}
		st.Leases = outL
		return nil
	})
	return released
}
