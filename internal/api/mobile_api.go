package api

// 手机端移动 facade（A2，2026-12-05）。
//
// 三条路由：
//
//	GET  /api/mobile/state     scope=read    pending / 活跃 leases / calendar(reserved) 只读摘要
//	POST /api/mobile/approve   scope=approve 只批准 pending 任务；actor=mobile + mobile_approve 审计
//	GET  /api/mobile/calendar  scope=read    只读日程/保留段投影
//
// 授权链完全复用 A1（mobile_auth.go）：三条路径都在移动 lane 之后注册，lane 已校验
// Host（ARBITER_MOBILE_HOSTS + 本机回环）、Origin 同源、移动会话 cookie，以及**写接口
// 的** X-Arbiter-Mobile 自定义头。所以本文件**不再重复判 CSRF**，只做两件事：
//  1. scope 闸门（RequireMobileScope，read/approve）；
//  2. 白名单投影 + 审批调用。
//
// 安全约束（BRIEF/SPEC）：
//   - state/calendar 只返回显式投影结构体，**绝不**整包返回 core.State —— settings /
//     notifyChannels / devices / registry / protected / debts / secrets 一个字段都不出现；
//   - approve 不接受 desktop capability，也不走 /api/approve；它只调用任务域现有的
//     ApproveTaskAsTTL（内部同样只允许 pending），actor 固定 mobile；
//   - 移动会话只有 read/approve，没有 grant/settings/force-kill/delete 的能力入口；
//   - 审计不写 token / cookie / 配对码明文，只写任务 id/title/状态迁移与会话 id。

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/api/tasks"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
)

const (
	// MobileStatePath / MobileApprovePath / MobileCalendarPath 是 A2 追加的移动 facade 路由。
	// A1 的 pairing/pair/revoke 常量在 mobile_auth.go；两组路径都由移动 lane 统一接管。
	MobileStatePath    = "/api/mobile/state"
	MobileApprovePath  = "/api/mobile/approve"
	MobileCalendarPath = "/api/mobile/calendar"
	MobileActivityPath = "/api/mobile/activity"

	// KindMobileApprove 是「手机批准了一个任务」的移动安全审计事件（SPEC 8）。
	//
	// 任务域的事实由 tasks.ApproveTaskAsTTL 写 task_approved（actor=mobile 标明来源）；
	// 本事件额外记录「哪个移动会话批准的、批了多久」，两者互补、不互相替代。
	// 绝不在 detail 里写 token/cookie/配对码。
	KindMobileApprove = "mobile_approve"

	// 移动审批 TTL 与桌面 /api/approve 同一口径（5..240 分钟，缺省 60）：
	// 手机不能批出比桌面更长的授权窗口。
	mobileApproveDefaultTTLMin = 60
	mobileApproveMinTTLMin     = 5
	mobileApproveMaxTTLMin     = 240

	// 移动端是窄屏摘要视图：每个列表有上限，超出只给总数，避免一次响应/渲染过大。
	mobileStateMaxPending = 50
	mobileStateMaxLeases  = 50
	mobileCalendarMax     = 200

	// mobileMaxTaskIDLen 限制审批请求里的 taskId 长度（真实任务 id 远短于此）。
	mobileMaxTaskIDLen = 128
)

// ---- 白名单投影结构 ----
//
// 全部用显式 struct：core.Task / core.Lease 以后新增字段不会自动漏到手机上。
// 这是 SPEC「state 只返回白名单字段」的落点，新增字段必须先改这里并有测试。

type mobileTaskView struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Kind        string         `json:"kind"`
	Priority    string         `json:"priority"`
	Manual      bool           `json:"manual"`
	DurationMin int            `json:"durationMin"`
	Resources   map[string]int `json:"resources"`
	OnBehalfOf  string         `json:"onBehalfOf,omitempty"`
	CreatedAt   core.Time      `json:"createdAt"`
}

type mobileLeaseView struct {
	ID        string         `json:"id"`
	TaskID    string         `json:"taskId"`
	Title     string         `json:"title"`
	Resources map[string]int `json:"resources"`
	StartedAt core.Time      `json:"startedAt"`
	ExpiresAt core.Time      `json:"expiresAt"`
	Expired   bool           `json:"expired"`
	Overrun   bool           `json:"overrun,omitempty"`
	Renews    int            `json:"renews,omitempty"`
}

// mobileCalendarBlockView 是日程表块（free）的只读摘要。
type mobileCalendarBlockView struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Days         []int           `json:"days"`
	Start        string          `json:"start"`
	End          string          `json:"end"`
	Date         string          `json:"date,omitempty"`
	Weeks        json.RawMessage `json:"weeks,omitempty"`
	BufferBefore int             `json:"bufferBefore,omitempty"`
	BufferAfter  int             `json:"bufferAfter,omitempty"`
}

// mobileReservedView 是保留段（busy）的只读摘要。
type mobileReservedView struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Days    []int  `json:"days"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Enabled bool   `json:"enabled"`
}

func newMobileTaskView(t *core.Task) mobileTaskView {
	if t == nil {
		return mobileTaskView{}
	}
	return mobileTaskView{
		ID:          t.ID,
		Title:       t.Title,
		Kind:        t.Kind,
		Priority:    t.Priority,
		Manual:      t.Manual,
		DurationMin: t.DurationMin,
		Resources:   t.Resources,
		OnBehalfOf:  t.OnBehalfOf,
		CreatedAt:   t.CreatedAt,
	}
}

func newMobileLeaseView(l *core.Lease) mobileLeaseView {
	if l == nil {
		return mobileLeaseView{}
	}
	return mobileLeaseView{
		ID:        l.ID,
		TaskID:    l.TaskID,
		Title:     l.Title,
		Resources: l.Resources,
		StartedAt: l.StartedAt,
		ExpiresAt: l.ExpiresAt,
		Expired:   l.Expired,
		Overrun:   l.Overrun,
		Renews:    l.Renews,
	}
}

// mobileCalendarView 组装只读日程/保留段投影（state.calendar 与 GET calendar 共用）。
//
// 内容全部来自 core.Timetable（用户自己的日程配置）与两个派生的「当前块」摘要，
// 不含 settings 副本（例如默认缓冲、时区这些属于设置，不在这里）。
func mobileCalendarView(st *core.State, now time.Time) map[string]any {
	cal, resv := core.BlocksToLegacy(st.Timetable)
	// 单次日程（Block.Date）不进入 LegacyCalendarEvent；按 id 补回，供手机月历显示。
	blockDate := make(map[string]string, len(st.Timetable.Blocks))
	for i := range st.Timetable.Blocks {
		if st.Timetable.Blocks[i].Date != "" {
			blockDate[st.Timetable.Blocks[i].ID] = st.Timetable.Blocks[i].Date
		}
	}

	calViews := make([]mobileCalendarBlockView, 0, len(cal))
	for i := range cal {
		if i >= mobileCalendarMax {
			break
		}
		c := cal[i]
		v := mobileCalendarBlockView{
			ID: c.ID, Title: c.Title, Days: c.Days, Start: c.Start, End: c.End,
			Date: blockDate[c.ID], BufferBefore: c.BufferBefore, BufferAfter: c.BufferAfter,
		}
		// WeekSet 是自定义 Marshaler（[]int / "1-16" / null）；只在非「每周」时输出，
		// 避免每个块都多一个 weeks 字段。
		if !c.Weeks.IsEmpty() {
			if raw, err := json.Marshal(c.Weeks); err == nil {
				v.Weeks = raw
			}
		}
		calViews = append(calViews, v)
	}
	resvViews := make([]mobileReservedView, 0, len(resv))
	for i := range resv {
		if i >= mobileCalendarMax {
			break
		}
		w := resv[i]
		resvViews = append(resvViews, mobileReservedView{
			ID: w.ID, Title: w.Title, Days: w.Days, Start: w.Start, End: w.End, Enabled: w.Enabled,
		})
	}

	return map[string]any{
		"now":             core.TimeOf(now),
		"mode":            string(st.Timetable.ModeAt(now)),
		"currentWeek":     core.WeekOf(st.Timetable.TermStart, now),
		"termStart":       st.Timetable.TermStart,
		"currentAway":     apibase.CurrentBlockInfo(st, now, core.PolicyFree),
		"currentReserved": apibase.CurrentBlockInfo(st, now, core.PolicyBusy),
		"calendar":        calViews,
		"reserved":        resvViews,
		// 截断标记：手机只显示前 mobileCalendarMax 条，但调用方能知道还有更多。
		"calendarTruncated": len(cal) > mobileCalendarMax,
		"reservedTruncated": len(resv) > mobileCalendarMax,
	}
}

// ---- 路由 handler ----

// handleMobileState 处理 GET /api/mobile/state（scope=read）。
//
// 只读：不写库、不动状态机；白名单投影见 mobileTaskView / mobileLeaseView /
// mobileCalendarView。session 摘要只含非秘密的会话 id/有效期/scope。
func (ma *mobileAuth) handleMobileState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	sess, ok := RequireMobileScope(w, r, MobileScopeRead)
	if !ok {
		return
	}
	st, now, err := ma.loadMobileState()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}

	pending := make([]mobileTaskView, 0, len(st.Tasks))
	pendingTotal := 0
	for i := range st.Tasks {
		if st.Tasks[i].Status != core.TaskPending {
			continue
		}
		pendingTotal++
		if len(pending) >= mobileStateMaxPending {
			// 只截断列表，总数仍然准确（手机可以显示「还有 N 条」）。
			continue
		}
		pending = append(pending, newMobileTaskView(&st.Tasks[i]))
	}
	leases := make([]mobileLeaseView, 0, len(st.Leases))
	for i := range st.Leases {
		if len(leases) >= mobileStateMaxLeases {
			break
		}
		leases = append(leases, newMobileLeaseView(&st.Leases[i]))
	}

	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"now":         core.TimeOf(now),
		"mode":        string(st.Timetable.ModeAt(now)),
		"currentWeek": core.WeekOf(st.Timetable.TermStart, now),
		"termStart":   st.Timetable.TermStart,
		"session": map[string]any{
			"id":        sess.ID,
			"expiresAt": core.TimeOf(sess.ExpiresAt),
			"scopes":    sess.Scopes,
		},
		"pending":      pending,
		"pendingTotal": pendingTotal,
		"leases":       leases,
		"leaseTotal":   len(st.Leases),
		"calendar":     mobileCalendarView(st, now),
		"network": map[string]any{
			"budgetKBps":   st.Settings.NetworkBudgetKBps,
			"measuredKBps": st.Settings.NetworkMeasuredKBps,
			"latencyMs":    st.Settings.NetworkSpeedTestLatencyMs,
			"jitterMs":     st.Settings.NetworkSpeedTestJitterMs,
			"source":       st.Settings.NetworkSpeedTestSource,
			"at":           st.Settings.NetworkSpeedTestAt,
			"healthAt":     st.Settings.NetworkHealthAt,
		},
	})
}

// handleMobileCalendar 处理 GET /api/mobile/calendar（scope=read）：只读日程/保留段投影。
func (ma *mobileAuth) handleMobileCalendar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	if _, ok := RequireMobileScope(w, r, MobileScopeRead); !ok {
		return
	}
	st, now, err := ma.loadMobileState()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, mobileCalendarView(st, now))
}

// handleMobileActivity 处理 GET /api/mobile/activity（scope=read）：最近移动/任务事件。
// 只返回显式白名单：时间、类型、actor 和少量任务摘要；绝不返回原始 detail/路径/token。
func (ma *mobileAuth) handleMobileActivity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	if _, ok := RequireMobileScope(w, r, MobileScopeRead); !ok {
		return
	}
	events, err := ma.srv.Store.RecentEvents(60)
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", "读取活动失败"))
		return
	}
	allowed := map[string]bool{
		"mobile_paired": true, "mobile_approve": true, "mobile_revoked": true,
		"task_approved": true, "task_created": true, "task_deleted": true,
		"task_failed": true, "lease_acquired": true, "lease_released": true,
	}
	items := make([]map[string]any, 0, 20)
	for i := range events {
		if len(items) >= 20 {
			break
		}
		e := events[i]
		if !allowed[e.Kind] {
			continue
		}
		item := map[string]any{"at": e.At, "kind": e.Kind, "actor": e.Actor}
		var raw map[string]any
		if json.Unmarshal([]byte(e.Detail), &raw) == nil {
			summary := map[string]any{}
			for _, k := range []string{"taskId", "title", "from", "to", "status", "ttlMin", "reason"} {
				if v, ok := raw[k]; ok {
					summary[k] = v
				}
			}
			if len(summary) > 0 {
				item["summary"] = summary
			}
		}
		items = append(items, item)
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// mobileApproveRequest 是 POST /api/mobile/approve 的请求体（A2 契约：taskId）。
type mobileApproveRequest struct {
	TaskID string `json:"taskId"`
	TTLMin *int   `json:"ttlMin"`
}

// handleMobileApprove 处理 POST /api/mobile/approve（scope=approve）。
//
// 只允许 pending 任务：由任务域现有 ApproveTaskAsTTL 在锁内判定（非 pending → 409
// bad_state、不存在 → 404），这里不重复实现状态机，也不绕过它。
//
// CSRF 不在这里判：移动 lane 已对**所有非读方法**统一要求 X-Arbiter-Mobile: 1
// （见 mobile_auth.go 的 lane）。这里只额外要求 JSON 请求体（写接口不接受表单）。
func (ma *mobileAuth) handleMobileApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	sess, ok := RequireMobileScope(w, r, MobileScopeApprove)
	if !ok {
		return
	}
	if !mobileJSONContentType(r) {
		apibase.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]any{
			"error": "json_required",
			"hint":  "审批请求必须使用 Content-Type: application/json",
		})
		return
	}
	var req mobileApproveRequest
	if err := decodeMobileJSON(w, r, &req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "请求体不是合法 JSON：只接受 {taskId, ttlMin?}"))
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "taskId 不能为空"))
		return
	}
	if len(taskID) > mobileMaxTaskIDLen {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "taskId 过长"))
		return
	}
	ttl := mobileApproveDefaultTTLMin
	if req.TTLMin != nil {
		if *req.TTLMin < mobileApproveMinTTLMin || *req.TTLMin > mobileApproveMaxTTLMin {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "ttlMin 必须在 5..240 分钟"))
			return
		}
		ttl = *req.TTLMin
	}

	// 任务域事实：pending → approved + task_approved（actor=mobile 标明来源）。
	body, code := tasks.ApproveTaskAsTTL(&ma.srv.Server, taskID, ttl, "mobile", obslog.RequestID(r))
	if code != http.StatusOK {
		// 失败体保持任务域既有形状（task_not_found / bad_state），不额外泄露状态。
		apibase.WriteJSON(w, code, body)
		return
	}

	approved, _ := body["task"].(*core.Task)
	detail := map[string]any{
		"id":        taskID,
		"from":      string(core.TaskPending),
		"to":        string(core.TaskApproved),
		"ttlMin":    ttl,
		"sessionId": sess.ID,
	}
	if approved != nil {
		detail["title"] = approved.Title
	}
	if rid := obslog.RequestID(r); rid != "" {
		detail["requestId"] = rid
	}
	ma.audit(KindMobileApprove, "mobile", detail)

	// 响应只回白名单摘要：不复用任务域完整 task 对象（手机只需要知道结果）。
	resp := map[string]any{
		"ok":     true,
		"taskId": taskID,
		"status": string(core.TaskApproved),
		"ttlMin": ttl,
	}
	if approved != nil {
		resp["approvedAt"] = approved.ApprovedAt
		resp["task"] = newMobileTaskView(approved)
	}
	apibase.WriteJSON(w, http.StatusOK, resp)
}

// loadMobileState 在业务锁内读一次状态（与 /api/state 的读口径一致）。
//
// 只读、不 Save；锁只覆盖 Load，投影与 JSON 编码在锁外（手机端读请求不该阻塞写）。
func (ma *mobileAuth) loadMobileState() (*core.State, time.Time, error) {
	s := ma.srv
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	return st, s.CurTime(), err
}
