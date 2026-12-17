// Package taskqueue 是「任务队列 DAG」的纯模型层（T24）：依赖就绪判定、防环、
// 拓扑序、全局并发上限、失败重试策略与失败级联。
//
// 与 internal/preempt / internal/priority 同一套分层约定：
//   - 不读时钟、不写库、不写日志；时间由调用方传入；
//   - 只改调用方传进来的 *core.State / *core.Task（内存），落库由调用方做；
//   - 所有判定都是确定性的纯函数，单测不需要真实库/真实时间。
//
// 语义（docs/API-v1.md「任务队列 DAG」是给调用方的事实来源）：
//   - 依赖：只有全部前驱 done，任务才允许 acquire；前驱 failed → 本任务级联 failed；
//   - 并发：settings.maxConcurrentTasks 限制同时运行任务数（按租约数），0 = 不限；
//   - 重试：任务显式声明 maxAttempts>1 才启用；用尽后转 failed；未声明保持 v1 语义；
//   - 防环：创建/修改依赖时校验，成环直接拒绝（400 dependency_cycle）。
package taskqueue

import (
	"fmt"
	"sort"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// DefaultRetryDelay 是任务没写 retryDelaySec 时的重排延迟。
const DefaultRetryDelay = 60 * time.Second

// ---------- 基础查询 ----------

// FindTask 按 id 找任务（本包只依赖 core，不能 import internal/api/tasks）。
func FindTask(tasks []core.Task, id string) *core.Task {
	for i := range tasks {
		if tasks[i].ID == id {
			return &tasks[i]
		}
	}
	return nil
}

// RunningCount 返回当前运行中的任务数（按租约数计：一条租约 = 一个正在跑的任务）。
//
// 为什么按租约而不是 task.status==running：租约才是「真的占着资源」的事实来源，
// 进程崩溃后 task 可能停在 running 而租约已被回收；反之不会有租约没有任务。
func RunningCount(st *core.State) int {
	if st == nil {
		return 0
	}
	return len(st.Leases)
}

// DependencyState 是一个任务依赖的满足情况。
type DependencyState struct {
	// Ready 表示全部前驱都已完成（没有依赖也算 ready）。
	Ready bool
	// WaitingOn 是还没完成的前驱 id（按 DependsOn 顺序）。
	WaitingOn []string
	// Failed 是已经 failed 的前驱 id：它们不会再完成，本任务应被放弃。
	Failed []string
	// Missing 是引用了一个已不存在的任务 id（脏数据）。
	Missing []string
}

// DependenciesMet 计算任务的前驱是否全部完成。
//
// 前驱状态口径：done = 完成；failed = 失败（不会完成）；其它（含 running/preempted/
// expired/pending）= 未完成。缺失任务按未完成（Missing）保守处理，等人工修数据。
func DependenciesMet(st *core.State, t *core.Task) DependencyState {
	ds := DependencyState{Ready: true}
	if st == nil || t == nil {
		return ds
	}
	for _, dep := range t.DependsOn {
		dt := FindTask(st.Tasks, dep)
		switch {
		case dt == nil:
			ds.Ready = false
			ds.Missing = append(ds.Missing, dep)
		case dt.Status == core.TaskDone:
			// 完成，满足
		case dt.Status == core.TaskFailed:
			ds.Ready = false
			ds.Failed = append(ds.Failed, dep)
		default:
			ds.Ready = false
			ds.WaitingOn = append(ds.WaitingOn, dep)
		}
	}
	return ds
}

// ---------- 防环 / 拓扑序 ----------

// ValidateDeps 校验「把 taskID 的依赖设为 deps」是否合法。
//
// 规则：依赖必须存在、不能依赖自己、数量不超过 core.MaxTaskDependsOn、
// 且不能成环（沿依赖边从 taskID 出发不能回到 taskID）。
func ValidateDeps(tasks []core.Task, taskID string, deps []string) error {
	if len(deps) > core.MaxTaskDependsOn {
		return fmt.Errorf("dependsOn 最多 %d 个", core.MaxTaskDependsOn)
	}
	seen := make(map[string]bool, len(deps))
	for _, dep := range deps {
		if dep == "" {
			return fmt.Errorf("dependsOn 里有空 id")
		}
		if dep == taskID {
			return fmt.Errorf("任务不能依赖自己：%s", dep)
		}
		if seen[dep] {
			return fmt.Errorf("dependsOn 里有重复 id：%s", dep)
		}
		seen[dep] = true
		if FindTask(tasks, dep) == nil {
			return fmt.Errorf("依赖的任务不存在：%s", dep)
		}
	}
	// 用「应用本次依赖后的图」检查成环：taskID 的出边换成 deps。
	if c := cycleThrough(tasks, taskID, deps); c != nil {
		return fmt.Errorf("依赖成环：%s", joinPath(c))
	}
	return nil
}

// cycleThrough 检查沿依赖边从 taskID 出发（出边为 newDeps）是否能回到 taskID。
func cycleThrough(tasks []core.Task, taskID string, newDeps []string) []string {
	stack := append([]string{taskID}, newDeps...)
	visited := map[string]bool{taskID: true}
	parent := map[string]string{}
	var walk func(id string) []string
	walk = func(id string) []string {
		deps := newDeps
		if id != taskID {
			if t := FindTask(tasks, id); t != nil {
				deps = t.DependsOn
			} else {
				deps = nil
			}
		}
		for _, dep := range deps {
			if dep == taskID {
				// 找到回边：还原 taskID → ... → id → taskID 的路径
				path := []string{id, taskID}
				for cur := id; cur != taskID; {
					p, ok := parent[cur]
					if !ok {
						break
					}
					path = append([]string{p}, path...)
					cur = p
				}
				return path
			}
			if visited[dep] {
				continue
			}
			visited[dep] = true
			parent[dep] = id
			if p := walk(dep); p != nil {
				return p
			}
		}
		return nil
	}
	_ = stack
	return walk(taskID)
}

// joinPath 把环路径拼成「a → b → a」。
func joinPath(path []string) string {
	out := ""
	for i, p := range path {
		if i > 0 {
			out += " → "
		}
		out += p
	}
	return out
}

// Cycles 找当前任务图里的全部环（脏数据自检用；正常写入路径会被 ValidateDeps 挡住）。
//
// 返回每个环的路径（首尾同一个 id）；没有环时返回 nil。
func Cycles(tasks []core.Task) [][]string {
	const (
		white = 0
		grey  = 1
		black = 2
	)
	color := make(map[string]int, len(tasks))
	stack := make([]string, 0, len(tasks))
	idx := make(map[string]int, len(tasks))
	var out [][]string
	var visit func(t *core.Task)
	visit = func(t *core.Task) {
		color[t.ID] = grey
		idx[t.ID] = len(stack)
		stack = append(stack, t.ID)
		for _, dep := range t.DependsOn {
			dt := FindTask(tasks, dep)
			if dt == nil {
				continue
			}
			switch color[dt.ID] {
			case white:
				visit(dt)
			case grey:
				// 找到环：stack[idx[dep]:] + dep
				start := idx[dep]
				if start < 0 || start >= len(stack) {
					start = 0
				}
				cyc := append([]string{}, stack[start:]...)
				cyc = append(cyc, dep)
				out = append(out, cyc)
			}
		}
		stack = stack[:len(stack)-1]
		delete(idx, t.ID)
		color[t.ID] = black
	}
	for i := range tasks {
		if color[tasks[i].ID] == white {
			visit(&tasks[i])
		}
	}
	return out
}

// TopoOrder 返回任务 id 的稳定拓扑序：前驱一定排在后继之前。
//
// 同一层（入度同时为 0）按任务在 state 里的原有顺序排，保证结果确定。
// 有环时返回已能排序的部分（ok=false），调用方据此报错。
func TopoOrder(tasks []core.Task) (order []string, ok bool) {
	pos := make(map[string]int, len(tasks))
	indeg := make(map[string]int, len(tasks))
	children := make(map[string][]string, len(tasks))
	for i := range tasks {
		pos[tasks[i].ID] = i
		indeg[tasks[i].ID] = 0
	}
	for i := range tasks {
		for _, dep := range tasks[i].DependsOn {
			if _, exists := pos[dep]; !exists {
				continue // 依赖指向不存在的任务：忽略，由 ValidateDeps/状态接口单独报
			}
			children[dep] = append(children[dep], tasks[i].ID)
			indeg[tasks[i].ID]++
		}
	}
	// 每轮按原始顺序取入度 0 的节点，天然稳定。
	ready := make([]string, 0, len(tasks))
	for i := range tasks {
		if indeg[tasks[i].ID] == 0 {
			ready = append(ready, tasks[i].ID)
		}
	}
	for len(ready) > 0 {
		sort.Slice(ready, func(i, j int) bool { return pos[ready[i]] < pos[ready[j]] })
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		for _, child := range children[id] {
			indeg[child]--
			if indeg[child] == 0 {
				ready = append(ready, child)
			}
		}
	}
	return order, len(order) == len(tasks)
}

// ---------- 重试策略 ----------

// RetryDecision 是 release result=failed 之后的决策。
type RetryDecision struct {
	// Enabled 表示任务声明了重试策略（maxAttempts > 1）。
	// false 时调用方保持 v1 语义（release 一律 done），行为与会加字段前完全一致。
	Enabled bool
	// Retry 表示本次应重新排队。
	Retry bool
	// Exhausted 表示重试用尽，应转 failed。
	Exhausted bool
	// Attempts 是更新后的失败次数。
	Attempts int
	// Delay 是重新排队的延迟（Retry=true 时有效）。
	Delay time.Duration
}

// PlanRetry 计算一次失败后的重试决策（不改状态）。
func PlanRetry(t *core.Task) RetryDecision {
	if t == nil || t.MaxAttempts <= 1 {
		return RetryDecision{}
	}
	attempts := t.Attempts + 1
	delay := time.Duration(t.RetryDelaySec) * time.Second
	if delay <= 0 {
		delay = DefaultRetryDelay
	}
	if attempts < t.MaxAttempts {
		return RetryDecision{Enabled: true, Retry: true, Attempts: attempts, Delay: delay}
	}
	return RetryDecision{Enabled: true, Exhausted: true, Attempts: attempts}
}

// ApplyRetry 把重试决策写进任务：
//
//   - Retry：Attempts++、NextRetryAt = now+delay、状态回到 approved（等延迟到点再 acquire）；
//   - Exhausted：Attempts++、状态 failed、清 NextRetryAt、记 FailureReason；
//   - 未声明重试策略：什么都不改（返回 Enabled=false，调用方按 v1 处理）。
//
// 返回决策，便于调用方写审计事件。
func ApplyRetry(t *core.Task, failureReason string, now time.Time) RetryDecision {
	d := PlanRetry(t)
	if !d.Enabled {
		return d
	}
	t.Attempts = d.Attempts
	if d.Retry {
		next := core.TimeOf(now.Add(d.Delay))
		requeued := core.TimeOf(now)
		t.NextRetryAt = &next
		t.RequeuedAt = &requeued
		t.Status = core.TaskApproved
		t.Reason = fmt.Sprintf("失败，第 %d/%d 次尝试；%d 秒后重排", d.Attempts+1, t.MaxAttempts, int(d.Delay/time.Second))
		if failureReason != "" {
			t.FailureReason = failureReason
		}
		return d
	}
	t.NextRetryAt = nil
	t.RequeuedAt = nil
	t.Status = core.TaskFailed
	t.LeaseID = ""
	msg := failureReason
	if msg == "" {
		msg = "执行失败"
	}
	t.FailureReason = fmt.Sprintf("%s（已尝试 %d 次，放弃）", msg, d.Attempts)
	t.Reason = t.FailureReason
	return d
}

// Failure 是一条「依赖失败被级联放弃」的记录（调用方写审计事件用）。
type Failure struct {
	ID     string
	Title  string
	Reason string
}

// FailDependents 把依赖 failedID 的后继任务级联标记 failed（BFS，传递闭包）。
//
// 只改「还没开始跑」的任务（pending/approved/preempted/expired）：
// running 的任务不打断（它已经拿到租约，会在自己的 release 里走重试/失败逻辑）；
// done/failed 的不动。返回被改的任务（调用方据此写审计事件）。
func FailDependents(st *core.State, failedID, rootReason string, now time.Time) []Failure {
	if st == nil || failedID == "" {
		return nil
	}
	// 反向边：依赖 dep 的任务列表。
	children := make(map[string][]int, len(st.Tasks))
	for i := range st.Tasks {
		for _, dep := range st.Tasks[i].DependsOn {
			children[dep] = append(children[dep], i)
		}
	}
	var out []Failure
	queue := []string{failedID}
	visited := map[string]bool{failedID: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, i := range children[cur] {
			t := &st.Tasks[i]
			if visited[t.ID] {
				continue
			}
			switch t.Status {
			case core.TaskDone, core.TaskFailed, core.TaskRunning:
				// 已完成/已放弃的不动；正在跑的不打断（它没有依赖未满足却跑起来的正常路径，
				// 只有手工改库才会出现，保守跳过）。
				continue
			}
			visited[t.ID] = true
			reason := fmt.Sprintf("依赖任务失败：%s", cur)
			if rootReason != "" {
				reason = fmt.Sprintf("依赖任务失败：%s（%s）", cur, rootReason)
			}
			t.Status = core.TaskFailed
			t.FailureReason = reason
			t.Reason = reason
			t.NextRetryAt = nil
			t.NeedsManual = true
			t.ManualReason = reason
			out = append(out, Failure{ID: t.ID, Title: t.Title, Reason: reason})
			queue = append(queue, t.ID)
		}
	}
	return out
}

// ---------- DAG 状态快照（GET /api/dag 与 /api/state 用） ----------

// Node 是 DAG 里的一个任务节点。
type Node struct {
	ID     string          `json:"id"`
	Title  string          `json:"title"`
	Status core.TaskStatus `json:"status"`
	// Kind 是任务类型（保留给前端分组用）。
	Kind      string   `json:"kind,omitempty"`
	DependsOn []string `json:"dependsOn,omitempty"`
	// WaitingOn 是还没完成的前驱；FailedDeps 是已经失败的前驱。
	WaitingOn  []string `json:"waitingOn,omitempty"`
	FailedDeps []string `json:"failedDeps,omitempty"`
	// Ready 表示「现在 acquire 能通过 DAG 闸门」：依赖全部满足 **且** 状态是
	// approved。pending（等批准）、preempted、running、done 都不算 ready。
	Ready bool `json:"ready"`
	// State 是依赖/状态维度的可读状态：
	// failed / waiting / pending / preempted / running / done / retry_wait / ready。
	State string `json:"state"`
	// Attempts / MaxAttempts / NextRetryAt 是重试策略现状。
	Attempts    int        `json:"attempts,omitempty"`
	MaxAttempts int        `json:"maxAttempts,omitempty"`
	NextRetryAt *core.Time `json:"nextRetryAt,omitempty"`
}

// Edge 是 DAG 的一条依赖边（from 是前驱，to 是后继）。
type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Status 是 DAG 整体状态快照。
type Status struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	// Order 是稳定拓扑序（前驱在前）；有环时只含能排序的部分。
	Order []string `json:"order"`
	// Running 是当前运行任务数（租约数），MaxConcurrent 是设置里的上限（0=不限）。
	Running       int `json:"running"`
	MaxConcurrent int `json:"maxConcurrent"`
	// Cycles 是脏数据里检测到的环（正常应为空）。
	Cycles [][]string `json:"cycles,omitempty"`
	// Failed 是 failed 任务 id（界面用来标红）。
	Failed []string `json:"failed,omitempty"`
}

// Snapshot 组装 DAG 状态（纯读，不修改 state；不读时钟 —— 需要「重试是否到点」的
// 调用方自己拿 now 与 NextRetryAt 比）。
func Snapshot(st *core.State) Status {
	out := Status{Nodes: []Node{}, Edges: []Edge{}, Order: []string{}}
	if st == nil {
		return out
	}
	out.Running = RunningCount(st)
	out.MaxConcurrent = st.Settings.MaxConcurrentTasks
	for i := range st.Tasks {
		t := &st.Tasks[i]
		ds := DependenciesMet(st, t)
		// Ready 只对「依赖满足 + 状态 approved」为真：pending 还要人批准，
		// preempted/running/done 也不能再 acquire —— 界面/脚本看到 ready 才该取任务。
		ready := ds.Ready && t.Status == core.TaskApproved
		node := Node{
			ID:          t.ID,
			Title:       t.Title,
			Status:      t.Status,
			Kind:        t.Kind,
			DependsOn:   t.DependsOn,
			WaitingOn:   ds.WaitingOn,
			FailedDeps:  ds.Failed,
			Ready:       ready,
			Attempts:    t.Attempts,
			MaxAttempts: t.MaxAttempts,
			NextRetryAt: t.NextRetryAt,
		}
		switch {
		case t.Status == core.TaskFailed || len(ds.Failed) > 0:
			node.State = "failed"
			out.Failed = append(out.Failed, t.ID)
		case !ds.Ready:
			node.State = "waiting"
		case t.Status == core.TaskPending:
			node.State = "pending" // 依赖满足但等人工批准
		case t.Status == core.TaskPreempted:
			node.State = "preempted"
		case t.Status == core.TaskRunning:
			node.State = "running"
		case t.Status == core.TaskDone:
			node.State = "done"
		case t.Status == core.TaskExpired:
			node.State = "expired"
		case t.NextRetryAt != nil:
			node.State = "retry_wait"
		case ready:
			node.State = "ready"
		default:
			node.State = string(t.Status) // 兜底：未知/新增状态原样输出
		}
		out.Nodes = append(out.Nodes, node)
		for _, dep := range t.DependsOn {
			if FindTask(st.Tasks, dep) == nil {
				continue
			}
			out.Edges = append(out.Edges, Edge{From: dep, To: t.ID})
		}
	}
	out.Order, _ = TopoOrder(st.Tasks)
	out.Cycles = Cycles(st.Tasks)
	return out
}
