// Package buildinfo 提供进程/构建信息（版本、commit、构建时间），供
// GET /api/metrics、GET /api/health、`arbiter status`/`arbiter version` 与发布脚本使用。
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
//
// 版本规则（T69）：语义化版本 X.Y.Z[-预发布][+构建元数据]；未发布构建固定
// 0.0.1-dev（== core.Version == DevVersion）；正式发布由 git tag 决定、构建脚本
// 用 -X 注入（见 docs/RELEASE.md）。
package buildinfo

import (
	"fmt"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// CommitUnknown 是「构建时没有注入 commit」时的占位值。
const CommitUnknown = "unknown"

// DevVersion 是未发布开发构建的固定版本号。
//
// 必须与 core.Version 保持一致（单测断言）：Version 的默认值就是 core.Version，
// 发布脚本（scripts/release-lib.ps1 Get-RepoDevVersion）也从这里读开发版版本号；
// 两者不一致会让「无 tag 构建的版本」与「文档/脚本认为的开发版」说法打架。
const DevVersion = "0.0.1-dev"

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

// ShortCommit 返回最多 12 位的 commit 短 sha（未注入时原样返回 unknown）。
func ShortCommit() string {
	c := strings.TrimSpace(Snapshot().Commit)
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

// Full 返回包含版本、commit、构建时间的一行摘要。
//
// 例：0.0.1-dev (commit unknown, built unknown)。
func Full() string {
	s := Snapshot()
	return fmt.Sprintf("%s (commit %s, built %s)", s.Version, ShortCommit(), s.BuildTime)
}

// IsDev 判断当前构建是否为未发布开发版（版本号含 -dev / -devel / -SNAPSHOT 或为空）。
func IsDev() bool {
	return IsDevVersion(Snapshot().Version)
}

// IsDevVersion 判断给定版本号是否为开发版。
func IsDevVersion(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return true
	}
	for _, marker := range []string{"-dev", "-devel", "-snapshot"} {
		if strings.Contains(v, marker) {
			return true
		}
	}
	return v == strings.ToLower(DevVersion)
}

// ValidateVersion 校验语义化版本串（允许前导 v/V），返回去掉前导 v 的规范形式。
//
// 只做「能不能当版本号用」的格式校验，不比较大小（比较在 desktop 的更新检查里）。
// 支持的形状：X.Y.Z、X.Y.Z-pre.1、X.Y.Z+build.5、X.Y.Z-pre+build。
// 必须三段数字（宁可拒绝也不把 2 段/4 段当合法发布版本）。
func ValidateVersion(s string) (string, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return "", fmt.Errorf("版本号为空")
	}
	if v[0] == 'v' || v[0] == 'V' {
		v = v[1:]
	}
	if v == "" {
		return "", fmt.Errorf("版本号去掉前导 v 后为空")
	}

	// 拆 +构建元数据
	corePart := v
	if i := strings.IndexByte(v, '+'); i >= 0 {
		corePart = v[:i]
		if err := validateIdentifiers(v[i+1:]); err != nil {
			return "", fmt.Errorf("构建元数据非法：%w", err)
		}
	}
	// 拆 -预发布
	base := corePart
	pre := ""
	if i := strings.IndexByte(corePart, '-'); i >= 0 {
		base = corePart[:i]
		pre = corePart[i+1:]
		if err := validateIdentifiers(pre); err != nil {
			return "", fmt.Errorf("预发布标识非法：%w", err)
		}
	}

	parts := strings.Split(base, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("版本号必须是 X.Y.Z 三段：%q", s)
	}
	for _, p := range parts {
		if p == "" || (len(p) > 1 && p[0] == '0') {
			return "", fmt.Errorf("版本号数字段非法（不允许空或前导 0）：%q", s)
		}
		if !allDigits(p) {
			return "", fmt.Errorf("版本号数字段必须是纯数字：%q", s)
		}
	}
	return v, nil
}

// validateIdentifiers 校验点分隔的标识符串（预发布 / 构建元数据共用）。
// 空串非法（`1.2.3-` / `1.2.3+` 都不是合法语义化版本）；数字段不允许前导 0
// （SemVer 2.0.0 §9/§10）。
func validateIdentifiers(s string) error {
	if s == "" {
		return fmt.Errorf("为空")
	}
	for _, ident := range strings.Split(s, ".") {
		if ident == "" {
			return fmt.Errorf("含空标识符")
		}
		for _, r := range ident {
			if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' {
				continue
			}
			return fmt.Errorf("含非法字符 %q", string(r))
		}
		if allDigits(ident) && len(ident) > 1 && ident[0] == '0' {
			return fmt.Errorf("数字标识符 %q 不允许前导 0", ident)
		}
	}
	return nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
