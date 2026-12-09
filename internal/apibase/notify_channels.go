package apibase

// 通知渠道管理 API（T42）与 legacy 微信推送兼容层。
//
// 端点（全部要求桌面身份 + capability；本地库模式经 HandleJSON 进程内调用自动满足）：
//
//	GET    /api/notify/channels            渠道列表（脱敏）
//	POST   /api/notify/channels            新建渠道
//	PUT    /api/notify/channels/{id}       更新渠道（也接受 POST）
//	DELETE /api/notify/channels/{id}       删除渠道
//	POST   /api/notify/channels/{id}/test  发一条测试消息
//	GET    /api/notify/deliveries?limit=   最近发送记录
//	POST   /api/notify/send                分发一条通知
//
// 安全约定：
//   - 渠道 Config（token / SMTP 密码 / webhook URL）只在服务端文件里，任何响应只回
//     ChannelSummary（id/type/name/enabled/minSeverity/quietHours/configured/hint）；
//   - 审计 detail 只写 id/type/name，绝不写配置；
//   - 本文件里所有面向用户的错误文本都不拼配置值（provider 的 Validate/Send 已保证）。
//
// 迁移：EnsureNotifyChannels 在服务启动时调用一次，把 legacy settings.notifyWechatURL
// 自动迁成一条 serverchan 渠道（幂等，文件存在就不再迁）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/notifylog"
)

// 通知渠道审计事件 kind（detail 只含 id/type/name）。
const (
	auditNotifyChannelCreated  = "notify_channel_created"
	auditNotifyChannelUpdated  = "notify_channel_updated"
	auditNotifyChannelDeleted  = "notify_channel_deleted"
	auditNotifyChannelTested   = "notify_channel_tested"
	auditNotifyChannelMigrated = "notify_channel_migrated"
	// auditRuleNotify 是通知中心的既有数据源（T35/T24）：重要投递失败写一条，
	// 复用「应用内通知中心读 events 表」的通道，不新增前端映射。
	auditRuleNotify = "rule_notify"
)

// notifyChannelRequest 是新建/更新渠道的请求体。
//
// 更新时字段语义：ID 必填且不可改；其余字段为空/nil 表示「保持原值」；Config 出现时
// 按键合并（空值删除该键），不出现则整体保留（避免前端回写时把密钥冲掉）。
type notifyChannelRequest struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"`
	Name        string            `json:"name"`
	Enabled     *bool             `json:"enabled"`
	MinSeverity string            `json:"minSeverity"`
	QuietHours  notify.QuietHours `json:"quietHours"`
	Config      map[string]string `json:"config"`
}

// notifyManager 返回渠道管理器（懒初始化；路径跟随数据目录）。
func (s *Server) notifyManager() *notify.Manager {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	if s.notifyMgr != nil {
		return s.notifyMgr
	}
	client := s.NotifyHTTPClient
	if client == nil {
		client = notify.DefaultHTTPClient()
	}
	path := filepath.Join(s.dataDir(), notify.ChannelsFileName)
	s.notifyMgr = notify.NewManager(path, client, s.CurTime, log.Printf)
	return s.notifyMgr
}

// NotifyChannelSummaries 返回脱敏渠道列表（/api/state 与 GET /api/notify/channels 共用）。
func (s *Server) NotifyChannelSummaries() []notify.ChannelSummary {
	return s.notifyManager().Summaries()
}

// NotifyStats 返回通知投递的进程内计数（T71：GET /api/metrics 的 counters.notify）。
//
// 只含整数（sent/failed/skipped/byReason），不含渠道配置、URL、token 或错误文本。
func (s *Server) NotifyStats() notify.Stats {
	return s.notifyManager().Stats()
}

// DispatchNotify 是「按现有渠道策略分发一条消息」的导出入口。
//
// 供 internal/api 的通知 relay 复用同一 Manager（渠道筛选/免打扰/限流/重试/去重/
// 发送历史都在 Manager 内），避免在 api 包重新实现一套。只暴露 dispatch 动作，
// 不暴露 Manager 本身，调用方拿不到渠道配置。
func (s *Server) DispatchNotify(ctx context.Context, msg notify.Message, pol notify.Policy) notify.DispatchReport {
	return s.notifyManager().Dispatch(ctx, msg, pol)
}

// EnsureNotifyChannels 在服务启动时执行 legacy 微信 URL 的一次性渠道迁移。
//
// 幂等：渠道文件已存在（哪怕内容为空）时什么都不做；legacy URL 为空时也不做。
// 写审计 notify_channel_migrated（detail 只含 id/type/name）。
func (s *Server) EnsureNotifyChannels() {
	if s.Store == nil {
		return
	}
	settings, err := s.Store.Settings()
	if err != nil {
		log.Printf("通知渠道迁移跳过：读取设置失败：%v", err)
		return
	}
	legacyURL := strings.TrimSpace(settings.NotifyWechatURL)
	if legacyURL == "" {
		return
	}
	ch, migrated, err := s.notifyManager().EnsureLegacyWechat(legacyURL)
	if err != nil {
		log.Printf("通知渠道迁移失败（legacy 微信 URL 保留，可稍后重试）：%v", err)
		return
	}
	if !migrated {
		return
	}
	s.insertNotifyAudit(nil, auditNotifyChannelMigrated, ch, "arbiter")
	log.Printf("通知渠道迁移完成：legacy 微信 URL → 渠道 %s（type=%s，密钥不写日志）", ch.ID, ch.Type)
}

// ServeNotifyChannels 处理 GET/POST /api/notify/channels。
func (s *Server) ServeNotifyChannels(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	mgr := s.notifyManager()
	switch r.Method {
	case http.MethodGet:
		WriteJSON(w, http.StatusOK, map[string]any{
			"channels": mgr.Summaries(),
			"types":    notify.SupportedTypes(),
		})
	case http.MethodPost:
		var req notifyChannelRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
			WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json",
				`请求体必须是 {"type":"...","name":"...","config":{...}}`))
			return
		}
		// 默认启用状态按类型决定：历史上所有类型默认启用；T44 华为 Push Kit
		// 是「可选启用」渠道，未显式传 enabled 时默认关（与 UI 新建弹窗一致）。
		enabled := notify.DefaultEnabled(req.Type)
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = notify.NewChannelID()
		}
		severity := req.MinSeverity
		if strings.TrimSpace(severity) == "" {
			severity = notify.SeverityInfo
		}
		ch, err := mgr.CreateChannel(notify.Channel{
			ID:          id,
			Type:        req.Type,
			Name:        req.Name,
			Enabled:     enabled,
			MinSeverity: severity,
			QuietHours:  req.QuietHours,
			Config:      req.Config,
		})
		if err != nil {
			s.writeNotifyChannelError(w, err)
			return
		}
		s.insertNotifyAudit(r, auditNotifyChannelCreated, ch, "")
		WriteJSON(w, http.StatusOK, map[string]any{"channel": ch.Summary()})
	default:
		WriteJSON(w, http.StatusMethodNotAllowed,
			ErrBody("method_not_allowed", "只支持 GET / POST"))
	}
}

// ServeNotifyChannelByID 处理 /api/notify/channels/{id} 与 /{id}/test。
func (s *Server) ServeNotifyChannelByID(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/notify/channels/")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		WriteJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	isTest := strings.HasSuffix(rest, "/test")
	id := strings.TrimSuffix(rest, "/test")
	id = strings.Trim(id, "/")
	if id == "" || strings.Contains(id, "/") {
		WriteJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	mgr := s.notifyManager()
	if isTest {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed,
				ErrBody("method_not_allowed", "测试发送只支持 POST"))
			return
		}
		s.serveNotifyChannelTest(w, r, mgr, id)
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPost:
		s.serveNotifyChannelUpdate(w, r, mgr, id)
	case http.MethodDelete:
		ch, ok, err := mgr.Channel(id)
		if err != nil {
			s.writeNotifyChannelError(w, err)
			return
		}
		if !ok {
			WriteJSON(w, http.StatusNotFound, map[string]any{
				"error": "notify_channel_not_found", "detail": "渠道不存在",
			})
			return
		}
		removed, err := mgr.DeleteChannel(id)
		if err != nil {
			s.writeNotifyChannelError(w, err)
			return
		}
		if !removed {
			WriteJSON(w, http.StatusNotFound, map[string]any{
				"error": "notify_channel_not_found", "detail": "渠道不存在",
			})
			return
		}
		s.insertNotifyAudit(r, auditNotifyChannelDeleted, ch, "")
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		WriteJSON(w, http.StatusMethodNotAllowed,
			ErrBody("method_not_allowed", "只支持 PUT / POST / DELETE"))
	}
}

// serveNotifyChannelUpdate 处理渠道更新（字段缺省=保持原值，config 出现则按键合并）。
func (s *Server) serveNotifyChannelUpdate(w http.ResponseWriter, r *http.Request, mgr *notify.Manager, id string) {
	existing, ok, err := mgr.Channel(id)
	if err != nil {
		s.writeNotifyChannelError(w, err)
		return
	}
	if !ok {
		WriteJSON(w, http.StatusNotFound, map[string]any{
			"error": "notify_channel_not_found", "detail": "渠道不存在",
		})
		return
	}
	var req notifyChannelRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json",
			`请求体必须是 {"type":"...","name":"...","config":{...}}`))
		return
	}
	updated := existing
	if strings.TrimSpace(req.Type) != "" {
		updated.Type = req.Type
	}
	if strings.TrimSpace(req.Name) != "" {
		updated.Name = req.Name
	}
	if req.Enabled != nil {
		updated.Enabled = *req.Enabled
	}
	if strings.TrimSpace(req.MinSeverity) != "" {
		updated.MinSeverity = req.MinSeverity
	}
	if req.QuietHours != (notify.QuietHours{}) {
		updated.QuietHours = req.QuietHours
	}
	if req.Config != nil {
		merged := make(map[string]string, len(existing.Config)+len(req.Config))
		for k, v := range existing.Config {
			merged[k] = v
		}
		for k, v := range req.Config {
			key := strings.TrimSpace(strings.ToLower(k))
			if strings.TrimSpace(v) == "" {
				delete(merged, key)
				continue
			}
			merged[key] = strings.TrimSpace(v)
		}
		updated.Config = merged
	}
	// T53：更新用 UpdateChannelAllowingEnvSecrets —— 文件配置可能缺密钥（密钥只在
	// 环境变量里），校验要看「env 注入后的有效配置」，但落盘仍只用文件配置。
	ch, err := mgr.UpdateChannelAllowingEnvSecrets(updated)
	if err != nil {
		s.writeNotifyChannelError(w, err)
		return
	}
	s.insertNotifyAudit(r, auditNotifyChannelUpdated, ch, "")
	WriteJSON(w, http.StatusOK, map[string]any{"channel": ch.Summary()})
}

// serveNotifyChannelTest 发送一条测试消息（不受开关/级别/免打扰影响）。
func (s *Server) serveNotifyChannelTest(w http.ResponseWriter, r *http.Request, mgr *notify.Manager, id string) {
	ch, ok, err := mgr.Channel(id)
	if err != nil {
		s.writeNotifyChannelError(w, err)
		return
	}
	if !ok {
		WriteJSON(w, http.StatusNotFound, map[string]any{
			"error": "notify_channel_not_found", "detail": "渠道不存在",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), notify.DefaultDispatchTimeout)
	defer cancel()
	delivery, err := mgr.TestChannel(ctx, id)
	// 测试动作本身记审计（即使发送失败）；detail 仍只含 id/type/name。
	s.insertNotifyAudit(r, auditNotifyChannelTested, ch, "")
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, notify.ErrChannelNotFound) {
			status = http.StatusNotFound
		} else if delivery.Status == notify.DeliveryInvalidConfig || delivery.Attempts == 0 {
			// 配置不合法属于请求问题，不是上游故障。
			status = http.StatusBadRequest
		}
		WriteJSON(w, status, map[string]any{
			"ok": false, "error": "测试消息发送失败", "detail": err.Error(),
		})
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "delivery": delivery})
}

// ServeNotifyDeliveries 处理 GET /api/notify/deliveries?limit=。
func (s *Server) ServeNotifyDeliveries(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	limit := 50
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", "limit 必须是 1..100 的整数"))
			return
		}
		limit = n
	}
	deliveries := s.notifyManager().Deliveries(limit)
	WriteJSON(w, http.StatusOK, map[string]any{
		"deliveries": deliveries,
		"records":    s.NotifyRecords(limit),
		"health":     notifyChannelHealth(deliveries),
	})
}

// notifySendRequest 是 POST /api/notify/send 的请求体。
type notifySendRequest struct {
	Severity  string `json:"severity"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Event     string `json:"event"`
	DedupeKey string `json:"dedupeKey"`
	// P2：来源/关联（可选）。source 为空 = notify_send；规则/备份等自动来源可被静音。
	Source string `json:"source"`
	TaskID string `json:"taskId"`
	RuleID string `json:"ruleId"`
}

// ServeNotifySend 处理 POST /api/notify/send：按渠道策略分发一条通知。
func (s *Server) ServeNotifySend(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	s.notifySendMu.Lock()
	defer s.notifySendMu.Unlock()
	var req notifySendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json",
			`请求体必须是 {"severity":"warn","title":"...","body":"..."}`))
		return
	}
	if !notify.ValidSeverity(req.Severity) {
		WriteJSON(w, http.StatusBadRequest,
			ErrBody("invalid_param", "severity 只能是 info / warn / critical"))
		return
	}
	if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "" {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", "title 与 body 至少填一个"))
		return
	}
	started := time.Now()
	callerPID, callerProc := s.CallerInfo(r)
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "notify_send"
	}
	cw := &captureResponseWriter{ResponseWriter: w}
	w = cw
	recordErr := ""
	defer func() {
		s.RecordNotification(r, notifylog.Record{
			Source: source, ErrorCode: recordErr, Title: req.Title,
			BodyHash: notifylog.HashBody(req.Title, req.Body), BodyLen: len([]rune(req.Body)),
			CallerPID: callerPID, CallerProcess: callerProc,
			Status: inferNotifyStatus(cw), Channel: "dispatch",
			TaskID: strings.TrimSpace(req.TaskID), RuleID: strings.TrimSpace(req.RuleID),
			LatencyMS: time.Since(started).Milliseconds(),
		})
	}()
	settings, err := s.Store.Settings()
	if err != nil {
		log.Printf("通知分发：读取设置失败：%v", err)
		WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "读取通知设置失败"})
		return
	}
	enabled := settings.NotifyEnabled == nil || *settings.NotifyEnabled
	// P2：自动来源静音；手动 notify_send/test 不受影响。
	if source != "notify_send" && source != "test" && containsString(settings.NotifyMutedSources, source) {
		recordErr = "muted_source"
		WriteJSON(w, http.StatusOK, map[string]any{"ok": false, "skipped": true, "reason": "来源已静音：" + source})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), notify.DefaultDispatchTimeout)
	defer cancel()
	report := s.notifyManager().Dispatch(ctx, notify.Message{
		Severity: req.Severity, Title: req.Title, Body: req.Body, Event: req.Event,
		DedupeKey: req.DedupeKey, Source: source,
		CallerPID: callerPID, CallerProcess: callerProc,
		TaskID: strings.TrimSpace(req.TaskID), RuleID: strings.TrimSpace(req.RuleID),
	}, notify.Policy{
		Enabled:      enabled,
		QuietFrom:    settings.QuietFrom,
		QuietTo:      settings.QuietTo,
		QuietMuteAll: settings.QuietMuteAll,
	})
	if report.Reason == notify.SkipLoadFailed {
		WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "读取通知渠道失败"})
		return
	}
	// 重要通知投递失败 → 写一条 rule_notify 事件，进桌面通知中心（复用既有数据源）。
	if report.Failed > 0 && notify.SeverityRank(req.Severity) >= notify.SeverityRank(notify.SeverityWarn) {
		s.recordNotifyFailureEvent(req.Title, req.Event, req.Severity, report)
	}
	s.recordChannelHealthAlerts(report.HealthAlerts)
	body := map[string]any{
		"ok":         report.Reason == "" && report.Failed == 0,
		"sent":       report.Sent,
		"failed":     report.Failed,
		"skipped":    report.Skipped,
		"deliveries": report.Deliveries,
	}
	if report.Reason != "" {
		body["skipped"] = true
		body["reason"] = report.Reason
	}
	WriteJSON(w, http.StatusOK, body)
}

// recordNotifyFailureEvent 把「重要通知投递失败」写进 events 表（kind=rule_notify）。
//
// T58 起 HTTP 手发与业务事件分发共用：只写脱敏信息（渠道类型 + 脱敏错误文本 +
// 事件标识），不含渠道配置/URL/token。写失败只记日志，不影响已经完成的业务动作。
func (s *Server) recordNotifyFailureEvent(title, event, severity string, report notify.DispatchReport) {
	if s.Store == nil {
		return
	}
	first := notify.Delivery{}
	for _, d := range report.Deliveries {
		if d.Status == notify.DeliveryFailed || d.Status == notify.DeliveryAuthFailed ||
			d.Status == notify.DeliveryInvalidConfig {
			first = d
			break
		}
	}
	msg := "通知投递失败"
	if t := strings.TrimSpace(title); t != "" {
		msg += "：" + t
	}
	if first.Type != "" {
		msg += "（渠道类型 " + first.Type
		if first.LastError != "" {
			msg += "：" + first.LastError
		}
		msg += "）"
	} else if first.LastError != "" {
		msg += "（" + first.LastError + "）"
	}
	detail, err := json.Marshal(map[string]any{
		"message":   msg,
		"at":        s.CurTime().Format(time.RFC3339),
		"channelId": first.ChannelID,
		"severity":  notify.NormalizeSeverity(severity),
		"event":     strings.TrimSpace(event),
	})
	if err != nil {
		return
	}
	if err := s.Store.InsertEvent(auditRuleNotify, "notify", string(detail),
		s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：通知失败事件写入失败：%v", err)
	}
}

// recordChannelHealthAlerts 把 Manager 的渠道健康迁移写成应用内事件（A）。
//
// 关键约束：**绝不调用 NotifyEvent/Dispatch 再外发**，否则坏渠道会循环失败；
// 只写 events.kind=rule_notify，由桌面通知中心/已有 toast 机制展示。
func (s *Server) recordChannelHealthAlerts(alerts []notify.HealthAlert) {
	for _, a := range alerts {
		if s == nil || s.Store == nil {
			return
		}
		event := "notify_channel_failing"
		var msg string
		if a.Kind == notify.HealthAlertRecovered {
			event = "notify_channel_recovered"
			msg = "通知渠道已恢复：" + a.ChannelID
		} else {
			msg = "通知渠道连续失败：" + a.ChannelID
			if a.Type != "" {
				msg += "（" + a.Type + "）"
			}
			if a.Streak > 1 {
				msg += fmt.Sprintf("，连续 %d 次", a.Streak)
			}
			if a.LastError != "" {
				msg += "；" + a.LastError
			}
		}
		detail, err := json.Marshal(map[string]any{
			"message": msg, "at": a.At, "event": event,
			"channelId": a.ChannelID, "type": a.Type, "streak": a.Streak,
		})
		if err != nil {
			continue
		}
		if err := s.Store.InsertEvent(auditRuleNotify, "notify", string(detail),
			s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
			log.Printf("警告：渠道健康事件写入失败：%v", err)
		}
	}
}

// writeNotifyChannelError 把渠道存储/校验错误映射成 HTTP 响应（错误文本不含配置值）。
func (s *Server) writeNotifyChannelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, notify.ErrChannelExists):
		WriteJSON(w, http.StatusConflict, map[string]any{
			"error": "notify_channel_exists", "detail": "渠道 id 已存在",
		})
	case errors.Is(err, notify.ErrChannelNotFound):
		WriteJSON(w, http.StatusNotFound, map[string]any{
			"error": "notify_channel_not_found", "detail": "渠道不存在",
		})
	default:
		WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_param", "detail": err.Error(),
		})
	}
}

// insertNotifyAudit 写渠道管理审计事件（detail 只含 id/type/name）。
//
// actor：显式传值优先（启动迁移用 "arbiter"）；否则按请求来源 desktop/api。
func (s *Server) insertNotifyAudit(r *http.Request, kind string, ch notify.Channel, actor string) {
	if s.Store == nil {
		return
	}
	if actor == "" {
		actor = "api"
		if IsDesktopRequest(r) {
			actor = "desktop"
		}
	}
	detail, err := json.Marshal(map[string]string{
		"id":   ch.ID,
		"type": ch.Type,
		"name": ch.Name,
	})
	if err != nil {
		log.Printf("警告：通知渠道审计序列化失败：%v", err)
		return
	}
	if err := s.Store.InsertEvent(kind, actor, string(detail),
		s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：通知渠道审计写入失败：%v", err)
	}
}

// containsString 判断字符串切片是否包含目标（来源静音用）。
func containsString(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// notifyChannelHealth 从最近投递记录汇总每渠道健康（新→旧）：最近成功/失败、连续失败、
// 最近延迟、发送/失败计数。只读内存记录，不主动发测试消息。
func notifyChannelHealth(deliveries []notify.Delivery) []map[string]any {
	type agg struct {
		id, typ, lastAt, lastStatus string
		lastLatency                 int64
		sent, failed, streak        int
		seenFirst                   bool
		streakBroken                bool
	}
	order := make([]string, 0, 4)
	byID := map[string]*agg{}
	for _, d := range deliveries {
		if strings.TrimSpace(d.ChannelID) == "" {
			continue
		}
		a := byID[d.ChannelID]
		if a == nil {
			a = &agg{id: d.ChannelID, typ: d.Type}
			byID[d.ChannelID] = a
			order = append(order, d.ChannelID)
		}
		if !a.seenFirst {
			a.seenFirst, a.lastAt, a.lastStatus, a.lastLatency = true, d.At, d.Status, d.LatencyMS
		}
		if d.Status == notify.DeliverySent {
			a.sent++
		} else if d.Status == notify.DeliveryFailed || d.Status == notify.DeliveryAuthFailed || d.Status == notify.DeliveryInvalidConfig {
			a.failed++
		}
		if !a.streakBroken {
			if d.Status == notify.DeliverySent {
				a.streakBroken = true
			} else if d.Status == notify.DeliveryFailed || d.Status == notify.DeliveryAuthFailed || d.Status == notify.DeliveryInvalidConfig {
				a.streak++
			}
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, id := range order {
		a := byID[id]
		out = append(out, map[string]any{
			"channelId": id, "type": a.typ, "lastAt": a.lastAt, "lastStatus": a.lastStatus,
			"lastLatencyMs": a.lastLatency, "consecutiveFailures": a.streak,
			"sent": a.sent, "failed": a.failed,
		})
	}
	return out
}
