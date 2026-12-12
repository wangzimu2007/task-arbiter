package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

// panicAuditKind 是 HTTP handler panic 兜底后写入 events 表的事件类型。
//
// 前端 AUDIT_KIND_KEYS 没登记这个 kind 也没关系：审计表对未知 kind 原样显示
// （见 dist/index.html 的 auditKindLabel 回退分支），不需要改前端；docs/AUDIT-LOG.md
// 已登记。为什么单独记一类：一次 500 之后要能回答「是哪个请求、什么时候崩的、
// 崩了几次」，只靠服务日志（会被轮转/看不到）不够。
const panicAuditKind = "http_panic_recovered"

// RecoverMiddleware 是 HTTP 层的最后一道兜底：handler（或它调用的中间件）panic 时
// 回 500 + 写一行审计，而不是让 net/http 的默认行为把整个进程带崩。
//
// 为什么必须有：服务以 LocalSystem 常驻，一次写失败把进程崩掉等于机器级调度中断；
// recover 之后进程继续服务，审计里留有现场。
//
// 位置：包在 AccessMiddleware 外层（routes.go），这样鉴权中间件自身的 panic 也兜住。
//
// 审计写入不递归、不死锁：
//   - 直接调 store.InsertEvent 写库，**不经过 HTTP 路由**，不会重新进入本中间件；
//   - InsertEvent 只走 database/sql，不碰业务的 s.mu —— handler 持锁 panic 时，
//     展开过程会先执行它自己的 defer Unlock，再到这里的 recover；
//   - 写审计本身再包一层 recover：审计写失败/再 panic 只记日志，不把「已兜底的 500」
//     变成新的崩溃（与「审计失败绝不影响响应」的既有约定一致）。
func (s *Server) RecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			stack := safego.StackSummary()
			// r.URL.Path 是解码后的请求路径，可含 %0A 等控制字符：用 %q 转义后再写日志，
			// 防止换行/伪造日志行（G706）。method 由 net/http 解析为 token，无控制字符。
			log.Printf("panic 已兜底（http %s %q）：%v；堆栈摘要：%s", r.Method, r.URL.Path, rec, stack) //nolint:gosec // 已用 %q 转义路径（换行/控制字符不可注入），gosec 不建模 %q 才保留理由；method 由 net/http 解析为 token
			s.recordHTTPPanic(r, rec, stack)
			// 不把 panic 文本回给客户端（可能含内部路径/SQL 细节），只给固定文案；
			// 现场在服务日志与审计事件里。
			apibase.WriteJSON(w, http.StatusInternalServerError,
				apibase.ErrBody("internal_error", "服务内部错误（已兜底并记录审计）"))
		}()
		next.ServeHTTP(w, r)
	})
}

// recordHTTPPanic 把一次已兜底的 panic 写进 events 表（旁路，写失败只记日志）。
func (s *Server) recordHTTPPanic(r *http.Request, rec any, stack string) {
	defer func() {
		if rr := recover(); rr != nil {
			log.Printf("警告：panic 审计写入本身 panic（已忽略）：%v", rr)
		}
	}()
	if r == nil {
		return
	}
	if s == nil || s.Store == nil {
		return // 嵌入式/未注入存储：日志已记，审计跳过。
	}
	actor := "api"
	if apibase.IsDesktopRequest(r) {
		actor = "desktop"
	}
	detail, err := json.Marshal(map[string]string{
		"method": r.Method,
		// 只记 path、不记 RawQuery：/api/ics 允许 ?token=，query 里可能带令牌。
		"path":  r.URL.Path,
		"panic": fmt.Sprint(rec),
		"stack": stack,
	})
	if err != nil {
		log.Printf("警告：panic 审计序列化失败（已忽略）：%v", err)
		return
	}
	if err := s.Store.AppendEvent(panicAuditKind, actor, string(detail), s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：panic 审计写入失败（已忽略）：%v", err)
	}
}
