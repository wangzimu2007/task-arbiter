package notify

// 投递计数（T71 可观测性）。
//
// 为什么单独计数：Manager.deliveries 是最近 100 条的环形缓冲，会被淘汰；GET /api/metrics
// 需要的是「本次进程启动以来投递成功/失败/跳过各多少、跳过按什么原因」。计数在
// recordDelivery / Dispatch 两个出口累加，不额外落盘（重启清零；持久事实看审计事件）。
//
// 不缓存错误文本、不保存渠道配置：计数只含整数，天然不含 token/URL/路径。

// Stats 是通知投递的进程内计数快照（JSON 字段与 GET /api/metrics 一致）。
type Stats struct {
	Sent    int64 `json:"sent"`
	Failed  int64 `json:"failed"`
	Skipped int64 `json:"skipped"`
	// ByReason 是跳过原因分类：
	//   - 渠道级跳过（不产生发送）：skipped_disabled / skipped_severity /
	//     skipped_quiet / rate_limited；
	//   - 整体跳过（一条都没发）：notify_disabled / quiet_hours / duplicate /
	//     no_channels / channels_unavailable。
	// 两类原因命名空间不重叠，合并成一张表便于前端/告警直接看「为什么没发出去」。
	ByReason map[string]int64 `json:"byReason"`
}

// countDelivery 按投递记录的状态累加计数（调用方：recordDelivery 的唯一出口）。
//
// 分类口径与 DispatchReport 保持一致：
//   - sent → Sent；
//   - failed / auth_failed / invalid_config → Failed；
//   - 其余（skipped_* 与 rate_limited）→ Skipped，并按状态码计入 ByReason。
func (m *Manager) countDelivery(d Delivery) {
	m.statsMu.Lock()
	defer m.statsMu.Unlock()
	switch d.Status {
	case DeliverySent:
		m.stats.Sent++
	case DeliveryFailed, DeliveryAuthFailed, DeliveryInvalidConfig:
		m.stats.Failed++
	default:
		m.stats.Skipped++
		m.stats.ByReason[d.Status]++
	}
}

// countSkipReason 记录一次「整体跳过」原因（Dispatch 在产生发送记录之前就返回的路径）。
//
// 这类跳过没有渠道级 Delivery，因此只进 ByReason、不进 Skipped —— 否则
// 「跳过 1 条渠道」与「整条通知没发」会被混成一个数。
func (m *Manager) countSkipReason(reason string) {
	if reason == "" {
		return
	}
	m.statsMu.Lock()
	defer m.statsMu.Unlock()
	m.stats.ByReason[reason]++
}

// Stats 返回当前计数快照（深拷贝 ByReason，调用方可以安全序列化/修改）。
func (m *Manager) Stats() Stats {
	if m == nil {
		return Stats{ByReason: map[string]int64{}}
	}
	m.statsMu.Lock()
	defer m.statsMu.Unlock()
	out := Stats{Sent: m.stats.Sent, Failed: m.stats.Failed, Skipped: m.stats.Skipped}
	out.ByReason = make(map[string]int64, len(m.stats.ByReason))
	for k, v := range m.stats.ByReason {
		out.ByReason[k] = v
	}
	return out
}
