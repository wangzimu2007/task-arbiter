//go:build windows

// 桌面通知渠道绑定测试（T42）：只验证「请求落到哪条路由」，不起真服务。
package main

import (
	"strings"
	"testing"
)

func TestNotifyChannelBindingsForwardToRoutes(t *testing.T) {
	f := &fakeAPI{}
	a := &App{srv: f}

	if _, err := a.ListNotifyChannels(); err != nil {
		t.Fatalf("ListNotifyChannels 失败：%v", err)
	}
	if _, err := a.SaveNotifyChannel(`{"type":"webhook","name":"x","config":{"url":"https://e.com/h"}}`); err != nil {
		t.Fatalf("SaveNotifyChannel 新建失败：%v", err)
	}
	if _, err := a.SaveNotifyChannel(`{"id":"ch-1","name":"x"}`); err != nil {
		t.Fatalf("SaveNotifyChannel 更新失败：%v", err)
	}
	if _, err := a.DeleteNotifyChannel("ch-1"); err != nil {
		t.Fatalf("DeleteNotifyChannel 失败：%v", err)
	}
	if _, err := a.TestNotifyChannel("ch-1"); err != nil {
		t.Fatalf("TestNotifyChannel 失败：%v", err)
	}
	if _, err := a.ListNotifyDeliveries(20); err != nil {
		t.Fatalf("ListNotifyDeliveries 失败：%v", err)
	}
	want := []string{
		"GET /api/notify/channels",
		"POST /api/notify/channels",
		"PUT /api/notify/channels/ch-1",
		"DELETE /api/notify/channels/ch-1",
		"POST /api/notify/channels/ch-1/test",
		"GET /api/notify/deliveries?limit=20",
	}
	joined := strings.Join(f.calls, "\n")
	for _, call := range want {
		if !strings.Contains(joined, call) {
			t.Fatalf("缺少转发 %q，实际调用：%v", call, f.calls)
		}
	}
}

func TestNotifyChannelBindingsRejectBadInput(t *testing.T) {
	f := &fakeAPI{}
	a := &App{srv: f}
	if _, err := a.SaveNotifyChannel("not-json"); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
	if _, err := a.DeleteNotifyChannel("  "); err == nil {
		t.Fatal("空渠道 id 应报错")
	}
	if _, err := a.TestNotifyChannel(""); err == nil {
		t.Fatal("空渠道 id 应报错")
	}
	if len(f.calls) != 0 {
		t.Fatalf("参数不合法时不应发明细请求：%v", f.calls)
	}
}
