package main

// T50：备份加密的离线工具（serve 不用启动也能用）。
//
// 为什么需要：导出物/快照默认加密（ABK1 封装），跨机恢复或人工取数时需要一个
// 不依赖服务、不经过 HTTP 的解密入口；同时给排障一个「这个文件到底加没加密」的
// 只读命令。
//
// 子命令：
//
//	arbiter backup info    -in <file>
//	arbiter backup decrypt -in <file> -out <file> [-passphrase <p> | -passphrase-stdin]
//	                       [-data-dir <dir>] [-force]
//
// 口令来源（优先级从高到低）：-passphrase > 环境变量 ARBITER_BACKUP_PASSPHRASE >
// -passphrase-stdin（从 stdin 读一行）。推荐用环境变量/stdin：-passphrase 会出现在
// 命令行历史与进程列表里，本机其它用户可读（argv 不是秘密通道）。
//
// 退出码（供脚本判断，非 0 即失败）：
//
//	0 成功
//	1 用法错误（缺参数/目标已存在且没 -force/-in 与 -out 是同一个文件等）
//	2 解密失败：口令错、机器密钥缺失/损坏、密文被篡改、文件结构损坏、不是加密备份
//
// 安全：口令只在进程内存里使用，不写日志/不落盘；错误文本不含口令/密钥。
// 数据保护：-in 与 -out 指向同一个文件会被直接拒绝（先截断再读会丢数据）。

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
)

// backupCmd 是 `arbiter backup` 的子命令入口。
func backupCmd(args []string) {
	if len(args) == 0 {
		printBackupUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "info":
		backupInfoCmd(args[1:])
	case "decrypt":
		backupDecryptCmd(args[1:])
	case "-h", "--help", "help":
		printBackupUsage()
	default:
		fmt.Fprintf(os.Stderr, "未知的 backup 子命令：%s\n", args[0])
		printBackupUsage()
		os.Exit(1)
	}
}

func printBackupUsage() {
	fmt.Print(`备份加密工具（T50）
用法:
  arbiter backup info    -in <文件>
  arbiter backup decrypt -in <文件> -out <文件> [-passphrase <口令> | -passphrase-stdin]
                         [-data-dir <数据目录>] [-force]

说明:
  备份/导出现在默认加密（ABK1 封装）。info 只读判断文件是否加密；
  decrypt 用机器密钥（<数据目录>\backup-key.bin）或口令把文件解回明文。
  -data-dir 缺省为环境变量 ARBITER_DATA_DIR，否则 data。
  口令来源优先级：-passphrase > 环境变量 ARBITER_BACKUP_PASSPHRASE > -passphrase-stdin；
  推荐用环境变量/stdin，避免口令留在命令行历史与进程列表（argv 本机可读）。
  -in 与 -out 不能是同一个文件（先截断再读会丢数据，直接拒绝）。
`)
}

// backupInfoCmd 打印一个备份文件的加密状态（只读，不接触密钥内容）。
func backupInfoCmd(args []string) {
	fs := flag.NewFlagSet("backup info", flag.ExitOnError)
	in := fs.String("in", "", "要检查的备份文件（快照 .db 或导出 .zip）")
	_ = fs.Parse(args)
	if strings.TrimSpace(*in) == "" {
		fmt.Fprintln(os.Stderr, "用法: arbiter backup info -in <文件>")
		os.Exit(1)
	}
	fi, err := os.Stat(*in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取文件失败：%v\n", err)
		os.Exit(1)
	}
	header, err := backup.ReadHeader(*in)
	if errors.Is(err, backup.ErrNotEncrypted) {
		fmt.Printf("%s：明文（未加密，%d 字节）\n", *in, fi.Size())
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "加密备份文件已损坏：%v\n", err)
		os.Exit(2)
	}
	fmt.Printf("%s：ABK1 v%d，密钥模式 %s，分块 %d 字节，%d 字节\n",
		*in, header.Version, header.KeyMode, header.ChunkSize, fi.Size())
}

// backupDecryptCmd 解密一个 ABK1 备份到明文文件（跨机恢复导出物/人工取数用）。
func backupDecryptCmd(args []string) {
	fs := flag.NewFlagSet("backup decrypt", flag.ExitOnError)
	in := fs.String("in", "", "加密备份路径（ABK1，快照 .db 或导出 .zip）")
	out := fs.String("out", "", "解密输出路径")
	passphrase := fs.String("passphrase", "", "口令（口令加密的备份必填；会留在命令行历史里，敏感环境请改用环境变量/stdin）")
	passphraseStdin := fs.Bool("passphrase-stdin", false, "从 stdin 读一行作为口令（避免 argv 泄漏）")
	dataDirFlag := fs.String("data-dir", dataDir(), "数据目录（机器密钥默认在这里的 backup-key.bin）")
	force := fs.Bool("force", false, "目标文件已存在时覆盖")
	_ = fs.Parse(args)
	if strings.TrimSpace(*in) == "" || strings.TrimSpace(*out) == "" {
		fmt.Fprintln(os.Stderr, "用法: arbiter backup decrypt -in <文件> -out <文件> [-passphrase <口令> | -passphrase-stdin] [-data-dir <目录>] [-force]")
		os.Exit(1)
	}
	// 数据保护（P0 复审）：-in 与 -out 是同一个文件时必须拒绝。DecryptFile 会先
	// O_TRUNC 打开 dst 再读 src，同路径会先把源文件截成 0 字节（实测 1MB+ → 0B）。
	// 库层也有同样兜底，这里提前给出可操作的用法错误（退出码 1）。
	same, sameErr := backup.SameFilePath(*in, *out)
	if sameErr != nil {
		fmt.Fprintf(os.Stderr, "无法校验输入/输出路径：%v\n", sameErr)
		os.Exit(1)
	}
	if same {
		fmt.Fprintln(os.Stderr, "拒绝解密：-in 与 -out 指向同一个文件（会先把源文件截断成 0 字节导致数据丢失）；请指定另一个 -out 路径")
		os.Exit(1)
	}
	header, err := backup.ReadHeader(*in)
	if errors.Is(err, backup.ErrNotEncrypted) {
		fmt.Fprintf(os.Stderr, "该文件不是加密备份（无需解密）：%s\n", *in)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "加密备份文件已损坏：%v\n", err)
		os.Exit(2)
	}
	if !*force {
		if _, statErr := os.Stat(*out); statErr == nil {
			fmt.Fprintf(os.Stderr, "目标文件已存在：%s（确认覆盖请加 -force）\n", *out)
			os.Exit(1)
		}
	}

	// 按文件头里的密钥模式取材料：机器密钥只读、不创建（缺失=明确失败）。
	var machineMaster, pass []byte
	switch header.KeyMode {
	case backup.KeyModeMachine:
		key, kerr := backup.LoadMachineKey(*dataDirFlag)
		if kerr != nil {
			fmt.Fprintf(os.Stderr, "无法解密：%v\n", kerr)
			os.Exit(2)
		}
		machineMaster = key
	case backup.KeyModePassphrase:
		p, perr := resolveCLIPassphrase(*passphrase, *passphraseStdin)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "读取口令失败：%v\n", perr)
			os.Exit(1)
		}
		if strings.TrimSpace(p) == "" {
			fmt.Fprintln(os.Stderr, "该备份用口令加密，请用 -passphrase / 环境变量 ARBITER_BACKUP_PASSPHRASE / -passphrase-stdin 提供口令")
			os.Exit(2)
		}
		pass = []byte(p)
	}

	if _, derr := backup.DecryptFile(*out, *in, machineMaster, pass); derr != nil {
		if errors.Is(derr, backup.ErrSameFile) {
			fmt.Fprintln(os.Stderr, "拒绝解密：-in 与 -out 指向同一个文件（会丢数据）；请指定另一个 -out 路径")
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "解密失败：%v\n", derr)
		os.Exit(2)
	}
	if fi, statErr := os.Stat(*out); statErr == nil {
		fmt.Printf("已解密：%s → %s（%d 字节，密钥模式 %s）\n", *in, *out, fi.Size(), header.KeyMode)
	} else {
		fmt.Printf("已解密：%s → %s（密钥模式 %s）\n", *in, *out, header.KeyMode)
	}
}

// resolveCLIPassphrase 按优先级取口令：-passphrase > 环境变量 ARBITER_BACKUP_PASSPHRASE > stdin。
//
// 为什么支持环境变量/stdin：-passphrase 会进入命令行历史（PowerShell PSReadLine）与
// 进程列表（本机其它用户可读 argv），口令应当走不出现在 argv 的通道。
// stdin 用 -passphrase-stdin 显式开启（只读一行，去掉行尾 CR/LF，其余空格保留）。
func resolveCLIPassphrase(flagValue string, fromStdin bool) (string, error) {
	if strings.TrimSpace(flagValue) != "" {
		return flagValue, nil
	}
	if v := os.Getenv("ARBITER_BACKUP_PASSPHRASE"); strings.TrimSpace(v) != "" {
		return v, nil
	}
	if fromStdin {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("读取标准输入失败：%w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" {
			return "", fmt.Errorf("标准输入为空：请把口令写到 stdin 的一行里")
		}
		return line, nil
	}
	return "", nil
}
