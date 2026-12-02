package api

import "github.com/wangzimu2007/task-arbiter/internal/apibase"

// HandleJSON 让进程内调用方（桌面壳）复用 HTTP 层的解析、校验与错误语义。
//
// 实现已搬到基座（apibase.DoJSON）；这里只把本包的路由接进去。路由表属于领域层、
// 留在 routes.go 的 Handler()，基座不能反向依赖它（否则成环），所以这一行转发必须留。
//
// T22 加固：进程内调用 = 桌面壳自己，自动带上本进程的桌面 capability（不一致会让
// 设置/优先级/强杀等敏感路由被 403 拦掉）。真实 HTTP 调用没有这个特权，必须由
// 桌面端自己从 %PROGRAMDATA%\arbiter\desktop-cap.txt 读文件后加请求头（第二轮接线）。
//
// 用法：path 必须是已注册的路由（如 "/api/calendar"），body 与 HTTP 请求体一致。
// 返回解析后的 JSON 与状态码；非 JSON 响应体返回空 map。
func (s *Server) HandleJSON(method, path string, body []byte) (map[string]any, int) {
	return apibase.DoJSONWithHeaders(s.Handler(), method, path, body, map[string]string{
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	})
}
