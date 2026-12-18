package apibase

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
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

// MaxBodyBytes 是统一 JSON 请求体的上限（1MB）：超过 → 400，绝不静默截断。
//
// 为什么不能靠 LimitReader 截断：截断后的前缀可能本身就是合法 JSON（尾随空白、
// 或恰好切在完整对象之后），Unmarshal 会静默成功，客户端拿到 200 而请求体已被
// 悄悄改写。这里多读 1 字节来区分「正好 1MB」与「超过 1MB」。
const MaxBodyBytes = 1 << 20

// Decode 解析 POST 请求体（上限 1MB）；失败时已写出错误响应，调用方直接 return。
//
// 非 POST 直接 405（GET 等无 body 的方法不读 body）；空 body 合法（当零值处理）；
// 超过 MaxBodyBytes 一律 400，不把截断后的前缀当请求解析。
func (s *Server) Decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 POST"))
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json", "读请求体失败"))
		return false
	}
	if len(raw) > MaxBodyBytes {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", "请求体不能超过 1 MB"))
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
	s.mutate(w, false, func(st *core.State, _ AfterCommit) (int, map[string]any) { return fn(st) })
}

// WithStatePersist 用于返回 4xx 但仍然写了东西的场景（例如让路标记）。5xx 不提交。
func (s *Server) WithStatePersist(w http.ResponseWriter, fn func(st *core.State) (int, map[string]any)) {
	s.mutate(w, true, func(st *core.State, _ AfterCommit) (int, map[string]any) { return fn(st) })
}

// AfterCommit 注册本次写入成功后、响应发出前的操作。执行时 Store 锁已释放，
// API 锁仍持有。不要再保存回调内的旧快照，也不要递归调用 API。
type AfterCommit func(func())

// AuditFunc 登记一条与主状态“同一 SQLite 事务”写入的审计事件（UpdateWithAudit）。
// 只用于要求审计不丢的路径；旁路/尽力而为的审计仍走 after + RecordEvent。
type AuditFunc = store.AuditFunc

// WithStateAfter 与 WithState 的保存条件相同，返回值表示状态是否已提交。
func (s *Server) WithStateAfter(w http.ResponseWriter, fn func(*core.State, AfterCommit) (int, map[string]any)) bool {
	return s.mutate(w, false, fn)
}

// WithStatePersistAfter 也提交 4xx 的状态变化（例如 409 让路）。5xx 不提交，
// 保存失败直接返回 500，跳过回调且不再重试。
func (s *Server) WithStatePersistAfter(w http.ResponseWriter, fn func(*core.State, AfterCommit) (int, map[string]any)) bool {
	return s.mutate(w, true, fn)
}

// WithStatePersistAfterAudit 同 WithStatePersistAfter，并允许回调通过 audit 登记
// “与主状态同一 SQLite 事务”的审计事件（W3：lease_reaped_dead_holder）。
// 语义：fn 返回 5xx/未提交 4xx 或 fn 返回 error → 不写；主状态保存失败或事件插入失败
// → 整事务回滚并返回 500（状态与审计同生共死）；after 仍用于通知等旁路动作。
func (s *Server) WithStatePersistAfterAudit(w http.ResponseWriter, fn func(*core.State, AfterCommit, AuditFunc) (int, map[string]any)) bool {
	return s.mutateAudit(w, true, fn)
}

func (s *Server) mutate(w http.ResponseWriter, persistRejection bool, fn func(*core.State, AfterCommit) (int, map[string]any)) bool {
	return s.mutateAudit(w, persistRejection, func(st *core.State, after AfterCommit, _ AuditFunc) (int, map[string]any) {
		return fn(st, after)
	})
}

// mutateAudit 是 mutate 的实现：状态与登记的审计事件在同一个 SQLite 事务里提交。
// 没有登记审计时与旧行为完全一致（Save 仍是一个事务）；W3 回收审计走登记路径，
// 不再依赖 Save 之后的第二个 AppendEvent 事务。
func (s *Server) mutateAudit(w http.ResponseWriter, persistRejection bool, fn func(*core.State, AfterCommit, AuditFunc) (int, map[string]any)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var code int
	var body map[string]any
	var actions []func()
	err := s.Store.UpdateWithAudit(func(st *core.State, audit store.AuditFunc) error {
		code, body = fn(st, func(f func()) { actions = append(actions, f) }, audit)
		if code >= 500 || (code >= 400 && !persistRejection) {
			return ErrSkipSave
		}
		return nil
	})
	if errors.Is(err, ErrSkipSave) {
		WriteJSON(w, code, body)
		return false
	}
	if err != nil {
		if errors.Is(err, store.ErrWritesFrozen) {
			WriteJSON(w, http.StatusServiceUnavailable, ErrBody("write_frozen", "写已冻结（恢复双失败后停写保全副本），需人工恢复；请查看 /api/health 或服务日志/运维文档"))
			return false
		}
		WriteJSON(w, http.StatusInternalServerError, ErrBody("internal_error", err.Error()))
		return false
	}
	for _, action := range actions {
		action()
	}
	WriteJSON(w, code, body)
	return true
}
