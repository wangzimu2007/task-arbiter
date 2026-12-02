package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// T79：http.Server 必须设齐超时/头/体积上限（原来只有 ReadHeaderTimeout）。
func TestHTTPServerHardeningSettings(t *testing.T) {
	srv := newHTTPServer(http.NewServeMux())
	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout 应为 5s，实际 %v", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 15*time.Second {
		t.Fatalf("ReadTimeout 应为 15s，实际 %v", srv.ReadTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout 应为 60s，实际 %v", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 64<<10 {
		t.Fatalf("MaxHeaderBytes 应为 64KB，实际 %d", srv.MaxHeaderBytes)
	}
	if srv.Handler == nil {
		t.Fatal("Handler 未设置")
	}
}

// T79 行为：慢速发 body 的客户端在 ReadTimeout 到点后必须被断开。
//
// 生产值是 15s；这里走同一条 newHTTPServer 构造路径，只把 ReadTimeout 注入成
// 150ms —— 验证的是「服务端会按 ReadTimeout 中断 body 读取」这个行为，不真等 15 秒。
func TestHTTPServerReadTimeoutDropsSlowBody(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败：%v", err)
	}
	bodyDone := make(chan error, 1)
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		bodyDone <- err
		w.WriteHeader(http.StatusOK)
	}))
	srv.ReadTimeout = 150 * time.Millisecond // 注入短超时（生产 15s 已由上一个用例断言）
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("拨号失败：%v", err)
	}
	defer conn.Close()
	// 只发头 + 半个 body，然后什么都不发：请求体永远读不满。
	if _, err := fmt.Fprintf(conn,
		"POST /slow HTTP/1.1\r\nHost: test\r\nContent-Length: 100\r\n\r\npartial"); err != nil {
		t.Fatalf("写请求失败：%v", err)
	}

	select {
	case err := <-bodyDone:
		if err == nil {
			t.Fatal("请求体没发完，服务端读取却成功了")
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			// 连接被其他方式中断也可接受，但正常情况下应是读超时。
			t.Logf("body 读取错误不是 net.Error 超时：%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("慢速 body 没有在 ReadTimeout 内被断开（服务端一直挂着等 body）")
	}
}
