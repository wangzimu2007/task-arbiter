// Package preempt —— T22 抢占阶段 2：进程树归属校验与强制终止计划。
//
// 阶段 2 的边界（与阶段 1 一起构成完整抢占语义）：
//   - 只对**上报过进程树**的租约允许强杀：没有上报（老 wrapper / 手工脚本）时
//     无法证明进程属于该租约，一律不杀；
//   - 归属校验以「根进程的启动时间 + 父进程链」为核心：PID 会被 Windows 复用，
//     只凭 PID 可能误杀；根进程必须在上报之前就已存在、上报里带 StartedAt 时还要与
//     实测吻合；租约记录了 holderPid（wrap-task 自身）时，根进程还必须是它的后代；
//   - 保护名单（RustDesk / ToDesk / Tailscale 等）与系统关键进程**绝不终止**：
//     命中即整单拒绝，不做「杀一半」；
//   - 本文件是**纯函数**：进程快照、保护名单、时间都由调用方传入，不枚举真实进程、
//     不调用 TerminateProcess。真正的执行在 internal/procctl 与 API 层。
package preempt

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ProcInfo 是一个进程的只读快照（由 internal/procctl 枚举，测试用假数据）。
//
// ParentPID 是进程创建时记录的父进程 PID（Windows Toolhelp 的 th32ParentProcessID），
// 用来在「根进程已确认身份」之后重建整棵子树。
type ProcInfo struct {
	PID       int
	ParentPID int
	Name      string
	StartedAt time.Time
}

// Controller 是进程枚举/终止的抽象。
//
// 生产实现见 internal/procctl（Windows：Toolhelp 快照 + TerminateProcess）；
// 测试用假实现，**绝不能**在单测里杀真实进程。
type Controller interface {
	// Processes 返回当前全量进程快照（失败/超时/不完整时必须返回 error，调用方不得强杀）。
	Processes() ([]ProcInfo, error)
	// Terminate 在确认目标仍是计划里的那个进程（PID + 启动时间）后强制终止；
	// 身份未知/不符/进程已不在时必须返回 error，调用方按失败处理（R1-13）。
	Terminate(target ProcInfo) error
}

// 归属校验参数。启动时间容差取 2s：FILETIME 转换与两次采样之间会有毫秒级差异，
// 但同一进程的创建时间不会变，2s 足够吸收采样抖动，又远小于正常 PID 复用间隔。
const (
	ProcessStartTolerance = 2 * time.Second
	// maxTreeDepth / maxTreeNodes 防止异常快照（父 PID 成环/超大树）把遍历拖死。
	maxTreeDepth = 64
	maxTreeNodes = 1024
	// MaxServerTreeChildren 是服务端自行枚举进程树时最多收录的子进程数：超过就截断
	// 并在报告里标记 Truncated（防异常快照把状态/响应灌爆）。
	MaxServerTreeChildren = 500
	// LeaseStartTolerance 是「根进程启动时间必须落在本次租约窗口内」的容差：
	// 根启动时间 >= 租约 acquiredAt - 5s（允许 acquire 与 Start-Process 之间的毫秒级
	// 颠倒/时钟抖动），且 <= now。早于这个窗口的进程不可能是本次运行启动的。
	LeaseStartTolerance = 5 * time.Second
)

// 强制终止计划的错误分类。API 层据此返回不同的 4xx 错误码与说明。
var (
	// ErrProcessReportMissing 表示租约没有进程树上报 —— 无法确认归属，不杀。
	ErrProcessReportMissing = errors.New("没有进程树上报，无法确认进程归属")
	// ErrProcessReportInvalid 表示上报内容不合法（根 PID/时间缺失）。
	ErrProcessReportInvalid = errors.New("进程树上报无效")
	// ErrRootNotOwned 表示根进程与上报不符（PID 已复用或任务确实结束了）。
	ErrRootNotOwned = errors.New("根进程已不属于该租约（PID 复用或启动时间不符）")
	// ErrNoLiveProcess 表示上报的进程树里已经没有存活进程（无需强杀）。
	ErrNoLiveProcess = errors.New("上报的进程树里没有存活进程")
	// ErrRootNotFound 表示进程快照里没有这个根 PID（进程已退出或 PID 不存在）。
	ErrRootNotFound = errors.New("根进程不在当前进程快照里（已退出或 PID 不存在）")
	// ErrHolderUnknown 表示租约没有记录调用方 PID（holderPid）：无法证明进程归属，
	// 上报/强杀一律拒绝（fail-closed，绝不把「未知」当成「通过」）。
	ErrHolderUnknown = errors.New("租约没有记录调用方进程 PID（holderPid 未知），无法证明进程归属")
	// ErrRootNotDescendant 表示根进程不是 holderPid 本身/后代（客户端上报了别人的进程树）。
	ErrRootNotDescendant = errors.New("根进程不是租约调用方（holderPid）本身或其后代，拒绝记录/终止")
	// ErrProcessIdentityUnknown 表示存活进程缺少创建时间等身份信息，无法确认它是否
	// 属于本租约/本进程树（R1-13/14）。与「确认不归属」（启动时间明确不符 → Rejected）
	// 区分：未知必须整单拒绝并保留租约，不能只列 Rejected 后宣告整树成功。
	ErrProcessIdentityUnknown = errors.New("存活进程身份未知（缺少创建时间或父子关系不可信），无法确认归属")
)

// ProcessTree 是服务端从**真实进程快照**枚举出的「本次运行进程树」（P1-2）。
//
// 客户端上报的 children 只作兼容保留、一律不信任：服务端只接受 rootPID +
// rootStartedAt，用 PPID 关系自己重建子树，避免伪造 PID 树去强杀无关进程。
type ProcessTree struct {
	// Root 是根进程的实测快照（名称/启动时间都以服务端枚举为准）。
	Root ProcInfo
	// Children 是子树里的子进程（BFS 顺序、按父进程分组内 PID 升序），不含根。
	Children []ProcInfo
	// Total 是枚举到的子树节点数（含根；截断时仍继续计数）。
	Total int
	// Truncated 表示子进程数超过上限、只保留了前 MaxServerTreeChildren 个。
	Truncated bool
}

// BuildProcessTree 从全量进程快照里以 rootPID 为根重建子树（PPID 关系，BFS）。
//
// 规则：
//   - rootPID <= 0 → ErrProcessReportInvalid；快照里没有根 → ErrRootNotFound；
//   - 最多收录 max 个子进程（<=0 用 MaxServerTreeChildren），到达上限后继续计数但
//     不再收录，并置 Truncated=true；
//   - 同一 PID 只出现一次；父 PID 成环/深度超限时停止，不会死循环；
//   - 输出顺序稳定（同一父进程的子节点按 PID 升序），便于测试与审计复现。
func BuildProcessTree(procs []ProcInfo, rootPID, max int) (ProcessTree, error) {
	if rootPID <= 0 {
		return ProcessTree{}, ErrProcessReportInvalid
	}
	if max <= 0 {
		max = MaxServerTreeChildren
	}
	byPID := make(map[int]ProcInfo, len(procs))
	children := make(map[int][]int, len(procs))
	for _, p := range procs {
		if p.PID <= 0 {
			continue
		}
		byPID[p.PID] = p
		if p.ParentPID > 0 && p.ParentPID != p.PID {
			children[p.ParentPID] = append(children[p.ParentPID], p.PID)
		}
	}
	root, ok := byPID[rootPID]
	if !ok {
		return ProcessTree{}, ErrRootNotFound
	}
	for _, pids := range children {
		sort.Ints(pids)
	}

	tree := ProcessTree{Root: root, Total: 1}
	type node struct {
		pid   int
		depth int
	}
	queue := []node{{rootPID, 0}}
	visited := map[int]bool{rootPID: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= maxTreeDepth {
			continue
		}
		for _, pid := range children[cur.pid] {
			if visited[pid] {
				continue
			}
			visited[pid] = true
			p := byPID[pid]
			// R1-13：上报建树时排除时序矛盾的父子关系（子早于父 = 旧父子关系/PID 复用）
			// 及其后代；它们不得进入上报/后续强杀目标。后代在 BFS 中不会被访问到。
			parent := byPID[cur.pid]
			if !p.StartedAt.IsZero() && !parent.StartedAt.IsZero() && p.StartedAt.Before(parent.StartedAt) {
				continue
			}
			tree.Total++
			if len(tree.Children) < max {
				tree.Children = append(tree.Children, p)
			} else {
				tree.Truncated = true
			}
			queue = append(queue, node{pid: pid, depth: cur.depth + 1})
		}
	}
	return tree, nil
}

// ProtectedError 表示进程树里命中保护名单/系统关键进程调用方不能强杀。
//
// 单独定义类型是为了让 API 把「具体命中了哪些进程」原样返回给界面，
// 而不是只回一句「被保护」。
type ProtectedError struct {
	Procs []ProcInfo
}

func (e *ProtectedError) Error() string {
	names := make([]string, 0, len(e.Procs))
	for _, p := range e.Procs {
		names = append(names, fmt.Sprintf("%s(%d)", p.Name, p.PID))
	}
	return "进程命中保护名单/系统关键进程，绝不终止：" + strings.Join(names, "、")
}

// criticalProcessNames 是**永远不杀**的系统关键进程名（小写、含 .exe）。
//
// 保护名单是用户可改的；这一层是代码兜底：这些进程属于操作系统/桌面外壳，
// 即使有人把它们从保护名单删掉、或上报里混进来，也不能让抢占把系统杀崩。
var criticalProcessNames = map[string]bool{
	"system":                      true,
	"system idle process":         true,
	"registry":                    true,
	"smss.exe":                    true,
	"csrss.exe":                   true,
	"wininit.exe":                 true,
	"services.exe":                true,
	"lsass.exe":                   true,
	"winlogon.exe":                true,
	"explorer.exe":                true,
	"dwm.exe":                     true,
	"svchost.exe":                 true,
	"fontdrvhost.exe":             true,
	"sihost.exe":                  true,
	"taskhostw.exe":               true,
	"runtimebroker.exe":           true,
	"ctfmon.exe":                  true,
	"searchhost.exe":              true,
	"startmenuexperiencehost.exe": true,
	"shellexperiencehost.exe":     true,
}

// Plan 是一次强制终止的执行计划。
type Plan struct {
	// Targets 是**实际会被终止**的进程：子进程/孙进程在前，根进程最后。
	Targets []ProcInfo
	// Rejected 是上报里被拒绝的进程（启动时间不符 → 可能是 PID 复用），
	// 它们不会被终止；数量非 0 时说明上报的进程树已经有变化。
	Rejected []core.ProcessRef
	// Report 是本次校验依赖的上报事实（API 会原样写进中断快照）。
	Report *core.ProcessReport
}

// PlanForceKill 校验「上报的进程树」与「当前真实进程快照」的一致性并生成终止计划。
//
// 校验规则：
//  1. 没有上报 / 上报缺根 PID / 缺上报时间 → 拒绝（无法确认归属）；
//  2. 根进程仍存活时：上报带 StartedAt 就必须与实测吻合；没带则要求实测启动时间
//     不晚于上报时间（晚于 = 上报后才创建的新进程，不可能是当时那个根进程）；
//  3. 根进程已退出时：只处理上报里仍存活、且通过上述启动时间校验的子进程；
//  4. 根进程仍在时，用父 PID 重建整棵子树，子树里的进程都算该租约的（包括上报后
//     新起的孙进程）；
//  5. 命中保护名单/系统关键进程 → 整单拒绝（不杀一半）；
//  6. 一个存活目标都没有 → ErrNoLiveProcess（调用方按「已退出」处理，不假装杀过）。
//
// procs 是当前系统进程快照；selfPID 是本进程 PID（绝不终止自己）；
// wrapperPID 是租约上的 holderPid（调用方进程 PID）：
//   - **必须 > 0**（T22 加固：以前 0 会跳过父链校验，等于客户端说了算；现在未知即拒绝）；
//   - 根进程必须就是它、或是它的后代 —— 这样「属于该租约」由操作系统父进程链证明，
//     而不是由客户端上报的内容决定。
func PlanForceKill(report *core.ProcessReport, procs []ProcInfo, protected []core.Protected, selfPID, wrapperPID int) (Plan, error) {
	if wrapperPID <= 0 {
		return Plan{}, ErrHolderUnknown
	}
	if report == nil {
		return Plan{}, ErrProcessReportMissing
	}
	if report.Root.PID <= 0 || report.ReportedAt.Std().IsZero() {
		return Plan{}, ErrProcessReportInvalid
	}

	byPID := make(map[int]ProcInfo, len(procs))
	children := make(map[int][]int, len(procs))
	for _, p := range procs {
		if p.PID <= 0 || p.PID == selfPID {
			continue
		}
		byPID[p.PID] = p
		if p.ParentPID > 0 && p.ParentPID != p.PID {
			children[p.ParentPID] = append(children[p.ParentPID], p.PID)
		}
	}

	reportedAt := report.ReportedAt.Std()

	// ---- 1) 根进程身份校验 ----
	plan := Plan{Report: report}
	seen := make(map[int]bool, len(report.Children)+8)
	// markOldSubtree 把「旧父子关系」节点的当前后代全部标记为已见 + Rejected：
	// 它们不能经上报回填（历史报告仍可能列出旧子树的孙节点）进入终止目标。
	// 后代缺创建时间 → 无法确认归属，整单拒绝并保留租约（R1-13/14）。
	markOldSubtree := func(root int) error {
		queue := append([]int(nil), children[root]...)
		blocked := map[int]bool{root: true}
		for len(queue) > 0 {
			pid := queue[0]
			queue = queue[1:]
			if blocked[pid] || pid <= 4 || pid == report.Root.PID || pid == selfPID {
				continue
			}
			blocked[pid] = true
			p, ok := byPID[pid]
			if !ok {
				continue
			}
			if p.StartedAt.IsZero() {
				return fmt.Errorf("%w: old-subtree pid=%d", ErrProcessIdentityUnknown, pid)
			}
			if !seen[pid] {
				seen[pid] = true
				plan.Rejected = append(plan.Rejected, procRefOf(p))
			}
			queue = append(queue, children[pid]...)
		}
		return nil
	}
	rootLive := false
	if root, ok := byPID[report.Root.PID]; ok {
		if err := checkProcessOwned(&report.Root, root, reportedAt); err != nil {
			if errors.Is(err, ErrProcessIdentityUnknown) {
				return Plan{}, fmt.Errorf("%w: root pid=%d", ErrProcessIdentityUnknown, root.PID)
			}
			return Plan{}, ErrRootNotOwned
		}
		// 根进程必须是 holderPid 本身或其后代：否则（例如客户端上报了别人的 PID）
		// 即使启动时间对得上也不允许强杀。
		if !isDescendantOf(report.Root.PID, wrapperPID, byPID) {
			return Plan{}, ErrRootNotDescendant
		}
		rootLive = true
	}

	// ---- 2) 根进程仍存活：用父 PID 重建子树 ----
	//
	// 子进程按「深度从深到浅」排，保证先杀孙进程、再杀子进程、最后杀根；
	// 根进程最后单独追加（见下面第 5 步）。
	type depthProc struct {
		ProcInfo
		depth int
	}
	var treeTargets []depthProc
	if rootLive {
		queue := []struct {
			pid   int
			depth int
		}{{report.Root.PID, 0}}
		visited := map[int]bool{report.Root.PID: true}
		for len(queue) > 0 && len(treeTargets) < maxTreeNodes {
			cur := queue[0]
			queue = queue[1:]
			if cur.depth >= maxTreeDepth {
				continue
			}
			for _, pid := range children[cur.pid] {
				if visited[pid] {
					continue
				}
				p, ok := byPID[pid]
				if !ok || p.PID == selfPID || p.PID <= 4 {
					continue
				}
				visited[pid] = true
				// R1-13：重建子树时校验父子关系可信度。子进程缺创建时间 → 身份未知
				// （整单拒绝、保留租约）；子进程早于父进程创建 → 旧父子关系/PID 复用，
				// 不可能是当前父进程的子进程 → 仅拒绝、不杀（确认不归属）。
				if p.StartedAt.IsZero() {
					return Plan{}, fmt.Errorf("%w: child pid=%d", ErrProcessIdentityUnknown, p.PID)
				}
				parent := byPID[cur.pid]
				if parent.StartedAt.IsZero() {
					return Plan{}, fmt.Errorf("%w: parent pid=%d", ErrProcessIdentityUnknown, cur.pid)
				}
				seen[pid] = true
				if p.StartedAt.Before(parent.StartedAt) {
					plan.Rejected = append(plan.Rejected, procRefOf(p))
					if err := markOldSubtree(pid); err != nil {
						return Plan{}, err
					}
					continue
				}
				treeTargets = append(treeTargets, depthProc{ProcInfo: p, depth: cur.depth + 1})
				queue = append(queue, struct {
					pid   int
					depth int
				}{pid, cur.depth + 1})
			}
		}
	}

	// ---- 3) 上报的子进程：存活且通过启动时间/父子链校验的并入计划 ----
	// 历史报告（新上报已由 BuildProcessTree 排除旧父子关系）可能仍含旧子树：逐条沿
	// 当前 PPID 链核验它是否仍挂在可信根下；子早于父/祖先早于根 = 旧父子关系 → 仅拒绝；
	// 链断/时间未知 = 归属无法确认 → 整单拒绝并保留租约（R1-13/14）。
	rootRefStart := time.Time{}
	if report.Root.StartedAt != nil {
		rootRefStart = report.Root.StartedAt.Std()
	}
	var reportTargets []ProcInfo
	for i := range report.Children {
		ref := report.Children[i]
		if ref.PID <= 0 || ref.PID == report.Root.PID || ref.PID == selfPID {
			continue
		}
		live, ok := byPID[ref.PID]
		if !ok {
			continue // 已经退出：不需要杀
		}
		if seen[ref.PID] {
			continue // 已在子树里 / 已因旧父子关系被排除
		}
		if err := checkProcessOwned(&ref, live, reportedAt); err != nil {
			if errors.Is(err, ErrProcessIdentityUnknown) {
				return Plan{}, fmt.Errorf("%w: report child pid=%d", ErrProcessIdentityUnknown, live.PID)
			}
			// 启动时间明确不符 = 确认不是上报里的那个进程（PID 复用）→ 仅拒绝。
			plan.Rejected = append(plan.Rejected, ref)
			continue
		}
		old, unknown := reportLineageOld(live, report.Root.PID, rootRefStart, byPID)
		if old {
			plan.Rejected = append(plan.Rejected, ref)
			continue
		}
		if unknown {
			return Plan{}, fmt.Errorf("%w: report child pid=%d 无法确认到根的父子链", ErrProcessIdentityUnknown, live.PID)
		}
		seen[ref.PID] = true
		reportTargets = append(reportTargets, live)
	}

	// ---- 4) 保护名单 + 系统关键进程：命中即整单拒绝 ----
	var candidates []ProcInfo
	for _, tp := range treeTargets {
		candidates = append(candidates, tp.ProcInfo)
	}
	candidates = append(candidates, reportTargets...)
	rootInfo, rootPresent := byPID[report.Root.PID]
	if rootPresent {
		candidates = append(candidates, rootInfo)
	}
	if len(candidates) == 0 {
		return Plan{}, ErrNoLiveProcess
	}
	var protectedHits []ProcInfo
	for _, p := range candidates {
		if IsProtectedProc(protected, p.Name) || IsCriticalProc(p.Name) {
			protectedHits = append(protectedHits, p)
		}
	}
	if len(protectedHits) > 0 {
		return Plan{}, &ProtectedError{Procs: protectedHits}
	}

	// ---- 5) 终止顺序：深层子进程先杀 → 浅层子进程 → 根进程最后 ----
	sort.SliceStable(treeTargets, func(i, j int) bool {
		if treeTargets[i].depth != treeTargets[j].depth {
			return treeTargets[i].depth > treeTargets[j].depth
		}
		return treeTargets[i].PID < treeTargets[j].PID
	})
	for _, tp := range treeTargets {
		plan.Targets = append(plan.Targets, tp.ProcInfo)
	}
	plan.Targets = append(plan.Targets, reportTargets...)
	if rootPresent {
		plan.Targets = append(plan.Targets, rootInfo)
	}
	return plan, nil
}

// procRefOf 把实测 ProcInfo 转成可落库的 ProcessRef（用于 Rejected 明细）。
func procRefOf(p ProcInfo) core.ProcessRef {
	ref := core.ProcessRef{PID: p.PID, Name: p.Name}
	if !p.StartedAt.IsZero() {
		t := core.TimeOf(p.StartedAt)
		ref.StartedAt = &t
	}
	return ref
}

// reportLineageOld 沿当前进程快照的 PPID 链核验一个存活上报子进程与上报根的关系：
//   - old=true：链上出现「子早于父」或某祖先早于根（旧父子关系/PID 复用）→ 仅拒绝；
//   - unknown=true：链断/缺创建时间/到根时间未知 → 归属无法确认（调用方整单拒绝并保留租约）；
//   - 两者皆 false：链到达上报根且各段启动时间不早于父 → 可信。
//
// 根可能已退出（不在 byPID），因此到达根用「父 PID == 根 PID」判定，根创建时间取上报值。
func reportLineageOld(live ProcInfo, rootPID int, rootStart time.Time, byPID map[int]ProcInfo) (old, unknown bool) {
	cur := live
	for depth := 0; depth <= maxTreeDepth; depth++ {
		if cur.PID == rootPID {
			return false, false
		}
		ppid := cur.ParentPID
		if ppid <= 0 || ppid == cur.PID {
			return false, true
		}
		if ppid == rootPID {
			if cur.StartedAt.IsZero() || rootStart.IsZero() {
				return false, true
			}
			if cur.StartedAt.Before(rootStart) {
				return true, false
			}
			// R1-13 同秒精度：历史报告的根创建时间经 JSON 落库只保留整秒；若子进程
			// 与根落在同一秒（截断后相等），无法区分“旧子先于根（如 100ms vs 900ms）”
			// 还是“合法子晚于根（如 950ms vs 900ms）”。误杀风险优先 → 归属未知，
			// 整单拒绝并保留租约；下一整秒及以后的合法孤儿仍按常规回填。
			if cur.StartedAt.Truncate(time.Second).Equal(rootStart.Truncate(time.Second)) {
				return false, true
			}
			return false, false
		}
		parent, ok := byPID[ppid]
		if !ok {
			return false, true
		}
		if cur.StartedAt.IsZero() || parent.StartedAt.IsZero() {
			return false, true
		}
		if cur.StartedAt.Before(parent.StartedAt) {
			return true, false
		}
		cur = parent
	}
	return false, true
}

// checkProcessOwned 校验一个上报引用与实测进程是否同一个进程。
//
// 规则见 PlanForceKill 注释 2/3：有上报启动时间就比对；没有则用「实测启动时间必须
// 不晚于上报时间」挡住 PID 复用（复用的进程一定在上报之后才创建）。
//
// R1-14：读不到实测创建时间时返回 ErrProcessIdentityUnknown（未知），调用方必须
// 整单拒绝并保留租约；启动时间明确不符才返回普通错误（确认不归属 → Rejected）。
func checkProcessOwned(ref *core.ProcessRef, live ProcInfo, reportedAt time.Time) error {
	if ref.StartedAt != nil && !ref.StartedAt.Std().IsZero() {
		if live.StartedAt.IsZero() {
			return fmt.Errorf("%w: pid=%d 读不到实测启动时间", ErrProcessIdentityUnknown, live.PID)
		}
		diff := live.StartedAt.Sub(ref.StartedAt.Std())
		if diff < 0 {
			diff = -diff
		}
		if diff > ProcessStartTolerance {
			return errors.New("启动时间与上报不符")
		}
		return nil
	}
	// 没报启动时间：只要求实测进程在上报前就已存在。
	if live.StartedAt.IsZero() {
		return fmt.Errorf("%w: pid=%d 读不到实测启动时间", ErrProcessIdentityUnknown, live.PID)
	}
	if live.StartedAt.After(reportedAt.Add(ProcessStartTolerance)) {
		return errors.New("实测启动时间晚于上报时间（PID 复用）")
	}
	return nil
}

// isDescendantOf 判断 pid 是否就是 wrapperPID 本身、或它的后代（沿父进程链，带深度上限）。
//
// wrapperPID = 租约上的 holderPid（调用方进程）。这条校验把「进程属于该租约」
// 从「客户端说了算」变成「操作系统父进程链说了算」：即使客户端上报了别人的 PID、
// 启动时间也能伪造（省略上报时间时只要求早于上报），父进程链也对不上 holder。
//
// wrapperPID <= 0 一律返回 false（fail-closed）：调用方必须先拒绝「holder 未知」，
// 绝不能把「没记录」当成「通过」（T22 加固前的漏洞就是这句 if 返回 true）。
func isDescendantOf(pid, wrapperPID int, byPID map[int]ProcInfo) bool {
	if wrapperPID <= 0 || pid <= 0 {
		return false
	}
	cur := pid
	for depth := 0; depth <= maxTreeDepth; depth++ {
		if cur == wrapperPID {
			return true
		}
		p, ok := byPID[cur]
		if !ok || p.ParentPID <= 0 || p.ParentPID == cur {
			return false
		}
		cur = p.ParentPID
	}
	return false
}

// IsSelfOrDescendant 判断 pid 是否就是 ancestor 本身、或它的后代（T22 加固：API 层用）。
//
// 与 PlanForceKill 内部是同一套判据（父进程链 + 深度上限 + 防环），单独导出给
// /api/processes 做「rootPid 必须是 holderPid 本身/后代」的校验。任一侧 <= 0 返回
// false（未知即拒绝）。
func IsSelfOrDescendant(procs []ProcInfo, pid, ancestor int) bool {
	if pid <= 0 || ancestor <= 0 {
		return false
	}
	byPID := make(map[int]ProcInfo, len(procs))
	for _, p := range procs {
		if p.PID > 0 {
			byPID[p.PID] = p
		}
	}
	return isDescendantOf(pid, ancestor, byPID)
}

// IsProtectedProc 判断进程名是否命中保护名单（只算 enabled，包含匹配、不区分大小写）。
//
// 与 internal/api/admin.IsProtected 同口径；这里不 import admin（领域包不能反向
// 依赖 HTTP 层），进程树校验只拿得到进程名，因此只看 Name。
func IsProtectedProc(entries []core.Protected, procName string) bool {
	name := strings.ToLower(strings.TrimSpace(procName))
	if name == "" {
		return false
	}
	for _, p := range entries {
		if !p.Enabled {
			continue
		}
		m := strings.ToLower(strings.TrimSpace(p.Match))
		if m == "" {
			continue
		}
		if strings.Contains(name, m) {
			return true
		}
	}
	return false
}

// IsCriticalProc 判断进程名是否在系统关键进程兜底名单里。
func IsCriticalProc(procName string) bool {
	name := strings.ToLower(strings.TrimSpace(procName))
	if name == "" {
		return false
	}
	return criticalProcessNames[name]
}

// KillForbiddenReason 返回「这个任务绝不能被强制终止」的原因；空串 = 允许。
//
// 签到 / 游戏 / 手动 / P-1 是阶段 1 就有的不可让路边界；阶段 2 的强制终止在这一层
// 之上再加一道：**持有者自己**是这些类型时，即使 P-1 请求方确认过也不杀
// （P-1 绝不杀是硬红线；签到/游戏是用户不可中断的活动）。
//
// 注意：needsManual=true 不算禁止 —— 它恰恰是「宽限期已过、需要强杀」的对象。
func KillForbiddenReason(t *core.Task) string {
	if t == nil {
		return "任务不存在"
	}
	if core.PriorityRank(t.Priority) < 0 {
		return "P-1 任务（人工钦定最高档，绝不终止）"
	}
	if t.Manual {
		return "手动任务"
	}
	k := strings.ToLower(strings.TrimSpace(t.Kind))
	if k == "signin" || k == "game" {
		return "签到/游戏任务"
	}
	if strings.Contains(t.Title, "签到") {
		return "签到类任务"
	}
	return ""
}

// IsPinnedP1 判断任务是否是人工钉住的 P-1（强杀的发起方必须满足）。
//
// P-1 只能由人显式设置（T20 契约：机器分永远产不出 P-1），所以直接看显式优先级
// 字段即可，不需要重算机器分与生效档位。
func IsPinnedP1(t *core.Task) bool {
	return t != nil && core.PriorityRank(t.Priority) < 0
}
