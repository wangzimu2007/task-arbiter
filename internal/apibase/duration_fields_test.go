package apibase

import (
	"testing"
	"time"
)

// TestRecordDurationOptionalFields：CARD-2 三列可写入/读回；老记录保持 nil。
func TestRecordDurationOptionalFields(t *testing.T) {
	s, _ := newDurationTestServer(t)
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.Local)
	exit := 4
	dur := 12.5
	path := `E:\tmp\r,1.json` // 含逗号，验证 CSV 转义
	fg := true
	fgProc := "game.exe"
	s.RecordDuration("带结果", "t-new", base, base.Add(time.Minute), 1, "failed",
		RunResultFields{ExitCode: &exit, DurationSec: &dur, RunStatusPath: path,
			ForegroundSeen: &fg, ForegroundProcess: fgProc})
	s.RecordDuration("老记录", "t-old", base.Add(-time.Hour), base.Add(-time.Hour+time.Minute), 1, "ok")

	items, total, err := s.ReadDurations(10)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("读取失败 total=%d len=%d err=%v", total, len(items), err)
	}
	got := items[0]
	if got.ExitCode == nil || *got.ExitCode != 4 || got.DurationSec == nil || *got.DurationSec != 12.5 {
		t.Fatalf("新字段解析不对：%+v", got)
	}
	if got.RunStatusPath == nil || *got.RunStatusPath != path {
		t.Fatalf("runStatusPath 解析不对：%v", got.RunStatusPath)
	}
	if got.ForegroundSeen == nil || *got.ForegroundSeen != true || got.ForegroundProcess == nil || *got.ForegroundProcess != fgProc {
		t.Fatalf("foreground 字段解析不对：%+v", got)
	}
	if items[1].ExitCode != nil || items[1].DurationSec != nil || items[1].RunStatusPath != nil ||
		items[1].ForegroundSeen != nil || items[1].ForegroundProcess != nil {
		t.Fatalf("老记录应为 null：%+v", items[1])
	}
}

// TestReadDurationsSameSecondNewestFirst：同一秒内后写的记录必须排前面（limit=1 不能取旧行）。
func TestReadDurationsSameSecondNewestFirst(t *testing.T) {
	s, _ := newDurationTestServer(t)
	at := time.Date(2026, 12, 3, 21, 31, 13, 0, time.Local)
	s.RecordDuration("旧行", "t-old", at, at, 1, "ok")
	s.RecordDuration("新行", "t-new", at, at, 1, "ok")
	items, _, err := s.ReadDurations(1)
	if err != nil || len(items) != 1 || items[0].Title != "新行" {
		t.Fatalf("同秒应取后写的新行：%+v err=%v", items, err)
	}
}
