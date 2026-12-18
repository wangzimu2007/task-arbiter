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

// RedactTitlesDeep 递归把敏感标题键的值替换为 [redacted]，并把同一响应里其它字符串
// （如 preemptReason/preemptedBy/reason/detail）中拼接出现的原标题替换掉（原地修改）。
//
// R3-V4 / C1 C16：只遮蔽 title 键不够——让路中断会生成 “让路中断：<请求方标题> …” 的
// preemptReason/reason 与 preemptedBy；先收集全部标题值，再对字符串做包含替换，避免
// 外部响应从拼接文本重新泄漏原文。短于 2 字符的标题不参与包含替换，避免误伤。
func RedactTitlesDeep(v any) {
	titles := map[string]bool{}
	collectTitleValues(v, titles)
	redactWalk(v, titles)
}

func collectTitleValues(v any, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if IsSensitiveTitleKey(k) {
				if s, ok := val.(string); ok && len(s) >= 2 && s != "[redacted]" {
					out[s] = true
				}
				continue
			}
			collectTitleValues(val, out)
		}
	case []any:
		for i := range x {
			collectTitleValues(x[i], out)
		}
	}
}

func redactWalk(v any, titles map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if IsSensitiveTitleKey(k) {
				x[k] = "[redacted]"
				continue
			}
			switch s := val.(type) {
			case string:
				for t := range titles {
					if strings.Contains(s, t) {
						s = strings.ReplaceAll(s, t, "[redacted]")
					}
				}
				x[k] = s
			default:
				redactWalk(val, titles)
			}
		}
	case []any:
		for i := range x {
			if s, ok := x[i].(string); ok {
				for t := range titles {
					if strings.Contains(s, t) {
						s = strings.ReplaceAll(s, t, "[redacted]")
					}
				}
				x[i] = s
				continue
			}
			redactWalk(x[i], titles)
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
