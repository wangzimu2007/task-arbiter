// T62 桌面单实例锁：命名对象名与平台无关的部分。
//
// 名字全部落在 Windows 的 Local\ 命名空间：Local\ = 只在当前**登录会话**内可见，
// 所以「同一会话只允许一个桌面实例」，而同一台机器上另开一个 Windows 会话（另一个
// 用户）仍可各自运行一个桌面端 —— 这正是「按用户会话」而不是「整机唯一」的语义。
//
// 后缀是固定的应用标识（不是路径、不含用户名），保证同一程序不同构建能互相认出。
package main

const (
	// singleInstanceMutexSuffix 是单实例互斥体的固定后缀。
	singleInstanceMutexSuffix = "task-arbiter-desktop-9c4e6a1f"
	// singleInstanceEventSuffix 是「唤醒已有窗口」事件的固定后缀。
	singleInstanceEventSuffix = "task-arbiter-desktop-activate-9c4e6a1f"
)

// singleInstanceMutexName 返回单实例互斥体名（Local\ 会话命名空间）。
func singleInstanceMutexName() string {
	return `Local\` + singleInstanceMutexSuffix
}

// singleInstanceActivateEvent 返回唤醒已有窗口的命名事件名。
func singleInstanceActivateEvent() string {
	return `Local\` + singleInstanceEventSuffix
}
