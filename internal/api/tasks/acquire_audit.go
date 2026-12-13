package tasks

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
)

// acquireAuditWriter 透明记录 acquire 的响应状态与 body；不改变任何响应字节。
type acquireAuditWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *acquireAuditWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *acquireAuditWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_, _ = w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

// auditAcquireRejected 在 handler 返回后调用，仅在 409 时写一条审计。
// 只读状态/解析响应；失败不影响已写出的响应。
func (s *Server) auditAcquireRejected(r *http.Request, aw *acquireAuditWriter, taskID string) {
	if aw == nil || aw.status != http.StatusConflict {
		return
	}
	var body map[string]any
	_ = json.Unmarshal(aw.body.Bytes(), &body)
	if body == nil {
		body = map[string]any{}
	}
	code := strings.TrimSpace(stringValue(body["code"]))
	if code == "" {
		code = strings.TrimSpace(stringValue(body["error"]))
	}
	detail := map[string]any{
		"taskId": taskID,
		"code":   code,
		"error":  body["error"],
		"detail": truncateAuditString(stringValue(body["detail"]), 512),
		"status": body["status"],
	}
	if v, ok := body["decision"]; ok {
		detail["decision"] = v
	}
	if st, err := s.Store.Load(); err == nil && st != nil {
		now := s.CurTime()
		access := apibase.AccessView(st, now)
		detail["canRun"] = access["canRun"]
		detail["reason"] = access["reason"]
		if t := FindTask(st, taskID); t != nil {
			detail["resources"] = t.Resources
			if _, ok := detail["decision"]; !ok {
				d := decideApproval(st, t, now)
				detail["decision"] = map[string]any{
					"effect": map[bool]string{true: "allow", false: "defer"}[d.Allow],
					"code":   d.Code, "reason": d.Reason, "source": d.Source,
				}
			}
		}
	}
	if id := obslog.RequestID(r); id != "" {
		detail["requestId"] = id
	}
	RecordEvent(s.Server, "acquire_rejected", ActorOfRequest(r), detail)
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func truncateAuditString(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
