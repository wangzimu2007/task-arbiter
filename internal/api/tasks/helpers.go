package tasks

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 任务域专用辅助 ----------

// decisionView 是给 API/审计用的稳定决策摘要（不持久化任务本身）。
func decisionView(d approvalDecision) map[string]any {
	effect := "defer"
	if d.Allow {
		effect = "allow"
	}
	return map[string]any{
		"decisionId":       d.DecisionID,
		"effect":           effect,
		"code":             d.Code,
		"reason":           d.Reason,
		"source":           d.Source,
		"policyRevision":   d.PolicyRevision,
		"scheduleRevision": d.ScheduleRevision,
		"inputDigest":      d.InputDigest,
		"scope":            d.Scope,
		"presence":         d.Presence,
		"impact":           d.Impact,
		"priority":         d.Priority,
		"sourceClass":      d.SourceClass,
		"automation":       d.Automation,
		"matrix": map[string]any{
			"allow": d.MatrixAllow, "effect": d.MatrixEffect, "code": d.MatrixCode,
		},
	}
}

// taskImpact 是影子分类：foreground / gpu / io / light。
// 矩阵 v2 用 gpu/io 区分“后台 GPU”和“普通后台 IO”，避免 background 挡位误挡 GPU。
func taskImpact(t *core.Task) string {
	if requiresForeground(t) {
		return "foreground"
	}
	for k := range t.Resources {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "gpu") || strings.EqualFold(k, "igpu") {
			return "gpu"
		}
	}
	switch strings.ToLower(strings.TrimSpace(t.Kind)) {
	case "image", "video", "model", "audio":
		return "gpu"
	}
	if t.VramGB != nil && *t.VramGB > 6 {
		return "gpu"
	}
	for k := range t.Resources {
		lk := strings.ToLower(k)
		if lk == "network" || lk == "disk" || lk == "io" {
			return "io"
		}
	}
	return "light"
}
func requiresForeground(t *core.Task) bool {
	_, ok := t.Resources["foreground"]
	return ok
}

// isSigninTask 判定签到类：通用默认只认显式 kind=signin（R2-14 / R3-V1 B4）。
//
// 旧行为“标题含签到即签到类”曾让任意普通/重型任务仅凭标题获得批准、并发、前台与
// 资源豁免；现在只有显式 kind=signin 默认生效。个人兼容需显式开启 settings.signinTitleCompat
// （默认 false，创建时写 warnings / 审计可追溯），开启后标题含“签到”才按签到类处理。
func isSigninTask(st *core.State, t *core.Task) bool {
	return core.IsSigninTask(t, st != nil && st.Settings.SigninTitleCompat)
}

// FindTask 按 id 找任务。
//
// 导出的原因：api 包的业务动作（DeleteTask/ReleaseTask，桌面壳用）也要同一份实现，
// 跨包只能用导出名；别各抄一份、迟早漂移。
func FindTask(st *core.State, id string) *core.Task {
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return &st.Tasks[i]
		}
	}
	return nil
}

// approvalDecision 是创建/reset/acquire 共用的纯批准判定。
//
// 先复刻旧行为，不在这里做资源准入；manual/preapproved 的可信来源收紧
// 在后续步骤通过入参/服务端派生处理。
type approvalDecision struct {
	Allow            bool
	Code             string
	Reason           string
	Source           string
	DecisionID       string
	PolicyRevision   string
	ScheduleRevision string
	InputDigest      string
	Scope            map[string]any
	// 影子字段：为后续 automation/impact 矩阵积累决策数据，不参与当前放行。
	Presence     string
	Impact       string
	Priority     string
	SourceClass  string
	Automation   string
	MatrixAllow  bool
	MatrixCode   string
	MatrixEffect string
}

// decideApproval 只做“规则判定”，不在这里读时钟以外的外部事实。
// 元数据（decisionId/revision/digest/scope）由外层补齐，保证同一份规则可重放。
func decideApproval(st *core.State, t *core.Task, now time.Time) approvalDecision {
	d := decideApprovalCore(st, t, now)
	d.DecisionID = "dec-" + core.NewID(10)
	d.PolicyRevision = "approval-v3"
	d.ScheduleRevision = scheduleRevision(st)
	d.InputDigest = taskInputDigest(t)
	d.Scope = decisionScope(t)
	d.Impact = taskImpactV3(t)
	d.Priority = t.Priority
	d.SourceClass = taskSourceV3(t)
	presence, automation := core.PolicyBusy, core.AutomationInherit
	if st != nil {
		presence, automation = st.Timetable.AdmissionAt(now)
	}
	if presence == core.PolicyFree {
		d.Presence = "free"
	} else {
		d.Presence = "busy"
	}
	d.Automation = string(automation)
	return d
}

func decideApprovalCore(st *core.State, t *core.Task, now time.Time) approvalDecision {
	// 模式：
	//   off      只走旧规则（回滚）
	//   shadow   旧规则裁决 + 矩阵只计算/记录（默认，行为不变）
	//   1/on     矩阵裁决
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("ARBITER_APPROVAL_MATRIX")))
	if mode == "" {
		mode = "shadow"
	}
	legacy := decideApprovalLegacy(st, t, now)
	if mode == "off" {
		return legacy
	}
	if mode != "1" && mode != "on" {
		presence, automation := core.PolicyBusy, core.AutomationInherit
		if st != nil {
			presence, automation = st.Timetable.AdmissionAt(now)
		}
		m := resolveMatrixV3(presence, automation, taskImpactV3(t), taskSourceV3(t), t.Priority, approvalFresh(st, t, now))
		legacy.MatrixAllow = m.Allow
		legacy.MatrixCode = m.Code
		legacy.MatrixEffect = "defer"
		if m.Allow {
			legacy.MatrixEffect = "allow"
		}
		legacy.Presence = legacyPresence(st, now)
		legacy.Automation = string(automation)
		legacy.Impact = taskImpactV3(t)
		return legacy
	}
	if t.Manual {
		return approvalDecision{Allow: true, Code: "approved_manual", Reason: "手动任务：直接放行", Source: "manual"}
	}
	if isSigninTask(st, t) {
		return approvalDecision{Allow: true, Code: "approved_signin", Reason: "签到类：不拦截", Source: "signin"}
	}
	presence, automation := core.PolicyBusy, core.AutomationInherit
	if st != nil {
		presence, automation = st.Timetable.AdmissionAt(now)
	}
	fresh := approvalFresh(st, t, now)
	d := resolveMatrixV3(presence, automation, taskImpactV3(t), taskSourceV3(t), t.Priority, fresh)
	d.Presence = legacyPresence(st, now)
	d.Automation = string(automation)
	d.Impact = taskImpactV3(t)
	return d
}

func decideApprovalLegacy(st *core.State, t *core.Task, now time.Time) approvalDecision {
	if t.Manual {
		return approvalDecision{Allow: true, Code: "approved_manual", Reason: "手动任务：直接放行", Source: "manual"}
	}
	if isSigninTask(st, t) {
		return approvalDecision{Allow: true, Code: "approved_signin", Reason: "签到类：不拦截", Source: "signin"}
	}
	if st != nil && st.Timetable.ModeAt(now) == core.ModeAvailable {
		return approvalDecision{Allow: true, Code: "approved_available", Reason: "非保留时段，可自动使用", Source: "timetable"}
	}
	if approvalFresh(st, t, now) {
		return approvalDecision{Allow: true, Code: "approved_fresh", Reason: "保留时段内已获批准", Source: "approval"}
	}
	if t.Preapproved && !requiresForeground(t) {
		return approvalDecision{Allow: true, Code: "approved_preapproved_background", Reason: "预批准（后台任务）", Source: "preapproved"}
	}
	return approvalDecision{Allow: false, Code: "pending_reserved", Reason: "保留时段，需要批准", Source: "timetable"}
}

// invalidateStaleApproval 是 R3-V3 C11 / R2-18 的统一失效入口：在 acquire 最前面、
// 任何显式批准/状态/依赖/冷却早退之前调用。只有「status=approved 且批准已不新鲜」的
// 任务被失效：写 ApprovalInvalidatedAt、清空 ApprovedAt/TTL/scope，并转为 pending，
// 使桌面 pending 列表/审批入口可见（可按原 ID 重批）。普通未批准 pending 不受影响；
// done/failed/running/preempted 的任务不因历史 ApprovedAt 被改写。
func invalidateStaleApproval(st *core.State, t *core.Task, now time.Time) bool {
	if t == nil {
		return false
	}
	// R3-V4 / C1 C11：归一化 V2(e1e02cd) 遗留的 approved + ApprovalInvalidatedAt + ApprovedAt=nil
	// 明确旧组合（V2 失效时清空 ApprovedAt 但保留 approved）。旧桌面 pending 列表原本看不到；
	// acquire 入口把它转回 pending，使 pending 可见、可重批、且因 ApprovedAt 为空不会被回拨复活。
	if t.Status == core.TaskApproved && t.ApprovedAt == nil && t.ApprovalInvalidatedAt != nil {
		t.Status = core.TaskPending
		return true
	}
	if t.Status != core.TaskApproved || t.ApprovedAt == nil || approvalFresh(st, t, now) {
		return false
	}
	at := core.TimeOf(now)
	t.ApprovalInvalidatedAt = &at
	t.ApprovedAt = nil
	t.ApprovalTTLMin = 0
	t.ApprovalScope = ""
	t.Status = core.TaskPending
	return true
}

func approvalFresh(st *core.State, t *core.Task, now time.Time) bool {
	ttl := time.Hour
	if t.ApprovalTTLMin > 0 {
		ttl = time.Duration(t.ApprovalTTLMin) * time.Minute
	}
	// R2-18 / R3-V1 B5：批准年龄必须落在 [0, ttl] 内。
	// 负年龄（时钟回拨到批准前）或未来 ApprovedAt 都不得视为 fresh；过期后回拨到仍为正
	// 年龄区间的情形由 acquire 侧“发现批准不再新鲜即失效”处理（见 mutate.go）。
	if t.ApprovedAt == nil {
		return false
	}
	age := now.Sub(t.ApprovedAt.Std())
	if age < 0 || age > ttl {
		return false
	}
	return t.ApprovalScope == "" || t.ApprovalScope == scheduleRevision(st)
}

func legacyPresence(st *core.State, now time.Time) string {
	if st != nil && st.Timetable.ModeAt(now) == core.ModeAvailable {
		return "free"
	}
	return "busy"
}

// ---- approval-v3 shadow dimensions ----
func taskImpactV3(t *core.Task) string {
	if requiresForeground(t) {
		return "foreground"
	}
	if t.ExclusiveGPU || (t.Kind == "model" && t.VramGB != nil && *t.VramGB >= 16) {
		return "gpu-exclusive"
	}
	for k := range t.Resources {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "gpu") || strings.EqualFold(k, "igpu") {
			return "gpu-shared"
		}
	}
	switch strings.ToLower(strings.TrimSpace(t.Kind)) {
	case "image", "video", "model", "audio":
		return "gpu-shared"
	}
	if t.VramGB != nil && *t.VramGB > 6 {
		return "gpu-shared"
	}
	if strings.EqualFold(t.NetworkClass, "stream") {
		return "network-stream"
	}
	if strings.EqualFold(t.NetworkClass, "bulk") || t.NetworkKBps >= 50 {
		return "network-bulk"
	}
	for k := range t.Resources {
		lk := strings.ToLower(k)
		if lk == "network" || lk == "disk" || lk == "io" {
			return "io"
		}
	}
	return "light"
}
func taskSourceV3(t *core.Task) string {
	if t.Manual {
		return "desktop/manual"
	}
	if t.Preapproved {
		return "trusted-preapproved"
	}
	if strings.HasPrefix(t.BatchID, "runtime-batch:") || strings.HasPrefix(t.Origin, "rule:") {
		return "scheduler"
	}
	return "api/self-report"
}
func resolveMatrixV3(presence core.Policy, automation core.Automation, impact, source, priority string, fresh bool) approvalDecision {
	allow := func(code, reason, src string) approvalDecision {
		return approvalDecision{Allow: true, Code: code, Reason: reason, Source: src}
	}
	ask := func(code, reason string) approvalDecision {
		return approvalDecision{Allow: false, Code: code, Reason: reason, Source: "matrix-v3"}
	}
	automation = core.NormalizeAutomation(automation)
	// 人工/最高优先级是逃生口；closed 也不拦。
	if source == "desktop/manual" || priority == "P-1" || source == "trusted-preapproved" {
		return allow("approved_human_or_pinned", "人工任务/P-1/可信预批准", "matrix-v3")
	}
	if automation == core.AutomationClosed {
		return ask("automation_closed", "该时段禁止自动化自动开始")
	}
	if automation == core.AutomationOpen {
		return allow("approved_automation_open", "该时段自动化全放行", "automation")
	}
	if presence == core.PolicyFree && automation == core.AutomationInherit {
		return allow("approved_available", "非保留时段，可自动使用", "timetable")
	}
	if fresh {
		return allow("approved_fresh", "保留时段内已获批准", "approval")
	}
	if automation == core.AutomationBackground {
		switch impact {
		case "foreground":
			return ask("pending_foreground_approval", "后台允许，但前台仍需批准")
		case "gpu-exclusive", "network-stream", "network-bulk":
			return ask("pending_high_impact", "高影响任务在后台挡位仍需批准")
		default:
			return allow("approved_background", "该时段允许普通后台任务", "matrix-v3")
		}
	}
	if impact == "light" && (automation == core.AutomationInherit || automation == core.AutomationLight) {
		return allow("approved_light", "轻任务在保留时段可自动", "matrix-v3")
	}
	return ask("pending_reserved", "保留时段，需要批准")
}

// resolveMatrix 是三层策略的唯一裁决点：presence × automation × impact。
// 返回 allow/defer；deny 用 Code=automation_closed 表达（当前统一映射 pending）。
func resolveMatrix(presence core.Policy, automation core.Automation, impact string, fresh bool) approvalDecision {
	allow := func(code, reason, source string) approvalDecision {
		return approvalDecision{Allow: true, Code: code, Reason: reason, Source: source}
	}
	ask := func(code, reason string) approvalDecision {
		return approvalDecision{Allow: false, Code: code, Reason: reason, Source: "matrix"}
	}
	automation = core.NormalizeAutomation(automation)
	if automation == core.AutomationClosed {
		return ask("automation_closed", "该时段禁止自动化自动开始")
	}
	if automation == core.AutomationOpen {
		return allow("approved_automation_open", "该时段自动化全放行", "automation")
	}
	if automation == core.AutomationBackground {
		if impact == "foreground" && !fresh {
			return ask("pending_foreground_approval", "后台允许，但前台仍需批准")
		}
		if impact == "foreground" && fresh {
			return allow("approved_fresh", "前台任务已获 fresh 批准", "approval")
		}
		return allow("approved_background", "该时段允许后台任务", "automation")
	}
	if presence == core.PolicyFree && automation == core.AutomationInherit {
		return allow("approved_available", "非保留时段，可自动使用", "timetable")
	}
	// busy 或显式 light/ask：light 可自动；gpu/io/foreground 需要 fresh。
	if impact == "light" && (automation == core.AutomationInherit || automation == core.AutomationLight) {
		return allow("approved_light", "轻任务在保留时段可自动", "matrix")
	}
	if fresh {
		return allow("approved_fresh", "保留时段内已获批准（60 分钟内）", "approval")
	}
	if automation == core.AutomationAsk {
		return ask("pending_approval", "该时段所有自动化都需要批准")
	}
	if impact == "light" {
		return allow("approved_light", "轻任务在保留时段可自动", "matrix")
	}
	return ask("pending_reserved", "保留时段，需要批准")
}

func scheduleRevision(st *core.State) string {
	if st == nil {
		return "none"
	}
	b, err := json.Marshal(struct {
		Timetable core.Timetable `json:"timetable"`
		Reserved  []core.Window  `json:"reserved"`
	}{st.Timetable, st.Reserved})
	if err != nil {
		return "error"
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:8])
}

func taskInputDigest(t *core.Task) string {
	if t == nil {
		return "none"
	}
	b, err := json.Marshal(struct {
		Title       string         `json:"title"`
		Kind        string         `json:"kind"`
		Resources   map[string]int `json:"resources"`
		Manual      bool           `json:"manual"`
		Preapproved bool           `json:"preapproved"`
		DurationMin int            `json:"durationMin"`
		VramGB      *float64       `json:"vramGB,omitempty"`
		RamGB       *float64       `json:"ramGB,omitempty"`
	}{t.Title, t.Kind, t.Resources, t.Manual, t.Preapproved, t.DurationMin, t.VramGB, t.RamGB})
	if err != nil {
		return "error"
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:8])
}

func decisionScope(t *core.Task) map[string]any {
	scope := map[string]any{"resources": map[string]int{}, "kind": t.Kind, "durationMin": t.DurationMin}
	for k, v := range t.Resources {
		scope["resources"].(map[string]int)[k] = v
	}
	if t.ForegroundIntent != "" {
		scope["foregroundIntent"] = t.ForegroundIntent
	}
	if t.TargetPID > 0 {
		scope["targetPid"] = t.TargetPID
	}
	return scope
}

// applyCreateApprovalRule 按「建任务的批准规则」给任务定状态与原因。
//
// 抽成共用函数的原因：`POST /api/tasks`（建任务）与 `POST /api/tasks/{id}/reset`
// （T63 失败任务重置）必须用**同一份**判定，否则两个入口迟早漂移；规则本身与 v1
// 逐字一致，新建任务的行为/文案不变：
//
//	manual（手动任务）→ approved；签到类 → approved；preapproved → approved；
//	非保留时段（mode=available）→ approved；其余（保留时段）→ pending 等批准。
//
// 注意：这里不碰 ApprovedAt —— 自动批准的 v1 语义就不写它，重置时也不能伪造
// 「刚刚批准过」，否则会绕过保留时段的 60 分钟新鲜度检查。
func applyCreateApprovalRule(st *core.State, t *core.Task, now time.Time) {
	d := decideApproval(st, t, now)
	if d.Allow {
		t.Status = core.TaskApproved
		t.Reason = d.Reason
		return
	}
	t.Status = core.TaskPending
	t.Reason = "保留时段（" + reservedTitle(st, now) + "），需要批准"
}

// reservedTitle 返回当前命中的保留段标题（v1 的 pending 文案会带上它）。
func reservedTitle(st *core.State, now time.Time) string {
	for i := range st.Reserved {
		w := st.Reserved[i]
		if !w.Enabled {
			continue
		}
		b := core.Block{Days: w.Days, Start: w.Start, End: w.End}
		if b.ActiveAt(nil, now) {
			return w.Title
		}
	}
	return "白天/晚上"
}

// signinRetryAfter 返回「签到窗口还要多久结束」，给 acquire 的 retryAfterSec 用。
func signinRetryAfter(w *core.Window, now time.Time) int {
	s, err := core.ParseClock(w.End)
	if err != nil {
		return 60
	}
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Add(time.Duration(s) * time.Minute)
	if end.Before(now) {
		end = end.Add(24 * time.Hour)
	}
	sec := int(end.Sub(now).Seconds())
	if sec < 1 {
		sec = 1
	}
	return sec
}
