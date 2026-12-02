package main

// `arbiter audit` 子命令（T51）：离线校验审计事件哈希链。
//
// 用法：
//
//	arbiter audit verify -db <path> [-json]
//
// 为什么需要离线命令：服务进程里的 /api/audit/verify 只覆盖「服务正在用的那个库」，
// 而事后取证的对象经常是备份文件/导出快照（服务已停、或路径在别的目录）。这条命令
// 用 SQLite mode=ro 只读打开，**不建表、不补列、不补链、不写任何文件**：
//   - 路径不存在 → 退出码 1，且不会顺手创建空库（store.OpenReadOnly 先 os.Stat）；
//   - 不是 SQLite 库 / 缺 events 表 → 退出码 1；
//   - 旧库里还有未补链的历史事件 → 如实报「缺少 eventHash」，而不是校验时悄悄补上。
//
// 退出码：0=链完整；1=链被破坏或读库失败；2=用法错误。
//
// 与 /api/audit/verify 共用 store.VerifyAuditChain，结论口径完全一致。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/wangzimu2007/task-arbiter/internal/store"
)

const auditUsage = `用法: arbiter audit verify -db <path> [-json]

只读校验审计事件哈希链（T51）：
  - 从头逐条重算 SHA-256，检测事件内容被改、中间事件被删/替换；
  - SQLite 只读打开（mode=ro）：不建表、不补链、不写文件；
  - 历史事件尚未补链时如实报错，不顺手修复。

退出码：0=链完整；1=链被破坏或读库失败；2=用法错误。
`

// auditCmd 是 `arbiter audit ...` 的入口（main 调用；会按结果设置退出码）。
func auditCmd(args []string) {
	os.Exit(auditMain(args))
}

// auditMain 返回退出码而不是直接 os.Exit，便于单测覆盖「不存在路径/坏库」等分支。
func auditMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, auditUsage)
		return 2
	}
	switch args[0] {
	case "verify":
		return auditVerifyCmd(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "未知的 audit 子命令：%s\n%s", args[0], auditUsage)
		return 2
	}
}

func auditVerifyCmd(args []string) int {
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径")
	jsonOut := fs.Bool("json", false, "以 JSON 输出校验结果（便于脚本消费）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "多余的参数：%v\n%s", fs.Args(), auditUsage)
		return 2
	}

	res, err := runAuditVerify(*dbPath)
	if err != nil {
		if *jsonOut {
			b, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error()})
			fmt.Println(string(b))
		} else {
			fmt.Printf("FAIL 读取失败：%v\n", err)
		}
		return 1
	}
	if *jsonOut {
		out := map[string]any{"ok": res.OK, "total": res.Total}
		if !res.OK {
			out["badIndex"] = res.BadIndex
			out["reason"] = res.Reason
		}
		b, _ := json.Marshal(out)
		fmt.Println(string(b))
	} else if res.OK {
		fmt.Printf("OK 审计哈希链完整：共 %d 条事件\n", res.Total)
	} else {
		fmt.Printf("FAIL 审计哈希链被破坏：第 %d 条（按 id 升序，0 起）%s\n", res.BadIndex, res.Reason)
	}
	if !res.OK {
		return 1
	}
	return 0
}

// runAuditVerify 只读打开并校验；单独抽出便于单测断言「不新建文件」。
func runAuditVerify(dbPath string) (store.AuditVerifyResult, error) {
	// OpenAuditReadOnly = 通用只读打开 + events/哈希列结构检查（T51/T84 合并后共用）。
	db, err := store.OpenAuditReadOnly(dbPath)
	if err != nil {
		return store.AuditVerifyResult{}, err
	}
	defer db.Close()
	return db.VerifyAuditChain()
}
