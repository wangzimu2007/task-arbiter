package apibase

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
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
// 只由 60s tick 调用；发送成功后才会消费日志，发送失败/无渠道时留到下次重试。
func (s *Server) MaybeSendDailyDigest(now time.Time) {
	if s == nil || s.Store == nil {
		return
	}
	if now.Hour() < dailyDigestHour || (now.Hour() == dailyDigestHour && now.Minute() < dailyDigestMinute) {
		return
	}
	settings, err := s.Store.Settings()
	if err != nil {
		return
	}
	if !settings.EffectiveNotifyEnabled() || notify.InQuietHours(settings.QuietFrom, settings.QuietTo, now) {
		return
	}
	logPath, statePath := s.dailyDigestPaths()
	s.dailyDigestMu.Lock()
	items, err := readDigestItems(logPath, readDigestLastAt(statePath), now.Add(-24*time.Hour))
	s.dailyDigestMu.Unlock()
	if err != nil {
		log.Printf("每日摘要：读取失败：%v", err)
		return
	}
	if len(items) == 0 {
		s.dailyDigestMu.Lock()
		_ = writeDigestState(statePath, now)
		_ = trimDigestLog(logPath, now)
		s.dailyDigestMu.Unlock()
		return
	}
	title, body := dailyDigestText(now.Format("2006-01-02"), items)
	report := s.dispatchNotifyEvent(NotifyEvent{
		Event:     NotifyEventDailyDigest,
		Severity:  "warn",
		Title:     title,
		Body:      body,
		DedupeKey: "daily_digest:" + now.Format("2006-01-02"),
	})
	if report.Sent == 0 {
		// 没发到任何渠道：不消费日志，下个 tick 继续重试（总开关/免打扰已在上方挡掉）。
		log.Printf("每日摘要：没有可发送渠道，保留 %d 条失败项待重试", len(items))
		return
	}
	s.dailyDigestMu.Lock()
	_ = writeDigestState(statePath, now)
	_ = trimDigestLog(logPath, now)
	s.dailyDigestMu.Unlock()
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
	body := fmt.Sprintf("每日摘要（%s 08:30）：期间 %d 个任务失败", date, len(names))
	if len(names) > len(shown) {
		body += fmt.Sprintf("（显示前 %d 条）", len(shown))
	}
	body += "：" + strings.Join(shown, "；") + "。详情请查看应用内通知/任务历史。"
	return "每日摘要：" + date, body
}
