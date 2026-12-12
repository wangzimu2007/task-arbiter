package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/logrotate"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// 服务名固定，安装/卸载/查询都用它。
const serviceName = "TaskArbiterV2"

// serviceCmd 处理 `arbiter service <install|uninstall|run|status>`。
//
// 为什么需要它：v2 之前只能手动 `arbiter serve`，机器重启或进程被杀就没人拉起，
// 13 个计划任务会全部连不上。装成 Windows 服务后由 SCM 负责开机启动与崩溃重启。
func serviceCmd(args []string) {
	if len(args) == 0 {
		fmt.Println("用法: arbiter service <install|uninstall|run|status>")
		fmt.Println("  install   -addr 127.0.0.1:8787 [-db data/arbiter.db] [-workdir <绝对路径>] [-start]")
		fmt.Println("  uninstall")
		fmt.Println("  run       -addr ... -db ... [-workdir ...]   （由 SCM 调用，别手工跑）")
		fmt.Println("  status")
		return
	}
	switch args[0] {
	case "install":
		serviceInstall(args[1:])
	case "uninstall":
		serviceUninstall(args[1:])
	case "run":
		serviceRun(args[1:])
	case "status":
		serviceStatus()
	default:
		fmt.Fprintf(os.Stderr, "未知 service 子命令：%s\n", args[0])
		os.Exit(2)
	}
}

func serviceInstall(args []string) {
	fs := flag.NewFlagSet("service install", flag.ExitOnError)
	addr := fs.String("addr", "auto", "监听地址；默认 auto=自动挑空闲端口（生产切换时显式传 127.0.0.1:8787）")
	dbPath := fs.String("db", defaultDB(), "SQLite 路径（相对 workdir）")
	workDir := fs.String("workdir", "", "服务的工作目录（绝对路径；空则取当前目录）")
	doStart := fs.Bool("start", false, "安装后立刻启动（默认不启动，避免和占着端口的实例打架）")
	force := fs.Bool("force", false, "端口被占用时仍然安装（默认拒绝，避免装完起不来）")
	// T52：可选 LAN TLS。装服务时写进服务命令行（服务启动时重新加载证书）。
	tlsOpts := addTLSFlags(fs)
	_ = fs.Parse(args)

	// 装之前先验一遍 TLS 参数：路径/证书不对时拒绝安装，别等 SCM 反复重启才发现。
	// 服务以 LocalSystem 运行、CWD 是 workdir，所以证书路径必须固化成绝对路径。
	tlsCertAbs, tlsKeyAbs := "", ""
	if tlsOpts.Enabled() {
		if _, _, err := tlsOpts.Validate(); err != nil {
			log.Fatalf("TLS 配置无效：%v", err)
		}
		certAbs, err := filepath.Abs(tlsOpts.CertFile)
		if err != nil {
			log.Fatalf("解析 TLS 证书路径失败：%v", err)
		}
		keyAbs, err := filepath.Abs(tlsOpts.KeyFile)
		if err != nil {
			log.Fatalf("解析 TLS 私钥路径失败：%v", err)
		}
		tlsCertAbs, tlsKeyAbs = certAbs, keyAbs
	}

	// 工作目录先算出来：服务以 LocalSystem 运行时 CWD 是 %SystemRoot%\System32，
	// 不显式指定 workdir 的话，相对路径（data/arbiter.db、logs/）会落到 System32 里——踩过一次。
	wd := *workDir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	wd, err := filepath.Abs(wd)
	if err != nil {
		log.Fatalf("解析工作目录失败：%v", err)
	}
	if st, serr := os.Stat(wd); serr != nil || !st.IsDir() {
		log.Fatalf("工作目录不存在：%s", wd)
	}

	// 安装时先按库里的设置算一次"现在会绑哪里"：用于端口预检、addr.txt 与提示信息。
	// 但**写进服务命令行的仍是用户给的原始值**（auto 保持 auto）：监听地址要跟着
	// lanAccess/lanPort 走，重启服务才能让设置生效；如果安装时把 auto 固化成
	// 127.0.0.1:8787，之后开局域网就永远绑不上 0.0.0.0。
	origAddr := *addr
	probeDB := *dbPath
	if !filepath.IsAbs(probeDB) {
		probeDB = filepath.Join(wd, probeDB)
	}
	settings := loadSettingsForListen(probeDB)
	resolved, rerr := resolveListenAddr(origAddr, settings, serviceCandidates(), true)
	if rerr != nil {
		log.Fatalf("自动选端口失败：%v", rerr)
	}
	// 显式 -addr 优先于 settings.lanAccess（这是有意的：显式覆盖照旧生效）。
	// 但要提醒一句，否则用户会以为"开了局域网却没反应"。
	if origAddr != "auto" && settings.LANAccess && listenHostIsLoopback(origAddr) {
		log.Printf("注意：显式 -addr %s 会覆盖 settings.lanAccess=true；要让局域网设置生效，请用 -addr auto 重装服务", origAddr)
	}

	// 预检端口：换台机器时 8788/8787 很可能被别人的程序占着，
	// 与其装完在 SCM 里反复重启，不如现在就说清楚。
	if ln, lerr := listenOn(resolved); lerr != nil {
		owner := describePortOwner(resolved)
		if !*force {
			log.Fatalf("端口不可用：%s（%v）%s\n  换一个地址：arbiter service install -addr 127.0.0.1:<空闲端口> ...\n  确认要硬装：加 -force", resolved, lerr, owner)
		}
		log.Printf("警告：端口 %s 已被占用（%v）%s；按 -force 继续安装", resolved, lerr, owner)
	} else {
		_ = ln.Close()
	}

	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("取可执行文件路径失败：%v", err)
	}
	exe, _ = filepath.Abs(exe)

	m, err := mgr.Connect()
	if err != nil {
		log.Fatalf("连接服务管理器失败（需要管理员权限）：%v", err)
	}
	defer func() { _ = m.Disconnect() }()

	// 已存在就先停掉再删，避免"配置没更新却以为装好了"
	if s, err := m.OpenService(serviceName); err == nil {
		_, _ = s.Control(svc.Stop)
		waitStopped(s, 10*time.Second)
		if derr := s.Delete(); derr != nil {
			log.Printf("警告：删除旧服务失败（可能仍在停止）：%v", derr)
		}
		_ = s.Close()
		time.Sleep(500 * time.Millisecond)
	}

	// T52：TLS 参数写进服务命令行（两个都给才启用；路径已在上面固化成绝对路径）。
	// 未启用时**不追加任何参数**，服务命令行与加 TLS 之前完全一致。
	programArgs := serviceProgramArgs(origAddr, *dbPath, wd)
	if tlsCertAbs != "" {
		programArgs = append(programArgs, "-tls-cert", tlsCertAbs, "-tls-key", tlsKeyAbs)
	}
	s, err := m.CreateService(serviceName, exe, serviceInstallConfig(), programArgs...)
	if err != nil {
		log.Fatalf("创建服务失败：%v", err)
	}
	defer s.Close()

	// 崩溃自动重启：1 分钟后第 1 次、2 分钟后第 2 次、之后每分钟，重置周期 1 天。
	recovery, recoveryReset := serviceRecoveryPlan()
	if err := s.SetRecoveryActions(recovery, recoveryReset); err != nil {
		log.Printf("警告：设置崩溃重启策略失败（服务仍可手动启动）：%v", err)
	}

	fmt.Printf("已安装服务 %s（未启动）\n", serviceName)
	fmt.Printf("  可执行文件：%s\n  工作目录：%s\n  监听：%s\n  数据库：%s\n",
		exe, wd, listenHint(origAddr, resolved), *dbPath)
	fmt.Printf("  日志：%s\n", filepath.Join(wd, logDir(), "service.log"))

	if !*doStart {
		fmt.Printf("  下一步：sc start %s（或加 -start 重装）\n", serviceName)
		return
	}
	if err := s.Start(); err != nil {
		log.Printf("警告：启动失败：%v（多半是端口被占，或 db 路径不对）", err)
		return
	}
	fmt.Printf("已启动；10 秒后查状态：arbiter service status\n")
}

func serviceUninstall(args []string) {
	m, err := mgr.Connect()
	if err != nil {
		log.Fatalf("连接服务管理器失败（需要管理员权限）：%v", err)
	}
	defer func() { _ = m.Disconnect() }()

	s, err := m.OpenService(serviceName)
	if err != nil {
		fmt.Printf("服务 %s 不存在（无需卸载）\n", serviceName)
		return
	}
	defer s.Close()

	_, _ = s.Control(svc.Stop)
	if !waitStopped(s, 15*time.Second) {
		log.Printf("警告：服务 15 秒内没停下，仍尝试删除")
	}
	if err := s.Delete(); err != nil {
		log.Fatalf("删除服务失败：%v", err)
	}
	fmt.Printf("已卸载服务 %s\n", serviceName)
}

// waitStopped 轮询到服务进入 Stopped 或超时。
func waitStopped(s *mgr.Service, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := s.Query()
		if err != nil {
			return false
		}
		if st.State == svc.Stopped {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// serviceStatus 打印服务状态（T85：只读查询，非管理员也能用）。
//
// 旧实现走 mgr.Connect() + mgr.OpenService()，两者默认要 SC_MANAGER_ALL_ACCESS /
// SERVICE_ALL_ACCESS，非管理员必然 "Access is denied"。现在改用只读权限
// （SERVICE_QUERY_STATUS | SERVICE_QUERY_CONFIG）：普通用户查询「在不在、跑没跑」
// 是 Windows 默认授予的；拿不到详细配置时只降级提示，不把状态查询判失败。
func serviceStatus() {
	info, err := queryServiceStatusReadOnly(serviceName)
	if err != nil {
		// 权限受限：给可行动的提示并正常退出（不是服务故障，不能返回非 0）。
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			fmt.Printf("服务 %s：需要管理员权限查看状态（可用管理员运行 sc.exe query %s 复核）\n",
				serviceName, serviceName)
			return
		}
		log.Fatalf("查询服务状态失败：%v（可用 sc.exe query %s 复核）", err, serviceName)
	}
	for _, line := range formatServiceStatus(info) {
		fmt.Println(line)
	}
}

// ---------- T85：service 的可测试纯函数 ----------
//
// 这些函数不碰 SCM，只做「值 → 输出」与「参数 → 结构」的转换，单测直接覆盖；
// 真正需要管理员/真实服务的调用（Connect/QueryServiceStatus/SetRecoveryActions）
// 留在 serviceInstall/serviceStatus/queryServiceStatusReadOnly 里。

// serviceStatusInfo 是 `arbiter service status` 的只读快照。
type serviceStatusInfo struct {
	Name string
	// Installed=false 表示服务未安装（OpenService 返回 ERROR_SERVICE_DOES_NOT_EXIST）。
	Installed bool
	// State 是 SCM 的服务状态码（windows.SERVICE_*）。
	State uint32
	// ConfigOK=false 表示状态查到了但配置（启动类型/显示名/命令行）读不到，
	// 通常是权限收紧的机器；此时界面/命令行要明确提示「需管理员查看详细」。
	ConfigOK    bool
	StartType   uint32
	DisplayName string
	BinaryPath  string
}

// serviceStartTypeText 把 SCM 启动类型翻成人话（未知值原样输出，不吞信息）。
func serviceStartTypeText(startType uint32) string {
	switch startType {
	case windows.SERVICE_BOOT_START:
		return "boot"
	case windows.SERVICE_SYSTEM_START:
		return "system"
	case windows.SERVICE_AUTO_START:
		return "automatic"
	case windows.SERVICE_DEMAND_START:
		return "manual"
	case windows.SERVICE_DISABLED:
		return "disabled"
	default:
		return fmt.Sprintf("unknown(%d)", startType)
	}
}

// serviceStateText 把 SCM 状态码翻成人话（与 sc.exe query 的语义一致）。
func serviceStateText(state uint32) string {
	switch state {
	case windows.SERVICE_STOPPED:
		return "stopped"
	case windows.SERVICE_START_PENDING:
		return "start_pending"
	case windows.SERVICE_STOP_PENDING:
		return "stop_pending"
	case windows.SERVICE_RUNNING:
		return "running"
	case windows.SERVICE_CONTINUE_PENDING:
		return "continue_pending"
	case windows.SERVICE_PAUSE_PENDING:
		return "pause_pending"
	case windows.SERVICE_PAUSED:
		return "paused"
	default:
		return fmt.Sprintf("unknown(%d)", state)
	}
}

// formatServiceStatus 把只读快照格式化成命令行输出。
//
// 返回 []string 而不是直接打印：单测可以断言每一行的内容（含「未安装」「需管理员
// 查看详细」两种降级路径），不需要真的装一个服务。
func formatServiceStatus(info serviceStatusInfo) []string {
	if !info.Installed {
		return []string{fmt.Sprintf("服务 %s 未安装", info.Name)}
	}
	lines := []string{fmt.Sprintf("服务 %s：state=%s", info.Name, serviceStateText(info.State))}
	if !info.ConfigOK {
		lines = append(lines, fmt.Sprintf("  启动类型/显示名/命令行：需管理员权限查看（sc.exe qc %s）", info.Name))
		return lines
	}
	lines = append(lines, fmt.Sprintf("  启动类型=%s  显示名=%s",
		serviceStartTypeText(info.StartType), info.DisplayName))
	lines = append(lines, fmt.Sprintf("  命令行=%s", info.BinaryPath))
	return lines
}

// queryServiceStatusReadOnly 用只读权限查服务状态与配置。
//
// 权限选择是 T85 的核心：OpenSCManager 只要 SC_MANAGER_CONNECT，OpenService 只要
// SERVICE_QUERY_STATUS | SERVICE_QUERY_CONFIG —— 这两组权限 Windows 默认授予
// Authenticated Users，所以非管理员也能 `arbiter service status`。
// 不存在的服务返回 (info{Installed:false}, nil)，由格式化函数输出「未安装」。
// 其它错误原样返回，由调用方区分「真失败」与「权限受限」。
func queryServiceStatusReadOnly(name string) (serviceStatusInfo, error) {
	info := serviceStatusInfo{Name: name}
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return info, fmt.Errorf("打开服务管理器失败：%w", err)
	}
	defer func() { _ = windows.CloseHandle(scm) }()

	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return info, fmt.Errorf("服务名非法：%w", err)
	}
	h, err := windows.OpenService(scm, namePtr, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return info, nil
		}
		return info, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	info.Installed = true

	var st windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(h, &st); err != nil {
		return info, fmt.Errorf("查询服务状态失败：%w", err)
	}
	info.State = st.CurrentState

	cfg, err := queryServiceConfigReadOnly(h)
	if err != nil {
		// 状态已经拿到：配置读不到（权限被收紧）时降级提示，不把整次查询判失败。
		return info, nil
	}
	info.ConfigOK = true
	info.StartType = cfg.StartType
	info.DisplayName = cfg.DisplayName
	info.BinaryPath = cfg.BinaryPathName
	return info, nil
}

// serviceConfigInfo 是只读查询拿到的服务配置子集。
type serviceConfigInfo struct {
	StartType      uint32
	DisplayName    string
	BinaryPathName string
}

// queryServiceConfigReadOnly 用已打开的只读句柄读服务配置（SERVICE_QUERY_CONFIG）。
//
// 先取所需缓冲区大小再分配：显示名/命令行可能很长，固定缓冲区会 ERROR_INSUFFICIENT_BUFFER。
func queryServiceConfigReadOnly(h windows.Handle) (serviceConfigInfo, error) {
	var needed uint32
	if err := windows.QueryServiceConfig(h, nil, 0, &needed); err != nil &&
		!errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return serviceConfigInfo{}, err
	}
	if needed < uint32(unsafe.Sizeof(windows.QUERY_SERVICE_CONFIG{})) {
		needed = uint32(unsafe.Sizeof(windows.QUERY_SERVICE_CONFIG{})) + 4096
	}
	buf := make([]byte, needed)
	cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0])) //nolint:gosec // buf 按 QueryServiceConfig 返回的 needed 分配（≥ sizeof(QUERY_SERVICE_CONFIG)），结构指针只在 buf 存活期内使用
	if err := windows.QueryServiceConfig(h, cfg, needed, &needed); err != nil {
		return serviceConfigInfo{}, err
	}
	return serviceConfigInfo{
		StartType:      cfg.StartType,
		DisplayName:    windows.UTF16PtrToString(cfg.DisplayName),
		BinaryPathName: windows.UTF16PtrToString(cfg.BinaryPathName),
	}, nil
}

// serviceInstallConfig 是安装时写进 SCM 的服务配置。
//
// 单独抽出来是为了用单测锁死四个字段：写错了安装不会失败，但用户会在服务管理器里
// 看到错误的显示名/描述，或服务不会开机自启（StartType 错），事后很难发现。
func serviceInstallConfig() mgr.Config {
	return mgr.Config{
		DisplayName:  "Task Arbiter v2",
		Description:  "任务占用调度器（v2）",
		StartType:    mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal, // 出错只记事件日志，不自动弹窗
	}
}

// serviceProgramArgs 是 SCM 拉起服务时传给 exe 的命令行参数。
//
// 注意：这里写进服务命令行的是**用户给的原始 addr**（通常是 "auto"），不能固化成
// 安装时解析出来的地址——监听地址要跟着库里的 lanAccess/lanPort 走，重启服务才生效。
func serviceProgramArgs(origAddr, dbPath, workDir string) []string {
	return []string{"service", "run", "-addr", origAddr, "-db", dbPath, "-workdir", workDir}
}

// serviceRecoveryPlan 是崩溃自动重启策略：1 分钟 → 2 分钟 → 每分钟，1 天重置计数。
func serviceRecoveryPlan() ([]mgr.RecoveryAction, uint32) {
	return []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: time.Minute},
		{Type: mgr.ServiceRestart, Delay: 2 * time.Minute},
		{Type: mgr.ServiceRestart, Delay: time.Minute},
	}, 86400
}

// serviceRun 是 SCM 调用的入口（`arbiter service run`）。
// 注意：服务没有控制台，日志必须自己写文件；且必须先切到 workdir，
// 否则相对路径的 db 会落到 %SystemRoot%\System32。
func serviceRun(args []string) {
	fs := flag.NewFlagSet("service run", flag.ExitOnError)
	addr := fs.String("addr", "auto", "监听地址；默认 auto=启动时自动挑空闲端口")
	dbPath := fs.String("db", defaultDB(), "SQLite 路径（相对 workdir）")
	workDir := fs.String("workdir", "", "工作目录（绝对路径）")
	// T70：结构化日志开关（默认空 = 读 ARBITER_LOG_FORMAT，再缺省 text）。
	logFormat := fs.String("log-format", "", "日志格式：text（默认）/ json；空则读 ARBITER_LOG_FORMAT")
	// T52：可选 LAN TLS（安装时写入服务命令行；这里只负责加载和传给 HTTP 服务）。
	tlsOpts := addTLSFlags(fs)
	_ = fs.Parse(args)

	// T70：日志格式先解析（非法值直接拒绝启动，让 SCM 的恢复策略看到明确失败）。
	format, fmtErr := obslog.ResolveFormat(*logFormat)
	if fmtErr != nil {
		log.Fatalf("日志格式无效：%v", fmtErr)
	}

	// 先验 TLS：证书坏掉时让 SCM 的恢复策略看到明确失败，而不是悄悄跑成 HTTP。
	tlsCfg, tlsFingerprint, tlsErr := tlsOpts.Validate()
	if tlsErr != nil {
		log.Fatalf("TLS 配置无效：%v", tlsErr)
	}
	netOpts := serveNetOptions{
		TLSConfig:          tlsCfg,
		TLSFingerprint:     tlsFingerprint,
		LoopbackCandidates: serviceCandidates(),
	}
	if tlsCfg != nil {
		log.Printf("LAN TLS 已配置：证书 %s，叶证书 SHA-256 指纹 %s", tlsOpts.CertFile, tlsFingerprint)
	}

	if *workDir != "" {
		if err := os.Chdir(*workDir); err != nil {
			fmt.Fprintf(os.Stderr, "切换工作目录失败：%v\n", err)
			os.Exit(1)
		}
	}
	if err := initServiceLog(format); err != nil {
		fmt.Fprintf(os.Stderr, "初始化服务日志失败：%v\n", err)
	}

	// T75-A 单写者：服务是长期的库写者，启动前先抢库写锁（在 loadSettingsForListen
	// 打开库之前）。排他由内核句柄保证，服务崩溃/被强杀时由操作系统自动释放——
	// 上次残留的锁文件没有锁效应，不会影响本次启动；抢不到说明另一个写者还在，拒绝启动。
	lock, err := acquireWriteLock(*dbPath)
	if err != nil {
		log.Fatalf("拒绝启动（单写者保证）：%v", err)
	}
	defer func() { _ = lock.Release() }()

	resolved, rerr := resolveListenAddr(*addr, loadSettingsForListen(*dbPath), serviceCandidates(), true)
	if rerr != nil {
		log.Fatalf("自动选端口失败：%v", rerr)
	}
	*addr = resolved

	log.Printf("task-arbiter %s 以服务方式启动 addr=%s db=%s cwd=%s", buildinfo.Snapshot().Version, *addr, *dbPath, *workDir)
	if err := svc.Run(serviceName, &arbiterService{addr: *addr, dbPath: *dbPath, netOpts: netOpts}); err != nil {
		log.Fatalf("服务运行失败：%v", err)
	}
}

// loadSettingsForListen 启动/安装前读一次库里的设置（只用来决定监听地址与令牌）。
//
// 库不存在/读失败时返回零值设置并记日志：默认就是"仅本机"，与加局域网功能前一致，
// 不能因为这一个旁路信息让服务起不来。
func loadSettingsForListen(dbPath string) core.Settings {
	db, err := store.Open(dbPath)
	if err != nil {
		log.Printf("读设置失败（按默认仅本机监听）：%v", err)
		return core.Settings{}
	}
	defer db.Close()
	settings, err := db.Settings()
	if err != nil {
		log.Printf("读设置失败（按默认仅本机监听）：%v", err)
		return core.Settings{}
	}
	return settings
}

// listenHint 是安装提示里的"监听"一栏。
//
// auto 要特别说明：最终地址在服务启动时按库里的 lanAccess/lanPort 决定，所以
// 安装时只展示"现在会解析成什么"，并提醒改设置后重启生效。
func listenHint(origAddr, resolved string) string {
	if origAddr == "auto" {
		return fmt.Sprintf("auto（当前解析为 %s；启动时按库里的 lanAccess/lanPort 决定，改设置后重启服务生效）", resolved)
	}
	return resolved
}

// initServiceLog 把全局 log 输出重定向到 logs/service.log（按大小×份数轮转），
// 并按 format 初始化结构化日志（T70）。
//
// T61：日志不再无限增长——默认 10 MiB × 5 份（可用 ARBITER_LOG_MAX_MB /
// ARBITER_LOG_KEEP 覆盖，0 = 关闭轮转）。轮转由 internal/logrotate 实现，
// 只有本进程写 service.log，Writer 内部互斥保证多 goroutine 并发写不交错。
//
// T70：format=json 时标准库 log 的旧行也会被桥接成 JSON 行（同一个文件里每行都
// 是合法 JSON）；text 时保持旧行为（LstdFlags 前缀、原有落点）。
func initServiceLog(format string) error {
	dir := logDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	cfg := logrotate.FromEnv()
	w, err := logrotate.New(filepath.Join(dir, "service.log"), cfg)
	if err != nil {
		return err
	}
	log.SetOutput(w)
	log.SetFlags(log.LstdFlags)
	if err := obslog.Init(format, w); err != nil {
		return err
	}
	log.Printf("---- service 进程启动 pid=%d 日志轮转=%s 日志格式=%s ----", os.Getpid(), cfg.String(), format)
	return nil
}

// arbiterService 实现 svc.Handler：启动 HTTP 服务，收到 Stop/Shutdown 时优雅退出。
type arbiterService struct {
	addr   string
	dbPath string
	// T52：LAN TLS 配置（空 = 明文，行为与之前一致）。
	netOpts serveNetOptions
}

func (h *arbiterService) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}

	// T48：服务模式同样注入真实设备探针（只展示 + 告警，不参与准入）。
	stopServe, err := runServe(h.addr, h.dbPath,
		adapters.New(adapters.DefaultForegroundPatterns()),
		devices.NewProber(), h.netOpts)
	if err != nil {
		log.Printf("启动失败：%v", err)
		changes <- svc.Status{State: svc.Stopped}
		return false, 1
	}

	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for c := range r {
		switch c.Cmd {
		case svc.Interrogate:
			changes <- c.CurrentStatus
		case svc.Stop, svc.Shutdown:
			changes <- svc.Status{State: svc.StopPending}
			stopServe()
			log.Printf("---- service 停止 ----")
			return false, 0
		}
	}
	return false, 0
}

// describePortOwner 给出可行动的提示：端口被占时告诉用户怎么查 PID。
func describePortOwner(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("\n  提示：端口 %s 已被其他程序监听；查占用：netstat -ano | findstr :%s", port, port)
}
