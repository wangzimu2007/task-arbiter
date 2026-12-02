package boundary

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// T74 场景 C：时区变更（进程运行中改系统时区）。
//
// 平台事实（Go 标准库实现，不是本项目代码）：time.Local 由 sync.Once 调用
// initLocal() 初始化一次；Windows 上 initLocal 只读一次 GetTimeZoneInformation。
// 因此**进程运行中改系统时区不会被已运行的进程感知**——它继续按启动时缓存的
// 时区解释墙钟。要让新时区生效必须重启服务（启动日志会打印“本机时区”）。
//
// 本文件在独立测试二进制里操作 time.Local（不会影响其它包的并行测试），验证：
//   - 解析/窗口/签到日期都按「传入时间自身的 Location」计算；
//   - 同一瞬间用不同时区表示，窗口判定会变（说明时区错位会让窗口整体平移）；
//   - 已解析的时间值不随 time.Local 变化而改变（历史事实稳定）。

// withLocalZone 临时替换 time.Local，测试结束恢复。
func withLocalZone(t *testing.T, loc *time.Location) {
	t.Helper()
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

// 无时区时间戳按「解析那一刻的 time.Local」解释；已解析的值不被后续 Local 改变。
func TestNaiveTimestampParsedWithCurrentLocalZone(t *testing.T) {
	withLocalZone(t, time.FixedZone("UTC+9", 9*3600))
	var parsed core.Time
	if err := json.Unmarshal([]byte(`"2026-12-02T10:00:00"`), &parsed); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if _, off := parsed.Std().Zone(); off != 9*3600 {
		t.Fatalf("应按当前 Local(+9) 解析：offset=%d", off)
	}

	// 进程“换了时区”（模拟另一个时刻/另一进程）：已解析的值保持自己的 Location。
	time.Local = time.FixedZone("UTC+8", 8*3600)
	if _, off := parsed.Std().Zone(); off != 9*3600 {
		t.Fatalf("已解析的时间不应随 time.Local 改变：offset=%d", off)
	}
	if got := parsed.Format(); got != "2026-12-02T10:00:00" {
		t.Fatalf("历史时间格式化应稳定：%s", got)
	}

	// 新解析按新 Local。
	var parsed2 core.Time
	if err := json.Unmarshal([]byte(`"2026-12-02T10:00:00"`), &parsed2); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if _, off := parsed2.Std().Zone(); off != 8*3600 {
		t.Fatalf("新解析应按新 Local(+8)：offset=%d", off)
	}
}

// 同一瞬间用不同时区表示，09:00–11:00 窗口的结论不同：时区错位 = 窗口整体平移。
// 这正是“运行中改时区但进程不感知”时，用户看到的墙钟与调度判定不一致的根源。
func TestWindowSameInstantDifferentZone(t *testing.T) {
	zone8 := time.FixedZone("UTC+8", 8*3600)
	zone9 := time.FixedZone("UTC+9", 9*3600)
	instant := time.Date(2026, 12, 2, 10, 0, 0, 0, zone8) // 绝对时刻
	sameInstantIn9 := instant.In(zone9)                   // 同一时刻显示为 11:00

	w := core.Window{ID: "morning", Title: "早签到", Days: []int{3}, Start: "09:00", End: "11:00", Enabled: true}
	st := &core.State{SigninWindows: []core.Window{w}}

	// 旧时区(+8)下 10:00 → 窗口内。
	if got := apibase.CurrentSignin(st, instant); got == nil {
		t.Fatal("+8 的 10:00 应在 09:00–11:00 窗口内")
	}
	// 若进程已切到 +9，同一绝对时刻显示 11:00 → 窗口已结束（判定整体平移 1 小时）。
	if got := apibase.CurrentSignin(st, sameInstantIn9); got != nil {
		t.Fatal("+9 的 11:00 不应在 09:00–11:00 窗口内（说明窗口随时区平移）")
	}
	if rem := apibase.SigninWindowRemainingMin(st, instant); rem != 60 {
		t.Fatalf("+8 10:00 应剩 60 分钟，got %d", rem)
	}
	if rem := apibase.SigninWindowRemainingMin(st, sameInstantIn9); rem != 0 {
		t.Fatalf("+9 11:00 应无生效窗口，got %d", rem)
	}

	// 课表块同理：同一瞬间在 +8 命中、在 +9 不命中。
	tt := &core.Timetable{Blocks: []core.Block{{ID: "b", Days: []int{3}, Start: "09:00", End: "11:00", Policy: core.PolicyBusy}}}
	if p, _ := tt.PolicyAt(instant); p != core.PolicyBusy {
		t.Fatalf("+8 10:00 应命中保留段：%v", p)
	}
	if p, _ := tt.PolicyAt(sameInstantIn9); p != core.PolicyFree {
		t.Fatalf("+9 11:00 不应命中保留段：%v", p)
	}
}

// 签到完成记录的日期键取自 now 的时区字段：同一瞬间换时区表示，日期可能跨天。
// 运行中改时区后（进程不感知）已写入的日期键不会变，重启后新请求会按新时区产生
// 新的日期键——可能被当成“还没签到/另一天”，所以文档要求改时区后重启并留意当天签到。
func TestSigninDateKeyFollowsZone(t *testing.T) {
	zone8 := time.FixedZone("UTC+8", 8*3600)
	zoneMinus8 := time.FixedZone("UTC-8", -8*3600)
	instant := time.Date(2026, 12, 2, 1, 0, 0, 0, zone8) // 12-02 01:00 +8

	st := &core.State{SigninWindows: []core.Window{
		{ID: "s1", Title: "签到", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "23:59", Enabled: true},
	}}
	entry := apibase.MarkSigninDone(st, "s1", true, instant)
	if entry == nil || entry.Date != "2026-12-02" {
		t.Fatalf("+8 的 01:00 应记 12-02：%+v", entry)
	}
	// 同一瞬间若按 -8 解释 = 12-01 09:00 → 日期键变成 12-01。
	if got := instant.In(zoneMinus8).Format("2006-01-02"); got != "2026-12-01" {
		t.Fatalf("同一瞬间在 -8 应是 12-01：%s", got)
	}
}

// settings.timezone 目前只用于 ICS 订阅提示，不参与时间表/签到计算（以本机时区为准）。
// 这里钉住现状：改 settings.timezone 不改变窗口判定。
func TestSettingsTimezoneDoesNotAffectScheduling(t *testing.T) {
	zone8 := time.FixedZone("UTC+8", 8*3600)
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, zone8)
	st := &core.State{
		Settings:      core.Settings{Timezone: "America/New_York"},
		SigninWindows: []core.Window{{ID: "s1", Title: "签到", Days: []int{3}, Start: "09:00", End: "11:00", Enabled: true}},
	}
	if apibase.CurrentSignin(st, at) == nil {
		t.Fatal("settings.timezone 不应影响签到窗口判定（目前只用于 ICS 提示）")
	}
	// 换成按 UTC 判定的时刻（同一瞬间在 UTC 是 02:00）→ 不在窗口内。
	if apibase.CurrentSignin(st, at.UTC()) != nil {
		t.Fatal("窗口按传入时间的时区字段判定，而不是 settings.timezone")
	}
}
