package timetable

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/xuri/excelize/v2"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// parseXLSX 解析 Excel 工作表：只取**第一个工作表**，按二维表格处理（首行是表头）。
//
// 用 excelize 读：它把 sharedStrings / inlineStr / 数字/格式化值都摊平成字符串，
// 时间单元格在有时间格式时直接给出 "11:00"，General 格式时给出 0.458333，
// 两种形态 parseClockValue 都认。
func parseXLSX(data []byte) ([]core.Block, []RowError, error) {
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		return nil, nil, fmt.Errorf("XLSX 打开失败（文件损坏或不是 Excel 文件）：%w", err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, nil, errors.New("XLSX 里没有工作表")
	}
	rows, err := f.GetRows(sheets[0])
	if err != nil {
		return nil, nil, fmt.Errorf("读工作表 %q 失败：%w", sheets[0], err)
	}
	if len(rows) == 0 {
		return nil, nil, errors.New("XLSX 第一个工作表是空的")
	}
	return parseTable(rows, 1)
}
