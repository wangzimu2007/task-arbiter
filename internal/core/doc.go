// Package core 存放与平台无关的调度核心：时间块、租约、恢复令牌、准入策略。
// 本包不允许出现 runtime.GOOS 判断或 shell 调用，平台差异一律走 internal/adapters。
package core

// Version 是核心包的版本号，正式版本由构建时注入。
const Version = "0.0.1-dev"
