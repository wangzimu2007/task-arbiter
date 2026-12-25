package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// errModelNotLoaded 是 localModelHealth 的“确认未加载”哨兵：stop 只在该错误下才可释放租约；
// 其它错误（超时/5xx/解析失败/模型不匹配/无 healthUrl）都表示“无法确认已停止”。
var errModelNotLoaded = errors.New("后端未 loaded")

// errModelHealthUnreachable 是“连接被拒绝/端口已关”的哨兵：stop 脚本成功后出现它表示
// 服务已随进程关闭（真实 Basalt 停止脚本会杀掉 8095）；超时/5xx 等仍按“无法确认”保留。
var errModelHealthUnreachable = errors.New("health 连接被拒绝")

// localModelHealth 验证后端 health（不启动进程）。
func localModelHealth(ctx context.Context, healthURL, wantModel, healthKind string) error {
	if strings.TrimSpace(healthURL) == "" {
		return fmt.Errorf("模型没有 healthUrl，无法收养")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		low := strings.ToLower(err.Error())
		if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(low, "actively refused") || strings.Contains(low, "connection refused") {
			return fmt.Errorf("%w: %v", errModelHealthUnreachable, err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("health HTTP %d", resp.StatusCode)
	}
	if strings.EqualFold(strings.TrimSpace(healthKind), "ollama") {
		var ps struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err := json.Unmarshal(raw, &ps); err != nil {
			return fmt.Errorf("ollama /api/ps 解析失败")
		}
		if len(ps.Models) == 0 {
			return errModelNotLoaded
		}
		if wantModel != "" {
			for _, m := range ps.Models {
				if m.Name == wantModel || strings.HasPrefix(m.Name, wantModel+":") {
					return nil
				}
			}
			return fmt.Errorf("ollama 已加载模型列表不含 %s", wantModel)
		}
		return nil
	}
	var body struct {
		Loaded bool   `json:"loaded"`
		Model  string `json:"model"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("health JSON 解析失败")
	}
	if !body.Loaded {
		return errModelNotLoaded
	}
	if wantModel != "" && body.Model != "" && body.Model != wantModel {
		return fmt.Errorf("health 模型不匹配：want %s got %s", wantModel, body.Model)
	}
	return nil
}

type localModelAdoptReq struct {
	Model   string `json:"model"`
	Context string `json:"context"`
}

// ServeLocalModelAdopt 登记一个已经在运行的外部模型为独占 holder。
//
// 只登记资源、不启动/停止进程；要求 health loaded，避免把空后端写进账本。
// 这是手动启动的配套入口；聊天启动必须走后续的 grant/start。
func (s *Server) ServeLocalModelAdopt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req localModelAdoptReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
		return
	}
	c, err := s.loadModelCatalog()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("catalog_unavailable", err.Error()))
		return
	}
	m, ok := resolveLocalModel(c, req.Model)
	if !ok {
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("model_not_found", "未知模型："+req.Model))
		return
	}
	ctxName := strings.TrimSpace(req.Context)
	mc, ok := resolveLocalModelContext(m, ctxName)
	if !ok {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("context_not_found", "未知上下文档位："+ctxName))
		return
	}
	if err := localModelHealth(r.Context(), m.HealthURL, m.HealthModel, m.HealthKind); err != nil {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_not_ready", err.Error()))
		return
	}

	if other := s.localModelPortHolder(m.Port, m.ID); other != "" {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("port_in_use_by_model", "同一后端端口已被本地模型 "+other+" 占用"))
		return
	}
	now := s.CurTime()
	origin := "local-model:" + m.ID
	taskID := "task-" + core.NewID(8)
	leaseID := "lease-" + core.NewID(8)
	title := "本地模型：" + m.DisplayName
	if mc.Name != "" {
		title += "（" + mc.Name + "）"
	}
	err = s.Store.Update(func(st *core.State) error {
		for _, l := range st.Leases {
			if l.Resources["gpu"] == 0 {
				continue
			}
			for i := range st.Tasks {
				if st.Tasks[i].ID == l.TaskID && st.Tasks[i].Origin == origin {
					return fmt.Errorf("该模型已经登记为 holder")
				}
			}
			return fmt.Errorf("GPU 已有其他租约，不能收养为独占 holder")
		}
		vram := mc.VramPeakGB
		ram := m.RamPeakGB
		st.Tasks = append(st.Tasks, core.Task{
			ID: taskID, Title: title, Kind: "model", Priority: "P1",
			ExclusiveGPU: true, BatchID: "local-model:" + m.ID,
			Resources: map[string]int{"gpu": 1, "cpu": 1},
			VramGB:    &vram, RamGB: &ram, Status: core.TaskRunning,
			CreatedAt: core.TimeOf(now), Origin: origin,
			Reason: "外部模型收养（manual/external holder）",
		})
		st.Leases = append(st.Leases, core.Lease{
			ID: leaseID, TaskID: taskID, Title: title,
			Resources: map[string]int{"gpu": 1, "cpu": 1},
			StartedAt: core.TimeOf(now),
			ExpiresAt: core.TimeOf(now.Add(24 * time.Hour)),
			GPUCard:   "gpu", GPUCardName: "NVIDIA GPU",
		})
		return nil
	})
	if err != nil {
		apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("adopt_conflict", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "model": m.ID, "context": mc.Name,
		"taskId": taskID, "leaseId": leaseID,
		"vramGB": mc.VramPeakGB, "ramGB": m.RamPeakGB,
		"exclusiveGpu": true, "mode": "external-holder",
	})
}

type localModelReleaseReq struct {
	Model   string `json:"model"`
	Context string `json:"context"`
}

// ServeLocalModelRelease 释放 external holder；不杀模型进程。
func (s *Server) ServeLocalModelRelease(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req localModelReleaseReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
		return
	}
	c, err := s.loadModelCatalog()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("catalog_unavailable", err.Error()))
		return
	}
	m, ok := resolveLocalModel(c, req.Model)
	if !ok {
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("model_not_found", "未知模型："+req.Model))
		return
	}
	origin := "local-model:" + m.ID
	removed := 0
	err = s.Store.Update(func(st *core.State) error {
		removedTasks := map[string]bool{}
		out := st.Tasks[:0]
		for _, t := range st.Tasks {
			if t.Origin == origin {
				removedTasks[t.ID] = true
				removed++
				continue
			}
			out = append(out, t)
		}
		st.Tasks = out
		outLeases := st.Leases[:0]
		for _, l := range st.Leases {
			if removedTasks[l.TaskID] {
				continue
			}
			outLeases = append(outLeases, l)
		}
		st.Leases = outLeases
		return nil
	})
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("release_failed", err.Error()))
		return
	}
	if removed == 0 {
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("holder_not_found", "没有登记该模型"))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "model": m.ID, "removed": removed})
}
