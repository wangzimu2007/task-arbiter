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
