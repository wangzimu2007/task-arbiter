package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

type approvalGrant struct {
	ID      string `json:"id"`
	Scope   string `json:"scope"` // batch|gpu
	BatchID string `json:"batchId,omitempty"`
	// P0 模块能力授权元数据；可选，旧调用方不传时行为不变。
	Module    string         `json:"module,omitempty"`
	Actions   []string       `json:"actions,omitempty"`
	Audience  string         `json:"audience,omitempty"`
	Details   []grantDetail  `json:"authorizationDetails,omitempty"`
	Resources map[string]int `json:"resources,omitempty"`
	VramGB    *float64       `json:"vramGB,omitempty"`
	MaxUses   int            `json:"maxUses"`
	Uses      int            `json:"uses"`
	IssuedBy  string         `json:"issuedBy"`
	CreatedAt time.Time      `json:"createdAt"`
	ExpiresAt time.Time      `json:"expiresAt"`
	Revoked   bool           `json:"revoked"`
}

// grantDetail 是 authorization_details[] 的单个模块授权项（P2 模型层）。
type grantDetail struct {
	Module    string         `json:"module"`
	Actions   []string       `json:"actions"`
	Resources map[string]int `json:"resources,omitempty"`
	VramGB    *float64       `json:"vramGB,omitempty"`
}

func (s *Server) ensureGrants() {
	s.grantMu.Lock()
	if s.grants == nil {
		s.grants = map[string]*approvalGrant{}
	}
	s.grantMu.Unlock()
}

func (g *approvalGrant) view() map[string]any {
	return map[string]any{
		"id": g.ID, "scope": g.Scope, "batchId": g.BatchID,
		"module": g.Module, "actions": g.Actions, "audience": g.Audience,
		"authorizationDetails": g.Details,
		"resources":            g.Resources, "vramGB": g.VramGB,
		"maxUses": g.MaxUses, "uses": g.Uses, "issuedBy": g.IssuedBy,
		"createdAt": g.CreatedAt, "expiresAt": g.ExpiresAt, "revoked": g.Revoked,
	}
}

// handleGrants 处理 GET /api/approval/grants 与 POST /api/approval/grants。
// 只有桌面 capability 能签发/查看；模型/普通本机脚本一律 403。
func (s *Server) handleGrants(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	s.ensureGrants()
	switch r.Method {
	case http.MethodGet:
		s.grantMu.Lock()
		out := make([]map[string]any, 0, len(s.grants))
		for _, g := range s.grants {
			out = append(out, g.view())
		}
		s.grantMu.Unlock()
		apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "grants": out})
	case http.MethodPost:
		var req struct {
			Scope                string         `json:"scope"`
			BatchID              string         `json:"batchId"`
			Module               string         `json:"module"`
			Actions              []string       `json:"actions"`
			Audience             string         `json:"audience"`
			AuthorizationDetails []grantDetail  `json:"authorizationDetails"`
			Resources            map[string]int `json:"resources"`
			VramGB               *float64       `json:"vramGB"`
			MaxUses              *int           `json:"maxUses"`
			TTLMin               *int           `json:"ttlMin"`
		}
		if !s.Decode(w, r, &req) {
			return
		}
		scope := strings.ToLower(strings.TrimSpace(req.Scope))
		if scope != "batch" && scope != "gpu" {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "scope 只能是 batch/gpu"))
			return
		}
		module := strings.TrimSpace(req.Module)
		audience := strings.TrimSpace(req.Audience)
		actions := make([]string, 0, len(req.Actions))
		for _, a := range req.Actions {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			if len(actions) >= 16 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "actions 最多 16 个"))
				return
			}
			if len(a) > 64 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "action 最长 64 字符"))
				return
			}
			actions = append(actions, a)
		}
		if len(module) > 64 || len(audience) > 64 {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "module/audience 最长 64 字符"))
			return
		}
		if len(actions) > 0 && module == "" {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "提供 actions 时必须提供 module"))
			return
		}
		details := make([]grantDetail, 0, len(req.AuthorizationDetails))
		if len(req.AuthorizationDetails) > 8 {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "authorizationDetails 最多 8 项"))
			return
		}
		for _, d := range req.AuthorizationDetails {
			d.Module = strings.TrimSpace(d.Module)
			if d.Module == "" || len(d.Module) > 64 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "每个 authorizationDetail 必须有 module（≤64）"))
				return
			}
			if len(d.Actions) == 0 || len(d.Actions) > 16 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "每个 authorizationDetail 需要 1..16 个 action"))
				return
			}
			for _, a := range d.Actions {
				if strings.TrimSpace(a) == "" || len(a) > 64 {
					apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "action 长度必须 1..64"))
					return
				}
				if strings.EqualFold(a, "foreground") {
					apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "authorizationDetails 不允许 foreground"))
					return
				}
			}
			for res, n := range d.Resources {
				if strings.EqualFold(res, "foreground") || n < 0 {
					apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "authorizationDetails 资源非法"))
					return
				}
			}
			if d.VramGB != nil && *d.VramGB < 0 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "vramGB 不能为负"))
				return
			}
			details = append(details, d)
		}
		if len(details) > 0 && scope != "batch" {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "authorizationDetails 仅支持 scope=batch"))
			return
		}
		if scope == "batch" && strings.TrimSpace(req.BatchID) == "" {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "scope=batch 必须提供 batchId"))
			return
		}
		if scope == "gpu" && (req.VramGB == nil || *req.VramGB <= 0) {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "scope=gpu 必须提供 vramGB>0"))
			return
		}
		for res := range req.Resources {
			if res == "foreground" {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "grant 不允许 foreground"))
				return
			}
		}
		maxUses := 1
		if req.MaxUses != nil {
			if *req.MaxUses < 1 || *req.MaxUses > 100 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "maxUses 必须在 1..100"))
				return
			}
			maxUses = *req.MaxUses
		}
		ttl := 30
		if req.TTLMin != nil {
			if *req.TTLMin < 1 || *req.TTLMin > 240 {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "ttlMin 必须在 1..240"))
				return
			}
			ttl = *req.TTLMin
		}
		now := s.CurTime()
		g := &approvalGrant{
			ID: "grant-" + core.NewID(10), Scope: scope,
			BatchID: strings.TrimSpace(req.BatchID), Module: module,
			Actions: actions, Audience: audience, Details: details, Resources: req.Resources,
			VramGB: req.VramGB, MaxUses: maxUses, IssuedBy: "desktop",
			CreatedAt: now, ExpiresAt: now.Add(time.Duration(ttl) * time.Minute),
		}
		s.grantMu.Lock()
		s.grants[g.ID] = g
		s.grantMu.Unlock()
		apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "grant": g.view()})
	default:
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET/POST"))
	}
}

// handleGrantByID 处理 POST /api/approval/grants/{id}/revoke。
func (s *Server) handleGrantByID(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/approval/grants/")
	id := strings.TrimSuffix(path, "/revoke")
	if id == "" || id == path || !strings.HasSuffix(path, "/revoke") {
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("not_found", "grant 路径不存在"))
		return
	}
	s.ensureGrants()
	s.grantMu.Lock()
	g := s.grants[id]
	if g == nil {
		s.grantMu.Unlock()
		apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("grant_not_found", "grant 不存在"))
		return
	}
	g.Revoked = true
	s.grantMu.Unlock()
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "grant": g.view()})
}

// validateGrantLocked 校验 grant 是否可用于当前任务；调用方必须持有 grantMu。
func (s *Server) validateGrantLocked(g *approvalGrant, scope, batchID string, resources map[string]int, vramGB *float64) (int, string) {
	if g == nil {
		return http.StatusNotFound, "grant_not_found"
	}
	if g.Revoked {
		return http.StatusForbidden, "grant_revoked"
	}
	if s.CurTime().After(g.ExpiresAt) {
		return http.StatusForbidden, "grant_expired"
	}
	if g.Uses >= g.MaxUses {
		return http.StatusForbidden, "grant_exhausted"
	}
	if scope != "" && g.Scope != scope {
		return http.StatusForbidden, "grant_scope_mismatch"
	}
	if g.Scope == "batch" && batchID != g.BatchID {
		return http.StatusForbidden, "grant_batch_mismatch"
	}
	if g.Scope == "gpu" {
		if vramGB == nil || *vramGB <= 0 || g.VramGB == nil || *vramGB > *g.VramGB+1e-9 {
			return http.StatusForbidden, "grant_resource_mismatch"
		}
	}
	for res := range resources {
		if res == "foreground" {
			return http.StatusForbidden, "grant_foreground_forbidden"
		}
	}
	return http.StatusOK, ""
}

// consumeGrant 原子消费一次 grant 并返回错误码/错误码字符串。
func (s *Server) consumeGrant(id, scope, batchID string, resources map[string]int, vramGB *float64) (string, int) {
	if strings.TrimSpace(id) == "" {
		return "", 0
	}
	s.ensureGrants()
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	g := s.grants[id]
	code, errCode := s.validateGrantLocked(g, scope, batchID, resources, vramGB)
	if code != http.StatusOK {
		return errCode, code
	}
	g.Uses++
	return "", 0
}

// consumeGrantForTask 按 grant 自身 scope 校验并消费；旧调用无 module/action。
func (s *Server) consumeGrantForTask(id, batchID string, resources map[string]int, vramGB *float64) (string, int) {
	return s.consumeGrantForTaskScoped(id, batchID, "", "", resources, vramGB)
}

// consumeGrantForTaskScoped 支持多模块 authorizationDetails[]：task 提供 module/action 时
// 必须匹配某个 detail；旧单模块 grant 不传 module/action 时保持旧行为。
func (s *Server) consumeGrantForTaskScoped(id, batchID, module, action string, resources map[string]int, vramGB *float64) (string, int) {
	if strings.TrimSpace(id) == "" {
		return "", 0
	}
	module = strings.TrimSpace(module)
	action = strings.TrimSpace(action)
	s.ensureGrants()
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	g := s.grants[id]
	if g == nil {
		return "grant_not_found", http.StatusNotFound
	}
	code, errCode := s.validateGrantLocked(g, g.Scope, batchID, resources, vramGB)
	if code != http.StatusOK {
		return errCode, code
	}
	if g.Scope == "gpu" {
		hasGPU := false
		for k := range resources {
			if strings.HasPrefix(strings.ToLower(k), "gpu") || strings.EqualFold(k, "igpu") {
				hasGPU = true
				break
			}
		}
		if !hasGPU {
			return "grant_resource_mismatch", http.StatusForbidden
		}
	}
	// 多模块 details：module/action 必填，且必须命中某个 detail。
	if len(g.Details) > 0 {
		if module == "" || action == "" {
			return "grant_scope_required", http.StatusForbidden
		}
		matched := false
		for _, d := range g.Details {
			if d.Module != module || !grantContainsString(d.Actions, action) {
				continue
			}
			if !grantResourcesWithin(resources, d.Resources) {
				return "grant_resource_mismatch", http.StatusForbidden
			}
			if d.VramGB != nil && vramGB != nil && *vramGB > *d.VramGB+1e-9 {
				return "grant_resource_mismatch", http.StatusForbidden
			}
			matched = true
			break
		}
		if !matched {
			// 若 module 命中但 action/资源不命中，错误更精确。
			for _, d := range g.Details {
				if d.Module == module {
					return "grant_scope_mismatch", http.StatusForbidden
				}
			}
			return "grant_scope_mismatch", http.StatusForbidden
		}
	} else if module != "" {
		if g.Module != "" && g.Module != module {
			return "grant_scope_mismatch", http.StatusForbidden
		}
		if action != "" && len(g.Actions) > 0 && !grantContainsString(g.Actions, action) {
			return "grant_scope_mismatch", http.StatusForbidden
		}
	}
	g.Uses++
	return "", 0
}

func grantContainsString(items []string, want string) bool {
	for _, item := range items {
		if strings.TrimSpace(item) == want {
			return true
		}
	}
	return false
}

func grantResourcesWithin(requested, allowed map[string]int) bool {
	if len(allowed) == 0 {
		return true
	}
	for res, n := range requested {
		if res == "foreground" {
			return false
		}
		limit, ok := allowed[res]
		if !ok || n > limit {
			return false
		}
	}
	return true
}

// grantError 把 consumeGrant 的错误码转成统一响应体。
func grantError(w http.ResponseWriter, code int, errCode string) {
	msg := map[string]string{
		"grant_not_found":            "grant 不存在",
		"grant_revoked":              "grant 已撤销",
		"grant_expired":              "grant 已过期",
		"grant_exhausted":            "grant 使用次数已耗尽",
		"grant_scope_mismatch":       "grant 范围不匹配",
		"grant_batch_mismatch":       "batchId 与 grant 不匹配",
		"grant_resource_mismatch":    "资源超出 grant 允许范围",
		"grant_foreground_forbidden": "grant 不允许 foreground",
		"grant_scope_required":       "多模块 grant 需要 module/action",
	}[errCode]
	if msg == "" {
		msg = errCode
	}
	apibase.WriteJSON(w, code, apibase.ErrBody(errCode, fmt.Sprintf("%s（%s）", msg, errCode)))
}
