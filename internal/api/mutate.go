package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 通用工具 ----------

type apiError struct {
	status int
	body   map[string]any
}

func errBody(code string, detail string) map[string]any {
	b := map[string]any{"error": code}
	if detail != "" {
		b["detail"] = detail
	}
	return b
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_json", "读请求体失败"))
		return false
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, dst); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_json", err.Error()))
			return false
		}
	}
	return true
}

// errSkipSave 表示"这次不写库"（返回 4xx 且没有副作用时）。
var errSkipSave = errors.New("skip save")

func (s *Server) withState(w http.ResponseWriter, fn func(st *core.State) (int, map[string]any)) {
	s.mutate(w, false, fn)
}

// withStatePersist 用于返回 4xx 但仍然写了东西的场景（例如让路标记）。
func (s *Server) withStatePersist(w http.ResponseWriter, fn func(st *core.State) (int, map[string]any)) {
	s.mutate(w, true, fn)
}

func (s *Server) mutate(w http.ResponseWriter, alwaysSave bool, fn func(st *core.State) (int, map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var code int
	var body map[string]any
	if alwaysSave {
		if err := s.Store.UpdateAlways(func(st *core.State) { code, body = fn(st) }); err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
			return
		}
	} else {
		err := s.Store.Update(func(st *core.State) error {
			code, body = fn(st)
			if code >= 400 {
				return errSkipSave
			}
			return nil
		})
		if err != nil && !errors.Is(err, errSkipSave) {
			writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
			return
		}
	}
	writeJSON(w, code, body)
}
func requiresForeground(t *core.Task) bool {
	_, ok := t.Resources["foreground"]
	return ok
}

func isSigninTask(t *core.Task) bool {
	return strings.EqualFold(t.Kind, "signin") || strings.Contains(t.Title, "签到")
}

func findTask(st *core.State, id string) *core.Task {
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return &st.Tasks[i]
		}
	}
	return nil
}

// currentSignin 返回当前生效的签到窗口。
func currentSignin(st *core.State, now time.Time) *core.Window {
	done := doneSet(st)
	for _, off := range []int{0, -1} {
		day := now.AddDate(0, 0, off)
		key := day.Format("2006-01-02")
		for i := range st.SigninWindows {
			w := &st.SigninWindows[i]
			if !w.Enabled {
				continue
			}
			// 按「这一天的实际区间」判断，避免昨天同一条窗口被算成现在生效
			start, end, ok := core.Block{Days: w.Days, Start: w.Start, End: w.End}.SpanOn(day)
			if !ok || now.Before(start) || !now.Before(end) {
				continue
			}
			if windowDaysMatch(w, day) {
				if done[key+"|"+w.ID] {
					continue // 这个窗口今天已经签完，不再拦人
				}
				return w
			}
		}
	}
	return nil
}

// windowDaysMatch 判断窗口的星期是否包含 day。
func windowDaysMatch(w *core.Window, day time.Time) bool {
	d := int(day.Weekday()+6)%7 + 1
	for _, x := range w.Days {
		if x == d {
			return true
		}
	}
	return false
}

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
	if !s.decode(w, r, &req) {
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

	s.withState(w, func(st *core.State) (int, map[string]any) {
		now := s.now()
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
		if t.Priority == "" {
			t.Priority = "P2"
		}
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
		return http.StatusOK, map[string]any{"ok": true, "task": t}
	})
}

func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	body, code := s.ApproveTask(req.ID)
	writeJSON(w, code, body)
}
func (s *Server) handleAcquire(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		TTLMin *int   `json:"ttlMin"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	s.withStatePersist(w, func(st *core.State) (int, map[string]any) {
		t := findTask(st, req.ID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		if t.Status != core.TaskApproved {
			// v1 的原文案就是这个（不带 code 风格），客户端按字符串判断
			return http.StatusConflict, map[string]any{
				"error": "not approved", "status": string(t.Status),
			}
		}
		now := s.now()
		mode := st.Timetable.ModeAt(now)
		signin := isSigninTask(t)

		// 1) 签到窗口：非签到任务不得占前台
		if !signin && requiresForeground(t) {
			if win := currentSignin(st, now); win != nil {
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
		// 3) 槽位 + 让路
		capacity := map[string]int{}
		for k, v := range st.Resources {
			capacity[k] = v.Capacity
		}
		if ok, why := core.Allocate(st.Leases, t.Resources, capacity); !ok {
			blockers := core.Blockers(st.Leases, t.Resources)
			preemptable := len(blockers) > 0
			for _, b := range blockers {
				holder := findTask(st, b.TaskID)
				if holder == nil {
					holder = &core.Task{ID: b.TaskID, Title: b.Title}
				}
				if !core.CanPreempt(t, holder) {
					preemptable = false
				}
			}
			if preemptable {
				for i := range st.Leases {
					for _, b := range blockers {
						if st.Leases[i].ID == b.ID {
							yd := core.YieldRequest{By: t.ID, ByTitle: t.Title, At: core.TimeOf(now)}
							st.Leases[i].YieldRequested = &yd
						}
					}
				}
				if err := s.Store.Save(st); err != nil {
					return http.StatusInternalServerError, errBody("internal_error", err.Error())
				}
				return http.StatusConflict, map[string]any{
					"error":    "yield_requested",
					"detail":   "已在请求让路，等对方到安全点后重试",
					"blockers": blockers,
				}
			}
			if len(blockers) > 0 {
				return http.StatusConflict, errBody("blocked_by_non_yieldable",
					"占用的任务不可让路（签到/游戏/手动）："+why)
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
func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string `json:"id"`
		LeaseID string `json:"leaseId"`
		Result  string `json:"result"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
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
		taskID := st.Leases[idx].TaskID
		// 实测耗时：租约从拿到到释放的真实时长，用于校准登记表里的 durationMin
		started := st.Leases[idx].StartedAt.Std()
		ended := s.now()
		actualMin := ended.Sub(started).Minutes()
		if actualMin < 0 {
			actualMin = 0
		}
		title := st.Leases[idx].Title
		st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
		s.recordDuration(title, taskID, started, ended, actualMin, req.Result)
		if t := findTask(st, taskID); t != nil {
			t.Status = core.TaskDone
			t.LeaseID = ""
			if req.Result != "" {
				t.Reason = req.Result
			}
			// 签到任务报成功 → 立刻解除窗口拦截，剩下的时间还给别人（v1 行为）
			if isSigninTask(t) {
				switch strings.ToLower(req.Result) {
				case "ok", "signed", "success", "done":
					markSigninDone(st, "", true, s.now())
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
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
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
		now := s.now()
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
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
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
		st.Tasks = append(st.Tasks[:idx], st.Tasks[idx+1:]...)
		for i := range st.Leases {
			if st.Leases[i].TaskID == req.ID {
				st.Leases = append(st.Leases[:i], st.Leases[i+1:]...)
				break
			}
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "returnedDebts": []string{}}
	})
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
