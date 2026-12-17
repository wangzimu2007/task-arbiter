package api

import "encoding/json"

// R2-31 / R3-V1 C3：对外（非受信桌面）的 /api/state 最小披露。
//
// 本机 HTTP 面向第三方消费者/MCP 时只给必要忙闲与拒绝解释：任务/租约/日历/登记表等
// 自由文本 title/label 统一脱敏；硬件/设备事实（devices/gpuCards/cpuTopology）不回传原始值。
// 受信桌面（X-Arbiter-Client: desktop）仍拿到完整状态；窗口标题完整事实由受信桌面经
// /api/foreground 读取（见 apibase.ServeForeground 的桌面 capability 闸门）。
//
// 注意：batchId 是任务/租约的幂等协议键（非硬件设备标识），对外状态仍保留，供本机
// 执行器按 batchId 关联；硬件设备标识经 devices/gpuCards/cpuTopology 脱敏。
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
	redactTitlesDeep(generic)
	if _, ok := generic["devices"]; ok {
		generic["devices"] = map[string]any{"redacted": true}
	}
	if _, ok := generic["gpuCards"]; ok {
		generic["gpuCards"] = []any{}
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

// redactTitlesDeep 递归把 title/label 值替换为 [redacted]；原地修改 map/slice。
func redactTitlesDeep(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if k == "title" || k == "label" {
				x[k] = "[redacted]"
				continue
			}
			redactTitlesDeep(val)
		}
	case []any:
		for i := range x {
			redactTitlesDeep(x[i])
		}
	}
}
