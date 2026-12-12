package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/notifyrelay"
)

// HeaderNotifyRelayToken 是 relay 的独立鉴权头。
//
// 刻意不复用桌面 capability / 局域网令牌：relay 只给「发一条通知」的最小权限，
// 持有 relay token 的进程读不到渠道配置、改不了渠道、也看不到发送历史。
const HeaderNotifyRelayToken = "X-Arbiter-Notify-Token" //nolint:gosec // 令牌前缀常量，不是密钥

const (
	// relayMaxBodyBytes 是请求体硬上限（与 /api/notify/send 一致）。
	relayMaxBodyBytes = 64 << 10
	// 标题/正文/事件上限（按 rune 计，避免中文按字节被误判超长）。
	relayMaxTitleRunes  = 200
	relayMaxBodyRunes   = 4000
	relayMaxEventRunes  = 120
	relayMaxTaskIDRunes = 120
)

type notifyRelayRequest struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	Severity string `json:"severity"`
	Event    string `json:"event"`
	// TaskID 可选：同一任务的连续失败按它聚合；缺省时用 title 兜底，
	// 兼容现有 notify.py 调用方（它们暂不发 taskId）。
	TaskID string `json:"taskId"`
}

type notifyRelayResponse struct {
	OK     bool   `json:"ok"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// notifyRelay 返回 relay 单例（懒初始化，失败不缓存，便于修文件后重试）。
func (s *Server) notifyRelay() (*notifyrelay.Relay, error) {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	if s.relay != nil {
		return s.relay, nil
	}
	store, err := notifyrelay.NewStore(notifyrelay.Path())
	if err != nil {
		return nil, err
	}
	s.relay = notifyrelay.New(store, s.CurTime,
		notifyrelay.DefaultPerMinute, notifyrelay.DefaultPerDay, notifyrelay.DefaultDedupeWindow)
	if s.relayAgg == nil {
		s.relayAgg = newRelayAggregator(s.CurTime, defaultRelayAggregateWindow, nil, s.sendRelayAggregateSummary)
	}
	return s.relay, nil
}

// ServeNotifyRelay 处理 POST /api/notify/relay。
//
// 契约（2026-12-09）：
//   - 请求头 X-Arbiter-Notify-Token: <域 token>；
//   - body {"title","body","severity","event"}；
//   - 成功 {"ok":true,"status":"sent"}；失败 {"ok":false,"status":"failed","reason":"..."}；
//   - 失败原因一律脱敏（不返回渠道名、URL、token、上游错误原文）；
//   - 401=未带/无效/已吊销 token；429=超出单 token 限流；400=请求不合法；502=投递失败。
//
// 显式**不要求**桌面 capability：relay 有独立身份层；但该端点仍受最外层
// AccessMiddleware 的本机/令牌/限流约束（服务默认只监听 loopback）。
func (s *Server) ServeNotifyRelay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeNotifyRelay(w, http.StatusMethodNotAllowed, notifyRelayResponse{Status: "failed", Reason: "method_not_allowed"})
		return
	}
	relay, err := s.notifyRelay()
	if err != nil {
		log.Printf("通知 relay：令牌存储不可用：%v", err)
		writeNotifyRelay(w, http.StatusServiceUnavailable, notifyRelayResponse{Status: "failed", Reason: "relay_unavailable"})
		return
	}
	plain := strings.TrimSpace(r.Header.Get(HeaderNotifyRelayToken))
	if plain == "" {
		writeNotifyRelay(w, http.StatusUnauthorized, notifyRelayResponse{Status: "failed", Reason: "unauthorized"})
		return
	}
	token, ok := relay.Authenticate(plain)
	if !ok {
		writeNotifyRelay(w, http.StatusUnauthorized, notifyRelayResponse{Status: "failed", Reason: "unauthorized"})
		return
	}

	var req notifyRelayRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, relayMaxBodyBytes)).Decode(&req); err != nil {
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "invalid_json"})
		return
	}
	title := strings.TrimSpace(req.Title)
	body := strings.TrimSpace(req.Body)
	event := strings.TrimSpace(req.Event)
	severity := strings.TrimSpace(req.Severity)
	taskID := strings.TrimSpace(req.TaskID)
	if severity == "" {
		severity = notify.SeverityWarn
	}
	switch {
	case title == "" && body == "":
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "empty_message"})
		return
	case !notify.ValidSeverity(severity):
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "invalid_severity"})
		return
	case utf8.RuneCountInString(title) > relayMaxTitleRunes:
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "title_too_long"})
		return
	case utf8.RuneCountInString(body) > relayMaxBodyRunes:
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "body_too_long"})
		return
	case utf8.RuneCountInString(event) > relayMaxEventRunes:
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "event_too_long"})
		return
	case utf8.RuneCountInString(taskID) > relayMaxTaskIDRunes:
		writeNotifyRelay(w, http.StatusBadRequest, notifyRelayResponse{Status: "failed", Reason: "task_id_too_long"})
		return
	}

	// 先扣限流，再去重：重复请求也占额度（防止被当成无成本探测通道）。
	if err := relay.Allow(token); err != nil {
		w.Header().Set("Retry-After", "60")
		writeNotifyRelay(w, http.StatusTooManyRequests, notifyRelayResponse{Status: "failed", Reason: "rate_limited"})
		return
	}
	if relay.ShouldSkip(token.ID, event) {
		// 去重命中按“已送达”返回，调用方不会误判失败。
		writeNotifyRelay(w, http.StatusOK, notifyRelayResponse{OK: true, Status: "sent"})
		return
	}

	// 失败通知按任务聚合：窗口内首条正常发，后续折叠；首条发送成功后才
	// Confirm，失败/策略跳过要 Forget，保证重试不会被聚合吞掉。
	agg := s.relayAggregator()
	aggKey := ""
	if relayAggregateEligible(severity, title) {
		aggKey = relayAggregateKey(token.ID, taskID, title)
		if aggKey != "" {
			first, count := agg.Note(aggKey, title, severity)
			if !first {
				log.Printf("通知 relay：tokenId=%s taskId=%q title=%q aggregated=%d",
					token.ID, taskID, title, count)
				writeNotifyRelay(w, http.StatusOK, notifyRelayResponse{Status: "skipped", Reason: "aggregated"})
				return
			}
		}
	}

	settings, err := s.Store.Settings()
	if err != nil {
		log.Printf("通知 relay：读取设置失败：%v", err)
		writeNotifyRelay(w, http.StatusServiceUnavailable, notifyRelayResponse{Status: "failed", Reason: "settings_unavailable"})
		return
	}
	enabled := settings.NotifyEnabled == nil || *settings.NotifyEnabled
	ctx, cancel := context.WithTimeout(r.Context(), notify.DefaultDispatchTimeout)
	defer cancel()
	report := s.DispatchNotify(ctx, notify.Message{
		Severity: severity,
		Title:    title,
		Body:     body,
		Event:    event,
		Source:   "relay",
		// manager 的去重在发送前记账，会把失败重试当重复吞掉。relay 自己去重
		// 只在成功后 MarkSent，因此这里给每次请求唯一 key，避免 manager 抢先拦。
		DedupeKey: "relay:" + token.ID + ":" + strconv.FormatInt(time.Now().UnixNano(), 10),
	}, notify.Policy{
		Enabled:      enabled,
		QuietFrom:    settings.QuietFrom,
		QuietTo:      settings.QuietTo,
		QuietMuteAll: settings.QuietMuteAll,
	})

	if report.Sent > 0 {
		// 只有真正发出成功才写入去重表；失败重试不能被上一次尝试吞掉。
		relay.MarkSent(token.ID, event)
		agg.Confirm(aggKey)
		log.Printf("通知 relay：tokenId=%s event=%q severity=%s sent=%d", token.ID, event, severity, report.Sent)
		writeNotifyRelay(w, http.StatusOK, notifyRelayResponse{OK: true, Status: "sent"})
		return
	}
	reason := relayFailureReason(report)
	// 策略跳过（严重度门槛/免打扰/通知关闭）不是投递失败：HTTP 200 + skipped，
	// 调用方不应把它当 5xx 重试；真正的渠道/网络失败仍返回 502。
	if isPolicySkipReason(reason) {
		agg.Forget(aggKey)
		log.Printf("通知 relay：tokenId=%s event=%q severity=%s skipped=%d reason=%s",
			token.ID, event, severity, report.Skipped, reason)
		writeNotifyRelay(w, http.StatusOK, notifyRelayResponse{OK: false, Status: "skipped", Reason: reason})
		return
	}
	agg.Forget(aggKey)
	log.Printf("通知 relay：tokenId=%s event=%q severity=%s failed=%d skipped=%d reason=%s",
		token.ID, event, severity, report.Failed, report.Skipped, reason)
	writeNotifyRelay(w, http.StatusBadGateway, notifyRelayResponse{Status: "failed", Reason: reason})
}

// relayFailureReason 把分发结果映射成脱敏原因码（不含渠道/URL/上游文本）。
func relayFailureReason(report notify.DispatchReport) string {
	// 先看投递明细：能区分「严重度门槛过滤 / 免打扰 / 渠道禁用」，比笼统的
	// no_channels 更利于调用方排查（仍不回传渠道名或上游文本）。
	// 注意：渠道可能多条（如 Server酱已禁用 + WxPusher 启用但门槛 warn），
	// 明细顺序不保证，所以按「严重度过滤 > 免打扰 > 渠道禁用」分优先级扫描。
	for _, status := range []string{notify.DeliverySkippedSeverity, notify.DeliverySkippedQuiet, notify.DeliverySkippedDisabled} {
		for _, d := range report.Deliveries {
			if d.Status != status {
				continue
			}
			switch status {
			case notify.DeliverySkippedSeverity:
				return "severity_filtered"
			case notify.DeliverySkippedQuiet:
				return "quiet_hours"
			case notify.DeliverySkippedDisabled:
				return "notify_disabled"
			}
		}
	}
	switch report.Reason {
	case notify.SkipNotifyDisabled:
		return "notify_disabled"
	case notify.SkipQuietHours:
		return "quiet_hours"
	case notify.SkipNoChannels:
		return "no_channels"
	case notify.SkipLoadFailed:
		return "channels_unavailable"
	}
	if report.Failed > 0 {
		return "send_failed"
	}
	return "not_sent"
}

func isPolicySkipReason(reason string) bool {
	switch reason {
	case "severity_filtered", "quiet_hours", "notify_disabled":
		return true
	default:
		return false
	}
}

func writeNotifyRelay(w http.ResponseWriter, status int, body notifyRelayResponse) {
	apibase.WriteJSON(w, status, body)
}
