package apibase

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ErrBody 构造 v1 风格的错误体：{"error": code}，detail 非空时附 {"detail": detail}。
func ErrBody(code string, detail string) map[string]any {
	b := map[string]any{"error": code}
	if detail != "" {
		b["detail"] = detail
	}
	return b
}

// ErrSkipSave 表示"这次不写库"（返回 4xx 且没有副作用时）。
//
// 必须与领域处理器里 `return errSkipSave` 是**同一个 error 值**，否则 errors.Is
// 判断失效（曾靠包内同名变量共享，拆包后只能导出这一个值）。
var ErrSkipSave = errors.New("skip save")

// Decode 解析 POST 请求体（上限 1MB）；失败时已写出错误响应，调用方直接 return。
func (s *Server) Decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 POST"))
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json", "读请求体失败"))
		return false
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, dst); err != nil {
			WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json", err.Error()))
			return false
		}
	}
	return true
}

// WithState 在「读状态 → 改 → 条件保存」事务里跑 fn：fn 返回 >=400 时不写库。
func (s *Server) WithState(w http.ResponseWriter, fn func(st *core.State) (int, map[string]any)) {
	s.mutate(w, false, fn)
}

// WithStatePersist 用于返回 4xx 但仍然写了东西的场景（例如让路标记）。
func (s *Server) WithStatePersist(w http.ResponseWriter, fn func(st *core.State) (int, map[string]any)) {
	s.mutate(w, true, fn)
}

// mutate 是 WithState / WithStatePersist 的共同实现：持锁、跑事务、写回响应。
func (s *Server) mutate(w http.ResponseWriter, alwaysSave bool, fn func(st *core.State) (int, map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var code int
	var body map[string]any
	if alwaysSave {
		if err := s.Store.UpdateAlways(func(st *core.State) { code, body = fn(st) }); err != nil {
			WriteJSON(w, http.StatusInternalServerError, ErrBody("internal_error", err.Error()))
			return
		}
	} else {
		err := s.Store.Update(func(st *core.State) error {
			code, body = fn(st)
			if code >= 400 {
				return ErrSkipSave
			}
			return nil
		})
		if err != nil && !errors.Is(err, ErrSkipSave) {
			WriteJSON(w, http.StatusInternalServerError, ErrBody("internal_error", err.Error()))
			return
		}
	}
	WriteJSON(w, code, body)
}
