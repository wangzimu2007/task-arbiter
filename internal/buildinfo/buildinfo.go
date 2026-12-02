// Package buildinfo 提供进程/构建信息（版本、commit、构建时间），供
// GET /api/metrics、GET /api/health 与 `arbiter status` 排障入口使用。
//
// 注入方式（构建时，release 流水线用）：
//
//	go build -ldflags "\
//	  -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Version=1.2.3 \
//	  -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Commit=$(git rev-parse --short HEAD) \
//	  -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.BuildTime=2026-12-02T21:00:00Z" \
//	  ./cmd/arbiter
//
// 注意：-X 只对「未初始化或初始化为常量字符串表达式」的 string 变量生效，
// 所以这里的默认值必须写成常量字面量（Version = core.Version 是常量引用，同样
// 满足条件；改成函数调用后 -X 会静默失效——有 ldflags 构建测试兜底）。
//
// 未注入时（本地 go build / go test）：Version 回落到 core.Version（0.0.1-dev），
// Commit / BuildTime 显示 "unknown"，不做猜测、也不读 git（构建产物不该依赖工作区）。
package buildinfo

import "github.com/wangzimu2007/task-arbiter/internal/core"

// CommitUnknown 是「构建时没有注入 commit」时的占位值。
const CommitUnknown = "unknown"

var (
	// Version 是产品版本号；默认与 core.Version 一致，release 构建用 -X 覆盖。
	Version = core.Version
	// Commit 是 git 短 sha；未注入时为 "unknown"。
	Commit = CommitUnknown
	// BuildTime 是构建时刻（RFC3339）；未注入时为 "unknown"。
	BuildTime = CommitUnknown
)

// Info 是 buildinfo 的 JSON 友好快照（metrics / health / status CLI 共用）。
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"buildTime"`
}

// Snapshot 返回当前构建信息快照。
//
// 防御性归一：ldflags 注入空串时按「未注入」显示 unknown（空 commit 对排障没有
// 意义，还容易让脚本误以为拿到了 sha）。
func Snapshot() Info {
	out := Info{Version: Version, Commit: Commit, BuildTime: BuildTime}
	if out.Version == "" {
		out.Version = core.Version
	}
	if out.Commit == "" {
		out.Commit = CommitUnknown
	}
	if out.BuildTime == "" {
		out.BuildTime = CommitUnknown
	}
	return out
}
