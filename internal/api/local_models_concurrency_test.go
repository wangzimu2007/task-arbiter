package api

// 本地模型并发准入边界测试（补齐 local-models 报告里「只断 bool、说不清原因」的缺口）。
//
// 只测 core.Admit 这一层：全部用内存 State + goodProbe() 构造，不启动任何后端/服务、
// 不读真实 GPU 探针，因此在无 GPU 的机器上也能跑。
//
// 断言口径来自 docs/LOCAL-MODELS.md §3「准入」：
//   - ExclusiveGPU 任务只允许「没有其他 GPU 租约」时启动；
//   - 普通 GPU 任务遇到独占持有者时拒绝；
//   - 云端游戏/CPU/网络任务不检查 GPU 独占，只按 CPU/RAM/网络预算；
//   - 独占任务用 ExclusiveVramHeadroomGB=0.5，普通任务仍是 2GB。
//
// 关键构造点：GPU 槽位给到 2，而不是 freeState() 的 1。若沿用 1，持有者占掉后新任务
// 会先被 Allocate 判「GPU 槽位不足」，用例就变成了「槽位耗尽」——无法证明拒绝来自
// 「独占 / 显存」边界。下面每个拒绝用例都额外说明为何不是槽位原因。

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// localModelConcurrencyState 在 freeState() 基础上把 GPU 槽位扩到 2、补上 network 槽位。
//
// gpu=2 是为了让「持有者 1 + 新任务 1」能通过槽位检查；network 槽位是云游戏任务
// （resources 含 network）走 Allocate 所必需的。
func localModelConcurrencyState() *core.State {
	st := freeState()
	st.Resources = map[string]core.Resource{
		"gpu":        {Capacity: 2},
		"cpu":        {Capacity: 4},
		"network":    {Capacity: 2},
		"foreground": {Capacity: 1},
	}
	return st
}

// withExclusiveLocalModelHolder 放进一个「本地大模型正在整卡独占」的持有者。
//
// 形状与生产路径一致（internal/api/local_models_adopt.go、local_models_start.go）：
// kind=model、ExclusiveGPU=true；任务与租约同时存在，因为 Admit 先用租约看槽位，
// 再回查任务上的 ExclusiveGPU 标记。
func withExclusiveLocalModelHolder(st *core.State) *core.State {
	const taskID = "task-local-model-heavy"
	st.Tasks = append(st.Tasks, core.Task{
		ID: taskID, Title: "本地模型：Inkling 2 Mini", Kind: "model",
		ExclusiveGPU: true,
		Resources:    map[string]int{"gpu": 1, "cpu": 1},
		VramGB:       floatPtr(18.6), RamGB: floatPtr(0.9),
		Status: core.TaskRunning,
	})
	st.Leases = append(st.Leases, core.Lease{
		ID: "lease-local-model-heavy", TaskID: taskID,
		Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
	return st
}

// withNonExclusiveSmallModelHolder 放进一个小模型持有者：ExclusiveGPU=false、vram 4.2GB。
//
// 参数对齐 config/local-models/ollama-qwen3.5-4b-memory-v2-q4.json（class=small，
// exclusiveGpu=false，vramPeakGB=4.2）。小模型按设计可与轻任务共存，但仍受实际
// free VRAM 的硬闸门约束——这正是本组用例要证明的两面。
func withNonExclusiveSmallModelHolder(st *core.State) *core.State {
	const taskID = "task-local-model-small"
	st.Tasks = append(st.Tasks, core.Task{
		ID: taskID, Title: "本地模型：Ollama Qwen3.5 4B", Kind: "model",
		ExclusiveGPU: false,
		Resources:    map[string]int{"gpu": 1, "cpu": 1},
		VramGB:       floatPtr(4.2), RamGB: floatPtr(0.5),
		Status: core.TaskRunning,
	})
	st.Leases = append(st.Leases, core.Lease{
		ID: "lease-local-model-small", TaskID: taskID,
		Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
	return st
}

// TestLocalModelConcurrencyExclusiveHolder 覆盖「独占 holder 存在时，各类新任务」的边界。
func TestLocalModelConcurrencyExclusiveHolder(t *testing.T) {
	cfg := core.DefaultAdmitConfig()
	probe := goodProbe() // 24GB 卡、已用 4GB → 真可用 20GB；RAM 48GB 空闲；CPU 10%

	t.Run("普通 GPU 任务被独占 holder 拒绝", func(t *testing.T) {
		st := withExclusiveLocalModelHolder(localModelConcurrencyState())
		// 显式给 4GB 预算：先让显存闸门放行（4+2GB ≤ 真可用 20GB），
		// 这样拒绝只能来自「普通 GPU 任务遇到独占持有者」这条规则。
		task := &core.Task{
			ID: "task-image", Title: "出图", Kind: "image",
			Resources: map[string]int{"gpu": 1}, VramGB: floatPtr(4),
		}
		ok, why := core.Admit(st, task, probe, cfg)
		if ok {
			t.Fatalf("独占 holder 存在时普通 GPU 任务不应放行")
		}
		if !strings.Contains(why, "独占") {
			t.Fatalf("拒绝原因应说明被独占 GPU 挡住（含「独占」），实际 %q", why)
		}
	})

	t.Run("普通 GPU 任务按默认预算先撞显存闸门", func(t *testing.T) {
		st := withExclusiveLocalModelHolder(localModelConcurrencyState())
		// kind=image 的默认预算 20GB + 普通任务余量 2GB = 22GB > 真可用 20GB，
		// 因此在到达独占检查之前就会按显存拒绝。两条路都是「明确原因」，不会静默放行。
		task := &core.Task{ID: "task-image-default", Kind: "image",
			Resources: map[string]int{"gpu": 1}}
		ok, why := core.Admit(st, task, probe, cfg)
		if ok {
			t.Fatalf("image 默认 20GB+2GB 余量放不进真可用 20GB，应拒绝")
		}
		if !strings.Contains(why, "显存不足") {
			t.Fatalf("拒绝原因应含「显存不足」，实际 %q", why)
		}
	})

	t.Run("云游戏任务（仅 cpu+network）放行", func(t *testing.T) {
		st := withExclusiveLocalModelHolder(localModelConcurrencyState())
		// 云端游戏/浏览器后台：不占 GPU、不占前台，只按 CPU/RAM/network 预算准入。
		task := &core.Task{
			ID: "task-cloud-game", Title: "云游戏", Kind: "game",
			Resources: map[string]int{"cpu": 1, "network": 1},
		}
		ok, why := core.Admit(st, task, probe, cfg)
		if !ok {
			t.Fatalf("云游戏任务不占 GPU，不应受独占 holder 影响，实际拒绝：%s", why)
		}
		if why != "" {
			t.Fatalf("放行时不应返回原因，实际 %q", why)
		}
	})

	t.Run("前台任务（无 GPU）按现有前台语义放行", func(t *testing.T) {
		st := withExclusiveLocalModelHolder(localModelConcurrencyState())
		task := &core.Task{
			ID: "task-foreground", Title: "前台操作", Kind: "game",
			Resources: map[string]int{"foreground": 1, "cpu": 1},
		}
		// 现有语义：只有「探针给出已知的前台占用」或「前台未知但检测到游戏进程」才拒绝。
		// goodProbe() 没有已知前台、也没有检测到进程；且独占规则只作用于 GPU 检查段，
		// 因此这条前台任务应放行 —— 独占 holder 不会把前台任务一起挡掉。
		ok, why := core.Admit(st, task, probe, cfg)
		if !ok {
			t.Fatalf("无已知前台占用时前台任务应放行，实际拒绝：%s", why)
		}
		if why != "" {
			t.Fatalf("放行时不应返回原因，实际 %q", why)
		}

		// 对照：同一任务在前台确实被占时按前台规则拒绝，原因与 GPU 独占无关。
		busy := probe
		busy.Foreground = []string{"yuanshen.exe"}
		ok, why = core.Admit(st, task, busy, cfg)
		if ok {
			t.Fatalf("检测到前台游戏进程时应拒绝")
		}
		if !strings.Contains(why, "前台") {
			t.Fatalf("拒绝原因应含「前台」，实际 %q", why)
		}
	})
}

// TestLocalModelCoexistNonExclusiveSmallModel 覆盖「非独占小模型可与另一个小 GPU 任务共存」
// 的两条边界：free 足够则放行，free 不足则按显存拒绝。
func TestLocalModelCoexistNonExclusiveSmallModel(t *testing.T) {
	cfg := core.DefaultAdmitConfig()

	// 待准入的小 GPU 任务：显式 4GB，普通任务余量 2GB，共需 6GB 真可用显存。
	newSmallGPUTask := func() *core.Task {
		return &core.Task{
			ID: "task-image-small", Title: "小图任务", Kind: "image",
			Resources: map[string]int{"gpu": 1}, VramGB: floatPtr(4),
		}
	}

	t.Run("free 显存足够时另一个小 GPU 任务放行", func(t *testing.T) {
		st := withNonExclusiveSmallModelHolder(localModelConcurrencyState())
		// 24GB 卡、已用 4GB → 真可用 20GB ≥ 4+2GB；非独占持有者不触发独占互斥。
		ok, why := core.Admit(st, newSmallGPUTask(), goodProbe(), cfg)
		if !ok {
			t.Fatalf("非独占小模型 + 显存充足时小 GPU 任务应放行，实际拒绝：%s", why)
		}
		if why != "" {
			t.Fatalf("放行时不应返回原因，实际 %q", why)
		}
	})

	t.Run("free 显存不足时拒绝", func(t *testing.T) {
		st := withNonExclusiveSmallModelHolder(localModelConcurrencyState())
		short := goodProbe()
		short.VramTotalGB = 12
		short.VramUsedGB = 10 // 真可用只剩 2GB < 4+2GB
		ok, why := core.Admit(st, newSmallGPUTask(), short, cfg)
		if ok {
			t.Fatalf("真可用显存只剩 2GB 时小 GPU 任务不应放行")
		}
		if !strings.Contains(why, "显存不足") {
			t.Fatalf("拒绝原因应含「显存不足」，实际 %q", why)
		}
	})
}

// TestLocalModelCoexistTwoExclusiveTasksRejected 证明独占是「互斥」而不是「任何情况下都拒」：
// 空载时单个独占任务能启动，已有独占 holder 时第二个独占任务被拒。
func TestLocalModelCoexistTwoExclusiveTasksRejected(t *testing.T) {
	cfg := core.DefaultAdmitConfig()
	probe := goodProbe()

	t.Run("空载时单个独占任务可以启动", func(t *testing.T) {
		st := localModelConcurrencyState() // gpu 槽位 2，无任何租约
		task := &core.Task{
			ID: "task-exclusive", Title: "本地模型", Kind: "model", ExclusiveGPU: true,
			Resources: map[string]int{"gpu": 1}, VramGB: floatPtr(4),
		}
		ok, why := core.Admit(st, task, probe, cfg)
		if !ok {
			t.Fatalf("没有其他 GPU 租约时独占任务应放行，实际拒绝：%s", why)
		}
		if why != "" {
			t.Fatalf("放行时不应返回原因，实际 %q", why)
		}
	})

	t.Run("已有独占 holder 时第二个独占任务被拒", func(t *testing.T) {
		st := withExclusiveLocalModelHolder(localModelConcurrencyState())
		second := &core.Task{
			ID: "task-exclusive-second", Title: "第二个本地模型", Kind: "model",
			ExclusiveGPU: true,
			Resources:    map[string]int{"gpu": 1}, VramGB: floatPtr(4),
		}
		// 槽位 2 里只用了 1，Allocate 会放行；4GB+0.5GB 独占余量也远小于真可用 20GB。
		// 因此拒绝只能来自「独占任务只允许没有其他 GPU 租约」这条规则。
		ok, why := core.Admit(st, second, probe, cfg)
		if ok {
			t.Fatalf("已有独占 holder 时第二个独占任务不应放行")
		}
		if !strings.Contains(why, "独占") {
			t.Fatalf("拒绝原因应含「独占」，实际 %q", why)
		}
	})
}
