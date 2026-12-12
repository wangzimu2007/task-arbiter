package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"net/http"
)

// mediaModelsPath 返回媒体模型清单路径（独立线；不接入媒体运行时）。
func mediaModelsPath() string {
	if v := strings.TrimSpace(os.Getenv("ARBITER_MEDIA_MODELS_FILE")); v != "" {
		return v
	}
	return filepath.Join("config", "media-models-manifests.json")
}

// ServeMediaModels 只读返回媒体模型分类清单。
//
// 媒体运行时（ComfyUI/出图/视频/TTS）是独立线；本端点不启动、不停止、
// 不创建租约，只把媒体侧的资源分类交给调用方参考。
func (s *Server) ServeMediaModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	path := mediaModelsPath()
	raw, err := os.ReadFile(path) //nolint:gosec // mediaModelsPath 来自固定配置路径
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("media_catalog_unavailable", err.Error()))
		return
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("media_catalog_invalid", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"file":  path,
		"media": out,
		"note":  "媒体运行时为独立线；本端点只读分类清单，不启动/停止引擎。",
	})
}
