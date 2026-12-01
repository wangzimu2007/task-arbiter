package main

import (
	"net"
	"testing"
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
