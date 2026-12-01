package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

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

// auto + lanAccess=true：真的选 0.0.0.0（用 :0 候选，不占生产 8787）。
// addr.txt 却写 127.0.0.1:<port>：本机脚本靠它找服务，0.0.0.0 不是可拨地址。
func TestResolveListenAddrLANBindsWildcard(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ARBITER_DATA_DIR", dir)
	got, err := resolveListenAddr("auto", core.Settings{LANAccess: true}, []string{"127.0.0.1:0"}, true)
	if err != nil {
		t.Fatalf("局域网模式应能选中候选：%v", err)
	}
	if got != "0.0.0.0:0" {
		t.Fatalf("auto+lanAccess 应绑 0.0.0.0，实际 %q", got)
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
