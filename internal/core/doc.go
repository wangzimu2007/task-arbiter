// Package core 存放与平台无关的调度核心：时间块、租约、恢复令牌、准入策略。
// 本包不允许出现 runtime.GOOS 判断或 shell 调用，平台差异一律走 internal/adapters。
package core

// Version 是核心包的版本号，正式版本由构建时注入。
//
// 注意：本常量是 internal/buildinfo.Version 的默认值（T71 让 buildinfo 引用它，
// 以保证 -ldflags -X 注入生效）；不要在本包 import buildinfo（会形成循环依赖），
// 构建版本请用 buildinfo.Snapshot() / core.Version 的默认值。
const Version = "0.0.1-dev"

// StateVersion 是 core.State JSON 的契约版本（v1 API 兼容面的一部分，**冻结为 1**）。
//
// 为什么不跟着 store.SchemaVersion 升：/api/state 的 schemaVersion 字段是与 v1
// 服务逐字节对拍的契约（A/B 49 项），v1 恒返回 1；SQLite 库结构版本是内部实现细节，
// 两者不是一回事。库结构版本见 store.SchemaVersion 与 internal/store/migrations.go。
const StateVersion = 1
