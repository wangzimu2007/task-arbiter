package main

// notify-token：管理通知 relay 的调用令牌（明文只在 create 时输出一次）。
//
// 用法：
//   arbiter notify-token create --name <域名> [--per-minute 30] [--per-day 200] [--json]
//   arbiter notify-token list [--json]
//   arbiter notify-token revoke --id <nr-...>
//
// 令牌文件默认 %PROGRAMDATA%\arbiter\node 下；可用 ARBITER_NOTIFY_RELAY_TOKENS 覆盖。
// 非管理员写 ProgramData 可能被 ACL 拒绝：报错时用管理员身份运行一次即可。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/wangzimu2007/task-arbiter/internal/notifyrelay"
)

func notifyTokenCmd(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: arbiter notify-token <create|list|revoke> [参数]")
		os.Exit(2)
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("notify-token create", flag.ExitOnError)
		name := fs.String("name", "", "令牌名（如 daily-checkin）")
		perMinute := fs.Int("per-minute", notifyrelay.DefaultPerMinute, "每分钟上限")
		perDay := fs.Int("per-day", notifyrelay.DefaultPerDay, "每天上限")
		jsonOut := fs.Bool("json", false, "JSON 输出（仍含明文 token，只此一次）")
		_ = fs.Parse(args[1:])
		if *name == "" {
			fmt.Fprintln(os.Stderr, "缺 --name")
			os.Exit(2)
		}
		store, err := notifyrelay.NewStore(notifyrelay.Path())
		if err != nil {
			fmt.Fprintln(os.Stderr, "打开令牌文件失败:", err)
			os.Exit(1)
		}
		view, plain, err := store.Create(*name, *perMinute, *perDay)
		if err != nil {
			fmt.Fprintln(os.Stderr, "创建失败:", err)
			os.Exit(1)
		}
		if *jsonOut {
			out := map[string]any{"ok": true, "id": view.ID, "name": view.Name, "token": plain}
			raw, _ := json.Marshal(out)
			fmt.Println(string(raw))
		} else {
			fmt.Printf("已创建 relay token（明文只显示这一次，请立即保存）：\n")
			fmt.Printf("  id    = %s\n", view.ID)
			fmt.Printf("  name  = %s\n", view.Name)
			fmt.Printf("  limit = %d/min, %d/day\n", view.PerMinute, view.PerDay)
			fmt.Printf("  token = %s\n", plain)
		}
		fmt.Fprintf(os.Stderr, "令牌文件: %s\n", notifyrelay.Path())
		return

	case "list":
		fs := flag.NewFlagSet("notify-token list", flag.ExitOnError)
		jsonOut := fs.Bool("json", false, "JSON 输出")
		_ = fs.Parse(args[1:])
		store, err := notifyrelay.NewStore(notifyrelay.Path())
		if err != nil {
			fmt.Fprintln(os.Stderr, "打开令牌文件失败:", err)
			os.Exit(1)
		}
		list := store.List()
		if *jsonOut {
			raw, _ := json.Marshal(map[string]any{"ok": true, "tokens": list})
			fmt.Println(string(raw))
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tREVOKED\tLIMIT\tCREATED")
		for _, t := range list {
			limit := fmt.Sprintf("%d/min,%d/day", t.PerMinute, t.PerDay)
			fmt.Fprintf(tw, "%s\t%s\t%v\t%s\t%s\n", t.ID, t.Name, t.Revoked, limit, t.CreatedAt)
		}
		_ = tw.Flush()
		return

	case "revoke":
		fs := flag.NewFlagSet("notify-token revoke", flag.ExitOnError)
		id := fs.String("id", "", "令牌 id（nr-...）")
		_ = fs.Parse(args[1:])
		if *id == "" {
			fmt.Fprintln(os.Stderr, "缺 --id")
			os.Exit(2)
		}
		store, err := notifyrelay.NewStore(notifyrelay.Path())
		if err != nil {
			fmt.Fprintln(os.Stderr, "打开令牌文件失败:", err)
			os.Exit(1)
		}
		ok, err := store.Revoke(*id)
		if err != nil {
			fmt.Fprintln(os.Stderr, "吊销失败:", err)
			os.Exit(1)
		}
		if !ok {
			fmt.Fprintln(os.Stderr, "未找到可吊销的令牌:", *id)
			os.Exit(1)
		}
		fmt.Printf("已吊销 relay token: %s\n", *id)
		return

	default:
		fmt.Fprintf(os.Stderr, "未知 notify-token 子命令：%s\n", args[0])
		os.Exit(2)
	}
}
