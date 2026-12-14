package notify

// 分发器（T42）：把一条消息按渠道策略投递出去。
//
// 职责边界：
//   - 本文件不读全局设置（notifyEnabled / 全局免打扰由调用方组装成 Policy 传入），
//     这样规则引擎、HTTP 端点、单测都能复用同一套分发逻辑；
//   - 渠道配置从 ChannelStore 现读，管理 API 改完立即生效；
//   - 只做内存态：去重窗口、每分钟限流、最近发送记录都在内存里（重启即清空）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxPerMinute 是全局发送限流（每分钟成功投递条数）。
	DefaultMaxPerMinute = 10
	// DefaultDedupeWindow 是默认去重窗口。
	DefaultDedupeWindow = 5 * time.Minute
	// DefaultMaxDeliveries 是内存里保留的发送记录条数上限。
	DefaultMaxDeliveries = 100
	// DefaultMaxAttempts 是单渠道最多尝试次数（含首次）。
	DefaultMaxAttempts = 3
	// DefaultRetryBase 是指数退避基数（第 2 次等 200ms，第 3 次等 400ms）。
	DefaultRetryBase = 200 * time.Millisecond
	// DefaultDispatchTimeout 是一次分发的总预算（渠道多、端点慢时防止请求挂太久）。
	DefaultDispatchTimeout = 20 * time.Second
)

// 发送记录的状态取值（API/前端共用，不要随意改名）。
const (
	DeliverySent            = "sent"
	DeliveryFailed          = "failed"
	DeliveryAuthFailed      = "auth_failed"
	DeliveryRateLimited     = "rate_limited"
	DeliverySkippedDisabled = "skipped_disabled"
	DeliverySkippedSeverity = "skipped_severity"
	DeliverySkippedQuiet    = "skipped_quiet"
	DeliverySkippedPolicy   = "skipped_policy"
	DeliveryInvalidConfig   = "invalid_config"
)

// 整体跳过的原因取值。
const (
	SkipNotifyDisabled = "notify_disabled"
	SkipQuietHours     = "quiet_hours"
	SkipDuplicate      = "duplicate"
	SkipNoChannels     = "no_channels"
	SkipLoadFailed     = "channels_unavailable"
)

// Policy 是一次分发的全局策略（由调用方从 core.Settings 组装）。
type Policy struct {
	// Enabled 对应 settings.notifyEnabled（nil 时调用方应传 true）。
	Enabled bool
	// QuietFrom / QuietTo 是全局免打扰时段（"HH:MM"，空=不启用）。
	QuietFrom string
	QuietTo   string
	// QuietMuteAll 保留给「应用内轻提示」语义。
	QuietMuteAll bool
	// CriticalBypassQuiet=true 时，critical 消息可穿透全局/渠道免打扰。
	CriticalBypassQuiet bool
	// MinSeverity 是本次分发的策略级最低严重度（空=不额外限制）；
	// 与渠道自带 minSeverity 取更严者，用于「失败类只外发 critical」。
	MinSeverity string
	// DedupeWindow>0 时覆盖 Manager 的默认去重窗口（用于 24h 同类失败聚合）。
	DedupeWindow time.Duration
	// IgnoreChannelMinSeverity=true 时忽略渠道自带 minSeverity（每日摘要专用）。
	IgnoreChannelMinSeverity bool
}

// Delivery 是一条发送记录（API 的 /api/notify/deliveries 直接返回这个形状）。
type Delivery struct {
	ChannelID string `json:"channelId"`
	Type      string `json:"type"`
	Severity  string `json:"severity"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	// LastError 是脱敏后的错误文本（不含 URL/token），空表示成功/跳过。
	LastError string `json:"lastError,omitempty"`
	// Event 是这条通知的业务事件标识（T58：task_pending / backup_failed 等），
	// 便于 /api/notify/deliveries 与排障时看出「发的是哪类事件」。
	Event string `json:"event,omitempty"`
	At    string `json:"at"`

	// ---- 来源归属/可观测（P0，2026-12-03）----
	Source        string `json:"source,omitempty"`
	Title         string `json:"title,omitempty"`
	CallerPID     int    `json:"callerPid,omitempty"`
	CallerProcess string `json:"callerProcess,omitempty"`
	TaskID        string `json:"taskId,omitempty"`
	RuleID        string `json:"ruleId,omitempty"`
	LatencyMS     int64  `json:"latencyMs,omitempty"`
	// DeadLetter 表示重试耗尽/永久失败后的最终失败（不再重试，供告警/排障）。
	DeadLetter bool `json:"deadLetter,omitempty"`
}

// DispatchReport 是一次分发的结果汇总。
type DispatchReport struct {
	Sent       int        `json:"sent"`
	Failed     int        `json:"failed"`
	Skipped    int        `json:"skipped"`
	Reason     string     `json:"reason,omitempty"`
	Deliveries []Delivery `json:"deliveries"`
	// HealthAlerts 是本次分发造成的渠道健康状态迁移（failing/recovered）。
	// 只由 Manager 产出；apibase 只写应用内事件，绝不通过外部渠道再发（A）。
	HealthAlerts []HealthAlert `json:"healthAlerts,omitempty"`
}

// Manager 是渠道框架的门面：存储 + 分发 + 发送历史。
type Manager struct {
	store  *ChannelStore
	client *http.Client
	now    func() time.Time
	logf   func(format string, args ...any)

	// dispatchMu 串行化真实发送（含管理 API 的测试发送），避免并发把限流打穿。
	dispatchMu sync.Mutex

	mu         sync.Mutex
	dedupe     map[string]time.Time
	sendTimes  []time.Time
	deliveries []Delivery

	// stats 是进程内投递计数（T71，见 stats.go）：与 deliveries 环形缓冲不同，
	// 计数不随记录淘汰丢失；只含整数，不含渠道配置/错误文本。
	statsMu sync.Mutex
	stats   Stats

	maxPerMinute  int
	dedupeWindow  time.Duration
	maxDeliveries int
	maxAttempts   int
	// Server酱日配额：持久化到 <channels>.quota.json，重启不清零。
	quotaPath  string
	quotaDate  string
	quotaCount int
	// ---- A：渠道连续失败告警状态（内存态）----
	health                map[string]*channelHealthState
	failureAlertThreshold int
	alertCooldownSet      time.Duration
	retryBase             time.Duration
	sleep                 func(time.Duration)
}

// NewManager 创建渠道管理器。
//
// path 通常是 <数据目录>/notify-channels.json；client 为 nil 时用 DefaultHTTPClient；
// now 为 nil 时用 time.Now；logf 为 nil 时静默（错误通过返回值/发送记录暴露）。
func NewManager(path string, client *http.Client, now func() time.Time, logf func(string, ...any)) *Manager {
	if client == nil {
		client = DefaultHTTPClient()
	}
	if now == nil {
		now = time.Now
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	m := &Manager{
		store:         NewChannelStore(path),
		client:        client,
		now:           now,
		logf:          logf,
		dedupe:        map[string]time.Time{},
		maxPerMinute:  DefaultMaxPerMinute,
		dedupeWindow:  DefaultDedupeWindow,
		maxDeliveries: DefaultMaxDeliveries,
		maxAttempts:   DefaultMaxAttempts,
		retryBase:     DefaultRetryBase,
		sleep:         time.Sleep,
		stats:         Stats{ByReason: map[string]int64{}},
	}
	if path != "" {
		m.quotaPath = path + ".quota.json"
		m.loadQuota()
	}
	return m
}

// Channels 返回全部渠道（含密钥；**只允许服务端内部使用**）。
//
// T53：返回的是「应用了环境变量密钥注入」后的有效视图（文件内容不变）。
func (m *Manager) Channels() ([]Channel, error) {
	channels, err := m.store.List()
	if err != nil {
		return nil, err
	}
	return ChannelsWithEnvSecrets(channels), nil
}

// Summaries 返回脱敏后的渠道列表（加载失败时返回空列表并记日志）。
//
// T53：先应用环境变量密钥注入，再生成摘要——否则「密钥只在环境变量里」的渠道
// 会被误显示为未配置。
func (m *Manager) Summaries() []ChannelSummary {
	channels, err := m.store.List()
	if err != nil {
		m.logf("读取通知渠道失败（按空列表展示）：%v", err)
		return []ChannelSummary{}
	}
	return ChannelSummaries(ChannelsWithEnvSecrets(channels))
}

// Channel 按 id 取渠道（返回**文件里的原始配置**）。
//
// 刻意不做环境变量注入：管理 API（编辑/删除/测试）用它做「读旧值 → 合并 → 写回」，
// 一旦这里返回注入后的密钥，更新接口就会把环境变量密钥落到 notify-channels.json。
// 需要「发送时有效配置」的路径（Dispatch/TestChannel/SendChannel/摘要）各自调
// ApplyEnvSecrets（见 secretenv.go）。
func (m *Manager) Channel(id string) (Channel, bool, error) { return m.store.Get(id) }

// CreateChannel 新建渠道。
func (m *Manager) CreateChannel(ch Channel) (Channel, error) { return m.store.Create(ch) }

// UpdateChannel 更新渠道（文件配置必须完整通过校验）。
func (m *Manager) UpdateChannel(ch Channel) (Channel, error) { return m.store.Update(ch) }

// UpdateChannelAllowingEnvSecrets 更新渠道：完整性校验允许环境变量补齐密钥（T53），
// 落盘仍只用文件配置（环境变量值不会被写进 notify-channels.json）。
//
// 管理 API 用它：env-only 密钥的渠道也能改名/改地址；而密钥仍只存在于环境变量里。
func (m *Manager) UpdateChannelAllowingEnvSecrets(ch Channel) (Channel, error) {
	return m.store.UpdateAllowingEnvSecrets(ch)
}

// DeleteChannel 删除渠道。
func (m *Manager) DeleteChannel(id string) (bool, error) { return m.store.Delete(id) }

// EnsureLegacyWechat 执行 legacy settings.notifyWechatURL 的一次性迁移。
func (m *Manager) EnsureLegacyWechat(legacyURL string) (Channel, bool, error) {
	return m.store.EnsureLegacyWechat(legacyURL)
}

// ServerChanChannels 返回已启用的 Server酱渠道（供 POST /api/notify/wechat 兼容层使用）。
func (m *Manager) ServerChanChannels() ([]Channel, error) {
	channels, err := m.store.List()
	if err != nil {
		return nil, err
	}
	channels = ChannelsWithEnvSecrets(channels)
	out := make([]Channel, 0, len(channels))
	for _, ch := range channels {
		if ch.Enabled && canonicalType(ch.Type) == "serverchan" {
			out = append(out, ch)
		}
	}
	return out, nil
}

// Deliveries 返回最近发送记录（新的在前，最多 limit 条）。
func (m *Manager) Deliveries(limit int) []Delivery {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit > len(m.deliveries) {
		limit = len(m.deliveries)
	}
	out := make([]Delivery, 0, limit)
	for i := len(m.deliveries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.deliveries[i])
	}
	return out
}

// TestChannel 向指定渠道发一条测试消息（不受 enabled / minSeverity / 免打扰影响）。
//
// 用途：用户在渠道页点「测试」。配置不合法时返回错误；发送失败时返回 Delivery（含错误）
// 与 error 供前端展示。
func (m *Manager) TestChannel(ctx context.Context, id string) (Delivery, error) {
	ch, ok, err := m.store.Get(id)
	if err != nil {
		return Delivery{}, err
	}
	if !ok {
		return Delivery{}, ErrChannelNotFound
	}
	ch = ApplyEnvSecrets(ch)
	provider, ok := ProviderFor(ch.Type)
	if !ok {
		return Delivery{}, errors.New("不支持的通知渠道类型")
	}
	if err := provider.Validate(normalizeConfig(ch.Config)); err != nil {
		return Delivery{}, err
	}
	msg := NormalizeMessage(Message{
		Severity: SeverityInfo,
		Title:    "测试通知",
		Body:     fmt.Sprintf("这是一条来自任务仲裁的测试消息（渠道：%s）", ch.Name),
		Event:    "notify_channel_test",
	})
	if ctx == nil {
		ctx = context.Background()
	}
	m.dispatchMu.Lock()
	defer m.dispatchMu.Unlock()
	d := m.sendOne(ctx, ch, provider, msg)
	m.recordDelivery(d)
	if d.Status != DeliverySent {
		return d, fmt.Errorf("%s", d.LastError)
	}
	return d, nil
}

// SendChannel 向单个渠道发送一条消息（不分发、不去重、不检查开关；供兼容层使用）。
func (m *Manager) SendChannel(ctx context.Context, ch Channel, msg Message) Delivery {
	ch = ApplyEnvSecrets(ch)
	provider, ok := ProviderFor(ch.Type)
	if !ok {
		return Delivery{
			ChannelID: ch.ID, Type: ch.Type, Severity: NormalizeSeverity(msg.Severity),
			Status: DeliveryInvalidConfig, LastError: "不支持的通知渠道类型",
			At: m.now().Format(time.RFC3339),
		}
	}
	msg = NormalizeMessage(msg)
	m.dispatchMu.Lock()
	defer m.dispatchMu.Unlock()
	d := m.sendOne(ctx, ch, provider, msg)
	m.recordDelivery(d)
	return d
}

// Dispatch 按渠道策略分发一条消息。
// notifyDisabledByEnv 检查测试隔离环境变量；值 1/true/yes 视为禁用所有对外投递。
func notifyDisabledByEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("ARBITER_NOTIFY_DISABLED")))
	return v == "1" || v == "true" || v == "yes"
}

func (m *Manager) Dispatch(ctx context.Context, msg Message, pol Policy) DispatchReport {
	msg = NormalizeMessage(msg)
	report := DispatchReport{Deliveries: []Delivery{}}
	if !pol.Enabled {
		report.Reason = SkipNotifyDisabled
		m.countSkipReason(report.Reason)
		return report
	}
	// 环境级总开关：测试/A-B 对拍实例必须设置 ARBITER_NOTIFY_DISABLED=1，
	// 避免夹具任务误用生产 notify-channels.json 真的对外发消息（2026-12-02 真实事故）。
	// 只影响本进程，生产服务不设置该变量。
	if notifyDisabledByEnv() {
		report.Reason = SkipNotifyDisabled
		m.countSkipReason(report.Reason)
		return report
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.dispatchMu.Lock()
	defer m.dispatchMu.Unlock()

	now := m.now()
	criticalBypass := pol.CriticalBypassQuiet && SeverityRank(msg.Severity) >= SeverityRank(SeverityCritical)
	if InQuietHours(pol.QuietFrom, pol.QuietTo, now) && !criticalBypass {
		report.Reason = SkipQuietHours
		m.countSkipReason(report.Reason)
		return report
	}
	channels, err := m.store.List()
	if err != nil {
		// 错误文本可能带路径，不进 API 响应；只记日志并让报告说明「渠道不可用」。
		m.logf("分发通知时读取渠道失败：%v", err)
		report.Reason = SkipLoadFailed
		m.countSkipReason(report.Reason)
		return report
	}
	// T53：环境变量密钥注入（文件不变）；分发/校验都用有效配置。
	channels = ChannelsWithEnvSecrets(channels)

	// 第一遍：静态筛选（启用 / 级别 / 渠道免打扰）。先收集，命中去重时不再产生记录。
	type target struct {
		ch       Channel
		provider Provider
		// skipStatus 非空表示这条渠道不发，只记一条 skipped 记录。
		skipStatus string
	}
	targets := make([]target, 0, len(channels))
	sendable := 0
	quotaHit := false
	seenSendable := map[string]bool{}
	for _, ch := range channels {
		t := target{ch: ch}
		provider, ok := ProviderFor(ch.Type)
		if !ok {
			t.skipStatus = DeliveryInvalidConfig
		} else if err := provider.Validate(normalizeConfig(ch.Config)); err != nil {
			t.skipStatus = DeliveryInvalidConfig
		} else if !ch.Enabled {
			t.skipStatus = DeliverySkippedDisabled
		} else if !pol.IgnoreChannelMinSeverity && SeverityRank(msg.Severity) < SeverityRank(effectiveMinSeverity(ch.MinSeverity, pol.MinSeverity)) {
			t.skipStatus = DeliverySkippedSeverity
		} else if ch.QuietHours.Active(now) && !criticalBypass {
			t.skipStatus = DeliverySkippedQuiet
		} else if canonicalType(ch.Type) == "serverchan" && !wechatEventAllowed(msg) {
			t.skipStatus = DeliverySkippedPolicy
		} else if canonicalType(ch.Type) == "serverchan" && !m.serverChanQuotaAvailable(now) {
			t.skipStatus = DeliveryQuotaExceeded
			quotaHit = true
		} else {
			t.provider = provider
			sendable++
			seenSendable[ch.ID] = true
		}
		targets = append(targets, t)
	}
	// 微信日配额满：允许 SMTP 邮件渠道兜底（同一消息，不重复入队）。
	if quotaHit {
		for _, ch := range channels {
			if canonicalType(ch.Type) != "smtp" || seenSendable[ch.ID] {
				continue
			}
			provider, ok := ProviderFor(ch.Type)
			if !ok || provider.Validate(normalizeConfig(ch.Config)) != nil {
				continue
			}
			if !ch.Enabled || (!pol.IgnoreChannelMinSeverity && SeverityRank(msg.Severity) < SeverityRank(effectiveMinSeverity(ch.MinSeverity, pol.MinSeverity))) || (ch.QuietHours.Active(now) && !criticalBypass) {
				continue
			}
			targets = append(targets, target{ch: ch, provider: provider})
			sendable++
			seenSendable[ch.ID] = true
		}
	}
	if sendable == 0 {
		report.Reason = SkipNoChannels
		m.countSkipReason(report.Reason)
		for _, t := range targets {
			d := m.skipDelivery(t.ch, msg.Severity, msg.Event, t.skipStatus)
			report.Deliveries = append(report.Deliveries, d)
			m.recordDelivery(d)
			report.Skipped++
		}
		return report
	}

	// 去重：同一消息（默认 title+body+event）在窗口内只发一次。
	key := strings.TrimSpace(msg.DedupeKey)
	if key == "" {
		key = dedupeKeyOf(msg)
	}
	window := m.dedupeWindow
	if pol.DedupeWindow > 0 {
		window = pol.DedupeWindow
	}
	if m.checkAndMarkDedupeWithWindow(key, now, window) {
		report.Reason = SkipDuplicate
		m.countSkipReason(report.Reason)
		return report
	}

	for _, t := range targets {
		if t.skipStatus != "" {
			d := m.skipDelivery(t.ch, msg.Severity, msg.Event, t.skipStatus)
			report.Deliveries = append(report.Deliveries, d)
			m.recordDelivery(d)
			report.Skipped++
			continue
		}
		if ctx.Err() != nil {
			// 总预算用完：剩余渠道按限流/跳过记账，不再发。
			d := m.skipDelivery(t.ch, msg.Severity, msg.Event, DeliveryRateLimited)
			report.Deliveries = append(report.Deliveries, d)
			m.recordDelivery(d)
			report.Skipped++
			continue
		}
		if !m.rateAllowed(m.now()) {
			d := m.skipDelivery(t.ch, msg.Severity, msg.Event, DeliveryRateLimited)
			report.Deliveries = append(report.Deliveries, d)
			m.recordDelivery(d)
			report.Skipped++
			continue
		}
		d := m.sendOne(ctx, t.ch, t.provider, msg)
		report.Deliveries = append(report.Deliveries, d)
		report.HealthAlerts = append(report.HealthAlerts, m.observeDelivery(d, now)...)
		m.recordDelivery(d)
		switch d.Status {
		case DeliverySent:
			report.Sent++
			m.creditRate(m.now())
		case DeliveryAuthFailed, DeliveryFailed, DeliveryInvalidConfig:
			report.Failed++
		default:
			report.Skipped++
		}
	}
	return report
}

// sendOne 向一个渠道发送并做重试（临时错误指数退避，永久/凭据错误不重试）。
//
// 调用方已持有 dispatchMu；本方法不碰 m.mu（发送记录由调用方写）。
func (m *Manager) sendOne(ctx context.Context, ch Channel, provider Provider, msg Message) Delivery {
	// Server酱免费档每天 5 条：TestChannel/SendChannel/Dispatch 都从这里过闸。
	if canonicalType(ch.Type) == "serverchan" && !m.serverChanQuotaAvailable(m.now()) {
		return Delivery{
			ChannelID: ch.ID, Type: ch.Type, Severity: NormalizeSeverity(msg.Severity),
			Status: DeliveryQuotaExceeded, LastError: "Server酱每日 5 条预算已用完",
			Event: msg.Event, Source: msg.Source, Title: msg.Title,
			At: m.now().Format(time.RFC3339),
		}
	}
	callCtx := withHTTPClient(ctx, m.client)
	d := Delivery{
		ChannelID:     ch.ID,
		Type:          ch.Type,
		Severity:      NormalizeSeverity(msg.Severity),
		Status:        DeliveryFailed,
		Event:         msg.Event,
		Source:        msg.Source,
		Title:         msg.Title,
		CallerPID:     msg.CallerPID,
		CallerProcess: msg.CallerProcess,
		TaskID:        msg.TaskID,
		RuleID:        msg.RuleID,
	}
	started := time.Now()
	for attempt := 1; attempt <= m.maxAttempts; attempt++ {
		d.Attempts = attempt
		err := provider.Send(callCtx, normalizeConfig(ch.Config), msg)
		if err == nil {
			d.Status = DeliverySent
			d.LastError = ""
			d.At = m.now().Format(time.RFC3339)
			d.LatencyMS = time.Since(started).Milliseconds()
			if canonicalType(ch.Type) == "serverchan" {
				m.consumeServerChanQuota(m.now())
			}
			return d
		}
		d.LastError = clipRunes(err.Error(), 300)
		if IsCredentialError(err) {
			d.Status = DeliveryAuthFailed
			d.DeadLetter = true
			d.At = m.now().Format(time.RFC3339)
			d.LatencyMS = time.Since(started).Milliseconds()
			return d
		}
		if !IsRetryable(err) || attempt == m.maxAttempts {
			d.Status = DeliveryFailed
			d.DeadLetter = true
			d.At = m.now().Format(time.RFC3339)
			d.LatencyMS = time.Since(started).Milliseconds()
			return d
		}
		// 指数退避 + 小幅确定性抖动（避免多通道同时重试对齐；等待可被 ctx 取消）。
		wait := m.retryBase * time.Duration(1<<uint(attempt-1))
		wait += time.Duration(attempt*17) * time.Millisecond
		if !sleepCtx(callCtx, wait, m.sleep) {
			d.Status = DeliveryFailed
			d.At = m.now().Format(time.RFC3339)
			d.LatencyMS = time.Since(started).Milliseconds()
			return d
		}
	}
	d.At = m.now().Format(time.RFC3339)
	d.LatencyMS = time.Since(started).Milliseconds()
	return d
}

// sleepCtx 等待 d；ctx 取消时返回 false。
func sleepCtx(ctx context.Context, d time.Duration, sleep func(time.Duration)) bool {
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if ctx == nil || d <= 0 {
		if sleep != nil {
			sleep(d)
		}
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// skipDelivery 构造一条「未发送」的发送记录。
func (m *Manager) skipDelivery(ch Channel, severity, event, status string) Delivery {
	return Delivery{
		ChannelID: ch.ID,
		Type:      ch.Type,
		Severity:  NormalizeSeverity(severity),
		Status:    status,
		Event:     event,
		At:        m.now().Format(time.RFC3339),
	}
}

// recordDelivery 把记录追加到有界内存队列（调用方已持有 dispatchMu；内部用 m.mu）。
func (m *Manager) recordDelivery(d Delivery) {
	m.countDelivery(d) // T71：计数与记录同一个出口，不会漏记
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deliveries = append(m.deliveries, d)
	if len(m.deliveries) > m.maxDeliveries {
		m.deliveries = append([]Delivery(nil), m.deliveries[len(m.deliveries)-m.maxDeliveries:]...)
	}
}

// checkAndMarkDedupe 判断去重键是否在窗口内出现过；未出现过则记下并返回 false。
//
// 检查与标记在同一把锁里完成，避免两个并发分发同时判定「没发过」。
func (m *Manager) checkAndMarkDedupe(key string, now time.Time) bool {
	return m.checkAndMarkDedupeWithWindow(key, now, m.dedupeWindow)
}

func (m *Manager) checkAndMarkDedupeWithWindow(key string, now time.Time, window time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneDedupeLocked(now, window)
	if at, ok := m.dedupe[key]; ok && now.Sub(at) < window {
		return true
	}
	m.dedupe[key] = now
	return false
}

// effectiveMinSeverity 把渠道级 minSeverity 与策略级下限合并，取更严者。
func effectiveMinSeverity(channelMin, policyMin string) string {
	c := NormalizeSeverity(channelMin)
	p := NormalizeSeverity(policyMin)
	if SeverityRank(p) > SeverityRank(c) {
		return p
	}
	return c
}

// pruneDedupeLocked 清掉窗口外/超量的去重键（调用方已持 m.mu）。
func (m *Manager) pruneDedupeLocked(now time.Time, window time.Duration) {
	if len(m.dedupe) < 256 {
		return
	}
	for k, at := range m.dedupe {
		if now.Sub(at) >= window {
			delete(m.dedupe, k)
		}
	}
	if len(m.dedupe) >= 1024 {
		// 极端情况下整表清空：去重是尽力而为，不能让它把内存撑爆。
		m.dedupe = map[string]time.Time{}
	}
}

// rateAllowed 判断全局每分钟配额是否还有。
func (m *Manager) rateAllowed(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneRateLocked(now)
	return len(m.sendTimes) < m.maxPerMinute
}

// creditRate 记录一次成功投递。
func (m *Manager) creditRate(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendTimes = append(m.sendTimes, now)
	m.pruneRateLocked(now)
}

// pruneRateLocked 丢掉一分钟前的成功投递（调用方已持 m.mu）。
func (m *Manager) pruneRateLocked(now time.Time) {
	cut := now.Add(-time.Minute)
	kept := m.sendTimes[:0]
	for _, at := range m.sendTimes {
		if at.After(cut) {
			kept = append(kept, at)
		}
	}
	m.sendTimes = kept
}

// dedupeKeyOf 计算默认去重键（title+body+event+severity 的 sha256 前 16 hex）。
func dedupeKeyOf(msg Message) string {
	h := sha256.New()
	_, _ = h.Write([]byte(msg.Severity))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(msg.Title))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(msg.Body))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(msg.Event))
	return hex.EncodeToString(h.Sum(nil))[:16]
}
