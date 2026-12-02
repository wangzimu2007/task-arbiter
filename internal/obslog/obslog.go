// Package obslog 是 arbiter 的结构化日志层（T70）：标准库 log/slog 之上的薄封装，
// 不引入第三方依赖。
//
// 两种输出格式（由 -log-format / ARBITER_LOG_FORMAT 选择）：
//
//	json —— 每行一个 JSON 对象：{"ts":"2026-12-02T21:00:00.123+08:00","level":"info",
//	        "msg":"http request","requestId":"a1b2…","method":"POST","path":"/api/acquire",
//	        "status":200,"durationMs":1.8}
//	        固定键：ts / level / msg；其余为上下文字段（requestId、taskId、leaseId、
//	        method、path、status…）。标准库 log.Printf 的旧日志也会被桥接成 JSON
//	        （level=info，msg=原文，多一个 "legacy":true 字段），保证同一个文件里
//	        **每一行都是合法 JSON**，jq / Loki / Promtail 能直接解析。
//	text —— 默认格式，保持旧行为：标准库 log 的输出、前缀（LstdFlags）、落盘目标
//	        全部不变；新增的 slog 调用输出 "ts=… level=info msg=…" 的 key=value 文本。
//
// 设计约束：
//   - 默认 text：现有部署/脚本用 grep 看日志，默认换 JSON 等于破坏他们的用法；
//     要结构化就用显式开关（服务可用系统环境变量，免得重装服务）。
//   - 不猜级别：旧 log.Printf 行没有级别信息，统一按 info 记 level，另带 legacy=true
//     标明「这行不是结构化调用产生的」；不要用关键词猜 level（"失败" 出现不等于 error）。
//   - 不写敏感值：包本身不收集字段，字段由调用方给；requestId 只接受受限字符集，
//     防止日志注入/伪造（控制字符、换行、超长）。
//   - requestId 生成/传递：中间件生成（或沿用调用方合法值）→ context →
//     同一请求内所有日志自动带 requestId（见 Logger/RequestID）。
package obslog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

// 格式名与开关。
const (
	// FormatText 是默认格式（保持旧日志行为）。
	FormatText = "text"
	// FormatJSON 是结构化 JSON 行格式。
	FormatJSON = "json"

	// EnvLogFormat 是格式选择的环境变量（-log-format 显式传值时优先于它）。
	EnvLogFormat = "ARBITER_LOG_FORMAT"

	// HeaderRequestID 是请求/响应携带 request id 的头。
	HeaderRequestID = "X-Request-Id"

	// legacyField 标记「由标准库 log 桥接过来的旧日志行」。
	legacyField = "legacy"

	// maxRequestIDLen 是允许沿用的调用方 request id 最大长度。
	maxRequestIDLen = 64
)

// tsLayout 是日志时间戳格式：毫秒精度、带时区，便于和审计事件（秒级）区分先后。
const tsLayout = "2006-01-02T15:04:05.000Z07:00"

// ctxKeyRequestID 是 context 里 request id 的键。
type ctxKeyRequestID struct{}

// NormalizeFormat 归一格式名：大小写/空白容错，未知值原样返回（交给 ParseFormat 报错）。
func NormalizeFormat(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ParseFormat 解析格式名；空串按 text（默认）。未知值返回 error，调用方应在启动时报错，
// 不要静默回退——用户以为自己开了 JSON 却发现日志还是文本，比启动失败更难查。
func ParseFormat(raw string) (string, error) {
	switch NormalizeFormat(raw) {
	case "", FormatText:
		return FormatText, nil
	case FormatJSON:
		return FormatJSON, nil
	default:
		return "", &FormatError{Value: raw}
	}
}

// FormatError 表示非法的日志格式名。
type FormatError struct{ Value string }

// Error 实现 error。
func (e *FormatError) Error() string {
	return "未知日志格式 " + e.Value + "（可选 text / json）"
}

// ResolveFormat 决定实际使用的格式：显式参数（flag）优先，其次环境变量，最后默认 text。
//
// 返回值 error 只在显式给了非法值时出现（环境变量非法也报错：与 flag 同样的显式输入）。
func ResolveFormat(flagValue string) (string, error) {
	if strings.TrimSpace(flagValue) != "" {
		return ParseFormat(flagValue)
	}
	if env := strings.TrimSpace(os.Getenv(EnvLogFormat)); env != "" {
		return ParseFormat(env)
	}
	return FormatText, nil
}

// Init 初始化全局结构化日志。
//
// out 是最终落点（服务是 logrotate.Writer，serve 是 stderr/控制台）。
// 返回前会替换 slog 默认 logger；json 格式下还会接管标准库 log 的输出（桥接成 JSON 行）。
// 重复调用是安全的（每次重建 handler），测试可反复 Init；测试结束建议恢复：
//
//	old := slog.Default(); oldOut := log.Writer(); oldFlags := log.Flags()
//	...
//	slog.SetDefault(old); log.SetOutput(oldOut); log.SetFlags(oldFlags)
func Init(format string, out io.Writer) error {
	f, err := ParseFormat(format)
	if err != nil {
		return err
	}
	if out == nil {
		out = os.Stderr
	}
	opts := &slog.HandlerOptions{
		Level:       slog.LevelInfo,
		ReplaceAttr: replaceAttr,
	}
	switch f {
	case FormatJSON:
		h := slog.NewJSONHandler(out, opts)
		slog.SetDefault(slog.New(h))
		// 旧 log.Printf 行也必须是合法 JSON：清掉标准库自带时间前缀（时间由记录里的
		// ts 字段给），把每条日志桥接成一条结构化记录。
		log.SetFlags(0)
		log.SetOutput(&legacyWriter{handler: h})
	default:
		// text 模式**不动**标准库 log（落点/前缀由调用方维持旧行为）。
		//
		// 但 slog.SetDefault 自己会把标准库 log 的输出改成「走 slog handler」
		// （Go 1.21+ 的行为），那会破坏旧行为（服务日志被改成 text handler 的
		// time=/level= 格式）。所以先记下调用方原有的输出/前缀，SetDefault 之后还原。
		oldOut, oldFlags := log.Writer(), log.Flags()
		h := slog.NewTextHandler(out, opts)
		slog.SetDefault(slog.New(h))
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}
	return nil
}

// replaceAttr 统一两种格式的键名/值形状：
//   - time → ts（毫秒精度字符串，避免各采集端对 time.Time 的编码差异）
//   - level → 小写（info/warn/error/debug）
//   - 去掉 source（调用点信息对本服务排障价值低，且会让 JSON 行变长）
func replaceAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Key {
	case slog.TimeKey:
		if t, ok := a.Value.Any().(time.Time); ok {
			return slog.String("ts", t.Format(tsLayout))
		}
		return slog.String("ts", a.Value.String())
	case slog.LevelKey:
		if lvl, ok := a.Value.Any().(slog.Level); ok {
			switch {
			case lvl >= slog.LevelError:
				return slog.String("level", "error")
			case lvl >= slog.LevelWarn:
				return slog.String("level", "warn")
			case lvl >= slog.LevelInfo:
				return slog.String("level", "info")
			default:
				return slog.String("level", "debug")
			}
		}
		return a
	case slog.SourceKey:
		return slog.Attr{}
	}
	return a
}

// legacyWriter 把标准库 log 的每行文本桥接成一条 level=info 的 slog 记录。
//
// 线程安全：log 包自己保证同一 Logger 的输出串行，Write 之间不会交错；这里不再加锁。
type legacyWriter struct{ handler slog.Handler }

// Write 实现 io.Writer。按行切分（防御一次 Write 里多行），每行发一条记录。
func (w *legacyWriter) Write(p []byte) (int, error) {
	n := len(p)
	for _, line := range strings.Split(string(p), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		rec := slog.NewRecord(time.Now(), slog.LevelInfo, line, 0)
		rec.AddAttrs(slog.Bool(legacyField, true))
		_ = w.handler.Handle(context.Background(), rec)
	}
	return n, nil
}

// NewRequestID 生成一个 16 位十六进制 request id（8 字节随机）。
//
// 不用 uuid 是为了零依赖、长度固定、URL/头里都安全；碰撞概率对单实例排障足够。
func NewRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败极罕见（系统熵源问题）；退回纳秒时间，至少不会 panic。
		return "t" + hex.EncodeToString([]byte(time.Now().Format("150405.000000000")))
	}
	return hex.EncodeToString(b[:])
}

// ValidRequestID 判断调用方给的 request id 能否沿用（防止日志注入/伪造）。
//
// 规则：1–64 字符，只允许字母/数字/点/下划线/连字符，首字符必须是字母或数字。
func ValidRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i, r := range id {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if i == 0 && !ok {
			return false
		}
		if ok || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// RequestIDOrNew 沿用合法的调用方 request id，否则生成新的。
func RequestIDOrNew(in string) string {
	if ValidRequestID(in) {
		return in
	}
	return NewRequestID()
}

// WithRequestID 把 request id 放进 context。
func WithRequestID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxKeyRequestID{}, id)
}

// RequestIDFromContext 从 context 取 request id（没有返回空串）。
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(ctxKeyRequestID{}).(string)
	return id
}

// RequestID 从 HTTP 请求取 request id（中间件写入 context 后，handler 都能拿到）。
func RequestID(r *http.Request) string {
	if r == nil {
		return ""
	}
	return RequestIDFromContext(r.Context())
}

// Logger 返回带请求上下文的 logger：context 里有 request id 时自动带上 requestId 字段。
//
// 用法：obslog.Logger(r.Context()).Info("task approved", "taskId", id)
func Logger(ctx context.Context) *slog.Logger {
	base := slog.Default()
	if id := RequestIDFromContext(ctx); id != "" {
		return base.With(slog.String("requestId", id))
	}
	return base
}

// LoggerWith 返回带固定字段的 logger（后台循环等没有 request 的场景用）。
func LoggerWith(args ...any) *slog.Logger {
	return slog.Default().With(args...)
}
