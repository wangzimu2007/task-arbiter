package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
)

// versionCmd 打印构建版本信息（T69）。
//
// 形状契约（T71 的 cmd/arbiter/buildinfo_ldflags_test.go 与既有脚本依赖）：
//   - 不带参数时**只输出一行** `task-arbiter <version>`；
//   - `-json` 输出结构化信息（version/commit/buildTime/dev），供发布脚本/SBOM/排障用。
//
// 注意不要给默认输出加行：T71 的注入测试断言 TrimSpace(stdout) 等于单行版本号。
func versionCmd(args []string) {
	fs := flag.NewFlagSet("version", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "以 JSON 输出构建信息（version/commit/buildTime/dev）")
	_ = fs.Parse(args)
	printVersion(os.Stdout, *asJSON)
}

// printVersion 是 version 命令的实现（抽出来便于单测）。
func printVersion(out io.Writer, asJSON bool) {
	if asJSON {
		info := buildinfo.Snapshot()
		payload := map[string]any{
			"version":   info.Version,
			"commit":    buildinfo.ShortCommit(),
			"buildTime": info.BuildTime,
			"dev":       buildinfo.IsDev(),
		}
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(payload); err != nil {
			fmt.Fprintf(out, "FAIL 输出 JSON 失败：%v\n", err)
		}
		return
	}
	fmt.Fprintf(out, "task-arbiter %s\n", buildinfo.Snapshot().Version)
}
