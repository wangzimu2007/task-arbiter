package store

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// C2：v1 导入的保留段带 date（可同时带 days）→ Reserved 保留 Date，timetable 忙判定
// 按日期优先（不得在下周同一星期重复）；仅 date 无 days 的保留段也不得丢失。
func TestImportReservedDateConsistency(t *testing.T) {
	raw := []byte(`{
  "schemaVersion": 1,
  "settings": {"termStart": "2026-08-24"},
  "reserved": [
    {"id": "r-date", "title": "一次性保留", "date": "2026-12-17", "days": [4], "start": "09:00", "end": "10:00", "enabled": true},
    {"id": "r-date-only", "title": "仅日期保留", "date": "2026-12-17", "start": "14:00", "end": "15:00", "enabled": true},
    {"id": "r-weekly", "title": "循环保留", "days": [4], "start": "11:00", "end": "12:00", "enabled": true}
  ]
}`)
	st, err := StateFromLegacy(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Reserved) != 3 || st.Reserved[0].Date != "2026-12-17" || st.Reserved[1].Date != "2026-12-17" || st.Reserved[2].Date != "" {
		t.Fatalf("Reserved 应保留 date（循环段为空）：%+v", st.Reserved)
	}
	at := func(m time.Month, d, hh, mm int) time.Time { return time.Date(2026, m, d, hh, mm, 0, 0, time.Local) }
	// 时间表（PolicyAt）日期优先：12-17 当日命中；12-24 下周四仅循环段生效。
	for _, c := range []struct {
		name string
		t    time.Time
		want core.Policy
	}{
		{"当日 09:30 Date+Days 命中 busy", at(12, 17, 9, 30), core.PolicyBusy},
		{"当日 14:30 仅 Date 命中 busy", at(12, 17, 14, 30), core.PolicyBusy},
		{"当日 11:30 循环命中 busy", at(12, 17, 11, 30), core.PolicyBusy},
		{"下周 09:30 不命中一次性 Date+Days", at(12, 24, 9, 30), core.PolicyFree},
		{"下周 14:30 不命中仅 Date", at(12, 24, 14, 30), core.PolicyFree},
		{"下周 11:30 循环仍命中", at(12, 24, 11, 30), core.PolicyBusy},
	} {
		if p, _ := st.Timetable.PolicyAt(c.t); p != c.want {
			t.Errorf("%s：PolicyAt=%v，want %v", c.name, p, c.want)
		}
	}
	// 往返：BlocksToLegacy 的 reserved 带 date；循环段不带 date。
	_, resv := core.BlocksToLegacy(st.Timetable)
	byID := map[string]core.Window{}
	for _, w := range resv {
		byID[w.ID] = w
	}
	if byID["r-date"].Date != "2026-12-17" || byID["r-date-only"].Date != "2026-12-17" || byID["r-weekly"].Date != "" {
		t.Fatalf("BlocksToLegacy 应保留一次性 busy 的 date、循环段为空：%+v", resv)
	}
}
