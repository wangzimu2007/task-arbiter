package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// withBindProbe 临时替换 bindProbe 的可用性探测实现。
//
// 为什么需要：真 bind 0.0.0.0 / [::] 在 Windows 上会弹防火墙授权窗（服务只绑回环时
// 根本用不到通配地址）。测试里凡是候选可能被改写成通配地址的用例都必须注入假 prober，
// 只对回环地址真探测。生产代码永远用默认实现（真实 listen）。
func withBindProbe(t *testing.T, probe func(addr string) bool) {
	t.Helper()
	old := bindProbe
	bindProbe = probe
	t.Cleanup(func() { bindProbe = old })
}

// 端口被占时必须立刻报错——否则服务会显示 Running 但根本没在服务。
func TestListenOnFailsWhenPortBusy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占位监听失败：%v", err)
	}
	defer ln.Close()

	if _, err := listenOn(ln.Addr().String()); err == nil {
		t.Fatalf("端口 %s 已被占用，listenOn 却成功了", ln.Addr())
	}
}

func TestListenOnSucceedsOnFreePort(t *testing.T) {
	ln, err := listenOn("127.0.0.1:0")
	if err != nil {
		t.Fatalf("空闲端口应能绑定：%v", err)
	}
	defer ln.Close()
	if ln.Addr() == nil {
		t.Fatal("没有拿到实际地址")
	}
}

// -addr auto 的核心：跳过被占用的候选，挑第一个能绑的。
func TestPickFreeAddrSkipsBusy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占位监听失败：%v", err)
	}
	defer ln.Close()
	busy := ln.Addr().String()

	got, err := pickFreeAddr([]string{busy, "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("应该能挑到空闲端口：%v", err)
	}
	if got == busy {
		t.Fatalf("不应选中被占用的 %s", busy)
	}
}

// 全部候选都被占时，退到系统分配（:0）而不是报错。
func TestPickFreeAddrFallsBackToEphemeral(t *testing.T) {
	ln1, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln1.Close()
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln2.Close()

	got, err := pickFreeAddr([]string{ln1.Addr().String(), ln2.Addr().String(), "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("应回退到临时端口：%v", err)
	}
	if got == ln1.Addr().String() || got == ln2.Addr().String() {
		t.Fatalf("挑到了被占端口：%s", got)
	}
}

// 显式 -addr 永远优先：即使开了局域网，127.0.0.1:8787 也照旧只绑本机。
func TestResolveListenAddrExplicitWins(t *testing.T) {
	t.Setenv("ARBITER_DATA_DIR", t.TempDir())
	got, err := resolveListenAddr("127.0.0.1:8787",
		core.Settings{LANAccess: true, LANPort: 19000}, serviceCandidates(), false)
	if err != nil {
		t.Fatalf("显式地址不该走自动选择：%v", err)
	}
	if got != "127.0.0.1:8787" {
		t.Fatalf("显式 -addr 应原样生效，实际 %q", got)
	}
}

// lanCandidatesFor：lanPort=0 时沿用候选端口顺序、只把主机换成 0.0.0.0；
// 显式 lanPort 时只用那一个端口（被占就报错，不悄悄换端口）。
func TestLANCandidatesFor(t *testing.T) {
	loopback := serviceCandidates()
	lan := lanCandidatesFor(0, loopback)
	if len(lan) != len(loopback) {
		t.Fatalf("候选数量应保持一致：%d != %d", len(lan), len(loopback))
	}
	for i, addr := range lan {
		if !strings.HasPrefix(addr, "0.0.0.0:") {
			t.Fatalf("LAN 候选应绑所有网卡，实际 %q", addr)
		}
		_, wantPort, _ := net.SplitHostPort(loopback[i])
		_, gotPort, _ := net.SplitHostPort(addr)
		if wantPort != gotPort {
			t.Fatalf("端口顺序应保持：%v vs %v", loopback, lan)
		}
	}

	one := lanCandidatesFor(19000, loopback)
	if len(one) != 1 || one[0] != "0.0.0.0:19000" {
		t.Fatalf("显式 lanPort 应只试这一个端口，实际 %v", one)
	}
}

// auto + lanAccess=true：选 0.0.0.0（用 :0 候选，不占生产 8787）。
// addr.txt 却写 127.0.0.1:<port>：本机脚本靠它找服务，0.0.0.0 不是可拨地址。
//
// 注意：这里注入假 prober，**不真 bind 0.0.0.0**——Windows 会弹防火墙授权窗。
func TestResolveListenAddrLANBindsWildcard(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ARBITER_DATA_DIR", dir)
	var probed []string
	withBindProbe(t, func(addr string) bool {
		probed = append(probed, addr)
		return addr == "0.0.0.0:0"
	})
	got, err := resolveListenAddr("auto", core.Settings{LANAccess: true}, []string{"127.0.0.1:0"}, true)
	if err != nil {
		t.Fatalf("局域网模式应能选中候选：%v", err)
	}
	if got != "0.0.0.0:0" {
		t.Fatalf("auto+lanAccess 应绑 0.0.0.0，实际 %q", got)
	}
	if len(probed) != 1 || probed[0] != "0.0.0.0:0" {
		t.Fatalf("应探测通配候选（注入的假 prober，不真 bind），实际探测 %v", probed)
	}
	b, err := os.ReadFile(filepath.Join(dir, "addr.txt"))
	if err != nil {
		t.Fatalf("addr.txt 应已写入：%v", err)
	}
	if strings.TrimSpace(string(b)) != "127.0.0.1:0" {
		t.Fatalf("addr.txt 应写本机可拨地址，实际 %q", strings.TrimSpace(string(b)))
	}
}

// auto + lanAccess=false：维持现状，绑 127.0.0.1 候选。
func TestResolveListenAddrDefaultStaysLoopback(t *testing.T) {
	t.Setenv("ARBITER_DATA_DIR", t.TempDir())
	got, err := resolveListenAddr("auto", core.Settings{}, []string{"127.0.0.1:0"}, false)
	if err != nil {
		t.Fatalf("默认模式应能选中候选：%v", err)
	}
	if got != "127.0.0.1:0" {
		t.Fatalf("默认设置应保持仅本机，实际 %q", got)
	}
}

// isWildcardListen / addrForFile 的边界。
func TestListenAddrHelpers(t *testing.T) {
	if !isWildcardListen("0.0.0.0:8787") || !isWildcardListen("[::]:8787") {
		t.Fatal("0.0.0.0 / [::] 应判定为所有网卡")
	}
	if isWildcardListen("127.0.0.1:8787") || isWildcardListen("192.168.1.2:8787") {
		t.Fatal("具体地址不该判定为所有网卡")
	}
	if got := addrForFile("0.0.0.0:8787"); got != "127.0.0.1:8787" {
		t.Fatalf("addr.txt 应写本机地址，实际 %q", got)
	}
	if got := addrForFile("127.0.0.1:8787"); got != "127.0.0.1:8787" {
		t.Fatalf("本机地址应原样保留，实际 %q", got)
	}
}

// 候选端口加宽：服务 8787..8850（8789 跳过，沿用旧约定），serve 从 8788 起且绝不含 8787。
func TestCandidatePortsWidened(t *testing.T) {
	svc := serviceCandidates()

	// 8787 优先、8788 次之、然后 8790..8850 连续；共 2+61=63 个
	if len(svc) != 63 {
		t.Fatalf("服务候选应有 63 个（2 + 8790..8850），实际 %d", len(svc))
	}
	if svc[0] != "127.0.0.1:8787" || svc[1] != "127.0.0.1:8788" || svc[2] != "127.0.0.1:8790" {
		t.Fatalf("候选优先级被改动：前三个是 %v", svc[:3])
	}
	if last := svc[len(svc)-1]; last != "127.0.0.1:8850" {
		t.Fatalf("候选最后一位应是 8850，实际 %q", last)
	}
	seen := map[string]bool{}
	for i, addr := range svc {
		if seen[addr] {
			t.Fatalf("候选重复：%q", addr)
		}
		seen[addr] = true
		if i > 0 {
			_, prev, _ := net.SplitHostPort(svc[i-1])
			_, cur, _ := net.SplitHostPort(addr)
			if prev == "8788" && cur == "8790" {
				continue // 8789 故意跳过
			}
			if !(cur > prev && len(cur) >= len(prev)) {
				t.Fatalf("候选应升序（8789 除外）：%q 在 %q 之后", addr, svc[i-1])
			}
		}
	}
	if seen["127.0.0.1:8789"] {
		t.Fatal("8789 应沿用旧约定跳过")
	}
	for _, want := range []string{"127.0.0.1:8800", "127.0.0.1:8850"} {
		if !seen[want] {
			t.Fatalf("加宽后的候选应包含 %s", want)
		}
	}

	serve := serveCandidates()
	if len(serve) != len(svc)-1 {
		t.Fatalf("serve 候选应比服务少一个 8787，实际 %d vs %d", len(serve), len(svc))
	}
	if serve[0] != "127.0.0.1:8788" {
		t.Fatalf("serve 应从 8788 起（不能占生产 8787），实际 %q", serve[0])
	}
	for _, addr := range serve {
		if addr == "127.0.0.1:8787" {
			t.Fatal("serve 候选绝不能包含生产端口 8787")
		}
	}
	if serve[len(serve)-1] != "127.0.0.1:8850" {
		t.Fatalf("serve 候选最后一位也应是 8850，实际 %q", serve[len(serve)-1])
	}
}

// 监听成功后公布 service-addr.json；优雅停止时删除（只删自己 pid 那份）。
func TestRunServePublishesAddr(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("ARBITER_DATA_DIR", t.TempDir())

	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatalf("开库失败：%v", err)
	}
	defer db.Close()

	stop, err := runServeWithDB(db, "127.0.0.1:0", fakeProbes{}, devices.DisabledProber("test"), false, serveNetOptions{})
	if err != nil {
		t.Fatalf("启动服务失败：%v", err)
	}

	rec, err := apibase.LoadServiceAddr()
	if err != nil {
		t.Fatalf("监听成功后应写公布文件：%v", err)
	}
	if rec.PID != os.Getpid() {
		t.Fatalf("公布文件 pid 应是本进程 %d，实际 %d", os.Getpid(), rec.PID)
	}
	if !strings.HasPrefix(rec.Base, "http://127.0.0.1:") {
		t.Fatalf("公布地址应是本机 http 基址，实际 %q", rec.Base)
	}
	// 公布的地址必须真能应答 /api/health（这才是桌面端认它的依据）
	resp, err := http.Get(rec.Base + "/api/health")
	if err != nil {
		t.Fatalf("公布地址不可达：%v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/health 应 200，实际 %d", resp.StatusCode)
	}

	stop()
	if _, err := apibase.LoadServiceAddr(); !os.IsNotExist(err) {
		t.Fatalf("优雅停止应删除公布文件，实际 err=%v", err)
	}
}

// 首选服务端口（settings.servicePort）：可用时就用它；被占时记日志并回退候选序列。
// 纯函数 + 临时监听，不起 HTTP 服务。
func TestResolveListenAddrPrefersServicePort(t *testing.T) {
	t.Setenv("ARBITER_DATA_DIR", t.TempDir())

	// 拿一个空闲端口号作为首选：绑一下再释放，同进程内紧接着再用，被抢的概率极低。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败：%v", err)
	}
	pref := ln.Addr().String()
	_ = ln.Close()
	_, portStr, _ := net.SplitHostPort(pref)
	prefPort, _ := strconv.Atoi(portStr)

	t.Run("首选端口可用时直接采用", func(t *testing.T) {
		got, err := resolveListenAddr("auto", core.Settings{ServicePort: prefPort}, []string{"127.0.0.1:0"}, false)
		if err != nil {
			t.Fatalf("应能选中首选端口：%v", err)
		}
		if got != pref {
			t.Fatalf("应绑首选端口 %s，实际 %q", pref, got)
		}
	})

	t.Run("首选端口被占时回退候选", func(t *testing.T) {
		busy, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("占位监听失败：%v", err)
		}
		defer busy.Close()
		_, busyStr, _ := net.SplitHostPort(busy.Addr().String())
		busyPort, _ := strconv.Atoi(busyStr)

		got, err := resolveListenAddr("auto", core.Settings{ServicePort: busyPort}, []string{"127.0.0.1:0"}, false)
		if err != nil {
			t.Fatalf("首选被占应回退候选而不是报错：%v", err)
		}
		if got == busy.Addr().String() {
			t.Fatalf("首选端口被占用，不该选中 %q", got)
		}
	})

	t.Run("LAN 开启时首选端口绑所有网卡", func(t *testing.T) {
		// 注入假 prober：不真 bind 通配地址（Windows 防火墙弹窗的根因）。
		want := fmt.Sprintf("0.0.0.0:%d", prefPort)
		var probed []string
		withBindProbe(t, func(addr string) bool {
			probed = append(probed, addr)
			return addr == want
		})
		got, err := resolveListenAddr("auto", core.Settings{LANAccess: true, ServicePort: prefPort}, []string{"0.0.0.0:0"}, false)
		if err != nil {
			t.Fatalf("LAN 首选端口应可用：%v", err)
		}
		if got != want {
			t.Fatalf("LAN 开启时应绑 %s，实际 %q", want, got)
		}
		if len(probed) != 1 || probed[0] != want {
			t.Fatalf("首选端口应经 bindProbe 探测（注入实现），实际探测 %v", probed)
		}
	})

	t.Run("servicePort=0 不干扰原自动选择", func(t *testing.T) {
		if pref := preferredServiceAddr(core.Settings{}); pref != "" {
			t.Fatalf("servicePort=0 不该有首选地址，实际 %q", pref)
		}
		got, err := resolveListenAddr("auto", core.Settings{ServicePort: 0}, []string{"127.0.0.1:0"}, false)
		if err != nil || got != "127.0.0.1:0" {
			t.Fatalf("servicePort=0 应走原候选逻辑：got %q err %v", got, err)
		}
	})
}

// TestAllowUnverifiedDesktopForServe（复审 P2-3）：逃生开关必须同时满足
// `-probe fake` 与 ARBITER_ALLOW_UNVERIFIED_DESKTOP=1/true；service 模式不经过
// serveCmd，因此永远不会允许跳过桌面进程身份。
func TestAllowUnverifiedDesktopForServe(t *testing.T) {
	cases := []struct {
		probe, env string
		want       bool
	}{
		{"fake", "1", true},
		{"fake", "true", true},
		{"fake", "TRUE", true},
		{"FAKE", " 1 ", true},
		{"fake", "0", false},
		{"fake", "", false},
		{"fake", "yes", false},
		{"real", "1", false},
		{"", "1", false},
		{"real", "true", false},
	}
	for _, c := range cases {
		if got := allowUnverifiedDesktopForServe(c.probe, c.env); got != c.want {
			t.Fatalf("allowUnverifiedDesktopForServe(%q, %q) = %v，期望 %v", c.probe, c.env, got, c.want)
		}
	}
}

// TestAcquireWriteLockRefusesLiveHolder（T75-A）：serve / service run 的启动门——
// 库写锁被活着的进程持有时必须拒绝启动（错误链里有 *store.LockHeldError），
// 绝不能降级成「无锁继续写」。
func TestAcquireWriteLockRefusesLiveHolder(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data", "arbiter.db")
	holder, err := store.AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("先把锁拿起来失败：%v", err)
	}
	defer func() { _ = holder.Release() }()

	if _, err := acquireWriteLock(dbPath); err == nil {
		t.Fatal("持有者活着时 acquireWriteLock 却成功了（降级成无锁写）")
	} else {
		var held *store.LockHeldError
		if !errors.As(err, &held) {
			t.Fatalf("期望错误链里有 *store.LockHeldError，实际：%T %v", err, err)
		}
		if held.Holder.PID != os.Getpid() {
			t.Errorf("持有者 pid=%d，期望本进程 %d", held.Holder.PID, os.Getpid())
		}
	}

	if err := holder.Release(); err != nil {
		t.Fatalf("释放库锁失败：%v", err)
	}
	lk, err := acquireWriteLock(dbPath)
	if err != nil {
		t.Fatalf("锁释放后应能获取：%v", err)
	}
	defer func() { _ = lk.Release() }()
}
