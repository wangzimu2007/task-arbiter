package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// ServeLocalModelGPUProcesses 返回 Windows GPU Process Memory 的 per-process
// local（物理驻留，主口径）/ dedicatedCommitted（WDDM commit 预约量，不是实占）/ shared 用量。
// 它是 WDDM 下的 best-effort 观测，不是准入闸门；实际总量看 nvidia-smi / GPU Adapter Memory。
func (s *Server) ServeLocalModelGPUProcesses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	script, err := filepath.Abs(filepath.Join("scripts", "gpu-process-memory.ps1"))
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("path_failed", err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	//nolint:gosec // script 是仓库内固定脚本路径，参数不含用户输入
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script)
	raw, err := cmd.Output()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("gpu_counters_unavailable", err.Error()))
		return
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("gpu_counters_invalid", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, out)
}
