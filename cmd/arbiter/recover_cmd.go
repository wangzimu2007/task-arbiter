package main

// R3-V6 / C27：`arbiter recover` 最小离线恢复入口。
//
// 用法：
//
//	arbiter recover -from <pre-restore/备份文件> -work-dir <新工作目录> [-out <work-dir 内候选库>]
//	                [-key-file <机器密钥文件>] [-passphrase <口令>]
//	                [-expect-task <任务ID> ...] [-expect-title <任务ID>=<标题> ...]
//
// 行为：work-dir 必须不存在（本次独占新建）；预置源/密钥与本次新建写分离；候选库默认
// <work-dir>/candidate.db；不修改原库/原哨兵/既有副本；经 backup.RecoverIsolated 做
// 完整性/版本/业务状态/审计链/期望任务（含关键内容）/写探针/关闭重开/原件与密钥前后摘要核验；
// 失败保留 work-dir 现场；不切库/不解除冻结。退出码：0 成功；1 失败。
// 口令建议用 ARBITER_BACKUP_PASSPHRASE 环境变量，避免出现在命令行历史。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
)

type recoverExpectFlag []string

func (f *recoverExpectFlag) String() string { return strings.Join(*f, ",") }
func (f *recoverExpectFlag) Set(v string) error {
	v = strings.TrimSpace(v)
	if v != "" {
		*f = append(*f, v)
	}
	return nil
}

func recoverCmd(args []string) {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	from := fs.String("from", "", "pre-restore/备份文件路径（明文或 ABK1 加密；只读，不修改）")
	workDir := fs.String("work-dir", "", "本次独占新建的恢复工作目录（必须不存在；父目录须存在）")
	out := fs.String("out", "", "可选：候选库路径（必须在 work-dir 内且不在 input/engine 下；默认 <work-dir>/candidate.db）")
	keyFile := fs.String("key-file", "", "可选：机器密钥文件（复制到隔离 engine；原件只读）")
	passphrase := fs.String("passphrase", "", "口令加密备份的口令（建议改用环境变量 ARBITER_BACKUP_PASSPHRASE）")
	var expectIDs, expectTitles recoverExpectFlag
	fs.Var(&expectIDs, "expect-task", "必须存在于候选库的任务 ID（可重复）")
	fs.Var(&expectTitles, "expect-title", "必须匹配的任务关键内容：<任务ID>=<标题>（可重复）")
	if err := fs.Parse(args); err != nil {
		os.Exit(1)
	}
	pp := strings.TrimSpace(*passphrase)
	if pp == "" {
		pp = strings.TrimSpace(os.Getenv("ARBITER_BACKUP_PASSPHRASE"))
	}
	titles := map[string]string{}
	for _, kv := range expectTitles {
		id, want, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(id) == "" {
			fmt.Fprintln(os.Stderr, "recover 失败：-expect-title 需为 <任务ID>=<标题>")
			os.Exit(1)
		}
		titles[strings.TrimSpace(id)] = strings.TrimSpace(want)
	}
	res, err := backup.RecoverIsolated(backup.RecoverOptions{
		From: *from, WorkDir: *workDir, Out: *out, KeyFile: *keyFile,
		Passphrase: pp, ExpectTaskIDs: expectIDs, ExpectTitles: titles,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "recover 失败："+err.Error())
		os.Exit(1)
	}
	raw, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(raw))
}
