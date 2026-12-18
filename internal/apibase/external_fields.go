package apibase

import "encoding/json"

// R3-V4 / C16：外部调用者（非受信桌面）的字段白名单。
//
// C1 R3-V3 复审 §3 C16：/api/yield 仍回传请求对象、/api/renew 回传租约，结合
// preempt 的 byTitle 等字段标题仍可能可见。仅靠“遮蔽 title 键”不够——外部接入前
// 应按调用者给出明确字段白名单，只回传协议必需的、无自由文本的字段；受信桌面保留
// 完整响应。白名单 + RedactingResponseWriter 双层：白名单先裁剪，脱敏器兜底。
//
// 外部调用者（wrap-task 等脚本/本机第三方）实际消费的字段：
//   - GET  /api/yield  ：yield / timedOut / retryAfterSec / deadline；
//                         request 只保留 by（任务 ID）/ at / deadline，不含 byTitle。
//   - POST /api/yield  ：ok / preempted / requeueAt；task/interrupt 仅保留无自由文本字段。
//   - POST /api/renew  ：ok / batchId / hold；lease 仅保留 id/taskId/batchId/startedAt/
//                         expiresAt/expired/renews，不含 title/yieldRequested/processReport。

// toMap 把结构体/指针（*core.Lease、*core.Task、*preempt.InterruptSnapshot 等）按 JSON
// 字段名转成 map，供白名单裁剪；已是 map 的直接返回。这样 handler 里 body 存结构体指针
// 也能统一走白名单（仍只输出白名单字段）。
func toMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func pickFields(src map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := src[k]; ok {
			out[k] = v
		}
	}
	return out
}

// YieldStatusForExternal 对 GET /api/yield 的外部响应做字段白名单。
func YieldStatusForExternal(body map[string]any) map[string]any {
	out := pickFields(body, "yield", "timedOut", "retryAfterSec", "deadline")
	if req := toMap(body["request"]); req != nil {
		out["request"] = pickFields(req, "by", "at", "deadline")
	}
	return out
}

// YieldAckForExternal 对 POST /api/yield（持有者到安全点）的外部响应做字段白名单。
func YieldAckForExternal(body map[string]any) map[string]any {
	out := pickFields(body, "ok", "preempted", "requeueAt")
	if t := toMap(body["task"]); t != nil {
		out["task"] = pickFields(t, "id", "status", "kind", "priority", "requeueAt", "preemptedAt", "preemptCount", "manual", "resources")
	}
	if intr := toMap(body["interrupt"]); intr != nil {
		out["interrupt"] = pickFields(intr, "at", "leaseId", "requeueAt", "resources", "statusBefore", "taskId")
	}
	return out
}

// RenewForExternal 对 POST /api/renew 的外部响应做字段白名单。
func RenewForExternal(body map[string]any) map[string]any {
	out := pickFields(body, "ok", "batchId", "hold")
	if l := toMap(body["lease"]); l != nil {
		out["lease"] = pickFields(l, "id", "taskId", "batchId", "startedAt", "expiresAt", "expired", "renews")
	}
	return out
}
