package timetable

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strings"

	"github.com/xuri/excelize/v2"
)

// TemplateFile 是课表导入模板的内容与元信息。
type TemplateFile struct {
	Filename    string
	ContentType string
	Data        []byte
}

// templateHeader 是模板表头：就是导入器认的列名，用户照着填即可。
var templateHeader = []string{"名称", "星期", "开始", "结束", "起始周", "结束周", "颜色"}

// templateExamples 是两行示例（第二行演示「周二」这种中文写法与留空周次）。
var templateExamples = [][]string{
	{"高等数学", "1;3;5", "08:00", "09:40", "1", "16", "#4f7cff"},
	{"大学英语", "周二", "14:00", "15:40", "", "", ""},
}

// Template 生成导入模板。
//
// format 支持 ""（默认 csv）/"csv" 与 "xlsx"：
//   - csv 带 UTF-8 BOM，Excel 直接双击打开中文不乱码；
//   - xlsx 用 excelize 生成真正的工作簿（含表头与示例行，列宽已调）。
//
// 两者表头完全一致，解析器都能原样读回来（模板自身就是合法输入）。
func Template(format string) (TemplateFile, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "csv":
		return csvTemplate()
	case "xlsx":
		return xlsxTemplate()
	}
	return TemplateFile{}, fmt.Errorf("不支持的模板格式：%q（只支持 csv / xlsx）", format)
}

// csvTemplate 生成带 BOM 的 CSV 模板。
func csvTemplate() (TemplateFile, error) {
	var buf bytes.Buffer
	buf.WriteString("\xEF\xBB\xBF") // UTF-8 BOM：Excel 才不会把中文读成乱码
	w := csv.NewWriter(&buf)
	if err := w.Write(templateHeader); err != nil {
		return TemplateFile{}, fmt.Errorf("生成 CSV 模板失败：%w", err)
	}
	for _, row := range templateExamples {
		if err := w.Write(row); err != nil {
			return TemplateFile{}, fmt.Errorf("生成 CSV 模板失败：%w", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return TemplateFile{}, fmt.Errorf("生成 CSV 模板失败：%w", err)
	}
	return TemplateFile{
		Filename:    "timetable-template.csv",
		ContentType: "text/csv; charset=utf-8",
		Data:        buf.Bytes(),
	}, nil
}

// xlsxTemplate 用 excelize 生成 XLSX 模板。
func xlsxTemplate() (TemplateFile, error) {
	f := excelize.NewFile()
	defer f.Close()

	sheet := f.GetSheetName(0)
	rows := append([][]string{templateHeader}, templateExamples...)
	for i, row := range rows {
		cell, err := excelize.CoordinatesToCellName(1, i+1)
		if err != nil {
			return TemplateFile{}, fmt.Errorf("生成 XLSX 模板失败：%w", err)
		}
		if err := f.SetSheetRow(sheet, cell, &row); err != nil {
			return TemplateFile{}, fmt.Errorf("生成 XLSX 模板失败：%w", err)
		}
	}
	// 列宽调宽一点，打开就能看清表头
	if err := f.SetColWidth(sheet, "A", "G", 14); err != nil {
		return TemplateFile{}, fmt.Errorf("生成 XLSX 模板失败：%w", err)
	}

	buf, err := f.WriteToBuffer()
	if err != nil {
		return TemplateFile{}, fmt.Errorf("生成 XLSX 模板失败：%w", err)
	}
	return TemplateFile{
		Filename:    "timetable-template.xlsx",
		ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		Data:        buf.Bytes(),
	}, nil
}
