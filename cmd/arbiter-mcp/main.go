package main

// arbiter-mcp：把 task-arbiter 的本地 HTTP API 包成一个 **stdio MCP server**，
// 让 DSH（或任何 MCP 客户端）在对话里直接查状态、建任务、拿租约、切安全档位。
//
// 设计边界（与 docs/MCP-SERVER.md 对应）：
//   - **全量工具、不在本进程内按档位过滤**：档位只由后端拦截；被拦时返回结构化 403
//     （hint / suggested_preset / can_switch），由用户在客户端侧决定要不要切档。
//   - **不发送 X-Arbiter-Client: desktop**：桌面端豁免 AI 访问模式，MCP 带这个头
//     就绕过了档位限制；普通工具必须受当前档位约束。
//   - **不自动切档**：启动时不读也不改设置；arbiter_preset_apply 只是一个工具，
//     是否调用由上层与工具描述约束（用户本轮明确要求才调）。
//   - 零第三方依赖：只用标准库 + internal/core（版本号）。不 import internal/apibase，
//     避免把 store → sqlite 驱动拖进这个 stdio 小工具。
//   - stdout 只跑 JSON-RPC；所有日志走 stderr（-debug）。

import (
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// version 是 serverInfo.version（跟随应用版本，与 HTTP API 的 version 同源）。
var version = core.Version

func main() {
	var (
		urlFlag   = flag.String("url", "", "arbiter 服务基址，例如 http://127.0.0.1:8787；缺省按 ARBITER_URL / 公布文件发现")
		tokenFile = flag.String("token-file", "", "局域网令牌文件路径；缺省读 %PROGRAMDATA%\\arbiter\\lan-token.txt（存在才带令牌）")
		debug     = flag.Bool("debug", false, "把协议/请求日志打到 stderr（不污染 stdout）")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "arbiter-mcp %s —— task-arbiter 的 stdio MCP server\n", version)
		fmt.Fprintf(os.Stderr, "用法：arbiter-mcp [-url <base>] [-token-file <path>] [-debug]\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	// 显式基址：-url 优先，其次 ARBITER_URL；两者都没有就留给服务发现（每次调用前重试）。
	explicitBase := envBase(*urlFlag)
	token, tokenSource := loadToken(*tokenFile)
	client := newClient(explicitBase, token)
	srv := &Server{client: client}
	if *debug {
		logf := func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[arbiter-mcp] "+format+"\n", args...)
		}
		srv.logf = logf
		client.Debugf = logf
	}
	if *debug {
		srv.debugf("版本 %s；基址 %q；令牌 %s", version, client.Base(), tokenSource)
	}
	if err := srv.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "arbiter-mcp: %v\n", err)
		os.Exit(1)
	}
}

// loadToken 启动时读一次令牌文件：有就带、没有就不带。
//
// 为什么启动时读、而不是收到 403 needs_token 再读：严格模式 / 局域网档位下**所有**
// 请求都要令牌，等 403 再读意味着第一次调用必然失败一次（还会在客户端里弹一个假错误）。
// 启动时读一次实现最简单，语义也够用：令牌只在启动时轮换的场景需要重启 MCP server。
//
// 返回 (令牌, 来源说明)。来源说明只用于 -debug 日志，不打印令牌内容。
func loadToken(flagPath string) (token string, source string) {
	if p := strings.TrimSpace(flagPath); p != "" {
		raw, err := os.ReadFile(p) //nolint:gosec // 受控路径：-token-file 显式参数（操作者本机 CLI 输入），非请求输入
		if err != nil {
			fmt.Fprintf(os.Stderr, "arbiter-mcp: 读取令牌文件失败，将不带令牌：%s：%v\n", p, err)
			return "", "显式路径读取失败：" + p
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			fmt.Fprintf(os.Stderr, "arbiter-mcp: 令牌文件为空，将不带令牌：%s\n", p)
			return "", "显式路径为空：" + p
		}
		// 显式指定的路径不校验格式：用户可能在做自定义/联调，内容原样发送。
		return tok, "显式令牌文件：" + p
	}

	// 默认路径：%PROGRAMDATA%\arbiter\lan-token.txt（服务同步的机器级副本）。
	// 文件不存在 = 非严格模式，不需要令牌，不算错误。
	p := programDataLANTokenPath()
	if p == "" {
		return "", "未使用（PROGRAMDATA 不可用）"
	}
	raw, err := os.ReadFile(p) //nolint:gosec // 受控路径：PROGRAMDATA + 常量 lan-token.txt，非请求输入
	if err != nil {
		return "", "未使用（没有令牌文件：" + p + "）"
	}
	tok := strings.TrimSpace(string(raw))
	if !isLANToken(tok) {
		fmt.Fprintf(os.Stderr, "arbiter-mcp: 令牌文件内容不是 64 位 hex，已忽略：%s\n", p)
		return "", "忽略非法令牌文件：" + p
	}
	return tok, "令牌文件：" + p
}

// isLANToken 判断字符串是不是 64 个 hex 字符（与 apibase.isLANToken 一致；
// 这里不 import 那个包是为了精简二进制依赖）。
func isLANToken(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
