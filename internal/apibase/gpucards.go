package apibase

import (
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/gpucards"
)

// GPUCardModelWithProbe 返回本机的按卡资源模型（T49）。
//
// 输入用调用方已经采过的那份探针（/api/state 与 acquire 都有自己的 probe），
// 避免在请求路径上重复查询；探针缺失时按零值处理（核显预算退化为配置上限）。
func (s *Server) GPUCardModelWithProbe(p core.ProbeResult) gpucards.Model {
	ramTotal := p.RamTotalGB
	if s == nil || s.Devices == nil {
		return gpucards.Build(devices.Snapshot{}, ramTotal, s.igpuBudgetGB())
	}
	return gpucards.Build(s.Devices.Snapshot(), ramTotal, s.igpuBudgetGB())
}

// GPUCardModel 是 GPUCardModelWithProbe 的便捷版：自己采一次探针。
//
// 只给「不判准入、只需要键是否合法」的路径用（建任务校验、登记表、free-slots）；
// 准入路径必须传已有探针，避免一次请求里采两遍。
func (s *Server) GPUCardModel() gpucards.Model {
	var p core.ProbeResult
	if s != nil && s.Probes != nil {
		p = s.Probes.Snapshot()
	}
	return s.GPUCardModelWithProbe(p)
}

// igpuBudgetGB 返回核显共享预算配置（0 = 交给 gpucards 的默认值 8）。
func (s *Server) igpuBudgetGB() float64 {
	if s == nil {
		return 0
	}
	return s.Policy.IGPUSharedBudgetGB
}

// StateResourceView 返回 /api/state.resources 与 /api/free-slots.slots 用的资源视图：
// 存储里的资源表 + 按卡模型新增的卡键（capacity=1/卡）。不落库。
func (s *Server) StateResourceView(st *core.State) map[string]core.Resource {
	base := map[string]core.Resource{}
	if st != nil {
		base = st.Resources
	}
	out := s.GPUCardModel().ResourceView(base)
	// R3-V3 C12：单活动桌面生效上限 1（旧值/导入值 >1 按 1 展示/准入）。
	for k, v := range out {
		v.Capacity = core.EffectiveCapacity(k, v.Capacity)
		out[k] = v
	}
	return out
}

// GPUCardsView 返回 /api/state.gpuCards 的卡事实 + 租约占位。
// ResourceSlotsView 返回 /api/state.slots：每类资源的 capacity/used/free。
// 并列新增字段，resources 保持原样；签到等豁免可让 used > capacity，free 夹到 0。
func (s *Server) ResourceSlotsView(resources map[string]core.Resource, leases []core.Lease) map[string]core.SlotInfo {
	capacity := make(map[string]int, len(resources))
	for k, v := range resources {
		capacity[k] = core.EffectiveCapacity(k, v.Capacity)
	}
	out := make(map[string]core.SlotInfo, len(resources))
	for key := range resources {
		out[key] = core.SlotsOf(leases, capacity, key)
	}
	return out
}

func (s *Server) GPUCardsView(st *core.State, p core.ProbeResult) []gpucards.CardState {
	if st == nil {
		return gpucards.CardsState(gpucards.Model{}, nil)
	}
	return gpucards.CardsState(s.GPUCardModelWithProbe(p), st.Leases)
}
