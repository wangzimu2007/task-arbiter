package main

// R3-V5 / C21：`arbiter recover` 最小离线恢复入口。
//
// 用法：
//
//	arbiter recover -from <pre-restore 文件> -out <新候选库.db> -data-dir <隔离数据目录>
//	                [-passphrase <口令>] [-expect-task <任务ID> ...]
//
// 行为：不改原库/原哨兵；在独立候选库中经受支持恢复路径（backup.RecoverIsolated）还原
// 并校验实际库结构版本、状态/审计链、指定任务、状态写/审计写、关闭重开；详见
// docs/R3-V5-RECOVERY.md。退出码：0 成功；1 失败（原现场不动）。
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
	from := fs.String("from", "", "pre-restore 文件路径（明文或 ABK1 加密；不修改）")
	out := fs.String("out", "", "新候选库路径（必须不存在；不覆盖原库）")
	dataDir := fs.String("data-dir", "", "隔离数据目录（backups/ 与 backup-key.bin；默认 out 所在目录）")
	passphrase := fs.String("passphrase", "", "口令加密备份的口令（建议改用环境变量 ARBITER_BACKUP_PASSPHRASE）")
	var expect recoverExpectFlag
	fs.Var(&expect, "expect-task", "必须存在于候选库的任务 ID（可重复）")
	if err := fs.Parse(args); err != nil {
		os.Exit(1)
	}
	pp := strings.TrimSpace(*passphrase)
	if pp == "" {
		pp = strings.TrimSpace(os.Getenv("ARBITER_BACKUP_PASSPHRASE"))
	}
	res, err := backup.RecoverIsolated(backup.RecoverOptions{
		From: *from, Out: *out, DataDir: *dataDir, Passphrase: pp, ExpectTaskIDs: expect,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "recover 失败："+err.Error())
		os.Exit(1)
	}
	raw, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(raw))
}
