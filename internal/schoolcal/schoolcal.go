package schoolcal

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Calendar 是校历的最小同构扩展：保留 D-0 signin-calendar.json 的
// holidays/makeupWorkdays/dateOverrides，并新增 terms 学期边界。
type Calendar struct {
	Terms          []Term          `json:"terms,omitempty"`
	Holidays       []Holiday       `json:"holidays,omitempty"`
	MakeupWorkdays []MakeupWorkday `json:"makeupWorkdays,omitempty"`
	DateOverrides  []DateOverride  `json:"dateOverrides,omitempty"`
}

type Term struct {
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	Start         string `json:"start"`
	End           string `json:"end"`
	TeachingStart string `json:"teachingStart,omitempty"`
	TeachingEnd   string `json:"teachingEnd,omitempty"`
}

type Holiday struct {
	Name    string `json:"name,omitempty"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type MakeupWorkday struct {
	Date    string `json:"date"`
	Reason  string `json:"reason,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type DateOverride struct {
	Date    string `json:"date"`
	Expect  string `json:"expect,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// Info 是 GET /api/calendar 与 /api/state.calendar 的返回形状。
type Info struct {
	Date            string `json:"date"`
	Term            string `json:"term,omitempty"`
	WeekNo          *int   `json:"weekNo"`
	IsTeachingDay   bool   `json:"isTeachingDay"`
	IsWeekend       bool   `json:"isWeekend"`
	IsMakeupWorkday bool   `json:"isMakeupWorkday"`
	InBreak         bool   `json:"inBreak"`
	Reason          string `json:"reason,omitempty"`
	Configured      bool   `json:"configured"`
	HasTerms        bool   `json:"hasTerms,omitempty"`
}

// Parse 解析并做底线校验；只校验 JSON、日期、end>=start。
func Parse(raw []byte) (*Calendar, error) {
	if strings.TrimSpace(string(raw)) == "" {
		return nil, fmt.Errorf("校历为空")
	}
	var c Calendar
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("校历 JSON 解析失败：%w", err)
	}
	for _, t := range c.Terms {
		if err := checkRange(t.Start, t.End); err != nil {
			return nil, fmt.Errorf("term %q：%w", t.Name, err)
		}
		if t.TeachingStart != "" && t.TeachingEnd != "" {
			if err := checkRange(t.TeachingStart, t.TeachingEnd); err != nil {
				return nil, fmt.Errorf("term %q teaching：%w", t.Name, err)
			}
		}
	}
	for _, h := range c.Holidays {
		if err := checkRange(h.Start, h.End); err != nil {
			return nil, fmt.Errorf("holiday %q：%w", h.Name, err)
		}
	}
	for _, m := range c.MakeupWorkdays {
		if _, err := day(m.Date); err != nil {
			return nil, fmt.Errorf("makeupWorkday：%w", err)
		}
	}
	for _, o := range c.DateOverrides {
		if _, err := day(o.Date); err != nil {
			return nil, fmt.Errorf("dateOverride：%w", err)
		}
	}
	return &c, nil
}

func checkRange(start, end string) error {
	s, err := day(start)
	if err != nil {
		return fmt.Errorf("start 非法：%w", err)
	}
	e, err := day(end)
	if err != nil {
		return fmt.Errorf("end 非法：%w", err)
	}
	if e.Before(s) {
		return fmt.Errorf("end < start")
	}
	return nil
}

func day(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("日期为空")
	}
	return time.ParseInLocation("2006-01-02", s, time.Local)
}

func enabled(p *bool) bool { return p == nil || *p }

// At 计算某天的学期/周次/教学日。无 terms 或日期不在任何学期时，WeekNo=nil。
func (c *Calendar) At(date time.Time) Info {
	out := Info{Date: date.Format("2006-01-02"), Configured: true}
	if c == nil {
		out.Configured = false
		return out
	}
	out.HasTerms = len(c.Terms) > 0
	date = time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, date.Location())
	out.IsWeekend = date.Weekday() == time.Saturday || date.Weekday() == time.Sunday
	for i := range c.MakeupWorkdays {
		m := &c.MakeupWorkdays[i]
		if enabled(m.Enabled) && strings.TrimSpace(m.Date) == out.Date {
			out.IsMakeupWorkday = true
			break
		}
	}

	var term *Term
	for i := range c.Terms {
		s, err1 := day(c.Terms[i].Start)
		e, err2 := day(c.Terms[i].End)
		if err1 != nil || err2 != nil {
			continue
		}
		if !date.Before(s) && !date.After(e) {
			term = &c.Terms[i]
			break
		}
	}
	if term != nil {
		out.Term = term.Name
		if out.Term == "" {
			out.Term = term.ID
		}
	}

	// 单日覆盖优先：expect=skip 视为停课；expect=sign 视为教学日。
	for i := range c.DateOverrides {
		o := &c.DateOverrides[i]
		if !enabled(o.Enabled) || strings.TrimSpace(o.Date) != out.Date {
			continue
		}
		reason := o.Reason
		if reason == "" {
			reason = "单日覆盖"
		}
		switch strings.ToLower(strings.TrimSpace(o.Expect)) {
		case "skip", "closed", "off":
			out.InBreak = true
			out.Reason = "单日停课：" + reason
			return out
		case "sign", "open", "on":
			out.IsTeachingDay = true
			out.InBreak = false
			out.Reason = "单日教学：" + reason
			if term != nil {
				out.WeekNo = weekNo(*term, date)
			}
			return out
		}
	}

	for i := range c.Holidays {
		h := &c.Holidays[i]
		if !enabled(h.Enabled) {
			continue
		}
		s, err1 := day(h.Start)
		e, err2 := day(h.End)
		if err1 != nil || err2 != nil {
			continue
		}
		if !date.Before(s) && !date.After(e) {
			out.InBreak = true
			out.Reason = "假期：" + h.Name
			if h.Name == "" {
				out.Reason = "假期：" + h.Start + "~" + h.End
			}
			return out
		}
	}

	if term != nil {
		ts := term.TeachingStart
		if ts == "" {
			ts = term.Start
		}
		te := term.TeachingEnd
		if te == "" {
			te = term.End
		}
		s, err1 := day(ts)
		e, err2 := day(te)
		if err1 == nil && err2 == nil && !date.Before(s) && !date.After(e) {
			out.IsTeachingDay = true
			out.WeekNo = weekNo(*term, date)
			out.Reason = "教学日"
			return out
		}
		out.InBreak = true
		out.Reason = "学期内停课/假期"
		return out
	}

	out.InBreak = true
	out.Reason = "不在任何学期内"
	return out
}

func weekNo(t Term, date time.Time) *int {
	start, err := day(t.TeachingStart)
	if err != nil || t.TeachingStart == "" {
		start, err = day(t.Start)
	}
	if err != nil {
		return nil
	}
	// 对齐到第 1 周周一
	offset := int(start.Weekday()+6) % 7
	start = start.AddDate(0, 0, -offset)
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, date.Location())
	days := int(date.Sub(start).Hours() / 24)
	if days < 0 {
		return nil
	}
	n := days/7 + 1
	return &n
}
