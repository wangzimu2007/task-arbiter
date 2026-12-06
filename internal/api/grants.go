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
	Resources map[string]int `json:"resources,omitempty"`
	VramGB    *float64       `json:"vramGB,omitempty"`
	MaxUses   int            `json:"maxUses"`
	Uses      int            `json:"uses"`
	IssuedBy  string         `json:"issuedBy"`
	CreatedAt time.Time      `json:"createdAt"`
	ExpiresAt time.Time      `json:"expiresAt"`
	Revoked   bool           `json:"revoked"`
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
		"resources": g.Resources, "vramGB": g.VramGB,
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
			Scope     string         `json:"scope"`
			BatchID   string         `json:"batchId"`
			Module    string         `json:"module"`
			Actions   []string       `json:"actions"`
			Audience  string         `json:"audience"`
			Resources map[string]int `json:"resources"`
			VramGB    *float64       `json:"vramGB"`
			MaxUses   *int           `json:"maxUses"`
			TTLMin    *int           `json:"ttlMin"`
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
			Actions: actions, Audience: audience, Resources: req.Resources,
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

// consumeGrantForTask 按 grant 自身 scope 校验并消费；返回错误码/HTTP 状态。
func (s *Server) consumeGrantForTask(id, batchID string, resources map[string]int, vramGB *float64) (string, int) {
	if strings.TrimSpace(id) == "" {
		return "", 0
	}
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
	g.Uses++
	return "", 0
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
	}[errCode]
	if msg == "" {
		msg = errCode
	}
	apibase.WriteJSON(w, code, apibase.ErrBody(errCode, fmt.Sprintf("%s（%s）", msg, errCode)))
}
