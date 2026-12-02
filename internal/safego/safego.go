// Package safego 是 panic 兜底工具：后台协程与定时循环里的一次 panic 不应该
// 带走整个进程（服务以 LocalSystem 身份常驻，崩溃等于机器级调度中断）。
//
// 两类用法：
//
//   - Go(name, fn)：起一个后台协程跑 fn；fn panic 时记录「panic 值 + 堆栈摘要」并恢复。
//   - Do(name, fn)：在当前协程里跑 fn（用于 ticker 的单轮 tick）；panic 同样记录并
//     恢复，**循环本身可以继续**——本轮失败不影响下一轮（例如一次 Save 写失败不会
//     让「每分钟清理过期租约」的循环永久停摆）。
//
// 只做兜底与日志，不改变任何业务语义：panic 在哪一层被业务自己 recover 的，这里
// 不会重复记录（业务 recover 先执行，外层收不到 panic）。
package safego

import (
	"fmt"
	"log"
	"runtime/debug"
	"strings"
)

// maxStackBytes 是日志里堆栈摘要的长度上限。
//
// 为什么截断：完整堆栈动辄 10KB+，而这条日志的关键信息是「哪个 goroutine/哪类
// 循环崩了、panic 值是什么、崩在业务哪一层」。截断到 2KB 足够定位，也不会把
// 服务日志刷爆（服务是长期常驻的，日志会持续增长）。
const maxStackBytes = 2048

// Go 起一个带 panic 兜底的后台协程。
//
// name 是日志里的协程标识（如 "expiry-loop"）；panic 时日志形如
// 「panic 已兜底（expiry-loop）：<值>；堆栈摘要：...」。
func Go(name string, fn func()) {
	go func() {
		defer Recover(name)
		fn()
	}()
}

// Recover 是 recover 日志的公共实现，供「必须自己起 goroutine」的场景直接 defer：
//
//	go func() {
//		defer safego.Recover("xxx")
//		...
//	}()
//
// 在 defer 里调用即可；不在 panic 展开路径上时什么也不做。
func Recover(name string) {
	r := recover()
	if r == nil {
		return
	}
	log.Printf("panic 已兜底（%s）：%v；堆栈摘要：%s", name, r, StackSummary())
}

// Do 在当前协程里执行 fn，并兜底它的 panic；返回是否发生了 panic。
//
// 与 Go 的区别：调用方自己掌控协程生命周期，Do 只保护「一轮执行」。
// ticker 循环里应该用 Do 包住单轮逻辑——这样本轮 panic 被吸收后，循环继续跑下一轮。
func Do(name string, fn func()) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			log.Printf("panic 已兜底（%s）：%v；堆栈摘要：%s", name, r, StackSummary())
		}
	}()
	fn()
	return false
}

// StackSummary 返回当前协程堆栈的摘要（截断到 maxStackBytes）。
//
// 导出是为了让业务自己的 recover 日志复用同一格式；不需要时用 Go/Do/Recover 即可。
func StackSummary() string {
	stack := strings.TrimSpace(string(debug.Stack()))
	if len(stack) <= maxStackBytes {
		return oneLine(stack)
	}
	// 按字节截断可能切在 UTF-8 字符中间：回退到最近的合法边界。
	cut := maxStackBytes
	for cut > 0 && stack[cut]&0xC0 == 0x80 {
		cut--
	}
	return oneLine(stack[:cut]) + fmt.Sprintf("…（截断，共 %d 字节）", len(stack))
}

// oneLine 把多行堆栈压成一行（日志按行读取，多行堆栈会污染 grep/日志轮转）。
func oneLine(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\n', '\r':
			b.WriteString(" | ")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
