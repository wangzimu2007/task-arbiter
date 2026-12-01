package apibase

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ICS 订阅端点（/api/ics）的访问控制测试。
//
// 与既有 /api 的不同点只有一处：日历客户端不能带 X-Arbiter-Token 请求头，
// 所以这个路径允许 ?token=。所有其它规则（Host/Origin、严格模式、限流）照旧；
// 反过来，query 令牌在其它路径上**不生效**，不能变成通用后门。

// 常量时间比较 + 统一错误体：失败一律 {"error":"unauthorized"}，不带 needs_token
// （后者会提示"去读令牌文件"，对枚举者反而是有效信号）。
func TestICSQueryTokenAccepted(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	tok := s.LANToken()

	// 非本机 + query 令牌 → 放行（模拟手机/日历客户端）
	rec := doAccess(s, http.MethodGet, ICSPath+"?token="+tok, "192.168.1.50:5000", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"passed\":true}\n" {
		t.Fatalf("query 令牌应放行：%d %s", rec.Code, rec.Body.String())
	}
	// 非本机 + 请求头令牌（脚本/curl 场景）仍然可用
	rec = doAccess(s, http.MethodGet, ICSPath, "192.168.1.50:5000", map[string]string{HeaderLANToken: tok})
	if rec.Code != http.StatusOK {
		t.Fatalf("请求头令牌应放行：%d %s", rec.Code, rec.Body.String())
	}
	// 本机无令牌：默认（非严格）放行
	rec = doAccess(s, http.MethodGet, ICSPath, "127.0.0.1:1234", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("本机读订阅不该要令牌：%d %s", rec.Code, rec.Body.String())
	}
}

func TestICSQueryTokenRejected(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	// 没带令牌
	rec := doAccess(s, http.MethodGet, ICSPath, "192.168.1.50:5000", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("非本机无令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}
	// 错误令牌
	rec = doAccess(s, http.MethodGet, ICSPath+"?token=deadbeef", "192.168.1.50:5000", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("错误令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}
	// 错误令牌的响应体不能带 needs_token / hint（枚举信号）
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%q", rec.Body.String())
	}
	if _, ok := body["needs_token"]; ok {
		t.Fatalf("ICS 失败响应不该带 needs_token：%s", rec.Body.String())
	}
	if _, ok := body["hint"]; ok {
		t.Fatalf("ICS 失败响应不该带 hint：%s", rec.Body.String())
	}
}

// 严格模式下本机也要令牌：query 与 header 都认。
func TestICSStrictModeLoopback(t *testing.T) {
	s := newAccessServer(t, core.Settings{LocalAuthRequired: true})
	tok := s.LANToken()

	rec := doAccess(s, http.MethodGet, ICSPath, "127.0.0.1:1234", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("严格模式本机无令牌应 403：%d %s", rec.Code, rec.Body.String())
	}
	rec = doAccess(s, http.MethodGet, ICSPath+"?token="+tok, "127.0.0.1:1234", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("严格模式本机 query 令牌应放行：%d %s", rec.Code, rec.Body.String())
	}
}

// 本机带了错误令牌也要拒绝：避免"配错了却以为订阅生效"。
func TestICSLoopbackWrongTokenRejected(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "127.0.0.1:1234", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("本机带错令牌应 403：%d %s", rec.Code, rec.Body.String())
	}
}

// query 令牌不能当通用后门：其它路径仍只认请求头。
func TestICSQueryTokenDoesNotUnlockOtherPaths(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	tok := s.LANToken()
	rec := doAccess(s, http.MethodGet, "/api/state?token="+tok, "192.168.1.50:5000", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("query 令牌不该解锁 /api/state：%d %s", rec.Code, rec.Body.String())
	}
}

// AI 访问模式不影响订阅：readonly / off 下，带对令牌的订阅仍能拿数据，
// 但令牌门禁本身照旧（off + 非本机无令牌仍 403）。
func TestICSExemptFromAIAccessMode(t *testing.T) {
	for _, mode := range []string{AccessModeReadOnly, AccessModeOff} {
		s := newAccessServer(t, core.Settings{AIAccessMode: mode})
		tok := s.LANToken()
		rec := doAccess(s, http.MethodGet, ICSPath+"?token="+tok, "192.168.1.50:5000", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 下带令牌的订阅应放行：%d %s", mode, rec.Code, rec.Body.String())
		}
		rec = doAccess(s, http.MethodGet, ICSPath, "192.168.1.50:5000", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s 下无令牌仍应 403：%d", mode, rec.Code)
		}
	}
}

// 同来源连续错 10 次后第 11 次 429，并带 Retry-After；不同来源互不影响。
func TestICSRateLimit(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }

	for i := 0; i < icsMaxFailures; i++ {
		rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("第 %d 次失败应 403，实际 %d", i+1, rec.Code)
		}
	}
	rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第 %d 次失败应 429，实际 %d %s", icsMaxFailures+1, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("429 应带 Retry-After: 60，实际 %q", got)
	}
	// 另一个来源不受影响
	rec = doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.51:5000", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("不同来源不该被连带限流：%d", rec.Code)
	}
}

// 成功一次清掉失败计数：窗口内再做 9 次失败不应触发限流。
func TestICSSuccessResetsFailureCount(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	s.Now = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }
	tok := s.LANToken()

	for i := 0; i < icsMaxFailures-1; i++ {
		if rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil); rec.Code != http.StatusForbidden {
			t.Fatalf("第 %d 次失败应 403：%d", i+1, rec.Code)
		}
	}
	if rec := doAccess(s, http.MethodGet, ICSPath+"?token="+tok, "192.168.1.50:5000", nil); rec.Code != http.StatusOK {
		t.Fatalf("正确令牌应放行：%d", rec.Code)
	}
	// 计数已清：再错 9 次仍是 403，不 429
	for i := 0; i < icsMaxFailures-1; i++ {
		if rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil); rec.Code != http.StatusForbidden {
			t.Fatalf("成功后第 %d 次失败应重新从 403 起算，实际 %d", i+1, rec.Code)
		}
	}
}

// 窗口过期后计数重置（时钟由 s.Now 注入，可精确推进）。
func TestICSRateLimitWindowExpires(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }

	for i := 0; i < icsMaxFailures; i++ {
		doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil)
	}
	if rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("窗口内应限流：%d", rec.Code)
	}
	now = now.Add(icsFailureWindow + time.Second)
	// 新窗口重新计数：第 1 次失败回到 403
	if rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", "192.168.1.50:5000", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("新窗口应重新计数（403），实际 %d", rec.Code)
	}
}

// HEAD 同样按 ICS 门禁处理（日历客户端偶尔会发 HEAD）。
func TestICSHeadUsesSameGate(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	if rec := doAccess(s, http.MethodHead, ICSPath, "192.168.1.50:5000", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("HEAD 无令牌应 403：%d", rec.Code)
	}
	if rec := doAccess(s, http.MethodHead, ICSPath+"?token="+s.LANToken(), "192.168.1.50:5000", nil); rec.Code != http.StatusOK {
		t.Fatalf("HEAD 带令牌应放行：%d", rec.Code)
	}
}

// ICS 失败计数表在大量来源下不会无限增长（软上限清理）。
func TestICSFailureMapPruned(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	s.Now = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }
	// 用大量不同来源推进地图大小（每个来源只错一次）
	for i := 0; i < icsFailureMapMax+200; i++ {
		remote := fmt.Sprintf("10.0.%d.%d:5000", i/256, i%256)
		rec := doAccess(s, http.MethodGet, ICSPath+"?token=wrong", remote, nil)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("错误令牌不该放行：%d", rec.Code)
		}
	}
	s.icsMu.Lock()
	size := len(s.icsFails)
	s.icsMu.Unlock()
	if size > icsFailureMapMax+1 {
		t.Fatalf("失败计数表应被裁剪，实际 %d 条（上限 %d）", size, icsFailureMapMax)
	}
}
