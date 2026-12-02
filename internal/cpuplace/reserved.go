package cpuplace

import (
	"fmt"
	"strings"
)

// 用户预留核心的语义（T46）：
//
//   - Settings.CPUReservedCores 里是**逻辑核编号**（与 /api/state 的 cores[].index、
//     每核采样下标、亲和性掩码位一致）；
//   - 默认按物理核预留：勾选逻辑核 N，则 N 所在物理核的全部 SMT 兄弟一起预留
//     （用户想要的是「这个核别给我用」，而不是「只留一个线程别用」）；
//   - Settings.CPUReservedThreads=true 是高级配置：只预留勾选的那一个逻辑线程；
//   - 预留核**永不**出现在放置建议里，自动绑定也永不包含它们；
//   - 不允许把全部可用核都预留掉：至少留 1 个可用且未预留的逻辑核。
//
// 校验与展开都放在本包，保证「保存设置」与「读设置」用同一套语义。

// ValidateReserved 校验用户预留核并返回展开后的预留集合（逻辑核序号 → true）。
//
// 返回的错误是给人看的中文说明，API 直接放进 400 invalid_param。
func ValidateReserved(topo Topology, selected []int, threadsOnly bool) (map[int]bool, error) {
	byIndex := make(map[int]LogicalCore, len(topo.Cores))
	for _, c := range topo.Cores {
		byIndex[c.Index] = c
	}
	if len(topo.Cores) == 0 {
		return nil, fmt.Errorf("CPU 拓扑未知，无法校验预留核（先确认服务能探测到处理器信息）")
	}
	bad := make([]string, 0, 2)
	seen := make(map[int]bool, len(selected))
	unique := make([]int, 0, len(selected))
	for _, idx := range selected {
		if _, ok := byIndex[idx]; !ok {
			bad = append(bad, fmt.Sprintf("%d（不存在）", idx))
			continue
		}
		if seen[idx] {
			continue
		}
		seen[idx] = true
		unique = append(unique, idx)
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("预留核编号无效：%s；合法范围 0..%d",
			strings.Join(bad, "、"), len(topo.Cores)-1)
	}

	reserved := make(map[int]bool, len(unique))
	for _, idx := range unique {
		reserved[idx] = true
		if threadsOnly {
			continue
		}
		for _, sib := range byIndex[idx].Siblings {
			reserved[sib] = true
		}
	}

	// 至少留一个可用核给调度：把「可用且未预留」的核数出来。
	leftForScheduler := 0
	for _, c := range topo.Cores {
		if c.Usable && !reserved[c.Index] {
			leftForScheduler++
		}
	}
	if leftForScheduler == 0 {
		return nil, fmt.Errorf("不能预留全部可用核：至少留 1 个可用核给调度（可预留 0..%d 个，且不要让剩余为 0）",
			len(topo.Cores)-1)
	}
	return reserved, nil
}

// EffectiveReserved 按尽力而为的方式展开预留核（读路径用：不因历史脏数据报错）。
//
// 与 ValidateReserved 的区别：非法编号直接忽略，也不做「至少留一个」检查 ——
// 设置保存时已经校验过，读路径只负责把能认的核标出来，绝不让 /api/state 报错。
func EffectiveReserved(topo Topology, selected []int, threadsOnly bool) map[int]bool {
	byIndex := make(map[int]LogicalCore, len(topo.Cores))
	for _, c := range topo.Cores {
		byIndex[c.Index] = c
	}
	out := make(map[int]bool, len(selected))
	for _, idx := range selected {
		c, ok := byIndex[idx]
		if !ok {
			continue
		}
		out[idx] = true
		if threadsOnly {
			continue
		}
		for _, sib := range c.Siblings {
			out[sib] = true
		}
	}
	return out
}

// ReservedIndices 返回预留集合的升序序号列表（空集合 = []）。
func ReservedIndices(reserved map[int]bool) []int {
	out := make([]int, 0, len(reserved))
	for idx, on := range reserved {
		if on {
			out = append(out, idx)
		}
	}
	return SortIndices(out)
}
