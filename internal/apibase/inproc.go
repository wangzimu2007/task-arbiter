package apibase

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
)

// DoJSON 让进程内调用方（桌面壳）复用 HTTP 层的解析、校验与错误语义。
//
// 为什么要它：桌面壳的写操作已经走 api.Server 的 typed 方法（ApproveTask 等），
// 但课表/保留段/设置没有 typed 方法。与其在桌面侧重复一遍校验逻辑（迟早漂移），
// 不如把请求直接喂给同一套 handler。
//
// 为什么是自由函数而不是 Server 方法：路由表（Handler）属于领域层、留在
// internal/api；基座不能反向依赖它，否则成环。api.Server.HandleJSON 只留一行
// 转发，把本包的路由接进来。
//
// 用法：path 必须是已注册的路由（如 "/api/calendar"），body 与 HTTP 请求体一致。
// 返回解析后的 JSON 与状态码；非 JSON 响应体返回空 map。
func DoJSON(h http.Handler, method, path string, body []byte) (map[string]any, int) {
	return DoJSONWithHeaders(h, method, path, body, nil)
}

// DoJSONWithHeaders 与 DoJSON 相同，但允许调用方附加请求头（Nil = 不加）。
//
// 用途（T22 加固）：api.Server.HandleJSON 会把当前进程的桌面 capability 自动带上，
// 这样桌面壳的进程内写操作（设置/优先级/强杀等敏感路由）继续可用；真实 HTTP 调用
// 没有这个特权，必须自己从 ProgramData 读文件。
func DoJSONWithHeaders(h http.Handler, method, path string, body []byte, headers map[string]string) (map[string]any, int) {
	if len(body) == 0 {
		body = []byte("{}")
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	// 进程内调用就是"本机桌面端"，必须这么标：
	//   - httptest.NewRequest 默认 RemoteAddr 是 192.0.2.1:1234（TEST-NET，看起来像外网），
	//     不改成回环会被访问控制中间件当局域网请求要令牌；
	//   - 默认 Host 是 example.com，会被 Host 白名单（防 DNS rebinding）421 拦掉，
	//     改成回环字面量与真实 HTTP 调用（127.0.0.1）等价；
	//   - 桌面端还要豁免 AI 访问模式（readonly/off 不该锁掉用户自己的界面）。
	// 真实 HTTP 调用走 127.0.0.1 时天然满足这三条，这里只是补齐进程内路径的等价语义。
	req.RemoteAddr = "127.0.0.1:0"
	req.Host = "127.0.0.1"
	req.Header.Set(HeaderClient, ClientDesktop)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	out := map[string]any{}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			out = map[string]any{"raw": rec.Body.String()}
		}
	}
	return out, rec.Code
}

// DoRaw 让进程内调用方（桌面壳）复用同一套路由，但拿原始字节而不是 JSON。
//
// 为什么需要它：课表导入模板是 CSV / XLSX 二进制，DoJSON 只解 JSON，
// 装不下这种响应；但桌面壳又必须走同一条路由，否则模板会变成第二份实现、迟早漂移。
func DoRaw(h http.Handler, method, path string) (code int, header http.Header, body []byte) {
	req := httptest.NewRequest(method, path, nil)
	// 与 DoJSON 同理：进程内调用等价于本机桌面端（Host 白名单 / 访问模式都按本机算）。
	req.RemoteAddr = "127.0.0.1:0"
	req.Host = "127.0.0.1"
	req.Header.Set(HeaderClient, ClientDesktop)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

// FilenameFromDisposition 从 Content-Disposition 里取文件名。
//
// 同时认 filename="a.csv" 与 RFC 6266 的 filename*=UTF-8”a.csv；
// 拿不到时返回空串，由调用方决定兜底名。
func FilenameFromDisposition(v string) string {
	for _, part := range strings.Split(v, ";") {
		part = strings.TrimSpace(part)
		lower := strings.ToLower(part)
		switch {
		case strings.HasPrefix(lower, "filename*="):
			val := strings.TrimSpace(part[len("filename*="):])
			// 形如 UTF-8''%E8%AF%BE.csv：取两个单引号之后的部分再解百分号
			if i := strings.Index(val, "''"); i >= 0 {
				val = val[i+2:]
			}
			if dec, err := url.PathUnescape(val); err == nil {
				return strings.Trim(dec, `"`)
			}
			return strings.Trim(val, `"`)
		case strings.HasPrefix(lower, "filename="):
			return strings.Trim(strings.TrimSpace(part[len("filename="):]), `"`)
		}
	}
	return ""
}
