package apibase

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// C1 消费者：AwayWindows 对一次性跨午夜 free 块按午夜拆成相邻两段（起始日 23:00–24:00、
// 次日 00:00–01:00），不再只在起始日出现、也不会在次日漏掉。
func TestAwayWindowsOneOffCrossMidnight(t *testing.T) {
	st := &core.State{
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree, Blocks: []core.Block{
			{ID: "once-night", Date: "2026-12-17", Start: "23:00", End: "01:00", Policy: core.PolicyFree},
		}},
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	out := AwayWindows(st, now)
	if len(out) != 2 {
		t.Fatalf("跨午夜一次性 free 应拆成 2 段 away：%d %+v", len(out), out)
	}
	want := [][2]string{
		{"2026-12-17T23:00", "2026-12-18T00:00"},
		{"2026-12-18T00:00", "2026-12-18T01:00"},
	}
	for i, w := range want {
		start, _ := out[i]["start"].(core.Time)
		end, _ := out[i]["end"].(core.Time)
		if start.Std().Format("2006-01-02T15:04") != w[0] || end.Std().Format("2006-01-02T15:04") != w[1] {
			t.Fatalf("第 %d 段应为 %s–%s，got %s–%s", i+1, w[0], w[1],
				start.Std().Format("2006-01-02T15:04"), end.Std().Format("2006-01-02T15:04"))
		}
	}
}
