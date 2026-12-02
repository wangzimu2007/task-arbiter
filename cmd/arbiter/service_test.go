package main

// T85：service.go 的纯函数测试。
//
// 为什么要测：安装/状态查询本体离不开 SCM（单测起不了真服务），但「参数拼装、
// SCM 配置结构、状态/启动类型文案、降级提示」都是纯逻辑；这些值写错了不会让
// `go build` 失败，却会让用户看到错误的服务配置或误以为状态查询失败。

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"
)

// TestServiceStateText 覆盖全部 SCM 状态码 + 未知值原样输出。
func TestServiceStateText(t *testing.T) {
	cases := []struct {
		state uint32
		want  string
	}{
		{windows.SERVICE_STOPPED, "stopped"},
		{windows.SERVICE_START_PENDING, "start_pending"},
		{windows.SERVICE_STOP_PENDING, "stop_pending"},
		{windows.SERVICE_RUNNING, "running"},
		{windows.SERVICE_CONTINUE_PENDING, "continue_pending"},
		{windows.SERVICE_PAUSE_PENDING, "pause_pending"},
		{windows.SERVICE_PAUSED, "paused"},
		{99, "unknown(99)"},
	}
	for _, c := range cases {
		if got := serviceStateText(c.state); got != c.want {
			t.Fatalf("state %d 应显示 %q，实际 %q", c.state, c.want, got)
		}
	}
}

// TestServiceStartTypeText 覆盖全部启动类型 + 未知值原样输出。
func TestServiceStartTypeText(t *testing.T) {
	cases := []struct {
		startType uint32
		want      string
	}{
		{windows.SERVICE_BOOT_START, "boot"},
		{windows.SERVICE_SYSTEM_START, "system"},
		{windows.SERVICE_AUTO_START, "automatic"},
		{windows.SERVICE_DEMAND_START, "manual"},
		{windows.SERVICE_DISABLED, "disabled"},
		{42, "unknown(42)"},
	}
	for _, c := range cases {
		if got := serviceStartTypeText(c.startType); got != c.want {
			t.Fatalf("启动类型 %d 应显示 %q，实际 %q", c.startType, c.want, got)
		}
	}
}

// TestFormatServiceStatusInstalled：正常路径输出状态 + 启动类型/显示名/命令行。
func TestFormatServiceStatusInstalled(t *testing.T) {
	lines := formatServiceStatus(serviceStatusInfo{
		Name:        serviceName,
		Installed:   true,
		State:       windows.SERVICE_RUNNING,
		ConfigOK:    true,
		StartType:   windows.SERVICE_AUTO_START,
		DisplayName: "Task Arbiter v2",
		BinaryPath:  `C:\arbiter\bin\arbiter.exe service run -addr auto`,
	})
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "服务 "+serviceName+"：state=running") {
		t.Fatalf("缺少状态行：%s", joined)
	}
	if !strings.Contains(joined, "启动类型=automatic") || !strings.Contains(joined, "显示名=Task Arbiter v2") {
		t.Fatalf("缺少启动类型/显示名：%s", joined)
	}
	if !strings.Contains(joined, "命令行=C:\\arbiter\\bin\\arbiter.exe") {
		t.Fatalf("缺少命令行：%s", joined)
	}
}

// TestFormatServiceStatusDegraded：未安装 / 配置读不到 两条降级路径。
func TestFormatServiceStatusDegraded(t *testing.T) {
	// 未安装：只一行，不能声称 running。
	lines := formatServiceStatus(serviceStatusInfo{Name: serviceName})
	joined := strings.Join(lines, "\n")
	if len(lines) != 1 || !strings.Contains(joined, "未安装") {
		t.Fatalf("未安装应只输出一行「未安装」：%v", lines)
	}

	// 状态能读到但配置读不到：仍输出状态 + 明确提示「需管理员查看详细」。
	lines = formatServiceStatus(serviceStatusInfo{
		Name: serviceName, Installed: true, State: windows.SERVICE_RUNNING, ConfigOK: false,
	})
	joined = strings.Join(lines, "\n")
	if !strings.Contains(joined, "state=running") {
		t.Fatalf("配置读不到时仍应显示状态：%s", joined)
	}
	if !strings.Contains(joined, "需管理员权限查看") {
		t.Fatalf("配置读不到应提示需管理员：%s", joined)
	}
	// 不能出现裸的 "Access is denied"（这正是 T85 要修的用户可见问题）。
	if strings.Contains(joined, "Access is denied") || strings.Contains(joined, "access denied") {
		t.Fatalf("不应输出原始 Access is denied：%s", joined)
	}
}

// TestServiceInstallConfig：SCM 配置四字段锁定（显示名/描述/开机自启/错误控制）。
func TestServiceInstallConfig(t *testing.T) {
	cfg := serviceInstallConfig()
	if cfg.DisplayName != "Task Arbiter v2" {
		t.Fatalf("显示名不对：%q", cfg.DisplayName)
	}
	if cfg.Description != "任务占用调度器（v2）" {
		t.Fatalf("描述不对：%q", cfg.Description)
	}
	if cfg.StartType != mgr.StartAutomatic {
		t.Fatalf("必须开机自启（StartAutomatic），实际 %v", cfg.StartType)
	}
	if cfg.ErrorControl != mgr.ErrorNormal {
		t.Fatalf("出错控制应为 ErrorNormal（只记事件日志不弹窗），实际 %v", cfg.ErrorControl)
	}
}

// TestServiceProgramArgs：命令行参数顺序/取值固定，且 addr 保持用户原始值（auto 不固化）。
func TestServiceProgramArgs(t *testing.T) {
	args := serviceProgramArgs("auto", `data\arbiter.db`, `E:\task-arbiter-v2`)
	want := []string{"service", "run", "-addr", "auto", "-db", `data\arbiter.db`, "-workdir", `E:\task-arbiter-v2`}
	if len(args) != len(want) {
		t.Fatalf("参数个数应为 %d，实际 %d：%v", len(want), len(args), args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("第 %d 个参数应为 %q，实际 %q（%v）", i, want[i], args[i], args)
		}
	}
	// 关键语义：显式地址原样进服务命令行；auto 不会被替换成解析后的地址。
	if got := serviceProgramArgs("127.0.0.1:8787", "x.db", "w")[3]; got != "127.0.0.1:8787" {
		t.Fatalf("显式 -addr 应原样写入：%q", got)
	}
}

// TestServiceRecoveryPlan：三次重启策略 + 1 天重置周期（SCM 配额语义）。
func TestServiceRecoveryPlan(t *testing.T) {
	actions, reset := serviceRecoveryPlan()
	if reset != 86400 {
		t.Fatalf("重置周期应为 86400 秒（1 天），实际 %d", reset)
	}
	wantDelays := []time.Duration{time.Minute, 2 * time.Minute, time.Minute}
	if len(actions) != len(wantDelays) {
		t.Fatalf("应有 %d 个恢复动作，实际 %d", len(wantDelays), len(actions))
	}
	for i, d := range wantDelays {
		if actions[i].Type != mgr.ServiceRestart || actions[i].Delay != d {
			t.Fatalf("第 %d 个动作应为 ServiceRestart %v，实际 %v", i, d, actions[i])
		}
	}
}

// TestListenHint：auto 必须解释「当前解析值 + 启动时按设置决定」，显式地址原样展示。
func TestListenHint(t *testing.T) {
	auto := listenHint("auto", "127.0.0.1:8787")
	for _, marker := range []string{"auto", "127.0.0.1:8787", "lanAccess/lanPort"} {
		if !strings.Contains(auto, marker) {
			t.Fatalf("auto 提示缺少 %q：%s", marker, auto)
		}
	}
	if got := listenHint("127.0.0.1:8787", "127.0.0.1:8787"); got != "127.0.0.1:8787" {
		t.Fatalf("显式地址应原样展示：%q", got)
	}
}

// TestQueryServiceStatusReadOnlyNotInstalled：真实 SCM 的只读查询路径。
//
// 用一个保证不存在的服务名：只打开 SCM（SC_MANAGER_CONNECT）+ OpenService
// （SERVICE_QUERY_STATUS|SERVICE_QUERY_CONFIG），Windows 默认允许普通用户；
// 服务不存在返回 ERROR_SERVICE_DOES_NOT_EXIST → (Installed:false, nil)，
// 由格式化函数输出「未安装」。这条用例同时证明「状态查询不依赖管理员」。
func TestQueryServiceStatusReadOnlyNotInstalled(t *testing.T) {
	const name = "TaskArbiterV2_DefinitelyNotInstalled_9f3c"
	info, err := queryServiceStatusReadOnly(name)
	if err != nil {
		t.Fatalf("查询不存在的服务不应报错（应返回未安装）：%v", err)
	}
	if info.Installed {
		t.Fatalf("不存在的服务不应被标成已安装：%+v", info)
	}
	lines := formatServiceStatus(info)
	if len(lines) != 1 || !strings.Contains(lines[0], "未安装") {
		t.Fatalf("未安装输出不对：%v", lines)
	}
}

// TestDescribePortOwner：给可行动提示（端口 + 查占用命令），非法地址返回空串。
func TestDescribePortOwner(t *testing.T) {
	hint := describePortOwner("127.0.0.1:8787")
	if !strings.Contains(hint, "8787") || !strings.Contains(hint, "netstat") {
		t.Fatalf("端口占用提示应带端口与排查命令：%q", hint)
	}
	if got := describePortOwner("not-a-host-port"); got != "" {
		t.Fatalf("非法地址应返回空串，实际 %q", got)
	}
}
