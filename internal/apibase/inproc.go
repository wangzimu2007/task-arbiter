package apibase

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	if len(body) == 0 {
		body = []byte("{}")
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	// 进程内调用就是"本机桌面端"，必须这么标：
	//   - httptest.NewRequest 默认 RemoteAddr 是 192.0.2.1:1234（TEST-NET，看起来像外网），
	//     不改成回环会被访问控制中间件当局域网请求要令牌；
	//   - 桌面端还要豁免 AI 访问模式（readonly/off 不该锁掉用户自己的界面）。
	// 真实 HTTP 调用走 127.0.0.1 时天然满足这两条，这里只是补齐进程内路径的等价语义。
	req.RemoteAddr = "127.0.0.1:0"
	req.Header.Set(HeaderClient, ClientDesktop)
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
