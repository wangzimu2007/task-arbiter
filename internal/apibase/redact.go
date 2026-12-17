package apibase

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

// R3-V3 C16 / R2-31：对外（非受信桌面）最小披露的统一脱敏工具。
//
// 遮蔽所有自由文本标题别名：title / label / *Title（byTitle、taskTitle、occupantTitle…）。
// 只用于“对外响应”；受信桌面仍保留必要展示（桌面进程身份通过后不调用）。
func IsSensitiveTitleKey(k string) bool {
	return k == "title" || k == "label" || strings.HasSuffix(k, "Title")
}

// RedactTitlesDeep 递归把敏感标题键的值替换为 [redacted]（原地修改 map/slice）。
func RedactTitlesDeep(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if IsSensitiveTitleKey(k) {
				x[k] = "[redacted]"
				continue
			}
			RedactTitlesDeep(val)
		}
	case []any:
		for i := range x {
			RedactTitlesDeep(x[i])
		}
	}
}

// RedactJSONTitles 对 JSON 响应体做标题脱敏；解析失败/非 JSON 原样返回（不破坏响应）。
func RedactJSONTitles(raw []byte) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return raw
	}
	RedactTitlesDeep(generic)
	out, err := json.Marshal(generic)
	if err != nil {
		return raw
	}
	return out
}

// RedactingResponseWriter 缓冲响应并在 Flush 时对非受信桌面请求脱敏标题字段。
// 用于 handleAcquire 这类会在多处 return 409/200 的 handler，避免逐个分支手写脱敏。
// 非 JSON 响应（正常不会出现）原样写回；状态码/响应头保持不变。
type RedactingResponseWriter struct {
	http.ResponseWriter
	Enabled     bool
	status      int
	wroteHeader bool
	buf         bytes.Buffer
}

func (w *RedactingResponseWriter) WriteHeader(code int) {
	if !w.Enabled {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
}

func (w *RedactingResponseWriter) Write(p []byte) (int, error) {
	if !w.Enabled {
		return w.ResponseWriter.Write(p)
	}
	return w.buf.Write(p)
}

// Flush 把缓冲的响应脱敏后写出。必须在 handler 返回前调用（defer）；只写一次。
func (w *RedactingResponseWriter) Flush() {
	if !w.Enabled {
		return
	}
	body := w.buf.Bytes()
	if len(body) > 0 {
		body = RedactJSONTitles(body)
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	if w.wroteHeader || len(body) > 0 {
		w.ResponseWriter.WriteHeader(status)
	}
	if len(body) > 0 {
		_, _ = w.ResponseWriter.Write(body)
	}
}
