package admin

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 登记表 ----------

// handleRegistry 新增/更新登记项（v1 语义：按 name 覆盖并追加到末尾）。
func (s *Server) handleRegistry(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string   `json:"name"`
		Title       string   `json:"title"`
		Resources   []string `json:"resources"`
		DurationMin *int     `json:"durationMin"`
		Priority    string   `json:"priority"`
		Preapproved *bool    `json:"preapproved"`
		Kind        string   `json:"kind"`
		Enabled     *bool    `json:"enabled"`
		Mode        *string  `json:"mode"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, errBody("name required", "name 必填"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		// 资源名必须存在，过滤后为空就退回 cpu（v1 行为）。
		// T49：资源视图里多卡机器会带 GPU 卡键（gpu:1/igpu），登记表可直接登记到某张卡。
		resources := s.StateResourceView(st)
		res := []string{}
		for _, x := range req.Resources {
			if _, ok := resources[x]; ok {
				res = append(res, x)
			}
		}
		if len(res) == 0 {
			res = []string{"cpu"}
		}
		dur := 30
		if req.DurationMin != nil {
			if *req.DurationMin < 1 || *req.DurationMin > 1440 {
				return http.StatusBadRequest, errBody("invalid_param", "durationMin 必须在 1..1440")
			}
			dur = *req.DurationMin
		}
		title := req.Title
		if title == "" {
			title = name
		}
		pre := false
		if req.Preapproved != nil {
			pre = *req.Preapproved
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		priority := req.Priority
		if priority == "" {
			priority = "P2"
		}
		mode := ""
		if req.Mode != nil {
			mode = strings.ToLower(strings.TrimSpace(*req.Mode))
			if mode != "" && !validRegistryMode(mode) {
				return http.StatusBadRequest, errBody("invalid_param", "mode 只能是 foreground/cloud/background/headless")
			}
		} else {
			// 更新时不传 mode = 保留原值；新建时为空。
			for i := range st.Registry {
				if st.Registry[i].Name == name {
					mode = st.Registry[i].Mode
					break
				}
			}
		}
		if mode == "foreground" && !containsResource(res, "foreground") {
			// 可能是漏标：保留旧行为，只告警，不拒绝。
		}
		if (mode == "cloud" || mode == "background" || mode == "headless") && containsResource(res, "foreground") {
			return http.StatusBadRequest, errBody("invalid_param", "mode="+mode+" 不应包含 foreground 资源")
		}
		if mode == "cloud" && containsResource(res, "gpu") {
			return http.StatusBadRequest, errBody("invalid_param", "mode=cloud 不应包含 gpu 资源")
		}
		entry := core.RegistryEntry{
			Name: name, Title: title, Resources: res, DurationMin: dur,
			Priority: priority, Preapproved: pre, Kind: req.Kind, Enabled: enabled, Mode: mode,
		}
		// P2a dry-run/Audit：只记录形状问题，不拒绝、不改登记表。
		shapeWarnings := registryShapeWarnings(entry)
		if len(shapeWarnings) > 0 {
			if detail, err := json.Marshal(map[string]any{
				"name": name, "kind": entry.Kind, "resources": res, "warnings": shapeWarnings,
			}); err == nil {
				_ = s.Store.InsertEvent("registry_shape_warning", "registry", string(detail), s.CurTime().Format("2006-01-02T15:04:05"))
			}
		}
		kept := st.Registry[:0]
		for _, x := range st.Registry {
			if x.Name != name {
				kept = append(kept, x)
			}
		}
		st.Registry = append(kept, entry)
		return http.StatusOK, map[string]any{"ok": true, "entry": entry, "warnings": shapeWarnings}
	})
}

// handleRegistryDelete 按 name 删除。
func (s *Server) handleRegistryDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		before := len(st.Registry)
		kept := st.Registry[:0]
		for _, x := range st.Registry {
			if x.Name != req.Name {
				kept = append(kept, x)
			}
		}
		st.Registry = kept
		return http.StatusOK, map[string]any{"ok": true, "removed": before - len(st.Registry)}
	})
}

func validRegistryMode(mode string) bool {
	switch mode {
	case "foreground", "cloud", "background", "headless":
		return true
	}
	return false
}

func containsResource(res []string, name string) bool {
	for _, r := range res {
		if strings.EqualFold(r, name) {
			return true
		}
	}
	return false
}

func registryShapeWarnings(e core.RegistryEntry) []string {
	var w []string
	has := func(x string) bool {
		for _, r := range e.Resources {
			if strings.EqualFold(r, x) {
				return true
			}
		}
		return false
	}
	if e.Mode == "foreground" && !has("foreground") {
		w = append(w, "mode=foreground 但未登记 foreground 资源（可能是漏标）")
	}
	if e.Mode == "" && has("foreground") {
		w = append(w, "未设置 mode，但登记了 foreground（建议补 mode=foreground）")
	}
	switch strings.ToLower(strings.TrimSpace(e.Kind)) {
	case "game":
		if !has("foreground") {
			w = append(w, "kind=game 但未登记 foreground")
		}
		if !has("gpu") {
			w = append(w, "kind=game 但未登记 gpu")
		}
	case "game-bg":
		if has("foreground") {
			w = append(w, "kind=game-bg 不应登记 foreground")
		}
	case "image", "video", "model":
		if !has("gpu") {
			w = append(w, "kind="+e.Kind+" 但未登记 gpu")
		}
	}
	return w
}
