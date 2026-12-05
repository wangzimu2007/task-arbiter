package core

import "strings"

// network 权重：capacity 仍是 1.0，但重任务占 0.9、轻任务占 0.01。
// 这样「一个云游戏/大下载 + 签到/巡检/发帖」可以共存；两个重任务仍会超 1.0 被拒。
//
// 不依赖 registry 新字段：轻量判定按 durationMin<=15 且不占前台、kind!=game。
// 老租约没有 NetworkWeight 时按 0.9 处理（兼容历史状态）。
const (
	NetworkHeavyWeight = 0.9
	NetworkLightWeight = 0.01
)

// NetworkWeightForTask 返回任务对 network 槽位的权重；不声明 network 返回 0。
func NetworkWeightForTask(t *Task) float64 {
	if t == nil || t.Resources["network"] <= 0 {
		return 0
	}
	if t.Resources["foreground"] > 0 || strings.EqualFold(t.Kind, "game") {
		return NetworkHeavyWeight
	}
	if t.DurationMin > 0 && t.DurationMin <= 15 {
		return NetworkLightWeight
	}
	return NetworkHeavyWeight
}

// NetworkWeightOfLease 返回租约的 network 权重；旧租约无字段时按重任务处理。
func NetworkWeightOfLease(l Lease) float64 {
	if l.NetworkWeight > 0 {
		return l.NetworkWeight
	}
	if l.Resources["network"] > 0 {
		return NetworkHeavyWeight
	}
	return 0
}

// NetworkUsed 返回当前所有租约占用的 network 权重总和。
func NetworkUsed(leases []Lease) float64 {
	var used float64
	for _, l := range leases {
		used += NetworkWeightOfLease(l)
	}
	return used
}
