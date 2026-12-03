package notify

import (
	"strings"
	"time"
)

// 渠道健康告警（A，2026-12-03）。
//
// 目标：外部通知渠道连续失败时让用户知道“渠道坏了”，但绝不能通过坏渠道发送告警
// （否则会形成失败循环）。Manager 只产出 HealthAlert 事实；apibase 只把它写成
// 应用内事件（rule_notify），由桌面通知中心/可选 toast 展示。
const (
	// DefaultChannelFailureThreshold 是连续真实失败达到多少条时告警。
	DefaultChannelFailureThreshold = 3
	// DefaultChannelAlertCooldown 是同一渠道两次“仍失败”告警的最小间隔。
	DefaultChannelAlertCooldown = 30 * time.Minute

	HealthAlertFailing   = "failing"
	HealthAlertRecovered = "recovered"
)

// HealthAlert 是一次渠道健康状态迁移事实。
type HealthAlert struct {
	Kind      string `json:"kind"` // failing / recovered
	ChannelID string `json:"channelId"`
	Type      string `json:"type,omitempty"`
	Streak    int    `json:"streak,omitempty"`
	LastError string `json:"lastError,omitempty"`
	At        string `json:"at"`
}

// channelHealthState 是单渠道的内存状态（服务重启后从 0 开始，可接受）。
type channelHealthState struct {
	streak    int
	alerted   bool
	lastAlert time.Time
}

// observeDelivery 更新渠道健康状态并返回状态迁移。
//
// 只把 failed/auth_failed/invalid_config 计入连续失败；skipped/rate_limited 不算。
// 连续失败达到阈值时告警；冷却期内不重复告警；恢复成功发 recovered。
// 调用方必须持有 dispatchMu（Dispatch/TestChannel/SendChannel 均已持有）。
func (m *Manager) observeDelivery(d Delivery, now time.Time) []HealthAlert {
	if m == nil || strings.TrimSpace(d.ChannelID) == "" {
		return nil
	}
	if m.health == nil {
		m.health = map[string]*channelHealthState{}
	}
	st := m.health[d.ChannelID]
	if st == nil {
		st = &channelHealthState{}
		m.health[d.ChannelID] = st
	}
	failed := d.Status == DeliveryFailed || d.Status == DeliveryAuthFailed || d.Status == DeliveryInvalidConfig
	if !failed && d.Status != DeliverySent {
		return nil // skipped / rate_limited 等不改变健康状态
	}
	if d.Status == DeliverySent {
		st.streak = 0
		if st.alerted {
			st.alerted = false
			return []HealthAlert{{
				Kind: HealthAlertRecovered, ChannelID: d.ChannelID, Type: d.Type,
				At: now.Format(time.RFC3339),
			}}
		}
		return nil
	}
	st.streak++
	if st.streak < m.failureThreshold() {
		return nil
	}
	if st.alerted && now.Sub(st.lastAlert) < m.alertCooldown() {
		return nil
	}
	st.alerted = true
	st.lastAlert = now
	return []HealthAlert{{
		Kind: HealthAlertFailing, ChannelID: d.ChannelID, Type: d.Type,
		Streak: st.streak, LastError: d.LastError, At: now.Format(time.RFC3339),
	}}
}

func (m *Manager) failureThreshold() int {
	if m.failureAlertThreshold > 0 {
		return m.failureAlertThreshold
	}
	return DefaultChannelFailureThreshold
}

func (m *Manager) alertCooldown() time.Duration {
	if m.alertCooldownSet > 0 {
		return m.alertCooldownSet
	}
	return DefaultChannelAlertCooldown
}
