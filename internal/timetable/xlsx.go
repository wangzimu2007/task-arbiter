package timetable

import (
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// parseXLSX 解析 Excel 工作表：只取**第一个工作表**，按二维表格处理（首行是表头）。
//
// 用 excelize 读：它把 sharedStrings / inlineStr / 数字/格式化值都摊平成字符串，
// 时间单元格在有时间格式时直接给出 "11:00"，General 格式时给出 0.458333，
// 两种形态 parseClockValue 都认。
//
// T81 起在解析前先过两道防护（见 xlsxguard.go）：
//   - zip 中央目录检查：解压后总大小 >64MB 或压缩比 >100:1 → 拒绝（防 zip 炸弹）；
//   - 流式读行，最多 MaxXLSXRows 行（防超大表把服务卡住）。
//
// 两道防护的拒绝都返回普通 error，HTTP 层统一 400 invalid_param。
func parseXLSX(data []byte) ([]core.Block, []RowError, error) {
	if err := checkXLSXZipSafety(data); err != nil {
		return nil, nil, err
	}
	rows, err := readXLSXRows(data)
	if err != nil {
		return nil, nil, err
	}
	return parseTable(rows, 1)
}
