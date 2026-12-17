package admin

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// resourcesKeyRe 限制资源键：cpu/gpu/foreground/network/io/disk/ram/vram 与 GPU 卡键 gpu:0...。
var resourcesKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_:-]{0,31}$`)

const (
	maxResourceEntries    = 32
	maxResourceCapacity   = 1024
)

// handleResources 是空机基础容量的显式配置入口（R2-02/03 / R3-V1 A2/A3）。
//
// GET  /api/resources → {"ok":true,"resources":{...}}
// POST/PUT /api/resources {"resources":{"cpu":{"capacity":2},"gpu":{"capacity":0},...}}
//
// 仅本机可调；写请求受现有访问控制中间件约束（只读档下本机代理被 403，桌面端豁免）。
// 一旦保存即写 meta.resources.initialized，空机启动不再自动回填默认容量；显式零容量
// 与“未配置”因此可区分。容量并非运行时自动发现；GPU 卡键可写 gpu:0 等。
func (s *Server) handleResources(w http.ResponseWriter, r *http.Request) {
	if !s.RequireLoopback(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		st, err := s.Store.Load()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody("io_error", err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resources": st.Resources})
		return
	case http.MethodPost, http.MethodPut:
	default:
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET/POST/PUT"))
		return
	}
	var req struct {
		Resources map[string]core.Resource `json:"resources"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if req.Resources == nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "缺少 resources 对象（可为空对象表示显式无槽位）"))
		return
	}
	if len(req.Resources) > maxResourceEntries {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "resources 最多 32 项"))
		return
	}
	norm := make(map[string]core.Resource, len(req.Resources))
	for rawKey, res := range req.Resources {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if !resourcesKeyRe.MatchString(key) {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "资源键不合法："+rawKey+"（允许小写字母/数字/下划线/冒号/连字符，≤32 字符）"))
			return
		}
		if _, dup := norm[key]; dup {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "资源键重复（trim/小写后）："+key))
			return
		}
		if res.Capacity < 0 || res.Capacity > maxResourceCapacity {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "资源容量必须在 0..1024："+key))
			return
		}
		norm[key] = res
	}
	actor := actorOfRequest(r)
	var before map[string]core.Resource
	code, body := 0, map[string]any(nil)
	s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		before = make(map[string]core.Resource, len(st.Resources))
		for k, v := range st.Resources {
			before[k] = v
		}
		st.Resources = norm
		after(func() {
			detail, _ := json.Marshal(map[string]any{"before": before, "after": norm})
			_ = s.Store.AppendEvent("resources_updated", actor, string(detail), s.CurTime().Format("2006-01-02T15:04:05"))
		})
		code = http.StatusOK
		body = map[string]any{"ok": true, "resources": norm}
		return code, body
	})
}
