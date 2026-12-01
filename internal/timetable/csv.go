package timetable

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// parseDelimited 解析 CSV / TSV：两者只差分隔符，共用同一套表格逻辑。
//
// LazyQuotes 是故意开的：中文课表里经常出现没转义的引号（"高数"讲义），
// 严格模式会让整份文件直接解析失败，而用户只是想要个能导入的表。
func parseDelimited(data []byte, comma rune, firstRowNo int) ([]core.Block, []RowError, error) {
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF")) // UTF-8 BOM
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = comma
	r.FieldsPerRecord = -1 // 允许每行列数不同（坏行自己会报错）
	r.LazyQuotes = true
	r.TrimLeadingSpace = true

	rows, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("文本表格解析失败：%w", err)
	}
	if len(rows) == 0 {
		return nil, nil, errors.New("表格里没有内容")
	}
	return parseTable(rows, firstRowNo)
}

// detectCSVDelimiter 在逗号与分号之间挑一个：欧洲/部分中文导出会用分号。
//
// 只看表头行（第一个非空行）里两种符号的出现次数，避免数据里出现的逗号带偏。
func detectCSVDelimiter(data []byte) rune {
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	line := data
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		line = data[:i]
	}
	commas := bytes.Count(line, []byte(","))
	semis := bytes.Count(line, []byte(";"))
	if semis > commas {
		return ';'
	}
	return ','
}
