package notify

// 微信推送发送层单测（T36 补）：消息规范化 / 真实 POST 形状 / 错误文本不含 URL。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNormalizeWechatMessage(t *testing.T) {
	title, desp := NormalizeWechatMessage("  ", "  正文  ")
	if title != DefaultWechatTitle {
		t.Fatalf("空标题应回退默认值：%q", title)
	}
	if desp != "正文" {
		t.Fatalf("正文应 trim：%q", desp)
	}
	// 超长按 rune 截断（不切坏中文）
	longTitle := strings.Repeat("标", MaxWechatTitleLen+50)
	gotTitle, _ := NormalizeWechatMessage(longTitle, "")
	if len([]rune(gotTitle)) != MaxWechatTitleLen {
		t.Fatalf("标题应截断到 %d 个字符，实际 %d", MaxWechatTitleLen, len([]rune(gotTitle)))
	}
}

func TestSendWechatSuccess(t *testing.T) {
	var (
		hits  int32
		title string
		desp  string
		ct    string
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		ct = r.Header.Get("Content-Type")
		var body struct {
			Title string `json:"title"`
			Desp  string `json:"desp"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		title, desp = body.Title, body.Desp
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer srv.Close()
	if err := SendWechat(srv.Client(), srv.URL, " 任务完成 ", "正文"); err != nil {
		t.Fatalf("推送应成功：%v", err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("应请求一次，实际 %d", hits)
	}
	if title != "任务完成" || desp != "正文" {
		t.Fatalf("请求体不对：title=%q desp=%q", title, desp)
	}
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type 应为 JSON：%q", ct)
	}
}

func TestSendWechatRejectsNonHTTPS(t *testing.T) {
	// 生产要求 https（推送正文含任务标题）；http URL 一律拒绝。
	if err := SendWechat(nil, "http://127.0.0.1:1/x", "t", "b"); err == nil {
		t.Fatal("http URL 应被拒绝")
	}
}

func TestSendWechatHTTPErrorAndNoURLInError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	err := SendWechat(srv.Client(), srv.URL, "t", "b")
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("非 2xx 应返回带状态码的错误：%v", err)
	}
	// 错误文本会进前端提示与服务端日志：不能包含 URL（URL 等同密码）。
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "https://") {
		t.Fatalf("错误文本不得含 URL：%v", err)
	}
}

func TestSendWechatEmptyURL(t *testing.T) {
	if err := SendWechat(nil, "  ", "t", "b"); err == nil {
		t.Fatal("空 URL 应报错（调用方应先判断未配置）")
	}
}
