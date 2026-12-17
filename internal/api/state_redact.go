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
	apibase.RedactTitlesDeep(generic)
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
