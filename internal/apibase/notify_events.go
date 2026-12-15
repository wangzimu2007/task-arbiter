package apibase

// T58：业务事件 → 通知渠道分发。
//
// 与 T42 渠道框架的分工：本文件只负责「什么事件、什么严重度、去重键怎么取」；
// 真正的渠道筛选/免打扰/限流/重试/去重仍在 internal/notify.Manager（见 manager.go）。
//
// 硬约束（与 docs/NOTIFICATIONS.md §T58 同步维护）：
//   - **绝不影响主流程**：生产默认异步分发（safego.Go + 超时），失败只写日志与
//     `rule_notify` 事件（桌面通知中心复用这个既有数据源），业务响应不会因此变慢/变错；
//   - 尊重全局总开关 settings.notifyEnabled 与全局免打扰 quietFrom/quietTo；
//   - 渠道级 minSeverity / 渠道免打扰由 Manager.Dispatch 既有逻辑处理；
//   - dedupeKey = 事件类型 + 业务 id：同一次故障重复触发（例如每分钟 tick 都看到
//     同一个坏状态）在去重窗口内只发一次，防刷屏。
//
// 事件目录（severity 由 NotifyEventSeverity 统一给，调用方不要各写一份）：

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/notifylog"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

// 业务事件标识（写进 notify.Message.Event 与发送记录，前端/文档按这个字符串对齐）。
const (
	// NotifyEventTaskPending：任务进入待批准（保留时段创建）。
	NotifyEventTaskPending = "task_pending"
	// NotifyEventTaskFailed：任务重试用尽/放弃（最终失败）。
	NotifyEventTaskFailed = "task_failed"
	// NotifyEventTaskReportedFailed：普通任务 release 上报 failed（未启用重试，
	// 状态保持 done 的 v1 契约），但需要让用户/发起方知道它报告了失败。
	NotifyEventTaskReportedFailed = "task_reported_failed"
	// NotifyEventTaskDepFailed：依赖失败被级联放弃。
	NotifyEventTaskDepFailed = "task_dep_failed"
	// NotifyEventYieldRequested：已有任务被请求让路（宽限期内到安全点）。
	NotifyEventYieldRequested = "task_yield_requested"
	// NotifyEventYieldTimeout：让路宽限期已过、持有者仍未让路（转人工）。
	NotifyEventYieldTimeout = "task_yield_timeout"
	// NotifyEventPreempted：任务已让路并进入 preempted（留了中断快照）。
	NotifyEventPreempted = "task_preempted"
	// NotifyEventPreemptManual：连续让路超限/让路超时，需要人工处理。
	NotifyEventPreemptManual = "task_preempt_needs_manual"
	// NotifyEventLeaseExpired：租约超时（仍占槽，等宽限期）。
	NotifyEventLeaseExpired = "lease_expired"
	// NotifyEventLeaseOverrun：租约超时后持有进程或已上报工作根仍活着（overrun，不强制杀停）。
	NotifyEventLeaseOverrun = "lease_overrun"
	// NotifyEventBackupFailed：备份创建/恢复/导出失败。
	NotifyEventBackupFailed = "backup_failed"
	// NotifyEventServiceDegraded：服务降级（探针不可用 / 库不可读）。
	NotifyEventServiceDegraded = "service_degraded"
	// NotifyEventServiceRecovered：服务从降级恢复。
	NotifyEventServiceRecovered = "service_recovered"
	// NotifyEventDailyDigest：每日失败摘要（汇总事件，不是失败本身）。
	NotifyEventDailyDigest = "task_daily_digest"
)

// NotifyEventSeverity 返回业务事件的默认严重度。
//
// 取值理由（与 docs/NOTIFICATIONS.md 一致）：
//   - critical：需要人立刻处理或数据安全受影响（让路超时/需人工、备份失败、服务降级）；
//   - warn：任务/租约状态变化，值得知道但不紧急（待批准、最终失败、让路请求、过期）；
//   - info：恢复类；未知事件兜底 info（宁可轻，不要误报 critical）。
func NotifyEventSeverity(event string) string {
	switch event {
	case NotifyEventYieldTimeout, NotifyEventPreemptManual,
		NotifyEventBackupFailed, NotifyEventServiceDegraded:
		return notify.SeverityCritical
	case NotifyEventTaskPending, NotifyEventTaskFailed, NotifyEventTaskReportedFailed, NotifyEventTaskDepFailed,
		NotifyEventYieldRequested, NotifyEventPreempted,
		NotifyEventLeaseExpired, NotifyEventLeaseOverrun:
		return notify.SeverityWarn
	default:
		return notify.SeverityInfo
	}
}

// NotifyEvent 是一条待分发的业务通知。
type NotifyEvent struct {
	// Event 是事件标识（上面的常量；未知事件也能发，仅当 info 兜底）。
	Event string
	// Severity 为空时按 NotifyEventSeverity(Event) 取默认值。
	Severity string
	Title    string
	Body     string
	// DedupeKey 为空时退化为 Event（整类事件一个去重键，慎用）。
	DedupeKey string
	// TaskID/RuleID 是结构化关联（B）：任务事件填任务 ID；规则来源填规则 ID。
	// 管理器 Delivery、notifylog Record 与发起方反馈接口都按它查询。
	TaskID string
	RuleID string
}

// NotifyEvent 分发一条业务事件。
//
// 生产路径是**异步**的：立刻返回，真实发送在后台协程里带超时执行；任何失败都只写
// 日志/`rule_notify` 事件，不会回流到调用方。测试/单机验证可把 Server.NotifyEventsSync
// 置 true 让它同步执行，便于确定性断言。
func (s *Server) NotifyEvent(ev NotifyEvent) {
	if s == nil || s.Store == nil {
		return
	}
	ev = normalizeNotifyEvent(ev)
	if s.NotifyEventsSync {
		s.dispatchNotifyEvent(ev)
		return
	}
	safego.Go("notify-event", func() { s.dispatchNotifyEvent(ev) })
}

// normalizeNotifyEvent 补齐 Event/Severity/DedupeKey，保证分发路径行为可预期。
func normalizeNotifyEvent(ev NotifyEvent) NotifyEvent {
	ev.Event = strings.TrimSpace(ev.Event)
	if ev.Event == "" {
		ev.Event = "business_event"
	}
	if strings.TrimSpace(ev.Severity) == "" || !notify.ValidSeverity(ev.Severity) {
		ev.Severity = NotifyEventSeverity(ev.Event)
	}
	ev.Severity = notify.NormalizeSeverity(ev.Severity)
	ev.Title = strings.TrimSpace(ev.Title)
	if ev.Title == "" {
		ev.Title = ev.Event
	}
	ev.Body = strings.TrimSpace(ev.Body)
	ev.DedupeKey = strings.TrimSpace(ev.DedupeKey)
	if ev.DedupeKey == "" {
		ev.DedupeKey = ev.Event
	}
	return ev
}

// dispatchNotifyEvent 同步分发一条事件（异步外壳见 NotifyEvent）。
//
// 全局策略每次现读设置：用户在设置页改完开关/免打扰立刻生效，与 /api/notify/send 一致。
func (s *Server) dispatchNotifyEvent(ev NotifyEvent) (report notify.DispatchReport) {
	settings, err := s.Store.Settings()
	if err != nil {
		// 读设置失败属于旁路故障：事件丢弃，主流程早已完成。
		log.Printf("通知事件 %s 跳过：读取设置失败：%v", ev.Event, err)
		return
	}
	if containsString(settings.NotifyMutedSources, "rule") {
		s.RecordNotification(nil, notifylog.Record{
			Source: "rule", Title: ev.Title, Status: "skipped", ErrorCode: "muted_source",
			BodyHash: notifylog.HashBody(ev.Title, ev.Body), BodyLen: len([]rune(ev.Body)),
		})
		log.Printf("通知事件 %s 已按来源 rule 静音", ev.Event)
		return
	}
	// 失败类事件即使即时外发被策略压下，也进入每日摘要；应用内/审计不受影响。
	s.recordDailyDigestItem(ev, s.CurTime())

	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), notify.DefaultDispatchTimeout)
	defer cancel()
	pol := notify.Policy{
		Enabled:             settings.EffectiveNotifyEnabled(),
		QuietFrom:           settings.QuietFrom,
		QuietTo:             settings.QuietTo,
		QuietMuteAll:        settings.QuietMuteAll,
		CriticalBypassQuiet: true,
	}
	switch ev.Event {
	case NotifyEventDailyDigest:
		// 每日摘要是独立汇总，不受渠道 warn/info 下限影响；仍尊重总开关/免打扰。
		pol.IgnoreChannelMinSeverity = true
	case NotifyEventLeaseExpired:
		// 首超时只进应用内；真正需要手机的是宽限后仍 alive 的 lease_overrun。
		pol.MinSeverity = notify.SeverityCritical
	case NotifyEventTaskReportedFailed:
		// 普通任务失败：手机只收 critical；同标题+结果 24h 只外发一次。
		pol.MinSeverity = notify.SeverityCritical
		pol.DedupeWindow = 24 * time.Hour
	case NotifyEventTaskFailed, NotifyEventTaskDepFailed:
		// 失败/过期类只到 critical 通道；待批准/让路仍按原级别。
		pol.MinSeverity = notify.SeverityCritical
	}
	report = s.notifyManager().Dispatch(ctx, notify.Message{
		Severity:  ev.Severity,
		Title:     ev.Title,
		Body:      ev.Body,
		Event:     ev.Event,
		DedupeKey: ev.DedupeKey,
		Source:    "rule",
		TaskID:    ev.TaskID,
		RuleID:    ev.RuleID,
	}, pol)
	if report.Reason == notify.SkipLoadFailed {
		log.Printf("通知事件 %s 未发送：渠道配置不可读", ev.Event)
		return
	}
	// 重要事件投递失败 → 写 rule_notify 事件进桌面通知中心（与 /api/notify/send 共用）。
	if report.Failed > 0 && notify.SeverityRank(ev.Severity) >= notify.SeverityRank(notify.SeverityWarn) {
		s.recordNotifyFailureEvent(ev.Title, ev.Event, ev.Severity, report)
	}
	s.recordChannelHealthAlerts(report.HealthAlerts)
	status := "skipped"
	if report.Sent > 0 {
		status = "sent"
	} else if report.Failed > 0 {
		status = "failed"
	}
	s.RecordNotification(nil, notifylog.Record{
		Source: "rule", Title: ev.Title, Status: status,
		TaskID: ev.TaskID, RuleID: ev.RuleID,
		BodyHash: notifylog.HashBody(ev.Title, ev.Body), BodyLen: len([]rune(ev.Body)),
		LatencyMS: time.Since(started).Milliseconds(),
	})
	return report
}

// ---- 业务事件便捷构造（severity/去重键集中在这里，业务代码不重复拼）----

// NotifyTaskPending 通知「任务进入待批准」。
func (s *Server) NotifyTaskPending(t *core.Task) {
	if t == nil || strings.TrimSpace(t.ID) == "" {
		return
	}
	body := fmt.Sprintf("任务 %s（%s）进入待批准，需要你批准后才会开始。", t.ID, t.Title)
	if reason := strings.TrimSpace(t.Reason); reason != "" {
		body += " 原因：" + reason
	}
	s.NotifyEvent(NotifyEvent{
		Event:     NotifyEventTaskPending,
		Title:     "任务待批准：" + t.Title,
		Body:      body,
		DedupeKey: "task_pending:" + t.ID,
		TaskID:    t.ID,
		RuleID:    ruleIDFromOrigin(t.Origin),
	})
}

// NotifyTaskFinalFailure 通知「任务最终失败（不再重试）」。
func (s *Server) NotifyTaskFinalFailure(taskID, title string, attempts int, reason string, ruleID ...string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	body := fmt.Sprintf("任务 %s（%s）最终失败", taskID, title)
	if attempts > 0 {
		body += fmt.Sprintf("（已尝试 %d 次）", attempts)
	}
	body += "，不再自动重试。"
	if reason = strings.TrimSpace(reason); reason != "" {
		body += " 原因：" + reason
	}
	rid := ""
	if len(ruleID) > 0 {
		rid = strings.TrimSpace(ruleID[0])
	}
	s.NotifyEvent(NotifyEvent{
		Event:     NotifyEventTaskFailed,
		Title:     "任务最终失败：" + title,
		Body:      body,
		DedupeKey: "task_failed:" + taskID,
		TaskID:    taskID,
		RuleID:    rid,
	})
}

// NotifyTaskDepFailed 通知「依赖失败导致任务被级联放弃」。
func (s *Server) NotifyTaskDepFailed(taskID, title, reason string, ruleID ...string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	body := fmt.Sprintf("任务 %s（%s）因为依赖失败被级联放弃。", taskID, title)
	if reason = strings.TrimSpace(reason); reason != "" {
		body += " 原因：" + reason
	}
	rid := ""
	if len(ruleID) > 0 {
		rid = strings.TrimSpace(ruleID[0])
	}
	s.NotifyEvent(NotifyEvent{
		Event:     NotifyEventTaskDepFailed,
		Title:     "依赖失败：" + title,
		Body:      body,
		DedupeKey: "task_dep_failed:" + taskID,
		TaskID:    taskID,
		RuleID:    rid,
	})
}

// ruleIDFromOrigin 从任务 Origin（"rule:<id>"）解析规则 ID；人工任务返回空。
func ruleIDFromOrigin(origin string) string {
	origin = strings.TrimSpace(origin)
	const prefix = "rule:"
	if strings.HasPrefix(origin, prefix) {
		return strings.TrimSpace(strings.TrimPrefix(origin, prefix))
	}
	return ""
}

// taskReportedFailureText 生成任务结果失败通知的标题/正文。
// 措辞要区分“任务上报的结果是 failed”和“arbiter 上报失败”；后者是误解。
func taskReportedFailureText(taskID, title, result string, exitCode *int, runStatusPath string) (string, string) {
	body := fmt.Sprintf("任务 %s（%s）上报的结果为 %s。普通任务未配置重试，状态仍按 v1 记为 done；请检查任务输出。", taskID, title, result)
	if exitCode != nil {
		body += fmt.Sprintf(" 退出码：%d。", *exitCode)
	}
	if name := strings.TrimSpace(filepath.Base(runStatusPath)); name != "" && name != "." {
		body += " 运行记录：" + name + "。"
	}
	return "任务结果失败：" + title, body
}

// NotifyTaskReportedFailure 通知「普通任务上报 result=failed（未启用重试）」。
// 状态按 v1 契约仍为 done；taskId/result 会进入通知记录，供发起方反馈接口查询。
func (s *Server) NotifyTaskReportedFailure(taskID, title, result, ruleID string, exitCode *int, runStatusPath string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	result = strings.TrimSpace(result)
	eventTitle, body := taskReportedFailureText(taskID, title, result, exitCode, runStatusPath)
	s.NotifyEvent(NotifyEvent{
		Event:     NotifyEventTaskReportedFailed,
		Title:     eventTitle,
		Body:      body,
		DedupeKey: "task_reported_failed:" + strings.ToLower(strings.TrimSpace(title)) + ":" + result,
		TaskID:    taskID,
		RuleID:    strings.TrimSpace(ruleID),
	})
}

// NotifyPreemptEvent 把抢占状态机事件（internal/preempt.Event）映射成通知。
//
// 认不出的 kind 直接忽略：抢占状态机还会产生重排队/恢复等事件，那些不值得打扰。
func (s *Server) NotifyPreemptEvent(kind string, detail map[string]any) {
	var event string
	switch strings.TrimSpace(kind) {
	case preempt.KindYieldRequested:
		event = NotifyEventYieldRequested
	case preempt.KindYieldTimeout:
		event = NotifyEventYieldTimeout
	case preempt.KindPreempted:
		event = NotifyEventPreempted
	case preempt.KindNeedsManual:
		event = NotifyEventPreemptManual
	default:
		return
	}
	taskID := detailString(detail, "taskId")
	title := detailString(detail, "title")
	body := ""
	switch event {
	case NotifyEventYieldRequested:
		by := detailString(detail, "byTitle")
		if by == "" {
			by = detailString(detail, "by")
		}
		body = fmt.Sprintf("任务 %s（%s）被 %s 请求让路，宽限期内会在安全点暂停/重排队。",
			taskID, title, by)
	case NotifyEventYieldTimeout:
		body = fmt.Sprintf("任务 %s（%s）让路宽限期已过仍未让路：阶段 1 不杀进程，已转人工处理。", taskID, title)
	case NotifyEventPreempted:
		body = fmt.Sprintf("任务 %s（%s）已让路并进入 preempted，冷却后会自动重新排队。", taskID, title)
	case NotifyEventPreemptManual:
		reason := detailString(detail, "reason")
		body = fmt.Sprintf("任务 %s（%s）需要人工处理", taskID, title)
		if reason != "" {
			body += "：" + reason
		}
	}
	s.NotifyEvent(NotifyEvent{
		Event:     event,
		Title:     preemptNotifyTitle(event, title),
		Body:      body,
		DedupeKey: event + ":" + taskID,
		TaskID:    taskID,
	})
}

// preemptNotifyTitle 生成抢占类事件的中文标题。
func preemptNotifyTitle(event, title string) string {
	switch event {
	case NotifyEventYieldRequested:
		return "让路请求：" + title
	case NotifyEventYieldTimeout:
		return "让路超时：" + title
	case NotifyEventPreempted:
		return "任务已让路：" + title
	default:
		return "需要人工处理：" + title
	}
}

// NotifyLeaseTransitions 把租约「刚过期 / 刚 overrun」的迁移通知出去（每类每租约只发一次）。
func (s *Server) NotifyLeaseTransitions(transitions []core.LeaseTransition) {
	for _, tr := range transitions {
		lease := tr.Lease
		switch tr.Kind {
		case core.LeaseExpiredEvent:
			s.NotifyEvent(NotifyEvent{
				Event: NotifyEventLeaseExpired,
				Title: "租约超时：" + lease.Title,
				Body: fmt.Sprintf("任务 %s（%s）的租约 %s 已超过到期时间，进入宽限期；持有进程或已上报工作根结束、或宽限期后会自动回收。",
					lease.TaskID, lease.Title, lease.ID),
				DedupeKey: "lease_expired:" + lease.ID,
			})
		case core.LeaseOverrunEvent:
			// R1-08：overrun 可能是 holder 活，也可能是 holder 已死但 ProcessReport.root 仍活；
			// 文案不能再写死“持有进程（pid=HolderPID）仍在运行”。
			aliveParts := make([]string, 0, 2)
			if lease.HolderPID > 0 {
				aliveParts = append(aliveParts, fmt.Sprintf("持有进程（pid=%d）", lease.HolderPID))
			}
			if lease.ProcessReport != nil && lease.ProcessReport.Root.PID > 0 {
				aliveParts = append(aliveParts, fmt.Sprintf("已上报工作根（pid=%d）", lease.ProcessReport.Root.PID))
			}
			aliveDesc := strings.Join(aliveParts, "或")
			if aliveDesc == "" {
				aliveDesc = "持有进程或已上报工作根"
			}
			s.NotifyEvent(NotifyEvent{
				Event: NotifyEventLeaseOverrun,
				Title: "租约 overrun：" + lease.Title,
				Body: fmt.Sprintf("任务 %s（%s）的租约 %s 已过期且宽限期已过，但%s仍在运行；按策略保留不强制杀停。",
					lease.TaskID, lease.Title, lease.ID, aliveDesc),
				DedupeKey: "lease_overrun:" + lease.ID,
			})
		}
	}
}

// NotifyBackupFailure 通知「备份/恢复/导出失败」。
//
// action 是给人看的中文动作名（如「自动备份」「立即备份」「恢复」「导出」）；
// errText 是错误原文：本机绝对路径先脱敏成 `<path>`，再截断到 200 字符
// （LAN 只读档能看到通知正文与 state，不能把主机目录结构带出去）。
func (s *Server) NotifyBackupFailure(action, errText string) {
	action = strings.TrimSpace(action)
	if action == "" {
		action = "备份"
	}
	body := action + "失败"
	if errText = strings.TrimSpace(redactLocalPaths(errText)); errText != "" {
		body += "：" + clipNotifyText(errText, 200)
	}
	// 去重键按动作区分类别：同一次故障反复重试不会刷屏，但「自动备份失败」与
	// 「恢复失败」是两件事，各自能收到一次。
	s.NotifyEvent(NotifyEvent{
		Event:     NotifyEventBackupFailed,
		Title:     action + "失败",
		Body:      body,
		DedupeKey: "backup_failed:" + action,
	})
}

// HealthSignal 是一条服务健康信号（供 CheckServiceHealth 内部使用与测试断言）。
type HealthSignal struct {
	Key      string
	Degraded bool
	Title    string
	Body     string
}

// CheckServiceHealth 检查一次服务健康，**只在状态迁移时**发通知（降级一次、恢复一次）。
//
// 事实来源（都是既有可观测事实，不新增探针）：
//   - probeOK=false 表示本轮没有拿到探针（-probe fake 之外的 nil 场景）；为 true 时
//     VramOK/RamOK 就是 /api/state.ledger 里展示的 degraded 事实；
//   - 库可读性用 Store.Healthy()，与 GET /api/health 的 stateReadable 同一判据。
//
// 由 cmd/arbiter 的 60s 循环调用；也可以在排障时手动触发（同步分发）。
func (s *Server) CheckServiceHealth(probe core.ProbeResult, probeOK bool) {
	if s == nil || s.Store == nil {
		return
	}
	signals := make([]HealthSignal, 0, 3)
	if probeOK {
		if !probe.VramOK {
			signals = append(signals, HealthSignal{
				Key: "gpu_probe", Degraded: true,
				Title: "服务降级：GPU 探针不可用",
				Body:  "GPU/显存探针不可用，相关准入与展示会 fail-closed 或显示为不可用。",
			})
		}
		if !probe.RamOK {
			signals = append(signals, HealthSignal{
				Key: "ram_probe", Degraded: true,
				Title: "服务降级：内存探针不可用",
				Body:  "内存探针不可用，相关准入与展示会 fail-closed。",
			})
		}
	}
	if err := s.Store.Healthy(); err != nil {
		signals = append(signals, HealthSignal{
			Key: "state_db", Degraded: true,
			Title: "服务降级：数据库不可读",
			Body:  "数据库健康检查失败：" + clipNotifyText(err.Error(), 160),
		})
	}
	s.reportHealthTransitions(signals)
}

// reportHealthTransitions 对比上一次健康状态，对每个发生变化的信号发一条事件。
func (s *Server) reportHealthTransitions(signals []HealthSignal) {
	s.healthMu.Lock()
	if s.healthSeen == nil {
		s.healthSeen = map[string]bool{}
	}
	changed := make([]HealthSignal, 0, len(signals))
	degradedNow := map[string]bool{}
	for _, sig := range signals {
		degradedNow[sig.Key] = sig.Degraded
	}
	// 先收集本轮给出的信号。
	for _, sig := range signals {
		if s.healthSeen[sig.Key] == sig.Degraded {
			continue
		}
		s.healthSeen[sig.Key] = sig.Degraded
		changed = append(changed, sig)
	}
	// 再找「上一轮降级、本轮没有出现在信号里」的键（表示恢复）。
	for key, wasDegraded := range s.healthSeen {
		if !wasDegraded {
			continue
		}
		if _, present := degradedNow[key]; present {
			continue
		}
		s.healthSeen[key] = false
		changed = append(changed, HealthSignal{
			Key: key, Degraded: false,
			Title: "服务已恢复：" + healthSignalName(key),
			Body:  healthSignalName(key) + "已恢复正常。",
		})
	}
	s.healthMu.Unlock()

	for _, sig := range changed {
		if sig.Degraded {
			s.NotifyEvent(NotifyEvent{
				Event:     NotifyEventServiceDegraded,
				Title:     sig.Title,
				Body:      sig.Body,
				DedupeKey: "service_degraded:" + sig.Key,
			})
			continue
		}
		s.NotifyEvent(NotifyEvent{
			Event:     NotifyEventServiceRecovered,
			Title:     sig.Title,
			Body:      sig.Body,
			DedupeKey: "service_recovered:" + sig.Key,
		})
	}
}

// healthSignalName 返回健康信号的短中文名（日志/标题用）。
func healthSignalName(key string) string {
	switch key {
	case "gpu_probe":
		return "GPU 探针"
	case "ram_probe":
		return "内存探针"
	case "state_db":
		return "数据库"
	default:
		return key
	}
}

// detailString 从事件 detail（map[string]any）里安全取字符串。
func detailString(detail map[string]any, key string) string {
	if detail == nil {
		return ""
	}
	v, ok := detail[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// clipNotifyText 截断通知正文里的长文本（按字符，不切坏多字节字符）。
func clipNotifyText(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if max <= 0 || len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "…"
}
