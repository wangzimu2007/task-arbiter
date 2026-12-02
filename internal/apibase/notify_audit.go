package apibase

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/notifylog"
	"github.com/wangzimu2007/task-arbiter/internal/procctl"
)

// 本文件是 P0（2026-12-03）通知审计的公共设施：
//   - 持久化投递记录（notifylog）；
//   - 调用方 PID/进程名归属（HolderPIDLookup + procctl.ProcessImagePath）；
//   - /api/notify/wechat 的同内容去重窗口；
//   - notify_sent / notify_failed / notify_deduped 审计事件。
//
// 约束：不记录 URL/token/正文明文；日志/审计里的标题最长 200 字符；错误文本已脱敏。

const (
	// notifyDedupeWindow 是 /api/notify/wechat 同内容去重窗口（P0）。
	notifyDedupeWindow = 60 * time.Second
	// notifyTitleMaxRunes 限制落盘标题长度，避免把长正文塞进标题字段。
	notifyTitleMaxRunes = 200
)

// NotifyLog 返回持久化通知日志（懒初始化）。
func (s *Server) NotifyLog() *notifylog.Log {
	s.notifyLogOnce.Do(func() {
		path := strings.TrimSpace(s.NotifyLogPath)
		if path == "" {
			path = filepath.Join(s.dataDir(), "logs", "notify-deliveries.jsonl")
		}
		s.notifyLog = notifylog.New(path)
	})
	return s.notifyLog
}

// CallerInfo 返回当前 HTTP 请求的调用方 PID 与可执行文件名（能拿到时）。
//
// 生产由 HolderPIDLookup（GetExtendedTcpTable 反查源端口）提供 PID；进程名再通过
// QueryFullProcessImageName 取 basename。拿不到时返回 (0,"")，不阻塞请求。
func (s *Server) CallerInfo(r *http.Request) (int, string) {
	if r == nil || s.HolderPIDLookup == nil {
		return 0, ""
	}
	pid := s.HolderPIDLookup(r.RemoteAddr)
	if pid <= 0 {
		return 0, ""
	}
	name := ""
	if p, err := procctl.ProcessImagePath(pid); err == nil {
		name = filepath.Base(p)
	}
	return pid, name
}

// notifyActor 是审计事件 actor：桌面身份 vs 普通 API。
func notifyActor(r *http.Request) string {
	if r != nil && strings.EqualFold(r.Header.Get(HeaderClient), ClientDesktop) {
		return "desktop"
	}
	return "api"
}

// clipTitle 限制标题长度（rune 安全）。
func clipTitle(v string) string {
	v = strings.TrimSpace(v)
	rs := []rune(v)
	if len(rs) > notifyTitleMaxRunes {
		return string(rs[:notifyTitleMaxRunes]) + "…"
	}
	return v
}

// notifyDedupeKey 是 /api/notify/wechat 的内容去重键（标题+正文哈希）。
func notifyDedupeKey(title, body string) string { return notifylog.HashBody(title, body) }

// notifyDuplicate 判断 key 是否在去重窗口内已成功发送过。
func (s *Server) notifyDuplicate(key string, now time.Time) bool {
	if key == "" {
		return false
	}
	s.notifyDedupeMu.Lock()
	defer s.notifyDedupeMu.Unlock()
	if s.notifyDedupe == nil {
		s.notifyDedupe = map[string]time.Time{}
	}
	for k, at := range s.notifyDedupe {
		if now.Sub(at) > notifyDedupeWindow {
			delete(s.notifyDedupe, k)
		}
	}
	if at, ok := s.notifyDedupe[key]; ok && now.Sub(at) <= notifyDedupeWindow {
		return true
	}
	return false
}

// markNotifySent 记录一次成功发送，供去重窗口判断。
func (s *Server) markNotifySent(key string, now time.Time) {
	if key == "" {
		return
	}
	s.notifyDedupeMu.Lock()
	if s.notifyDedupe == nil {
		s.notifyDedupe = map[string]time.Time{}
	}
	s.notifyDedupe[key] = now
	s.notifyDedupeMu.Unlock()
}

// RecordNotification 把一条投递事实写持久化日志 + 审计事件 + 服务日志。
//
// 审计事件按状态选择 kind：sent→notify_sent、failed/auth_failed→notify_failed、
// deduped→notify_deduped、其它→notify_skipped。审计 detail 不含正文/URL/token。
func (s *Server) RecordNotification(r *http.Request, rec notifylog.Record) {
	if rec.At == "" {
		rec.At = s.CurTime().Format(time.RFC3339)
	}
	rec.Title = clipTitle(rec.Title)
	if err := s.NotifyLog().Append(rec); err != nil {
		log.Printf("通知审计：写持久化日志失败（不影响通知）：%v", err)
	}
	kind := "notify_skipped"
	switch rec.Status {
	case "sent":
		kind = "notify_sent"
	case "failed", "auth_failed":
		kind = "notify_failed"
	case "deduped":
		kind = "notify_deduped"
	}
	detail := map[string]any{
		"source":        rec.Source,
		"status":        rec.Status,
		"title":         rec.Title,
		"channel":       rec.Channel,
		"errorCode":     rec.ErrorCode,
		"callerPid":     rec.CallerPID,
		"callerProcess": rec.CallerProcess,
		"taskId":        rec.TaskID,
		"ruleId":        rec.RuleID,
		"latencyMs":     rec.LatencyMS,
	}
	b, _ := json.Marshal(detail)
	if s.Store != nil {
		if err := s.Store.InsertEvent(kind, notifyActor(r), string(b), rec.At); err != nil {
			log.Printf("通知审计：写审计事件失败（不影响通知）：%v", err)
		}
	}
	log.Printf("通知审计：source=%s status=%s channel=%s callerPid=%d caller=%s title=%q",
		rec.Source, rec.Status, rec.Channel, rec.CallerPID, rec.CallerProcess, rec.Title)
}

// NotifyRecords 返回最近持久化通知记录（新→旧），供 /api/notify/deliveries。
func (s *Server) NotifyRecords(limit int) []notifylog.Record {
	return s.NotifyLog().Recent(limit)
}

// captureResponseWriter 捕获 HTTP 状态与响应体，用于统一推断通知结果（P0）。
type captureResponseWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (c *captureResponseWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureResponseWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	_, _ = c.body.Write(b)
	return c.ResponseWriter.Write(b)
}

// inferNotifyStatus 从响应状态/响应体推断通知事实（不改 handler 的返回分支）。
func inferNotifyStatus(c *captureResponseWriter) string {
	if c == nil {
		return "failed"
	}
	switch {
	case c.status == http.StatusTooManyRequests:
		return "rate_limited"
	case c.status >= 500:
		return "failed"
	case c.status == http.StatusOK:
		body := c.body.String()
		if strings.Contains(body, `"ok":true`) {
			return "sent"
		}
		if strings.Contains(body, "折叠") || strings.Contains(body, "dedup") {
			return "deduped"
		}
		return "skipped"
	}
	return "failed"
}
