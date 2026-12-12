package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ShadowHandler 把写请求拦下来只记录、不执行，用于切换前的"写路径影子"演练。
//
// 为什么需要它：v2 从没接过真实写流量。让 13 个任务照常发请求、v2 只记账不生效，
// 可以在完全不改变生产状态的前提下验证「请求形状对不对、v2 会怎么处理」。
//
// 判定规则：
//   - GET/HEAD/OPTIONS 原样放行（读路径本来就是安全的）
//   - 其它方法一律不落到业务 handler，写一行 JSON 到 logPath，返回 {"ok":true,"shadow":true}
//
// 注意：放行读请求意味着影子实例仍会读真实（副本）库，这符合演练目的。
//
// T78（脱敏）：影子日志落在 logs/shadow-writes.log，而写请求体里可能带
// 强杀密码（/api/preempt/guard/enable）、通知渠道密钥（/api/notify/channels 的
// config）、日历订阅令牌（/api/ics?token=）。这里必须当「日志」对待：
//   - JSON body 按 core.IsSensitivePayloadKey 递归把敏感字段替换成 [REDACTED]；
//   - 非 JSON body 只记长度 + SHA-256 摘要，原文绝不落盘；
//   - query 里的敏感参数按 core.RedactQueryString 替换值、保留其它参数。
//
// 脱敏规则与字段清单见 docs/SHADOW-MODE.md；实现复用 core/redact.go 的基元。
func ShadowHandler(next http.Handler, logPath string) http.Handler {
	if logPath == "" {
		base := os.Getenv("ARBITER_LOG_DIR")
		if base == "" {
			base = "logs"
		}
		logPath = filepath.Join(base, "shadow-writes.log")
	}
	// #nosec G703 -- logPath 由运维通过配置/环境变量指定（非 HTTP 入参），且已 Clean；见 docs/SHADOW-MODE.md
	if err := os.MkdirAll(filepath.Dir(logPath), 0o750); err != nil {
		log.Printf("shadow: 建日志目录失败：%v", err)
	}
	// 注意：**不要**长期持有文件句柄。
	// 既不能 defer Close（会在 ShadowHandler 返回时当场关掉，之后写入静默失败），
	// 也不能一直开着（测试的 TempDir 清理会失败、日志轮转也麻烦）。
	// 影子模式流量很小，每次写打开→写→关闭最省心。

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		_ = r.Body.Close()

		rec := map[string]any{
			"at":        time.Now().Format("2006-01-02T15:04:05"),
			"method":    r.Method,
			"path":      r.URL.Path,
			"query":     core.RedactQueryString(r.URL.RawQuery),
			"bodyBytes": len(body),
			"remote":    r.RemoteAddr,
		}
		appendShadowBody(rec, body)
		if line, err := json.Marshal(rec); err == nil {
			// #nosec G703,G304 -- 同上：logPath 为运维配置的日志文件路径（ShadowHandler 生产调用方只传 logDir() + 常量 shadow-writes.log），不是请求可控路径
			// 0600：影子日志按日志文件收敛到仅属主可读（与 service.log/metrics.csv/logrotate 一致）；
			// 内容经 T78 脱敏（敏感字段 [REDACTED]、非 JSON 只记长度+SHA-256），不是明文秘密。
			f, ferr := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if ferr != nil {
				log.Printf("shadow-write %s", line) // 落盘失败退回标准日志，不影响请求
			} else {
				_, _ = fmt.Fprintln(f, string(line))
				_ = f.Close()
			}
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"shadow":true}`))
	})
}

// appendShadowBody 把请求体的「可记录形态」放进影子日志记录（T78）。
//
//   - 空 body：记 body:""（与历史格式一致）；
//   - JSON 对象/数组：记脱敏后的 body 文本（字段级 [REDACTED]）；
//   - 其它（表单 / 二进制 / 明文密码串）：只记长度与 SHA-256 摘要，绝不记原文。
func appendShadowBody(rec map[string]any, body []byte) {
	if len(body) == 0 {
		rec["body"] = ""
		return
	}
	if redacted, ok := core.RedactJSONPayload(body); ok {
		rec["body"] = redacted
		return
	}
	sum := sha256.Sum256(body)
	rec["bodySHA256"] = hex.EncodeToString(sum[:])
}
