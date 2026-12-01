package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// TimetableTemplate 取课表导入模板（GET /api/timetable/template?format=csv|xlsx）。
//
// 这是给桌面壳用的小接口：模板是 CSV/XLSX 二进制，HandleJSON 只会解 JSON，
// 装不下；所以单独开一个「取原始字节 → 包成 JSON」的方法。
//
// 返回值与 App 的绑定约定一致：
//   - 成功：{"filename":"timetable-template.csv","contentBase64":"..."} 的 JSON 字符串 + 200；
//   - 4xx/5xx：原样返回错误 JSON 体（如 {"error":"invalid_param",...}），由上层展示。
//
// 服务模式（remoteAPI）有同名实现，签名保持一致，桌面层只依赖 arbiterAPI 接口。
func (s *Server) TimetableTemplate(format string) (string, int) {
	q := url.Values{}
	q.Set("format", format)
	code, header, raw := apibase.DoRaw(s.Handler(), http.MethodGet, "/api/timetable/template?"+q.Encode())
	if code >= 400 {
		return string(raw), code
	}

	name := apibase.FilenameFromDisposition(header.Get("Content-Disposition"))
	if name == "" {
		name = "timetable-template." + strings.ToLower(strings.TrimSpace(format))
	}
	out, err := json.Marshal(map[string]string{
		"filename":      name,
		"contentBase64": base64.StdEncoding.EncodeToString(raw),
	})
	if err != nil {
		return string(raw), http.StatusInternalServerError
	}
	return string(out), code
}
