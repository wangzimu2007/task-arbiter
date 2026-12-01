package main

// HTTP 客户端测试：令牌头、不发送桌面豁免头、非 2xx 透传、settings 提取、连接失败文案。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestClient 建一个短超时客户端（不传令牌）。
func newTestClient(base string) *Client {
	c := newClient(base, "")
	c.HTTP = &http.Client{Timeout: 2 * time.Second}
	return c
}

// TestClientSendsTokenAndNoDesktopHeader：带了令牌就发 X-Arbiter-Token，
// 且**绝不**发 X-Arbiter-Client: desktop（那会绕过档位限制）。
func TestClientSendsTokenAndNoDesktopHeader(t *testing.T) {
	var gotToken, gotClient string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get(headerLANToken)
		gotClient = r.Header.Get("X-Arbiter-Client")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	c := newClient(ts.URL, "deadbeef")
	c.HTTP = &http.Client{Timeout: 2 * time.Second}
	if _, _, err := c.toolRequest(context.Background(), http.MethodGet, "/api/health", nil, nil); err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	if gotToken != "deadbeef" {
		t.Fatalf("应带 X-Arbiter-Token=deadbeef，实际 %q", gotToken)
	}
	if gotClient != "" {
		t.Fatalf("绝不能发 X-Arbiter-Client（会绕过档位限制），实际 %q", gotClient)
	}
}

// TestClientNoTokenHeaderWhenEmpty：没有令牌就不带令牌头。
func TestClientNoTokenHeaderWhenEmpty(t *testing.T) {
	var hasToken bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasToken = r.Header[http.CanonicalHeaderKey(headerLANToken)]
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	c := newTestClient(ts.URL)
	if _, _, err := c.toolRequest(context.Background(), http.MethodGet, "/api/health", nil, nil); err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	if hasToken {
		t.Fatalf("没有令牌时不该发令牌头")
	}
}

// TestClientSuccessPassthrough：2xx 响应体原文返回，isError=false。
func TestClientSuccessPassthrough(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{\"ok\":true, \"extra\": 1}\n"))
	}))
	defer ts.Close()

	text, isError, err := newTestClient(ts.URL).toolRequest(context.Background(), http.MethodGet, "/api/health", nil, nil)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	if isError {
		t.Fatalf("2xx 不该是 isError")
	}
	if text != `{"ok":true, "extra": 1}` {
		t.Fatalf("响应体应原样（仅去首尾空白）透传：%q", text)
	}
}

// TestClientForbiddenPassthrough：403 响应体原样返回，isError=true。
func TestClientForbiddenPassthrough(t *testing.T) {
	const body = `{"error":"access_off","hint":"AI 访问已关闭","suggested_preset":"local-readonly","can_switch":true}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	text, isError, err := newTestClient(ts.URL).toolRequest(context.Background(), http.MethodGet, "/api/state", nil, nil)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	if !isError {
		t.Fatalf("403 应是 isError")
	}
	if text != body {
		t.Fatalf("403 响应体应原样透传（不改写、不丢 hint）：\n got=%s\nwant=%s", text, body)
	}
}

// TestClientStateSettingsExtraction：settings_get 只返回 settings 子对象。
func TestClientStateSettingsExtraction(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"now":"x","leases":[1],"settings":{"aiAccessMode":"readonly","lanAccess":false}}`))
	}))
	defer ts.Close()

	text, isError, err := newTestClient(ts.URL).stateSettings(context.Background())
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	if isError {
		t.Fatalf("不该是 isError")
	}
	if strings.Contains(text, "leases") {
		t.Fatalf("不该返回 settings 之外的数据：%s", text)
	}
	if !strings.Contains(text, `"aiAccessMode":"readonly"`) {
		t.Fatalf("应返回 settings：%s", text)
	}
}

// TestClientConnectionErrorMentionsHealth：连接失败错误文本带 arbiter_health 复检提示。
func TestClientConnectionErrorMentionsHealth(t *testing.T) {
	c := newTestClient("http://127.0.0.1:1")
	_, isError, err := c.toolRequest(context.Background(), http.MethodGet, "/api/health", nil, nil)
	if err == nil {
		t.Fatalf("连不上应返回错误")
	}
	if !isError {
		t.Fatalf("连接失败结果应标记 isError")
	}
	if !strings.Contains(err.Error(), "arbiter_health") {
		t.Fatalf("错误文本应提示可用 arbiter_health 复检：%v", err)
	}
}

// TestClientUndiscoveredService：一个候选都没有时，错误文本说明尝试过哪些位置。
func TestClientUndiscoveredService(t *testing.T) {
	stubPublishedPaths(t)
	stubAddrDirs(t, t.TempDir())

	c := newTestClient("") // BaseURL 为空 → 走发现
	_, _, err := c.toolRequest(context.Background(), http.MethodGet, "/api/health", nil, nil)
	if err == nil {
		t.Fatalf("没有服务时应报错")
	}
	for _, want := range []string{"未发现 task-arbiter 服务", "arbiter_health", "service-addr.json", "addr.txt"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误文本应包含 %q：%v", want, err)
		}
	}
}
