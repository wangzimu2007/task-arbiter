package api

// T22 加固第一轮：HTTP 层的闸门测试（capability、开关+密码、P-1 防自助、
// reportToken、holderPid、重复失败语义）。
//
// 业务语义（强杀成功/CAS/保护名单…）由 forcekill_test.go 覆盖；这里只钉「谁能调用、
// 缺什么条件会得到哪个错误码」。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// postWithHeaders 发 POST 并附加 headers（覆盖 Content-Type 之外的请求头）。
func postWithHeaders(t *testing.T, s *Server, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	return postAs(t, s, path, body, headers)
}

// desktopHeaders 返回「本机桌面端 + 正确 capability」的请求头。
func desktopHeaders(s *Server) map[string]string {
	return map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	}
}

// guardStatus 读 GET /api/preempt/guard。
func guardStatus(t *testing.T, s *Server) (int, map[string]any) {
	t.Helper()
	return getWithHeaders(t, s, "/api/preempt/guard", desktopHeaders(s))
}

// withAuth 复制一份 body 并加上 authToken（不修改调用方 map）。
func withAuth(body map[string]any, token string) map[string]any {
	out := make(map[string]any, len(body)+1)
	for k, v := range body {
		out[k] = v
	}
	out["authToken"] = token
	return out
}

// leaseIDOf 从 /api/state 里取某任务当前租约 id。
func leaseIDOf(t *testing.T, s *Server, taskID string) string {
	t.Helper()
	_, st := get(t, s, "/api/state")
	for _, raw := range st["leases"].([]any) {
		m := raw.(map[string]any)
		if m["taskId"] == taskID {
			return m["id"].(string)
		}
	}
	t.Fatalf("找不到任务 %s 的租约", taskID)
	return ""
}

// TestGuardStatusRequiresCapability：guard 状态/管理端点只认桌面 capability，
// 只带 X-Arbiter-Client: desktop 不再够用（review 实测的伪造头攻击链）。
func TestGuardStatusRequiresCapability(t *testing.T) {
	s, _, _ := newForceKillServer(t)
	// 没有 capability → 403 desktop_capability_required
	code, body := getWithHeaders(t, s, "/api/preempt/guard", map[string]string{
		apibase.HeaderClient: apibase.ClientDesktop,
	})
	if code != http.StatusForbidden || body["error"] != "desktop_capability_required" {
		t.Fatalf("伪造桌面头（无 capability）应 403：%d %v", code, body)
	}
	if code, _ := getWithHeaders(t, s, "/api/preempt/guard", nil); code != http.StatusForbidden {
		t.Fatalf("普通本机请求读 guard 状态也应 403，got %d", code)
	}
	// 正确 capability → 初始状态：未启用、未配置、未锁定。
	code, body = guardStatus(t, s)
	if code != http.StatusOK || body["enabled"] != false || body["configured"] != false ||
		body["lockedSeconds"].(float64) != 0 {
		t.Fatalf("初始 guard 状态不对：%d %v", code, body)
	}
}

// TestGuardEnableDisablePasswordFlow：首次启用=设置密码；之后启用/禁用/改密码都要密码；
// 改密码会撤销已签发令牌；审计事件齐全且不含密码。
func TestGuardEnableDisablePasswordFlow(t *testing.T) {
	s, _, _ := newForceKillServer(t)
	const password = "correct horse battery"
	const newPassword = "another strong password"

	// 弱密码 → 400 weak_password，且开关不会打开。
	if code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": "short"}); code != 400 ||
		body["error"] != "weak_password" {
		t.Fatalf("弱密码应 400 weak_password：%d %v", code, body)
	}
	if code, st := guardStatus(t, s); code != 200 || st["enabled"] != false {
		t.Fatalf("弱密码不应打开开关：%d %v", code, st)
	}

	// 首次启用 = 设置密码 + 打开开关。
	if code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": password}); code != 200 ||
		body["enabled"] != true {
		t.Fatalf("首次启用应成功：%d %v", code, body)
	}
	if code, st := guardStatus(t, s); code != 200 || st["enabled"] != true || st["configured"] != true {
		t.Fatalf("启用后状态不对：%d %v", code, st)
	}

	// 已配置：启用需要正确密码。
	if code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": "wrong-password"}); code != 401 ||
		body["error"] != "bad_password" {
		t.Fatalf("已配置后启用必须校验密码：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": password}); code != 200 {
		t.Fatalf("正确密码启用应成功：%d %v", code, body)
	}

	// 错密码禁用 → 401；正确密码禁用 → 200 且保留密码文件。
	if code, body := post(t, s, "/api/preempt/guard/disable", map[string]any{"password": "wrong-password"}); code != 401 ||
		body["error"] != "bad_password" {
		t.Fatalf("错误密码禁用应 401：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/preempt/guard/disable", map[string]any{"password": password}); code != 200 ||
		body["enabled"] != false {
		t.Fatalf("正确密码禁用应成功：%d %v", code, body)
	}
	if !s.ForceKillConfigured() {
		t.Fatalf("禁用后密码文件应保留（下次启用不用重设）")
	}

	// 改密码：旧密码换新密码，然后旧密码失效、新密码可用。
	if code, body := post(t, s, "/api/preempt/guard/password", map[string]any{
		"oldPassword": password, "newPassword": newPassword,
	}); code != 200 {
		t.Fatalf("改密码应成功：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/preempt/auth", map[string]any{"password": password}); code != 401 ||
		body["error"] != "bad_password" {
		t.Fatalf("旧密码应失效：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/preempt/auth", map[string]any{"password": newPassword}); code != 200 ||
		body["token"] == nil {
		t.Fatalf("新密码应能换令牌：%d %v", code, body)
	}

	// 审计：开关/密码/认证失败事件都留痕，且 detail 不含密码。
	kinds := eventKindsT21(t, s)
	for _, want := range []string{
		preempt.KindForceKillGuardEnabled, preempt.KindForceKillGuardDisabled,
		preempt.KindForceKillPasswordChanged, preempt.KindPreemptAuthFailed,
	} {
		if !kinds[want] {
			t.Fatalf("缺少审计事件 %s：%v", want, kinds)
		}
	}
	evs, err := s.Store.RecentEvents(200)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	for _, e := range evs {
		if strings.Contains(e.Detail, password) || strings.Contains(e.Detail, newPassword) {
			t.Fatalf("审计事件不能包含密码：%s", e.Detail)
		}
	}
}

// TestPreemptAuthRateLimit：连续 5 次错密码 → 429 preempt_locked；锁定期间正确密码也被拒。
func TestPreemptAuthRateLimit(t *testing.T) {
	s, clock, _ := newForceKillServer(t)
	const password = "correct horse battery"
	if code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": password}); code != 200 {
		t.Fatalf("启用失败：%d %v", code, body)
	}
	// 复审 C：阈值 8 次 / 90 秒，且**只有 /api/preempt/auth 计数**。
	maxFailures := apibase.GuardMaxFailures
	for i := 0; i < maxFailures; i++ {
		code, body := post(t, s, "/api/preempt/auth", map[string]any{"password": "wrong-password"})
		if i < maxFailures-1 {
			if code != 401 || body["error"] != "bad_password" {
				t.Fatalf("第 %d 次错密码应 401 bad_password：%d %v", i+1, code, body)
			}
			continue
		}
		// 最后一次仍返回 bad_password，但已经进入锁定（retryAfterSec 出现）。
		if code != 401 || body["retryAfterSec"] == nil {
			t.Fatalf("第 %d 次错密码应提示锁定剩余时间：%d %v", maxFailures, code, body)
		}
	}
	code, body := post(t, s, "/api/preempt/auth", map[string]any{"password": password})
	if code != http.StatusTooManyRequests || body["error"] != "preempt_locked" {
		t.Fatalf("锁定期间应 429 preempt_locked：%d %v", code, body)
	}
	if code, st := guardStatus(t, s); code != 200 || st["lockedSeconds"].(float64) <= 0 {
		t.Fatalf("guard 状态应报告锁定中：%d %v", code, st)
	}

	// 复审 C：auth 被锁定时，管理端点（改密码/关闭）用正确密码仍然可用 ——
	// 否则本机程序刷错密码就能把用户关在「关闭强制终止/修改密码」外面。
	const newPassword = "another strong password"
	if code, body := post(t, s, "/api/preempt/guard/password",
		map[string]any{"oldPassword": password, "newPassword": newPassword}); code != 200 {
		t.Fatalf("锁定期间改密码（管理端点）应可用：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/preempt/guard/disable",
		map[string]any{"password": newPassword}); code != 200 {
		t.Fatalf("锁定期间关闭强杀（管理端点）应可用：%d %v", code, body)
	}
	// 管理端点的失败也不计数：再连刷 20 次错密码，锁定时间窗过后 auth 仍用正确密码可用。
	for i := 0; i < 20; i++ {
		if code, _ := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": "wrong"}); code != 401 {
			t.Fatalf("管理端点错密码应 401：%d", code)
		}
	}
	*clock = clock.Add(apibase.GuardLockWindow + time.Second)
	if code, body := post(t, s, "/api/preempt/auth", map[string]any{"password": newPassword}); code != 200 {
		t.Fatalf("管理端点刷错不应连坐 auth（锁定窗口过后应可换令牌）：%d %v", code, body)
	}
}

// TestGuardFirstEnableAudit（复审 B）：首次设置密码并启用要写独立审计事件，
// 且响应里 firstTime=true；已经配置过之后再次启用不再写 first_enabled。
func TestGuardFirstEnableAudit(t *testing.T) {
	s, _, _ := newForceKillServer(t)
	const password = "correct horse battery"

	code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": password})
	if code != 200 || body["firstTime"] != true {
		t.Fatalf("首次启用应返回 firstTime=true：%d %v", code, body)
	}
	countFirst := func() (int, map[string]any) {
		evs, err := s.Store.RecentEvents(200)
		if err != nil {
			t.Fatalf("读审计事件失败：%v", err)
		}
		n := 0
		var detail map[string]any
		for _, e := range evs {
			if e.Kind == "force_kill_guard_first_enabled" {
				n++
				detail = map[string]any{}
				if e.Detail != "" {
					_ = json.Unmarshal([]byte(e.Detail), &detail)
				}
			}
		}
		return n, detail
	}
	n, detail := countFirst()
	if n != 1 {
		t.Fatalf("首次启用应写 1 条 force_kill_guard_first_enabled：%d", n)
	}
	if src, _ := detail["source"].(string); src == "" {
		t.Fatalf("首启审计 detail 应带来源 IP：%v", detail)
	}
	// 审计 detail 不能出现密码。
	if raw, _ := json.Marshal(detail); strings.Contains(string(raw), password) {
		t.Fatalf("审计 detail 不得包含密码：%s", raw)
	}

	// 关闭（已配置）→ 再启用：不再算首次，不应再写 first_enabled。
	if code, body := post(t, s, "/api/preempt/guard/disable", map[string]any{"password": password}); code != 200 {
		t.Fatalf("关闭失败：%d %v", code, body)
	}
	code, body = post(t, s, "/api/preempt/guard/enable", map[string]any{"password": password})
	if code != 200 || body["firstTime"] != false {
		t.Fatalf("再次启用应 firstTime=false：%d %v", code, body)
	}
	if n2, _ := countFirst(); n2 != 1 {
		t.Fatalf("非首次启用不应重复写 first_enabled：%d", n2)
	}
}

// TestForceKillGateOrder：强杀四层闸门（capability → 开关 → 令牌），缺哪层报哪个错。
func TestForceKillGateOrder(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	body := forceKillReq(f.holder, true)

	// 1) 只带伪造桌面头、没有 capability → 中间件先 403。
	code, out := postWithHeaders(t, f.s, "/api/preempt/force-kill", body, map[string]string{
		apibase.HeaderClient: apibase.ClientDesktop,
	})
	if code != http.StatusForbidden || out["error"] != "desktop_capability_required" {
		t.Fatalf("伪造桌面头应 403 desktop_capability_required：%d %v", code, out)
	}

	// 2) 开关未开（默认）→ 403 force_kill_disabled（即使带了 capability）。
	code, out = doForceKillRaw(t, f.s, body)
	if code != http.StatusForbidden || out["error"] != "force_kill_disabled" {
		t.Fatalf("开关未开应 403 force_kill_disabled：%d %v", code, out)
	}

	// 3) 开关打开但没令牌 → 401 bad_auth_token。
	enableForceKillGuardForTest(t, f.s)
	code, out = doForceKillRaw(t, f.s, body)
	if code != http.StatusUnauthorized || out["error"] != "bad_auth_token" {
		t.Fatalf("缺令牌应 401 bad_auth_token：%d %v", code, out)
	}
	// 错令牌同样 401。
	code, out = doForceKillRaw(t, f.s, withAuth(body, "not-a-real-token"))
	if code != http.StatusUnauthorized || out["error"] != "bad_auth_token" {
		t.Fatalf("错令牌应 401 bad_auth_token：%d %v", code, out)
	}

	// 4) 开关打开 + 有效令牌 → 业务校验继续（这里 confirm=false 会先被 400 挡）。
	code, out = doForceKillRaw(t, f.s, withAuth(forceKillReq(f.holder, false), forceKillAuthForTest(t, f.s)))
	if code != http.StatusBadRequest || out["error"] != "confirmation_required" {
		t.Fatalf("通过闸门后应继续业务校验（confirm）：%d %v", code, out)
	}

	// 5) readwrite 档也不能绕开桌面 capability：普通本机脚本直接调 → 403。
	if err := f.s.Store.Update(func(st *core.State) error {
		st.Settings.AIAccessMode = apibase.AccessModeReadWrite
		return nil
	}); err != nil {
		t.Fatalf("切 readwrite 失败：%v", err)
	}
	code, out = postAgent(t, f.s, "/api/preempt/force-kill",
		withAuth(body, forceKillAuthForTest(t, f.s)))
	if code != http.StatusForbidden || out["error"] != "desktop_capability_required" {
		t.Fatalf("readwrite 下非桌面端强杀应 403：%d %v", code, out)
	}
}

// TestP1RequiresDesktopCapability：P-1 不能自助 —— 只读档白名单放行建任务/改优先级，
// 但 P-1 必须桌面 capability；其它档位保持现状。
func TestP1RequiresDesktopCapability(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	// 普通本机代理建 P-1 → 403 p1_requires_desktop。
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "自助 P-1", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	})
	if code != http.StatusForbidden || body["error"] != "p1_requires_desktop" {
		t.Fatalf("本机代理不能建 P-1：%d %v", code, body)
	}
	// 大小写/空格也拦。
	code, body = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "自助 P-1", "resources": map[string]int{"gpu": 1}, "priority": " p-1 ",
	})
	if code != http.StatusForbidden || body["error"] != "p1_requires_desktop" {
		t.Fatalf("大小写变体也要拦：%d %v", code, body)
	}
	// 假装桌面端但没有 capability → 中间件先 403 desktop_capability_required
	// （复审 A 后：凡带桌面标记的请求都要求 capability，不再只拦 7 条敏感路径）。
	code, body = postWithHeaders(t, s, "/api/tasks", map[string]any{
		"title": "伪造 P-1", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	}, map[string]string{apibase.HeaderClient: apibase.ClientDesktop})
	if code != http.StatusForbidden || body["error"] != "desktop_capability_required" {
		t.Fatalf("伪造桌面头不能建 P-1（先被 capability 闸门拦）：%d %v", code, body)
	}
	// 桌面端 + capability → 可以建。
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "人工 P-1", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	})
	if code != 200 {
		t.Fatalf("桌面端应能建 P-1：%d %v", code, body)
	}

	// 普通档位：本机代理照旧可以钉（白名单行为不变）。
	plain := createTaskT21(t, s, map[string]any{"title": "普通任务", "resources": map[string]int{"cpu": 1}})
	if code, body := postAgent(t, s, "/api/tasks/priority", map[string]any{"id": plain, "pinned": "P1"}); code != 200 {
		t.Fatalf("普通档位钉住不应被拦：%d %v", code, body)
	}
	// 钉 P-1：本机代理 → 403；桌面端 → 200。
	code, body = postAgent(t, s, "/api/tasks/priority", map[string]any{"id": plain, "pinned": "P-1"})
	if code != http.StatusForbidden || body["error"] != "p1_requires_desktop" {
		t.Fatalf("本机代理不能把任务钉成 P-1：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/tasks/priority", map[string]any{"id": plain, "pinned": "P-1"}); code != 200 {
		t.Fatalf("桌面端应能把任务钉成 P-1：%d %v", code, body)
	}
	// 清空钉住（pinned=""）不需要 capability。
	if code, body := postAgent(t, s, "/api/tasks/priority", map[string]any{"id": plain, "pinned": ""}); code != 200 {
		t.Fatalf("清除钉住不需要 capability：%d %v", code, body)
	}
}

// TestProcessReportRequiresReportToken：进程树上报必须带 per-lease reportToken，
// 且只能报自己的租约；释放后不能再报。
func TestProcessReportRequiresReportToken(t *testing.T) {
	f := setupForceKill(t, "", false) // 不建请求方：只要一条持有者租约
	rep := func() map[string]any {
		return map[string]any{
			"taskId": f.holder, "rootPid": 5000, "rootStartedAt": core.TimeOf(f.rootStart),
		}
	}

	// 没带令牌 → 403 bad_report_token。
	if code, body := post(t, f.s, "/api/processes", rep()); code != http.StatusForbidden ||
		body["error"] != "bad_report_token" {
		t.Fatalf("没有 reportToken 应 403：%d %v", code, body)
	}
	// 带了别人的令牌 → 403（另一个租约的令牌不能串用）。
	other := createTaskT21(t, f.s, map[string]any{"title": "别的任务", "resources": map[string]int{"cpu": 1}})
	_, acq := acquireTaskT21(t, f.s, other)
	otherToken, _ := acq["reportToken"].(string)
	body := rep()
	body["reportToken"] = otherToken
	if code, out := post(t, f.s, "/api/processes", body); code != http.StatusForbidden ||
		out["error"] != "bad_report_token" {
		t.Fatalf("别的租约令牌不能上报：%d %v", code, out)
	}
	// 自己令牌 + 请求头方式 → 200（桌面 capability 让它能过只读档；令牌才是归属证明）。
	body = rep()
	headers := desktopHeaders(f.s)
	headers["X-Arbiter-Report-Token"] = f.reportToken
	if code, out := postWithHeaders(t, f.s, "/api/processes", body, headers); code != 200 {
		t.Fatalf("请求头携带令牌应成功：%d %v", code, out)
	}
	// 释放后令牌立即失效（租约都没了 → 404 lease_not_found）。
	if code, out := releaseTaskT21(t, f.s, f.holder, "ok"); code != 200 {
		t.Fatalf("释放失败：%d %v", code, out)
	}
	body = rep()
	body["reportToken"] = f.reportToken
	if code, out := post(t, f.s, "/api/processes", body); code != http.StatusNotFound ||
		out["error"] != "lease_not_found" {
		t.Fatalf("释放后上报应 404 lease_not_found：%d %v", code, out)
	}
}

// TestProcessReportHolderUnknownAndNotDescendant：holderPid=0 → 403 holder_unknown；
// root 不在 holderPid 父链上 → 403 root_not_owned（fail-closed，不当成通过）。
func TestProcessReportHolderUnknownAndNotDescendant(t *testing.T) {
	f := setupForceKill(t, "", false)
	body := func() map[string]any {
		return map[string]any{
			"taskId": f.holder, "rootPid": 5000,
			"rootStartedAt": core.TimeOf(f.rootStart),
			"reportToken":   f.reportToken,
		}
	}

	// holderPid 未知（老租约/反查失败）→ 拒绝上报。
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			st.Leases[i].HolderPID = 0
		}
		return nil
	}); err != nil {
		t.Fatalf("改 holderPid 失败：%v", err)
	}
	if code, out := post(t, f.s, "/api/processes", body()); code != http.StatusForbidden ||
		out["error"] != "holder_unknown" {
		t.Fatalf("holder 未知应 403 holder_unknown：%d %v", code, out)
	}

	// holderPid 恢复，但 root 的父链不在 holder 树下 → 403 root_not_owned。
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			st.Leases[i].HolderPID = 4000
		}
		return nil
	}); err != nil {
		t.Fatalf("改 holderPid 失败：%v", err)
	}
	f.fc.procs[0].ParentPID = 1 // 根变成「父进程 1」，不在 holder 4000 的树下
	if code, out := post(t, f.s, "/api/processes", body()); code != http.StatusForbidden ||
		out["error"] != "root_not_owned" {
		t.Fatalf("root 不是 holder 后代应 403 root_not_owned：%d %v", code, out)
	}
}

// TestForceKillDuplicateFailureSemantics：此前失败过的重复请求返回 409 + ok:false +
// needsManual:true（不能像成功幂等那样返回 ok:true/alreadyKilled）。
func TestForceKillDuplicateFailureSemantics(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	f.fc.termErr = map[int]error{5001: errors.New("Access denied")}

	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != http.StatusConflict || body["needsManual"] != true || body["error"] != "force_kill_failed" {
		t.Fatalf("首次失败应 409 + needsManual：%d %v", code, body)
	}
	// 同样失败再请求一次：结果已落库，重复命中 → ok:false/alreadyApplied/needsManual。
	code, body = doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != http.StatusConflict {
		t.Fatalf("重复失败应 409：%d %v", code, body)
	}
	if body["ok"] != false || body["alreadyApplied"] != true || body["needsManual"] != true {
		t.Fatalf("重复失败语义应为 ok:false/alreadyApplied/needsManual：%v", body)
	}
	if body["status"] != "running" {
		t.Fatalf("失败保留租约，状态应仍是 running：%v", body["status"])
	}
	// 任务仍是 running + needsManual，租约保留。
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "running" || task["needsManual"] != true {
		t.Fatalf("重复请求不应改变任务状态：%v", task)
	}
	if len(stateLeasesT21(t, f.s)) != 1 {
		t.Fatalf("失败路径应保留租约")
	}
}

// TestForceKillLockedSourceRejected：密码失败被锁的来源，即使有有效令牌也 429。
func TestForceKillLockedSourceRejected(t *testing.T) {
	s, _, _ := newForceKillServer(t)
	const password = "correct horse battery"
	if code, body := post(t, s, "/api/preempt/guard/enable", map[string]any{"password": password}); code != 200 {
		t.Fatalf("启用失败：%d %v", code, body)
	}
	tok := forceKillAuthForTest(t, s)
	// 把这个来源（127.0.0.1）打到锁定：复审 C 后只有 /api/preempt/auth 计数，
	// 所以要刷 auth 而不是 guard 管理端点。
	for i := 0; i < apibase.GuardMaxFailures; i++ {
		post(t, s, "/api/preempt/auth", map[string]any{"password": "wrong-password"})
	}
	body := map[string]any{"taskId": "task-nope", "confirm": true, "authToken": tok}
	if code, out := doForceKillRaw(t, s, body); code != http.StatusTooManyRequests ||
		out["error"] != "preempt_locked" {
		t.Fatalf("锁定来源强杀应 429 preempt_locked：%d %v", code, out)
	}
}

// TestForceKillDuplicateSuccessSemanticsStillOk：成功幂等仍返回 ok:true/alreadyKilled
// （与失败重复语义区分开，钉住 review 要求的 Duplicate 语义）。
func TestForceKillDuplicateSuccessSemanticsStillOk(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	if code, body := doForceKill(t, f.s, forceKillReq(f.holder, true)); code != 200 || body["preempted"] != true {
		t.Fatalf("首次强杀应成功：%d %v", code, body)
	}
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["ok"] != true || body["alreadyKilled"] != true || body["alreadyApplied"] != true {
		t.Fatalf("成功幂等应 200 ok:true/alreadyKilled：%d %v", code, body)
	}
}

// TestProcessReportTokenNotInState：acquire 下发的 reportToken 与哈希都不出现在
// /api/state 响应里（秘密不能进 state）。
func TestProcessReportTokenNotInState(t *testing.T) {
	f := setupForceKill(t, "", false)
	if f.reportToken == "" {
		t.Fatalf("acquire 应返回 reportToken")
	}
	code, st := get(t, f.s, "/api/state")
	if code != 200 {
		t.Fatalf("读 state 失败：%d", code)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("序列化 state 失败：%v", err)
	}
	if strings.Contains(string(raw), f.reportToken) {
		t.Fatalf("/api/state 绝不能包含 reportToken 明文")
	}
	hash := f.s.LeaseReportTokenHash(leaseIDOf(t, f.s, f.holder))
	if hash != "" && strings.Contains(string(raw), hash) {
		t.Fatalf("/api/state 绝不能包含 reportToken 哈希")
	}
	// 租约上仍然记录 holderPid（这不是秘密，界面要显示「本次运行由哪个进程持有」）。
	leases := st["leases"].([]any)
	if len(leases) == 0 || leases[0].(map[string]any)["holderPid"].(float64) != 4000 {
		t.Fatalf("state 里租约应带 holderPid：%v", leases)
	}
}

// TestDesktopClaimRequiresCapabilityEverywhereAPI（复审 A）：任何带桌面标记的请求
// 都要正确 capability —— review 实测可绕过的 rules/protected/restore/calendar/
// signin*/security/preset/rotate 逐条覆盖（读写都测）。
func TestDesktopClaimRequiresCapabilityEverywhereAPI(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	forged := map[string]string{apibase.HeaderClient: apibase.ClientDesktop}

	writes := []string{
		"/api/rules", "/api/rules/run", "/api/rules/delete", "/api/rules/toggle",
		"/api/protected", "/api/protected/defaults", "/api/protected/delete",
		"/api/restore", "/api/calendar", "/api/calendar/delete",
		"/api/signin", "/api/signin/done", "/api/signin/reset",
		"/api/security/preset", "/api/lan-token/rotate",
	}
	for _, path := range writes {
		if code, body := postWithHeaders(t, s, path, map[string]any{}, forged); code != 403 ||
			body["error"] != "desktop_capability_required" {
			t.Fatalf("伪造桌面头（无 capability）POST %s 应 403：%d %v", path, code, body)
		}
	}
	reads := []string{"/api/rules", "/api/state", "/api/audit", "/api/audit/verify", "/api/protected", "/api/restore"}
	for _, path := range reads {
		if code, body := getWithHeaders(t, s, path, forged); code != 403 ||
			body["error"] != "desktop_capability_required" {
			t.Fatalf("伪造桌面头（无 capability）GET %s 应 403：%d %v", path, code, body)
		}
		// 正确 capability 的桌面端读 → 不再被 capability 闸门拦
		// （/api/protected、/api/restore 只支持 POST，handler 会给 405，这也是放行的证据）。
		code, body := getWithHeaders(t, s, path, desktopHeaders(s))
		if code == 403 && body["error"] == "desktop_capability_required" {
			t.Fatalf("正确 capability GET %s 不应被 capability 闸门拦：%d %v", path, code, body)
		}
		if path != "/api/protected" && path != "/api/restore" && code != 200 {
			t.Fatalf("正确 capability GET %s 应 200：%d %v", path, code, body)
		}
	}
	// 桌面端 + capability 写规则 → 走业务校验（这里合法规则应 200）。
	code, body := postWithHeaders(t, s, "/api/rules", ruleBody("正常规则",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 90},
		map[string]any{"kind": "notify", "message": "hi"}, nil), desktopHeaders(s))
	if code != 200 {
		t.Fatalf("桌面端 + capability 建规则应 200：%d %v", code, body)
	}
	// 无桌面标记的普通请求不受这条规则影响（readonly 档下 /api/rules 写本就不在白名单，
	// 但空 body 的 POST 会先走到访问控制；这里只断言不是 capability 错误）。
	if code, body := postWithHeaders(t, s, "/api/rules", map[string]any{}, nil); code == 403 &&
		body["error"] == "desktop_capability_required" {
		t.Fatalf("无桌面标记的请求不应命中 capability 闸门：%d %v", code, body)
	}
}

// TestRuleP1EscalationChainClosed（复审 P0-2 + A）：review 实测攻击链
// 「伪造 desktop 头 → 建 P-1 规则 → run 产出 P-1 任务」现在两道闸都关掉。
func TestRuleP1EscalationChainClosed(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	p1Rule := ruleBody("伪造 P-1 规则",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 90},
		map[string]any{"kind": "queue_task", "taskTitle": "越权 P-1", "resources": map[string]int{"cpu": 1},
			"durationMin": 10, "priority": "P-1"},
		map[string]any{"cooldownSeconds": 0},
	)
	// 1) 伪造桌面头（无 capability）→ 中间件 403（旧实现的绕过入口）。
	if code, body := postWithHeaders(t, s, "/api/rules", p1Rule,
		map[string]string{apibase.HeaderClient: apibase.ClientDesktop}); code != 403 ||
		body["error"] != "desktop_capability_required" {
		t.Fatalf("伪造桌面头建规则应 403：%d %v", code, body)
	}
	// 2) 即使有正确 capability，P-1 规则也被业务校验拒绝（400 invalid_param）。
	code, body := postWithHeaders(t, s, "/api/rules", p1Rule, desktopHeaders(s))
	if code != 400 || body["error"] != "invalid_param" {
		t.Fatalf("P-1 规则应 400 invalid_param：%d %v", code, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "不允许 P-1") {
		t.Fatalf("拒绝原因应写明 P-1 被禁：%v", body)
	}
	// 3) 库里没有 P-1 规则；run 之后也没有 P-1 任务。
	if code, _ := post(t, s, "/api/rules/run", nil); code != 200 {
		t.Fatalf("run 应 200：%d", code)
	}
	_, st := get(t, s, "/api/state")
	if rules, _ := st["rules"].([]any); len(rules) != 0 {
		t.Fatalf("被拒绝的规则不应落库：%v", rules)
	}
	for _, raw := range st["tasks"].([]any) {
		if task := raw.(map[string]any); task["priority"] == "P-1" {
			t.Fatalf("不得出现 P-1 任务：%v", task)
		}
	}
}

// TestDesktopIdentityRequiredForDesktopRoutes（P1 身份层）：真实路由上，桌面标记的请求
// 除了 cap 还必须通过「调用方进程 = pin 路径 + 哈希」的身份校验。
func TestDesktopIdentityRequiredForDesktopRoutes(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// 覆盖测试默认的「跳过身份」：本用例验证身份层本身。
	s.AllowUnverifiedDesktop = false
	s.ListenAddr = "127.0.0.1:8787"

	exePath := filepath.Join(t.TempDir(), "arbiter-desktop.exe")
	if err := os.WriteFile(exePath, []byte("fake-desktop-binary"), 0o755); err != nil {
		t.Fatalf("写假 exe 失败：%v", err)
	}
	rawExe, _ := os.ReadFile(exePath)
	sum := sha256.Sum256(rawExe)
	hash := hex.EncodeToString(sum[:])
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	pinRaw, _ := json.Marshal(map[string]string{"path": exePath, "sha256": hash})
	if err := os.WriteFile(pinPath, pinRaw, 0o644); err != nil {
		t.Fatalf("写 pin 失败：%v", err)
	}
	s.DesktopIdentity = &apibase.DesktopIdentity{
		PinPaths:  []string{pinPath},
		CallerPID: func(int, string) int { return 4242 },
		ImagePath: func(int) (string, error) { return exePath, nil },
		// 注入「目标 ACL 可信」：真实 ACL 自检有专项单测/真机覆盖，这里只测身份逻辑。
		FileWritable: func(string) (bool, error) { return false, nil },
	}

	// 1) cap + 身份都对 → 走业务（读 200、写合法规则 200）。
	if code, body := getWithHeaders(t, s, "/api/state", desktopHeaders(s)); code != 200 {
		t.Fatalf("身份可信的桌面读应 200：%d %v", code, body)
	}
	code, body := postWithHeaders(t, s, "/api/rules", ruleBody("身份层测试规则",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 90},
		map[string]any{"kind": "notify", "message": "hi"}, nil), desktopHeaders(s))
	if code != 200 {
		t.Fatalf("身份可信的桌面写应 200：%d %v", code, body)
	}

	// 2) cap 对但进程身份对不上 → 403 desktop_identity_mismatch（不是 capability 错）。
	s.DesktopIdentity.CallerPID = func(int, string) int { return 0 }
	code, body = postWithHeaders(t, s, "/api/rules", map[string]any{}, desktopHeaders(s))
	if code != 403 || body["error"] != apibase.DesktopIdentityMismatchError {
		t.Fatalf("身份不可信应 403 desktop_identity_mismatch：%d %v", code, body)
	}

	// 2.1) pin 目标可被非管理员写（部署漏收紧）→ 403 desktop_image_untrusted。
	s.DesktopIdentity.CallerPID = func(int, string) int { return 4242 }
	s.DesktopIdentity.FileWritable = func(string) (bool, error) { return true, nil }
	code, body = postWithHeaders(t, s, "/api/rules", map[string]any{}, desktopHeaders(s))
	if code != 403 || body["error"] != apibase.DesktopImageUntrustedError {
		t.Fatalf("pin 目标可写应 403 desktop_image_untrusted：%d %v", code, body)
	}
	s.DesktopIdentity.FileWritable = func(string) (bool, error) { return false, nil }

	// 3) 身份可信但 cap 不存在 → 先报 capability 错（顺序：cap → 身份）。
	s.DesktopIdentity.CallerPID = func(int, string) int { return 4242 }
	code, body = postWithHeaders(t, s, "/api/rules", map[string]any{},
		map[string]string{apibase.HeaderClient: apibase.ClientDesktop})
	if code != 403 || body["error"] != "desktop_capability_required" {
		t.Fatalf("缺 cap 应先报 capability 错：%d %v", code, body)
	}

	// 4) 逃生开关（测试/A-B 专用）：跳过身份但仍必须 cap。
	s.AllowUnverifiedDesktop = true
	if code, body := getWithHeaders(t, s, "/api/state", desktopHeaders(s)); code != 200 {
		t.Fatalf("逃生开关下 cap 正确的桌面请求应放行：%d %v", code, body)
	}
	if code, body := getWithHeaders(t, s, "/api/state", map[string]string{apibase.HeaderClient: apibase.ClientDesktop}); code != 403 ||
		body["error"] != "desktop_capability_required" {
		t.Fatalf("逃生开关不能绕过 cap：%d %v", code, body)
	}
}
