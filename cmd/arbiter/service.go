package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/core"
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
	_ = fs.Parse(args)

	// 先把 "-addr auto" 解析成具体地址并落盘（data/addr.txt），服务启动时就不用再猜。
	resolved, rerr := resolveAddr(*addr, serviceCandidates(), true)
	if rerr != nil {
		log.Fatalf("自动选端口失败：%v", rerr)
	}
	*addr = resolved

	// 预检端口：换台机器时 8788/8787 很可能被别人的程序占着，
	// 与其装完在 SCM 里反复重启，不如现在就说清楚。
	if ln, lerr := listenOn(*addr); lerr != nil {
		owner := describePortOwner(*addr)
		if !*force {
			log.Fatalf("端口不可用：%s（%v）%s\n  换一个地址：arbiter service install -addr 127.0.0.1:<空闲端口> ...\n  确认要硬装：加 -force", *addr, lerr, owner)
		}
		log.Printf("警告：端口 %s 已被占用（%v）%s；按 -force 继续安装", *addr, lerr, owner)
	} else {
		_ = ln.Close()
	}

	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("取可执行文件路径失败：%v", err)
	}
	exe, _ = filepath.Abs(exe)

	// 服务以 LocalSystem 运行时 CWD 是 C:\Windows\System32。
	// 不显式指定 workdir 的话，相对路径（data/arbiter.db、logs/）会落到 System32 里——踩过一次。
	wd := *workDir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	wd, err = filepath.Abs(wd)
	if err != nil {
		log.Fatalf("解析工作目录失败：%v", err)
	}
	if st, serr := os.Stat(wd); serr != nil || !st.IsDir() {
		log.Fatalf("工作目录不存在：%s", wd)
	}

	m, err := mgr.Connect()
	if err != nil {
		log.Fatalf("连接服务管理器失败（需要管理员权限）：%v", err)
	}
	defer m.Disconnect()

	// 已存在就先停掉再删，避免"配置没更新却以为装好了"
	if s, err := m.OpenService(serviceName); err == nil {
		_, _ = s.Control(svc.Stop)
		waitStopped(s, 10*time.Second)
		if derr := s.Delete(); derr != nil {
			log.Printf("警告：删除旧服务失败（可能仍在停止）：%v", derr)
		}
		s.Close()
		time.Sleep(500 * time.Millisecond)
	}

	s, err := m.CreateService(serviceName, exe, mgr.Config{
		DisplayName:  "Task Arbiter v2",
		Description:  "任务占用调度器（v2，替代 D:\\AI\\task-arbiter 的 Python 版）",
		StartType:    mgr.StartAutomatic,
		ErrorControl: 1, // SERVICE_ERROR_NORMAL：出错只记事件日志，不自动弹窗
	}, "service", "run", "-addr", *addr, "-db", *dbPath, "-workdir", wd)
	if err != nil {
		log.Fatalf("创建服务失败：%v", err)
	}
	defer s.Close()

	// 崩溃自动重启：1 分钟后第 1 次、2 分钟后第 2 次、之后每分钟，重置周期 1 天
	recovery := []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: time.Minute},
		{Type: mgr.ServiceRestart, Delay: 2 * time.Minute},
		{Type: mgr.ServiceRestart, Delay: time.Minute},
	}
	if err := s.SetRecoveryActions(recovery, 86400); err != nil {
		log.Printf("警告：设置崩溃重启策略失败（服务仍可手动启动）：%v", err)
	}

	fmt.Printf("已安装服务 %s（未启动）\n", serviceName)
	fmt.Printf("  可执行文件：%s\n  工作目录：%s\n  监听：%s\n  数据库：%s\n",
		exe, wd, *addr, *dbPath)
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
	defer m.Disconnect()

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

func serviceStatus() {
	m, err := mgr.Connect()
	if err != nil {
		log.Fatalf("连接服务管理器失败：%v", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(serviceName)
	if err != nil {
		fmt.Printf("服务 %s 未安装\n", serviceName)
		return
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		log.Fatalf("查询失败：%v", err)
	}
	fmt.Printf("服务 %s：state=%v\n", serviceName, st.State)
	if cfg, err := s.Config(); err == nil {
		fmt.Printf("  启动类型=%v  显示名=%s\n", cfg.StartType, cfg.DisplayName)
		fmt.Printf("  命令行=%s\n", cfg.BinaryPathName)
	}
}

// serviceRun 是 SCM 调用的入口（`arbiter service run`）。
// 注意：服务没有控制台，日志必须自己写文件；且必须先切到 workdir，
// 否则相对路径的 db 会落到 C:\Windows\System32。
func serviceRun(args []string) {
	fs := flag.NewFlagSet("service run", flag.ExitOnError)
	addr := fs.String("addr", "auto", "监听地址；默认 auto=启动时自动挑空闲端口")
	dbPath := fs.String("db", defaultDB(), "SQLite 路径（相对 workdir）")
	workDir := fs.String("workdir", "", "工作目录（绝对路径）")
	_ = fs.Parse(args)

	if *workDir != "" {
		if err := os.Chdir(*workDir); err != nil {
			fmt.Fprintf(os.Stderr, "切换工作目录失败：%v\n", err)
			os.Exit(1)
		}
	}
	if err := initServiceLog(); err != nil {
		fmt.Fprintf(os.Stderr, "初始化服务日志失败：%v\n", err)
	}

	resolved, rerr := resolveAddr(*addr, serviceCandidates(), true)
	if rerr != nil {
		log.Fatalf("自动选端口失败：%v", rerr)
	}
	*addr = resolved

	log.Printf("task-arbiter %s 以服务方式启动 addr=%s db=%s cwd=%s", core.Version, *addr, *dbPath, *workDir)
	if err := svc.Run(serviceName, &arbiterService{addr: *addr, dbPath: *dbPath}); err != nil {
		log.Fatalf("服务运行失败：%v", err)
	}
}

// initServiceLog 把全局 log 输出重定向到 logs/service.log（追加写）。
func initServiceLog() error {
	dir := logDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "service.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags)
	log.Printf("---- service 进程启动 pid=%d ----", os.Getpid())
	return nil
}

// arbiterService 实现 svc.Handler：启动 HTTP 服务，收到 Stop/Shutdown 时优雅退出。
type arbiterService struct {
	addr   string
	dbPath string
}

func (h *arbiterService) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}

	stopServe, err := runServe(h.addr, h.dbPath, adapters.New([]string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail"}))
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
