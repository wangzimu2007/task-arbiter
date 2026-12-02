package timetable

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// ---------- 构造器 ----------

// zeroReader 生成 n 个 0 字节而**不**占 n 字节内存：用于造「声明解压后很大、
// 实际压缩后很小」的 zip 炸弹（Deflate 对全 0 极高效）。
type zeroReader struct{ remaining int64 }

func (r *zeroReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := 0; i < n; i++ {
		p[i] = 0
	}
	r.remaining -= int64(n)
	return n, nil
}

// buildZipBomb 造一个「像 xlsx」的高压缩比 zip：只有一个 Deflate 条目，
// 解压后 uncompressed 字节、压缩后通常只有几十 KB。
func buildZipBomb(t *testing.T, uncompressed int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{
		Name:   "xl/worksheets/sheet1.xml",
		Method: zip.Deflate,
	})
	if err != nil {
		t.Fatalf("创建 zip 条目失败：%v", err)
	}
	if _, err := io.CopyN(w, &zeroReader{remaining: uncompressed}, uncompressed); err != nil {
		t.Fatalf("写入 zip 条目失败：%v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip 失败：%v", err)
	}
	return buf.Bytes()
}

// buildXLSX 用 excelize 生成一份真工作簿（行内容来自参数）。
func buildXLSX(t *testing.T, rows [][]string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	sw, err := f.NewStreamWriter("Sheet1")
	if err != nil {
		t.Fatalf("创建流式写入器失败：%v", err)
	}
	for i, row := range rows {
		cell, cerr := excelize.CoordinatesToCellName(1, i+1)
		if cerr != nil {
			t.Fatalf("算单元格坐标失败：%v", cerr)
		}
		values := make([]any, len(row))
		for j := range row {
			values[j] = row[j]
		}
		if serr := sw.SetRow(cell, values); serr != nil {
			t.Fatalf("写第 %d 行失败：%v", i+1, serr)
		}
	}
	if err := sw.Flush(); err != nil {
		t.Fatalf("flush 失败：%v", err)
	}
	out, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("导出 xlsx 失败：%v", err)
	}
	return out.Bytes()
}

// ---------- 防护判定 ----------

// TestCheckXLSXZipSafetyAllowsRealXLSX：正常小工作簿必须放行（不能把正常文件误杀）。
func TestCheckXLSXZipSafetyAllowsRealXLSX(t *testing.T) {
	data := buildXLSX(t, [][]string{
		{"名称", "星期", "开始", "结束"},
		{"高数", "1", "08:00", "09:40"},
	})
	if err := checkXLSXZipSafety(data); err != nil {
		t.Fatalf("正常 xlsx 被拒：%v", err)
	}
}

// TestCheckXLSXZipSafetyRejectsCompressionBomb：解压后 4MB、压缩后只有几 KB 的文件
// 压缩比远超 100:1，必须在解压前被拒。
func TestCheckXLSXZipSafetyRejectsCompressionBomb(t *testing.T) {
	bomb := buildZipBomb(t, 4<<20)
	if len(bomb) >= 4<<20 {
		t.Fatalf("炸弹构造失败：压缩后 %d 字节，应为小文件", len(bomb))
	}
	err := checkXLSXZipSafety(bomb)
	if err == nil {
		t.Fatalf("4MB 全 0 的高压缩比 zip 应被拒（压缩后 %d 字节）", len(bomb))
	}
	if !errors.Is(err, errXLSXCompressionBomb) {
		t.Fatalf("应命中压缩比判定，实际：%v", err)
	}
}

// TestCheckXLSXZipSafetyRejectsOversize：解压后总量 >64MB 必须被拒，且**不解压**——
// 粗略用 TotalAlloc 断言这次检查没有吃掉几十 MB 内存。
func TestCheckXLSXZipSafetyRejectsOversize(t *testing.T) {
	bomb := buildZipBomb(t, 80<<20)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := checkXLSXZipSafety(bomb)
	runtime.ReadMemStats(&after)

	if err == nil {
		t.Fatalf("解压后 80MB 的 zip 应被拒")
	}
	if !errors.Is(err, errXLSXZipTooLarge) {
		t.Fatalf("应命中体积判定，实际：%v", err)
	}
	// 中央目录只有 1 个条目，检查本身几乎不分配内存；阈值给宽一点（8MB）防抖动。
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 8<<20 {
		t.Fatalf("体积检查不该解压：本次分配 %d 字节（上限 8MB）", alloc)
	}
}

// TestCheckXLSXZipSafetyNonZip：不是 zip 时返回 nil，让 excelize 保留原来的
// 「文件损坏/不是 Excel」错误语义（例如改名成 .xlsx 的 CSV）。
func TestCheckXLSXZipSafetyNonZip(t *testing.T) {
	if err := checkXLSXZipSafety([]byte("名称,星期,开始,结束\n高数,1,08:00,09:40\n")); err != nil {
		t.Fatalf("非 zip 不该在这一层拒绝：%v", err)
	}
}

// TestParseXLSXRejectsZipBomb：Parse 端到端也必须拒绝炸弹，且内存不涨。
func TestParseXLSXRejectsZipBomb(t *testing.T) {
	bomb := buildZipBomb(t, 80<<20)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _, err := Parse("课表.xlsx", bomb)
	runtime.ReadMemStats(&after)

	if err == nil {
		t.Fatalf("Parse 应拒绝 zip 炸弹")
	}
	if !errors.Is(err, errXLSXZipTooLarge) && !errors.Is(err, errXLSXCompressionBomb) {
		t.Fatalf("应命中 zip 防护，实际：%v", err)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 8<<20 {
		t.Fatalf("拒绝炸弹的过程不该解压：本次分配 %d 字节（上限 8MB）", alloc)
	}
}

// ---------- 行数上限 ----------

// TestParseXLSXRowLimit：第 5001 行触发上限（含表头计数），返回普通 error。
func TestParseXLSXRowLimit(t *testing.T) {
	rows := make([][]string, MaxXLSXRows+1)
	rows[0] = []string{"名称", "星期", "开始", "结束"}
	for i := 1; i < len(rows); i++ {
		rows[i] = []string{"课" + itoa(i), "1", "08:00", "09:40"}
	}
	_, _, err := Parse("课表.xlsx", buildXLSX(t, rows))
	if err == nil {
		t.Fatalf("超过 %d 行应拒绝", MaxXLSXRows)
	}
	if !strings.Contains(err.Error(), "超过 5000 行") {
		t.Fatalf("错误文案应说明行数上限：%v", err)
	}
}

// TestParseXLSXAtRowLimit：正好 5000 行（含表头）放行；块数仍受 MaxBlocks=1000 约束。
func TestParseXLSXAtRowLimit(t *testing.T) {
	rows := make([][]string, MaxXLSXRows)
	rows[0] = []string{"名称", "星期", "开始", "结束"}
	for i := 1; i < len(rows); i++ {
		rows[i] = []string{"课" + itoa(i), "1", "08:00", "09:40"}
	}
	blocks, errs, err := Parse("课表.xlsx", buildXLSX(t, rows))
	if err != nil {
		t.Fatalf("正好 %d 行不该被行数上限拒绝：%v", MaxXLSXRows, err)
	}
	if len(blocks) != MaxBlocks {
		t.Fatalf("块数应被 MaxBlocks 截到 %d，实际 %d", MaxBlocks, len(blocks))
	}
	// 超块的行以 RowError 形式出现（只报一次汇总）。
	if len(errs) == 0 || !strings.Contains(errs[0].Msg, "超过单文件上限") {
		t.Fatalf("应有「超过单文件上限」错误行：%v", errs)
	}
}

// TestParseXLSXNormalStillWorks：防护不应影响正常解析（回归）。
func TestParseXLSXNormalStillWorks(t *testing.T) {
	data := buildXLSX(t, [][]string{
		{"名称", "星期", "开始", "结束"},
		{"高等数学", "1;3", "08:00", "09:40"},
		{"大学英语", "2", "14:00", "15:40"},
	})
	blocks, errs, err := Parse("课表.xlsx", data)
	if err != nil {
		t.Fatalf("正常 xlsx 解析失败：%v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("不该有错误行：%v", errs)
	}
	if len(blocks) != 2 {
		t.Fatalf("应解析出 2 块，实际 %d", len(blocks))
	}
	if blocks[0].Label != "高等数学" || blocks[0].Days[0] != 1 || blocks[0].Start != "08:00" {
		t.Fatalf("首块解析不对：%+v", blocks[0])
	}
}

// itoa 是测试内的小整数转字符串（避免为一行引入 strconv 之外的噪音）。
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}
