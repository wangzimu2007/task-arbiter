package core

import (
	"testing"
	"time"
)

// 跨零点块的 SpanOn：结束时间应落在次日。
func TestSpanOnCrossMidnight(t *testing.T) {
	b := Block{Days: []int{1}, Start: "23:00", End: "01:00", Policy: PolicyBusy}
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	start, end, ok := b.SpanOn(day)
	if !ok {
		t.Fatal("SpanOn 应成功")
	}
	if start.Hour() != 23 || start.Day() != 30 {
		t.Fatalf("开始应为当天 23:00：%s", start)
	}
	if end.Hour() != 1 || end.Day() != 1 {
		t.Fatalf("结束应落在次日 01:00：%s", end)
	}
}

// 未知 kind 应回退到 default 预算，而不是 0/0。
func TestAdmitUnknownKindFallsBack(t *testing.T) {
	cfg := DefaultAdmitConfig()
	st := &State{Resources: map[string]Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 1}}}
	task := &Task{ID: "t", Kind: "从未见过的类型", Resources: map[string]int{"gpu": 1}}
	probe := ProbeResult{VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 5, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamOK: true, CPUOK: true}
	if ok, why := Admit(st, task, probe, cfg); !ok {
		t.Fatalf("未知 kind 应回退 default 并放行：%s", why)
	}
	// default 预算是 0GB —— 与 v1 一致："0 表示不按显存门禁"，
	// 所以即使显存只剩 0.5GB，声明 gpu 的未知类型任务仍会放行。
	probe.VramTotalGB = 5
	probe.VramUsedGB = 4.5
	if ok, why := Admit(st, task, probe, cfg); !ok {
		t.Fatalf("0GB 预算表示不做显存门禁，应放行：%s", why)
	}
	// 显式声明 vramGB 后就该被门禁挡住
	need := 8.0
	task.VramGB = &need
	if ok, _ := Admit(st, task, probe, cfg); ok {
		t.Fatal("显式要 8GB 而真可用 0.5GB 时应拒绝")
	}
}

// 只占 network 的任务不该被 GPU/内存探针拖住（它根本不用那些资源）。
func TestAdmitNetworkOnlyIgnoresDegradedProbes(t *testing.T) {
	cfg := DefaultAdmitConfig()
	st := &State{Resources: map[string]Resource{"network": {Capacity: 1}}}
	task := &Task{ID: "t", Kind: "network", Resources: map[string]int{"network": 1}}
	probe := ProbeResult{VramOK: false, RamOK: false, CPUOK: false} // 全降级
	if ok, why := Admit(st, task, probe, cfg); !ok {
		t.Fatalf("纯网络任务不该被 GPU/内存降级挡住：%s", why)
	}
}

// WeekSet 与 TermStart 组合：没有学期基准时，"每周"仍匹配。
func TestWeekSetWithoutTermStart(t *testing.T) {
	tt := &Timetable{Blocks: []Block{{ID: "b", Days: []int{1}, Start: "08:00", End: "09:00",
		Policy: PolicyFree, Weeks: WeekSpec("")}}}
	at := time.Date(2026, 11, 30, 8, 30, 0, 0, time.Local) // 周一
	if p, b := tt.PolicyAt(at); p != PolicyFree || b == nil {
		t.Fatalf("无学期基准时 Weekly 块应生效：%v %v", p, b)
	}
	// 指定了周次但没有基准 → 不生效
	tt2 := &Timetable{Blocks: []Block{{ID: "b", Days: []int{1}, Start: "08:00", End: "09:00",
		Policy: PolicyFree, Weeks: WeekSpec("1-16")}}}
	if _, b := tt2.PolicyAt(at); b != nil {
		t.Fatalf("没有学期基准时限定周次的块不该生效：%v", b)
	}
}
