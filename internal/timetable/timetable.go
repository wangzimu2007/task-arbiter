// Package timetable 把多种格式的课表文件解析成 core.Block。
//
// 支持五种格式：CSV / TSV / JSON / ICS（iCalendar）/ XLSX（Excel 工作表）。
// 格式先按扩展名判断，扩展名不认识时按内容嗅探（{ → JSON、BEGIN:VCALENDAR → ICS、
// 含 Tab → TSV、否则 CSV）。
//
// 设计原则：**坏行跳过、不中断整个文件**。每行的问题收集成 RowError，合法行照常返回；
// 只有「格式识别不了 / 缺必需列 / 文件损坏」这类整份不可用的情况才返回 err。
// 这是「尽量兼容」的导入入口，宁可多认几种写法，也不要把用户的半张表全判死。
package timetable

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// MaxBlocks 是单个文件最多导入的块数（防止误传大文件把课表撑坏）。
const MaxBlocks = 1000

// maxRowErrors 是单次返回的错误行上限：越过之后只留一条汇总，
// 避免几千行全坏时把响应体撑到几 MB。
const maxRowErrors = 200

// Format 是识别出的导入格式。
type Format string

// 支持的格式取值。
const (
	FormatCSV  Format = "csv"
	FormatTSV  Format = "tsv"
	FormatJSON Format = "json"
	FormatICS  Format = "ics"
	FormatXLSX Format = "xlsx"
)

// RowError 是一行的解析/校验错误（该行被跳过，其余行照常导入）。
type RowError struct {
	// Row 是 1-based 行号：表格格式（CSV/TSV/XLSX）是含表头在内的行号；
	// JSON 是数组下标 +1；ICS 是第几个 VEVENT（从 1 起）。
	Row int    `json:"row"`
	Msg string `json:"msg"`
}

// Parse 解析课表文件。
//
// 返回值：blocks 是解析成功的块（ID 留空，由调用方生成；Policy=free、Source=import）；
// errs 是逐行错误（跳过这些行）；err 非 nil 表示整份文件不可用（格式识别失败/缺必需列/损坏）。
func Parse(filename string, data []byte) (blocks []core.Block, errs []RowError, err error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, errors.New("文件是空的")
	}

	format := detectFormat(filename, data)
	switch format {
	case FormatCSV:
		return parseDelimited(data, detectCSVDelimiter(data), 1)
	case FormatTSV:
		return parseDelimited(data, '\t', 1)
	case FormatJSON:
		return parseJSON(data)
	case FormatICS:
		return parseICS(data)
	case FormatXLSX:
		return parseXLSX(data)
	default:
		return nil, nil, fmt.Errorf("无法识别的课表格式：%q", filename)
	}
}

// detectFormat 先看扩展名，再看内容。
//
// 扩展名可信时直接采信（.xlsx 这类二进制格式只能靠扩展名）；只有不认识扩展名
// 或没扩展名时才嗅探内容，避免把「扩展名写错但内容是 JSON」的文件判死。
func detectFormat(filename string, data []byte) Format {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filename))) {
	case ".csv":
		return FormatCSV
	case ".tsv", ".tab":
		return FormatTSV
	case ".json":
		return FormatJSON
	case ".ics", ".ical", ".ifb":
		return FormatICS
	case ".xlsx", ".xlsm":
		return FormatXLSX
	}
	return sniffFormat(data)
}

// sniffFormat 按内容猜格式：{ 或 [ → JSON、BEGIN:VCALENDAR → ICS、含 Tab → TSV、否则 CSV。
func sniffFormat(data []byte) Format {
	trimmed := bytes.TrimSpace(data)
	// 去掉 UTF-8 BOM 再判断首字符
	trimmed = bytes.TrimPrefix(trimmed, []byte("\xEF\xBB\xBF"))
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return FormatJSON
	}
	// ICS 的 VCALENDAR 头可能在任意行（前面允许有空行/BOM），大小写不敏感。
	if bytes.Contains(bytes.ToUpper(trimmed), []byte("BEGIN:VCALENDAR")) {
		return FormatICS
	}
	if bytes.Contains(trimmed, []byte("\t")) {
		return FormatTSV
	}
	return FormatCSV
}

// collector 收块与错误行，统一施加 MaxBlocks / maxRowErrors 上限。
type collector struct {
	blocks   []core.Block
	errs     []RowError
	overflow bool // 已经因超过 MaxBlocks 报过一次
	truncErr bool // 错误行超过 maxRowErrors，已追加汇总
}

// add 收一个合法块；超过 MaxBlocks 时只报一次错并忽略后续块。
func (c *collector) add(row int, b core.Block) {
	if len(c.blocks) >= MaxBlocks {
		if !c.overflow {
			c.overflow = true
			c.fail(row, fmt.Sprintf("超过单文件上限 %d 块，后续行未导入", MaxBlocks))
		}
		return
	}
	c.blocks = append(c.blocks, b)
}

// fail 收一个错误行（带条数上限）。
func (c *collector) fail(row int, msg string) {
	if len(c.errs) >= maxRowErrors {
		if !c.truncErr {
			c.truncErr = true
			c.errs = append(c.errs, RowError{Row: row, Msg: "错误行过多，其余错误已省略"})
		}
		return
	}
	c.errs = append(c.errs, RowError{Row: row, Msg: msg})
}

// result 返回解析结果（保证空切片是 [] 而不是 nil，便于 HTTP 层直接编码）。
func (c *collector) result() ([]core.Block, []RowError) {
	if len(c.blocks) == 0 {
		c.blocks = []core.Block{}
	}
	if len(c.errs) == 0 {
		c.errs = []RowError{}
	}
	return c.blocks, c.errs
}
