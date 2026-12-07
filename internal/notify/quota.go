package notify

import (
	"encoding/json"
	"os"
	"strings"
	"time"
)

// Server酱免费档每天 5 条；计数必须跨进程重启保留，否则重启就能超发。
const ServerChanDailyLimit = 5

// DeliveryQuotaExceeded 表示日配额用完，本条没有发出。
const DeliveryQuotaExceeded = "quota_exceeded"

type quotaFile struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}

// serverChanQuotaAvailable 在 m.mu 下调用。
func (m *Manager) serverChanQuotaAvailable(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshQuotaLocked(now)
	return m.quotaCount < ServerChanDailyLimit
}

// consumeServerChanQuota 只对成功发出的 Server酱消息调用。
func (m *Manager) consumeServerChanQuota(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshQuotaLocked(now)
	m.quotaCount++
	m.saveQuotaLocked()
}

func (m *Manager) refreshQuotaLocked(now time.Time) {
	day := now.Format("2006-01-02")
	if m.quotaDate != day {
		m.quotaDate = day
		m.quotaCount = 0
	}
}

func (m *Manager) saveQuotaLocked() {
	if m.quotaPath == "" {
		return
	}
	b, err := json.Marshal(quotaFile{Date: m.quotaDate, Count: m.quotaCount})
	if err != nil {
		return
	}
	_ = os.WriteFile(m.quotaPath, b, 0o600)
}

func (m *Manager) loadQuota() {
	if m.quotaPath == "" {
		return
	}
	b, err := os.ReadFile(m.quotaPath)
	if err != nil {
		return
	}
	var q quotaFile
	if json.Unmarshal(b, &q) != nil {
		return
	}
	m.mu.Lock()
	m.quotaDate = q.Date
	m.quotaCount = q.Count
	m.mu.Unlock()
}

// wechatEventAllowed 只让错误/失败/待批准/摘要进微信；普通完成不进，避免消耗 5 条预算。
func wechatEventAllowed(msg Message) bool {
	if SeverityRank(NormalizeSeverity(msg.Severity)) >= SeverityRank(SeverityCritical) {
		return true
	}
	switch msg.Event {
	case "task_pending", "task_failed", "task_reported_failed", "task_dep_failed",
		"backup_failed", "service_degraded", "notify_channel_failing":
		return true
	}
	e := strings.ToLower(msg.Event)
	return strings.Contains(e, "daily") || strings.Contains(e, "digest") || strings.Contains(e, "summary")
}
