package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/modelcatalog"
)

// localModelsDir 返回本地模型清单目录。
// 默认是工作目录下 config/local-models；服务与桌面壳的 CWD 都是仓库根。
func localModelsDir() string {
	if v := strings.TrimSpace(os.Getenv("ARBITER_LOCAL_MODELS_DIR")); v != "" {
		return v
	}
	return filepath.Join("config", "local-models")
}

func (s *Server) loadModelCatalog() (*modelcatalog.Catalog, error) {
	return modelcatalog.LoadDir(localModelsDir())
}

// ServeLocalModels 处理 GET /api/local-models。
//
// 只读；返回清单与每个模型可选的上下文档位。真正的启动/租约在
// /api/local-models/start（后续阶段）与 task/lease 层完成。
func (s *Server) ServeLocalModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	c, err := s.loadModelCatalog()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("catalog_unavailable", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"dir":    c.Dir,
		"models": c.Models,
	})
}

type localModelPreflightReq struct {
	Model   string `json:"model"`
	Context string `json:"context"`
}

// ServeLocalModelPreflight 处理 POST /api/local-models/preflight。
//
// 只读预检：拿当前 /api/state 的 ledger 与清单估算比较，返回是否放得下、
// 缺口和建议备选档位；不创建任务、不 acquire、不启动任何进程。
func (s *Server) ServeLocalModelPreflight(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req localModelPreflightReq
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
	ctx, ok := m.ContextByName(req.Context)
	if !ok {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("context_not_found", "未知上下文档位："+req.Context))
		return
	}

	freeVram, freeRam := s.localModelAvailable()
	headroom := 0.5
	if !m.ExclusiveGPU {
		headroom = 2.0
	}
	needVram := ctx.VramPeakGB
	if needVram <= 0 {
		needVram = m.VramPeakGB
	}
	fitVram := freeVram >= needVram+headroom
	fitRam := freeRam >= m.RamPeakGB+1.0
	fit := fitVram && fitRam

	options := make([]map[string]any, 0, len(m.Contexts))
	for _, c2 := range m.Contexts {
		if c2.Name == ctx.Name {
			continue
		}
		if freeVram >= c2.VramPeakGB+headroom && freeRam >= m.RamPeakGB+1.0 {
			options = append(options, map[string]any{
				"context": c2.Name, "maxContext": c2.MaxContext,
				"vramPeakGB": c2.VramPeakGB,
			})
		}
	}
	resp := map[string]any{
		"model": m.ID, "context": ctx.Name, "class": m.Class,
		"exclusiveGpu": m.ExclusiveGPU,
		"required": map[string]any{
			"vramGB": needVram, "ramGB": m.RamPeakGB, "headroomGB": headroom,
		},
		"available": map[string]any{
			"vramGB": freeVram, "ramGB": freeRam,
		},
		"fit":        fit,
		"fitVram":    fitVram,
		"fitRam":     fitRam,
		"options":    options,
		"nextAction": "",
	}
	if !fitVram {
		resp["nextAction"] = "close_gpu_apps_or_lower_context"
	} else if !fitRam {
		resp["nextAction"] = "free_ram"
	}
	apibase.WriteJSON(w, http.StatusOK, resp)
}

// localModelAvailable 从 /api/state 的 ledger 取真可用显存/内存。
// 读失败返回 0，让 preflight 明确报不足，而不是假装放得下。
func (s *Server) localModelAvailable() (float64, float64) {
	st, err := s.StateSnapshot()
	if err != nil {
		return 0, 0
	}
	ledger, _ := st["ledger"].(map[string]any)
	if ledger == nil {
		return 0, 0
	}
	vram, _ := ledger["vram"].(map[string]any)
	ram, _ := ledger["ram"].(map[string]any)
	return numberField(vram, "freeRealGB"), numberField(ram, "freeRealGB")
}

func numberField(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	}
	return 0
}
