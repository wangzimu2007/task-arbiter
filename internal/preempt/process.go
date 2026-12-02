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
	// Processes 返回当前全量进程快照（失败时返回 error，调用方不得强杀）。
	Processes() ([]ProcInfo, error)
	// Terminate 强制终止单个进程；进程已不存在时返回 error（由调用方按失败处理）。
	Terminate(pid int) error
}

// 归属校验参数。启动时间容差取 2s：FILETIME 转换与两次采样之间会有毫秒级差异，
// 但同一进程的创建时间不会变，2s 足够吸收采样抖动，又远小于正常 PID 复用间隔。
const (
	ProcessStartTolerance = 2 * time.Second
	// maxTreeDepth / maxTreeNodes 防止异常快照（父 PID 成环/超大树）把遍历拖死。
	maxTreeDepth = 64
	maxTreeNodes = 1024
	// MaxReportedChildren 是一次进程树上报允许的最大子进程数（防止接口被灌爆）。
	MaxReportedChildren = 256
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
)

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
// wrapperPID 是租约上的 holderPid（wrap-task 自身 PID，0 = 未上报）：>0 时要求
// 根进程就是它、或是它的后代 —— 这样「属于该租约」不只依赖客户端上报的内容。
func PlanForceKill(report *core.ProcessReport, procs []ProcInfo, protected []core.Protected, selfPID, wrapperPID int) (Plan, error) {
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
	rootLive := false
	if root, ok := byPID[report.Root.PID]; ok {
		if err := checkProcessOwned(&report.Root, root, reportedAt); err != nil {
			return Plan{}, ErrRootNotOwned
		}
		// 租约上记录了 wrapper PID 时，根进程必须是 wrapper 本身或其后代：
		// 否则（例如客户端上报了别人的 PID）即使启动时间对得上也不允许强杀。
		if wrapperPID > 0 && !isDescendantOf(report.Root.PID, wrapperPID, byPID) {
			return Plan{}, ErrRootNotOwned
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
				seen[pid] = true
				treeTargets = append(treeTargets, depthProc{ProcInfo: p, depth: cur.depth + 1})
				queue = append(queue, struct {
					pid   int
					depth int
				}{pid, cur.depth + 1})
			}
		}
	}

	// ---- 3) 上报的子进程：存活且通过启动时间校验的并入计划 ----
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
			continue // 已在子树里
		}
		if err := checkProcessOwned(&ref, live, reportedAt); err != nil {
			plan.Rejected = append(plan.Rejected, ref)
			continue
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

// checkProcessOwned 校验一个上报引用与实测进程是否同一个进程。
//
// 规则见 PlanForceKill 注释 2/3：有上报启动时间就比对；没有则用「实测启动时间必须
// 不晚于上报时间」挡住 PID 复用（复用的进程一定在上报之后才创建）。
func checkProcessOwned(ref *core.ProcessRef, live ProcInfo, reportedAt time.Time) error {
	if ref.StartedAt != nil && !ref.StartedAt.Std().IsZero() {
		if live.StartedAt.IsZero() {
			return errors.New("读不到实测启动时间，无法校验归属")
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
		return errors.New("读不到实测启动时间，无法排除 PID 复用")
	}
	if live.StartedAt.After(reportedAt.Add(ProcessStartTolerance)) {
		return errors.New("实测启动时间晚于上报时间（PID 复用）")
	}
	return nil
}

// isDescendantOf 判断 pid 是否就是 wrapperPID 本身、或它的后代（沿父进程链，带深度上限）。
//
// wrapperPID = 租约上的 holderPid（wrap-task 自身）。这条校验把「进程属于该租约」
// 从「客户端说了算」变成「操作系统父进程链说了算」：即使客户端上报了别人的 PID、
// 启动时间也能伪造（省略上报时间时只要求早于上报），父进程链也对不上 wrapper。
func isDescendantOf(pid, wrapperPID int, byPID map[int]ProcInfo) bool {
	if wrapperPID <= 0 {
		return true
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
