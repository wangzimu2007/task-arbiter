package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/clockguard"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/metrics"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Printf("task-arbiter %s\n用法: arbiter <serve|service|status|addr|import|migrate|verify|audit|backup|recover|support|notify-token|version>\n", buildinfo.Snapshot().Version)
		return
	}
	switch os.Args[1] {
	case "version":
		versionCmd(os.Args[2:])
	case "status":
		statusCmd(os.Args[2:])
	case "import":
		importCmd(os.Args[2:])
	case "migrate":
		migrateCmd(os.Args[2:])
	case "verify":
		os.Exit(verifyCmd(os.Args[2:]))
	case "audit":
		auditCmd(os.Args[2:])
	case "backup":
		backupCmd(os.Args[2:])
	case "recover":
		recoverCmd(os.Args[2:])
	case "support":
		os.Exit(supportBundleCmd(os.Args[2:]))
	case "notify-token":
		notifyTokenCmd(os.Args[2:])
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

// serveAllowUnverifiedDesktop 表示本次进程是否允许「测试/A-B 逃生开关」生效。
//
// 只有 serveCmd 在 `-probe fake` + 环境变量为真时才置 true；service 模式不经过
// serveCmd → 永远 false（生产不允许跳过桌面进程身份校验）。
var serveAllowUnverifiedDesktop bool

// allowUnverifiedDesktopForServe 判定逃生开关是否可以生效：必须同时是 fake 探针与
// 环境变量真值（1/true）。与 cmd/desktop 的 A/B 场景配套，生产服务不满足任一条件。
func allowUnverifiedDesktopForServe(probeMode, envVal string) bool {
	if !strings.EqualFold(strings.TrimSpace(probeMode), "fake") {
		return false
	}
	v := strings.TrimSpace(envVal)
	return v == "1" || strings.EqualFold(v, "true")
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

// acquireWriteLock 抢「库写锁」（单写者保证，T75-A）。
//
// 长驻写者（serve / service run）启动前必须先拿到它：同一个库只允许一个写者，
// 拿不到就拒绝启动——绝不降级成「不带锁继续跑」，那正是审计里两边全量写、
// 对方修改被静默覆盖的路径。排他由操作系统句柄/文件锁保证，进程崩溃时自动释放；
// 细节见 internal/store/lock.go 与 docs/SINGLE-WRITER.md。
func acquireWriteLock(dbPath string) (*store.Lock, error) {
	lk, err := store.AcquireLock(dbPath)
	if err != nil {
		return nil, fmt.Errorf("库写锁获取失败：%w", err)
	}
	log.Printf("已取得库写锁：%s（pid=%d）", lk.Path(), os.Getpid())
	return lk, nil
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
	addr := fs.String("addr", "auto", "监听地址；默认 auto=自动挑空闲端口（8787→8788→8790-8850）")
	importFrom := fs.String("import", "", "启动前先导入 v1 state.json")
	probeMode := fs.String("probe", "real", "探针模式：real=真实 / fake=固定值（仅测试用，让 A/B 在同等条件比较）")
	shadow := fs.Bool("shadow", false, "影子模式：写请求只记录不生效（切换演练用）")
	// T70：结构化日志开关。默认 text 保持旧行为（现有脚本用 grep 看日志）；
	// json 时每行一个 JSON 对象，标准库 log 的旧行也会被桥接成 JSON。
	// 空串 = 读环境变量 ARBITER_LOG_FORMAT，再缺省 text。
	logFormat := fs.String("log-format", "", "日志格式：text（默认，保持旧行为）/ json（每行一个 JSON 对象）")
	// T52：可选 LAN TLS（默认关；两个参数都不给时行为与之前完全一致）。
	tlsOpts := addTLSFlags(fs)
	_ = fs.Parse(args)

	// T70：日志格式先解析（非法值直接拒绝启动，不静默回退成 text——否则用户以为开了 JSON）。
	format, fmtErr := obslog.ResolveFormat(*logFormat)
	if fmtErr != nil {
		log.Fatalf("日志格式无效：%v", fmtErr)
	}
	if initErr := obslog.Init(format, os.Stderr); initErr != nil {
		log.Fatalf("初始化结构化日志失败：%v", initErr)
	}

	// TLS 参数先验一遍：证书读不出来/只有一个参数就拒绝启动（不静默降级成 HTTP）。
	tlsCfg, tlsFingerprint, tlsErr := tlsOpts.Validate()
	if tlsErr != nil {
		log.Fatalf("TLS 配置无效：%v", tlsErr)
	}
	if tlsCfg != nil {
		log.Printf("LAN TLS 已配置：证书 %s，叶证书 SHA-256 指纹 %s", tlsOpts.CertFile, tlsFingerprint)
	}
	netOpts := serveNetOptions{
		TLSConfig:          tlsCfg,
		TLSFingerprint:     tlsFingerprint,
		LoopbackCandidates: serveCandidates(),
	}

	// T75-A 单写者：先抢库写锁，再以写方式开库。抢不到说明另一个写者（Windows 服务
	// 或另一个 serve）正在用同一个库——直接拒绝启动；两个进程各自全量写会让对方的
	// 修改静默丢失。排他由内核句柄保证，崩溃残留文件不影响启动（见 internal/store/lock.go）。
	lock, err := acquireWriteLock(*dbPath)
	if err != nil {
		log.Fatalf("拒绝启动（单写者保证）：%v", err)
	}
	defer func() { _ = lock.Release() }()

	// 先开库：监听地址要看库里的 lanAccess —— "-addr auto" 且开了局域网时绑 0.0.0.0。
	// 显式 -addr（如 127.0.0.1:8787）不受设置影响，照旧生效。
	db, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	// 读设置决定监听地址；读失败不拦启动，按默认（仅本机）处理。
	settings, serr := db.Settings()
	if serr != nil {
		log.Printf("警告：读设置失败，按默认（仅本机）监听：%v", serr)
	}

	// 支持 -addr auto：挑一个没被占的端口，并把结果写进 data/addr.txt
	// serve 是临时/观测实例，不写 addr.txt（那个文件只表示"对外服务地址"，由 service 写）；
	// 但两条入口都会公布 %LOCALAPPDATA%\arbiter\service-addr.json（见 runServeWithDB）。
	resolved, err := resolveListenAddr(*addr, settings, serveCandidates(), false)
	if err != nil {
		log.Fatalf("自动选端口失败：%v", err)
	}
	*addr = resolved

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
		probes = adapters.New(adapters.DefaultForegroundPatterns())
	}

	// T22 第四轮（复审 P2-3）：测试/A-B 逃生开关收紧 —— 必须同时满足
	// 「serve -probe fake」与「ARBITER_ALLOW_UNVERIFIED_DESKTOP=1」。用户自跑 serve 时
	// 即使 HKCU 环境被污染，只要不是 -probe fake 也不会生效；service 模式永不生效。
	serveAllowUnverifiedDesktop = allowUnverifiedDesktopForServe(*probeMode, os.Getenv(apibase.DesktopAllowUnverifiedEnv))

	// Ctrl+C / 关窗口时先收尾再退出，别把 SQLite 写到一半
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// T48：设备事实探针（展示 + 告警，不参与准入；-probe fake 时用禁用结构）。
	var devProber devices.Snapshotter = devices.NewProber()
	if *probeMode == "fake" {
		devProber = devices.DisabledProber("probe=fake")
	}
	stopServe, err := runServeWithDB(db, *addr, probes, devProber, *shadow, netOpts)
	if err != nil {
		log.Fatalf("启动失败：%v", err)
	}

	<-ctx.Done()
	log.Printf("收到退出信号：优雅停止（上限 %s，可用 %s 调整）…", shutdownTimeoutFromEnv(), EnvStopTimeoutSec)
	stopServe()
	log.Printf("已退出")
}

// serveNetOptions 是监听相关的启动参数（T52：可选 LAN TLS）。
//
// 单独一个结构体而不是继续加函数参数：runServeWithDB 已经被单测直接调用，
// 加一个空值结构体的默认语义就是「与加 TLS 之前完全一致」。
type serveNetOptions struct {
	// TLSConfig 非 nil 且监听的是通配地址时，LAN 监听走 HTTPS；nil = 全明文（默认）。
	TLSConfig *tls.Config
	// TLSFingerprint 是叶证书 SHA-256（小写 hex）：启动日志与 /api/lan-info 用。
	TLSFingerprint string
	// LoopbackCandidates 是「开 TLS 时额外起一条本机 HTTP 监听」的候选回环地址。
	// 空 = 用 serviceCandidates()（服务模式）。
	LoopbackCandidates []string
}

// runServe 开库、起过期清理循环、监听 HTTP，返回一个"优雅停止"函数。
// service 模式复用同一套逻辑（SCM 没有 Ctrl+C，只能靠 Stop 请求调 stop）。
func runServe(addr, dbPath string, probes core.Probes, devProber devices.Snapshotter, netOpts serveNetOptions) (func(), error) {
	return runServeShadow(addr, dbPath, probes, devProber, false, netOpts)
}

// runServeShadow 允许开启影子写模式（服务模式不需要，所以单独一个入口）。
func runServeShadow(addr, dbPath string, probes core.Probes, devProber devices.Snapshotter, shadow bool, netOpts serveNetOptions) (func(), error) {
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开库失败：%w", err)
	}
	stop, err := runServeWithDB(db, addr, probes, devProber, shadow, netOpts)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return stop, nil
}

// T53 优雅停止的超时配置。
//
// 语义：服务收到停止信号后，最多等这么久让在途 HTTP 请求收尾（http.Server.Shutdown）；
// 超时后照常关库退出（日志里会写「优雅停止超时」）。默认 5 秒与旧行为一致。
// 为什么可配：Windows 服务停服时 SCM 默认只给 30 秒（含 StopPending 等待）；
// 慢请求多时可调大，演练/单测可调小。
const (
	// EnvStopTimeoutSec 是优雅停止超时（整数秒；<=0 或非法值按默认处理）。
	EnvStopTimeoutSec = "ARBITER_STOP_TIMEOUT_SEC"
	// defaultStopTimeout 是默认停止超时。
	defaultStopTimeout = 5 * time.Second
)

// shutdownTimeoutFromEnv 解析停止超时；非法值回退默认并留一行日志（不拦停止）。
func shutdownTimeoutFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv(EnvStopTimeoutSec))
	if raw == "" {
		return defaultStopTimeout
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		log.Printf("警告：%s=%q 不是正整数，优雅停止超时按默认 %s", EnvStopTimeoutSec, raw, defaultStopTimeout) //nolint:gosec // 值已用 %q 转义（换行/控制字符不可注入），且来自环境变量而非 HTTP 入参，无法伪造日志行
		return defaultStopTimeout
	}
	return time.Duration(n) * time.Second
}

func runServeWithDB(db *store.DB, addr string, probes core.Probes, devProber devices.Snapshotter, shadow bool, netOpts serveNetOptions) (func(), error) {
	// R2-02/03 / R3-V1 A2/A3：空库/新库首次启动初始化基础容量（cpu=2/gpu=0/foreground=1/network=1）。
	// 已有配置（含显式零容量/空对象）不回填；之后可用 /api/resources 显式调整。
	if seeded, err := db.EnsureDefaultResources(core.DefaultEmptyMachineResources()); err != nil {
		return nil, fmt.Errorf("初始化默认资源失败：%w", err)
	} else if seeded {
		log.Printf("空库初始化基础资源容量：cpu=2 gpu=0 foreground=1 network=1（可用 POST/PUT /api/resources 调整）")
	}
	// 历史/新环境：runtime-batch 登记项可能缺 mode（registry-truth 告警）。
	// 启动时幂等补 background，只改字段，不参与准入/调度。
	if err := backfillRegistryModes(db); err != nil {
		return nil, err
	}
	// T74：启动即记录生效时区。Go 的 time.Local 在进程首次使用时缓存，运行中修改
	// 系统时区不会热更新到本进程；所以这里把「本进程按哪个时区解释时间」写进日志，
	// 并在文档里明确：改时区后需重启服务（否则时间表/签到窗口按旧时区生效）。
	log.Printf("本机时区：%s；时间表/签到窗口/审计时间戳按此时区解释（系统时区变更后需重启服务才生效）",
		localZoneText(time.Now()))
	// 先绑定再起服务：端口被占时必须立刻失败，否则会出现
	// "服务状态 Running、实际没在服务"的假象（换台机器 8788 被别的东西占了就是这样）。
	ln, err := listenOn(addr)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败：%w", addr, err)
	}

	// T52：TLS 只作用于 **LAN 通配监听**。本机调试/桌面端/脚本永远走明文回环监听，
	// 这样开 TLS 不会要求本机客户端信任自签证书，也保住「loopback 仍 HTTP」的约束。
	wildcard := isWildcardListen(addr)
	tlsActive := netOpts.TLSConfig != nil && wildcard
	var loopbackLn net.Listener
	switch {
	case tlsActive:
		lanPort := listenerPort(ln)
		candidates := netOpts.LoopbackCandidates
		if len(candidates) == 0 {
			candidates = serviceCandidates()
		}
		loopbackAddr, lerr := pickLoopbackHTTPAddr(candidates, lanPort)
		if lerr != nil {
			_ = ln.Close()
			return nil, lerr
		}
		loopbackLn, err = listenOn(loopbackAddr)
		if err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("监听本机 HTTP 回退地址 %s 失败：%w", loopbackAddr, err)
		}
		ln = tls.NewListener(ln, netOpts.TLSConfig)
		// 公布的是**本机 HTTP** 地址：桌面端/脚本不需要改协议或信任自签证书。
		publishServiceAddr(loopbackLn.Addr().String())
		log.Printf("LAN TLS 已启用：%s 走 HTTPS，本机回退 %s 走 HTTP（叶证书指纹 %s）",
			addr, loopbackLn.Addr().String(), netOpts.TLSFingerprint)
	case netOpts.TLSConfig != nil:
		log.Printf("警告：已配置 -tls-cert/-tls-key，但监听地址 %s 仅本机；"+
			"loopback 保持 HTTP，TLS 未生效（开启局域网后才会用 HTTPS 监听）", addr)
		// 监听成功 → 公布地址：桌面端优先读这个文件，不必扫端口（serve 与 service run
		// 都走这里，所以两个入口都覆盖）。公布的是 listener 真实地址，不是命令行参数。
		publishServiceAddr(ln.Addr().String())
	default:
		publishServiceAddr(ln.Addr().String())
	}

	// T76：后台协程统一走 safego 兜底 —— 一次写失败/探针 panic 不能让常驻服务退出。
	// T58/T59 起过期循环还要投通知/健康事件，需要 srv，所以改为创建 srv 之后再启动。

	srv := api.New(db, probes)
	srv.HolderPIDAlive = adapters.PIDAlive
	// T48：设备事实探针（展示 + 告警，不参与准入；-probe fake 时用禁用结构）。
	srv.Devices = devProber

	// ADB 模拟器前台检测（可选）：settings 优先，环境变量兜底；每轮采集读一次 settings，
	// 改开关后最多等一个缓存 TTL（8s），不需要重启服务。
	if p, ok := devProber.(*devices.Prober); ok {
		p.SetAdbOptionsProvider(func() devices.AdbOptions {
			o := devices.AdbOptionsFromEnv()
			st, err := db.Settings()
			if err != nil {
				return o
			}
			if st.ADBForegroundEnabled {
				o.Enabled = true
			}
			if v := strings.TrimSpace(st.ADBPath); v != "" {
				o.Path = v
			}
			if v := strings.TrimSpace(st.ADBSerial); v != "" {
				o.Serial = v
			}
			return o
		})
	}
	// T46：自动绑定 CPU 亲和性的真实设置器（默认关，settings.cpuAffinityAuto=true 才用）。
	srv.AffinitySetter = adapters.SetProcessAffinity
	// T46：每核 30s 利用率滚动窗口（放置建议用）。每 5s 两次 WinAPI 调用，开销可忽略；
	// 探针是真实 Windows 实现时才需要（fake 探针没有每核数据）。
	coreUtilCtx, stopCoreUtil := context.WithCancel(context.Background())
	if ap, ok := probes.(*adapters.Probes); ok {
		safego.Go("core-util-sampler", func() { ap.StartCoreUtilSampler(coreUtilCtx) })
	}
	log.Printf("CPU 拓扑：%s", apibase.FormatCPUTopologyLog(srv.CPUTopologyFacts()))
	// 局域网令牌落到"数据目录"（ARBITER_DATA_DIR 或默认 data），与 addr.txt 同级；
	// 不显式指定的话 base 会跟随数据库目录 —— -db 指到别处时两个目录会分家。
	srv.DataDir = dataDir()
	// T42：legacy settings.notifyWechatURL → 渠道文件的一次性迁移（幂等；URL 不进日志）。
	// 必须在 DataDir 设好之后调用（渠道文件落在数据目录）。
	srv.EnsureNotifyChannels()
	// T58：过期租约/让路超时/服务降级事件都从这个 60s 循环里产生并投通知；
	// 放在 DataDir 设好之后启动（通知渠道文件在数据目录）。
	safego.Go("expiry-loop", func() { startExpiryLoop(db, probes, srv) })
	// 本地模型 holder 租约续期/失联回收；不杀进程，只维护资源账本。
	safego.Go("local-model-keeper", func() { srv.RunLocalModelMaintenance(context.Background()) })
	// 访问控制里的 Host 校验要知道服务端口（localhost 主机名必须与服务端口一致）；
	// 传 listener 的真实地址，-addr auto 挑出来的端口才算数。
	// T52：开了 TLS 时局域网监听是 HTTPS，本机客户端走另一条明文回环监听 ——
	// 桌面身份反查 PID 的「本地端口」必须是本机客户端实际连的那条，所以用回环地址。
	if loopbackLn != nil {
		srv.ListenAddr = loopbackLn.Addr().String()
	} else {
		srv.ListenAddr = ln.Addr().String()
	}
	// T52：把 TLS 事实告诉 API 层（/api/lan-info 只给已认证桌面端看指纹；
	// Origin 校验在 TLS 下额外接受 https 同源）。
	srv.TLSEnabled = tlsActive
	if tlsActive {
		srv.TLSCertFingerprint = netOpts.TLSFingerprint
	}
	// T34：资源趋势采样（启动即采一次，之后每 60s；保留 7 天，启动时 + 每天裁一次）。
	// 写 <数据目录>/logs/metrics.csv，与 API 的 MetricsLogPath 同一约定（srv.DataDir 已设）。
	metricsCtx, stopMetrics := context.WithCancel(context.Background())
	metrics.NewSampler(metrics.Path(srv.DataDir), probes).Start(metricsCtx)
	pruneHistoryAtStartup(db, srv)
	// 启动时无条件准备好令牌，并同步 %PROGRAMDATA%\arbiter\lan-token.txt 副本：
	//  - 严格模式/局域网开启时立刻可用（懒生成会把桌面端/脚本挡在门外）；
	//  - 平时也保证 ACL 已按当前运行身份收紧、副本存在，权限策略只有一份事实来源。
	tokenPath := srv.LANTokenPath()
	srv.LANToken()
	log.Printf("局域网令牌已就绪：%s（机器级副本在 %%PROGRAMDATA%%\\arbiter\\lan-token.txt）", tokenPath)
	// T22 加固：桌面 capability —— 服务启动即生成并落盘（服务重启即轮换），
	// 桌面端/敏感操作要用。日志只给路径，绝不打印 capability 值（Ensure 内部已打）。
	srv.EnsureDesktopCapability()
	// T22 加固第二轮（P1 身份层）：桌面端进程身份 pin（部署脚本在替换 exe 后写入）。
	// fail-closed：pin 缺失/不合法时带桌面标记的请求 403，普通读与调度脚本不受影响。
	// 测试/A-B 专用逃生开关：只跳过「进程身份」，cap 仍必须正确。
	// 是否允许生效由 serveCmd 判定（必须 -probe fake + 环境变量=1）；service 模式永不生效。
	if serveAllowUnverifiedDesktop {
		srv.AllowUnverifiedDesktop = true
		log.Printf("警告：%s=1 且 -probe fake —— 带桌面标记但未验证进程身份的请求将被放行（仅供测试/A-B 对拍，生产禁用）",
			apibase.DesktopAllowUnverifiedEnv)
	}
	srv.EnsureDesktopIdentity()
	// T32/T59：启动时立即检查一次自动快照，之后每小时检查（距上次满 interval 小时才真的拍）。
	// 调度与失败审计/通知/state 暴露都在 apibase（注入 s.CurTime，单测可拨时钟）；
	// 数据目录与服务端运行时文件同源（ARBITER_DATA_DIR 或默认 data），不写死。
	backupCtx, stopBackup := context.WithCancel(context.Background())
	srv.StartBackupAuto(backupCtx)
	// CARD-A：空闲时定期测真实带宽，按实测 80% 自动更新 networkBudgetKBps。
	// 首轮延迟 1 分钟；有租约时跳过；失败不覆盖已有预算。
	speedCtx, stopSpeed := context.WithCancel(context.Background())
	safego.Go("network-speedtest", func() { srv.RunNetworkSpeedTestLoop(speedCtx, 24*time.Hour) })
	// 局域网相关提示：开了就先把令牌准备好（启动时读一次/没有就生成），日志只给路径不给内容；
	// 如果设置开了但显式 -addr 绑的是仅本机地址，要说清楚"为什么不生效"。
	if settings, err := db.Settings(); err == nil {
		// 严格模式（本机也要令牌）说明：令牌已在上面无条件准备好，这里只补日志。
		if settings.LocalAuthRequired {
			log.Printf("严格模式已开启：本机请求也要令牌（health 豁免），令牌文件 %s", tokenPath)
		}
		switch {
		case settings.LANAccess && isWildcardListen(addr):
			log.Printf("局域网访问已开启：令牌文件 %s", srv.LANTokenPath())
		case settings.LANAccess:
			log.Printf("警告：设置里 lanAccess=true，但显式 -addr 绑定的是 %s（仅本机）；"+
				"要让局域网访问生效，请用 -addr auto 重启或重装服务", addr)
		}
	}
	handler := srv.Handler()
	if shadow {
		handler = api.ShadowHandler(handler, filepath.Join(logDir(), "shadow-writes.log"))
		log.Printf("影子模式：写请求只记录到 logs/shadow-writes.log，不生效")
	}
	httpSrv := newHTTPServer(handler)
	safego.Go("http-serve", func() {
		// 监听日志明确写清"谁能连"：仅本机 / 局域网需令牌。
		// 这行是排障第一现场（用户装完发现手机连不上，先看这里绑的是哪个地址）。
		note := "仅本机"
		if isWildcardListen(addr) {
			note = "局域网，需令牌"
			if tlsActive {
				note = "局域网 HTTPS，需令牌"
			}
		}
		log.Printf("task-arbiter %s 监听 %s（%s）", buildinfo.Snapshot().Version, addr, note)
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("服务异常退出：%v", err)
		}
	})
	// TLS 模式下额外的那条本机明文 HTTP 监听：桌面端/脚本/调度器照旧连它。
	if loopbackLn != nil {
		safego.Go("http-serve-loopback", func() {
			log.Printf("task-arbiter %s 本机监听 %s（HTTP，供桌面端/脚本）", core.Version, loopbackLn.Addr().String())
			if err := httpSrv.Serve(loopbackLn); err != nil && err != http.ErrServerClosed {
				log.Printf("本机监听异常退出：%v", err)
			}
		})
	}

	return func() {
		// T53 优雅停止顺序（任何一步失败都不阻止后续收尾）：
		//  1) 标记「正在停止」：/api/acquire 立刻 503 service_stopping，不再签发新租约；
		//  2) 写审计 service_stopping（此时库还开着）：detail 带运行中任务/活跃租约快照，
		//     证明停止时没有硬断任务、也没有偷偷释放；
		//  3) 停旁路采样（只写旁路数据，停了就不必等）；
		//  4) 等在途请求在超时内收尾（超时可用 ARBITER_STOP_TIMEOUT_SEC 调整）。
		//  运行中的任务不在这里处理（不杀进程、不改任务状态），重启后按既有过期规则处理。
		timeout := shutdownTimeoutFromEnv()
		srv.BeginShutdown()
		srv.WriteShutdownAudit()
		stopCoreUtil()
		stopMetrics()
		stopSpeed()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("优雅停止超时（上限 %s，可用 %s 调整）：%v", timeout, EnvStopTimeoutSec, err)
		} else {
			log.Printf("优雅停止完成：在途请求已收尾（上限 %s）", timeout)
		}
		// 先停自动备份循环，再关库：避免循环在 Close 之后还去读设置。
		stopBackup()
		// 服务已经不再监听：删掉公布文件，桌面端不用等 /api/health 超时才发现是陈旧地址。
		unpublishServiceAddr()
		_ = db.Close()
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

// startExpiryLoop 每分钟清理一次过期租约、推进抢占状态机（T21）与规则引擎（T24）：
//
//   - 过期先标记，宽限后持有进程还活着就保留（overrun），否则释放；
//   - 让路宽限期已过 → 持有者标记需人工处理（阶段 1 不杀进程）；
//   - preempted 冷却到期 → 自动重排队；
//   - **规则引擎**：探针/时间触发的规则每 60s 评估一次（事件触发规则由 acquire/
//     release 等请求路径携带事件推进，ticker 没有事件可传）；没有启用规则时不采样
//     探针（db.HasEnabledRules 只查 rules 表），无 probe 实现时探针类规则 fail-closed，
//     time/event 规则仍照常评估。
func startExpiryLoop(db *store.DB, probes core.Probes, srv *api.Server) {
	// T74：每轮 tick 采一次「墙钟 vs 单调时钟」漂移（internal/clockguard）。真实睡眠/
	// 唤醒在 Windows 上两个读数同步前进、不会误报；NTP 校时/手工改时间才会触发。
	// 检测到跳变后先把租约墙钟截止时间按跳变量平移，再走原来的过期/宽限判定。
	guard := clockguard.System()
	// 只平移「跳变前一个 tick 已存在」的租约：跳变被检测到之前新建的租约，其截止
	// 时间已经是新墙钟纪元，不能再按旧纪元的跳变量平移（向后跳变会把它误移成过期）。
	tracker := newLeaseClockTracker()
	runExpiryLoop(context.Background(), 60*time.Second, func() {
		jump, jumped := guard.Sample()
		expiryTickAdv(db, probes, srv, jump, jumped, tracker)
	})
}

// leaseClockTracker 记录「上一轮 tick 已经见过的租约 id」。
//
// 为什么需要（T74 边界）：租约截止时间写的是墙钟。系统时间跳变后，检测到跳变时
// 不能把**跳变之后新建**的租约也按跳变量平移——它们的截止时间已经落在新墙钟纪元，
// 再平移一次（尤其向后跳变）会被错误地移成“已过期”。但 core.Time 落库后不带单调
// 读数，单看 StartedAt 无法可靠判断一条租约属于哪个纪元（旧纪元的时间戳可能比新纪元
// 的“现在”更早，也可能更晚）。因此用进程内记忆做保守判定：**上一轮 tick 已见过**的
// 租约一定创建于本次跳变之前，可以平移；本轮才第一次见到的（≤1 个 tick 内新建）
// 保守跳过。
//
// 残余窗口（已写进 docs/BOUNDARIES.md）：跳变前不到一个 tick 内新建、且上一轮还没
// 见过的租约，无法判断纪元，不做平移；极端情况下它仍会受一次跳变影响。服务重启后
// 第一轮 tick 的 seen 为空，这一轮检测到的跳变不会平移任何租约（下一轮恢复正常）。
type leaseClockTracker struct {
	seen map[string]struct{}
}

func newLeaseClockTracker() *leaseClockTracker {
	return &leaseClockTracker{seen: map[string]struct{}{}}
}

// known 报告该租约是否在上一轮 tick 已经存在（= 一定创建于本次跳变之前）。
func (t *leaseClockTracker) known(l core.Lease) bool {
	if t == nil {
		return true // 未接线（单测/特殊调用）：保持“全部平移”的旧行为
	}
	_, ok := t.seen[l.ID]
	return ok
}

// observe 用本轮 tick 看到的租约列表替换记忆（必须在每轮 tick 结束时调用）。
func (t *leaseClockTracker) observe(leases []core.Lease) {
	if t == nil {
		return
	}
	seen := make(map[string]struct{}, len(leases))
	for _, l := range leases {
		seen[l.ID] = struct{}{}
	}
	t.seen = seen
}

// runExpiryLoop 是 ticker 循环骨架：每 interval 跑一次 tick；单轮 panic 只记日志、
// 不终止循环（T76：一次写失败不能让「每分钟清理过期租约」永久停摆）。
//
// 抽成函数是为了可测：生产固定 60s；单测用毫秒级 interval 注入会 panic 的 tick，
// 验证「进程存活 + 日志有记录 + 下一 tick 正常」。
func runExpiryLoop(ctx context.Context, interval time.Duration, tick func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			safego.Do("expiry-tick", tick)
		}
	}
}

// expiryTick 是一轮 tick 的全部工作（清理过期租约 + 推进抢占状态机 + 规则引擎）。
//
// T58：本 tick 产生的「租约刚过期/overrun」「让路超时/需人工」以及服务健康状态迁移
// 都经 srv 投通知（srv=nil 时只写审计，供单测/老调用方使用）。
//
// T74：这是「无跳变信息」的兼容入口；生产循环用 expiryTickAdv 传入
// clockguard 的采样结果（跳变时先平移租约截止时间）。
func expiryTick(db *store.DB, probes core.Probes, srv *api.Server) {
	expiryTickWithJump(db, probes, srv, clockguard.Jump{}, false)
}

// expiryTickWithJump 是同上的显式跳变入口（单测/特殊调用）；不筛选租约（全部平移）。
func expiryTickWithJump(db *store.DB, probes core.Probes, srv *api.Server, jump clockguard.Jump, jumped bool) {
	expiryTickAdv(db, probes, srv, jump, jumped, nil)
}

// expiryTickAdv 在 expiryTick 的基础上处理系统墙钟跳变（T74）。
//
// 语义：
//   - jumped=true 且非 Reset：先 core.RebaseLeaseDeadlinesIf 把租约截止时间按 Delta
//     平移，再走 MarkExpired —— 这样 +2h 的 NTP 跳变不会把还有 30min 的租约判过期，
//     -30min 的回拨也不会让已到期的租约继续占槽；
//   - tracker != nil 时只平移「上一轮 tick 已见过」的租约（见 leaseClockTracker：
//     跳变后新建的租约已经是新墙钟纪元，不能再平移）；tracker=nil 时全部平移；
//   - Reset（单调读数回退）：无法计算可信 Delta，只记审计/日志，**不平移任何时间**；
//   - 规则引擎/时间表**不做任何补偿**：它们是墙钟语义（用户看到的日历就是墙钟），
//     向前跳变漏掉的分钟不补触发，向后跳变重复到达的分钟由「同一分钟只触发一次」
//     去重兜住（见 internal/ruleengine.CooldownOK）。
//
// 审计：每次检测到跳变都写一条 clock_jump 事件（kind 已登记在 docs/AUDIT-LOG.md），
// detail 含跳变方向/秒数/是否平移了租约；写失败只记日志，不影响状态机（旁路语义）。
func expiryTickAdv(db *store.DB, probes core.Probes, srv *api.Server, jump clockguard.Jump, jumped bool, tracker *leaseClockTracker) {
	const (
		grace = 60 * time.Minute
		// maxOverrun：过期租约即使持有进程还活着，最多再占 180 分钟；
		// 与 /api/state 对外展示的 maxOverrunMin 保持一致，防止长命 holder
		//（如 arbiter-mcp）忘记 release 时永久卡槽。
		maxOverrun = 180 * time.Minute
	)
	now := time.Now()
	// 先判断有没有启用规则：规则引擎没启用时唯一的探针消费者是 T58 健康通知。
	hasRules := db.HasEnabledRules()
	// 采样放在锁外（不占着 store 锁等 GPU 查询）。
	var probe core.ProbeResult
	if probes != nil && (hasRules || srv != nil) {
		probe = probes.Snapshot()
	}
	var (
		events           []preempt.Event
		ruleEvents       []ruleengine.AuditEvent
		transitions      []core.LeaseTransition
		rebased          bool
		orphanRecords    []core.OrphanTaskRecord
		forceReclaimed   []core.Lease
		deadReapedLeases []core.Lease
	)
	// 走 UpdateIf：与 API 写共用同一把锁，避免丢更新；没变化就不写盘
	err := db.UpdateIf(func(st *core.State) bool {
		// T58：MarkExpired 只返回 changed，这里用前后快照算出「刚过期/刚 overrun」
		// 的具体租约，供审计之外的主动通知使用（不改变 MarkExpired 的判定语义）。
		before := append([]core.Lease(nil), st.Leases...)
		// T74：跳变先用「真实流逝时间」校正截止时间，再判定。必须在 MarkExpired 之前。
		if jumped && !jump.Reset && jump.Delta != 0 {
			eligible := func(l core.Lease) bool { return tracker.known(l) }
			if core.RebaseLeaseDeadlinesIf(st.Leases, jump.Delta, eligible) {
				rebased = true
			}
		}
		// 未到期但 holder 已死的租约：提前回收，不等 ExpiresAt（进程树 root 仍活着则保留）。
		keptAlive, deadReaped := core.ReapDeadHolders(st.Leases, adapters.PIDAlive)
		if len(deadReaped) > 0 {
			st.Leases = keptAlive
			deadReapedLeases = append(deadReapedLeases, deadReaped...)
		}
		kept, changed := core.MarkExpiredWithGrace(st.Leases, now, core.LeaseGrace, adapters.PIDAlive)
		if len(deadReaped) > 0 {
			changed = true
		}
		// MarkExpired 对「宽限期已过但 holder 仍活着」的租约只标记 overrun 并保留；
		// 这里再加一道硬上限：超过 maxOverrun 后即使 holder 活着也回收，避免永久卡槽。
		kept, reclaimed := core.ReclaimOverrun(kept, now, maxOverrun)
		if len(reclaimed) > 0 {
			changed = true
			forceReclaimed = append(forceReclaimed, reclaimed...)
		}
		if changed {
			st.Leases = kept
			transitions = core.Transitions(before, kept)
			// T6：过期清理释放了租约时，把仍 running 的任务标记为 failed，
			// 避免任务永远停在 running 泄漏统计/界面槽位。
			released := core.ReleasedLeases(before, kept)
			forceIDs := make(map[string]struct{}, len(reclaimed))
			for _, l := range reclaimed {
				forceIDs[l.ID] = struct{}{}
			}
			normalReleased := make([]core.Lease, 0, len(released))
			for _, l := range released {
				if _, forced := forceIDs[l.ID]; !forced {
					normalReleased = append(normalReleased, l)
				}
			}
			if fixed := core.ReconcileOrphanTasks(st, released); fixed > 0 {
				orphanRecords = append(orphanRecords, core.OrphanTaskRecords(normalReleased)...)
			}
			// 提前回收造成的孤儿任务，用更准确的“持有进程已不在”原因覆盖旧 T6 文案。
			if len(deadReapedLeases) > 0 {
				byTask := make(map[string]bool, len(deadReapedLeases))
				for _, l := range deadReapedLeases {
					if strings.TrimSpace(l.TaskID) != "" {
						byTask[l.TaskID] = true
					}
				}
				for i := range st.Tasks {
					t := &st.Tasks[i]
					if t.Status == core.TaskFailed && byTask[t.ID] && t.FailureReason == core.OrphanTaskReason {
						t.FailureReason = core.DeadHolderReapReason
					}
				}
			}
			// overrun 强制回收与「holder 已死」不同：进程可能还在跑，标 needsManual
			// 并给出可操作的原因，提醒人工确认/清理。
			if len(reclaimed) > 0 {
				byTask := make(map[string]string, len(reclaimed))
				for _, l := range reclaimed {
					if l.TaskID != "" {
						byTask[l.TaskID] = l.ID
					}
				}
				for i := range st.Tasks {
					t := &st.Tasks[i]
					if _, ok := byTask[t.ID]; ok && t.Status == core.TaskFailed {
						t.FailureReason = overrunReclaimReason
						t.Reason = overrunReclaimReason
						t.ManualReason = overrunReclaimReason
						t.NeedsManual = true
						t.LastResult = "lease_overrun_reclaimed"
					}
				}
			}
		}
		// R1-09：旧 manual-engine 记录（LeaseID 为空）若已无活跃租约，直接标 failed；
		// 不再等 released 租约来匹配（租约早已丢失的旧孤儿也要能恢复队列）。
		if legacyRecords := core.ReconcileLegacyManualHolders(st); len(legacyRecords) > 0 {
			changed = true
			orphanRecords = append(orphanRecords, legacyRecords...)
		}
		changed = changed || rebased
		sweepEvents, sweepChanged := preempt.Sweep(st, now)
		if sweepChanged {
			events = sweepEvents
		}
		changed = changed || sweepChanged
		if hasRules {
			ruleChanged, re := advanceRulesTick(st, probe, now)
			if ruleChanged {
				ruleEvents = re
				changed = true
			}
		}
		// 记录本轮看到的租约（下一轮跳变时据此判断哪些创建于跳变之前）。
		tracker.observe(st.Leases)
		return changed
	})
	if err != nil {
		log.Printf("过期清理失败：%v", err)
		// 库写失败本身可能是降级事实：仍然跑一次健康检查（判据是 Store.Healthy()）。
		if srv != nil {
			srv.CheckServiceHealth(probe, probes != nil)
		}
		return
	}
	if jumped {
		writeClockJumpEvent(db, jump, rebased, now)
	}
	// 审计事件在保存成功之后写（旁路：写失败只记日志，不影响状态机）。
	for _, ev := range events {
		writeArbiterEvent(db, ev, now)
		// T58：ticker 侧的让路超时/需人工事件也投通知（请求路径已在 recordPreemptEvents 投过）。
		if srv != nil {
			srv.NotifyPreemptEvent(ev.Kind, ev.Detail)
		}
	}
	for _, rec := range orphanRecords {
		writeOrphanTaskEvent(db, rec, now)
	}
	for _, l := range deadReapedLeases {
		writeDeadHolderReapEvent(db, l, now)
	}
	for _, l := range forceReclaimed {
		writeOverrunReclaimEvent(db, l, now)
	}
	for _, ev := range ruleEvents {
		writeRuleEvent(db, ev, now)
	}
	if srv != nil {
		srv.NotifyLeaseTransitions(transitions)
		for _, l := range forceReclaimed {
			srv.NotifyEvent(apibase.NotifyEvent{
				Event:     "lease_overrun_reclaimed",
				Severity:  "warn",
				Title:     "租约强制回收：" + l.Title,
				Body:      fmt.Sprintf("任务 %s 的租约 %s 已超过到期时间 180 分钟且未释放，已强制回收；持有进程可能仍在运行，请确认。", l.TaskID, l.ID),
				DedupeKey: "lease_overrun_reclaimed:" + l.ID,
			})
		}
		srv.CheckServiceHealth(probe, probes != nil)
		srv.MaybeSendDailyDigest(now)
	}
}

// overrunReclaimReason 是 overrun 硬上限强制回收时写入任务/通知的原因。
const overrunReclaimReason = "租约超过到期时间 180 分钟仍未释放（持有进程可能仍在运行），已强制回收；请确认进程是否还在跑"

// writeOverrunReclaimEvent 记录 overrun 硬上限强制回收的审计事件。
func writeOverrunReclaimEvent(db *store.DB, l core.Lease, now time.Time) {
	detail, err := json.Marshal(map[string]any{
		"taskId": l.TaskID, "leaseId": l.ID, "title": l.Title,
		"holderPid": l.HolderPID, "expiresAt": l.ExpiresAt, "reason": overrunReclaimReason,
	})
	if err != nil {
		return
	}
	if err := db.AppendEvent("lease_overrun_reclaimed", "arbiter", string(detail), core.NowRFC3339(now)); err != nil {
		log.Printf("警告：overrun 强制回收审计写入失败（租约已释放）：%v", err)
	}
	log.Printf("租约 overrun 强制回收：task=%s lease=%s holderPid=%d（超过到期 180 分钟）", l.TaskID, l.ID, l.HolderPID)
}

// writeDeadHolderReapEvent 记录“未到期但持有进程已死”的提前回收审计。
func writeDeadHolderReapEvent(db *store.DB, l core.Lease, now time.Time) {
	detail, err := json.Marshal(map[string]any{
		"taskId": l.TaskID, "leaseId": l.ID, "title": l.Title,
		"holderPid": l.HolderPID, "expiresAt": l.ExpiresAt, "reason": core.DeadHolderReapReason,
	})
	if err != nil {
		return
	}
	if err := db.AppendEvent("lease_reaped_dead_holder", "arbiter", string(detail), core.NowRFC3339(now)); err != nil {
		log.Printf("警告：死持有者租约回收审计写入失败（租约已释放）：%v", err)
	}
	log.Printf("死持有者租约提前回收：task=%s lease=%s holderPid=%d（未到期）", l.TaskID, l.ID, l.HolderPID)
}

// writeOrphanTaskEvent 记录一条任务因租约释放/旧 manual-engine 无租约而自动转为 failed 的审计（T6/R1-09）。
func writeOrphanTaskEvent(db *store.DB, rec core.OrphanTaskRecord, now time.Time) {
	reason := rec.Reason
	if reason == "" {
		reason = core.OrphanTaskReason
	}
	detail, err := json.Marshal(map[string]any{
		"taskId": rec.TaskID, "leaseId": rec.LeaseID,
		"reason": reason,
	})
	if err != nil {
		return
	}
	if err := db.AppendEvent("task_orphaned", "arbiter", string(detail), core.NowRFC3339(now)); err != nil {
		log.Printf("警告：孤儿任务清理审计写入失败（状态已生效）：%v", err)
	}
	log.Printf("孤儿任务清理：task=%s lease=%s 已标记 failed（%s）", rec.TaskID, rec.LeaseID, reason)
}

// writeClockJumpEvent 把一次墙钟跳变写进审计（T74），并打一行日志。
//
// detail 字段稳定（排障脚本可依赖）：
//
//	at              检测到跳变时的墙钟（跳变后的读数）
//	deltaSec        墙钟相对单调时钟多走的秒数（正=向前，负=向后；Reset 时 0）
//	direction       forward / backward / unknown
//	reset           单调读数回退（true 时 delta 不可信、未平移租约）
//	leaseDeadlinesRebased  本次是否平移了租约截止时间
func writeClockJumpEvent(db *store.DB, jump clockguard.Jump, rebased bool, now time.Time) {
	detail := map[string]any{
		"at":                    core.TimeOf(jump.At).Format(),
		"deltaSec":              jump.Delta.Seconds(),
		"direction":             "forward",
		"reset":                 jump.Reset,
		"leaseDeadlinesRebased": rebased,
	}
	switch {
	case jump.Reset:
		detail["direction"] = "unknown"
	case jump.Backward():
		detail["direction"] = "backward"
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		log.Printf("警告：系统时钟跳变事件序列化失败：%v", err)
		return
	}
	if err := db.AppendEvent("clock_jump", "arbiter", string(raw), core.TimeOf(now).Format()); err != nil {
		log.Printf("警告：系统时钟跳变审计写入失败（状态已生效）：%v", err)
	}
	log.Printf("检测到系统时钟跳变：%s %s（delta=%s）；租约截止时间已按真实流逝时间平移=%v；"+
		"规则/时间表保持墙钟语义（跳过的分钟不补触发）",
		core.TimeOf(jump.At).Format(), detail["direction"], jump.Delta, rebased)
}

// localZoneText 返回给人看的「时区名（UTC±HH:MM）」。
//
// 为什么单独抽出来：启动日志与文档口径要一致，且方便单测固定时区断言；
// 用 time.Time.Zone() 而不是 time.Local.String()——后者在部分平台是字面量 "Local"。
func localZoneText(now time.Time) string {
	name, offsetSec := now.Zone()
	return fmt.Sprintf("%s（UTC%s）", name, formatZoneOffset(offsetSec))
}

// formatZoneOffset 把 UTC 偏移秒数格式化成 ±HH:MM（含 30/45 分钟的时区）。
func formatZoneOffset(offsetSec int) string {
	sign := "+"
	if offsetSec < 0 {
		sign = "-"
		offsetSec = -offsetSec
	}
	return fmt.Sprintf("%s%02d:%02d", sign, offsetSec/3600, (offsetSec%3600)/60)
}

// advanceRulesTick 是 60s ticker 里的规则推进步骤（抽成函数便于单测）。
//
// 与请求路径（acquire/release 顺手推进）共用同一份纯函数引擎；ticker 只传探针与
// 时间、不传事件 —— 事件触发规则由产生事件的请求路径负责，ticker 重复评估没有意义。
// 没有启用规则时直接返回 (false, nil)，不改 state、不产生审计事件。
func advanceRulesTick(st *core.State, probe core.ProbeResult, now time.Time) (bool, []ruleengine.AuditEvent) {
	if !ruleengine.HasEnabledRules(st) {
		return false, nil
	}
	res := ruleengine.Advance(st, probe, now, nil)
	return res.Changed, res.Events
}

// writeArbiterEvent 把状态机事件写进 events 表（actor 固定 "arbiter"：不是人点出来的）。
//
// events 表结构不变（id/at/kind/data），detail 以 JSON 存进 data —— 与
// internal/api/tasks 的审计事件同一套读法（GET /api/audit 能查到）。
func writeArbiterEvent(db *store.DB, ev preempt.Event, now time.Time) {
	raw, err := json.Marshal(ev.Detail)
	if err != nil {
		log.Printf("警告：抢占事件 %s 序列化失败：%v", ev.Kind, err)
		return
	}
	if err := db.AppendEvent(ev.Kind, "arbiter", string(raw), core.TimeOf(now).Format()); err != nil {
		log.Printf("警告：抢占事件 %s 写入失败（状态已生效）：%v", ev.Kind, err)
	}
}

// writeRuleEvent 把规则引擎事件写进 events 表（actor 固定 "arbiter"：ticker 推进的，
// 不是人点出来的）。旁路语义与 writeArbiterEvent 一致：写失败只记日志。
func writeRuleEvent(db *store.DB, ev ruleengine.AuditEvent, now time.Time) {
	raw, err := json.Marshal(ev.Detail)
	if err != nil {
		log.Printf("警告：规则事件 %s 序列化失败：%v", ev.Kind, err)
		return
	}
	if err := db.AppendEvent(ev.Kind, "arbiter", string(raw), core.TimeOf(now).Format()); err != nil {
		log.Printf("警告：规则事件 %s 写入失败（状态已生效）：%v", ev.Kind, err)
	}
}

// verifyCmd 只读校验库文件（T84），返回进程退出码：
//
//	0 = 校验通过
//	1 = 校验不通过 / 库不存在 / 打不开
//	2 = 参数错误（flag 包自己退出，与既有命令一致）
//
// 全程只读：不建库、不建表、不写任何文件（见 store.OpenReadOnly）。
func verifyCmd(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径（只读打开；不存在则报错，不会新建）")
	asJSON := fs.Bool("json", false, "以 JSON 输出校验报告")
	expect := fs.Int("expect-schema", 0, "期望的库结构版本（默认当前程序支持版本；降级演练校验旧库时显式指定）")
	_ = fs.Parse(args)
	exp := *expect
	if exp == 0 {
		exp = store.SchemaVersion
	}
	return runVerifyExpect(*dbPath, *asJSON, exp, os.Stdout)
}

// runVerify 是 runVerifyExpect 的常规入口（期望当前程序版本），保留给既有测试/调用方。
func runVerify(dbPath string, asJSON bool, out io.Writer) int {
	return runVerifyExpect(dbPath, asJSON, store.SchemaVersion, out)
}

// runVerifyExpect 是 verify 的实现主体，期望的库结构版本可指定（T69 降级演练用）。
//
// 报告写 out（默认 stdout）：成功一行 OK …；失败逐条 FAIL/problem，退出码 1。
func runVerifyExpect(dbPath string, asJSON bool, expect int, out io.Writer) int {
	rep := readVerifyReport(dbPath, expect)
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(out, "FAIL 输出 JSON 报告失败：%v\n", err)
			return 1
		}
	} else if rep.OK {
		fmt.Fprintf(out,
			"OK schema=%d tables=%d/%d integrity=ok blocks=%d tasks=%d leases=%d debts=%d registry=%d protected=%d signinLog=%d rules=%d termStart=%s\n",
			rep.SchemaVersion, len(store.RequiredTables)-len(rep.MissingTables), len(store.RequiredTables),
			rep.Counts.Blocks, rep.Counts.Tasks, rep.Counts.Leases, rep.Counts.Debts,
			rep.Counts.Registry, rep.Counts.Protected, rep.Counts.SigninLog, rep.Counts.Rules, rep.TermStart)
	} else {
		verifyFailText(out, rep)
	}
	// JSON 模式下成功/失败都看退出码：0=通过，1=不通过。
	if rep.OK {
		return 0
	}
	return 1
}

// readVerifyReport 只读打开并校验；任何失败都折成一份带 Problems 的报告。
func readVerifyReport(dbPath string, expect int) *store.VerifyReport {
	db, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return &store.VerifyReport{
			Path:                  dbPath,
			SchemaVersion:         -1,
			ExpectedSchemaVersion: expect,
			Problems:              []string{err.Error()},
		}
	}
	defer db.Close()
	rep, err := db.VerifyExpected(expect)
	if err != nil {
		return &store.VerifyReport{
			Path:                  dbPath,
			SchemaVersion:         -1,
			ExpectedSchemaVersion: expect,
			Problems:              []string{err.Error()},
		}
	}
	return rep
}

// verifyFailText 打印人类可读的失败报告：schema / 表 / 完整性 三项结果 + 原因。
func verifyFailText(out io.Writer, rep *store.VerifyReport) {
	fmt.Fprintf(out, "FAIL %s\n", rep.Path)
	// 只有真的读到库结构时才打印这三行；库不存在/打不开时只给 problem。
	if rep.IntegrityCheck != "" || len(rep.Tables) > 0 {
		schema := "?"
		if rep.SchemaVersion >= 0 {
			schema = strconv.Itoa(rep.SchemaVersion)
		}
		missing := "-"
		if len(rep.MissingTables) > 0 {
			missing = strings.Join(rep.MissingTables, ",")
		}
		integrity := rep.IntegrityCheck
		if integrity == "" {
			integrity = "error"
		}
		fmt.Fprintf(out, "schema=%s expected=%d\n", schema, rep.ExpectedSchemaVersion)
		fmt.Fprintf(out, "tables=%d/%d missing=%s\n",
			len(store.RequiredTables)-len(rep.MissingTables), len(store.RequiredTables), missing)
		fmt.Fprintf(out, "integrity=%s\n", strings.ReplaceAll(integrity, "\n", " | "))
	}
	for _, p := range rep.Problems {
		fmt.Fprintf(out, "problem: %s\n", p)
	}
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

// CPUTopology 给 A/B / 演示用的固定同质拓扑（4 逻辑核），
// 保证 -probe fake 下 /api/state.cpuTopology 结构稳定、不依赖跑对拍的机器。
func (fakeProbes) CPUTopology() cpuplace.Topology {
	return cpuplace.Homogeneous(4, "fake-probe")
}

// HTTP 服务端加固上限（T79）。
//
// 为什么要这几项：net/http 的零值意味着「不限」——只有 ReadHeaderTimeout 不够，
// 慢速发 body 的客户端可以一直占着连接；无上限的头与空闲 keep-alive 同样是廉价的
// 资源耗尽面。取值按本机/局域网场景：
//   - ReadTimeout 15s：整个请求（含 body）必须在 15s 内读完，正常请求远用不到
//     （最大的课表导入是 8MB，本机或局域网也是秒级）；
//   - IdleTimeout 60s：keep-alive 空闲连接 60s 后回收；
//   - MaxHeaderBytes 64KB：请求头总大小上限（Go 默认 1MB，这里收紧）。
const (
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 15 * time.Second
	httpIdleTimeout       = 60 * time.Second
	httpMaxHeaderBytes    = 64 << 10
)

// newHTTPServer 按 T79 的加固参数构造 HTTP 服务器。
//
// 单独抽成函数是为了可测：单测直接断言这几项数值，慢速 body 超时用「同一条
// 构造路径 + 注入更短的 ReadTimeout」验证，无需真的等 15 秒。
func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		IdleTimeout:       httpIdleTimeout,
		MaxHeaderBytes:    httpMaxHeaderBytes,
	}
}

// listenOn 绑定地址；失败直接返回错误（调用方据此 fail-fast）。
// 单独抽出来是为了能单测"端口被占时返回错误"。
//
// 写成 var 是为了让「TLS 双监听 wiring」集成测试能注入假绑定（测试不真绑 0.0.0.0，
// 否则 Windows 会弹防火墙授权窗；wiring 仍按通配地址走 LAN/TLS 分支）。
//
// 0.0.0.0 显式用 tcp4：Go 的 "tcp" + 0.0.0.0 在 Windows 上会建双栈 socket，
// Get-NetTCPConnection 显示 "::"，跟设置里"绑 0.0.0.0"对不上，也容易让排障的人困惑。
// 这里按语义只绑 IPv4（局域网客户端基本都是 IPv4）。
var listenOn = func(addr string) (net.Listener, error) {
	network := "tcp"
	if host, _, err := net.SplitHostPort(addr); err == nil && host == "0.0.0.0" {
		network = "tcp4"
	}
	ln, err := net.Listen(network, addr)
	if err != nil {
		return nil, err
	}
	return ln, nil
}

// listenerPort 取 listener 的真实端口（-addr auto / :0 时命令行参数里没有它）。
// 解析不出来返回 0：调用方（TLS 回环端口选择）会当成「不知道端口」，照常挑候选。
func listenerPort(ln net.Listener) int {
	if ln == nil {
		return 0
	}
	_, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

// pickLoopbackHTTPAddr 在「TLS 模式下额外起本机明文监听」时挑一个回环地址。
//
// 必须避开 LAN 监听占用的端口：0.0.0.0:<lanPort> 已经包含 127.0.0.1:<lanPort>，
// 同端口再绑一次必然失败。返回的地址只绑回环，不暴露给局域网。
func pickLoopbackHTTPAddr(candidates []string, lanPort int) (string, error) {
	for _, addr := range candidates {
		if _, portStr, err := net.SplitHostPort(addr); err == nil && lanPort > 0 {
			if port, err := strconv.Atoi(portStr); err == nil && port == lanPort {
				continue
			}
		}
		if bindProbe(addr) {
			return addr, nil
		}
	}
	return "", fmt.Errorf("没有可用的本机回环端口（LAN 监听已占用 %d）：请释放 8788-8850 中的任意端口再启动", lanPort)
}

// addrFile 记录实际监听的地址，供 wrap-task / 桌面壳 / 其他脚本查询。
func addrFile() string {
	return filepath.Join(dataDir(), "addr.txt")
}

// pickFreeAddr 从候选端口里挑第一个能绑定的；都失败就退到系统分配的临时端口。
// 用于 "-addr auto"：换一台机器时 8787/8788 可能被别人的程序占着。
func pickFreeAddr(candidates []string) (string, error) {
	for _, addr := range candidates {
		if bindProbe(addr) {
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

// candidateLoopbackPorts 是 -addr auto（仅本机）的端口顺序，两个入口共用：
// 8787 优先（wrap-task 写死它）、8788 次之（历史备用），然后 8790..8850 动态段。
//
// 为什么从 10 个（旧 8790..8799）加宽到 61 个：用户反馈「端口别写死」，而临时实例
// 多开几个就会把 8790..8799 占满、随后回落到系统临时端口——那个端口既不该被脚本
// 知道、也无法用固定候选找到。加宽后自动分配基本总能在可预测段内落到一个端口。
//
// 8789 故意跳过：沿用既有候选（早期约定的保留端口），避免行为变化。
func candidateLoopbackPorts() []int {
	out := make([]int, 0, 2+61)
	out = append(out, 8787, 8788)
	for p := 8790; p <= 8850; p++ {
		out = append(out, p)
	}
	return out
}

// loopbackCandidates 把端口列表拼成 127.0.0.1:<port> 候选。
func loopbackCandidates(ports []int) []string {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		out = append(out, fmt.Sprintf("127.0.0.1:%d", p))
	}
	return out
}

// serviceCandidates 是服务模式的候选顺序：8787 优先（wrap-task 写死这个端口）。
func serviceCandidates() []string {
	return loopbackCandidates(candidateLoopbackPorts())
}

// serveCandidates 是临时/观测实例的候选顺序：从 8788 起，绝不动生产端口 8787。
func serveCandidates() []string {
	ports := candidateLoopbackPorts()
	return loopbackCandidates(ports[1:]) // 去掉 8787
}

// publishServiceAddr 把实际监听地址公布出去：
// 优先 %PROGRAMDATA%\arbiter\service-addr.json（服务以 LocalSystem 跑时交互用户才读得到），
// 写不进去再退 %LOCALAPPDATA%\arbiter\，最后退数据目录。
//
// 传进来的是 listener 的真实地址（不是命令行参数）：-addr auto 可能回落到系统
// 临时端口（127.0.0.1:0），也可能绑定 0.0.0.0；公布的是「本机可拨地址」。
// 失败只记日志、不影响服务启动：桌面端还有并行探测兜底。
func publishServiceAddr(addr string) {
	base := "http://" + addrForFile(addr)
	path, err := apibase.PublishServiceAddr(base, os.Getpid())
	if err != nil {
		log.Printf("警告：公布服务地址失败（桌面端会退回端口探测）：%v", err)
		return
	}
	log.Printf("已公布服务地址 → %s", path)
}

// unpublishServiceAddr 优雅停止时删掉自己公布的地址（只删 pid 匹配的那份）。
func unpublishServiceAddr() {
	if err := apibase.UnpublishServiceAddrPID(os.Getpid()); err != nil {
		log.Printf("警告：删除已公布的服务地址失败（桌面端会靠 /api/health 复核判陈旧）：%v", err)
	}
}

// resolveListenAddr 把 "-addr auto" 变成具体监听地址。
//
// addr 不是 "auto" 时原样返回：显式覆盖优先，`-addr 127.0.0.1:8787` 照旧只绑本机。
// addr == "auto" 时看库里的设置：
//   - ServicePort>0：先试该端口（LAN 开启时 0.0.0.0，否则 127.0.0.1），被占记日志回退候选；
//   - LANAccess=false（默认）：维持现状，绑 127.0.0.1 + 候选端口；
//   - LANAccess=true：绑 0.0.0.0:<lanPort 或 8787>，端口被占就在候选序列里往后找。
//
// candidates：auto 且仅本机时的候选顺序（服务模式从 8787 起，serve 模式从 8788 起，
// 避免 v1 停着时观测实例误占生产端口）。
//
// record：是否把结果写进 data/addr.txt。只有"这就是对外服务地址"时才写，
// 否则观测实例会把生产地址记录覆盖掉。
func resolveListenAddr(addr string, settings core.Settings, candidates []string, record bool) (string, error) {
	if addr != "auto" {
		if record {
			if err := writeAddrFile(addr); err != nil {
				log.Printf("警告：写 %s 失败：%v", addrFile(), err)
			}
		}
		return addr, nil
	}

	var picked string
	var err error
	// 首选端口（设置里的 servicePort）：用户显式指定了端口就先试它；被占时明确记一条
	// 日志再回退候选序列 —— 既不能静默换端口，也不能因为首选被占就直接起不来。
	if pref := preferredServiceAddr(settings); pref != "" {
		if bindProbe(pref) {
			picked = pref
			log.Printf("按设置使用首选服务端口：%s", pref)
		} else {
			log.Printf("首选端口 %d 被占用，回退候选", settings.ServicePort)
		}
	}
	if picked == "" {
		if settings.LANAccess {
			lanCandidates := lanCandidatesFor(settings.LANPort, candidates)
			picked, err = pickFreeLANAddr(lanCandidates)
			if err != nil {
				return "", fmt.Errorf("局域网模式（lanPort=%d）没有可用端口：%w", settings.LANPort, err)
			}
			log.Printf("局域网访问已开启：选择监听 %s（候选：%v）", picked, lanCandidates)
		} else {
			picked, err = pickFreeAddr(candidates)
			if err != nil {
				return "", err
			}
			log.Printf("自动选择监听地址：%s（候选：%v）", picked, candidates)
		}
	}
	if record {
		if err := writeAddrFile(picked); err != nil {
			log.Printf("警告：写 %s 失败：%v", addrFile(), err)
		}
	}
	return picked, nil
}

// preferredServiceAddr 把设置里的「首选服务端口」变成监听地址；0 = 没设首选。
//
// LAN 开启时绑所有网卡（否则局域网里连不上），否则只绑本机回环。
func preferredServiceAddr(settings core.Settings) string {
	if settings.ServicePort <= 0 {
		return ""
	}
	host := "127.0.0.1"
	if settings.LANAccess {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, strconv.Itoa(settings.ServicePort))
}

// bindProbe 判断某个地址现在能不能绑：真 listen 一次、成功立刻释放。
//
// 单独抽成 var 是为了让 Windows 单测能注入假实现：真 bind 0.0.0.0 / [::] 会触发
// 防火墙"是否允许此应用访问网络"弹窗（服务只绑回环时根本用不到），go test 不该弹窗。
// 生产代码永远用默认实现（真实 listen）；测试里只允许对**回环地址**真探测，
// 通配地址的用例必须注入假 prober（见 main_test.go 的 withBindProbe）。
var bindProbe = func(addr string) bool {
	ln, err := listenOn(addr)
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// lanCandidatesFor 把"仅本机"候选改写成"所有网卡"候选。
//
// lanPort>0 时只用 [0.0.0.0:lanPort]：用户显式指定了端口，被占就该报错，
// 悄悄换端口比启动失败更难排查。lanPort=0 时沿用候选序列的端口顺序。
func lanCandidatesFor(lanPort int, loopbackCandidates []string) []string {
	if lanPort > 0 {
		return []string{fmt.Sprintf("0.0.0.0:%d", lanPort)}
	}
	out := make([]string, 0, len(loopbackCandidates))
	for _, addr := range loopbackCandidates {
		if _, port, err := net.SplitHostPort(addr); err == nil {
			out = append(out, "0.0.0.0:"+port)
			continue
		}
		out = append(out, addr)
	}
	return out
}

// pickFreeLANAddr 从 LAN 候选里挑第一个能绑的；全失败返回错误。
//
// 与 pickFreeAddr 的区别：**不**回落到 127.0.0.1 的临时端口 —— 那会让"已开启
// 局域网访问"实际只有本机能连，用户以为开了、外面连不上，是最坏的失败方式。
func pickFreeLANAddr(candidates []string) (string, error) {
	for _, addr := range candidates {
		if bindProbe(addr) {
			return addr, nil
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("候选列表为空")
	}
	return "", fmt.Errorf("候选地址都不可用：%v", candidates)
}

// isWildcardListen 判断监听地址是不是"所有网卡"（0.0.0.0 / ::）。
func isWildcardListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" || host == "0.0.0.0" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// listenHostIsLoopback 判断监听地址的主机部分是不是本机回环（127.0.0.1 / localhost / ::1）。
func listenHostIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// addrForFile 把绑定地址改写成 addr.txt 里的"本机访问地址"。
//
// 0.0.0.0:8787 不原样写进去：addr.txt 的用途是"本机脚本找服务"，脚本拿到会拼成
// http://0.0.0.0:8787 —— 语义不对，换个平台就废。所以统一写 127.0.0.1:<port>，
// 局域网 URL 由 GET /api/lan-info 提供。
func addrForFile(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsUnspecified() {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return addr
}

func writeAddrFile(addr string) error {
	if err := os.MkdirAll(filepath.Dir(addrFile()), 0o750); err != nil {
		return err
	}
	return os.WriteFile(addrFile(), []byte(addrForFile(addr)+"\n"), 0o600)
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
