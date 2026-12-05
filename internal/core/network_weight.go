package core

import "strings"

// network 权重：capacity 仍是 1.0，按任务影响分级。
// stream .8 给云游戏/串流，bulk .6 给大下载，normal .15，light .01。
// 一个 stream + normal(.15) + light 仍可在 1.0 内共存；两个 stream 会超。
const (
	NetworkClassStream = "stream"
	NetworkClassBulk   = "bulk"
	NetworkClassNormal = "normal"
	NetworkClassLight  = "light"

	NetworkWeightStream = 0.8
	NetworkWeightBulk   = 0.6
	NetworkWeightNormal = 0.15
	NetworkWeightLight  = 0.01
)

// ValidNetworkClass 判断显式等级是否合法（空=未指定，合法）。
func ValidNetworkClass(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", NetworkClassStream, NetworkClassBulk, NetworkClassNormal, NetworkClassLight:
		return true
	}
	return false
}

// NetworkClassForTask 返回任务的 network 等级：
// 显式 networkClass 优先；否则 game/前台/超过 60 分钟 = stream，
// 超过 15 分钟 = normal，其余 = light。
func NetworkClassForTask(t *Task) string {
	if t == nil {
		return ""
	}
	if c := strings.ToLower(strings.TrimSpace(t.NetworkClass)); c != "" {
		return c
	}
	if t.Resources["network"] <= 0 {
		return ""
	}
	if t.Resources["foreground"] > 0 || strings.EqualFold(t.Kind, "game") || t.DurationMin > 60 {
		return NetworkClassStream
	}
	if t.DurationMin > 15 {
		return NetworkClassNormal
	}
	return NetworkClassLight
}

// NetworkWeightForClass 返回等级对应的权重。
func NetworkWeightForClass(class string) float64 {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case NetworkClassStream:
		return NetworkWeightStream
	case NetworkClassBulk:
		return NetworkWeightBulk
	case NetworkClassNormal:
		return NetworkWeightNormal
	case NetworkClassLight:
		return NetworkWeightLight
	}
	return 0
}

// NetworkWeightForTask 返回任务对 network 槽位的权重；不声明 network 返回 0。
func NetworkWeightForTask(t *Task) float64 {
	if t == nil || t.Resources["network"] <= 0 {
		return 0
	}
	return NetworkWeightForClass(NetworkClassForTask(t))
}

// NetworkClassOfLease 返回租约等级；旧租约无字段时按 stream 兼容。
func NetworkClassOfLease(l Lease) string {
	if c := strings.ToLower(strings.TrimSpace(l.NetworkClass)); c != "" {
		return c
	}
	if l.Resources["network"] > 0 {
		return NetworkClassStream
	}
	return ""
}

// NetworkWeightOfLease 返回租约的 network 权重；旧租约无字段时按 stream 处理。
func NetworkWeightOfLease(l Lease) float64 {
	if l.NetworkWeight > 0 {
		return l.NetworkWeight
	}
	if l.Resources["network"] > 0 {
		return NetworkWeightStream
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

// NetworkRateUsedKBps 返回当前租约声明的 network 速率总和（KB/s）。
func NetworkRateUsedKBps(leases []Lease) float64 {
	var used float64
	for _, l := range leases {
		if l.NetworkKBps > 0 {
			used += l.NetworkKBps
		}
	}
	return used
}
