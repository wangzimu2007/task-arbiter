package apibase

// 还原租约与归还下限的共用常量。
//
// 为什么放在基座：这几项同时被两处使用——
//   - /api/state 的 policy 字段会把这些值原样报给前端（v1 契约）；
//   - 债务域（试还 repay-start 与到期判定 debts/due）按它们算还原租约与可用余量。
//
// 领域包不能反向依赖 internal/api，所以数值只放基座一份，避免两边各写一个数、
// 迟早漂移（drift 之后 AB 对拍也发现不了，因为两处都"自洽"）。
const (
	// RestoreFloorVramGB 归还 VRAM 时至少要留出来的余量。
	RestoreFloorVramGB = 0.5
	// RestoreFloorRamGB 归还内存时至少要留出来的余量。
	RestoreFloorRamGB = 2.0
	// RestoreLeaseMin 还原租约的有效分钟数。
	RestoreLeaseMin = 5
)
