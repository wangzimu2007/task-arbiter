// Package gpucards 把设备事实层（internal/devices）的 GPU 列表整理成「按卡资源模型」，
// 并提供按卡选卡 / 按卡准入的纯函数（T49）。
//
// 设计边界（与 docs/GPU-CARDS.md 一致）：
//
//   - 没有可用设备事实（探针未注入 / -probe fake / 非 Windows），或整机只有一块独显时，
//     模型是 ModeLegacy：资源键保持旧的 gpu，准入仍走聚合探针（core.Admit），
//     行为与加卡模型之前完全一致（A/B 对拍就是这条路径）；
//   - 多卡（≥2 张物理卡）或整机只有核显时是 ModeCards：每张卡一个资源键
//     （capacity=1），准入按「所选卡」的显存 / 利用率 / 槽位判定，而不是整机聚合值。
//
// 本包不读全局状态、不做 I/O：输入是 devices.Snapshot / core.Lease / core.ProbeResult，
// 输出是模型与判定结果，方便单测穷举硬件组合。
package gpucards

import (
	"fmt"
	"sort"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
)

// 资源键约定（详见 docs/GPU-CARDS.md）：
//
//	gpu       默认卡：有独显时=第一块独显；整机没有独显时=核显
//	gpu:1     第二块独显，gpu:2 … 以此类推
//	igpu      核显（只有存在独显、即整机 ≥2 张卡时才单独成键）
//
// 单卡机器保持旧语义：只有 gpu 一个键（不新增 gpu:1 / igpu），避免无意义改动。
const (
	// KeyGPU 是默认卡的资源键（也是旧客户端唯一认识的键）。
	KeyGPU = "gpu"
	// KeyIGPU 是核显的资源键（多卡机器上才有）。
	KeyIGPU = "igpu"
	// GPUCardPrefix 是第二块及之后独显的键前缀（gpu:1、gpu:2 …）。
	GPUCardPrefix = "gpu:"
	// IGPUCardPrefix 是多块核显时第二块起的键前缀（igpu:1 …，常见机器用不到）。
	IGPUCardPrefix = "igpu:"

	// DefaultIGPUSharedBudgetGB 是核显共享显存预算的默认上限（可用 AdmitConfig 覆盖）。
	DefaultIGPUSharedBudgetGB = 8.0
	// defaultSmallTaskMaxVramGB 是 SmallTaskMaxVramGB 缺省值（仅用于 Config 未填时兜底）。
	defaultSmallTaskMaxVramGB = 6.0
)

// Mode 是卡模型的两种形态。
type Mode string

const (
	// ModeLegacy：没有可用设备事实，或整机只有一块独显 —— 沿用旧的 gpu 单资源 + 聚合探针。
	ModeLegacy Mode = "legacy"
	// ModeCards：多卡，或整机只有核显 —— 每张卡一个资源键，准入按所选卡判定。
	ModeCards Mode = "cards"
)

// Card 是一张可调度的 GPU（DXGI 去重后的物理卡）。
type Card struct {
	// Key 是资源键：gpu / gpu:1 / igpu …
	Key string
	// ID 是稳定标识：优先 LUID（同一张卡跨重启稳定），没有 LUID 时退化为 Key。
	ID string
	// Name 是人话名称（DXGI 适配器名）。
	Name string
	// Kind：discrete / integrated。
	Kind string
	// Index 是 DXGI 枚举序号（给人看的「卡 0/1」）。
	Index int
	// VRAMTotalGB 是该卡可用显存的「预算」：独显用 nvidia-smi 总量（缺失时用 DXGI
	// 专用显存），核显用共享预算 min(igpuSharedBudgetGB, RAM/4)。
	VRAMTotalGB float64
	// VRAMUsedGB 是已用显存；nil = 未知（核显 / 没有 nvidia-smi 数据的独显）。
	VRAMUsedGB *float64
	// UtilPct 是算力利用率；nil = 未知。
	UtilPct *int
	// HasLiveData 表示这张卡有 per-card 的「已用显存 + 利用率」实测数据。
	HasLiveData bool
	// SharedVRAMGB 是 DXGI 报告的共享显存（核显展示参考，不参与准入）。
	SharedVRAMGB float64
	// Integrated 表示这是核显。
	Integrated bool
}

// Model 是一台机器的按卡资源模型。
type Model struct {
	Mode Mode
	// Cards 是去重后的物理卡，顺序 = 资源键顺序（默认卡在第一个）。
	Cards []Card
	// DefaultKey 是「默认卡」的资源键（旧客户端只写 gpu 时落到这里）。
	DefaultKey string
}

// Build 从设备事实快照构建卡模型。
//
// ramTotalGB 用于核显共享预算 min(igpuSharedBudgetGB, RAM/4)；igpuBudgetGB<=0 时用默认 8。
// 设备层不可用（GPUsAvailable=false 或没有可用适配器）时返回 ModeLegacy 空模型。
func Build(snap devices.Snapshot, ramTotalGB, igpuBudgetGB float64) Model {
	if !snap.GPUsAvailable {
		return Model{Mode: ModeLegacy}
	}
	physical := physicalCards(snap.GPUs)
	if len(physical) == 0 {
		return Model{Mode: ModeLegacy}
	}

	budget := igpuSharedBudget(ramTotalGB, igpuBudgetGB)

	var discretes, integrateds []devices.GPU
	for _, g := range physical {
		if isIntegrated(g) {
			integrateds = append(integrateds, g)
			continue
		}
		discretes = append(discretes, g)
	}
	sortGPUs(discretes)
	sortGPUs(integrateds)

	cards := make([]Card, 0, len(discretes)+len(integrateds))
	switch {
	case len(discretes) > 0:
		for i, g := range discretes {
			key := KeyGPU
			if i > 0 {
				key = fmt.Sprintf("%s%d", GPUCardPrefix, i)
			}
			cards = append(cards, makeCard(g, key, budget))
		}
		for j, g := range integrateds {
			key := KeyIGPU
			if j > 0 {
				key = fmt.Sprintf("%s%d", IGPUCardPrefix, j)
			}
			cards = append(cards, makeCard(g, key, budget))
		}
	case len(integrateds) > 0:
		// 没有独显：第一块核显映射为默认卡 gpu（旧客户端的 gpu 语义保留），
		// 第二块起才用 igpu / igpu:1（多核显在常见机器上不存在，保留结构）。
		for j, g := range integrateds {
			key := KeyGPU
			switch {
			case j == 1:
				key = KeyIGPU
			case j > 1:
				key = fmt.Sprintf("%s%d", IGPUCardPrefix, j-1)
			}
			cards = append(cards, makeCard(g, key, budget))
		}
	}

	// 单卡机器（只有一块独显）保持旧 gpu 语义：ModeLegacy 只影响准入路径，
	// 卡事实仍然保留在 Cards 里给 /api/state.gpuCards 展示。
	if len(discretes) == 1 && len(integrateds) == 0 {
		return Model{Mode: ModeLegacy, Cards: cards, DefaultKey: KeyGPU}
	}
	return Model{Mode: ModeCards, Cards: cards, DefaultKey: KeyGPU}
}

// physicalCards 返回去重后的物理适配器：跳过软件适配器（`software` 标记或
// `kind == "software"`，实测 Windows 的 Microsoft Basic Render Driver 只有后者）、
// 跳过 Duplicate 标记，并按 LUID 去重（Hyper-V/WSL 或显示复用会让同一张卡出现多条）。
func physicalCards(gpus []devices.GPU) []devices.GPU {
	seen := map[string]bool{}
	out := make([]devices.GPU, 0, len(gpus))
	for _, g := range gpus {
		if g.Duplicate || g.Software || strings.EqualFold(g.Kind, "software") {
			continue
		}
		if !g.Available && strings.TrimSpace(g.Name) == "" {
			continue
		}
		if g.LUID != "" {
			if seen[g.LUID] {
				continue
			}
			seen[g.LUID] = true
		}
		out = append(out, g)
	}
	return out
}

// sortGPUs 按 DXGI 枚举序号排序（稳定：Index 相同时保留原顺序）。
func sortGPUs(gpus []devices.GPU) {
	sort.SliceStable(gpus, func(i, j int) bool { return gpus[i].Index < gpus[j].Index })
}

// isIntegrated 判断适配器是否是核显。
func isIntegrated(g devices.GPU) bool {
	return g.Integrated || g.Kind == "integrated"
}

// makeCard 把一条设备事实转成卡对象（显存/预算/实测数据）。
func makeCard(g devices.GPU, key string, budget float64) Card {
	c := Card{
		Key:          key,
		ID:           g.LUID,
		Name:         strings.TrimSpace(g.Name),
		Kind:         g.Kind,
		Index:        g.Index,
		SharedVRAMGB: round1(g.SharedVRAMGB),
		Integrated:   isIntegrated(g),
	}
	if c.ID == "" {
		c.ID = key
	}
	if c.Name == "" {
		c.Name = key
	}
	if c.Integrated {
		c.Kind = "integrated"
		// 核显没有「独立显存」，按共享预算给出可用上限；已用/利用率未知。
		c.VRAMTotalGB = budget
		return c
	}
	if c.Kind == "" {
		c.Kind = "discrete"
	}
	// 独显优先用 nvidia-smi 的按卡数据（有真实 used/util），缺失时退到 DXGI 专用显存。
	if g.NVIDIA != nil && g.NVIDIA.Available {
		if g.NVIDIA.MemoryTotalMB != nil && *g.NVIDIA.MemoryTotalMB > 0 {
			c.VRAMTotalGB = round1(*g.NVIDIA.MemoryTotalMB / 1024)
		}
		if g.NVIDIA.MemoryUsedMB != nil {
			used := round1(*g.NVIDIA.MemoryUsedMB / 1024)
			c.VRAMUsedGB = &used
		}
		if g.NVIDIA.UtilPct != nil {
			util := *g.NVIDIA.UtilPct
			c.UtilPct = &util
		}
		c.HasLiveData = c.VRAMUsedGB != nil
	}
	if c.VRAMTotalGB <= 0 {
		c.VRAMTotalGB = round1(g.DedicatedVRAMGB)
	}
	return c
}

// igpuSharedBudget 计算核显共享显存预算：min(配置上限, RAM/4)。
func igpuSharedBudget(ramTotalGB, configuredGB float64) float64 {
	budget := configuredGB
	if budget <= 0 {
		budget = DefaultIGPUSharedBudgetGB
	}
	if ramTotalGB > 0 {
		if quarter := ramTotalGB / 4; quarter < budget {
			budget = quarter
		}
	}
	return round1(budget)
}

// round1 保留 1 位小数（显存 GB 展示口径与设备层一致）。
func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

// ---------- 模型查询 ----------

// IsLegacy 表示这台机器沿用旧的聚合 gpu 路径。
func (m Model) IsLegacy() bool { return m.Mode == ModeLegacy }

// CardByKey 按资源键找卡。
func (m Model) CardByKey(key string) (Card, bool) {
	for _, c := range m.Cards {
		if c.Key == key {
			return c, true
		}
	}
	return Card{}, false
}

// CardKeys 返回允许出现在任务 resources 里的卡键（按显示顺序，第一个是默认卡）。
func (m Model) CardKeys() []string {
	out := make([]string, 0, len(m.Cards))
	for _, c := range m.Cards {
		out = append(out, c.Key)
	}
	return out
}

// HasCards 表示模型里有卡事实（即使走 legacy 准入，也可以展示 gpuCards）。
func (m Model) HasCards() bool { return len(m.Cards) > 0 }

// KeysText 返回「gpu、gpu:1、igpu」这样的可读键列表（错误文案用）。
func (m Model) KeysText() string {
	return strings.Join(m.CardKeys(), "、")
}

// IsCardKey 判断资源键是不是 GPU 卡键（语法层面，不检查本机是否存在）。
func IsCardKey(key string) bool {
	if key == KeyGPU || key == KeyIGPU {
		return true
	}
	var digits string
	switch {
	case strings.HasPrefix(key, GPUCardPrefix):
		digits = strings.TrimPrefix(key, GPUCardPrefix)
	case strings.HasPrefix(key, IGPUCardPrefix):
		digits = strings.TrimPrefix(key, IGPUCardPrefix)
	default:
		return false
	}
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SplitCardKeys 从任务资源里取出卡键（正常情况下最多一个）。
func SplitCardKeys(res map[string]int) []string {
	var out []string
	for k := range res {
		if IsCardKey(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ValidateKey 校验一个卡键在本机卡模型里是否可用（用于 POST /api/tasks 的 400）。
func (m Model) ValidateKey(key string) (bool, string) {
	if !IsCardKey(key) {
		return false, ""
	}
	if !m.HasCards() {
		// 没有设备事实：旧行为只接受 gpu；卡键语义无法验证时按「未知卡」拒绝，
		// 否则任务会被静默排进一个不存在的槽位。
		if key == KeyGPU {
			return true, ""
		}
		return false, fmt.Sprintf("GPU 卡不存在：%s（未检测到多卡设备事实，请只使用 gpu）", key)
	}
	if _, ok := m.CardByKey(key); ok {
		return true, ""
	}
	return false, fmt.Sprintf("GPU 卡不存在：%s（本机可用：%s）", key, m.KeysText())
}

// Resources 返回卡键对应的资源定义（capacity=1/卡）。legacy 模式不新增键。
func (m Model) Resources() map[string]core.Resource {
	if m.Mode != ModeCards {
		return map[string]core.Resource{}
	}
	out := make(map[string]core.Resource, len(m.Cards))
	for _, c := range m.Cards {
		out[c.Key] = core.Resource{Capacity: 1}
	}
	return out
}

// ResourceView 把卡键合并进 resources 视图（不落库，只在 /api/state / free-slots 等
// 读路径用）：legacy 模式原样返回；按卡模式覆盖每卡 capacity=1，并清掉已不存在的旧卡键
// （热插拔/换卡后库里可能残留 gpu:2 这类键）。
func (m Model) ResourceView(base map[string]core.Resource) map[string]core.Resource {
	out := make(map[string]core.Resource, len(base)+len(m.Cards))
	for k, v := range base {
		out[k] = v
	}
	if m.Mode != ModeCards {
		return out
	}
	for k := range out {
		if IsCardKey(k) && k != KeyGPU {
			if _, ok := m.CardByKey(k); !ok {
				delete(out, k)
			}
		}
	}
	for _, c := range m.Cards {
		out[c.Key] = core.Resource{Capacity: 1}
	}
	return out
}

// ---------- 按卡准入 ----------

// Config 是按卡准入需要的阈值（从 core.AdmitConfig 来，保持单一事实源）。
type Config struct {
	VramHeadroomGB float64
	// ExclusiveVramHeadroomGB 是独占 GPU（exclusiveGpu=true）任务使用的显存余量，
	// 与 core.Admit 的 exclusive 分支保持同一事实源（默认 0.5）；普通任务仍用 VramHeadroomGB。
	ExclusiveVramHeadroomGB float64
	GPUExclusiveLinePct     int
	GPUShareCeilingPct      int
	SmallTaskMaxVramGB      float64
	IGPUSharedBudgetGB      float64
}

// ConfigOf 从 core.AdmitConfig 构造按卡准入配置。
func ConfigOf(p core.AdmitConfig) Config {
	c := Config{
		VramHeadroomGB:          p.VramHeadroomGB,
		ExclusiveVramHeadroomGB: p.ExclusiveVramHeadroomGB,
		GPUExclusiveLinePct:     p.GPUExclusiveLinePct,
		GPUShareCeilingPct:      p.GPUShareCeilingPct,
		SmallTaskMaxVramGB:      p.SmallTaskMaxVramGB,
		IGPUSharedBudgetGB:      p.IGPUSharedBudgetGB,
	}
	if c.SmallTaskMaxVramGB <= 0 {
		c.SmallTaskMaxVramGB = defaultSmallTaskMaxVramGB
	}
	return c
}

// Decision 是一次选卡/按卡准入的结果。
type Decision struct {
	// OK 表示这张卡现在可以接这个任务。
	OK bool
	// Card 是被判定（或选中）的卡；Key 是它的资源键。
	Card Card
	Key  string
	// Reason 是拒绝原因（中文，含卡名），OK=true 时为空。
	Reason string
}

// Resolve 决定一个 GPU 任务实际落到哪张卡，并做按卡准入判定。
//
// need 是任务原始资源（可能含 gpu / gpu:1 / igpu 之一）；needVramGB 是该任务按
// kind 折算出的显存需求；leases 是当前全部租约（槽位与已占卡看它）；probe 是聚合
// 探针（只作为「卡级数据缺失时的兜底」，按卡模式优先用卡事实）；reservedVramGB 是
// 借出未还的显存（令牌）。
//
// 未显式指定卡（need 里只有 gpu）时按「优先空闲独显 → 其次空闲核显」选卡：
// 独显按资源键顺序（默认卡在前）逐个试，选择条件是槽位空闲 + 按卡显存/算力达标。
// 全部不可用时返回 OK=false，Key 指向「最适合报错」的那张卡（槽位被占的优先），
// 方便调用方继续走既有的让路/冲突流程。
func Resolve(m Model, need map[string]int, needVramGB float64, leases []core.Lease,
	probe core.ProbeResult, reservedVramGB float64, cfg Config, exclusiveGPU ...bool) Decision {
	// exclusiveGPU 可选：true 时按 ExclusiveVramHeadroomGB（默认 0.5）判显存余量；
	// 缺省/false 仍用 VramHeadroomGB（默认 2.0），不降低普通任务安全垫。
	exclusive := len(exclusiveGPU) > 0 && exclusiveGPU[0]

	if m.Mode != ModeCards {
		card, _ := m.CardByKey(KeyGPU)
		return Decision{OK: true, Card: card, Key: KeyGPU}
	}

	keys := SplitCardKeys(need)
	if len(keys) > 1 {
		return Decision{
			Reason: fmt.Sprintf("一次只能指定一张 GPU 卡（收到 %s）", strings.Join(keys, "、")),
		}
	}
	// 显式锁定某张卡的只有 gpu:N / igpu；单独的 gpu 是「任意独显，优先默认卡」的
	// 自动选择（旧客户端只写 gpu，行为兼容：空闲时落到的就是第一块独显）。
	if len(keys) == 1 && keys[0] != KeyGPU {
		key := keys[0]
		card, ok := m.CardByKey(key)
		if !ok {
			return Decision{
				Reason: fmt.Sprintf("GPU 卡不存在：%s（本机可用：%s）", key, m.KeysText()),
			}
		}
		d := judgeCard(m, card, leases, probe, reservedVramGB, needVramGB, cfg, exclusive)
		d.Key = key
		return d
	}

	// 没指定卡：优先独显（按资源键顺序），其次核显。
	candidates := m.preferredOrder()
	var (
		vramReason string
		vramCard   Card
		slotReason string
		slotCard   Card
		anyCard    Card
	)
	for _, card := range candidates {
		if anyCard.Key == "" {
			anyCard = card
		}
		d := judgeCard(m, card, leases, probe, reservedVramGB, needVramGB, cfg, exclusive)
		if d.OK {
			return d
		}
		if strings.Contains(d.Reason, "槽位不足") {
			if slotReason == "" {
				slotReason, slotCard = d.Reason, card
			}
		} else if vramReason == "" {
			vramReason, vramCard = d.Reason, card
		}
	}
	switch {
	case vramReason != "":
		return Decision{Card: vramCard, Key: vramCard.Key, Reason: vramReason}
	case slotReason != "":
		return Decision{Card: slotCard, Key: slotCard.Key, Reason: slotReason}
	default:
		return Decision{Card: anyCard, Key: anyCard.Key, Reason: "没有可用的 GPU 卡"}
	}
}

// preferredOrder 返回自动选卡的尝试顺序：独显在前（默认卡优先），核显最后。
func (m Model) preferredOrder() []Card {
	discrete := make([]Card, 0, len(m.Cards))
	integrated := make([]Card, 0, len(m.Cards))
	for _, c := range m.Cards {
		if c.Integrated {
			integrated = append(integrated, c)
			continue
		}
		discrete = append(discrete, c)
	}
	return append(discrete, integrated...)
}

// judgeCard 判定单张卡：先槽位（capacity=1），再按卡显存/算力（核显用共享预算）。
func judgeCard(m Model, card Card, leases []core.Lease, probe core.ProbeResult,
	reservedVramGB, needVramGB float64, cfg Config, exclusiveGPU bool) Decision {

	used := slotUsed(leases, card.Key)
	if used >= 1 {
		return Decision{
			Card:   card,
			Key:    card.Key,
			Reason: fmt.Sprintf("%s（%s）槽位不足：可用 0/1", card.Key, card.Name),
		}
	}

	if card.Integrated {
		// 核显：共享显存预算 + 只放小任务。
		budget := card.VRAMTotalGB
		if needVramGB > budget {
			return Decision{
				Card: card, Key: card.Key,
				Reason: fmt.Sprintf("%s（%s）核显共享预算不足：需 %.1fGB > 预算 %.1fGB（min(igpuSharedBudgetGB, RAM/4)）",
					card.Key, card.Name, needVramGB, budget),
			}
		}
		if needVramGB > cfg.SmallTaskMaxVramGB {
			return Decision{
				Card: card, Key: card.Key,
				Reason: fmt.Sprintf("%s（%s）核显只放小任务：需 %.1fGB > %.0fGB",
					card.Key, card.Name, needVramGB, cfg.SmallTaskMaxVramGB),
			}
		}
		return Decision{OK: true, Card: card, Key: card.Key}
	}

	// 独显：优先用该卡的 nvidia-smi 数据；没有 used 数据时，仅「整机唯一独显」
	// 可以用聚合探针兜底（聚合探针查的就是 GPU 0 = 这张卡），否则拒绝按卡准入，
	// 绝不能把「查不到」当成「显存空闲」。
	total, usedGB, utilPct, ok := discreteNumbers(m, card, probe)
	if !ok {
		return Decision{
			Card: card, Key: card.Key,
			Reason: fmt.Sprintf("%s（%s）显存占用数据不可用（nvidia-smi 未覆盖该卡），拒绝按卡准入",
				card.Key, card.Name),
		}
	}
	real := total - usedGB - reservedVramGB
	// 显存余量：独占 GPU 任务用 ExclusiveVramHeadroomGB（默认 0.5），与 core.Admit
	// 的 exclusive 分支同一口径；普通任务仍用 VramHeadroomGB（默认 2.0）。
	headroom := cfg.VramHeadroomGB
	if exclusiveGPU && cfg.ExclusiveVramHeadroomGB > 0 {
		headroom = cfg.ExclusiveVramHeadroomGB
	}
	if needVramGB > 0 && real < needVramGB+headroom {
		return Decision{
			Card: card, Key: card.Key,
			Reason: fmt.Sprintf("%s（%s）显存不足：真可用 %.1fGB < 需 %.1f+%.1fGB",
				card.Key, card.Name, real, needVramGB, headroom),
		}
	}
	if utilPct >= cfg.GPUShareCeilingPct {
		return Decision{
			Card: card, Key: card.Key,
			Reason: fmt.Sprintf("%s（%s）算力已占 %d%% ≥ %d%%",
				card.Key, card.Name, utilPct, cfg.GPUShareCeilingPct),
		}
	}
	if utilPct > cfg.GPUExclusiveLinePct && needVramGB > cfg.SmallTaskMaxVramGB {
		return Decision{
			Card: card, Key: card.Key,
			Reason: fmt.Sprintf("%s（%s）算力 %d%%，只放小任务（需 ≤ %.0fGB）",
				card.Key, card.Name, utilPct, cfg.SmallTaskMaxVramGB),
		}
	}
	return Decision{OK: true, Card: card, Key: card.Key}
}

// discreteNumbers 取独显的（总显存, 已用, 利用率）。卡级数据缺失时只有「整机唯一独显」
// 才允许用聚合探针兜底。
func discreteNumbers(m Model, card Card, probe core.ProbeResult) (total, used float64, util int, ok bool) {
	if card.HasLiveData {
		total = card.VRAMTotalGB
		used = 0
		if card.VRAMUsedGB != nil {
			used = *card.VRAMUsedGB
		}
		if card.UtilPct != nil {
			util = *card.UtilPct
		}
		return total, used, util, total > 0
	}
	if m.discreteCount() == 1 && card.Key == KeyGPU && probe.VramOK {
		return probe.VramTotalGB, probe.VramUsedGB, probe.VramUtilPct, true
	}
	return 0, 0, 0, false
}

// discreteCount 返回模型里的独显数量。
func (m Model) discreteCount() int {
	n := 0
	for _, c := range m.Cards {
		if !c.Integrated {
			n++
		}
	}
	return n
}

// slotUsed 统计某张卡上已有的租约数。
func slotUsed(leases []core.Lease, key string) int {
	used := 0
	for _, l := range leases {
		used += l.Resources[key]
	}
	return used
}

// ---------- /api/state 视图 ----------

// CardState 是 /api/state.gpuCards[] 的一项（以及 ledger.vramCards 的组成）。
type CardState struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Index 是 DXGI 枚举序号（-1 = 未知）。
	Index int `json:"index"`
	// VRAM 全为指针：null = 未知，0 = 真的是 0（核显的 used 恒为 null）。
	VRAMTotalGB *float64 `json:"vramTotalGB"`
	VRAMUsedGB  *float64 `json:"vramUsedGB"`
	VRAMFreeGB  *float64 `json:"vramFreeGB"`
	UtilPct     *int     `json:"utilPct"`
	// Capacity / Used 是「卡槽位」口径：每卡 capacity=1，Used 是租约数。
	Capacity int `json:"capacity"`
	Used     int `json:"used"`
	// Leases 是占用这张卡的任务 id（按租约顺序）。
	Leases []string `json:"leases"`
	// Source：nvidia-smi / dxgi / shared-budget。
	Source string `json:"source,omitempty"`
}

// CardsState 把卡模型 + 租约渲染成 /api/state.gpuCards。
func CardsState(m Model, leases []core.Lease) []CardState {
	out := make([]CardState, 0, len(m.Cards))
	for _, c := range m.Cards {
		cs := CardState{
			ID:       c.ID,
			Key:      c.Key,
			Name:     c.Name,
			Kind:     c.Kind,
			Index:    c.Index,
			Capacity: 1,
			Used:     slotUsed(leases, c.Key),
			Leases:   leaseTaskIDs(leases, c.Key),
		}
		total := c.VRAMTotalGB
		cs.VRAMTotalGB = float64Ptr(total)
		switch {
		case c.Integrated:
			// 核显：预算即可用上限；已用显存不可测。
			cs.VRAMFreeGB = float64Ptr(total)
			cs.Source = "shared-budget"
		case c.HasLiveData:
			if c.VRAMUsedGB != nil {
				used := *c.VRAMUsedGB
				cs.VRAMUsedGB = float64Ptr(used)
				free := total - used
				if free < 0 {
					free = 0
				}
				cs.VRAMFreeGB = float64Ptr(round1(free))
			}
			if c.UtilPct != nil {
				util := *c.UtilPct
				cs.UtilPct = &util
			}
			cs.Source = "nvidia-smi"
		default:
			// 有总显存（DXGI）但没有已用数据：只报总量，free/used 留 null。
			cs.Source = "dxgi"
			if c.UtilPct != nil {
				util := *c.UtilPct
				cs.UtilPct = &util
			}
		}
		out = append(out, cs)
	}
	return out
}

// leaseTaskIDs 返回占用某张卡的任务 id 列表。
func leaseTaskIDs(leases []core.Lease, key string) []string {
	out := []string{}
	for _, l := range leases {
		if l.Resources[key] > 0 {
			out = append(out, l.TaskID)
		}
	}
	return out
}

// float64Ptr 返回 v 的指针（JSON 里区分 null 与 0）。
func float64Ptr(v float64) *float64 { return &v }
