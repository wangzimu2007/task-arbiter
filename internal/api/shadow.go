package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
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
func ShadowHandler(next http.Handler, logPath string) http.Handler {
	if logPath == "" {
		base := os.Getenv("ARBITER_LOG_DIR")
		if base == "" {
			base = "logs"
		}
		logPath = filepath.Join(base, "shadow-writes.log")
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		log.Printf("shadow: 建日志目录失败：%v", err)
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("shadow: 打开日志失败（影子写将只记内存日志）：%v", err)
		f = nil
	}
	// 注意：这里**不能** defer f.Close()。
	// defer 会在 ShadowHandler 返回时执行，等于文件当场被关掉，
	// 之后每个请求写日志都会静默失败（踩过一次）。句柄跟着 handler 活到进程结束。

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		_ = r.Body.Close()

		rec := map[string]any{
			"at":     time.Now().Format("2006-01-02T15:04:05"),
			"method": r.Method,
			"path":   r.URL.Path,
			"query":  r.URL.RawQuery,
			"body":   string(body),
			"remote": r.RemoteAddr,
		}
		if line, err := json.Marshal(rec); err == nil {
			if f != nil {
				fmt.Fprintln(f, string(line))
			} else {
				log.Printf("shadow-write %s", line)
			}
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"shadow":true}`))
	})
}
