// Package boundary 是 T74 的跨包边界验证测试（**只有测试文件**）。
//
// 为什么单独放一个包：这些场景要跨过内部实现直接拨动时间/时区（例如临时改写
// time.Local、用可注入时钟模拟睡眠与 NTP 跳变），放在业务包里会污染并行测试的
// 全局状态；独立测试包 = 独立测试二进制，互不影响。
//
// 覆盖：睡眠/唤醒后的租约 TTL、签到窗口、课表时段、cron-lite 触发；系统墙钟
// 前后跳变；时区变更与长跑时间计算。对应文档 docs/BOUNDARIES.md。
package boundary

import "time"

// localDay 返回本地时区某天某时的时间（测试夹具，不写死时区）。
func localDay(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, time.Local)
}
