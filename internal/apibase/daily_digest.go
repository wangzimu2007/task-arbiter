package apibase

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	dailyDigestHour   = 8
	dailyDigestMinute = 30
)

// digestItem 是一条被即时策略压下的失败事件，等待每日摘要。
type digestItem struct {
	Event string    `json:"event"`
	Title string    `json:"title"`
	At    time.Time `json:"at"`
}

type dailyDigestState struct {
	LastDigestAt time.Time `json:"lastDigestAt"`
}

func (s *Server) dailyDigestPaths() (logPath, statePath string) {
	dir := filepath.Join(s.dataDir(), "logs")
	return filepath.Join(dir, "daily-digest.jsonl"), filepath.Join(dir, "daily-digest.state.json")
}

// recordDailyDigestItem 只记录失败类事件；应用内/审计仍保留原事件。
// 落盘而不是内存：服务重启不会丢尚未发出的摘要项。
func (s *Server) recordDailyDigestItem(ev NotifyEvent, now time.Time) {
	if s == nil {
		return
	}
	switch ev.Event {
	case NotifyEventTaskReportedFailed, NotifyEventTaskFailed, NotifyEventTaskDepFailed:
	default:
		return
	}
	title := strings.TrimSpace(ev.Title)
	if title == "" {
		return
	}
	logPath, _ := s.dailyDigestPaths()
	if err := os.MkdirAll(filepath.Dir(logPath), 0o750); err != nil {
		log.Printf("每日摘要：创建日志目录失败：%v", err)
		return
	}
	line, err := json.Marshal(digestItem{Event: ev.Event, Title: title, At: now})
	if err != nil {
		return
	}
	s.dailyDigestMu.Lock()
	defer s.dailyDigestMu.Unlock()
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // 数据目录+固定摘要日志文件名，非请求输入
	if err != nil {
		log.Printf("每日摘要：打开日志失败：%v", err)
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(line, '\n')); err != nil {
		log.Printf("每日摘要：写入日志失败：%v", err)
	}
}

// MaybeSendDailyDigest 每天 08:30 发一条摘要；无失败不发。
// 只由 60s tick 调用；文件锁 + state 保证重启后不重复发。
func (s *Server) MaybeSendDailyDigest(now time.Time) {
	if s == nil || s.Store == nil {
		return
	}
	if now.Hour() < dailyDigestHour || (now.Hour() == dailyDigestHour && now.Minute() < dailyDigestMinute) {
		return
	}
	logPath, statePath := s.dailyDigestPaths()
	s.dailyDigestMu.Lock()
	items, err := readDigestItems(logPath, readDigestLastAt(statePath), now.Add(-24*time.Hour))
	if err != nil {
		s.dailyDigestMu.Unlock()
		log.Printf("每日摘要：读取失败：%v", err)
		return
	}
	if err := writeDigestState(statePath, now); err != nil {
		log.Printf("每日摘要：写状态失败：%v", err)
	}
	if err := trimDigestLog(logPath, now); err != nil {
		log.Printf("每日摘要：裁剪日志失败：%v", err)
	}
	s.dailyDigestMu.Unlock()
	if len(items) == 0 {
		return
	}
	title, body := dailyDigestText(now.Format("2006-01-02"), items)
	s.NotifyEvent(NotifyEvent{
		Event:     "task_daily_digest",
		Severity:  "warn",
		Title:     title,
		Body:      body,
		DedupeKey: "daily_digest:" + now.Format("2006-01-02"),
	})
}

func readDigestLastAt(path string) time.Time {
	raw, err := os.ReadFile(path) //nolint:gosec // 数据目录+固定摘要状态文件名，非请求输入
	if err != nil {
		return time.Time{}
	}
	var st dailyDigestState
	if json.Unmarshal(raw, &st) != nil {
		return time.Time{}
	}
	return st.LastDigestAt
}

func writeDigestState(path string, at time.Time) error {
	raw, err := json.Marshal(dailyDigestState{LastDigestAt: at})
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func readDigestItems(path string, after, fallbackAfter time.Time) ([]digestItem, error) {
	f, err := os.Open(path) //nolint:gosec // 数据目录+固定摘要日志文件名，非请求输入
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if after.IsZero() {
		after = fallbackAfter
	}
	var out []digestItem
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var it digestItem
		if json.Unmarshal(sc.Bytes(), &it) != nil {
			continue
		}
		if it.At.After(after) {
			out = append(out, it)
		}
	}
	return out, sc.Err()
}

// trimDigestLog 把已纳入本次摘要的旧行删掉，保留 now 之后追加的新行。
func trimDigestLog(path string, now time.Time) error {
	f, err := os.Open(path) //nolint:gosec // 数据目录+固定摘要日志文件名，非请求输入
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var keep [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var it digestItem
		if json.Unmarshal(sc.Bytes(), &it) == nil && !it.At.After(now) {
			continue
		}
		line := append([]byte(nil), sc.Bytes()...)
		keep = append(keep, line)
	}
	if err := sc.Err(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	tmp := path + ".tmp"
	var b strings.Builder
	for _, line := range keep {
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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
