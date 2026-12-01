package timetable

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// parseJSON 解析 JSON 课表。
//
// 支持两种顶层形态：
//
//	[{"名称":"高数","星期":"1,3","开始":"08:00","结束":"09:40"}, ...]
//	{"blocks":[...]}   （items 也认，方便直接贴 /api/state 里的片段）
//
// 字段名与表格同分别名表；值为类型不对（例如 days 写成对象）只坏那一行，
// 不影响其它行 —— 与其它格式的「坏行跳过」语义保持一致。
func parseJSON(data []byte) ([]core.Block, []RowError, error) {
	rows, err := jsonRows(data)
	if err != nil {
		return nil, nil, err
	}

	var c collector
	for i, raw := range rows {
		rowNo := i + 1
		cells, err := jsonRowCells(raw)
		if err != nil {
			c.fail(rowNo, err.Error())
			continue
		}
		b, err := rowToBlock(func(f field) string { return cells[f] })
		if err != nil {
			c.fail(rowNo, err.Error())
			continue
		}
		c.add(rowNo, b)
	}
	blocks, errs := c.result()
	return blocks, errs, nil
}

// jsonRows 取出对象数组，兼容 {"blocks": [...]} / {"items": [...]} 包装。
func jsonRows(data []byte) ([]map[string]json.RawMessage, error) {
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(data, &rows); err == nil {
		if len(rows) == 0 {
			return nil, errors.New("JSON 里没有课表数据")
		}
		return rows, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, fmt.Errorf("JSON 解析失败：%w", err)
	}
	for _, key := range []string{"blocks", "items", "timetable"} {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, fmt.Errorf("JSON 的 %q 不是数组：%w", key, err)
		}
		if len(rows) == 0 {
			return nil, errors.New("JSON 里没有课表数据")
		}
		return rows, nil
	}
	return nil, errors.New(`JSON 需要是对象数组，或带 "blocks" 字段的对象`)
}

// jsonRowCells 把一行 JSON 对象按别名表归一成 field → 字符串。
//
// 统一转字符串的好处：后面的校验与表格格式完全共用一套代码。
// 类型不匹配（对象/布尔/非法数组）在这里报成该行的错误。
func jsonRowCells(raw map[string]json.RawMessage) (map[field]string, error) {
	byField := make(map[field]json.RawMessage, len(raw))
	for key, val := range raw {
		f, ok := headerAliases[normHeaderKey(key)]
		if !ok {
			continue
		}
		if _, dup := byField[f]; !dup { // 同义键只认第一个
			byField[f] = val
		}
	}

	cells := make(map[field]string, len(byField))
	for f, val := range byField {
		s, err := jsonCellString(f, val)
		if err != nil {
			return nil, err
		}
		cells[f] = s
	}
	return cells, nil
}

// cellName 给报错文案用的列名。
func cellName(f field) string {
	switch f {
	case fLabel:
		return "名称"
	case fDays:
		return "星期"
	case fStart:
		return "开始时间"
	case fEnd:
		return "结束时间"
	case fWeekFrom:
		return "起始周"
	case fWeekTo:
		return "结束周"
	case fWeeks:
		return "周次"
	case fColor:
		return "备注/颜色"
	}
	return "字段"
}

// jsonCellString 把一个 JSON 值转成字符串；null 视为空。
func jsonCellString(f field, raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}

	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var num json.Number
	if err := json.Unmarshal(raw, &num); err == nil {
		return num.String(), nil
	}
	if f == fDays {
		// 星期允许数组：[1,3,5] / ["一","三"]
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil {
			parts := make([]string, 0, len(arr))
			for _, item := range arr {
				s, err := jsonScalar(item)
				if err != nil {
					return "", fmt.Errorf("%s 数组里有非法值：%v", cellName(f), err)
				}
				parts = append(parts, s)
			}
			return strings.Join(parts, ","), nil
		}
	}
	return "", fmt.Errorf("%s 的类型不对（%s）", cellName(f), trimmed)
}

// jsonScalar 只接受字符串或数字（星期数组元素用）。
func jsonScalar(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var num json.Number
	if err := json.Unmarshal(raw, &num); err == nil {
		return num.String(), nil
	}
	return "", fmt.Errorf("不是字符串或数字：%s", string(raw))
}
