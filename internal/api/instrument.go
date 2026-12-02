package api

// T70：HTTP 请求可观测性中间件。
//
// 职责（一个中间件做完四件事，避免多层包装）：
//  1. request id：优先沿用调用方合法的 X-Request-Id，否则生成 16 位 hex；
//     写回响应头，并放进 context —— 同一请求内所有日志/审计都能带上它；
//  2. 请求计数 + 时延直方图（Prometheus，见 /metrics）；
//  3. 在途请求数（gauge）；
//  4. 请求日志：只记「有动作/有错误」的请求（非 GET 或 status>=400），
//     避免桌面端 1 次/秒轮询 /api/state 把日志刷爆；ARBITER_HTTP_LOG_ALL=1 可全记。
//
// 位置：最外层（包住 Recover/RateLimit/Access）。这样 429/401/500 也会被计数与记录，
// 而 panic 由内层 RecoverMiddleware 转成 500 后仍能被这里正确观测到状态码。
//
// 隐私：request id 只回显合法字符集（见 obslog.ValidRequestID），日志只记
// method/path/status/耗时/来源类别，不记 query（/api/ics 的 ?token= 不能进日志）、
// 不记 body、不记 header。

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/prom"
)

const (
	// metricHTTPRequestsTotal 是请求计数（method × path 模板 × status）。
	metricHTTPRequestsTotal = "arbiter_http_requests_total"
	// metricHTTPRequestDuration 是请求时延直方图（秒）。
	metricHTTPRequestDuration = "arbiter_http_request_duration_seconds"
	// metricHTTPInFlight 是在途请求数。
	metricHTTPInFlight = "arbiter_http_requests_in_flight"

	// EnvHTTPLogAll=1 时连 GET 轮询也逐条写日志（排障用；默认关，防刷爆日志）。
	EnvHTTPLogAll = "ARBITER_HTTP_LOG_ALL"

	// pathUnmatched 是「没有匹配到任何路由」的 path 标签值。
	//
	// 必须归一，否则扫描器/404 探测会让 path 标签基数爆炸（Prometheus 大忌）；
	// 具体路径仍能从请求日志/审计里看到。
	pathUnmatched = "unmatched"
)

// requestRecorder 包住 ResponseWriter 记录状态码/字节数。
//
// 必须实现 Flusher / Hijacker / ReaderFrom / Unwrap，否则包一层会让依赖这些
// 能力的 handler 行为变化（net/http 会按接口断言降级）。本服务目前没有流式 handler，
// 但中间件不该对上层代码有隐性影响。
type requestRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (r *requestRecorder) WriteHeader(code int) {
	if r.wrote {
		return // 与 net/http 一致：只有第一次生效
	}
	r.status = code
	r.wrote = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *requestRecorder) Write(p []byte) (int, error) {
	if !r.wrote {
		r.status = http.StatusOK
		r.wrote = true
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *requestRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *requestRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := r.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("http: ResponseWriter 不支持 Hijack")
}

func (r *requestRecorder) ReadFrom(src io.Reader) (int64, error) {
	if !r.wrote {
		r.status = http.StatusOK
		r.wrote = true
	}
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		n, err := rf.ReadFrom(src)
		r.bytes += n
		return n, err
	}
	n, err := io.Copy(r.ResponseWriter, src)
	r.bytes += n
	return n, err
}

// Unwrap 让 http.ResponseController 能找到底层 ResponseWriter。
func (r *requestRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// status 返回已写出的状态码（没写过时按 200）。
func (r *requestRecorder) statusCode() int {
	if !r.wrote {
		return http.StatusOK
	}
	return r.status
}

// RequestMiddleware 是 T70 请求观测中间件（见文件头注释）。
func (s *Server) RequestMiddleware(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := obslog.RequestIDOrNew(r.Header.Get(obslog.HeaderRequestID))
		r = r.WithContext(obslog.WithRequestID(r.Context(), id))
		// 先写头再执行：handler 无论回什么（含 401/429/500）客户端都能拿到 id，
		// 排障时可以把一次报错和服务端日志对上。
		w.Header().Set(obslog.HeaderRequestID, id)

		rec := &requestRecorder{ResponseWriter: w, status: http.StatusOK}
		s.inFlight.Add(1)
		defer func() {
			s.inFlight.Add(-1)
			status := rec.statusCode()
			dur := time.Since(start)
			tmpl := routeTemplate(mux, r)
			s.httpMetricsRegistry().Inc(metricHTTPRequestsTotal,
				"HTTP 请求总数（按 method / 路由模板 / 状态码）。",
				prom.Labels("method", r.Method, "path", tmpl, "status", strconv.Itoa(status)))
			s.httpMetricsRegistry().Observe(metricHTTPRequestDuration,
				"HTTP 请求时延（秒）。",
				prom.Labels("method", r.Method, "path", tmpl), dur.Seconds())
			s.logRequest(r, tmpl, status, rec.bytes, dur)
		}()
		next.ServeHTTP(rec, r)
	})
}

// logRequest 按「有动作/有错误」策略写一条结构化请求日志。
func (s *Server) logRequest(r *http.Request, tmpl string, status int, bytes int64, dur time.Duration) {
	if !shouldLogRequest(r, status) {
		return
	}
	level := slog.LevelInfo
	if status >= http.StatusInternalServerError {
		level = slog.LevelError
	}
	// remote 只给类别（本机/局域网），不记 IP：本机服务上 IP 维度几乎没有排障价值，
	// 却会带来「把用户设备信息写进日志」的隐私问题。
	remote := "lan"
	if apibase.IsLoopback(r.RemoteAddr) {
		remote = "loopback"
	}
	// requestId 由 obslog.Logger(ctx) 自动带上（context 里已有），这里不再重复传，
	// 否则 JSON 会出现两个同名键。
	obslog.Logger(r.Context()).LogAttrs(r.Context(), level, "http request",
		slog.String("method", r.Method),
		slog.String("path", tmpl),
		slog.Int("status", status),
		slog.Float64("durationMs", float64(dur.Microseconds())/1000),
		slog.Int64("bytes", bytes),
		slog.String("remote", remote),
	)
}

// shouldLogRequest 决定是否写请求日志（默认只记非 GET 与错误）。
func shouldLogRequest(r *http.Request, status int) bool {
	if strings.TrimSpace(os.Getenv(EnvHTTPLogAll)) == "1" {
		return true
	}
	if status >= http.StatusBadRequest {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false // 轮询读请求：只计数不写日志，避免日志被 1 次/秒的 /api/state 刷满
	}
	return true
}

// routeTemplate 把请求路径归一成「路由模板」，作为 Prometheus 的 path 标签。
//
// 用 mux.Handler(r) 拿注册时写的 pattern（如 /api/tasks/{id}/reset、
// /api/notify/channels/），不把具体 id 写进标签；未命中任何路由时统一记 unmatched。
func routeTemplate(mux *http.ServeMux, r *http.Request) string {
	if mux == nil || r == nil {
		return pathUnmatched
	}
	_, pattern := mux.Handler(r)
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return pathUnmatched
	}
	// 带方法的注册（"GET /api/x"）：去掉方法前缀，只留路径模板。
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		pattern = strings.TrimSpace(pattern[i+1:])
	}
	// 兜底路由注册的是 "/"：请求路径不是 "/" 说明没命中任何真实路由。
	if pattern == "/" && r.URL.Path != "/" {
		return pathUnmatched
	}
	return pattern
}
