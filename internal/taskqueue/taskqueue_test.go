package taskqueue

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 测试夹具 ----------

func now() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }

func mkTask(id string, status core.TaskStatus, deps ...string) core.Task {
	return core.Task{ID: id, Title: id, Status: status, DependsOn: deps}
}

func mkState(tasks ...core.Task) *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 2}, "cpu": {Capacity: 4}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree},
		Tasks:         tasks,
	}
}

// ---------- 依赖就绪 ----------

func TestDependenciesMet(t *testing.T) {
	st := mkState(
		mkTask("a", core.TaskDone),
		mkTask("b", core.TaskRunning),
		mkTask("c", core.TaskFailed),
		mkTask("d", core.TaskApproved, "a"),
		mkTask("e", core.TaskApproved, "a", "b"),
		mkTask("f", core.TaskApproved, "c"),
		mkTask("g", core.TaskApproved, "nope"),
		mkTask("h", core.TaskApproved),
	)
	cases := []struct {
		id      string
		ready   bool
		waiting []string
		failed  []string
		missing []string
	}{
		{"d", true, nil, nil, nil},
		{"e", false, []string{"b"}, nil, nil},
		{"f", false, nil, []string{"c"}, nil},
		{"g", false, nil, nil, []string{"nope"}},
		{"h", true, nil, nil, nil},
	}
	for _, c := range cases {
		got := DependenciesMet(st, FindTask(st.Tasks, c.id))
		if got.Ready != c.ready ||
			strings.Join(got.WaitingOn, ",") != strings.Join(c.waiting, ",") ||
			strings.Join(got.Failed, ",") != strings.Join(c.failed, ",") ||
			strings.Join(got.Missing, ",") != strings.Join(c.missing, ",") {
			t.Errorf("%s：got ready=%v waiting=%v failed=%v missing=%v",
				c.id, got.Ready, got.WaitingOn, got.Failed, got.Missing)
		}
	}
	// nil 安全
	if ds := DependenciesMet(nil, nil); !ds.Ready {
		t.Fatalf("nil 输入应视为 ready（调用方自己判空）")
	}
}

// ---------- 防环 ----------

func TestValidateDeps(t *testing.T) {
	st := mkState(
		mkTask("a", core.TaskApproved),
		mkTask("b", core.TaskApproved, "a"),
		mkTask("c", core.TaskApproved, "b"),
	)
	// 合法：c 不依赖任何
	if err := ValidateDeps(st.Tasks, "c", nil); err != nil {
		t.Fatalf("清空依赖应合法：%v", err)
	}
	// 合法：a 依赖没人
	if err := ValidateDeps(st.Tasks, "a", nil); err != nil {
		t.Fatalf("a 清空依赖应合法：%v", err)
	}
	// 未知依赖
	if err := ValidateDeps(st.Tasks, "a", []string{"zzz"}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("未知依赖应报错：%v", err)
	}
	// 自依赖
	if err := ValidateDeps(st.Tasks, "a", []string{"a"}); err == nil || !strings.Contains(err.Error(), "自己") {
		t.Fatalf("自依赖应报错：%v", err)
	}
	// 重复
	if err := ValidateDeps(st.Tasks, "a", []string{"b", "b"}); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("重复依赖应报错：%v", err)
	}
	// 成环：a 依赖 c，而 c → b → a
	if err := ValidateDeps(st.Tasks, "a", []string{"c"}); err == nil || !strings.Contains(err.Error(), "成环") {
		t.Fatalf("成环应报错：%v", err)
	}
	// 直接互指：a 依赖 b（b 已依赖 a）
	if err := ValidateDeps(st.Tasks, "a", []string{"b"}); err == nil || !strings.Contains(err.Error(), "成环") {
		t.Fatalf("互指应报错：%v", err)
	}
	// 超过上限
	tooMany := make([]string, core.MaxTaskDependsOn+1)
	for i := range tooMany {
		tooMany[i] = "a"
	}
	if err := ValidateDeps(st.Tasks, "b", tooMany); err == nil || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("超上限应报错：%v", err)
	}
}

func TestCyclesAndTopoOrder(t *testing.T) {
	tasks := []core.Task{
		mkTask("a", core.TaskApproved),
		mkTask("b", core.TaskApproved, "a"),
		mkTask("c", core.TaskApproved, "b"),
	}
	if cyc := Cycles(tasks); len(cyc) != 0 {
		t.Fatalf("正常图不应有环：%v", cyc)
	}
	order, ok := TopoOrder(tasks)
	if !ok {
		t.Fatalf("正常图应能排序")
	}
	if strings.Join(order, ",") != "a,b,c" {
		t.Fatalf("拓扑序应为 a,b,c，got %v", order)
	}

	// 脏数据环：a↔b
	dirty := []core.Task{
		mkTask("a", core.TaskApproved, "b"),
		mkTask("b", core.TaskApproved, "a"),
		mkTask("c", core.TaskApproved),
	}
	cyc := Cycles(dirty)
	if len(cyc) == 0 {
		t.Fatalf("应检测到环")
	}
	first := strings.Join(cyc[0], ",")
	if !strings.Contains(first, "a") || !strings.Contains(first, "b") {
		t.Fatalf("环应包含 a/b：%v", cyc)
	}
	if _, ok := TopoOrder(dirty); ok {
		t.Fatalf("有环时拓扑排序应返回 ok=false")
	}
}

func TestTopoOrderStable(t *testing.T) {
	// 同层按 state 里的原有顺序排（确定性）
	tasks := []core.Task{
		mkTask("z", core.TaskApproved),
		mkTask("y", core.TaskApproved),
		mkTask("x", core.TaskApproved, "z", "y"),
	}
	order, ok := TopoOrder(tasks)
	if !ok {
		t.Fatalf("应能排序")
	}
	if strings.Join(order, ",") != "z,y,x" {
		t.Fatalf("同层应按原顺序：got %v", order)
	}
}

// ---------- 并发 ----------

func TestRunningCountFromLeases(t *testing.T) {
	st := mkState(mkTask("a", core.TaskRunning), mkTask("b", core.TaskApproved))
	if got := RunningCount(st); got != 0 {
		t.Fatalf("没有租约应算 0 个运行中，got %d", got)
	}
	st.Leases = []core.Lease{{ID: "l1", TaskID: "a"}, {ID: "l2", TaskID: "b"}}
	if got := RunningCount(st); got != 2 {
		t.Fatalf("按租约数应为 2，got %d", got)
	}
	if got := RunningCount(nil); got != 0 {
		t.Fatalf("nil 状态应为 0")
	}
}

// ---------- 重试 ----------

func TestRetryNoPolicyKeepsV1Semantics(t *testing.T) {
	task := core.Task{ID: "a", Status: core.TaskRunning}
	d := ApplyRetry(&task, "failed", now())
	if d.Enabled {
		t.Fatalf("没声明重试策略不应启用重试")
	}
	// 调用方（release handler）保持 v1 语义：不改状态
	if task.Status != core.TaskRunning || task.Attempts != 0 {
		t.Fatalf("无策略时不应改任务：status=%s attempts=%d", task.Status, task.Attempts)
	}
}

func TestRetryScheduleAndExhaust(t *testing.T) {
	task := core.Task{ID: "a", Status: core.TaskRunning, MaxAttempts: 3, RetryDelaySec: 30}
	n := now()

	// 第 1 次失败 → 重排，延迟 30s
	d := ApplyRetry(&task, "boom", n)
	if !d.Retry || d.Attempts != 1 {
		t.Fatalf("应重排且 attempts=1：%+v", d)
	}
	if task.Status != core.TaskApproved {
		t.Fatalf("重排后应为 approved：%s", task.Status)
	}
	if task.NextRetryAt == nil || !task.NextRetryAt.Std().Equal(n.Add(30*time.Second)) {
		t.Fatalf("NextRetryAt 不对：%v", task.NextRetryAt)
	}
	if task.FailureReason != "boom" {
		t.Fatalf("失败原因应留档：%q", task.FailureReason)
	}

	// 第 2 次失败 → 仍重排（3 次尝试用满第 2 次后还剩 1 次）
	task.Status = core.TaskRunning
	d = ApplyRetry(&task, "boom2", n)
	if !d.Retry || d.Attempts != 2 {
		t.Fatalf("应继续重排：%+v", d)
	}

	// 第 3 次失败 → 用尽，转 failed
	task.Status = core.TaskRunning
	d = ApplyRetry(&task, "boom3", n)
	if d.Retry || !d.Exhausted || d.Attempts != 3 {
		t.Fatalf("应放弃：%+v", d)
	}
	if task.Status != core.TaskFailed {
		t.Fatalf("用尽后应为 failed：%s", task.Status)
	}
	if task.NextRetryAt != nil {
		t.Fatalf("放弃后应清空 NextRetryAt")
	}
	if !strings.Contains(task.FailureReason, "放弃") {
		t.Fatalf("放弃原因应留档：%q", task.FailureReason)
	}
}

func TestRetryDefaultDelay(t *testing.T) {
	task := core.Task{ID: "a", Status: core.TaskRunning, MaxAttempts: 2}
	ApplyRetry(&task, "x", now())
	if task.NextRetryAt == nil || !task.NextRetryAt.Std().Equal(now().Add(DefaultRetryDelay)) {
		t.Fatalf("默认延迟应为 %v：%v", DefaultRetryDelay, task.NextRetryAt)
	}
}

// ---------- 失败级联 ----------

func TestFailDependentsTransitive(t *testing.T) {
	st := mkState(
		mkTask("root", core.TaskFailed),
		mkTask("child", core.TaskApproved, "root"),
		mkTask("grand", core.TaskPending, "child"),
		mkTask("donebefore", core.TaskDone, "root"), // 已经完成的不动
		mkTask("running", core.TaskRunning, "root"), // 正在跑的不打断
		mkTask("other", core.TaskApproved),
	)
	failures := FailDependents(st, "root", "boom", now())
	if len(failures) != 2 {
		t.Fatalf("应级联 2 个（child+grand），got %d：%+v", len(failures), failures)
	}
	want := map[string]bool{"child": true, "grand": true}
	for _, f := range failures {
		if !want[f.ID] {
			t.Fatalf("不该级联 %s", f.ID)
		}
		if !strings.Contains(f.Reason, "依赖任务失败") {
			t.Fatalf("原因应说明依赖失败：%q", f.Reason)
		}
	}
	if FindTask(st.Tasks, "child").Status != core.TaskFailed {
		t.Fatalf("child 应 failed")
	}
	if FindTask(st.Tasks, "grand").Status != core.TaskFailed {
		t.Fatalf("grand 应 failed")
	}
	if FindTask(st.Tasks, "donebefore").Status != core.TaskDone {
		t.Fatalf("已完成的不应被改")
	}
	if FindTask(st.Tasks, "running").Status != core.TaskRunning {
		t.Fatalf("运行中的不应被打断")
	}
	if FindTask(st.Tasks, "other").Status != core.TaskApproved {
		t.Fatalf("无关任务不应被改")
	}
}

// ---------- DAG 快照 ----------

func TestSnapshot(t *testing.T) {
	st := mkState(
		mkTask("a", core.TaskDone),
		mkTask("b", core.TaskApproved, "a"),
		mkTask("c", core.TaskApproved, "b"),
		mkTask("d", core.TaskFailed),
		mkTask("e", core.TaskApproved, "d"),
		mkTask("f", core.TaskPending), // 无依赖但还没批准：ready 必须为 false
	)
	st.Settings.MaxConcurrentTasks = 2
	st.Leases = []core.Lease{{ID: "l1", TaskID: "b"}}
	snap := Snapshot(st)
	if snap.Running != 1 || snap.MaxConcurrent != 2 {
		t.Fatalf("运行数/上限不对：%d/%d", snap.Running, snap.MaxConcurrent)
	}
	pos := map[string]int{}
	for i, id := range snap.Order {
		pos[id] = i
	}
	if len(pos) != 6 || !(pos["a"] < pos["b"] && pos["b"] < pos["c"] && pos["d"] < pos["e"]) {
		t.Fatalf("拓扑序应满足 a<b<c 且 d<e：%v", snap.Order)
	}
	if len(snap.Edges) != 3 {
		t.Fatalf("应有 3 条边，got %d", len(snap.Edges))
	}
	states := map[string]string{}
	ready := map[string]bool{}
	for _, n := range snap.Nodes {
		states[n.ID] = n.State
		ready[n.ID] = n.Ready
	}
	// 状态口径（P3 review）：只有 approved 才可能 ready；pending/running/done 都不是。
	wantStates := map[string]string{
		"a": "done", "b": "ready", "c": "waiting", "d": "failed", "e": "failed", "f": "pending",
	}
	for id, want := range wantStates {
		if states[id] != want {
			t.Fatalf("节点 %s 状态应为 %s，got %s（全部：%v）", id, want, states[id], states)
		}
	}
	if !ready["b"] {
		t.Fatalf("approved 且依赖满足的 b 应 ready")
	}
	for _, id := range []string{"a", "c", "d", "e", "f"} {
		if ready[id] {
			t.Fatalf("%s 不应 ready（只有 approved+依赖满足才是 ready）", id)
		}
	}
	if len(snap.Failed) != 2 { // d 本身 + e（依赖失败）
		t.Fatalf("failed 列表应含 d/e：%v", snap.Failed)
	}
	if len(snap.Cycles) != 0 {
		t.Fatalf("正常图不应有环：%v", snap.Cycles)
	}
}
