package apibase

// 关键端点限流（T53）：/api/health、/api/state、/api/audit、/api/audit/verify 等
// 高频只读端点的令牌桶。目的不是防 DDoS（本机服务没有这个边界），而是：
//   - 防一个失控脚本/AI 代理把 CPU 打满（/api/state 要采探针 + 组装整份状态）；
//   - 防审计查询被暴力轮询（/api/audit + /api/audit/verify 会扫 events 表）；
//   - 给 health 一个最低成本的洪水闸（watchdog 轮询远低于默认阈值，不受影响）。
//
// 口径（与 ICS 的失败限流分开：ICS 是「失败计数」，这里是「请求速率」）：
//   - **per-IP + per-token 双桶**：同一来源 IP 一个桶；带 X-Arbiter-Token 时令牌
//     再一个桶（同一令牌从多个 IP 打也受限）。任意一个桶耗尽即 429；
//   - 默认**宽松**：1200 次/分钟、突发 200（桌面轮询约 1 次/秒，远低于阈值）；
//   - 可配置：ARBITER_RATE_LIMIT_PER_MIN（0 = 关闭）/ ARBITER_RATE_LIMIT_BURST；
//   - 429 带 Retry-After 响应头（秒），响应体 {"error":"too_many_requests","retryAfterSec":N}；
//   - 只覆盖 rateLimitedPaths 白名单，其它端点完全不受影响（A/B 对拍的重点端点
//     只有少量 /api/state 请求，默认阈值不会触发）。
//
// 放在 AccessMiddleware **外层**：先限流再做 Host/Origin/令牌校验，避免洪水请求
// 把鉴权/审计路径也拖慢；未认证请求同样计入 IP 桶（这层不区分身份）。

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// EnvRateLimitPerMin 是限流速率（每分钟请求数；0 = 关闭限流）。
	EnvRateLimitPerMin = "ARBITER_RATE_LIMIT_PER_MIN"
	// EnvRateLimitBurst 是令牌桶容量（允许的瞬时突发）。
	EnvRateLimitBurst = "ARBITER_RATE_LIMIT_BURST"

	// defaultRateLimitPerMin / defaultRateLimitBurst 是默认值：宽松到不影响桌面轮询
	// （1 次/秒 = 60 次/分钟）与正常脚本，同时能挡住每秒几百次的失控循环。
	defaultRateLimitPerMin = 1200
	defaultRateLimitBurst  = 200

	// rateLimitBucketTTL 是空桶的回收时长（超过这个时间没请求就删掉）。
	rateLimitBucketTTL = 10 * time.Minute
	// rateLimitBucketMax 是桶表软上限：超过先清过期，仍超就整表重置（限流是尽力而为，
	// 不能让它把内存撑爆；重置只放行一波请求，不影响安全语义）。
	rateLimitBucketMax = 4096
)

// rateLimitedPaths 是受限端点白名单（只列高频只读端点；写端点数量少、本身受令牌/身份
// 约束，不在这一层加限流以免误伤调度脚本）。
//
// T71 之后 /api/metrics 也是排障/监控的只读抓取点，一并纳入（同属"关键只读端点"）。
// T70 的 /metrics（Prometheus 抓取）与 /api/ready（就绪探针）同样是高频只读端点：
// 前者每次抓取要跑审计校验 + 探针，后者要做目录写探测，失控轮询会把 CPU/磁盘打满，
// 所以一并纳入同一套令牌桶（默认阈值远高于正常抓取频率，Prometheus/watchdog 不受影响）。
var rateLimitedPaths = map[string]bool{
	"/api/health":       true,
	"/api/state":        true,
	"/api/audit":        true,
	"/api/audit/verify": true,
	"/api/metrics":      true,
	"/metrics":          true,
	"/api/ready":        true,
}

// rateLimitConfig 是一次启动时生效的限流配置（disabled=true 表示关闭）。
type rateLimitConfig struct {
	perMin   int
	burst    int
	disabled bool
}

// rateLimitConfigFromEnv 解析环境变量；非法值回退默认值（并留一行日志，便于排障）。
//
// 显式 "0" = 关闭；空串 = 默认；非法值 = 默认（不拦服务）。
func rateLimitConfigFromEnv() rateLimitConfig {
	rawPer := strings.TrimSpace(os.Getenv(EnvRateLimitPerMin))
	if rawPer == "0" {
		return rateLimitConfig{disabled: true}
	}
	perMin := defaultRateLimitPerMin
	if rawPer != "" {
		if n, err := strconv.Atoi(rawPer); err == nil && n > 0 {
			perMin = n
		} else {
			log.Printf("警告：%s=%q 不是正整数，按默认 %d 次/分钟处理", EnvRateLimitPerMin, rawPer, defaultRateLimitPerMin) //nolint:gosec // 值已用 %q 转义（换行/控制字符不可注入），且来自环境变量而非 HTTP 入参，无法伪造日志行
		}
	}

	burst := defaultRateLimitBurst
	if rawBurst := strings.TrimSpace(os.Getenv(EnvRateLimitBurst)); rawBurst != "" {
		if n, err := strconv.Atoi(rawBurst); err == nil && n > 0 {
			burst = n
		} else {
			log.Printf("警告：%s=%q 不是正整数，按默认 %d 处理", EnvRateLimitBurst, rawBurst, defaultRateLimitBurst) //nolint:gosec // 值已用 %q 转义（换行/控制字符不可注入），且来自环境变量而非 HTTP 入参，无法伪造日志行
		}
	}
	return rateLimitConfig{perMin: perMin, burst: burst}
}

// tokenBucket 是一个令牌桶：tokens 是当前令牌数，last 是上次补充时间。
type tokenBucket struct {
	tokens float64
	last   time.Time
}

// rateLimiter 是 per-IP / per-token 两级令牌桶（单把锁串行化；桶数量有界）。
type rateLimiter struct {
	cfg     rateLimitConfig
	mu      sync.Mutex
	buckets map[string]*tokenBucket
}

func newRateLimiter(cfg rateLimitConfig) *rateLimiter {
	return &rateLimiter{cfg: cfg, buckets: make(map[string]*tokenBucket)}
}

// allow 判断一次请求是否放行；不放行时返回建议的重试等待时间。
//
// 先扣 IP 桶，再扣令牌桶（若带令牌）。两个桶任一不足都 429；已经扣掉的令牌不退
// （多扣一个无关紧要，换来实现简单且不会出现「两个桶互相抵消」）。
func (l *rateLimiter) allow(ipKey, tokenKey string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)

	if wait, ok := l.consumeLocked("ip:"+ipKey, now); !ok {
		return wait, false
	}
	if tokenKey != "" {
		if wait, ok := l.consumeLocked("tok:"+tokenKey, now); !ok {
			return wait, false
		}
	}
	return 0, true
}

// consumeLocked 从指定桶扣一个令牌（调用方已持锁）。
func (l *rateLimiter) consumeLocked(key string, now time.Time) (time.Duration, bool) {
	b := l.buckets[key]
	if b == nil {
		b = &tokenBucket{tokens: float64(l.cfg.burst), last: now}
		l.buckets[key] = b
	}
	// 按流逝时间补充令牌，上限为桶容量。
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		ratePerSec := float64(l.cfg.perMin) / 60.0
		b.tokens = math.Min(float64(l.cfg.burst), b.tokens+elapsed*ratePerSec)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return 0, true
	}
	ratePerSec := float64(l.cfg.perMin) / 60.0
	needSec := (1 - b.tokens) / ratePerSec
	wait := time.Duration(needSec * float64(time.Second))
	if wait < time.Second {
		wait = time.Second // Retry-After 最小 1 秒（HTTP 头是整数秒）
	}
	return wait, false
}

// pruneLocked 回收长时间没请求的桶；表仍超上限时整表重置（调用方已持锁）。
func (l *rateLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) < rateLimitBucketMax {
		return
	}
	for k, b := range l.buckets {
		if now.Sub(b.last) > rateLimitBucketTTL {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= rateLimitBucketMax {
		l.buckets = make(map[string]*tokenBucket, l.cfg.burst)
	}
}

// rateLimiterFor 返回本 Server 的限流器（首次调用时按环境变量构建；nil = 关闭）。
//
// 环境变量只在首次调用时读一次（启动语义）；单测在发请求前 t.Setenv 即可生效。
func (s *Server) rateLimiterFor() *rateLimiter {
	s.rateOnce.Do(func() {
		cfg := rateLimitConfigFromEnv()
		if cfg.disabled {
			log.Printf("关键端点限流已关闭（%s=0 或速率配置非法）", EnvRateLimitPerMin)
			return
		}
		log.Printf("关键端点限流：%d 次/分钟，突发 %d（%s / %s）",
			cfg.perMin, cfg.burst, EnvRateLimitPerMin, EnvRateLimitBurst)
		s.rateLimiter = newRateLimiter(cfg)
	})
	return s.rateLimiter
}

// RateLimitMiddleware 对白名单端点做 per-IP + per-token 令牌桶限流。
//
// 放在 AccessMiddleware 外层（先限流、后鉴权）：洪水请求不会先把鉴权/审计路径跑一遍。
// 非白名单路径原样放行，任何既有行为（含 A/B 对拍）都不受影响。
func (s *Server) RateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !rateLimitedPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		lim := s.rateLimiterFor()
		if lim == nil {
			next.ServeHTTP(w, r)
			return
		}
		ipKey := rateLimitIP(r.RemoteAddr)
		tokenKey := rateLimitTokenKey(r.Header.Get(HeaderLANToken))
		wait, ok := lim.allow(ipKey, tokenKey, s.CurTime())
		if !ok {
			sec := int(math.Ceil(wait.Seconds()))
			if sec < 1 {
				sec = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(sec))
			WriteJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":         "too_many_requests",
				"retryAfterSec": sec,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateLimitIP 从 RemoteAddr 取来源 IP（解析失败时用原文，宁可多个桶也不要共享一个）。
func rateLimitIP(remoteAddr string) string {
	addr := strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	if addr == "" {
		return "unknown"
	}
	return addr
}

// rateLimitTokenKey 把令牌哈希成短指纹（不复用明文令牌做 map 键，避免内存里出现
// 可还原的令牌；哈希前缀足够区分调用方）。空令牌返回 ""（只受 IP 桶约束）。
func rateLimitTokenKey(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}
