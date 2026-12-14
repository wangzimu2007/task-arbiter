package apibase

import (
	"fmt"
	"strings"
	"time"
)

const (
	dailyDigestHour   = 8
	dailyDigestMinute = 30
)

// digestItem 是一条被即时策略压下的失败事件，等待每日摘要。
type digestItem struct {
	Event string
	Title string
	At    time.Time
}

// recordDailyDigestItem 只记录失败类事件；应用内/审计仍保留原事件。
func (s *Server) recordDailyDigestItem(ev NotifyEvent, now time.Time) {
	if s == nil {
		return
	}
	switch ev.Event {
	case NotifyEventTaskReportedFailed, NotifyEventTaskFailed, NotifyEventTaskDepFailed:
	default:
		return
	}
	s.dailyDigestMu.Lock()
	s.dailyDigestItems = append(s.dailyDigestItems, digestItem{
		Event: ev.Event, Title: strings.TrimSpace(ev.Title), At: now,
	})
	s.dailyDigestMu.Unlock()
}

// MaybeSendDailyDigest 每天 08:30 发一条摘要；无失败不发。
// 只由 60s tick 调用；多实例不保证互斥（单机单服务）。
func (s *Server) MaybeSendDailyDigest(now time.Time) {
	if s == nil || s.Store == nil {
		return
	}
	if now.Hour() < dailyDigestHour || (now.Hour() == dailyDigestHour && now.Minute() < dailyDigestMinute) {
		return
	}
	date := now.Format("2006-01-02")
	s.dailyDigestMu.Lock()
	if s.dailyDigestLastDate == date {
		s.dailyDigestMu.Unlock()
		return
	}
	items := append([]digestItem(nil), s.dailyDigestItems...)
	s.dailyDigestItems = nil
	s.dailyDigestLastDate = date
	s.dailyDigestMu.Unlock()
	if len(items) == 0 {
		return
	}
	title, body := dailyDigestText(date, items)
	s.NotifyEvent(NotifyEvent{
		Event:     "task_daily_digest",
		Severity:  "warn",
		Title:     title,
		Body:      body,
		DedupeKey: "daily_digest:" + date,
	})
}

func dailyDigestText(date string, items []digestItem) (string, string) {
	seen := map[string]bool{}
	names := make([]string, 0, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.Title)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", ""
	}
	const max = 8
	shown := names
	if len(shown) > max {
		shown = shown[:max]
	}
	body := fmt.Sprintf("每日摘要（%s 08:30）：期间 %d 条失败任务", date, len(names))
	if len(names) > len(shown) {
		body += fmt.Sprintf("（显示前 %d 条）", len(shown))
	}
	body += "：" + strings.Join(shown, "；") + "。详情请查看应用内通知/任务历史。"
	return "每日摘要：" + date, body
}
