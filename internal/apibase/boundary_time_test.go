package apibase

// T74 场景 E：长时间运行后的时间计算（睡眠/跳变对实测耗时、审计时间戳、留存裁剪的影响）。
//
// 结论先写在这里，便于 review：
//   - 实测耗时 = 释放时墙钟 − 开始时墙钟。睡眠期间墙钟照走，所以“实际耗时”包含睡眠
//     时间（用户感知也是这样）；生产释放路径已把负数钳成 0（墙钟回拨时不会写负值）。
//   - 审计时间戳 = s.CurTime().Format(...)，与进程注入时钟一致；墙钟跳变后**历史
//     时间戳不改写**（它们记录的是“当时墙上显示的时刻”）。
//   - 留存裁剪按墙钟：大幅向前跳变会让“旧记录”一次性超期被裁掉（墙钟语义，审计里
//     有 clock_jump 可追溯）；向后跳变则不裁剪。

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// newDurationServer 建一个只带实测耗时日志的 Server（文件放临时目录）。
func newDurationServer(t *testing.T) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "durations.csv")
	s := &Server{DurationLog: path}
	return s, path
}

// 睡眠 2h 后释放任务：实测耗时包含睡眠（120 分钟），能正常写入/读回/统计。
func TestDurationIncludesSleepAsWallClock(t *testing.T) {
	s, _ := newDurationServer(t)
	started := time.Date(2026, 12, 2, 22, 0, 0, 0, time.Local)
	ended := started.Add(2 * time.Hour) // 中间机器睡了 2h
	s.RecordDuration("长任务", "t1", started, ended, ended.Sub(started).Minutes(), "done")

	recs, total, err := s.ReadDurations(10)
	if err != nil || total != 1 || len(recs) != 1 {
		t.Fatalf("应读回 1 条实测耗时：total=%d recs=%d err=%v", total, len(recs), err)
	}
	if recs[0].ActualMin != 120 {
		t.Fatalf("睡眠时间按墙钟计入实测耗时：got %v want 120", recs[0].ActualMin)
	}
	if recs[0].StartedAt != "2026-12-02 22:00:00" || recs[0].EndedAt != "2026-12-03 00:00:00" {
		t.Fatalf("起止时间戳不对：%+v", recs[0])
	}
}

// 墙钟回拨后释放：生产代码把负数钳成 0，CSV 里不会出现负 actualMin（坏行会被跳过）；
// 这里同时验证读取侧对负值/坏行的防御。
func TestDurationNegativeAfterBackwardJumpClampedAndParserRejects(t *testing.T) {
	s, path := newDurationServer(t)
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	ended := started.Add(-30 * time.Minute) // 墙钟回拨导致的“负耗时”
	actual := ended.Sub(started).Minutes()
	if actual >= 0 {
		t.Fatalf("夹具应构造负耗时：%v", actual)
	}
	// 生产释放路径：actualMin<0 → 0（见 internal/api/tasks/mutate.go）。
	if actual < 0 {
		actual = 0
	}
	s.RecordDuration("回拨任务", "t2", started, ended, actual, "done")
	recs, total, err := s.ReadDurations(10)
	if err != nil || total != 1 || recs[0].ActualMin != 0 {
		t.Fatalf("负数应被钳成 0：total=%d recs=%+v err=%v", total, recs, err)
	}

	// 读取侧兜底：历史/手工写入的负 actualMin 行被当作坏行跳过，不会污染聚合。
	raw := "at,title,taskId,startedAt,endedAt,actualMin,result\n" +
		"2026-12-02 10:00:00,\"负值\",t3,2026-12-02 10:00:00,2026-12-02 09:30:00,-30.00,done\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("写测试 CSV 失败：%v", err)
	}
	recs, total, err = s.ReadDurations(10)
	if err != nil || total != 0 || len(recs) != 0 {
		t.Fatalf("负 actualMin 行应被跳过：total=%d recs=%+v err=%v", total, recs, err)
	}
}

// 留存裁剪按墙钟：向后跳变不裁剪；正常 30 天留存保留近期记录。
func TestPruneDurationsBackwardJumpKeepsHistory(t *testing.T) {
	s, _ := newDurationServer(t)
	for i := 0; i < 3; i++ {
		at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local).Add(time.Duration(i) * time.Minute)
		s.RecordDuration(fmt.Sprintf("任务%d", i), fmt.Sprintf("t%d", i), at, at.Add(time.Minute), 1, "done")
	}
	// 墙钟回拨 30 天：cutoff 更早 → 一条都不该删。
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local).AddDate(0, 0, -30)
	deleted, err := s.PruneDurations(30, now)
	if err != nil || deleted != 0 {
		t.Fatalf("回拨后不应裁剪：deleted=%d err=%v", deleted, err)
	}
	// 正常 30 天留存：记录在窗口内，不删。
	deleted, err = s.PruneDurations(30, time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local))
	if err != nil || deleted != 0 {
		t.Fatalf("30 天内不应裁剪：deleted=%d err=%v", deleted, err)
	}
	// 向前跳 400 天：按墙钟全部超期（墙钟语义；NTP 不会跳这个量级，快照恢复才可能）。
	deleted, err = s.PruneDurations(30, time.Date(2028, 1, 1, 0, 0, 0, 0, time.Local))
	if err != nil || deleted != 3 {
		t.Fatalf("大幅向前跳变后应按墙钟裁剪：deleted=%d err=%v", deleted, err)
	}
}

// 审计事件时间戳来自注入时钟；历史事件不因后续时钟变化被改写。
func TestAuditEventTimestampUsesInjectedClock(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arb.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })

	fixed := time.Date(2026, 12, 2, 10, 30, 0, 0, time.Local)
	s := &Server{Store: db, Now: func() time.Time { return fixed }}
	s.insertBackupEvent("backup_auto_created", map[string]any{"name": "arbiter-x.db"})

	events, err := db.RecentEvents(5)
	if err != nil || len(events) != 1 {
		t.Fatalf("应写一条审计：len=%d err=%v", len(events), err)
	}
	if events[0].At != "2026-12-02T10:30:00" {
		t.Fatalf("审计时间应取注入时钟：%s", events[0].At)
	}

	// 时钟向前跳 2h 后再写一条：旧事件时间戳保持原值（历史事实不改写）。
	s.Now = func() time.Time { return fixed.Add(2 * time.Hour) }
	s.insertBackupEvent("backup_auto_created", map[string]any{"name": "arbiter-y.db"})
	events, _ = db.RecentEvents(5)
	if len(events) != 2 {
		t.Fatalf("应有两条审计：len=%d", len(events))
	}
	// RecentEvents 倒序：events[0] 是新的，events[1] 是旧的。
	if events[1].At != "2026-12-02T10:30:00" {
		t.Fatalf("历史审计时间戳不应被跳变改写：%s", events[1].At)
	}
	if events[0].At != "2026-12-02T12:30:00" {
		t.Fatalf("跳变后新事件应按新墙钟记录：%s", events[0].At)
	}
}

// 保留字段兜底：core.Time 序列化不含时区，跨进程读回后仍按 time.Local 解释。
func TestCoreTimeRoundTripIsNaiveLocal(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	ct := core.TimeOf(at)
	text := ct.Format()
	if text != "2026-12-02T10:00:00" {
		t.Fatalf("格式应为无时区本地时间：%s", text)
	}
	var back core.Time
	if err := back.UnmarshalJSON([]byte(`"` + text + `"`)); err != nil {
		t.Fatalf("回读失败：%v", err)
	}
	if !back.Std().Equal(at) {
		t.Fatalf("回读应还原同一墙钟：got %v want %v", back.Std(), at)
	}
}
