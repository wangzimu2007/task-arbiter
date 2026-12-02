package api

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/timetable"
)

// rawGet 发 GET 并拿原始响应（模板是 CSV/XLSX，get() 只会解 JSON）。
func rawGet(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	// 访问中间件要求「非本机请求带令牌」；httptest 默认 RemoteAddr=192.0.2.1（非本机），
	// 这里显式标成本机，和其它 internal/api 测试保持一致（2026-12-01 合并 LAN 访问后修）。
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8787"
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// importBody 组 POST /api/timetable/import 的请求体。
func importBody(filename string, content []byte) map[string]any {
	return map[string]any{
		"filename":      filename,
		"contentBase64": base64.StdEncoding.EncodeToString(content),
	}
}

// TestTimetableImportAppends 导入 2 块：**追加**到已有课表（旧块一个字节不动），
// 坏行进 errors/skipped，响应里带新块 id。
func TestTimetableImportAppends(t *testing.T) {
	st := freeState()
	st.Timetable.Blocks = []core.Block{{
		ID: "cal-old", Days: []int{1}, Start: "07:00", End: "08:00",
		Policy: core.PolicyFree, Label: "旧课", Source: "manual",
	}}
	s := newTestServer(t, st, goodProbe())

	csv := "名称,星期,开始,结束\n" +
		"高数,1;3,08:00,09:40\n" +
		"英语,2,14:00,15:40\n" +
		"坏行,3,10:00\n" // 缺结束时间 → 跳过
	code, out := post(t, s, "/api/timetable/import", importBody("课表.csv", []byte(csv)))
	if code != http.StatusOK {
		t.Fatalf("导入应 200：%d %v", code, out)
	}
	if out["ok"] != true || out["imported"] != float64(2) || out["skipped"] != float64(1) {
		t.Fatalf("导入统计不对：%v", out)
	}
	errs := out["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("应有 1 条错误行：%v", errs)
	}
	if msg := errs[0].(map[string]any)["msg"].(string); !strings.Contains(msg, "结束时间") {
		t.Fatalf("错误文案应说明结束时间：%q", msg)
	}
	blocksOut := out["blocks"].([]any)
	if len(blocksOut) != 2 {
		t.Fatalf("响应应带 2 个新块：%v", blocksOut)
	}

	// 库里：旧块保留 + 新块追加 = 3 块；新块 id 非空且 cal- 前缀。
	saved, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(saved.Timetable.Blocks) != 3 {
		t.Fatalf("导入应追加：期望 3 块，实际 %d", len(saved.Timetable.Blocks))
	}
	var old, imported int
	for _, b := range saved.Timetable.Blocks {
		switch b.Source {
		case "manual":
			old++
			if b.ID != "cal-old" || b.Label != "旧课" || b.Start != "07:00" || b.End != "08:00" {
				t.Fatalf("已有块被改了：%+v", b)
			}
		case "import":
			imported++
			if !strings.HasPrefix(b.ID, "cal-") {
				t.Fatalf("导入块 id 应沿用 cal- 前缀：%q", b.ID)
			}
			if b.Policy != core.PolicyFree {
				t.Fatalf("导入块 Policy 应为 free：%q", b.Policy)
			}
		}
	}
	if old != 1 || imported != 2 {
		t.Fatalf("旧块 %d / 导入块 %d，期望 1/2", old, imported)
	}
}

// TestTimetableImportInvalid 解不出块 / base64 非法 / 空文件 → 400 invalid_param。
func TestTimetableImportInvalid(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	cases := []struct {
		name string
		body map[string]any
	}{
		{"非法 base64", map[string]any{"filename": "x.csv", "contentBase64": "不是base64!!"}},
		{"空文件", map[string]any{"filename": "x.csv", "contentBase64": ""}},
		{"解析出 0 块", importBody("x.csv", []byte("名称,星期,开始,结束\n"))},
		{"未知格式", importBody("x.bin", []byte("\x00\x01\x02"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := post(t, s, "/api/timetable/import", tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("应 400：%d %v", code, out)
			}
			if out["error"] != "invalid_param" {
				t.Fatalf("错误码应为 invalid_param：%v", out)
			}
		})
	}
}

// TestTimetableImportRejectsXLSXZipBomb：T81 —— 小文件高压缩比的 xlsx（zip 炸弹）
// 在 HTTP 层必须是 400 invalid_param，绝不能让服务先解压再 OOM。
func TestTimetableImportRejectsXLSXZipBomb(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	// 解压后 4MB 全 0、压缩后只有几 KB：压缩比远超 100:1。
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "xl/worksheets/sheet1.xml", Method: zip.Deflate})
	if err != nil {
		t.Fatalf("创建 zip 条目失败：%v", err)
	}
	if _, err := io.CopyN(w, zeroByteReader{}, 4<<20); err != nil {
		t.Fatalf("写 zip 条目失败：%v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip 失败：%v", err)
	}
	bomb := buf.Bytes()
	if len(bomb) > 1<<20 {
		t.Fatalf("炸弹压缩后应远小于 1MB，实际 %d 字节", len(bomb))
	}

	code, out := post(t, s, "/api/timetable/import", importBody("课表.xlsx", bomb))
	if code != http.StatusBadRequest {
		t.Fatalf("zip 炸弹应 400，实际 %d %v", code, out)
	}
	if out["error"] != "invalid_param" {
		t.Fatalf("错误码应为 invalid_param：%v", out)
	}
}

// zeroByteReader 生成全 0 字节而不占内存（给 zip 炸弹测试用）。
type zeroByteReader struct{}

func (zeroByteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// TestTimetableImportRejectsOversizeXLSXRowCount：T81 —— 超过 5000 行的 xlsx 也 400。
func TestTimetableImportRejectsOversizeXLSXRowCount(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	sw, err := f.NewStreamWriter("Sheet1")
	if err != nil {
		t.Fatalf("创建流式写入器失败：%v", err)
	}
	rows := timetable.MaxXLSXRows + 1
	for i := 0; i < rows; i++ {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		values := []any{"课", "1", "08:00", "09:40"}
		if i == 0 {
			values = []any{"名称", "星期", "开始", "结束"}
		}
		if err := sw.SetRow(cell, values); err != nil {
			t.Fatalf("写第 %d 行失败：%v", i+1, err)
		}
	}
	if err := sw.Flush(); err != nil {
		t.Fatalf("flush 失败：%v", err)
	}
	raw, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("导出 xlsx 失败：%v", err)
	}

	code, out := post(t, s, "/api/timetable/import", importBody("课表.xlsx", raw.Bytes()))
	if code != http.StatusBadRequest {
		t.Fatalf("超行数上限应 400，实际 %d %v", code, out)
	}
	if out["error"] != "invalid_param" {
		t.Fatalf("错误码应为 invalid_param：%v", out)
	}
}

// TestTimetableTemplate 模板下载：csv 200 带 BOM 与表头，xlsx 200 是真工作簿。
func TestTimetableTemplate(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	// --- csv ---
	rec := rawGet(t, s, "/api/timetable/template?format=csv")
	if rec.Code != http.StatusOK {
		t.Fatalf("csv 模板应 200：%d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("csv Content-Type 不对：%q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "timetable-template.csv") {
		t.Fatalf("csv Content-Disposition 不对：%q", cd)
	}
	body := rec.Body.Bytes()
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("csv 应带 UTF-8 BOM（Excel 中文不乱码）")
	}
	if !strings.Contains(string(body), "名称,星期,开始,结束") {
		t.Fatalf("csv 表头不对：%s", body)
	}
	// 首行表头 + 2 行示例
	if lines := strings.Split(strings.TrimSpace(string(body)), "\n"); len(lines) != 3 {
		t.Fatalf("模板应为表头 + 2 行示例，实际 %d 行", len(lines))
	}

	// --- xlsx ---
	rec = rawGet(t, s, "/api/timetable/template?format=xlsx")
	if rec.Code != http.StatusOK {
		t.Fatalf("xlsx 模板应 200：%d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "spreadsheetml.sheet") {
		t.Fatalf("xlsx Content-Type 不对：%q", ct)
	}
	if rec.Header().Get("X-Fallback") != "" {
		t.Fatalf("excelize 可用，不该降级：%q", rec.Header().Get("X-Fallback"))
	}
	// xlsx 本质是 zip（PK\x03\x04）
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte("PK\x03\x04")) {
		t.Fatalf("xlsx 应以 zip 魔数开头，实际 % x", rec.Body.Bytes()[:4])
	}

	// --- 非法 format ---
	rec = rawGet(t, s, "/api/timetable/template?format=pdf")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("不支持的 format 应 400：%d", rec.Code)
	}
}

// TestTimetableImportBeforeBusyBlock 导入块要插在保留段之前。
//
// 顺序只影响显示与 /api/state 的兼容数组（裁决已改为显式规则，见 PolicyAt），
// 但保持"课表在前"能让界面顺序与旧版一致，所以这里钉住它。
func TestTimetableImportBeforeBusyBlock(t *testing.T) {
	st := freeState()
	st.Timetable.Blocks = []core.Block{{
		ID: "resv-1", Days: []int{1}, Start: "19:00", End: "24:00",
		Policy: core.PolicyBusy, Label: "晚上保留", Source: "manual",
	}}
	s := newTestServer(t, st, goodProbe())

	csv := "名称,星期,开始,结束\n晚课,1,19:30,21:00\n"
	if code, out := post(t, s, "/api/timetable/import", importBody("课表.csv", []byte(csv))); code != 200 {
		t.Fatalf("导入失败：%d %v", code, out)
	}
	saved, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(saved.Timetable.Blocks) != 2 {
		t.Fatalf("应有 2 块，实际 %d", len(saved.Timetable.Blocks))
	}
	if saved.Timetable.Blocks[0].Source != "import" {
		t.Fatalf("导入块应排在保留段之前，实际首块 %+v", saved.Timetable.Blocks[0])
	}
	if saved.Timetable.Blocks[1].ID != "resv-1" {
		t.Fatalf("保留段应保留在最后，实际 %+v", saved.Timetable.Blocks[1])
	}
}
