package apibase

// T53：关键端点限流测试。
//
// 覆盖：默认宽松、429 + Retry-After、per-IP 隔离、per-token 隔离（同一令牌跨 IP 受限）、
// 开关（ARBITER_RATE_LIMIT_PER_MIN=0）、白名单边界（未列出的端点不受影响）、
// 审计/verify 端点同样受限。

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// doRateLimited 经「限流 → 访问控制 → 末端 handler」发一次请求（与生产链顺序一致）。
func doRateLimited(s *Server, path, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = remoteAddr
	req.Host = "127.0.0.1:8787"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler := s.RateLimitMiddleware(s.AccessMiddleware(passedHandler))
	handler.ServeHTTP(rec, req)
	return rec
}

// TestRateLimitConfigFromEnv 钉住配置解析：默认 / 0=关闭 / 非法=默认。
func TestRateLimitConfigFromEnv(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "")
	t.Setenv(EnvRateLimitBurst, "")
	cfg := rateLimitConfigFromEnv()
	if cfg.disabled || cfg.perMin != defaultRateLimitPerMin || cfg.burst != defaultRateLimitBurst {
		t.Fatalf("默认配置不对：%+v", cfg)
	}

	t.Setenv(EnvRateLimitPerMin, "0")
	if cfg := rateLimitConfigFromEnv(); !cfg.disabled {
		t.Fatalf("PER_MIN=0 应关闭限流：%+v", cfg)
	}

	t.Setenv(EnvRateLimitPerMin, "bad")
	t.Setenv(EnvRateLimitBurst, "bad")
	if cfg := rateLimitConfigFromEnv(); cfg.disabled || cfg.perMin != defaultRateLimitPerMin || cfg.burst != defaultRateLimitBurst {
		t.Fatalf("非法值应回退默认：%+v", cfg)
	}

	t.Setenv(EnvRateLimitPerMin, "30")
	t.Setenv(EnvRateLimitBurst, "5")
	if cfg := rateLimitConfigFromEnv(); cfg.perMin != 30 || cfg.burst != 5 || cfg.disabled {
		t.Fatalf("显式配置不对：%+v", cfg)
	}
}

// TestRateLimitDefaultDoesNotAffectNormalPolling：默认阈值下 60 次 /api/state
// （≈ 1 次/秒 的桌面轮询量级）全部放行。
func TestRateLimitDefaultDoesNotAffectNormalPolling(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "")
	t.Setenv(EnvRateLimitBurst, "")
	s := newAccessServer(t, core.Settings{})
	for i := 0; i < 60; i++ {
		if rec := doRateLimited(s, "/api/state", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次正常轮询被限流：%d %s", i+1, rec.Code, rec.Body.String())
		}
	}
}

// TestRateLimit429AndRetryAfter：超过突发容量 → 429 + Retry-After（>=1 秒）+ 错误码。
func TestRateLimit429AndRetryAfter(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "60")
	t.Setenv(EnvRateLimitBurst, "2")
	s := newAccessServer(t, core.Settings{})

	for i := 0; i < 2; i++ {
		if rec := doRateLimited(s, "/api/state", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("前 2 次应放行（第 %d 次）：%d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	rec := doRateLimited(s, "/api/state", "127.0.0.1:1234", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第 3 次应 429，实际 %d %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != "too_many_requests" {
		t.Fatalf("错误码应为 too_many_requests：%q", code)
	}
	retry := rec.Header().Get("Retry-After")
	n, err := strconv.Atoi(retry)
	if err != nil || n < 1 {
		t.Fatalf("Retry-After 应为 >=1 的整数秒，实际 %q", retry)
	}
}

// TestRateLimitPerIPIsolation：不同来源 IP 各自一个桶，互不影响。
func TestRateLimitPerIPIsolation(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "60")
	t.Setenv(EnvRateLimitBurst, "2")
	s := newAccessServer(t, core.Settings{})

	for i := 0; i < 2; i++ {
		if rec := doRateLimited(s, "/api/health", "127.0.0.1:1000", nil); rec.Code != http.StatusOK {
			t.Fatalf("IP1 第 %d 次应放行：%d", i+1, rec.Code)
		}
	}
	if rec := doRateLimited(s, "/api/health", "127.0.0.1:1000", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("IP1 应被限流：%d", rec.Code)
	}
	if rec := doRateLimited(s, "/api/health", "127.0.0.2:1000", nil); rec.Code != http.StatusOK {
		t.Fatalf("IP2 不该被 IP1 拖累：%d %s", rec.Code, rec.Body.String())
	}
}

// TestRateLimitPerTokenIsolation：同一个令牌从不同 IP 也共享令牌桶（防换 IP 绕过）。
func TestRateLimitPerTokenIsolation(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "60")
	t.Setenv(EnvRateLimitBurst, "2")
	s := newAccessServer(t, core.Settings{})
	tokA := map[string]string{HeaderLANToken: "token-A"}
	tokB := map[string]string{HeaderLANToken: "token-B"}

	for i := 0; i < 2; i++ {
		if rec := doRateLimited(s, "/api/state", "127.0.0.1:1000", tokA); rec.Code != http.StatusOK {
			t.Fatalf("令牌 A 第 %d 次应放行：%d", i+1, rec.Code)
		}
	}
	// IP2 是新的 IP 桶，但令牌 A 的桶已空 → 429。
	if rec := doRateLimited(s, "/api/state", "127.0.0.2:1000", tokA); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("同一令牌换 IP 仍应受限：%d %s", rec.Code, rec.Body.String())
	}
	// 令牌 B 是新的令牌桶（IP2 桶还有余量）→ 放行。
	if rec := doRateLimited(s, "/api/state", "127.0.0.2:1000", tokB); rec.Code != http.StatusOK {
		t.Fatalf("不同令牌不该互相拖累：%d %s", rec.Code, rec.Body.String())
	}
}

// TestRateLimitDisabledByEnv：ARBITER_RATE_LIMIT_PER_MIN=0 时完全关闭。
func TestRateLimitDisabledByEnv(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "0")
	t.Setenv(EnvRateLimitBurst, "1")
	s := newAccessServer(t, core.Settings{})
	for i := 0; i < 20; i++ {
		if rec := doRateLimited(s, "/api/state", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("限流关闭时第 %d 次应放行：%d", i+1, rec.Code)
		}
	}
}

// TestRateLimitOnlyWhitelistedPaths：未列出的端点不受限流影响（调度脚本/写请求照旧）。
func TestRateLimitOnlyWhitelistedPaths(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "60")
	t.Setenv(EnvRateLimitBurst, "1")
	s := newAccessServer(t, core.Settings{})

	for i := 0; i < 10; i++ {
		if rec := doRateLimited(s, "/api/tasks", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("非白名单端点不该被限流（第 %d 次）：%d", i+1, rec.Code)
		}
	}
	// 白名单端点仍受限（同一个 IP 桶）。
	if rec := doRateLimited(s, "/api/state", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("首次 /api/state 应放行：%d", rec.Code)
	}
	if rec := doRateLimited(s, "/api/state", "127.0.0.1:1234", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第二次 /api/state 应 429：%d", rec.Code)
	}
}

// TestRateLimitAuditPaths：审计与 verify 端点也受限（扫 events 表的查询属于关键端点）。
func TestRateLimitAuditPaths(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "60")
	t.Setenv(EnvRateLimitBurst, "1")
	s := newAccessServer(t, core.Settings{})

	if rec := doRateLimited(s, "/api/audit", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("首次 /api/audit 应放行：%d", rec.Code)
	}
	if rec := doRateLimited(s, "/api/audit/verify", "127.0.0.1:1234", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("/api/audit/verify 应共享限流桶：%d", rec.Code)
	}
}

// TestRateLimitMetricsOverview：T71 新增的 /api/metrics 也是关键只读抓取点，
// 与 health/state 共用同一个 IP 桶（监控/排障脚本正常抓取远低于默认阈值）。
func TestRateLimitMetricsOverview(t *testing.T) {
	t.Setenv(EnvRateLimitPerMin, "60")
	t.Setenv(EnvRateLimitBurst, "1")
	s := newAccessServer(t, core.Settings{})

	if rec := doRateLimited(s, "/api/metrics", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("首次 /api/metrics 应放行：%d", rec.Code)
	}
	if rec := doRateLimited(s, "/api/metrics", "127.0.0.1:1234", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第二次 /api/metrics 应 429：%d", rec.Code)
	}
}

// TestRateLimitTokenFingerprintNotPlaintext：限流内部用令牌哈希作键，不存明文令牌。
func TestRateLimitTokenFingerprintNotPlaintext(t *testing.T) {
	tok := "secret-token-should-not-appear"
	key := rateLimitTokenKey(tok)
	if key == "" || key == tok {
		t.Fatalf("令牌指纹应非空且不等于明文：%q", key)
	}
	if len(key) != 16 {
		t.Fatalf("指纹应为 8 字节 hex（16 字符）：%q", key)
	}
	if key2 := rateLimitTokenKey(tok + "-other"); key2 == key {
		t.Fatal("不同令牌应得到不同指纹")
	}
	if rateLimitTokenKey("") != "" {
		t.Fatal("空令牌应返回空键（只受 IP 桶约束）")
	}
}
