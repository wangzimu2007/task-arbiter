package tasks

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
)

// ---------- 请求体 ----------

// resourceArg 同时接受两种 v1 见过的写法：
//
//	["foreground","gpu"]        —— wrap-task.ps1 从登记表直接拿的就是数组
//	{"foreground":1,"gpu":1}    —— A/B 与手工调用用对象
//
// v1 的 Python 两种都吃；v2 之前只吃对象，导致 wrap-task 收到 400 后 fail-open。
type resourceArg map[string]int

func (r *resourceArg) UnmarshalJSON(b []byte) error {
	var arr []string
	if err := json.Unmarshal(b, &arr); err == nil {
		m := make(map[string]int, len(arr))
		for _, k := range arr {
			m[k] = 1
		}
		*r = m
		return nil
	}
	var obj map[string]int
	if err := json.Unmarshal(b, &obj); err == nil {
		*r = obj
		return nil
	}
	return fmt.Errorf("resources 必须是字符串数组或 {资源:数量} 对象")
}

type taskReq struct {
	Title       string      `json:"title"`
	Resources   resourceArg `json:"resources"`
	DurationMin *int        `json:"durationMin"`
	Manual      bool        `json:"manual"`
	Preapproved bool        `json:"preapproved"`
	Kind        string      `json:"kind"`
	Priority    string      `json:"priority"`
	VramGB      *float64    `json:"vramGB"`
	RamGB       *float64    `json:"ramGB"`
	// 内部：允许预置 id（对拍/测试用，不对外暴露）
	ID string `json:"-"`
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	var req taskReq
	if !s.Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填"))
		return
	}
	valid := map[string]bool{"foreground": true, "gpu": true, "cpu": true, "network": true}
	if len(req.Resources) == 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "resources 不能为空"))
		return
	}
	for k, n := range req.Resources {
		if !valid[k] {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "未知资源 "+k))
			return
		}
		if n <= 0 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "资源数量必须大于 0"))
			return
		}
	}
	dur := 30
	if req.DurationMin != nil {
		dur = *req.DurationMin
	}
	if dur <= 0 || dur > 24*60 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "durationMin 必须在 1..1440"))
		return
	}

	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		mode := st.Timetable.ModeAt(now)
		t := core.Task{
			ID:          "task-" + core.NewID(8),
			Title:       req.Title,
			Kind:        req.Kind,
			Priority:    req.Priority,
			Manual:      req.Manual,
			Preapproved: req.Preapproved,
			Resources:   map[string]int(req.Resources),
			DurationMin: dur,
			VramGB:      req.VramGB,
			RamGB:       req.RamGB,
			Status:      core.TaskApproved,
			CreatedAt:   core.TimeOf(now),
		}
		if t.Kind == "" {
			t.Kind = "file"
		}
		// 建任务时**不**伪造优先级：空 priority = 交给机器评分（见 docs/PRIORITY.md）。
		// 调用方显式传了优先级才算人工钉住（Effective 读它判定 source=explicit）。
		// 批准规则（与 v1 一致）：manual / 签到 / 后台预批准 / 空闲时段 → approved；否则 pending
		// 与 v1 代码一致：preapproved 一律批准（保留时段的拦截发生在 acquire）
		switch {
		case t.Manual:
			t.Reason = "手动任务：直接放行"
		case isSigninTask(&t):
			t.Reason = "签到类：不拦截"
		case t.Preapproved:
			t.Reason = "预批准"
		case mode == core.ModeAvailable:
			t.Reason = "非保留时段，可自动使用"
		default:
			t.Status = core.TaskPending
			t.Reason = "保留时段（" + reservedTitle(st, now) + "），需要批准"
		}
		st.Tasks = append(st.Tasks, t)
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		// 响应里的 task 带读时计算字段（优先级分/明细/生效档位/来源）；t 是本地副本，
		// enrich 结果不会随 Save 落库（计算字段不持久化）。
		ctx := apibase.PriorityContext(st, now)
		return http.StatusOK, map[string]any{"ok": true, "task": priority.Enrich(t, ctx)}
	})
}

func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	// 实现与 Wails 桌面壳共用（api.Server.ApproveTask 只做转发），避免两套逻辑漂移。
	// actor 用来区分「用户点批准」与「本机 AI 代理调接口」——审计日志要能看出来。
	body, code := ApproveTaskAs(s.Server, req.ID, ActorOfRequest(r))
	writeJSON(w, code, body)
}
func (s *Server) handleAcquire(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		TTLMin *int   `json:"ttlMin"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithStatePersist(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		// T21：先把抢占状态机推进一步 —— 让路宽限期已过 → 持有者转「需人工处理」；
		// preempted 冷却到期 → 自动重排队。定时器每分钟也推一次，这里顺手推是为了
		// 让本次 acquire 看到最新状态（测试里也不必等定时器）。事件属于旁路记录。
		sweepEvents, _ := preempt.Sweep(st, now)
		s.recordPreemptEvents(sweepEvents, "arbiter")

		t := FindTask(st, req.ID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		// 让路中断（preempted）不是「待批准」：error 仍用 v1 的 "not approved"
		// （客户端把它当确定性拒绝，不会 fail-open 乱跑），只**追加**状态与恢复时间，
		// 让调用方/界面能解释「为什么现在不能跑、多久后会自动回来、要不要人工恢复」。
		if t.Status == core.TaskPreempted {
			detail := "任务处于让路中断（preempted），冷却到期后会自动重新排队"
			if t.NeedsManual {
				detail = "任务让路中断后需人工恢复：POST /api/tasks/resume"
			}
			return http.StatusConflict, map[string]any{
				"error":          "not approved",
				"status":         string(core.TaskPreempted),
				"detail":         detail,
				"retryAfterSec":  preempt.RequeueRemaining(t, now),
				"manualRequired": t.NeedsManual,
				"preemptedAt":    t.PreemptedAt,
				"preemptReason":  t.PreemptReason,
			}
		}
		if t.Status != core.TaskApproved {
			// v1 的原文案就是这个（不带 code 风格），客户端按字符串判断
			return http.StatusConflict, map[string]any{
				"error": "not approved", "status": string(t.Status),
			}
		}
		mode := st.Timetable.ModeAt(now)
		signin := isSigninTask(t)

		// 1) 签到窗口：非签到任务不得占前台
		if !signin && requiresForeground(t) {
			if win := apibase.CurrentSignin(st, now); win != nil {
				return http.StatusConflict, map[string]any{
					"error": "signin_window", "detail": "签到窗口：前台留给签到",
					"retryAfterSec": signinRetryAfter(win, now), "window": win,
				}
			}
		}
		// 2) 保留时段（与 v1 的 acquire 完全一致）：
		//    manual / 签到 放行；
		//    否则需要「60 分钟内被批准过」或「preapproved 且后台任务」。
		if mode != core.ModeAvailable && !signin && !t.Manual {
			background := !requiresForeground(t)
			fresh := false
			if t.ApprovedAt != nil && now.Sub(t.ApprovedAt.Std()) <= time.Hour {
				fresh = true
			}
			if !fresh && !(t.Preapproved && background) {
				return http.StatusConflict, errBody("reserved_now",
					"已进入保留时段，需要批准（前台任务必须刚刚批准过）")
			}
		}
		// 3) 槽位 + 让路（T21：用 T20 的生效档位 + 机器分判定谁能要求谁让路，
		//    不再只看显式 priority 字段；P-1 / 签到 / 游戏 / 手动 / 需人工 永不让）。
		capacity := map[string]int{}
		for k, v := range st.Resources {
			capacity[k] = v.Capacity
		}
		if ok, why := core.Allocate(st.Leases, t.Resources, capacity); !ok {
			blockers := core.Blockers(st.Leases, t.Resources)
			prioCtx := apibase.PriorityContext(st, now)
			cfg := preempt.DefaultConfig()
			holders := make([]map[string]any, 0, len(blockers))
			preemptable := len(blockers) > 0
			blockedByManual := false
			for _, b := range blockers {
				holder := FindTask(st, b.TaskID)
				if holder == nil {
					// 孤儿租约（任务记录已不在）：沿用 T20 之前的 P2 口径，避免改变历史行为。
					holder = &core.Task{ID: b.TaskID, Title: b.Title, Priority: "P2"}
				}
				l := preempt.FindLease(st, b.ID, "")
				needsManual := holder.NeedsManual ||
					(l != nil && l.YieldRequested != nil && l.YieldRequested.TimedOut)
				yieldable := priority.CanPreempt(*t, *holder, prioCtx)
				enriched := priority.Enrich(*holder, prioCtx)
				holders = append(holders, map[string]any{
					"taskId":       holder.ID,
					"title":        holder.Title,
					"yieldable":    yieldable && !needsManual,
					"needsManual":  needsManual,
					"priorityTier": enriched.PriorityTier,
				})
				if needsManual || !yieldable {
					preemptable = false
				}
				if needsManual {
					blockedByManual = true
				}
			}
			if preemptable {
				// 让路请求带宽限期（RequestYield 幂等：已有请求不刷新截止时间，防无限宽限）。
				var requestEvents []preempt.Event
				for i := range st.Leases {
					if !isBlockingLease(blockers, st.Leases[i].ID) {
						continue
					}
					if preempt.RequestYield(&st.Leases[i], *t, now, cfg) {
						l := st.Leases[i]
						requestEvents = append(requestEvents, preempt.Event{
							Kind: preempt.KindYieldRequested,
							Detail: map[string]any{
								"taskId": l.TaskID, "title": l.Title,
								"by": t.ID, "byTitle": t.Title,
								"graceSec": int(cfg.YieldGrace / time.Second),
								"deadline": l.YieldRequested.Deadline.Format(),
							},
						})
					}
				}
				if err := s.Store.Save(st); err != nil {
					return http.StatusInternalServerError, errBody("internal_error", err.Error())
				}
				s.recordPreemptEvents(requestEvents, ActorOfRequest(r))
				retry := int(cfg.YieldGrace / time.Second)
				for i := range st.Leases {
					if !isBlockingLease(blockers, st.Leases[i].ID) {
						continue
					}
					if r := preempt.YieldRemaining(&st.Leases[i], now); r > 0 && r < retry {
						retry = r
					}
				}
				if retry < 5 {
					retry = 5
				}
				return http.StatusConflict, map[string]any{
					"error":         "yield_requested",
					"detail":        "已在请求让路（宽限期内到安全点释放后重试）",
					"retryAfterSec": retry,
					"graceSec":      int(cfg.YieldGrace / time.Second),
					"holders":       holders,
					"blockers":      blockers,
				}
			}
			if len(blockers) > 0 {
				detail := "占用的任务不可让路（签到/游戏/手动/P-1）：" + why
				if blockedByManual {
					detail = "持有者让路超时/需人工处理（阶段 1 不杀进程）：" + why
				}
				body := errBody("blocked_by_non_yieldable", detail)
				body["holders"] = holders
				return http.StatusConflict, body
			}
			return http.StatusConflict, errBody("resource_busy", why)
		}
		// 4) 资源准入（探针 + 账本）
		probe := core.ProbeResult{}
		if s.Probes != nil {
			probe = s.Probes.Snapshot()
		}
		if ok, why := core.Admit(st, t, probe, s.Policy); !ok {
			return http.StatusConflict, errBody("resource_busy", why)
		}
		// 5) 发租约
		ttl := t.DurationMin
		if req.TTLMin != nil && *req.TTLMin > 0 {
			ttl = *req.TTLMin
		}
		if ttl > 240 {
			ttl = 240
		}
		lease := core.Lease{
			ID:        "lease-" + core.NewID(8),
			TaskID:    t.ID,
			Title:     t.Title,
			Resources: t.Resources,
			StartedAt: core.TimeOf(now),
			ExpiresAt: core.TimeOf(now.Add(time.Duration(ttl) * time.Minute)),
		}
		st.Leases = append(st.Leases, lease)
		t.Status = core.TaskRunning
		t.LeaseID = lease.ID
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "lease": lease, "task": t}
	})
}

// isBlockingLease 判断租约 id 是否在冲突列表里（让路请求只发给真正挡路的租约）。
func isBlockingLease(blockers []core.Lease, leaseID string) bool {
	for _, b := range blockers {
		if b.ID == leaseID {
			return true
		}
	}
	return false
}

// isYieldResult 判断 release 的 result 是否是「到安全点主动让路」。
//
// v1 的 wrap-task.ps1 收到让路请求后按 result="yielded" 释放（退出码 4），
// 是阶段 1 唯一的内置让路信号；"preempted" 是给集成方更直白的等价别名。
func isYieldResult(result string) bool {
	r := strings.ToLower(strings.TrimSpace(result))
	return r == "yielded" || r == "preempted"
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string `json:"id"`
		LeaseID string `json:"leaseId"`
		Result  string `json:"result"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		idx := -1
		for i := range st.Leases {
			if (req.ID != "" && st.Leases[i].TaskID == req.ID) || (req.LeaseID != "" && st.Leases[i].ID == req.LeaseID) {
				idx = i
				break
			}
		}
		if idx < 0 {
			// v1 的 release 是幂等的：没有匹配的租约也返回 ok
			return http.StatusOK, map[string]any{"ok": true, "released": nil}
		}
		lease := st.Leases[idx]
		taskID := lease.TaskID
		// 实测耗时：租约从拿到到释放的真实时长，用于校准登记表里的 durationMin
		started := lease.StartedAt.Std()
		title := lease.Title

		// T21：让路 → 进入 preempted（暂停/中断快照），而不是 done。
		// 不记录实测耗时：被中断的一轮不是完整运行，拿去校准 durationMin 会失真。
		// 若租约上是一次已失效的请求（请求方被删/完成），降级为普通完成，避免多排一轮。
		if isYieldResult(req.Result) && !preempt.YieldRequestIsStale(st, &lease) {
			t := FindTask(st, taskID)
			if t != nil {
				snap, events := preempt.EnterPreempted(st, t, &lease, now, preempt.DefaultConfig())
				st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
				if err := s.Store.Save(st); err != nil {
					return http.StatusInternalServerError, errBody("internal_error", err.Error())
				}
				s.recordPreemptEvents(events, ActorOfRequest(r))
				body := map[string]any{
					"ok": true, "released": taskID, "result": req.Result,
					"preempted": true, "task": t,
				}
				if snap != nil {
					body["interrupt"] = snap
					body["requeueAt"] = snap.RequeueAt
				}
				return http.StatusOK, body
			}
			// 任务记录已不在：退回「只释放租约」，不造快照。
			st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
			return http.StatusOK, map[string]any{"ok": true, "released": taskID}
		}

		ended := now
		actualMin := ended.Sub(started).Minutes()
		if actualMin < 0 {
			actualMin = 0
		}
		st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
		s.RecordDuration(title, taskID, started, ended, actualMin, req.Result)
		if t := FindTask(st, taskID); t != nil {
			t.Status = core.TaskDone
			t.LeaseID = ""
			// 正常完成/失败释放后，旧的人工标记不应继续污染状态。
			t.NeedsManual = false
			t.ManualReason = ""
			if req.Result != "" {
				t.Reason = req.Result
			}
			// 签到任务报成功 → 立刻解除窗口拦截，剩下的时间还给别人（v1 行为）
			if isSigninTask(t) {
				switch strings.ToLower(req.Result) {
				case "ok", "signed", "success", "done":
					apibase.MarkSigninDone(st, "", true, s.CurTime())
				}
			}
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "released": taskID, "result": req.Result, "actualDurationMin": math.Round(actualMin*10) / 10}
	})
}

func (s *Server) handleRenew(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		TTLMin *int   `json:"ttlMin"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		l := core.HolderLease(st.Leases, req.ID)
		if l == nil {
			return http.StatusNotFound, errBody("lease_not_found", "任务没有租约")
		}
		ttl := 30
		if req.TTLMin != nil {
			if *req.TTLMin < 1 || *req.TTLMin > 240 {
				return http.StatusBadRequest, errBody("invalid_param", "ttlMin 必须在 1..240")
			}
			ttl = *req.TTLMin
		}
		now := s.CurTime()
		if err := core.Renew(l, time.Duration(ttl)*time.Minute, now); err != nil {
			return http.StatusConflict, errBody("lease_expired", "租约已过期，请重新申请")
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "lease": l}
	})
}

func (s *Server) handleTaskDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		idx := -1
		for i := range st.Tasks {
			if st.Tasks[i].ID == req.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		// 删除前留一份副本：任务从 state 里拿掉后，审计事件还要记标题/原状态。
		cp := st.Tasks[idx]
		deleted := &cp
		st.Tasks = append(st.Tasks[:idx], st.Tasks[idx+1:]...)
		for i := range st.Leases {
			if st.Leases[i].TaskID == req.ID {
				st.Leases = append(st.Leases[:i], st.Leases[i+1:]...)
				break
			}
		}
		// 不在这里硬清别人租约上的 yieldRequested：保留请求标记，让 release/sweep
		// 通过 YieldRequestIsStale 判定“请求方已删”，避免把主动 yielded 误降级。
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		// 审计事件旁路写：失败只记日志，删除结果照旧成功。
		RecordTaskDeleted(s.Server, ActorOfRequest(r), deleted)
		return http.StatusOK, map[string]any{"ok": true, "returnedDebts": []string{}}
	})
}

// ---------- 让路查询 / 主动让路 / preempted 恢复（T21） ----------

// handleYield 同时服务两种让路调用：
//
//	GET  /api/yield?taskId=…   持有者轮询「有没有人在请我让路」（v1 语义，响应只增字段）
//	POST /api/yield {"taskId":…} 持有者上报「我已到安全点」→ 释放租约、进入 preempted
//
// POST 变体是为“能暂停的客户端”准备的：不需要等进程结束，到安全点即可让路；
// v1 的 wrap-task.ps1 走的是 release result=yielded 那条路，两者最终进同一个状态机。
func (s *Server) handleYield(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleYieldStatus(w, r)
	case http.MethodPost:
		s.handleYieldAck(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET / POST"))
	}
}

func (s *Server) handleYieldStatus(w http.ResponseWriter, r *http.Request) {
	taskID := r.URL.Query().Get("taskId")
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	l := core.HolderLease(st.Leases, taskID)
	if l == nil || l.YieldRequested == nil {
		writeJSON(w, http.StatusOK, map[string]any{"yield": false})
		return
	}
	body := map[string]any{
		"yield":         true,
		"request":       l.YieldRequested,
		"timedOut":      l.YieldRequested.TimedOut,
		"retryAfterSec": preempt.YieldRemaining(l, s.CurTime()),
	}
	if l.YieldRequested.Deadline != nil {
		body["deadline"] = l.YieldRequested.Deadline
	}
	writeJSON(w, http.StatusOK, body)
}

// handleYieldAck 处理持有者的「已到安全点」上报：释放租约并进入 preempted。
//
// 只有存在待处理让路请求时才允许（没有请求时让路没有意义，也避免调用方误把
// 正常释放变成 preempted）。租约不存在 → 404 lease_not_found。
func (s *Server) handleYieldAck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID string `json:"taskId"`
		ID     string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = strings.TrimSpace(req.ID)
	}
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "taskId 必填"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		l := core.HolderLease(st.Leases, taskID)
		if l == nil {
			return http.StatusNotFound, errBody("lease_not_found", "任务没有租约（可能已结束）")
		}
		if l.YieldRequested == nil {
			return http.StatusConflict, errBody("no_yield_request", "没有待处理的让路请求，无需主动让路")
		}
		t := FindTask(st, taskID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		snap, events := preempt.EnterPreempted(st, t, l, now, preempt.DefaultConfig())
		for i := range st.Leases {
			if st.Leases[i].ID == l.ID {
				st.Leases = append(st.Leases[:i], st.Leases[i+1:]...)
				break
			}
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordPreemptEvents(events, ActorOfRequest(r))
		body := map[string]any{"ok": true, "preempted": true, "task": t}
		if snap != nil {
			body["interrupt"] = snap
			body["requeueAt"] = snap.RequeueAt
		}
		return http.StatusOK, body
	})
}

// handleTaskResume 人工恢复一个 preempted 任务：立即回到 approved（可再次 acquire），
// 并清掉连续让路计数与「需人工处理」标记。
//
// 语义：POST /api/tasks/resume {"id":"task-xxx"}；只有 preempted 能恢复（其它状态 400）。
func (s *Server) handleTaskResume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		if req.ID == "" {
			return http.StatusBadRequest, errBody("invalid_param", "id 不能为空")
		}
		t := FindTask(st, req.ID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		if t.Status != core.TaskPreempted && !t.NeedsManual {
			return http.StatusBadRequest, errBody("invalid_param",
				"只有 preempted 或 needsManual 任务可以恢复，当前状态 "+string(t.Status))
		}
		resumed, events, ok := preempt.Resume(st, req.ID, now)
		if !ok || resumed == nil {
			return http.StatusConflict, errBody("bad_state", "恢复失败：任务状态已变化")
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordPreemptEvents(events, ActorOfRequest(r))
		return http.StatusOK, map[string]any{"ok": true, "task": resumed, "interrupt": resumed.Interrupt}
	})
}
