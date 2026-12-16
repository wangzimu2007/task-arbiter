package apibase

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"runtime"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
)

// CPU 拓扑 / 放置建议 / 自动绑定（T46）。
//
// 边界（重要）：
//   - 本文件只「加事实与建议」：不修改 cpu 槽位/利用率准入语义，不拒绝任何 acquire；
//   - 用户预留核永不出现在建议/自动绑定里；
//   - 自动绑定默认关（Settings.CPUAffinityAuto=false），且只在 acquire 成功后对
//     持有进程设置一次；任何失败只记日志，绝不阻断任务。
//
// 拓扑事实由探针的可选能力提供（cpuplace.Provider）；探针不支持时退化为
// runtime.NumCPU() 的同质核，保证 /api/state 结构稳定。

// AffinitySetter 是进程亲和性设置器（注入点）。
//
// 生产由 cmd/arbiter、cmd/desktop 注入 adapters.SetProcessAffinity（Windows 实现）；
// 单测注入假实现，断言「调没调、用什么 mask 调」而不碰真实进程。
// nil = 未注入：自动绑定会跳过并记日志（不会误改任何进程）。
type AffinitySetter func(pid int, mask uint64) error

// CPUTopologyFacts 返回当前 CPU 拓扑事实。
//
// 探针实现 cpuplace.Provider 时用它（Windows 下是真实探测 + 进程内缓存）；
// 否则退化为 runtime.NumCPU() 的同质核（每个逻辑核一个物理核、无 SMT/P-E）。
func (s *Server) CPUTopologyFacts() cpuplace.Topology {
	if s.Probes != nil {
		if p, ok := s.Probes.(cpuplace.Provider); ok {
			if topo := p.CPUTopology(); len(topo.Cores) > 0 {
				return topo
			}
		}
	}
	return cpuplace.Homogeneous(runtime.NumCPU(), "runtime-fallback（探针不提供 CPU 拓扑）")
}

// EffectiveCPUStrategy 返回生效的放置策略（空/未知值退回默认 balanced-stagger）。
func (s *Server) EffectiveCPUStrategy(st *core.State) string {
	if st == nil {
		return cpuplace.DefaultStrategy
	}
	return cpuplace.NormalizeStrategy(st.Settings.CPUPlacementStrategy)
}

// CPUPlacementResult 是一次「拓扑 + 建议」的计算结果（/api/state、/api/cpu/placement
// 与 acquire 自动绑定共用，避免三处逻辑漂移）。
type CPUPlacementResult struct {
	Topology   cpuplace.Topology
	Reserved   map[int]bool
	Util       []int  // 每核占用：优先 30s 滚动平均，其次单次瞬时；nil = 无数据
	UtilSource string // "avg30s" / "instant" / "none"
	Placement  cpuplace.Placement
}

// cpuUtilForTopology 取出与拓扑顺序对齐的每核占用。
//
// 优先 CPUPerCoreAvg30s（近 30s 滚动平均）；没有时退回 CPUPerCorePct（单次采样），
// 并在 UtilSource 里如实标注（state/排障可见）。
func cpuUtilForTopology(p core.ProbeResult, cores int) ([]int, string) {
	if cores <= 0 {
		return nil, "none"
	}
	if len(p.CPUPerCoreAvg30s) >= cores {
		return p.CPUPerCoreAvg30s[:cores], "avg30s"
	}
	if len(p.CPUPerCorePct) >= cores {
		return p.CPUPerCorePct[:cores], "instant"
	}
	return nil, "none"
}

// CPUOccupiedCores 汇总「当前租约已建议/占用的核」，用于新任务尽量避开。
//
// exceptTaskID：预览某任务自己的放置时排除它自己的租约（否则会自己躲自己）。
func CPUOccupiedCores(leases []core.Lease, exceptTaskID string) []int {
	out := make([]int, 0, 8)
	for _, l := range leases {
		if exceptTaskID != "" && l.TaskID == exceptTaskID {
			continue
		}
		out = append(out, l.SuggestedCores...)
	}
	return cpuplace.SortIndices(out)
}

// TaskPlacementRequest 把任务事实转成放置请求（槽位=resources.cpu；含前台判定）。
func TaskPlacementRequest(t core.Task) cpuplace.Request {
	slots := 0
	if t.Resources != nil {
		slots = t.Resources["cpu"]
	}
	return cpuplace.Request{
		TaskID:      t.ID,
		Slots:       slots,
		Kind:        t.Kind,
		DurationMin: t.DurationMin,
		Foreground:  t.Resources["foreground"] > 0,
		Manual:      t.Manual,
	}
}

// CPUPlacement 计算某次放置建议（纯计算，不写库、不改系统状态）。
func (s *Server) CPUPlacement(st *core.State, probe core.ProbeResult, req cpuplace.Request) CPUPlacementResult {
	topo := s.CPUTopologyFacts()
	reserved := cpuplace.EffectiveReserved(topo, st.Settings.CPUReservedCores, st.Settings.CPUReservedThreads)
	util, src := cpuUtilForTopology(probe, len(topo.Cores))
	if req.Strategy == "" {
		req.Strategy = s.EffectiveCPUStrategy(st)
	}
	occupied := CPUOccupiedCores(st.Leases, req.TaskID)
	placement := cpuplace.Suggest(topo, cpuplace.Input{
		UtilPct:  util,
		Reserved: reserved,
		Occupied: occupied,
	}, req)
	return CPUPlacementResult{
		Topology:   topo,
		Reserved:   reserved,
		Util:       util,
		UtilSource: src,
		Placement:  placement,
	}
}

// CPUTopologyView 组装 /api/state.cpuTopology（只加字段，不影响任何既有语义）。
func (s *Server) CPUTopologyView(st *core.State, probe core.ProbeResult) map[string]any {
	res := s.CPUPlacement(st, probe, cpuplace.Request{Slots: 1, DurationMin: 30})
	topo := res.Topology
	util := res.Util
	utilOK := func(idx int) (int, bool) {
		if idx >= 0 && idx < len(util) {
			return util[idx], true
		}
		return 0, false
	}

	phys := make(map[int]bool, len(topo.Cores))
	cores := make([]map[string]any, 0, len(topo.Cores))
	busyTh := cpuplace.DefaultBusyThresholdPct
	for _, c := range topo.Cores {
		phys[c.PhysID] = true
		m := map[string]any{
			"index":    c.Index,
			"group":    c.Group,
			"physId":   c.PhysID,
			"coreId":   c.CoreID,
			"class":    string(c.Class),
			"siblings": orInts(c.Siblings),
			"usable":   c.Usable,
			"reserved": res.Reserved[c.Index],
		}
		reason := ""
		u, known := utilOK(c.Index)
		switch {
		case !c.Usable:
			reason = "affinity" // 进程亲和性之外
		case res.Reserved[c.Index]:
			reason = "reserved" // 用户预留核
		case known && u >= busyTh:
			reason = "busy" // 近 30s 高占用（只是建议避开的理由，不是准入判定）
		}
		m["excludedReason"] = reason
		if known {
			m["utilPctAvg30s"] = u
		} else {
			m["utilPctAvg30s"] = nil
		}
		cores = append(cores, m)
	}

	return map[string]any{
		"logicalCores":         len(topo.Cores),
		"physicalCores":        len(phys),
		"groupCount":           topo.GroupCount,
		"groups":               topo.Groups,
		"hasSmt":               topo.HasSMT,
		"hasEfficiencyClasses": topo.HasEfficiencyClasses,
		"allowedMask":          topo.AllowedMask,
		"detectedBy":           topo.Source,
		"strategy":             res.Placement.Strategy,
		"reservedCores":        cpuplace.ReservedIndices(res.Reserved),
		"reservedThreads":      st.Settings.CPUReservedThreads,
		"affinityAuto":         st.Settings.CPUAffinityAuto,
		"utilSource":           res.UtilSource,
		"cores":                cores,
		// 示例：后台任务、1 个 cpu 槽位、30 分钟（与实际任务无关，只展示当前策略的建议长什么样）。
		"placement": res.Placement,
	}
}

// orInts 保证空切片序列化成 [] 而不是 null（与 OrEmpty 同语义，但用于 int）。
func orInts(xs []int) []int {
	if xs == nil {
		return []int{}
	}
	return xs
}

// protectedTaskReason 判断任务是否命中保护名单（命中则不做自动绑定）。
//
// 保护名单原本用于「绝不关闭」的远控/隧道进程；自动绑定虽然只是限制 CPU，
// 但同样不应该碰它们，所以按任务标题/名称做保守匹配。
func protectedTaskReason(st *core.State, task core.Task) string {
	title := strings.ToLower(strings.TrimSpace(task.Title))
	if title == "" || st == nil {
		return ""
	}
	for _, p := range st.Protected {
		if !p.Enabled {
			continue
		}
		m := strings.ToLower(strings.TrimSpace(p.Match))
		if m == "" {
			continue
		}
		if strings.Contains(title, m) {
			name := p.Name
			if name == "" {
				name = p.Match
			}
			return "命中保护名单（" + name + "）"
		}
	}
	return ""
}

// ApplyCommittedAffinity 只在签发事务成功后执行。核组是可选的运行信息，
// 重新读取并校验租约后才绑定。回填失败不能把已经提交的签发改报为失败。
func (s *Server) ApplyCommittedAffinity(lease core.Lease, probe core.ProbeResult, actor string) (cpuplace.Placement, bool) {
	var placement cpuplace.Placement
	var applied bool
	err := s.Store.UpdateIf(func(st *core.State) bool {
		current := core.HolderLease(st.Leases, lease.TaskID)
		if current == nil || current.ID != lease.ID || current.HolderPID != lease.HolderPID {
			return false
		}
		for i := range st.Tasks {
			task := &st.Tasks[i]
			if task.ID == lease.TaskID && task.LeaseID == lease.ID && task.Status == core.TaskRunning {
				placement, applied = s.ApplyCPUAutoAffinity(st, *task, *current, probe, actor)
				return applied
			}
		}
		return false
	})
	if err != nil {
		log.Printf("CPU 亲和性附加操作失败（租约已签发，lease=%s applied=%t）：%v", lease.ID, applied, err)
	}
	return placement, applied
}

// ApplyCPUAutoAffinity 在 acquire 成功后尝试给持有进程绑定 CPU 亲和性。
//
// 安全闸门（全部满足才调用设置器）：
//  1. settings.cpuAffinityAuto=true（默认关）；
//  2. 放置策略不是 off，且能给出非空建议核；
//  3. 租约 holderPID>0（v1 的 wrap-task 在 acquire 时带 pid），且不是系统关键进程/
//     arbiter 自身；
//  4. 任务不占前台（前台/游戏/交互任务不限制核）、不命中保护名单；
//  5. 单处理器组（>64 逻辑核的多组机器上进程级掩码语义不同，跳过）；
//  6. 建议核全部可用且不是用户预留核；
//  7. 注入了 AffinitySetter。
//
// 设置成功：把实际核组写进租约 SuggestedCores（后续建议避开）+ 写审计事件
// cpu_affinity_applied（只含 taskId/pid/cores/mask，无敏感信息）。
// 任何失败：只记日志，返回 false，绝不阻断任务。
func (s *Server) ApplyCPUAutoAffinity(st *core.State, task core.Task, lease core.Lease, probe core.ProbeResult, actor string) (cpuplace.Placement, bool) {
	// 默认关：连放置计算都不做（生产默认路径零开销）。
	if !st.Settings.CPUAffinityAuto {
		return cpuplace.Placement{}, false
	}
	if s.AffinitySetter == nil {
		log.Printf("自动绑定跳过：未注入亲和性设置器（task=%s）", task.ID)
		return cpuplace.Placement{}, false
	}
	if lease.HolderPID <= 0 {
		log.Printf("自动绑定跳过：任务 %s 的租约没有 holderPID（acquire 请求未带 pid）", task.ID)
		return cpuplace.Placement{}, false
	}
	if lease.HolderPID == os.Getpid() || lease.HolderPID <= 4 {
		// 4 = System Idle/System；arbiter 自身也不该被限制。
		log.Printf("自动绑定跳过：holderPID=%d 是系统关键进程或 arbiter 自身（task=%s）", lease.HolderPID, task.ID)
		return cpuplace.Placement{}, false
	}
	if task.Resources != nil && task.Resources["foreground"] > 0 {
		log.Printf("自动绑定跳过：前台任务不限制 CPU（task=%s）", task.ID)
		return cpuplace.Placement{}, false
	}
	if reason := protectedTaskReason(st, task); reason != "" {
		log.Printf("自动绑定跳过：任务 %s %s", task.ID, reason)
		return cpuplace.Placement{}, false
	}

	res := s.CPUPlacement(st, probe, TaskPlacementRequest(task))
	placement := res.Placement
	if placement.Strategy == cpuplace.StrategyOff {
		log.Printf("自动绑定跳过：放置策略=off（task=%s）", task.ID)
		return placement, false
	}
	if len(placement.SuggestedCores) == 0 {
		log.Printf("自动绑定跳过：没有可用核（task=%s，理由：%s）", task.ID, strings.Join(placement.Reasons, "；"))
		return placement, false
	}
	if res.Topology.GroupCount > 1 {
		log.Printf("自动绑定跳过：多处理器组（组数=%d），进程级亲和性语义不支持（task=%s）",
			res.Topology.GroupCount, task.ID)
		return placement, false
	}
	mask, err := cpuplace.MaskUint64(placement.SuggestedCores)
	if err != nil {
		log.Printf("自动绑定跳过：%v（task=%s）", err, task.ID)
		return placement, false
	}
	// 复核：建议核必须全部可用且不是用户预留核（放置器已排除，这里再兜一层，
	// 防止以后有人改放置逻辑时绕过安全闸门）。
	for _, idx := range placement.SuggestedCores {
		usable, reserved := false, res.Reserved[idx]
		for _, c := range res.Topology.Cores {
			if c.Index == idx {
				usable = c.Usable
				break
			}
		}
		if !usable || reserved {
			log.Printf("自动绑定跳过：核 %d 不可用或是用户预留核（task=%s）", idx, task.ID)
			return placement, false
		}
	}

	if err := s.AffinitySetter(lease.HolderPID, mask); err != nil {
		log.Printf("自动绑定失败（不阻断任务）：task=%s pid=%d mask=%s err=%v",
			task.ID, lease.HolderPID, placement.Mask, err)
		return placement, false
	}

	// 实际设置成功的核组写进租约：后续放置建议会避开（「当前租约已占核」）。
	for i := range st.Leases {
		if st.Leases[i].ID == lease.ID {
			st.Leases[i].SuggestedCores = append([]int(nil), placement.SuggestedCores...)
			break
		}
	}
	detail, _ := json.Marshal(map[string]any{
		"taskId":    task.ID,
		"pid":       lease.HolderPID,
		"cores":     placement.SuggestedCores,
		"mask":      placement.Mask,
		"strategy":  placement.Strategy,
		"taskClass": string(cpuplace.Classify(TaskPlacementRequest(task))),
	})
	if err := s.Store.AppendEvent("cpu_affinity_applied", actor, string(detail),
		s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		// 审计写失败不影响绑定结果（绑定已经生效）。
		log.Printf("警告：cpu_affinity_applied 审计写入失败（绑定已生效）：%v", err)
	}
	log.Printf("自动绑定成功：task=%s pid=%d cores=%v mask=%s",
		task.ID, lease.HolderPID, placement.SuggestedCores, placement.Mask)
	return placement, true
}

// CPUPlacementHTTPBody 是 /api/cpu/placement 的响应体（只增字段，客户端可忽略多余项）。
func CPUPlacementHTTPBody(res CPUPlacementResult, req cpuplace.Request, taskID string) map[string]any {
	slots := req.Slots
	if slots < 1 {
		slots = 1
	}
	body := map[string]any{
		"ok":             true,
		"strategy":       res.Placement.Strategy,
		"suggestedCores": res.Placement.SuggestedCores,
		"mask":           res.Placement.Mask,
		"reasons":        res.Placement.Reasons,
		"confidence":     res.Placement.Confidence,
		"taskClass":      string(cpuplace.Classify(req)),
		"slots":          slots,
		"reservedCores":  cpuplace.ReservedIndices(res.Reserved),
		"utilSource":     res.UtilSource,
	}
	if taskID != "" {
		body["taskId"] = taskID
	}
	return body
}

// FormatCPUTopologyLog 返回一行拓扑摘要（启动日志/排障用）。
func FormatCPUTopologyLog(topo cpuplace.Topology) string {
	phys := make(map[int]bool, len(topo.Cores))
	pn, en := 0, 0
	for _, c := range topo.Cores {
		phys[c.PhysID] = true
		switch c.Class {
		case cpuplace.ClassP:
			pn++
		case cpuplace.ClassE:
			en++
		}
	}
	pe := "同质核"
	if topo.HasEfficiencyClasses {
		pe = fmt.Sprintf("P=%d/E=%d", pn, en)
	}
	return fmt.Sprintf("逻辑核=%d 物理核=%d SMT=%v %s 处理器组=%d allowedMask=%s（%s）",
		len(topo.Cores), len(phys), topo.HasSMT, pe, topo.GroupCount, topo.AllowedMask, topo.Source)
}
