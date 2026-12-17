package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
)

// ---------- T49 按卡分配：API 集成测试 ----------
//
// 这些用例注入假设备快照（不采真实硬件），覆盖：
// 多卡并行 / 自动选卡 / 同卡容量 1 / 按卡显存 / 核显共享预算 / 旧租约兼容 / 单卡行为不变。

// t49Discrete 造一张带 nvidia-smi 数据的假独显。
func t49Discrete(index int, name string, totalGB, usedGB float64, util int) devices.GPU {
	return devices.GPU{
		Index: index, Name: name, Vendor: "nvidia", Kind: "discrete",
		DedicatedVRAMGB: totalGB, LUID: "0x00000000000000a" + string(rune('0'+index)),
		Available: true,
		NVIDIA: &devices.NvidiaGPU{
			Available: true, Index: index, Name: name,
			MemoryTotalMB: floatPtr(totalGB * 1024), MemoryUsedMB: floatPtr(usedGB * 1024),
			UtilPct: intPtr(util),
		},
	}
}

// t49IGPU 造一张假核显（只有 DXGI 共享显存，没有已用数据）。
func t49IGPU(sharedGB float64) devices.GPU {
	return devices.GPU{
		Index: 9, Name: "Intel(R) UHD Graphics", Vendor: "intel", Kind: "integrated",
		Integrated: true, SharedVRAMGB: sharedGB, LUID: "0x00000000000000b1", Available: true,
	}
}

// t49Devices 造设备快照。
func t49Devices(gpus ...devices.GPU) fakeDevices {
	return fakeDevices{devices.Snapshot{
		OK: true, Platform: "windows", GPUsAvailable: true, GPUSource: "dxgi", GPUs: gpus,
	}}
}

// t49TwoDiscretePlusIGPU：两块独显 + 一块核显（典型工作站/笔记本多卡）。
func t49TwoDiscretePlusIGPU() fakeDevices {
	return t49Devices(
		t49Discrete(0, "NVIDIA GeForce RTX 5090", 24, 1, 5),
		t49Discrete(1, "NVIDIA GeForce RTX 4090", 24, 2, 10),
		t49IGPU(16),
	)
}

// t49CreateTask 建任务并返回 id。
func t49CreateTask(t *testing.T, s *Server, body map[string]any) string {
	t.Helper()
	code, resp := post(t, s, "/api/tasks", body)
	if code != http.StatusOK {
		t.Fatalf("建任务失败：%d %v", code, resp)
	}
	return resp["task"].(map[string]any)["id"].(string)
}

// t49Acquire 申请租约，返回 (状态码, 响应体, 租约)。
func t49Acquire(t *testing.T, s *Server, id string) (int, map[string]any, map[string]any) {
	t.Helper()
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	lease, _ := body["lease"].(map[string]any)
	return code, body, lease
}

// t49State 取 /api/state。
func t49State(t *testing.T, s *Server) map[string]any {
	t.Helper()
	code, st := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	return st
}

// TestGPUStateExposesCards：多卡机器的 /api/state 必须暴露卡键、gpuCards、vramCards。
func TestGPUStateExposesCards(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49TwoDiscretePlusIGPU()

	st := t49State(t, s)

	res := st["resources"].(map[string]any)
	for key, wantCap := range map[string]float64{"gpu": 1, "gpu:1": 1, "igpu": 1} {
		item, ok := res[key].(map[string]any)
		if !ok {
			t.Fatalf("resources 缺卡键 %s：%v", key, res)
		}
		if item["capacity"] != wantCap {
			t.Fatalf("卡键 %s capacity 应为 %.0f：%v", key, wantCap, item)
		}
	}

	cards, ok := st["gpuCards"].([]any)
	if !ok || len(cards) != 3 {
		t.Fatalf("gpuCards 应为 3 张卡：%v", st["gpuCards"])
	}
	first := cards[0].(map[string]any)
	if first["id"] == nil || first["key"] != "gpu" || first["kind"] != "discrete" {
		t.Fatalf("默认卡字段不对：%v", first)
	}
	if first["capacity"] != float64(1) || first["used"] != float64(0) {
		t.Fatalf("默认卡槽位字段不对：%v", first)
	}
	if first["vramTotalGB"] != float64(24) || first["vramUsedGB"] != float64(1) ||
		first["vramFreeGB"] != float64(23) || first["utilPct"] != float64(5) {
		t.Fatalf("默认卡显存/利用率不对：%v", first)
	}
	integrated := cards[2].(map[string]any)
	if integrated["kind"] != "integrated" || integrated["vramUsedGB"] != nil {
		t.Fatalf("核显字段不对（used 应为 null）：%v", integrated)
	}

	led := st["ledger"].(map[string]any)
	if _, ok := led["vramCards"].([]any); !ok {
		t.Fatalf("ledger.vramCards 应为数组：%v", led["vramCards"])
	}
	// 聚合字段保持原语义（v1 兼容），不因增加卡键而消失。
	vram := led["vram"].(map[string]any)
	if vram["totalGB"] == nil || vram["freeRealGB"] == nil {
		t.Fatalf("聚合 ledger.vram 字段不能丢：%v", vram)
	}
	policy := st["policy"].(map[string]any)
	if policy["igpuSharedBudgetGB"] != float64(8) {
		t.Fatalf("policy 应暴露核显共享预算：%v", policy["igpuSharedBudgetGB"])
	}
}

// TestGPUCardCreateValidation：卡键创建校验（非法卡 400、一任务一卡）。
func TestGPUCardCreateValidation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49TwoDiscretePlusIGPU()

	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "越界卡", "resources": map[string]int{"gpu:2": 1},
	})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("不存在的卡应 400 invalid_param：%d %v", code, body)
	}
	detail, _ := body["detail"].(string)
	if !strings.Contains(detail, "GPU 卡不存在") || !strings.Contains(detail, "gpu:1") {
		t.Fatalf("非法卡文案应说明可用卡：%q", detail)
	}

	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "两张卡", "resources": map[string]int{"gpu": 1, "igpu": 1},
	})
	if code != http.StatusBadRequest || !strings.Contains(body["detail"].(string), "一次只能指定一张") {
		t.Fatalf("一个任务只能指定一张卡：%d %v", code, body)
	}

	// 合法卡键都能建任务。
	for _, key := range []string{"gpu", "gpu:1", "igpu"} {
		if code, body := post(t, s, "/api/tasks", map[string]any{
			"title": "合法卡 " + key, "resources": map[string]int{key: 1},
		}); code != http.StatusOK {
			t.Fatalf("合法卡键 %s 建任务失败：%d %v", key, code, body)
		}
	}
}

// TestGPUParallelOnDifferentCards：两块独显可并行；usage 与租约记录卡键。
func TestGPUParallelOnDifferentCards(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49TwoDiscretePlusIGPU()

	idA := t49CreateTask(t, s, map[string]any{"title": "默认卡任务", "resources": map[string]int{"gpu": 1}})
	idB := t49CreateTask(t, s, map[string]any{"title": "第二卡任务", "resources": map[string]int{"gpu:1": 1}})

	codeA, bodyA, leaseA := t49Acquire(t, s, idA)
	if codeA != http.StatusOK {
		t.Fatalf("默认卡任务应能跑：%d %v", codeA, bodyA)
	}
	if leaseA["gpuCard"] != "gpu" || leaseA["gpuCardName"] == "" {
		t.Fatalf("租约应记录实际卡：%v", leaseA)
	}
	codeB, bodyB, leaseB := t49Acquire(t, s, idB)
	if codeB != http.StatusOK {
		t.Fatalf("第二块卡应可并行：%d %v", codeB, bodyB)
	}
	if leaseB["gpuCard"] != "gpu:1" {
		t.Fatalf("第二卡任务应落到 gpu:1：%v", leaseB)
	}
	if leaseB["resources"].(map[string]any)["gpu:1"] != float64(1) {
		t.Fatalf("租约 resources 应带卡键：%v", leaseB["resources"])
	}

	st := t49State(t, s)
	usage := st["usage"].(map[string]any)
	if usage["gpu"] != float64(1) || usage["gpu:1"] != float64(1) {
		t.Fatalf("usage 卡键应各占 1：%v", usage)
	}
	cards := st["gpuCards"].([]any)
	if cards[0].(map[string]any)["used"] != float64(1) || cards[1].(map[string]any)["used"] != float64(1) {
		t.Fatalf("gpuCards.used 应各为 1：%v", cards)
	}
	taskA := t49FindTask(st, idA)
	if taskA["gpuCard"] != "gpu" {
		t.Fatalf("任务上应记录实际使用的卡：%v", taskA["gpuCard"])
	}
}

// TestGPUAutoFallsToSecondCard：只写 gpu 时第一块卡被占，自动调度到第二块。
func TestGPUAutoFallsToSecondCard(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49TwoDiscretePlusIGPU()

	idA := t49CreateTask(t, s, map[string]any{"title": "占默认卡", "resources": map[string]int{"gpu": 1}})
	if code, body, _ := t49Acquire(t, s, idA); code != http.StatusOK {
		t.Fatalf("第一个任务应能跑：%d %v", code, body)
	}
	idB := t49CreateTask(t, s, map[string]any{"title": "自动落第二卡", "resources": map[string]int{"gpu": 1}})
	code, body, lease := t49Acquire(t, s, idB)
	if code != http.StatusOK {
		t.Fatalf("默认卡被占时应自动落到第二卡：%d %v", code, body)
	}
	if lease["gpuCard"] != "gpu:1" {
		t.Fatalf("应落到 gpu:1：%v", lease)
	}
}

// TestGPUVramPerCard：第一卡显存不足、第二卡空 → 按卡判定后仍可调度。
func TestGPUVramPerCard(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49Devices(
		t49Discrete(0, "满卡", 24, 23, 5), // 真可用 1GB，放不下 image 的 20GB
		t49Discrete(1, "空卡", 24, 0, 5),
	)
	id := t49CreateTask(t, s, map[string]any{
		"title": "出图", "kind": "image", "resources": map[string]int{"gpu": 1},
	})
	code, body, lease := t49Acquire(t, s, id)
	if code != http.StatusOK {
		t.Fatalf("第一卡显存不足时应调度到第二卡：%d %v", code, body)
	}
	if lease["gpuCard"] != "gpu:1" {
		t.Fatalf("应落到空卡 gpu:1：%v", lease)
	}
}

// TestGPUSameCardSlotRejected：同卡容量 1，第二个任务被拒且文案含卡名。
func TestGPUSameCardSlotRejected(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49TwoDiscretePlusIGPU()

	holdID := t49CreateTask(t, s, map[string]any{
		"title": "钉住第二卡", "resources": map[string]int{"gpu:1": 1}, "manual": true,
	})
	if code, body, _ := t49Acquire(t, s, holdID); code != http.StatusOK {
		t.Fatalf("持有者应能跑：%d %v", code, body)
	}
	blockedID := t49CreateTask(t, s, map[string]any{
		"title": "抢同一张卡", "resources": map[string]int{"gpu:1": 1},
	})
	code, body, _ := t49Acquire(t, s, blockedID)
	if code != http.StatusConflict {
		t.Fatalf("同卡第二个任务应 409：%d %v", code, body)
	}
	detail, _ := body["detail"].(string)
	if !strings.Contains(detail, "槽位不足") || !strings.Contains(detail, "RTX 4090") {
		t.Fatalf("同卡槽位不足文案应含卡名：%v", body)
	}
}

// TestIGPUOnlySmallPassBigReject：无独显机器不再一刀切拒绝，小任务可跑、超预算拒绝。
func TestIGPUOnlySmallPassBigReject(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49Devices(t49IGPU(16)) // RAM 64 → 预算 min(8, 16)=8

	smallID := t49CreateTask(t, s, map[string]any{
		"title": "核显小任务", "kind": "file", "resources": map[string]int{"gpu": 1},
	})
	if code, body, lease := t49Acquire(t, s, smallID); code != http.StatusOK {
		t.Fatalf("核显小任务应能跑：%d %v", code, body)
	} else if lease["gpuCard"] != "gpu" {
		t.Fatalf("核显机器的默认卡就是核显：%v", lease)
	}
	// 释放小任务，避免大任务先撞上「同卡槽位不足」而不是显存预算。
	if code, body := post(t, s, "/api/release", map[string]any{"id": smallID}); code != http.StatusOK {
		t.Fatalf("释放小任务失败：%d %v", code, body)
	}

	bigID := t49CreateTask(t, s, map[string]any{
		"title": "核显大任务", "kind": "image", "resources": map[string]int{"gpu": 1},
	})
	code, body, _ := t49Acquire(t, s, bigID)
	if code != http.StatusConflict {
		t.Fatalf("核显超预算任务应 409：%d %v", code, body)
	}
	detail, _ := body["detail"].(string)
	if !strings.Contains(detail, "核显共享预算") {
		t.Fatalf("拒绝文案应说明核显共享预算：%v", body)
	}

	// 核显机器只有 gpu 一个卡键（单卡不新增 igpu，避免无意义改动）。
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "核显机器写 igpu", "resources": map[string]int{"igpu": 1},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("单卡机器写 igpu 应 400：%d %v", code, body)
	}
}

// TestGPUOldLeaseCompat：升级前的老租约只占 gpu；新任务只写 gpu 时能落到第二块卡。
func TestGPUOldLeaseCompat(t *testing.T) {
	st := freeState()
	st.Leases = []core.Lease{{
		ID: "lease-old", TaskID: "task-old", Title: "升级前的老任务",
		Resources: map[string]int{"gpu": 1},
		ExpiresAt: core.TimeOf(time.Now().Add(time.Hour)),
	}}
	s := newTestServer(t, st, goodProbe())
	s.Devices = t49TwoDiscretePlusIGPU()

	id := t49CreateTask(t, s, map[string]any{"title": "只写 gpu", "resources": map[string]int{"gpu": 1}})
	code, body, lease := t49Acquire(t, s, id)
	if code != http.StatusOK {
		t.Fatalf("老租约占用默认卡时新任务应落到第二卡：%d %v", code, body)
	}
	if lease["gpuCard"] != "gpu:1" {
		t.Fatalf("应落到 gpu:1：%v", lease)
	}

	state := t49State(t, s)
	usage := state["usage"].(map[string]any)
	if usage["gpu"] != float64(1) || usage["gpu:1"] != float64(1) {
		t.Fatalf("usage 应同时体现老租约与新租约：%v", usage)
	}
	cards := state["gpuCards"].([]any)
	leases, _ := cards[0].(map[string]any)["leases"].([]any)
	if len(leases) != 1 || leases[0] != "task-old" {
		t.Fatalf("老租约应登记在默认卡上：%v", cards[0])
	}
}

// TestSingleDiscreteBehaviorUnchanged：整机只有一块独显时保持旧 gpu 语义。
func TestSingleDiscreteBehaviorUnchanged(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = t49Devices(t49Discrete(0, "NVIDIA GeForce RTX 5090", 24, 4, 10))

	st := t49State(t, s)
	res := st["resources"].(map[string]any)
	if _, ok := res["igpu"]; ok {
		t.Fatalf("单卡机器不应新增 igpu 键：%v", res)
	}
	if _, ok := res["gpu:1"]; ok {
		t.Fatalf("单卡机器不应新增 gpu:1 键：%v", res)
	}
	if cards := st["gpuCards"].([]any); len(cards) != 1 {
		t.Fatalf("单卡机器 gpuCards 应有 1 项：%v", cards)
	}

	id := t49CreateTask(t, s, map[string]any{"title": "单卡任务", "resources": map[string]int{"gpu": 1}})
	code, body, lease := t49Acquire(t, s, id)
	if code != http.StatusOK {
		t.Fatalf("单卡机器旧 gpu 任务应能跑：%d %v", code, body)
	}
	// 租约字段只增：resources 仍是 gpu、gpuCard 记录实际卡（人话名可见）。
	if lease["resources"].(map[string]any)["gpu"] != float64(1) {
		t.Fatalf("单卡机器租约 resources 应保持不变：%v", lease["resources"])
	}
	if lease["gpuCard"] != "gpu" || lease["gpuCardName"] == "" {
		t.Fatalf("单卡机器 gpuCard 应为 gpu 并带卡名：%v / %v", lease["gpuCard"], lease["gpuCardName"])
	}
}

// t49FindTask 从 /api/state 里按 id 找任务。
func t49FindTask(st map[string]any, id string) map[string]any {
	for _, item := range st["tasks"].([]any) {
		task := item.(map[string]any)
		if task["id"] == id {
			return task
		}
	}
	return nil
}

// TestGPUExclusiveHeadroomCardMode：卡模式真实 acquire 路径——
// exclusiveGpu=true 用 0.5GB 余量（20.0+0.5 ≤ 21.22 放行）；非独占仍 2.0GB（20.0+2.0 拒绝）。
func TestGPUExclusiveHeadroomCardMode(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// 两张独显各 24GB、已用 2.78GB → 真可用 21.22GB；image 需 20.0GB。
	s.Devices = t49Devices(
		t49Discrete(0, "RTX 5090 Laptop GPU", 24, 2.78, 5),
		t49Discrete(1, "RTX 4090", 24, 2.78, 5),
	)

	exID := t49CreateTask(t, s, map[string]any{
		"title": "exclusive-headroom", "resources": map[string]int{"gpu": 1, "cpu": 1},
		"kind": "image", "durationMin": 45, "priority": "P2", "exclusiveGpu": true,
	})
	code, body, lease := t49Acquire(t, s, exID)
	if code != http.StatusOK {
		t.Fatalf("exclusiveGpu=true 需 20.0+0.5=20.5，真可用 21.22 应 acquire 成功：%d %v", code, body)
	}
	if lease["gpuCard"] != "gpu" {
		t.Fatalf("exclusive 任务应落到默认卡 gpu：%v", lease)
	}

	// 非独占：两张卡都放不下 20.0+2.0=22（exclusive 已占一张，另一张也只剩 21.22）→ 仍拒绝。
	nonexID := t49CreateTask(t, s, map[string]any{
		"title": "nonexclusive-headroom", "resources": map[string]int{"gpu": 1, "cpu": 1},
		"kind": "image", "durationMin": 45, "priority": "P2", "exclusiveGpu": false,
	})
	code, body = post(t, s, "/api/acquire", map[string]any{"id": nonexID, "ttlMin": 5})
	if code != http.StatusConflict || body["error"] != "resource_busy" {
		t.Fatalf("非独占仍应按 2.0GB 余量拒绝：%d %v", code, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "20.0+2.0") {
		t.Fatalf("非独占拒绝原因应显示 20.0+2.0：%q", detail)
	}
}
