package api

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// ---------- T22 抢占阶段 2：进程树上报 + 扩展后强制终止（端到端） ----------
//
// 全部用假进程控制器：不枚举、更不终止任何真实进程。覆盖验收要求：
// 进程树上报、宽限期后强杀、P-1 专用 + 显式确认、保护名单绝不杀、
// 归属校验（PID 复用）、部分失败 needsManual、恢复排队、重复请求幂等。

// fakeProcController 是可注入的假进程控制器。
//
// Terminate 成功时会从快照里移除该 PID（模拟进程真的被杀），这样「部分失败后重试」
// 能像真实环境一样按剩余进程重新生成计划。onTerminate 供并发/竞态用例注入
// 「强杀执行期间任务被 release/完成」的动作（在锁外执行，安全）。
type fakeProcController struct {
	procs       []preempt.ProcInfo
	processErr  error
	termErr     map[int]error
	terminated  []int
	onTerminate func(pid int)
}

func (f *fakeProcController) Processes() ([]preempt.ProcInfo, error) {
	if f.processErr != nil {
		return nil, f.processErr
	}
	return f.procs, nil
}

func (f *fakeProcController) Terminate(target preempt.ProcInfo) error {
	// R1-13：与真实控制器同口径，按「PID+启动时间」确认目标仍是计划里的进程；
	// 测试用 onTerminate 改后一目标的 StartedAt 即可模拟计划后 PID 复用。
	found := false
	for i := range f.procs {
		if f.procs[i].PID != target.PID {
			continue
		}
		found = true
		if target.StartedAt.IsZero() || f.procs[i].StartedAt.IsZero() {
			return fmt.Errorf("目标启动时间未知，无法确认身份，拒绝终止 pid=%d", target.PID)
		}
		if d := f.procs[i].StartedAt.Sub(target.StartedAt); d > preempt.ProcessStartTolerance || d < -preempt.ProcessStartTolerance {
			return fmt.Errorf("目标身份不符（PID 可能已复用）：pid=%d", target.PID)
		}
		break
	}
	if !found {
		return fmt.Errorf("目标进程已不存在：pid=%d", target.PID)
	}
	f.terminated = append(f.terminated, target.PID)
	if f.onTerminate != nil {
		f.onTerminate(target.PID)
	}
	if err, ok := f.termErr[target.PID]; ok && err != nil {
		return err
	}
	kept := f.procs[:0]
	for _, p := range f.procs {
		if p.PID != target.PID {
			kept = append(kept, p)
		}
	}
	f.procs = kept
	return nil
}

// newForceKillServer 建一个可手动推时钟、带假进程控制器的测试服务器。
func newForceKillServer(t *testing.T) (*Server, *testClock, *fakeProcController) {
	t.Helper()
	s := newTestServer(t, freeState(), goodProbe())
	clock := newTestClock(time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local))
	s.Now = clock.Now
	fc := &fakeProcController{}
	s.Proc = fc
	return s, clock, fc
}

// fkFixture 是「持有者被 P-1/高优先任务请求让路、宽限期已过」的标准场景。
type fkFixture struct {
	s         *Server
	clock     *testClock
	fc        *fakeProcController
	holder    string
	requester string
	lease     string
	rootStart time.Time
	// reportToken 是 acquire 下发的 per-lease 上报令牌（T22 加固后上报必须携带）。
	reportToken string
}

// setupForceKill 建场景：P3 持有者拿租约 → 高优先请求者 acquire 被 409 yield_requested
// →（advance=true 时）推进 181s 让宽限期过期、持有者被标 needsManual
// → 持有者上报进程树（服务端从假快照枚举出根 5000 / 子 5001 / 孙 5002）。
//
// 注意顺序：P1-2 之后进程树由**服务端**枚举，所以假快照必须先于上报准备好；
// 根进程启动时间必须落在租约窗口内（acquire 时间 -5s ~ now），否则上报会被 409 拒绝。
// T22 加固后还要求：根进程是 holderPid（假反查器固定 4000）的后代，所以根的
// ParentPID 挂到 4000；上报必须带 acquire 返回的 reportToken。
func setupForceKill(t *testing.T, requesterPriority string, advance bool) *fkFixture {
	t.Helper()
	s, clock, fc := newForceKillServer(t)
	holderTask := createTaskT21(t, s, map[string]any{
		"title": "低优先持有者", "resources": map[string]int{"gpu": 1},
		"durationMin": 30, "priority": "P3",
	})
	code, acq := acquireTaskT21(t, s, holderTask)
	if code != 200 {
		t.Fatalf("持有者应拿到租约：%d %v", code, acq)
	}
	f := &fkFixture{s: s, clock: clock, fc: fc, holder: holderTask}
	f.reportToken, _ = acq["reportToken"].(string)
	if _, st := get(t, s, "/api/state"); st != nil {
		for _, raw := range st["leases"].([]any) {
			lm := raw.(map[string]any)
			if lm["taskId"] == holderTask {
				f.lease, _ = lm["id"].(string)
			}
		}
	}
	if f.lease == "" {
		t.Fatalf("fixture 应能拿到持有者租约 id")
	}
	if f.reportToken == "" {
		t.Fatalf("acquire 必须返回 reportToken：%v", acq)
	}
	if apid, _ := acq["holderPid"].(float64); int(apid) != 4000 {
		t.Fatalf("acquire 应记录 holderPid=4000（假反查器），got %v", acq["holderPid"])
	}
	if requesterPriority != "" {
		f.requester = createTaskT21(t, s, map[string]any{
			"title": "P-1 抢占方", "resources": map[string]int{"gpu": 1},
			"durationMin": 10, "priority": requesterPriority,
		})
		code, body := acquireTaskT21(t, s, f.requester)
		if code != 409 || body["error"] != "yield_requested" {
			t.Fatalf("高优先请求者应先请求让路：%d %v", code, body)
		}
		if advance {
			advanceClock(clock, 181*time.Second)
			code, body = acquireTaskT21(t, s, f.requester)
			if code != 409 || body["error"] != "blocked_by_non_yieldable" {
				t.Fatalf("宽限期过后应 blocked_by_non_yieldable：%d %v", code, body)
			}
		}
	}
	// 根进程在「租约开始后」启动（advance 与否都落在 [acquiredAt-5s, now] 内）。
	// ParentPID=4000 即假 holderPid：父进程链证明「这棵树属于该租约」。
	f.rootStart = clock.Add(-2 * time.Second)
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5000, ParentPID: 4000, Name: "powershell.exe", StartedAt: f.rootStart},
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe", StartedAt: f.rootStart.Add(time.Second)},
		{PID: 5002, ParentPID: 5001, Name: "python.exe", StartedAt: f.rootStart.Add(2 * time.Second)},
	}
	if code, body := reportProcessTree(t, s, holderTask, f.rootStart, f.reportToken); code != 200 {
		t.Fatalf("持有者上报进程树应成功：%d %v", code, body)
	}
	return f
}

// reportProcessTree 以持有者身份上报进程树（服务端只信 rootPid + rootStartedAt，
// 由它自己枚举子树；参数里的 children 仅用于兼容旧脚本，不参与存储）。
// T22 加固：必须带 acquire 下发的 reportToken。
func reportProcessTree(t *testing.T, s *Server, taskID string, rootStart time.Time, reportToken string) (int, map[string]any) {
	t.Helper()
	return post(t, s, "/api/processes", map[string]any{
		"taskId":        taskID,
		"rootPid":       5000,
		"rootName":      "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart),
		"reportToken":   reportToken,
	})
}

func forceKillReq(taskID string, confirm bool) map[string]any {
	return map[string]any{"taskId": taskID, "confirm": confirm}
}

// enableForceKillGuardForTest 打开强制终止功能开关（直接落库，不经过密码端点）。
//
// 为什么直接落库：密码/令牌端点本身由 guard_test.go 覆盖；业务用例只需要「开关已开」
// 这个前提，不应该为了测强杀去反复走 PBKDF2（20 万次迭代，每个用例几十毫秒）。
func enableForceKillGuardForTest(t *testing.T, s *Server) {
	t.Helper()
	if err := s.Store.Update(func(st *core.State) error {
		st.Settings.ForceKillEnabled = true
		return nil
	}); err != nil {
		t.Fatalf("打开强杀开关失败：%v", err)
	}
}

// forceKillAuthForTest 直接签发一枚短时令牌（等价于密码验证通过后的 /api/preempt/auth）。
func forceKillAuthForTest(t *testing.T, s *Server) string {
	t.Helper()
	tok, _ := s.IssuePreemptToken()
	if tok == "" {
		t.Fatalf("签发强杀令牌失败")
	}
	return tok
}

// doForceKill 发强杀请求，并自动满足「开关已开 + 携带有效短时令牌」两个前置条件。
//
// 业务用例（P-1 校验/归属/保护名单/CAS/幂等）关心的是强杀本身的语义；开关与令牌
// 的闸门由 hardening_test.go 单独覆盖。body 里显式给了 authToken 时不覆盖。
func doForceKill(t *testing.T, s *Server, body map[string]any) (int, map[string]any) {
	t.Helper()
	enableForceKillGuardForTest(t, s)
	req := make(map[string]any, len(body)+1)
	for k, v := range body {
		req[k] = v
	}
	if _, ok := req["authToken"]; !ok {
		req["authToken"] = forceKillAuthForTest(t, s)
	}
	return post(t, s, "/api/preempt/force-kill", req)
}

// doForceKillRaw 发「原样」强杀请求（不补开关/令牌），用于验证加固闸门本身。
func doForceKillRaw(t *testing.T, s *Server, body map[string]any) (int, map[string]any) {
	t.Helper()
	return post(t, s, "/api/preempt/force-kill", body)
}

// TestProcessReportEndpoint（P1-2）：客户端只能给 rootPid + rootStartedAt；
// 客户端 children 原样忽略，存储的进程树来自服务端快照枚举。
func TestProcessReportEndpoint(t *testing.T) {
	s, clock, fc := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "要上报进程树的任务", "resources": map[string]int{"gpu": 1},
	})
	code, acq := acquireTaskT21(t, s, holder)
	if code != 200 {
		t.Fatalf("申请租约失败")
	}
	reportToken, _ := acq["reportToken"].(string)
	if reportToken == "" {
		t.Fatalf("acquire 必须返回 reportToken：%v", acq)
	}
	rootStart := clock.Add(-2 * time.Second)
	fc.procs = []preempt.ProcInfo{
		{PID: 4321, ParentPID: 4000, Name: "powershell.exe", StartedAt: rootStart},
		{PID: 4322, ParentPID: 4321, Name: "cmd.exe", StartedAt: rootStart.Add(time.Second)},
		{PID: 4323, ParentPID: 4322, Name: "python.exe", StartedAt: rootStart.Add(2 * time.Second)},
	}
	// 客户端伪造的 children：9999/9998 根本不在快照里，4321 是根，重复 PID 也一样。
	code, body := post(t, s, "/api/processes", map[string]any{
		"taskId":        holder,
		"rootPid":       4321,
		"rootName":      "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart),
		"reportToken":   reportToken,
		"children": []map[string]any{
			{"pid": 9999, "name": "not-ours.exe"},
			{"pid": 9998, "name": "also-not-ours.exe"},
			{"pid": 4322, "name": "cmd.exe"},
			{"pid": 4321, "name": "根 PID 不算子进程"},
		},
	})
	if code != 200 {
		t.Fatalf("上报应成功：%d %v", code, body)
	}
	if body["childrenSource"] != "server" || body["source"] != "server" {
		t.Fatalf("响应应注明进程树来自服务端：%v", body)
	}
	if body["ignoredChildren"].(float64) != 4 {
		t.Fatalf("应报告忽略了多少客户端 children：%v", body["ignoredChildren"])
	}
	if body["processCount"].(float64) != 3 { // 根 4321 + 服务端枚举出的 4322/4323
		t.Fatalf("进程数应由服务端枚举决定（根+2 子）：%v", body["processCount"])
	}
	if body["truncated"] != false {
		t.Fatalf("小进程树不应标截断：%v", body)
	}
	if warns := body["warnings"].([]any); len(warns) == 0 {
		t.Fatalf("应警告客户端 children 被忽略：%v", body)
	}

	_, out := get(t, s, "/api/state")
	leases := out["leases"].([]any)
	if len(leases) != 1 {
		t.Fatalf("应只有一条租约：%v", leases)
	}
	rep := leases[0].(map[string]any)["processReport"].(map[string]any)
	if rep["taskId"] != holder || rep["root"].(map[string]any)["pid"].(float64) != 4321 {
		t.Fatalf("上报内容不对：%v", rep)
	}
	if rep["source"] != "server" {
		t.Fatalf("存储的报告来源必须是 server：%v", rep["source"])
	}
	if rep["reportedAt"] == nil {
		t.Fatalf("应记录上报时间：%v", rep)
	}
	children := rep["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("应存储服务端枚举出的 2 个子进程：%v", children)
	}
	seen := map[float64]bool{}
	for _, raw := range children {
		seen[raw.(map[string]any)["pid"].(float64)] = true
	}
	if !seen[4322] || !seen[4323] {
		t.Fatalf("子进程应来自服务端 PPID 枚举（4322/4323）：%v", children)
	}
	if seen[9999] || seen[9998] {
		t.Fatalf("客户端伪造的 children 绝不能进存储：%v", children)
	}

	// 参数校验：缺 taskId / rootPid 非法 / 缺 rootStartedAt → 400；没有租约 → 404。
	if code, _ := post(t, s, "/api/processes", map[string]any{"rootPid": 1}); code != 400 {
		t.Fatalf("缺 taskId 应 400，got %d", code)
	}
	if code, _ := post(t, s, "/api/processes", map[string]any{"taskId": holder, "rootPid": 0}); code != 400 {
		t.Fatalf("rootPid 非法应 400，got %d", code)
	}
	if code, _ := post(t, s, "/api/processes", map[string]any{
		"taskId": holder, "rootPid": 4321,
	}); code != 400 {
		t.Fatalf("缺 rootStartedAt 应 400（防 PID 复用的必填项），got %d", code)
	}
	other := createTaskT21(t, s, map[string]any{"title": "没有租约", "resources": map[string]int{"cpu": 1}})
	if code, _ := post(t, s, "/api/processes", map[string]any{
		"taskId": other, "rootPid": 1, "rootStartedAt": core.TimeOf(rootStart),
	}); code != 404 {
		t.Fatalf("没有租约应 404，got %d", code)
	}
	// state policy 里声明的强杀边界。
	policy := out["policy"].(map[string]any)
	if policy["forceKillP1Only"] != true || policy["forceKillConfirmRequired"] != true ||
		policy["forceKillRequiresProcessReport"] != true {
		t.Fatalf("state.policy 应声明强制终止边界：%v", policy)
	}
}

// TestProcessReportRootValidation（P1-2）：根进程必须存在、启动时间与上报吻合，
// 且落在本次租约窗口内；否则 409 且绝不记录报告。
func TestProcessReportRootValidation(t *testing.T) {
	s, clock, fc := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "根校验任务", "resources": map[string]int{"gpu": 1},
	})
	code0, acq := acquireTaskT21(t, s, holder)
	if code0 != 200 {
		t.Fatalf("申请租约失败")
	}
	reportToken, _ := acq["reportToken"].(string)
	rootStart := clock.Add(-2 * time.Second)
	fc.procs = []preempt.ProcInfo{
		{PID: 6000, ParentPID: 4000, Name: "powershell.exe", StartedAt: rootStart},
	}

	// 1) 根进程不在快照里（已退出/PID 不对）→ 409 root_mismatch。
	code, body := post(t, s, "/api/processes", map[string]any{
		"taskId": holder, "rootPid": 6999, "rootStartedAt": core.TimeOf(rootStart),
		"reportToken": reportToken,
	})
	if code != 409 || body["error"] != "root_mismatch" {
		t.Fatalf("根不存在应 409 root_mismatch：%d %v", code, body)
	}

	// 2) 上报启动时间与实测不符（PID 复用/伪造）→ 409 root_mismatch。
	wrongStart := rootStart.Add(-30 * time.Minute)
	code, body = post(t, s, "/api/processes", map[string]any{
		"taskId": holder, "rootPid": 6000, "rootStartedAt": core.TimeOf(wrongStart),
		"reportToken": reportToken,
	})
	if code != 409 || body["error"] != "root_mismatch" {
		t.Fatalf("启动时间不符应 409 root_mismatch：%d %v", code, body)
	}

	// 3) 根进程早于租约窗口（不是本次运行启动的）→ 409 root_too_old。
	oldStart := clock.Add(-2 * time.Minute) // 租约 acquiredAt=10:00，-5s = 09:59:55；09:58 太老
	fc.procs[0].StartedAt = oldStart
	code, body = post(t, s, "/api/processes", map[string]any{
		"taskId": holder, "rootPid": 6000, "rootStartedAt": core.TimeOf(oldStart),
		"reportToken": reportToken,
	})
	if code != 409 || body["error"] != "root_too_old" {
		t.Fatalf("根进程早于租约窗口应 409 root_too_old：%d %v", code, body)
	}

	// 校验失败时不得写入报告。
	_, st := get(t, s, "/api/state")
	lease := st["leases"].([]any)[0].(map[string]any)
	if lease["processReport"] != nil {
		t.Fatalf("校验失败不应写入进程树报告：%v", lease["processReport"])
	}
}

// TestProcessReportTruncatesHugeTree（P1-2）：超过 500 个子进程截断并标记。
func TestProcessReportTruncatesHugeTree(t *testing.T) {
	s, clock, fc := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "大树任务", "resources": map[string]int{"gpu": 1},
	})
	code0, acq := acquireTaskT21(t, s, holder)
	if code0 != 200 {
		t.Fatalf("申请租约失败")
	}
	reportToken, _ := acq["reportToken"].(string)
	rootStart := clock.Add(-2 * time.Second)
	fc.procs = []preempt.ProcInfo{{PID: 7000, ParentPID: 4000, Name: "powershell.exe", StartedAt: rootStart}}
	for i := 0; i < 520; i++ {
		fc.procs = append(fc.procs, preempt.ProcInfo{
			PID: 7100 + i, ParentPID: 7000, Name: "worker.exe", StartedAt: rootStart.Add(time.Second),
		})
	}
	code, body := post(t, s, "/api/processes", map[string]any{
		"taskId": holder, "rootPid": 7000, "rootStartedAt": core.TimeOf(rootStart),
		"reportToken": reportToken,
	})
	if code != 200 {
		t.Fatalf("大树上报应成功（截断而非拒绝）：%d %v", code, body)
	}
	if body["truncated"] != true || body["processCount"].(float64) != 501 {
		t.Fatalf("应截断到 500 个子进程：%v", body)
	}
	_, st := get(t, s, "/api/state")
	rep := st["leases"].([]any)[0].(map[string]any)["processReport"].(map[string]any)
	if got := len(rep["children"].([]any)); got != preempt.MaxServerTreeChildren {
		t.Fatalf("存储的子进程应截断到 %d，got %d", preempt.MaxServerTreeChildren, got)
	}
}

// TestForceKillRequiresExplicitConfirm：没有显式确认 / 缺定位参数 → 拒绝且不杀。
func TestForceKillRequiresExplicitConfirm(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	if code, body := doForceKill(t, f.s, forceKillReq(f.holder, false)); code != 400 ||
		body["error"] != "confirmation_required" {
		t.Fatalf("没有 confirm=true 应 400 confirmation_required：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("未确认时绝不能终止任何进程：%v", f.fc.terminated)
	}
	if code, _ := doForceKill(t, f.s, map[string]any{"confirm": true}); code != 400 {
		t.Fatalf("缺 taskId/leaseId 应 400，got %d", code)
	}
	// 租约与任务状态都没被改。
	if code, _ := acquireTaskT21(t, f.s, f.holder); code != 409 {
		t.Fatalf("持有者租约应仍在（不应被未确认的请求释放）")
	}
}

// TestForceKillOnlyForP1：只有人工钉住的 P-1 能发起强杀。
func TestForceKillOnlyForP1(t *testing.T) {
	f := setupForceKill(t, "P0", true)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "not_p1" {
		t.Fatalf("P0 请求方不能强制终止：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("非 P-1 请求不得终止任何进程：%v", f.fc.terminated)
	}
	// byTaskId 与租约上的让路请求方不一致 → 400。
	if code, body := doForceKill(t, f.s, map[string]any{
		"taskId": f.holder, "confirm": true, "byTaskId": "task-other",
	}); code != 400 || body["error"] != "invalid_param" {
		t.Fatalf("byTaskId 不一致应 400：%d %v", code, body)
	}
}

// TestForceKillP1HolderNeverKilled：持有者本身是 P-1 / 签到类 → 绝不杀。
func TestForceKillP1HolderNeverKilled(t *testing.T) {
	s, clock, fc := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "P-1 持有者", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	})
	code0, acq := acquireTaskT21(t, s, holder)
	if code0 != 200 {
		t.Fatalf("P-1 持有者应拿到租约")
	}
	holderToken, _ := acq["reportToken"].(string)
	req := createTaskT21(t, s, map[string]any{
		"title": "普通请求者", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body := acquireTaskT21(t, s, req); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("P-1 持有者不可让路：%d %v", code, body)
	}
	reportProcessTree(t, s, holder, clock.Add(-time.Minute), holderToken)
	fc.procs = []preempt.ProcInfo{{PID: 5000, ParentPID: 4000, Name: "powershell.exe", StartedAt: clock.Add(-time.Minute)}}
	code, body := doForceKill(t, s, map[string]any{"taskId": holder, "confirm": true})
	if code != 409 || body["error"] != "kill_forbidden" {
		t.Fatalf("P-1 持有者绝不能被强制终止：%d %v", code, body)
	}
	if len(fc.terminated) != 0 {
		t.Fatalf("P-1 持有者不得被终止：%v", fc.terminated)
	}

	// 签到类持有者同理。
	s2, clock2, fc2 := newForceKillServer(t)
	signin := createTaskT21(t, s2, map[string]any{
		"title": "签到持有者", "kind": "signin", "resources": map[string]int{"gpu": 1},
	})
	code0, acq2 := acquireTaskT21(t, s2, signin)
	if code0 != 200 {
		t.Fatalf("签到任务应拿到租约")
	}
	signinToken, _ := acq2["reportToken"].(string)
	req2 := createTaskT21(t, s2, map[string]any{
		"title": "P-1 请求者", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	})
	if code, body := acquireTaskT21(t, s2, req2); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("签到持有者不可让路：%d %v", code, body)
	}
	reportProcessTree(t, s2, signin, clock2.Add(-time.Minute), signinToken)
	fc2.procs = []preempt.ProcInfo{{PID: 5000, ParentPID: 4000, Name: "powershell.exe", StartedAt: clock2.Add(-time.Minute)}}
	if code, body := doForceKill(t, s2, map[string]any{"taskId": signin, "confirm": true}); code != 409 || body["error"] != "kill_forbidden" {
		t.Fatalf("签到类持有者绝不能被强制终止：%d %v", code, body)
	}
	if len(fc2.terminated) != 0 {
		t.Fatalf("签到类任务不得被终止：%v", fc2.terminated)
	}
}

// TestForceKillGraceNotExpired：宽限期没过 → 只能等，不杀。
func TestForceKillGraceNotExpired(t *testing.T) {
	f := setupForceKill(t, "P-1", false)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "grace_not_expired" {
		t.Fatalf("宽限期内不能强杀：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("宽限期内不得终止进程：%v", f.fc.terminated)
	}
}

// TestForceKillOwnershipRejectsPIDReuse：根进程启动时间与上报不符（PID 复用）→ 拒绝；
// 租约 holderPid 未知或根不在 holderPid 的父链上 → 也一律拒绝（fail-closed）。
func TestForceKillOwnershipRejectsPIDReuse(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 真实快照里的 5000 是一个「上报之后才创建」的进程 —— 不可能是当初的根进程。
	f.fc.procs[0].StartedAt = f.rootStart.Add(time.Hour)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "process_not_owned" {
		t.Fatalf("PID 复用应拒绝强杀：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("归属不明时绝不能终止进程：%v", f.fc.terminated)
	}

	// 根进程不在 holderPid 的父进程链上（租约记的是 9999，假树的父链是 4000）：
	// 即使启动时间对得上也拒绝 —— 这是 review 要求的「OS 父链说了算」。
	f2 := setupForceKill(t, "P-1", true)
	if err := f2.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			if st.Leases[i].TaskID == f2.holder {
				st.Leases[i].HolderPID = 9999
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("写 holderPid 失败：%v", err)
	}
	if code, body := doForceKill(t, f2.s, forceKillReq(f2.holder, true)); code != 403 ||
		body["error"] != "root_not_owned" {
		t.Fatalf("根进程不属于 holderPid 进程树应 403 root_not_owned：%d %v", code, body)
	}
	if len(f2.fc.terminated) != 0 {
		t.Fatalf("父进程链对不上时绝不能终止进程：%v", f2.fc.terminated)
	}
}

// TestForceKillProtectedProcessNeverKilled：进程树里有保护名单成员 → 整单拒绝。
func TestForceKillProtectedProcessNeverKilled(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	if err := f.s.Store.Update(func(st *core.State) error {
		st.Protected = []core.Protected{
			{ID: "prot-rustdesk", Name: "RustDesk", Match: "rustdesk", Enabled: true},
		}
		return nil
	}); err != nil {
		t.Fatalf("写保护名单失败：%v", err)
	}
	f.fc.procs = append(f.fc.procs, preempt.ProcInfo{
		PID: 5003, ParentPID: 5000, Name: "RustDesk.exe", StartedAt: f.rootStart.Add(3 * time.Second),
	})
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "protected_process" {
		t.Fatalf("保护名单命中应整单拒绝：%d %v", code, body)
	}
	if procs := body["processes"].([]any); len(procs) != 1 || procs[0].(map[string]any)["pid"].(float64) != 5003 {
		t.Fatalf("应报告命中的保护进程：%v", body["processes"])
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("保护名单成员绝不终止（不杀一半）：%v", f.fc.terminated)
	}
}

// TestForceKillNoReport / NoLive / ControllerError：无法确认归属时不假装成功。
func TestForceKillNoReportNoLiveAndControllerError(t *testing.T) {
	// 没有进程树上报。
	s, clock, _ := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{"title": "没上报", "resources": map[string]int{"gpu": 1}, "priority": "P3"})
	acquireTaskT21(t, s, holder)
	req := createTaskT21(t, s, map[string]any{"title": "P-1", "resources": map[string]int{"gpu": 1}, "priority": "P-1"})
	if code, _ := acquireTaskT21(t, s, req); code != 409 {
		t.Fatalf("应先请求让路")
	}
	advanceClock(clock, 181*time.Second)
	acquireTaskT21(t, s, req)
	if code, body := doForceKill(t, s, forceKillReq(holder, true)); code != 409 || body["error"] != "no_process_report" {
		t.Fatalf("没有上报应 no_process_report：%d %v", code, body)
	}

	// 上报了进程树，但进程已经全部退出。
	f := setupForceKill(t, "P-1", true)
	f.fc.procs = nil
	if code, body := doForceKill(t, f.s, forceKillReq(f.holder, true)); code != 409 || body["error"] != "no_live_process" {
		t.Fatalf("进程已退出应 no_live_process：%d %v", code, body)
	}

	// 进程枚举失败：500，不改变状态、不假装成功。
	f2 := setupForceKill(t, "P-1", true)
	f2.fc.processErr = errors.New("snapshot failed")
	code, body := doForceKill(t, f2.s, forceKillReq(f2.holder, true))
	if code != 500 || body["error"] != "process_scan_failed" {
		t.Fatalf("枚举失败应 500 process_scan_failed：%d %v", code, body)
	}
	if len(f2.fc.terminated) != 0 {
		t.Fatalf("枚举失败时不得终止任何进程：%v", f2.fc.terminated)
	}
	if got := stateTaskT21(t, f2.s, f2.holder); got["status"] != "running" {
		t.Fatalf("枚举失败不应改任务状态：%v", got["status"])
	}
}

// TestForceKillSuccessPreemptsAndRequeues：成功 → preempted（快照/审计）→ 自动重排队；
// 重复请求幂等；P-1 请求方立即拿到资源。
func TestForceKillSuccessPreemptsAndRequeues(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["preempted"] != true {
		t.Fatalf("强杀成功应 200 + preempted：%d %v", code, body)
	}
	// 响应必须带锁内复核后的真实终态（不是执行前旧快照）。
	if body["status"] != "preempted" {
		t.Fatalf("响应 status 应为复核后的 preempted：%v", body["status"])
	}
	// 终止顺序：孙进程 → 子进程 → 根。
	killed := body["killed"].([]any)
	got := make([]int, 0, len(killed))
	for _, raw := range killed {
		got = append(got, int(raw.(map[string]any)["pid"].(float64)))
	}
	if len(got) != 3 || got[0] != 5002 || got[1] != 5001 || got[2] != 5000 {
		t.Fatalf("终止顺序应为 5002→5001→5000，got %v", got)
	}
	if len(stateLeasesT21(t, f.s)) != 0 {
		t.Fatalf("强杀成功后租约应释放")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "preempted" {
		t.Fatalf("任务应进入 preempted，got %v", task["status"])
	}
	if task["needsManual"] == true {
		t.Fatalf("强杀成功不应再标 needsManual（超时的人工标记应被清除）：%v", task)
	}
	rec := task["forceKill"].(map[string]any)
	if rec["success"] != true || rec["confirmed"] != true || rec["byTaskId"] != f.requester {
		t.Fatalf("强杀记录不完整：%v", rec)
	}
	snap := task["interrupt"].(map[string]any)
	if snap["forceKilled"] != true || snap["requeueAt"] == nil {
		t.Fatalf("中断快照应标记强杀与重排队时间：%v", snap)
	}
	if rep := snap["processReport"].(map[string]any); rep["root"].(map[string]any)["pid"].(float64) != 5000 {
		t.Fatalf("快照应带强杀时的进程树：%v", rep)
	}
	kinds := eventKindsT21(t, f.s)
	for _, want := range []string{"task_preempted", "task_force_killed"} {
		if !kinds[want] {
			t.Fatalf("应写入审计事件 %s，实际：%v", want, kinds)
		}
	}

	// 重复请求幂等：返回 alreadyApplied/alreadyKilled，不重复杀、不重复迁移。
	before := len(f.fc.terminated)
	code, body = doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["alreadyKilled"] != true || body["alreadyApplied"] != true {
		t.Fatalf("重复强杀应幂等返回 alreadyApplied/alreadyKilled：%d %v", code, body)
	}
	if body["status"] != "preempted" {
		t.Fatalf("重复请求应回真实终态 preempted：%v", body["status"])
	}
	if len(f.fc.terminated) != before {
		t.Fatalf("重复请求不应再终止进程：%v", f.fc.terminated)
	}
	// 结果只写一次：task_force_killed 只有 1 条，重复命中记 task_force_kill_duplicate。
	if got := eventCountT21(t, f.s, "task_force_killed"); got != 1 {
		t.Fatalf("task_force_killed 应只写 1 次，got %d", got)
	}
	if got := eventCountT21(t, f.s, "task_force_kill_duplicate"); got < 1 {
		t.Fatalf("重复请求应记 task_force_kill_duplicate 审计")
	}

	// 资源已释放：P-1 请求方立即能拿到租约。
	if code, body := acquireTaskT21(t, f.s, f.requester); code != 200 {
		t.Fatalf("强杀后请求方应能拿到资源：%d %v", code, body)
	}
	if code, _ := releaseTaskT21(t, f.s, f.requester, "ok"); code != 200 {
		t.Fatalf("释放请求方失败")
	}
	// 冷却到期 → 被强杀的持有者自动重排队（强杀不把任务卡死在 needsManual）。
	advanceClock(f.clock, 121*time.Second)
	if code, body := acquireTaskT21(t, f.s, f.holder); code != 200 {
		t.Fatalf("冷却到期后持有者应自动重排队并拿到租约：%d %v", code, body)
	}
	if got := stateTaskT21(t, f.s, f.holder); got["status"] != "running" {
		t.Fatalf("重排队后应可再次运行，got %v", got["status"])
	}
}

// TestForceKillPartialFailureNeedsManual：部分失败标 needsManual、保留租约；
// 修好后重试可成功 —— 全程不假装成功。
func TestForceKillPartialFailureNeedsManual(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	f.fc.termErr = map[int]error{5001: errors.New("Access denied")}
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "force_kill_failed" || body["needsManual"] != true {
		t.Fatalf("部分失败应 409 force_kill_failed + needsManual：%d %v", code, body)
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "running" || task["needsManual"] != true {
		t.Fatalf("部分失败应保持 running + needsManual：%v", task)
	}
	rec := task["forceKill"].(map[string]any)
	if rec["success"] == true || rec["partial"] != true {
		t.Fatalf("记录应 success=false partial=true：%v", rec)
	}
	if len(stateLeasesT21(t, f.s)) != 1 {
		t.Fatalf("部分失败应保留租约（资源可能仍被占）")
	}
	if !eventKindsT21(t, f.s)["task_force_kill_failed"] {
		t.Fatalf("应写入 task_force_kill_failed 审计事件")
	}
	// 仍有失败进程：P-1 请求方依旧拿不到资源。
	if code, _ := acquireTaskT21(t, f.s, f.requester); code != 409 {
		t.Fatalf("部分失败后请求方不应拿到资源，got %d", code)
	}

	// 修好后重试：只剩 5001（根与 5002 已在上次成功终止）。
	delete(f.fc.termErr, 5001)
	code, body = doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["preempted"] != true {
		t.Fatalf("重试应成功进入 preempted：%d %v", code, body)
	}
	if got := stateTaskT21(t, f.s, f.holder); got["status"] != "preempted" {
		t.Fatalf("重试成功后应 preempted：%v", got["status"])
	}
}

// eventCountT21 统计某类审计事件出现的次数（验证「结果只写一次」）。
func eventCountT21(t *testing.T, s *Server, kind string) int {
	t.Helper()
	evs, err := s.Store.RecentEvents(200)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// TestForceKillUsesServerTree（P1-2）：强制终止只用服务端枚举的进程树，
// 客户端伪造的 children 不参与实际终止列表。
func TestForceKillUsesServerTree(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 再上报一次，带伪造 children：9991 根本不存在，9992 也不在快照里。
	code, body := post(t, f.s, "/api/processes", map[string]any{
		"taskId":        f.holder,
		"rootPid":       5000,
		"rootStartedAt": core.TimeOf(f.rootStart),
		"reportToken":   f.reportToken,
		"children": []map[string]any{
			{"pid": 9991, "name": "victim-a.exe"},
			{"pid": 9992, "name": "victim-b.exe"},
		},
	})
	if code != 200 {
		t.Fatalf("再次上报应成功：%d %v", code, body)
	}
	if body["ignoredChildren"].(float64) != 2 {
		t.Fatalf("应忽略客户端伪造的 children：%v", body)
	}

	code, body = doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["preempted"] != true {
		t.Fatalf("强杀应成功：%d %v", code, body)
	}
	got := make([]int, 0)
	for _, raw := range body["killed"].([]any) {
		got = append(got, int(raw.(map[string]any)["pid"].(float64)))
	}
	if len(got) != 3 || got[0] != 5002 || got[1] != 5001 || got[2] != 5000 {
		t.Fatalf("终止列表应来自服务端枚举（5002→5001→5000），got %v", got)
	}
	for _, pid := range f.fc.terminated {
		if pid == 9991 || pid == 9992 {
			t.Fatalf("客户端伪造的 PID 绝不能被终止：%v", f.fc.terminated)
		}
	}
}

// TestForceKillRejectsNonServerReport（P1-2）：租约上的报告来源不是 server 时
// fail-closed（409 no_process_report），绝不根据客户端树杀进程。
func TestForceKillRejectsNonServerReport(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 模拟老数据/被篡改的来源：把租约上的报告改回 wrap-task。
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			if st.Leases[i].ProcessReport != nil {
				st.Leases[i].ProcessReport.Source = "wrap-task"
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("改报告来源失败：%v", err)
	}
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "no_process_report" {
		t.Fatalf("非服务端报告应 409 no_process_report：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("来源不可信时绝不能终止进程：%v", f.fc.terminated)
	}
}

// TestForceKillSupersededByRelease（P1-1）：强杀执行期间持有者 release 成功 →
// 最终 done、无 preempted/needsManual、只写 superseded 审计、响应 superseded。
func TestForceKillSupersededByRelease(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	released := false
	f.fc.onTerminate = func(pid int) {
		if released {
			return
		}
		released = true
		// 模拟「进程终止期间持有者已经自行 release 成功」：任务立刻 done、租约释放。
		if code, body := releaseTaskT21(t, f.s, f.holder, "ok"); code != 200 {
			t.Fatalf("模拟 release 失败：%d %v", code, body)
		}
	}
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 {
		t.Fatalf("superseded 按契约返回 200：%d %v", code, body)
	}
	if body["superseded"] != true || body["ok"] != false {
		t.Fatalf("响应应标记 superseded：%v", body)
	}
	if body["status"] != "done" {
		t.Fatalf("响应 status 应为真实终态 done：%v", body["status"])
	}

	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "done" {
		t.Fatalf("最终状态必须是 done（不能被覆盖成 preempted）：%v", task["status"])
	}
	if task["needsManual"] == true {
		t.Fatalf("superseded 不应把任务标 needsManual：%v", task)
	}
	if task["interrupt"] != nil || task["forceKill"] != nil {
		t.Fatalf("superseded 不应写中断快照/强杀记录：%v", task)
	}
	kinds := eventKindsT21(t, f.s)
	if !kinds["task_force_kill_superseded"] {
		t.Fatalf("应写 task_force_kill_superseded 审计：%v", kinds)
	}
	if kinds["task_force_killed"] {
		t.Fatalf("superseded 不得写 task_force_killed 审计：%v", kinds)
	}
}

// TestForceKillFailedPathCAS（P1-1）：失败路径同样 CAS —— 强杀执行期间任务已 done 时，
// 不能把 done 改成 needsManual。
func TestForceKillFailedPathCAS(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	f.fc.termErr = map[int]error{5001: errors.New("Access denied")}
	released := false
	f.fc.onTerminate = func(pid int) {
		if released {
			return
		}
		released = true
		if code, body := releaseTaskT21(t, f.s, f.holder, "ok"); code != 200 {
			t.Fatalf("模拟 release 失败：%d %v", code, body)
		}
	}
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["superseded"] != true {
		t.Fatalf("失败结果落在已结束任务上应 200 superseded：%d %v", code, body)
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "done" {
		t.Fatalf("最终状态必须是 done：%v", task["status"])
	}
	if task["needsManual"] == true {
		t.Fatalf("已结束任务不应被失败路径标 needsManual：%v", task)
	}
	if task["forceKill"] != nil {
		t.Fatalf("superseded 不应写强杀记录：%v", task["forceKill"])
	}
	kinds := eventKindsT21(t, f.s)
	if !kinds["task_force_kill_superseded"] {
		t.Fatalf("应写 superseded 审计：%v", kinds)
	}
	if kinds["task_force_kill_failed"] {
		t.Fatalf("superseded 不得写 task_force_kill_failed 审计：%v", kinds)
	}
}
