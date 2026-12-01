package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Printf("task-arbiter %s\n用法: arbiter <serve|service|addr|import|verify|version>\n", core.Version)
		return
	}
	switch os.Args[1] {
	case "version":
		fmt.Printf("task-arbiter %s\n", core.Version)
	case "import":
		importCmd(os.Args[2:])
	case "verify":
		verifyCmd(os.Args[2:])
	case "serve":
		serveCmd(os.Args[2:])
	case "service":
		serviceCmd(os.Args[2:])
	case "addr":
		addrCmd(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "未知命令：%s\n", os.Args[1])
		os.Exit(2)
	}
}

// dataDir / logDir 允许用环境变量覆盖，方便把仓库放到别的盘或做多实例隔离。
func dataDir() string {
	if v := os.Getenv("ARBITER_DATA_DIR"); v != "" {
		return v
	}
	return "data"
}

func logDir() string {
	if v := os.Getenv("ARBITER_LOG_DIR"); v != "" {
		return v
	}
	return "logs"
}

func defaultDB() string {
	return filepath.Join(dataDir(), "arbiter.db")
}

func importCmd(args []string) {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径")
	src := fs.String("from", "", "v1 state.json 路径")
	_ = fs.Parse(args)
	if *src == "" {
		log.Fatal("用法: arbiter import -from <state.json> [-db data/arbiter.db]")
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()
	st, err := db.ImportLegacyInto(*src)
	if err != nil {
		log.Fatalf("导入失败：%v", err)
	}
	fmt.Printf("已导入 %s → %s：时间块 %d，任务 %d，租约 %d，令牌 %d，登记 %d\n",
		*src, *dbPath, len(st.Timetable.Blocks), len(st.Tasks), len(st.Leases), len(st.Debts), len(st.Registry))
}

func serveCmd(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径")
	addr := fs.String("addr", "auto", "监听地址；默认 auto=自动挑空闲端口（8787→8788→8790-8799）")
	importFrom := fs.String("import", "", "启动前先导入 v1 state.json")
	probeMode := fs.String("probe", "real", "探针模式：real=真实 / fake=固定值（仅测试用，让 A/B 在同等条件比较）")
	shadow := fs.Bool("shadow", false, "影子模式：写请求只记录不生效（切换演练用）")
	_ = fs.Parse(args)

	// 支持 -addr auto：挑一个没被占的端口，并把结果写进 data/addr.txt
	// serve 是临时/观测实例，不写 addr.txt（那个文件只表示"对外服务地址"，由 service 写）
	resolved, err := resolveAddr(*addr, serveCandidates(), false)
	if err != nil {
		log.Fatalf("自动选端口失败：%v", err)
	}
	*addr = resolved

	db, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	if *importFrom != "" {
		st, err := db.ImportLegacyInto(*importFrom)
		if err != nil {
			log.Fatalf("导入失败：%v", err)
		}
		log.Printf("已导入 %s：时间块 %d", *importFrom, len(st.Timetable.Blocks))
	}

	var probes core.Probes
	if *probeMode == "fake" {
		probes = fakeProbes{}
	} else {
		probes = adapters.New([]string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail"})
	}

	// Ctrl+C / 关窗口时先收尾再退出，别把 SQLite 写到一半
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopServe, err := runServeWithDB(db, *addr, probes, *shadow)
	if err != nil {
		log.Fatalf("启动失败：%v", err)
	}

	<-ctx.Done()
	log.Printf("收到退出信号，5 秒内收尾…")
	stopServe()
	log.Printf("已退出")
}

// runServe 开库、起过期清理循环、监听 HTTP，返回一个"优雅停止"函数。
// service 模式复用同一套逻辑（SCM 没有 Ctrl+C，只能靠 Stop 请求调 stop）。
func runServe(addr, dbPath string, probes core.Probes) (func(), error) {
	return runServeShadow(addr, dbPath, probes, false)
}

// runServeShadow 允许开启影子写模式（服务模式不需要，所以单独一个入口）。
func runServeShadow(addr, dbPath string, probes core.Probes, shadow bool) (func(), error) {
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开库失败：%w", err)
	}
	stop, err := runServeWithDB(db, addr, probes, shadow)
	if err != nil {
		db.Close()
		return nil, err
	}
	return stop, nil
}

func runServeWithDB(db *store.DB, addr string, probes core.Probes, shadow bool) (func(), error) {
	// 先绑定再起服务：端口被占时必须立刻失败，否则会出现
	// "服务状态 Running、实际没在服务"的假象（换台机器 8788 被别的东西占了就是这样）。
	ln, err := listenOn(addr)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败：%w", addr, err)
	}

	go startExpiryLoop(db)

	srv := api.New(db, probes)
	pruneHistoryAtStartup(db, srv)
	var handler http.Handler = srv.Handler()
	if shadow {
		handler = api.ShadowHandler(handler, filepath.Join(logDir(), "shadow-writes.log"))
		log.Printf("影子模式：写请求只记录到 logs/shadow-writes.log，不生效")
	}
	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Printf("task-arbiter %s 监听 http://%s", core.Version, addr)
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("服务异常退出：%v", err)
		}
	}()

	return func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("优雅退出超时：%v", err)
		}
		db.Close()
	}, nil
}

// pruneHistoryAtStartup 按当前设置的留存天数裁一次实测耗时历史。
//
// 为什么启动时裁、而不是只靠「改设置时裁」：服务重装/换机/回滚后，库里保留的
// 设置可能早就是「30 天」，而 CSV 还留着更早的记录；不裁会一直长。
// 失败只记日志、不影响启动（统计是旁路，不能挡住服务）。
//
// serve 与 service run 两条路径都会走到 runServeWithDB，所以挂在这里就够了。
func pruneHistoryAtStartup(db *store.DB, srv *api.Server) {
	st, err := db.Load()
	if err != nil {
		log.Printf("启动裁剪历史：读设置失败（跳过）：%v", err)
		return
	}
	n, err := srv.PruneDurations(st.Settings.HistoryRetentionDays, time.Now())
	if err != nil {
		log.Printf("启动裁剪历史失败（不影响启动）：%v", err)
		return
	}
	if n > 0 {
		log.Printf("启动裁剪历史：按 %d 天留存删除 %d 条", st.Settings.HistoryRetentionDays, n)
	}
}

// startExpiryLoop 每分钟清理一次过期租约：
// 过期先标记，宽限后持有进程还活着就保留（overrun），否则释放。
func startExpiryLoop(db *store.DB) {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	const grace = 60 * time.Minute
	for range t.C {
		// 走 UpdateIf：与 API 写共用同一把锁，避免丢更新；没变化就不写盘
		err := db.UpdateIf(func(st *core.State) bool {
			kept, changed := core.MarkExpired(st.Leases, time.Now(), grace, adapters.PIDAlive)
			if changed {
				st.Leases = kept
			}
			return changed
		})
		if err != nil {
			log.Printf("过期清理失败：%v", err)
		}
	}
}

// verifyCmd 读取库并打印实体计数，供迁移脚本验收用。
func verifyCmd(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径")
	_ = fs.Parse(args)
	db, err := store.Open(*dbPath)
	if err != nil {
		fmt.Printf("FAIL 打开库失败：%v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	st, err := db.Load()
	if err != nil {
		fmt.Printf("FAIL 读取失败：%v\n", err)
		os.Exit(1)
	}
	ver, _ := db.StoredSchemaVersion()
	fmt.Printf("OK schema=%d blocks=%d tasks=%d leases=%d debts=%d registry=%d protected=%d signinLog=%d termStart=%s\n",
		ver, len(st.Timetable.Blocks), len(st.Tasks), len(st.Leases), len(st.Debts),
		len(st.Registry), len(st.Protected), len(st.SigninLog), st.Settings.TermStart)
}

// fakeProbes 只给 A/B 用：固定值，避免真实 GPU 占用干扰"行为是否一致"的判断。
type fakeProbes struct{}

func (fakeProbes) Snapshot() core.ProbeResult {
	return core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 5, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: 10, CPUOK: true, ForegroundOK: true,
	}
}

// listenOn 绑定地址；失败直接返回错误（调用方据此 fail-fast）。
// 单独抽出来是为了能单测"端口被占时返回错误"。
func listenOn(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return ln, nil
}

// addrFile 记录实际监听的地址，供 wrap-task / 桌面壳 / 其他脚本查询。
func addrFile() string {
	return filepath.Join(dataDir(), "addr.txt")
}

// pickFreeAddr 从候选端口里挑第一个能绑定的；都失败就退到系统分配的临时端口。
// 用于 "-addr auto"：换一台机器时 8787/8788 可能被别人的程序占着。
func pickFreeAddr(candidates []string) (string, error) {
	for _, addr := range candidates {
		ln, err := listenOn(addr)
		if err == nil {
			_ = ln.Close()
			return addr, nil
		}
	}
	ln, err := listenOn("127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	return ln.Addr().String(), nil
}

// serviceCandidates 是服务模式的候选顺序：8787 优先（wrap-task 写死这个端口）。
func serviceCandidates() []string {
	out := []string{"127.0.0.1:8787", "127.0.0.1:8788"}
	for p := 8790; p <= 8799; p++ {
		out = append(out, fmt.Sprintf("127.0.0.1:%d", p))
	}
	return out
}

// serveCandidates 是临时/观测实例的候选顺序：从 8788 起，绝不动生产端口 8787。
func serveCandidates() []string {
	out := []string{"127.0.0.1:8788"}
	for p := 8790; p <= 8799; p++ {
		out = append(out, fmt.Sprintf("127.0.0.1:%d", p))
	}
	return out
}

// resolveAddr 把 "-addr auto" 变成具体地址。
//
// candidates：auto 时的候选顺序（服务模式从 8787 起，serve 模式从 8788 起，
//
//	避免 v1 停着时观测实例误占生产端口）。
//
// record：是否把结果写进 data/addr.txt。只有"这就是对外服务地址"时才写，
//
//	否则观测实例会把生产地址记录覆盖掉。
func resolveAddr(addr string, candidates []string, record bool) (string, error) {
	if addr != "auto" {
		if record {
			if err := writeAddrFile(addr); err != nil {
				log.Printf("警告：写 %s 失败：%v", addrFile(), err)
			}
		}
		return addr, nil
	}
	picked, err := pickFreeAddr(candidates)
	if err != nil {
		return "", err
	}
	log.Printf("自动选择监听地址：%s（候选：%v）", picked, candidates)
	if record {
		if err := writeAddrFile(picked); err != nil {
			log.Printf("警告：写 %s 失败：%v", addrFile(), err)
		}
	}
	return picked, nil
}

func writeAddrFile(addr string) error {
	if err := os.MkdirAll(filepath.Dir(addrFile()), 0o755); err != nil {
		return err
	}
	return os.WriteFile(addrFile(), []byte(addr+"\n"), 0o644)
}

// addrCmd 打印当前记录的监听地址（脚本/桌面壳用它，避免硬编码端口）。
func addrCmd(args []string) {
	fs := flag.NewFlagSet("addr", flag.ExitOnError)
	_ = fs.Parse(args)
	b, err := os.ReadFile(addrFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "没有找到 %s（服务还没启动过，或用了固定地址但没写文件）\n", addrFile())
		os.Exit(1)
	}
	fmt.Print(string(b))
}
