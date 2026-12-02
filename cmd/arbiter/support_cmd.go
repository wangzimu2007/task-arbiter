package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/supportbundle"
)

// supportBundleCmd 生成脱敏诊断包（T6）：
//
//	arbiter support bundle -db data\arbiter.db -out support.zip [-data-dir data] [-log-lines 300]
//
// 只读打开 DB，可在服务运行时执行；不包含数据库本体/令牌/密钥/任务标题。
func supportBundleCmd(args []string) int {
	// 支持 `arbiter support bundle ...` 与 `arbiter support ...` 两种写法。
	if len(args) > 0 && args[0] == "bundle" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("support bundle", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径（只读；不存在则报错）")
	out := fs.String("out", "", "输出 zip 路径（默认 support-bundle-<时间>.zip）")
	dataDir := fs.String("data-dir", "", "数据目录（默认 DB 所在目录；日志在 <data-dir>/logs）")
	logLines := fs.Int("log-lines", 300, "每份日志/指标保留的尾部行数")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "用法：arbiter support bundle [-db <path>] [-out <zip>] [-data-dir <dir>] [-log-lines N]")
		return 2
	}
	path := *out
	if path == "" {
		path = "support-bundle-" + time.Now().Format("20060102-150405") + ".zip"
	}
	info := buildinfo.Snapshot()
	got, err := supportbundle.Build(supportbundle.Options{
		DBPath:   *dbPath,
		DataDir:  *dataDir,
		OutPath:  path,
		LogLines: *logLines,
		Version:  info.Version,
		Commit:   info.Commit,
		BuildAt:  info.BuildTime,
	})
	if err != nil {
		fmt.Printf("FAIL 生成诊断包失败：%v\n", err)
		return 1
	}
	st, _ := os.Stat(got)
	size := int64(0)
	if st != nil {
		size = st.Size()
	}
	fmt.Printf("OK 诊断包已生成：%s（%d 字节）\n", got, size)
	fmt.Println("提示：包内已脱敏（不含数据库本体/令牌/密钥/任务标题）；发送前可再人工检查一遍。")
	return 0
}
