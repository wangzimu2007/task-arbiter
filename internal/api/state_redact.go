package api

import (
	"encoding/json"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// R2-31 / R3-V1 C3 / R3-V3 C16：对外（非受信桌面）的 /api/state 最小披露。
//
// 本机 HTTP 面向第三方消费者/MCP 时只给必要忙闲与拒绝解释：任务/租约/日历/登记表等
// 自由文本 title/label 及 *Title 别名（byTitle/taskTitle/occupantTitle…）统一脱敏；
// 硬件/设备事实（devices/gpuCards/cpuTopology）不回传原始值——统一为 {"redacted":true}，
// 便于 MCP/消费者区分“未披露”与“无硬件”（空数组才是无卡）。受信桌面
// （X-Arbiter-Client: desktop + 进程身份通过）仍拿到完整状态。
//
// batchId 是任务/租约的幂等协议键（非硬件设备标识），对外状态保留，供本机执行器按
// batchId 关联；调用方应只写入不含个人信息的业务 ID。
func redactStateForExternal(body map[string]any) {
	// StateSnapshot 里 tasks/leases/calendar 等是具体 Go 结构体切片（不是 []any），
	// 先经 JSON 转成通用 map/slice 再递归脱敏，最后回填 body（键集合不变）。
	raw, err := json.Marshal(body)
	if err != nil {
		return
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return
	}
	// registry[].name 是本机执行器（wrap-task 等）匹配登记项的稳定标识符，不是展示标题。
	// RedactTitlesDeep 会把与 title 同名的 name 一起替换成 [redacted]，导致非桌面请求
	// 查不到登记项、资源/时长/preapproved 全部退回兜底。这里只在脱敏前保存 name，脱敏后
	// 恢复它；title 与其他自由文本仍按原规则脱敏。
	registryNames := snapshotRegistryNames(generic)
	apibase.RedactTitlesDeep(generic)
	restoreRegistryNames(generic, registryNames)
	if _, ok := generic["devices"]; ok {
		generic["devices"] = map[string]any{"redacted": true}
	}
	if _, ok := generic["gpuCards"]; ok {
		// C16：不是空数组（空数组=确实没有卡）；{redacted:true}=外部未披露，MCP 可区分。
		generic["gpuCards"] = map[string]any{"redacted": true}
	}
	if _, ok := generic["cpuTopology"]; ok {
		generic["cpuTopology"] = map[string]any{"redacted": true}
	}
	for k := range body {
		delete(body, k)
	}
	for k, v := range generic {
		body[k] = v
	}
}

// snapshotRegistryNames 保存 /api/state 中 registry[].name 的原值（缺失项留空）。
func snapshotRegistryNames(generic map[string]any) []string {
	items, ok := generic["registry"].([]any)
	if !ok {
		return nil
	}
	names := make([]string, len(items))
	for i, item := range items {
		if m, ok := item.(map[string]any); ok {
			if s, ok := m["name"].(string); ok {
				names[i] = s
			}
		}
	}
	return names
}

// restoreRegistryNames 把脱敏时被误替换的 registry[].name 恢复为标识符原值。
func restoreRegistryNames(generic map[string]any, names []string) {
	items, ok := generic["registry"].([]any)
	if !ok || len(names) != len(items) {
		return
	}
	for i, item := range items {
		if m, ok := item.(map[string]any); ok {
			m["name"] = names[i]
		}
	}
}
