package core

import (
	"strings"
	"testing"
)

// T45：CPU 语义（槽位 vs 利用率）回归测试。
//
// 背景（2026-12-02 实测）：机器 24 逻辑核、总 CPU 12.6%，单核 core12 88% / core15 64%，
// 其余 0–17%；arbiter 账面 resources.cpu.capacity=2、usage.cpu=1、ledger.cpu.utilPct=13、
// policy.cpuGatePct=95。旧的 Allocate 文案把 usage.cpu=1 写成「已满 1/2」，又被读成
// 「CPU 1/1 满 / 一个核心占满」，误以为不能调度前台任务。
//
// 这里钉住三件事：
//  1. 槽位（名额）与利用率（探针）分开判定，文案不得出现「已满」；
//  2. 判定唯一口径：slotsFree<=0 → slots_exhausted；否则 utilPct>=gatePct → util_gate；
//  3. 单核峰值只做解释，不参与门限；前台判定只看 p.Foreground，与 cpu/network 租约无关。

func t45State(leases ...Lease) *State {
	return &State{
		Resources: map[string]Resource{
			"cpu": {Capacity: 2}, "network": {Capacity: 1},
			"foreground": {Capacity: 1}, "gpu": {Capacity: 1},
		},
		Leases: leases,
	}
}

func t45Probe(cpuPct int) ProbeResult {
	return ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 10, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: cpuPct, CPUOK: true, ForegroundOK: true,
	}
}

func t45CPULease(id string, n int) Lease {
	return Lease{ID: id, TaskID: "task-" + id, Resources: map[string]int{"cpu": n}}
}

func t45CPUTask() *Task {
	return &Task{ID: "t45", Title: "CPU 任务", Kind: "file", Resources: map[string]int{"cpu": 1}}
}

func TestAdmitCPUSlotsVsUtilization(t *testing.T) {
	cfg := DefaultAdmitConfig()
	cases := []struct {
		name       string
		leases     []Lease
		probe      ProbeResult
		wantOK     bool
		wantReason string
	}{
		{
			name:   "cap2/used1/util13 可调度（实测背景）",
			leases: []Lease{t45CPULease("l1", 1)},
			probe:  t45Probe(13),
			wantOK: true,
		},
		{
			name:       "cap2/used2 再要 cpu1 → 槽位不足",
			leases:     []Lease{t45CPULease("l1", 1), t45CPULease("l2", 1)},
			probe:      t45Probe(13),
			wantOK:     false,
			wantReason: "CPU 槽位不足：可用 0/2",
		},
		{
			name:       "util99 ≥ gate95 → 利用率门限",
			leases:     []Lease{t45CPULease("l1", 1)},
			probe:      t45Probe(99),
			wantOK:     false,
			wantReason: "CPU 利用率 99% ≥ 门限 95%",
		},
		{
			name:       "util95 边界也拒绝（>= 判定）",
			leases:     []Lease{t45CPULease("l1", 1)},
			probe:      t45Probe(95),
			wantOK:     false,
			wantReason: "利用率 95% ≥ 门限 95%",
		},
		{
			name:   "util94 在门限下放行",
			leases: []Lease{t45CPULease("l1", 1)},
			probe:  t45Probe(94),
			wantOK: true,
		},
		{
			name:   "单核峰值 88% 不影响总体门限",
			leases: []Lease{t45CPULease("l1", 1)},
			probe: func() ProbeResult {
				p := t45Probe(13)
				p.CPUPerCorePct = []int{88, 2, 0, 1}
				p.CPUMaxCorePct = 88
				return p
			}(),
			wantOK: true,
		},
		{
			name:   "单核低但总体超门限仍拒绝",
			leases: []Lease{t45CPULease("l1", 1)},
			probe: func() ProbeResult {
				p := t45Probe(99)
				p.CPUPerCorePct = []int{5, 3}
				p.CPUMaxCorePct = 5
				return p
			}(),
			wantOK:     false,
			wantReason: "CPU 利用率 99% ≥ 门限 95%",
		},
		{
			name:       "槽位耗尽优先于利用率判定",
			leases:     []Lease{t45CPULease("l1", 1), t45CPULease("l2", 1)},
			probe:      t45Probe(99),
			wantOK:     false,
			wantReason: "槽位不足：可用 0/2",
		},
		{
			name:   "CPU 探针不可用不触发利用率门限",
			leases: []Lease{t45CPULease("l1", 1)},
			probe: func() ProbeResult {
				p := t45Probe(99)
				p.CPUOK = false
				return p
			}(),
			wantOK: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ok, why := Admit(t45State(c.leases...), t45CPUTask(), c.probe, cfg)
			if ok != c.wantOK {
				t.Fatalf("ok=%v want %v（why=%q）", ok, c.wantOK, why)
			}
			if c.wantReason != "" && !strings.Contains(why, c.wantReason) {
				t.Fatalf("原因应含 %q，got %q", c.wantReason, why)
			}
			if c.wantOK && why != "" {
				t.Fatalf("放行时不应有原因：%q", why)
			}
			if strings.Contains(why, "已满") {
				t.Fatalf("文案不允许出现「已满」：%q", why)
			}
		})
	}
}

// TestAllocateSlotMessages 钉住所有资源的拒绝文案：统一「<资源> 槽位不足：可用 free/cap」。
// CPU/GPU/VRAM/RAM 用大写缩写，其余资源名原样（与 /api/state 的资源键一致）。
func TestAllocateSlotMessages(t *testing.T) {
	capacity := map[string]int{"cpu": 2, "gpu": 1, "network": 1, "foreground": 1, "disk": 5}
	full := []Lease{{ID: "full", Resources: map[string]int{
		"cpu": 2, "gpu": 1, "network": 1, "foreground": 1, "disk": 5,
	}}}
	cases := []struct{ res, want string }{
		{"cpu", "CPU 槽位不足：可用 0/2"},
		{"gpu", "GPU 槽位不足：可用 0/1"},
		{"network", "network 槽位不足：可用 0/1"},
		{"foreground", "foreground 槽位不足：可用 0/1"},
		{"disk", "disk 槽位不足：可用 0/5"},
	}
	for _, c := range cases {
		ok, why := Allocate(full, map[string]int{c.res: 1}, capacity)
		if ok || why != c.want {
			t.Errorf("%s：got ok=%v why=%q want %q", c.res, ok, why, c.want)
		}
		if strings.Contains(why, "已满") {
			t.Errorf("%s 文案不允许出现「已满」：%q", c.res, why)
		}
	}

	// 「可用」是真实余量（cap − 已用），不是简单的 0。
	ok, why := Allocate([]Lease{{ID: "p", Resources: map[string]int{"cpu": 1}}},
		map[string]int{"cpu": 2}, capacity)
	if ok || why != "CPU 槽位不足：可用 1/2" {
		t.Errorf("部分占用：got ok=%v why=%q，want「CPU 槽位不足：可用 1/2」", ok, why)
	}
	// 刚好放得下时不报错。
	if ok, why := Allocate([]Lease{{ID: "p", Resources: map[string]int{"cpu": 1}}},
		map[string]int{"cpu": 1}, capacity); !ok {
		t.Errorf("used1+need1=capacity，应放行：%q", why)
	}
}

func TestSlotsOf(t *testing.T) {
	cases := []struct {
		name     string
		leases   []Lease
		capacity map[string]int
		want     SlotInfo
	}{
		{"空租约", nil, map[string]int{"cpu": 2}, SlotInfo{Capacity: 2, Used: 0, Free: 2}},
		{"占一个", []Lease{t45CPULease("l", 1)}, map[string]int{"cpu": 2}, SlotInfo{Capacity: 2, Used: 1, Free: 1}},
		{"占满", []Lease{t45CPULease("l", 2)}, map[string]int{"cpu": 2}, SlotInfo{Capacity: 2, Used: 2, Free: 0}},
		{"超租 clamp 到 0", []Lease{t45CPULease("l", 3)}, map[string]int{"cpu": 2}, SlotInfo{Capacity: 2, Used: 3, Free: 0}},
		{"容量缺失按 0", nil, map[string]int{}, SlotInfo{Capacity: 0, Used: 0, Free: 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := SlotsOf(c.leases, c.capacity, "cpu"); got != c.want {
				t.Fatalf("got %+v want %+v", got, c.want)
			}
		})
	}

	st := t45State(t45CPULease("l", 1))
	if cap := CapacityOf(st); cap["cpu"] != 2 || cap["network"] != 1 {
		t.Fatalf("CapacityOf 不对：%v", cap)
	}
	if cap := CapacityOf(nil); len(cap) != 0 {
		t.Fatalf("nil state 应返回空表：%v", cap)
	}
}

// TestCPUVerdictOf 钉住 /api/state 的唯一判定口径（槽位优先、门限含等号）。
func TestCPUVerdictOf(t *testing.T) {
	cases := []struct {
		name string
		free int
		util int
		gate int
		want string
	}{
		{"槽位可用且利用率低", 1, 13, 95, CPUOKVerdict},
		{"槽位耗尽优先", 0, 99, 95, CPUSlotsExhausted},
		{"负槽位也算耗尽", -3, 10, 95, CPUSlotsExhausted},
		{"利用率恰好到门限", 2, 95, 95, CPUUtilGate},
		{"利用率超门限", 2, 99, 95, CPUUtilGate},
		{"利用率在门限下", 2, 94, 95, CPUOKVerdict},
	}
	for _, c := range cases {
		if got := CPUVerdictOf(c.free, c.util, c.gate); got != c.want {
			t.Errorf("%s：got %q want %q", c.name, got, c.want)
		}
	}
	// 单核数据不在口径里：同一个 verdict 不因单核峰值变化而改变。
	if got := CPUVerdictOf(1, 13, 95); got != CPUOKVerdict {
		t.Fatalf("单核峰值不应影响判定：%q", got)
	}
}

// TestAdmitForegroundIgnoresCPUNetworkLeases 钉住前台语义：
//   - 前台任务是否可跑只看「任务是否需要前台 + 探针是否检测到游戏进程」；
//   - cpu/network 租约存在只影响槽位/利用率，不影响前台批准或前台占用判定。
func TestAdmitForegroundIgnoresCPUNetworkLeases(t *testing.T) {
	cfg := DefaultAdmitConfig()
	st := t45State(
		Lease{ID: "l-cpu", TaskID: "bg1", Resources: map[string]int{"cpu": 1}},
		Lease{ID: "l-net", TaskID: "bg2", Resources: map[string]int{"network": 1}},
	)
	fgTask := &Task{ID: "fg", Title: "前台任务", Resources: map[string]int{"foreground": 1}, Manual: true}

	// 有 cpu/network 租约、前台探测为空 → 前台任务仍通过。
	if ok, why := Admit(st, fgTask, t45Probe(13), cfg); !ok {
		t.Fatalf("cpu/network 租约不应挡住前台任务：%q", why)
	}

	// 只有 p.Foreground 非空时才拒绝前台任务。
	busy := t45Probe(13)
	busy.Foreground = []string{"yuanshen.exe"}
	busy.ForegroundOK = true
	ok, why := Admit(st, fgTask, busy, cfg)
	if ok || !strings.Contains(why, "前台被占用") {
		t.Fatalf("检测到游戏进程应拒绝前台任务：ok=%v why=%q", ok, why)
	}

	// 反证：前台被游戏占用不影响「没声明 foreground」的普通 CPU 任务。
	// 它只看槽位与 CPU 利用率门限（此处 used1/util13，可调度）。
	if ok, why := Admit(st, t45CPUTask(), busy, cfg); !ok {
		t.Fatalf("后台任务不应因前台被占而拒绝：%q", why)
	}
}
