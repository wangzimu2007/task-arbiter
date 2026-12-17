package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// errTestAffinity 模拟 SetProcessAffinityMask 失败（权限不足/进程已退出等）。
var errTestAffinity = errors.New("test: affinity denied")

// fakeTopoProbes 同时提供探针结果与 CPU 拓扑（T46 的 API 测试用）。
type fakeTopoProbes struct {
	probe core.ProbeResult
	topo  cpuplace.Topology
}

func (f fakeTopoProbes) Snapshot() core.ProbeResult { return f.probe }

func (f fakeTopoProbes) CPUTopology() cpuplace.Topology { return f.topo }

// testCPUTopology 构造 6 逻辑核 / 4 物理核的假拓扑：
//
//	逻辑核 0/1 → 物理核 0（P）
//	逻辑核 2/3 → 物理核 1（P）
//	逻辑核 4   → 物理核 2（E）
//	逻辑核 5   → 物理核 3（E）
//
// 有 SMT、有 P/E 差异，足以覆盖兄弟组、P/E 偏好、预留核连带兄弟。
func testCPUTopology(usable func(i int) bool) cpuplace.Topology {
	rels := []cpuplace.CoreRelation{
		{Index: 0, PhysID: 0, EfficiencyClass: 1},
		{Index: 1, PhysID: 0, EfficiencyClass: 1},
		{Index: 2, PhysID: 1, EfficiencyClass: 1},
		{Index: 3, PhysID: 1, EfficiencyClass: 1},
		{Index: 4, PhysID: 2, EfficiencyClass: 0},
		{Index: 5, PhysID: 3, EfficiencyClass: 0},
	}
	u := make([]bool, len(rels))
	for i, r := range rels {
		u[i] = usable == nil || usable(r.Index)
	}
	return cpuplace.Build(cpuplace.BuildInput{Relations: rels, Usable: u, Source: "test-probe"})
}

// cpuTestProbe 返回带每核 30s 平均的探针结果（6 核全部约 5%，空闲）。
func cpuTestProbe() core.ProbeResult {
	p := goodProbe()
	p.CPUPerCorePct = []int{5, 5, 5, 5, 5, 5}
	p.CPUPerCoreAvg30s = []int{5, 5, 5, 5, 5, 5}
	return p
}

// newCPUServer 用自定义探针（Snapshot + CPUTopology）建测试服务，返回 db 便于查审计。
func newCPUServer(t *testing.T, st *core.State, probe core.ProbeResult, topo cpuplace.Topology) (*Server, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			t.Fatalf("保存初始状态失败：%v", err)
		}
	}
	s := New(db, fakeTopoProbes{probe: probe, topo: topo})
	// 测试环境跳过桌面进程身份（cap 仍由各请求自带头；身份层另有专项测试）。
	s.AllowUnverifiedDesktop = true
	s.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	return s, db
}

// eventKinds 返回最近审计事件里某个 kind 的条数。
func eventCount(t *testing.T, db *store.DB, kind string) int {
	t.Helper()
	evs, err := db.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func asMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s 不是对象：%T %v", what, v, v)
	}
	return m
}

func asList(t *testing.T, v any, what string) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("%s 不是数组：%T %v", what, v, v)
	}
	return l
}

func intsOf(t *testing.T, v any, what string) []int {
	t.Helper()
	l := asList(t, v, what)
	out := make([]int, 0, len(l))
	for _, x := range l {
		f, ok := x.(float64)
		if !ok {
			t.Fatalf("%s 元素不是数字：%v", what, x)
		}
		out = append(out, int(f))
	}
	return out
}

// ---------- /api/state.cpuTopology ----------

func TestStateCPUTopologyFields(t *testing.T) {
	s, _ := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))
	code, body := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("state 失败：%d %v", code, body)
	}
	ct := asMap(t, body["cpuTopology"], "cpuTopology")
	if ct["logicalCores"] != float64(6) || ct["physicalCores"] != float64(4) {
		t.Fatalf("逻辑/物理核数不对：%v", ct)
	}
	if ct["hasSmt"] != true || ct["hasEfficiencyClasses"] != true {
		t.Fatalf("应检测到 SMT 与 P/E：%v", ct)
	}
	if ct["groupCount"] != float64(1) || ct["allowedMask"] != "0x3f" {
		t.Fatalf("处理器组/掩码不对：%v", ct)
	}
	if ct["strategy"] != cpuplace.StrategyBalancedStagger {
		t.Fatalf("默认策略应为 balanced-stagger：%v", ct["strategy"])
	}
	if ct["detectedBy"] != "test-probe" {
		t.Fatalf("探测来源应透传：%v", ct["detectedBy"])
	}
	if ct["affinityAuto"] != false {
		t.Fatalf("自动绑定默认必须关：%v", ct["affinityAuto"])
	}
	cores := asList(t, ct["cores"], "cores")
	if len(cores) != 6 {
		t.Fatalf("cores 应有 6 项：%d", len(cores))
	}
	core0 := asMap(t, cores[0], "core0")
	if core0["index"] != float64(0) || core0["physId"] != float64(0) || core0["class"] != "P" {
		t.Fatalf("核0 事实不对：%v", core0)
	}
	if got := intsOf(t, core0["siblings"], "core0.siblings"); len(got) != 1 || got[0] != 1 {
		t.Fatalf("核0 兄弟应为 [1]：%v", got)
	}
	if core0["usable"] != true || core0["reserved"] != false || core0["excludedReason"] != "" {
		t.Fatalf("核0 可用性/排除理由不对：%v", core0)
	}
	if core0["utilPctAvg30s"] != float64(5) {
		t.Fatalf("核0 的 30s 平均应为 5：%v", core0["utilPctAvg30s"])
	}
	core1 := asMap(t, cores[1], "core1")
	if got := intsOf(t, core1["siblings"], "core1.siblings"); len(got) != 1 || got[0] != 0 {
		t.Fatalf("核1 兄弟应为 [0]：%v", got)
	}
	core4 := asMap(t, cores[4], "core4")
	if core4["class"] != "E" {
		t.Fatalf("核4 应为 E：%v", core4["class"])
	}
	if got := intsOf(t, core4["siblings"], "core4.siblings"); len(got) != 0 {
		t.Fatalf("E 核不应有 SMT 兄弟：%v", got)
	}
	// 示例放置建议：默认策略、1 槽位、30 分钟（重后台）。
	pl := asMap(t, ct["placement"], "placement")
	if pl["strategy"] != cpuplace.StrategyBalancedStagger {
		t.Fatalf("placement 策略不对：%v", pl)
	}
	if len(intsOf(t, pl["suggestedCores"], "placement.suggestedCores")) == 0 {
		t.Fatalf("placement 应给示例建议：%v", pl)
	}
	if len(asList(t, pl["reasons"], "placement.reasons")) == 0 {
		t.Fatalf("placement 理由不能为空")
	}
}

func TestStateCPUTopologyReservedAndAffinity(t *testing.T) {
	st := freeState()
	st.Settings.CPUReservedCores = []int{0}                     // 默认物理核语义 → 连带兄弟 1
	topo := testCPUTopology(func(i int) bool { return i != 5 }) // 核 5 被进程亲和性排除
	s, _ := newCPUServer(t, st, cpuTestProbe(), topo)
	_, body := getDesktop(t, s, "/api/state")
	ct := asMap(t, body["cpuTopology"], "cpuTopology")
	if got := intsOf(t, ct["reservedCores"], "reservedCores"); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("预留核应按物理核展开为 [0 1]：%v", got)
	}
	cores := asList(t, ct["cores"], "cores")
	core0 := asMap(t, cores[0], "core0")
	if core0["reserved"] != true || core0["excludedReason"] != "reserved" {
		t.Fatalf("核0 应标 reserved：%v", core0)
	}
	core5 := asMap(t, cores[5], "core5")
	if core5["usable"] != false || core5["excludedReason"] != "affinity" {
		t.Fatalf("核5 应标亲和性排除：%v", core5)
	}
	// 预留核 / 亲和性排除核永不出现在示例建议里。
	pl := asMap(t, ct["placement"], "placement")
	for _, idx := range intsOf(t, pl["suggestedCores"], "placement.suggestedCores") {
		if idx == 0 || idx == 1 || idx == 5 {
			t.Fatalf("建议里不应出现预留/不可用核 %d：%v", idx, pl["suggestedCores"])
		}
	}
}

// ---------- POST /api/settings：预留核校验 ----------

func TestSettingsCPUReservedValidation(t *testing.T) {
	s, _ := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))

	// 合法：预留逻辑核 0（默认按物理核展开为 0/1），其余仍可用。
	code, body := post(t, s, "/api/settings", map[string]any{"cpuReservedCores": []int{0}})
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("合法预留应保存成功：%d %v", code, body)
	}
	if body["restartRequired"] != false {
		t.Fatalf("预留核改完立即生效，不需要重启：%v", body["restartRequired"])
	}
	settings := asMap(t, body["settings"], "settings")
	if got := intsOf(t, settings["cpuReservedCores"], "settings.cpuReservedCores"); len(got) != 1 || got[0] != 0 {
		t.Fatalf("设置回显应保留原始勾选 [0]：%v", got)
	}
	// state 里展开后的预留核是 [0 1]。
	_, state := getDesktop(t, s, "/api/state")
	ct := asMap(t, state["cpuTopology"], "cpuTopology")
	if got := intsOf(t, ct["reservedCores"], "reservedCores"); len(got) != 2 {
		t.Fatalf("state 应按物理核展开预留核：%v", got)
	}

	// 非法：编号不存在。
	code, body = post(t, s, "/api/settings", map[string]any{"cpuReservedCores": []int{99}})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("不存在核号应 400：%d %v", code, body)
	}
	if !strings.Contains(body["detail"].(string), "99") {
		t.Fatalf("错误详情应指出非法编号：%v", body["detail"])
	}
	// 非法：全部可用核都预留（6 个全占 → 一个都不剩）。
	code, body = post(t, s, "/api/settings", map[string]any{
		"cpuReservedCores": []int{0, 1, 2, 3, 4, 5}, "cpuReservedThreads": true,
	})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("预留全部可用核应 400：%d %v", code, body)
	}
	// 原设置不被失败请求破坏。
	_, state = getDesktop(t, s, "/api/state")
	if got := intsOf(t, asMap(t, state["cpuTopology"], "cpuTopology")["reservedCores"], "reservedCores"); len(got) != 2 {
		t.Fatalf("失败请求不应改坏已有预留核：%v", got)
	}

	// 高级语义：cpuReservedThreads=true 只预留单线程。
	code, body = post(t, s, "/api/settings", map[string]any{
		"cpuReservedCores": []int{0, 2}, "cpuReservedThreads": true,
	})
	if code != http.StatusOK {
		t.Fatalf("单线程预留应保存成功：%d %v", code, body)
	}
	_, state = getDesktop(t, s, "/api/state")
	ct = asMap(t, state["cpuTopology"], "cpuTopology")
	if got := intsOf(t, ct["reservedCores"], "reservedCores"); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("cpuReservedThreads=true 时只预留勾选的逻辑线程：%v", got)
	}
	if ct["reservedThreads"] != true {
		t.Fatalf("state 应回显 reservedThreads=true：%v", ct["reservedThreads"])
	}
}

func TestSettingsCPUStrategyAndAffinityAuto(t *testing.T) {
	s, _ := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))

	// 默认关 + 默认策略。
	_, state := getDesktop(t, s, "/api/state")
	settings := asMap(t, state["settings"], "settings")
	if settings["cpuAffinityAuto"] != nil {
		t.Fatalf("自动绑定默认应为关（字段省略）：%v", settings["cpuAffinityAuto"])
	}
	if settings["cpuPlacementStrategy"] != nil {
		t.Fatalf("策略默认应为空（= balanced-stagger）：%v", settings["cpuPlacementStrategy"])
	}

	// 未知策略 → 400。
	code, body := post(t, s, "/api/settings", map[string]any{"cpuPlacementStrategy": "bogus"})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("未知策略应 400：%d %v", code, body)
	}
	// 合法策略 + 自动绑定开。
	code, body = post(t, s, "/api/settings", map[string]any{
		"cpuPlacementStrategy": "prefer-p", "cpuAffinityAuto": true,
	})
	if code != http.StatusOK {
		t.Fatalf("保存失败：%d %v", code, body)
	}
	_, state = getDesktop(t, s, "/api/state")
	settings = asMap(t, state["settings"], "settings")
	if settings["cpuPlacementStrategy"] != "prefer-p" {
		t.Fatalf("策略未保存：%v", settings["cpuPlacementStrategy"])
	}
	if settings["cpuAffinityAuto"] != true {
		t.Fatalf("自动绑定未保存：%v", settings["cpuAffinityAuto"])
	}
	ct := asMap(t, state["cpuTopology"], "cpuTopology")
	if ct["strategy"] != "prefer-p" || ct["affinityAuto"] != true {
		t.Fatalf("state.cpuTopology 应反映新策略/开关：%v %v", ct["strategy"], ct["affinityAuto"])
	}
}

// ---------- GET /api/cpu/placement ----------

func TestPlacementEndpointQuery(t *testing.T) {
	s, _ := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))
	code, body := getDesktop(t, s, "/api/cpu/placement?slots=2&kind=video&durationMin=60")
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("placement 失败：%d %v", code, body)
	}
	if body["strategy"] != cpuplace.StrategyBalancedStagger {
		t.Fatalf("默认策略不对：%v", body["strategy"])
	}
	if body["taskClass"] != "heavy-background" {
		t.Fatalf("kind=video 应归类重后台：%v", body["taskClass"])
	}
	cores := intsOf(t, body["suggestedCores"], "suggestedCores")
	if len(cores) != 2 {
		t.Fatalf("2 槽位应给 2 个核：%v", cores)
	}
	if body["mask"] != cpuplace.MaskHex(cores) {
		t.Fatalf("mask 与建议核不一致：%v vs %v", body["mask"], cores)
	}
	if len(asList(t, body["reasons"], "reasons")) == 0 {
		t.Fatalf("理由不能为空")
	}
	// 无 taskId 时也要回显 slots（默认值 1）。
	_, body = getDesktop(t, s, "/api/cpu/placement")
	if body["slots"] != float64(1) || body["taskClass"] != "heavy-background" {
		t.Fatalf("默认 slots=1 / durationMin=30（重后台）：%v %v", body["slots"], body["taskClass"])
	}
}

func TestPlacementEndpointTaskID(t *testing.T) {
	st := freeState()
	st.Tasks = []core.Task{{
		ID: "task-cpu-1", Title: "渲染", Kind: "video", DurationMin: 60,
		Priority: "P2", Status: core.TaskApproved,
		Resources: map[string]int{"cpu": 2},
	}}
	s, _ := newCPUServer(t, st, cpuTestProbe(), testCPUTopology(nil))
	code, body := getDesktop(t, s, "/api/cpu/placement?taskId=task-cpu-1")
	if code != http.StatusOK {
		t.Fatalf("按 taskId 查建议失败：%d %v", code, body)
	}
	if body["taskId"] != "task-cpu-1" || body["slots"] != float64(2) {
		t.Fatalf("应回显 taskId 与任务槽位：%v %v", body["taskId"], body["slots"])
	}
	if len(intsOf(t, body["suggestedCores"], "suggestedCores")) != 2 {
		t.Fatalf("应按任务槽位给 2 个核：%v", body["suggestedCores"])
	}
	// 不存在的任务 → 404。
	code, body = getDesktop(t, s, "/api/cpu/placement?taskId=nope")
	if code != http.StatusNotFound || body["error"] != "task_not_found" {
		t.Fatalf("不存在任务应 404：%d %v", code, body)
	}
}

func TestPlacementEndpointErrors(t *testing.T) {
	s, _ := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))
	cases := []struct {
		path string
		why  string
	}{
		{"/api/cpu/placement?slots=0", "slots=0"},
		{"/api/cpu/placement?slots=257", "slots 超上限"},
		{"/api/cpu/placement?slots=abc", "slots 非数字"},
		{"/api/cpu/placement?durationMin=-1", "durationMin 负数"},
		{"/api/cpu/placement?durationMin=1441", "durationMin 超上限"},
		{"/api/cpu/placement?foreground=maybe", "前台布尔值非法"},
		{"/api/cpu/placement?manual=maybe", "manual 布尔值非法"},
	}
	for _, c := range cases {
		code, body := getDesktop(t, s, c.path)
		if code != http.StatusBadRequest || body["error"] != "invalid_param" {
			t.Fatalf("%s 应 400 invalid_param：%d %v", c.why, code, body)
		}
	}
	// 非 GET 方法 → 405。
	code, body := post(t, s, "/api/cpu/placement", map[string]any{})
	if code != http.StatusMethodNotAllowed || body["error"] != "method_not_allowed" {
		t.Fatalf("POST 应 405：%d %v", code, body)
	}
}

func TestPlacementEndpointExcludesReserved(t *testing.T) {
	st := freeState()
	st.Settings.CPUReservedCores = []int{0}
	s, _ := newCPUServer(t, st, cpuTestProbe(), testCPUTopology(nil))
	code, body := getDesktop(t, s, "/api/cpu/placement?slots=1")
	if code != http.StatusOK {
		t.Fatalf("placement 失败：%d %v", code, body)
	}
	reserved := intsOf(t, body["reservedCores"], "reservedCores")
	if len(reserved) != 2 {
		t.Fatalf("预留核应展开为 [0 1]：%v", reserved)
	}
	for _, idx := range intsOf(t, body["suggestedCores"], "suggestedCores") {
		if idx == 0 || idx == 1 {
			t.Fatalf("建议不应含预留核：%v", body["suggestedCores"])
		}
	}
}

// ---------- 自动绑定（注入 setter 断言，不碰真实进程） ----------

// acquireWithPID 建一个任务并 acquire（带 holder pid），返回响应。
func acquireWithPID(t *testing.T, s *Server, body map[string]any) (int, map[string]any) {
	t.Helper()
	code, created := post(t, s, "/api/tasks", body)
	if code != http.StatusOK {
		t.Fatalf("建任务失败：%d %v", code, created)
	}
	id := created["task"].(map[string]any)["id"].(string)
	return post(t, s, "/api/acquire", map[string]any{"id": id, "pid": 4242})
}

func TestAutoAffinityDefaultOff(t *testing.T) {
	s, db := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))
	calls := 0
	s.AffinitySetter = func(pid int, mask uint64) error {
		calls++
		return nil
	}
	code, body := acquireWithPID(t, s, map[string]any{
		"title": "后台任务", "resources": map[string]int{"cpu": 1}, "durationMin": 10,
	})
	if code != http.StatusOK {
		t.Fatalf("acquire 失败：%d %v", code, body)
	}
	if calls != 0 {
		t.Fatalf("cpuAffinityAuto=false 时不应调用亲和性设置器（调了 %d 次）", calls)
	}
	if _, ok := body["cpuAffinity"]; ok {
		t.Fatalf("默认关不应返回 cpuAffinity：%v", body)
	}
	// v1 契约：acquire 带 pid 时写进 lease.holderPid（T46 之前 v2 漏了这个字段）。
	lease := asMap(t, body["lease"], "lease")
	if lease["holderPid"] != float64(4242) {
		t.Fatalf("lease.holderPid 应为 4242：%v", lease["holderPid"])
	}
	if eventCount(t, db, "cpu_affinity_applied") != 0 {
		t.Fatalf("默认关不应写 cpu_affinity_applied 审计")
	}
}

func TestAutoAffinityApplied(t *testing.T) {
	st := freeState()
	st.Settings.CPUAffinityAuto = true
	s, db := newCPUServer(t, st, cpuTestProbe(), testCPUTopology(nil))
	type call struct {
		pid  int
		mask uint64
	}
	var got []call
	s.AffinitySetter = func(pid int, mask uint64) error {
		got = append(got, call{pid: pid, mask: mask})
		return nil
	}
	code, body := acquireWithPID(t, s, map[string]any{
		"title": "轻后台", "resources": map[string]int{"cpu": 1}, "durationMin": 10,
	})
	if code != http.StatusOK {
		t.Fatalf("acquire 失败：%d %v", code, body)
	}
	if len(got) != 1 || got[0].pid != 4242 {
		t.Fatalf("应只给 holderPID=4242 设置一次亲和性：%v", got)
	}
	// 轻后台 + util 全 5% → 优先 E 核：核 4（物理核 2），掩码 0x10。
	if got[0].mask != 1<<4 {
		t.Fatalf("轻后台应绑定空闲 E 核 4（mask=0x10），got 0x%x", got[0].mask)
	}
	// 只允许单处理器组范围内的位（6 个逻辑核 → 高 58 位必须为 0）。
	if got[0].mask&^uint64(0x3f) != 0 {
		t.Fatalf("mask 超出 6 个逻辑核范围：0x%x", got[0].mask)
	}
	aff := asMap(t, body["cpuAffinity"], "cpuAffinity")
	if aff["applied"] != true || aff["mask"] != "0x10" {
		t.Fatalf("响应应回显实际绑定：%v", aff)
	}
	cores := intsOf(t, aff["cores"], "cpuAffinity.cores")
	if len(cores) != 1 || cores[0] != 4 {
		t.Fatalf("实际绑定核应为 [4]：%v", cores)
	}
	// 租约记录实际核组（后续建议会避开）。
	lease := asMap(t, body["lease"], "lease")
	if lc := intsOf(t, lease["suggestedCores"], "lease.suggestedCores"); len(lc) != 1 || lc[0] != 4 {
		t.Fatalf("租约应记录 suggestedCores=[4]：%v", lease["suggestedCores"])
	}
	// 落库 + 审计。
	_, state := getDesktop(t, s, "/api/state")
	leases := asList(t, state["leases"], "leases")
	persisted := asMap(t, leases[0], "lease")
	if lc := intsOf(t, persisted["suggestedCores"], "persisted.suggestedCores"); len(lc) != 1 || lc[0] != 4 {
		t.Fatalf("落库的租约应保留 suggestedCores：%v", persisted["suggestedCores"])
	}
	if eventCount(t, db, "cpu_affinity_applied") != 1 {
		t.Fatalf("应写一条 cpu_affinity_applied 审计")
	}
	evs, _ := db.RecentEvents(10)
	var detail string
	for _, e := range evs {
		if e.Kind == "cpu_affinity_applied" {
			detail = e.Detail
		}
	}
	for _, want := range []string{`"taskId"`, `"cores"`, `"mask"`} {
		if !strings.Contains(detail, want) {
			t.Fatalf("审计 detail 应含 %s：%s", want, detail)
		}
	}
	if strings.Contains(strings.ToLower(detail), "token") || strings.Contains(strings.ToLower(detail), "wechat") {
		t.Fatalf("审计 detail 不应含敏感信息：%s", detail)
	}
}

func TestAutoAffinitySkipsUnsafeTargets(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*core.State)
		body   map[string]any
	}{
		{
			name: "没有 holderPID",
			body: map[string]any{"title": "后台", "resources": map[string]int{"cpu": 1}, "durationMin": 10},
		},
		{
			name: "前台任务",
			body: map[string]any{"title": "前台", "resources": map[string]int{"cpu": 1, "foreground": 1}, "manual": true},
		},
		{
			name: "命中保护名单",
			mutate: func(st *core.State) {
				st.Protected = []core.Protected{{ID: "p1", Name: "ToDesk", Match: "todesk", Enabled: true}}
			},
			body: map[string]any{"title": "启动 ToDesk 检查", "resources": map[string]int{"cpu": 1}, "durationMin": 10},
		},
		{
			name: "策略 off",
			mutate: func(st *core.State) {
				st.Settings.CPUPlacementStrategy = cpuplace.StrategyOff
			},
			body: map[string]any{"title": "后台", "resources": map[string]int{"cpu": 1}, "durationMin": 10},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := freeState()
			st.Settings.CPUAffinityAuto = true
			if c.mutate != nil {
				c.mutate(st)
			}
			s, db := newCPUServer(t, st, cpuTestProbe(), testCPUTopology(nil))
			r3fixAway(s)
			calls := 0
			s.AffinitySetter = func(pid int, mask uint64) error {
				calls++
				return nil
			}
			code, body := post(t, s, "/api/tasks", c.body)
			if code != http.StatusOK {
				t.Fatalf("建任务失败：%d %v", code, body)
			}
			id := body["task"].(map[string]any)["id"].(string)
			acquireBody := map[string]any{"id": id}
			if c.name != "没有 holderPID" {
				acquireBody["pid"] = 4242
			}
			code, body = post(t, s, "/api/acquire", acquireBody)
			if code != http.StatusOK {
				t.Fatalf("acquire 不应被自动绑定影响：%d %v", code, body)
			}
			if calls != 0 {
				t.Fatalf("%s 不应设置亲和性（调了 %d 次）", c.name, calls)
			}
			if eventCount(t, db, "cpu_affinity_applied") != 0 {
				t.Fatalf("%s 不应写审计", c.name)
			}
		})
	}
}

func TestAutoAffinityFailureDoesNotBlockTask(t *testing.T) {
	st := freeState()
	st.Settings.CPUAffinityAuto = true
	s, db := newCPUServer(t, st, cpuTestProbe(), testCPUTopology(nil))
	s.AffinitySetter = func(pid int, mask uint64) error {
		return errTestAffinity // 模拟 SetProcessAffinityMask 失败（权限/进程已退出等）
	}
	code, body := acquireWithPID(t, s, map[string]any{
		"title": "后台", "resources": map[string]int{"cpu": 1}, "durationMin": 10,
	})
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("亲和性设置失败不应阻断 acquire：%d %v", code, body)
	}
	if _, ok := body["cpuAffinity"]; ok {
		t.Fatalf("失败时不应返回 cpuAffinity：%v", body)
	}
	if eventCount(t, db, "cpu_affinity_applied") != 0 {
		t.Fatalf("失败不应写 cpu_affinity_applied")
	}
	// 任务照旧在跑（有租约）且租约不记录 suggestedCores。
	_, state := getDesktop(t, s, "/api/state")
	leases := asList(t, state["leases"], "leases")
	if len(leases) != 1 {
		t.Fatalf("任务应正常运行（1 条租约）：%v", leases)
	}
	lease := asMap(t, leases[0], "lease")
	if _, ok := lease["suggestedCores"]; ok {
		t.Fatalf("设置失败时租约不应记录 suggestedCores：%v", lease["suggestedCores"])
	}
}

func TestAcquireRejectsNegativePID(t *testing.T) {
	s, _ := newCPUServer(t, freeState(), cpuTestProbe(), testCPUTopology(nil))
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "后台", "resources": map[string]int{"cpu": 1},
	})
	if code != http.StatusOK {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/acquire", map[string]any{"id": id, "pid": -1})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("负 pid 应 400：%d %v", code, body)
	}
}

// ---------- 纯字段校验：state 里的建议可解释 ----------

func TestStateCPUPlacementReasonsSpecific(t *testing.T) {
	probe := cpuTestProbe()
	probe.CPUPerCoreAvg30s[0] = 88 // 核0 高占用
	s, _ := newCPUServer(t, freeState(), probe, testCPUTopology(nil))
	_, body := getDesktop(t, s, "/api/state")
	ct := asMap(t, body["cpuTopology"], "cpuTopology")
	pl := asMap(t, ct["placement"], "placement")
	raw, _ := json.Marshal(pl["reasons"])
	reasons := string(raw)
	if !strings.Contains(reasons, "核0") || !strings.Contains(reasons, "88%") {
		t.Fatalf("理由应点名「核0 近30s 平均88%%（避开）」：%s", reasons)
	}
	// 核 0 被标 busy 排除理由。
	core0 := asMap(t, asList(t, ct["cores"], "cores")[0], "core0")
	if core0["excludedReason"] != "busy" {
		t.Fatalf("核0 高占用应标 excludedReason=busy：%v", core0)
	}
	for _, idx := range intsOf(t, pl["suggestedCores"], "placement.suggestedCores") {
		if idx == 0 {
			t.Fatalf("高占用核 0 不应出现在建议里：%v", pl["suggestedCores"])
		}
	}
}
