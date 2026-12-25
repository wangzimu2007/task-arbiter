package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/modelcatalog"
)

type localModelStartReq struct {
	Model   string `json:"model"`
	Context string `json:"context"`
	GrantID string `json:"grantId"`
}

type localModelStopReq struct {
	Model       string `json:"model"`
	StopProcess bool   `json:"stopProcess"`
}

// ServeLocalModelStart 消费桌面签发的 grant 启动一个托管模型。
//
// 安全边界：本入口必须带 grantId；它不会把任务标成 manual，也不绕过
// /api/tasks 的 grant 校验与 /api/acquire 的资源闸门。没有 grant 一律拒绝。
func (s *Server) ServeLocalModelStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req localModelStartReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
		return
	}
	req.GrantID = strings.TrimSpace(req.GrantID)
	if req.GrantID == "" {
		apibase.WriteJSON(w, http.StatusForbidden, apibase.ErrBody("desktop_grant_required", "启动本地模型需要桌面签发的一次性 grant"))
		return
	}
	c, err := s.loadModelCatalog()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("catalog_unavailable", err.Error()))
		return
	}
	m, ok := c.ByID(req.Model)
	if !ok {
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("model_not_found", "未知模型："+req.Model))
		return
	}
	mc, ok := m.ContextByName(req.Context)
	if !ok {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("context_not_found", "未知上下文档位："+req.Context))
		return
	}
	if !m.Managed || strings.TrimSpace(m.StartScript) == "" {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_not_managed", "该模型没有托管启动脚本，只能手动启动后 adopt"))
		return
	}
	if holder := s.findLocalModelTask(m.ID); holder != nil {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_already_running", "该模型已有 holder/task"))
		return
	}
	if other := s.localModelPortHolder(m.Port, m.ID); other != "" {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("port_in_use_by_model", "同一后端端口已被本地模型 "+other+" 占用"))
		return
	}
	// R1-11：标记“启动中”，stop 在启动完成/失败前不释放租约（防 stop-during-start 误释放）。
	s.markLocalModelStarting(m.ID, true)
	defer s.markLocalModelStarting(m.ID, false)

	body, err := json.Marshal(map[string]any{
		"title": "本地模型：" + m.DisplayName + "（" + mc.Name + "）",
		"kind":  "model", "resources": []string{"gpu", "cpu"},
		"durationMin": 240, "priority": "P1", "exclusiveGpu": true,
		"vramGB": ctxVram(mc), "ramGB": m.RamPeakGB,
		"grantId": req.GrantID, "module": "local-llm", "action": m.ID,
		"batchId": "local-model:" + m.ID,
	})
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("encode_failed", err.Error()))
		return
	}
	taskResp, code := s.HandleJSON(http.MethodPost, "/api/tasks", body)
	if code != http.StatusOK {
		apibase.WriteJSON(w, code, taskResp)
		return
	}
	// 预检后可能有别的请求先建好了同批次任务。只有创建者能继续申请租约或清理任务。
	if taskResp["idempotent"] == true {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_already_running", "该模型已有 holder/task"))
		return
	}
	task, _ := taskResp["task"].(map[string]any)
	taskID, _ := task["id"].(string)
	if taskID == "" {
		apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("task_create_failed", "创建任务没有返回 id"))
		return
	}
	// 清理辅助：任何失败都 release + delete，避免留下 pending/approved 垃圾。
	cleanup := func() {
		_, _ = s.HandleJSON(http.MethodPost, "/api/release", []byte(`{"id":"`+taskID+`"}`))
		_, _ = s.HandleJSON(http.MethodPost, "/api/tasks/delete", []byte(`{"id":"`+taskID+`"}`))
	}
	acqBody, _ := json.Marshal(map[string]any{"id": taskID, "ttlMin": 240})
	acqResp, acqCode := s.HandleJSON(http.MethodPost, "/api/acquire", acqBody)
	if acqCode != http.StatusOK || acqResp["ok"] != true {
		cleanup()
		apibase.WriteJSON(w, acqCode, acqResp)
		return
	}
	leaseID := ""
	if lease, ok := acqResp["lease"].(map[string]any); ok {
		leaseID, _ = lease["id"].(string)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	//nolint:gosec // manifest startScript 由桌面管理员维护，非请求输入
	cmd := exec.CommandContext(ctx, "powershell.exe",
		"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", m.StartScript)
	out, launchErr := cmd.CombinedOutput()
	if launchErr != nil {
		cleanup()
		apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("start_failed",
			fmt.Sprintf("启动脚本失败：%v；%s", launchErr, truncateRunes(string(out), 500))))
		return
	}
	if err := localModelHealth(ctx, m.HealthURL, m.HealthModel, m.HealthKind); err != nil {
		cleanup()
		apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("health_failed", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "model": m.ID, "context": mc.Name,
		"taskId": taskID, "leaseId": leaseID,
		"vramGB": ctxVram(mc), "ramGB": m.RamPeakGB,
		"exclusiveGpu": true, "mode": "managed",
	})
}

// ServeLocalModelStop 停止/释放本地模型 holder。
// stopProcess=true 时才调用模型的停止脚本；adopt 只释放记账，不杀用户进程。
func (s *Server) ServeLocalModelStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req localModelStopReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
		return
	}
	c, err := s.loadModelCatalog()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("catalog_unavailable", err.Error()))
		return
	}
	m, ok := c.ByID(req.Model)
	if !ok {
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("model_not_found", "未知模型："+req.Model))
		return
	}
	holder := s.findLocalModelTask(m.ID)
	if holder == nil {
		// 幂等：重复 stop / 并发 stop 时 holder 已被清掉，视为成功，不再 404/502。
		apibase.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "model": m.ID, "released": false, "stopped": false, "alreadyGone": true,
		})
		return
	}
	if s.isLocalModelStarting(m.ID) {
		// 启动脚本仍在跑：此时释放会把仍在拉起的模型变成账本外占用。
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_starting",
			"模型正在启动，暂不能停止；请等启动完成/失败后重试；租约/登记保留"))
		return
	}
	// R1-11：先确认停止，再释放租约/删除任务；失败保留登记，不能把账本先当空闲。
	// stopProcess=true 才尝试实际停止；仅解除登记（stopProcess=false）不碰进程。
	stopped := false
	if req.StopProcess {
		if !m.Managed || strings.TrimSpace(m.StopScript) == "" {
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("stop_not_supported",
				"该模型不是托管模型或未配置 stopScript，无法确认停止；租约/登记保留"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		//nolint:gosec // manifest stopScript 由桌面管理员维护，非请求输入
		cmd := exec.CommandContext(ctx, "powershell.exe",
			"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", m.StopScript)
		if out, err := cmd.CombinedOutput(); err != nil {
			apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("stop_failed",
				fmt.Sprintf("停止脚本失败：%v；%s；租约/登记保留", err, truncateRunes(string(out), 300))))
			return
		}
		// 脚本成功不等于模型已退出：只有 health 明确“未 loaded”才算确认停止；
		// loaded=true/模型不匹配/超时/5xx/无 healthUrl 都保留租约，有限重试后报错。
		var herr error
		for attempt := 0; attempt < 3; attempt++ {
			herr = localModelHealth(r.Context(), m.HealthURL, m.HealthModel, m.HealthKind)
			if herr == nil || errors.Is(herr, errModelNotLoaded) {
				break
			}
			if r.Context().Err() != nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if herr == nil {
			apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("stop_failed",
				"停止脚本已执行，但健康检查仍显示模型 loaded；租约/登记保留，请确认后重试"))
			return
		}
		if !errors.Is(herr, errModelNotLoaded) {
			// 真实 Basalt 停止脚本会关闭服务：连接拒绝（且非启动中）视为已停。
			// 超时/5xx/模型不匹配/无 healthUrl 仍无法确认，保留租约。
			if !(errors.Is(herr, errModelHealthUnreachable) && !s.isLocalModelStarting(m.ID)) {
				apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("stop_failed",
					fmt.Sprintf("无法确认模型已停止（health：%v）；租约/登记保留，请人工确认后重试或用 stopProcess:false 仅解除登记", herr)))
				return
			}
		}
		stopped = true
	}
	// 只有确认停止（或仅解除登记）后才释放租约/删除任务；结果失败要如实返回。
	// 先 release：release 失败时绝不删任务（否则可能留下无租约的 done 任务挡队列）。
	relResp, relCode := s.HandleJSON(http.MethodPost, "/api/release", []byte(`{"id":"`+holder.ID+`"}`))
	if relCode != http.StatusOK {
		apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("stop_failed",
			fmt.Sprintf("释放租约失败（已停止=%v）：release=%d %v；任务/登记保留，请重试", stopped, relCode, relResp)))
		return
	}
	delResp, delCode := s.HandleJSON(http.MethodPost, "/api/tasks/delete", []byte(`{"id":"`+holder.ID+`"}`))
	// 404 表示并发/重复 stop 已把任务删掉，视为幂等成功；其它失败如实返回。
	if delCode != http.StatusOK && delCode != http.StatusNotFound {
		apibase.WriteJSON(w, http.StatusBadGateway, apibase.ErrBody("stop_failed",
			fmt.Sprintf("已释放租约，但删除任务登记失败：delete=%d %v；可用 stopProcess:false 重试收尾", delCode, delResp)))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "model": m.ID, "released": true, "stopped": stopped,
	})
}

func (s *Server) markLocalModelStarting(modelID string, on bool) {
	s.localModelStartMu.Lock()
	defer s.localModelStartMu.Unlock()
	if on {
		if s.localModelStarting == nil {
			s.localModelStarting = make(map[string]int)
		}
		s.localModelStarting[modelID]++
	} else if s.localModelStarting[modelID] > 1 {
		s.localModelStarting[modelID]--
	} else {
		delete(s.localModelStarting, modelID)
	}
}

func (s *Server) isLocalModelStarting(modelID string) bool {
	s.localModelStartMu.Lock()
	defer s.localModelStartMu.Unlock()
	return s.localModelStarting[modelID] > 0
}

func (s *Server) findLocalModelTask(modelID string) *localModelTaskRef {
	st, err := s.Store.Load()
	if err != nil {
		return nil
	}
	batchID := "local-model:" + modelID
	leaseTaskIDs := localModelLeaseTaskIDs(st)
	for i := range st.Tasks {
		if st.Tasks[i].BatchID == batchID && localModelTaskActive(st.Tasks[i], leaseTaskIDs) {
			return &localModelTaskRef{ID: st.Tasks[i].ID, Status: st.Tasks[i].Status}
		}
	}
	return nil
}

// localModelLeaseTaskIDs 返回仍持有租约的 task 集合（用于判断本地模型任务是否活跃）。
func localModelLeaseTaskIDs(st *core.State) map[string]bool {
	out := make(map[string]bool, len(st.Leases))
	for i := range st.Leases {
		out[st.Leases[i].TaskID] = true
	}
	return out
}

// localModelTaskActive 判断一条本地模型 task 是否仍算“在跑/占着端口”。
//
// v1 的 release 会把 task 留成 done（而不是删除），所以历史上用过的模型会留下
// done 的 local-model:* task；它们不代表进程/端口仍被占用。只有仍持有租约，或
// 处于 pending/approved/running/preempted 的任务才应阻挡同模型 start 或同端口
// adopt（A7 2026-12-26：adopt 262k-mtp 被 12/12 的 done task-ebc57a70 误挡 409）。
func localModelTaskActive(t core.Task, leaseTaskIDs map[string]bool) bool {
	if leaseTaskIDs[t.ID] {
		return true
	}
	switch t.Status {
	case core.TaskPending, core.TaskApproved, core.TaskRunning, core.TaskPreempted:
		return true
	default:
		return false
	}
}

type localModelTaskRef struct {
	ID     string
	Status interface{}
}

func ctxVram(c modelcatalog.Context) float64 {
	if c.VramPeakGB > 0 {
		return c.VramPeakGB
	}
	return 0
}

func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// localModelPortHolder 返回同端口上已登记的其他本地模型 id；port=0 不做检查。
// 8095 上 262K/128K/Inkling 共用一个后端端口，互斥必须在入口说清楚。
func (s *Server) localModelPortHolder(port int, exceptID string) string {
	if port <= 0 {
		return ""
	}
	c, err := s.loadModelCatalog()
	if err != nil {
		return ""
	}
	st, err := s.Store.Load()
	if err != nil {
		return ""
	}
	leaseTaskIDs := localModelLeaseTaskIDs(st)
	for _, t := range st.Tasks {
		if !strings.HasPrefix(t.BatchID, "local-model:") {
			continue
		}
		if !localModelTaskActive(t, leaseTaskIDs) {
			continue
		}
		id := strings.TrimPrefix(t.BatchID, "local-model:")
		if id == exceptID {
			continue
		}
		m, ok := c.ByID(id)
		if ok && m.Port == port {
			return id
		}
	}
	return ""
}
