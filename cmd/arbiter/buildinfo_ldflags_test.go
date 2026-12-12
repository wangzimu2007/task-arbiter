package main

// ldflags 版本注入的**构建测试**（T71）。
//
// 为什么必须真的构建：`-X` 只对「未初始化或初始化为常量字符串表达式」的 string
// 变量生效。如果有人把 internal/buildinfo 的默认值改成函数调用（比如读 git），
// 注入会静默失效 —— 单元测试里直接赋值变量是测不出来的，只有带 -ldflags 真构建
// 一次、跑起来看版本号才能证明。
//
// 做法：go build 出一个临时二进制（不覆盖 bin/、不碰仓库产物）→ 跑 `status -json`
// 指向一个必然不可达的端口 → 从 JSON 的 build 段断言注入的 version/commit/buildTime。
// 服务不可达不影响 payload，正好也验证「排障时服务挂了也能看到构建信息」。

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// ldflagsSourcePackages 是注入目标包的导入路径前缀（与 go.mod 的 module 一致）。
const buildinfoImportPath = "github.com/wangzimu2007/task-arbiter/internal/buildinfo"

// goBinary 找 go 工具链：优先 runtime.GOROOT()/bin/go，再退回 PATH。
func goBinary() string {
	name := "go"
	if runtime.GOOS == "windows" {
		name = "go.exe"
	}
	if root := runtime.GOROOT(); root != "" {
		candidate := filepath.Join(root, "bin", name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "go"
}

// repoRoot 从本测试所在包目录（cmd/arbiter）上两级别得到仓库根。
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("解析仓库根失败：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("仓库根没有 go.mod（%s）：%v", root, err)
	}
	return root
}

// TestBuildInfoLdflagsInjection 验证 -X 注入的 version/commit/buildTime 真的进了二进制。
func TestBuildInfoLdflagsInjection(t *testing.T) {
	if testing.Short() {
		t.Skip("构建测试在 -short 下跳过（要真的 go build 一次）")
	}
	root := repoRoot(t)
	binName := "arbiter-ldflags"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	exe := filepath.Join(t.TempDir(), binName)

	const (
		wantVersion   = "9.9.9-ldflag"
		wantCommit    = "deadbee1"
		wantBuildTime = "2026-12-02T21:00:00Z"
	)
	ldflags := strings.Join([]string{
		"-X " + buildinfoImportPath + ".Version=" + wantVersion,
		"-X " + buildinfoImportPath + ".Commit=" + wantCommit,
		"-X " + buildinfoImportPath + ".BuildTime=" + wantBuildTime,
	}, " ")

	buildCtx, buildCancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer buildCancel()
	build := exec.CommandContext(buildCtx, goBinary(), "build", "-ldflags", ldflags, "-o", exe, "./cmd/arbiter")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("带 ldflags 的 go build 失败：%v\n%s", err, out)
	}

	// 1) `arbiter version`：版本号来自注入值。
	verOut, verErr := exec.Command(exe, "version").CombinedOutput()
	if verErr != nil {
		t.Fatalf("运行 version 失败：%v\n%s", verErr, verOut)
	}
	if got := strings.TrimSpace(string(verOut)); got != "task-arbiter "+wantVersion {
		t.Fatalf("version 输出没有注入版本：%q，期望 %q", got, "task-arbiter "+wantVersion)
	}

	// 2) `arbiter status -json`：服务不可达也要带 build 段（排障场景）。
	work := t.TempDir()
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer statusCancel()
	run := exec.CommandContext(statusCtx, exe, "status", "-json", "-addr", "127.0.0.1:1")
	run.Dir = work
	run.Env = append(os.Environ(),
		"ARBITER_DATA_DIR="+filepath.Join(work, "data"),
		"ARBITER_NOTIFY_DISABLED=1",
	)
	raw, runErr := run.CombinedOutput()
	if runErr == nil {
		t.Fatalf("指向不可达端口时 status 应以非 0 退出（输出：%s）", raw)
	}
	// 退出码必须是 1（不可达），而不是 flag 解析失败(2) 之类。
	var exitErr *exec.ExitError
	if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("status 退出码应为 1：%v（输出：%s）", runErr, raw)
	}

	var report struct {
		Reachable bool `json:"reachable"`
		Build     struct {
			Version   string `json:"version"`
			Commit    string `json:"commit"`
			BuildTime string `json:"buildTime"`
		} `json:"build"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		// 允许前面有其他输出（理论上没有）；从第一个 '{' 起再试一次。
		if idx := strings.Index(string(raw), "{"); idx >= 0 {
			err = json.Unmarshal(raw[idx:], &report)
		}
		if err != nil {
			t.Fatalf("status -json 输出不是合法 JSON：%v\n%s", err, raw)
		}
	}
	if report.Reachable {
		t.Fatalf("127.0.0.1:1 不应可达：%s", raw)
	}
	if report.Build.Version != wantVersion {
		t.Fatalf("status.build.version=%q，期望注入值 %q", report.Build.Version, wantVersion)
	}
	if report.Build.Commit != wantCommit {
		t.Fatalf("status.build.commit=%q，期望注入值 %q", report.Build.Commit, wantCommit)
	}
	if report.Build.BuildTime != wantBuildTime {
		t.Fatalf("status.build.buildTime=%q，期望注入值 %q", report.Build.BuildTime, wantBuildTime)
	}
}
