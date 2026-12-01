package timetable

import (
	"errors"
	"fmt"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// field 是表头映射出的逻辑列。
type field int

const (
	fLabel field = iota
	fDays
	fStart
	fEnd
	fWeekFrom
	fWeekTo
	fWeeks
	fColor
)

// requiredFields 是必需列（顺序即报错文案顺序）。
var requiredFields = []struct {
	f    field
	name string
}{
	{fLabel, "名称"},
	{fDays, "星期"},
	{fStart, "开始"},
	{fEnd, "结束"},
}

// headerAliases 是列名别名表（键已归一化：去空格/下划线/连字符并小写）。
//
// 中英文都认，且把常见变体收进来：中文课表模板叫「课程/标题」的都有，
// 英文模板则有 name/title/label/summary 几种写法。
var headerAliases = map[string]field{
	// 名称
	"名称": fLabel, "标题": fLabel, "课程": fLabel, "课程名": fLabel, "课程名称": fLabel,
	"name": fLabel, "title": fLabel, "label": fLabel, "summary": fLabel, "course": fLabel,
	// 星期
	"星期": fDays, "周几": fDays, "星期几": fDays, "周": fDays,
	"days": fDays, "day": fDays, "weekday": fDays, "weekdays": fDays,
	// 开始
	"开始": fStart, "开始时间": fStart, "上课时间": fStart, "begin": fStart,
	"start": fStart, "starttime": fStart,
	// 结束
	"结束": fEnd, "结束时间": fEnd, "下课时间": fEnd,
	"end": fEnd, "endtime": fEnd,
	// 起始周 / 结束周
	"起始周": fWeekFrom, "开始周": fWeekFrom, "周次从": fWeekFrom,
	"weekfrom": fWeekFrom, "fromweek": fWeekFrom, "startweek": fWeekFrom,
	"结束周": fWeekTo, "周次到": fWeekTo,
	"weekto": fWeekTo, "toweek": fWeekTo, "endweek": fWeekTo,
	// 周次（合并列，如 "1-16" / "1,3,5" / "单周"）
	"周次": fWeeks, "周数": fWeeks, "weeks": fWeeks, "week": fWeeks,
	// 备注/颜色（同一列；只有 #rrggbb 会被当成颜色，其余按备注忽略）
	"备注": fColor, "颜色": fColor, "备注颜色": fColor,
	"note": fColor, "color": fColor, "remark": fColor,
}

// normHeaderKey 归一化表头/JSON 键：去空白与下划线/连字符，转小写。
func normHeaderKey(s string) string {
	s = strings.ToLower(cleanCell(s))
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '_', '-', '\u3000':
			return -1
		}
		return r
	}, s)
}

// headerIndex 把表头行映射成 field → 列下标；缺必需列时返回整份文件级错误。
func headerIndex(header []string) (map[field]int, error) {
	idx := make(map[field]int, len(headerAliases))
	for i, cell := range header {
		f, ok := headerAliases[normHeaderKey(cell)]
		if !ok {
			continue
		}
		if _, dup := idx[f]; !dup { // 同义列只认第一个
			idx[f] = i
		}
	}
	var missing []string
	for _, req := range requiredFields {
		if _, ok := idx[req.f]; !ok {
			missing = append(missing, req.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("表头缺少必需列：%s", strings.Join(missing, "、"))
	}
	return idx, nil
}

// isBlankRow 判断整行为空（容忍表格中间的空行与尾部多余空行）。
func isBlankRow(row []string) bool {
	for _, cell := range row {
		if cleanCell(cell) != "" {
			return false
		}
	}
	return true
}

// rowToBlock 把一行（表格行或 JSON 行）转成 core.Block。
//
// cell 是「按逻辑列取值」的回调：表格按列下标取，JSON 按别名取。
// 任何一种格式的逐行错误都在这里统一成同一条文案。
func rowToBlock(cell func(field) string) (core.Block, error) {
	label := cleanCell(cell(fLabel))
	if label == "" {
		return core.Block{}, errors.New("名称不能为空")
	}

	days, err := parseDays(cell(fDays))
	if err != nil {
		return core.Block{}, err
	}

	startMins, start, err := parseClockValue(cell(fStart), false)
	if err != nil {
		return core.Block{}, fmt.Errorf("开始时间不对：%w", err)
	}
	endMins, end, err := parseClockValue(cell(fEnd), true)
	if err != nil {
		return core.Block{}, fmt.Errorf("结束时间不对：%w", err)
	}
	if endMins <= startMins {
		return core.Block{}, fmt.Errorf("结束时间必须晚于开始时间（%s → %s）", start, end)
	}

	// 周次：单独的「周次」列优先；否则用起始周/结束周（都空 = 不限周次）。
	var weeks core.WeekSet
	if strings.TrimSpace(cleanCell(cell(fWeeks))) != "" {
		weeks, err = parseWeeksCell(cell(fWeeks))
	} else {
		weeks, err = parseWeeks(cell(fWeekFrom), cell(fWeekTo))
	}
	if err != nil {
		return core.Block{}, err
	}

	return core.Block{
		Days:   days,
		Start:  start,
		End:    end,
		Policy: core.PolicyFree,
		Weeks:  weeks,
		Label:  label,
		Source: "import",
		Color:  parseColor(cell(fColor)),
	}, nil
}

// parseTable 解析二维表格（CSV/TSV/XLSX 共用）：第一行非空行是表头。
//
// firstRowNo 是表格第 0 行的行号（通常 1），用于把错误行号对齐到用户在表格里看到的那一行。
func parseTable(rows [][]string, firstRowNo int) ([]core.Block, []RowError, error) {
	headerAt := -1
	for i, row := range rows {
		if !isBlankRow(row) {
			headerAt = i
			break
		}
	}
	if headerAt < 0 {
		return nil, nil, errors.New("表格里没有内容")
	}
	idx, err := headerIndex(rows[headerAt])
	if err != nil {
		return nil, nil, err
	}

	var c collector
	for i := headerAt + 1; i < len(rows); i++ {
		row := rows[i]
		if isBlankRow(row) {
			continue
		}
		rowNo := firstRowNo + i
		b, err := rowToBlock(func(f field) string {
			col, ok := idx[f]
			if !ok || col >= len(row) {
				return ""
			}
			return row[col]
		})
		if err != nil {
			c.fail(rowNo, err.Error())
			continue
		}
		c.add(rowNo, b)
	}
	blocks, errs := c.result()
	return blocks, errs, nil
}
