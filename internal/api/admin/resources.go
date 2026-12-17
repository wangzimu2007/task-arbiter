package admin

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// resourceCaps 只取容量值，供读回/审计（不含 label/color 等展示字段）。
func resourceCaps(m map[string]core.Resource) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = core.EffectiveCapacity(k, v.Capacity)
	}
	return out
}

// effectiveResources 返回实际生效容量（R3-V3 C12/C13）：
//   - foreground 生效上限 1（旧值 >1 也按 1）；
//   - 按卡模式自动发现的卡键（gpu:N/igpu…）计入（它们不受 resources=0 控制）；
//   - 未配置 network 时兼容旧行为按 1；显式 network=0 生效为 0（真禁用）。
//
// 写入的 `resources` 保留用户原值/显式零；`effective` 是实际准入/槽位使用的值。
func (s *Server) effectiveResources(st *core.State) map[string]int {
	out := map[string]int{}
	if st != nil {
		for k, v := range s.StateResourceView(st) {
			out[k] = core.EffectiveCapacity(k, v.Capacity)
		}
	}
	if _, ok := out["network"]; !ok {
		out["network"] = 1
	}
	return out
}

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
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "resources": st.Resources, "effective": s.effectiveResources(st),
		})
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
		// C12：单活动桌面；foreground 只允许 0 或 1。旧库/导入值 >1 在生效侧按 1 钳制，
		// 新写入直接拒绝，避免“配置 2 就允许两个前台任务同时获租”。
		if key == "foreground" && res.Capacity > 1 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "foreground 是单活动桌面，容量只能是 0 或 1"))
			return
		}
		norm[key] = res
	}
	actor := actorOfRequest(r)
	// R3-V3 C13：资源写入与 resources_updated 审计放同一 SQLite 事务（UpdateWithAudit）；
	// 审计失败则整事务回滚、返回 500，不再提交后另写审计并吞错误。整表替换语义不变；
	// 响应同时返回 resources（写入值）与 effective（实际生效值）。
	s.WithStatePersistAfterAudit(w, func(st *core.State, _ apibase.AfterCommit, audit apibase.AuditFunc) (int, map[string]any) {
		before := resourceCaps(st.Resources)
		st.Resources = norm
		after := resourceCaps(norm)
		eff := s.effectiveResources(st)
		audit("resources_updated", actor, map[string]any{"before": before, "after": after, "effective": eff})
		return http.StatusOK, map[string]any{"ok": true, "resources": norm, "effective": eff}
	})
}
