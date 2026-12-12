package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/modelcatalog"
)

const localModelAdminIDMaxLen = 64

var localModelIDPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?$`)

var localModelReservedIDs = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

func validLocalModelID(id string) bool {
	if len(id) == 0 || len(id) > localModelAdminIDMaxLen {
		return false
	}
	if strings.Contains(id, "..") || strings.HasSuffix(id, ".") {
		return false
	}
	if !localModelIDPattern.MatchString(id) {
		return false
	}
	return !localModelReservedIDs[strings.ToLower(id)]
}

// localModelAdminDecode 支持两种请求体：{"model":{...},"overwrite":true} 或直接 manifest。
func localModelAdminDecode(raw []byte) (m modelcatalog.Model, overwrite bool, err error) {
	var wrapper struct {
		Model     json.RawMessage `json:"model"`
		Overwrite bool            `json:"overwrite"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && len(wrapper.Model) > 0 {
		if err := json.Unmarshal(wrapper.Model, &m); err != nil {
			return m, false, err
		}
		return m, wrapper.Overwrite, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, false, err
	}
	return m, false, nil
}

// ServeLocalModelsAdmin 是模型清单的运行时管理入口。
//
// 仅桌面身份（本机 + client=desktop + capability）可写；新增/更新写单个
// <id>.json，删除前检查是否有 active local-model holder。
func (s *Server) ServeLocalModelsAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	switch r.Method {
	case http.MethodPost:
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_body", "读取请求体失败"))
			return
		}
		m, overwrite, err := localModelAdminDecode(raw)
		if err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
			return
		}
		if err := m.Validate(); err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_manifest", err.Error()))
			return
		}
		if !validLocalModelID(m.ID) {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_id", "非法模型 id（小写字母/数字/._-，64 字符内，禁止 Windows 保留名与路径片段）"))
			return
		}
		dir := localModelsDir()
		path := filepath.Join(dir, m.ID+".json")

		// 先看目标文件自己声明的 id：更新时 id 不一致必须拒绝，不能覆盖别人的清单。
		targetExists := false
		perm := os.FileMode(0o600)
		if info, statErr := os.Stat(path); statErr == nil {
			targetExists = true
			perm = info.Mode().Perm()
			if b, readErr := os.ReadFile(path); readErr == nil { //nolint:gosec // path 由已校验 model ID + 固定 localModelsDir 组成
				var existing struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(b, &existing) == nil && existing.ID != "" && existing.ID != m.ID {
					apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_id_mismatch", "目标文件里声明的 id 与请求不一致"))
					return
				}
			}
		}
		if other := otherManifestWithID(dir, m.ID, path); other != "" {
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("duplicate_model_id", "已有其他文件声明同一 id："+other))
			return
		}
		if targetExists && !overwrite {
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_exists", "模型已存在；更新请传 overwrite=true"))
			return
		}
		if s.localModelActive(m.ID) {
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_in_use", "模型正在运行，先 stop 再更新"))
			return
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("write_failed", err.Error()))
			return
		}
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("encode_failed", err.Error()))
			return
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, append(out, '\n'), perm); err != nil {
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("write_failed", err.Error()))
			return
		}
		_ = os.Chmod(tmp, perm)
		if targetExists {
			_ = os.Remove(path)
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("write_failed", err.Error()))
			return
		}
		apibase.WriteJSON(w, http.StatusOK, map[string]any{
			"ok": true, "model": m.ID, "path": path, "replaced": targetExists,
		})

	case http.MethodDelete:
		var req struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_json", "请求体必须是 JSON"))
			return
		}
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = strings.TrimSpace(req.Model)
		}
		if !validLocalModelID(id) {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_id", "非法模型 id"))
			return
		}
		dir := localModelsDir()
		path := filepath.Join(dir, id+".json")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("model_not_found", "模型不存在"))
			return
		}
		if s.localModelActive(id) {
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("model_in_use", "模型正在运行，先 stop 再删除"))
			return
		}
		if err := os.Remove(path); err != nil {
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("delete_failed", err.Error()))
			return
		}
		apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "model": id, "path": path, "replaced": false})
	default:
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST/DELETE"))
	}
}

// ServeLocalModelsReload 校验目录并返回模型 id；catalog 每请求重读，无需进程重启。
func (s *Server) ServeLocalModelsReload(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	c, err := modelcatalog.LoadDir(localModelsDir())
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("catalog_unavailable", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "dir": c.Dir, "models": len(c.Models), "ids": c.IDs(),
	})
}

func otherManifestWithID(dir, id, target string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if filepath.Clean(p) == filepath.Clean(target) {
			continue
		}
		raw, err := os.ReadFile(p) //nolint:gosec // p 来自固定目录 entries，非用户输入
		if err != nil {
			continue
		}
		var probe struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &probe) == nil && probe.ID == id {
			return p
		}
	}
	return ""
}

func (s *Server) localModelActive(id string) bool {
	st, err := s.Store.Load()
	if err != nil {
		return false
	}
	prefix := "local-model:" + id
	for i := range st.Tasks {
		if st.Tasks[i].BatchID == prefix && st.Tasks[i].Status == core.TaskRunning {
			return true
		}
	}
	for i := range st.Leases {
		for j := range st.Tasks {
			if st.Tasks[j].ID == st.Leases[i].TaskID && st.Tasks[j].BatchID == prefix {
				return true
			}
		}
	}
	return false
}
