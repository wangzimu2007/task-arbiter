package main

// MCP 工具清单：把 task-arbiter 的 HTTP API 包成工具。
//
// 三条设计约束：
//  1. **全量暴露、不按档位隐藏**：档位只由后端拦截（403 结构化提示）。隐藏工具会让
//     模型误以为能力不存在，而真正该做的决定（要不要切档）应该在用户那一侧；
//  2. 每条描述都追加 safetyNote 的 3 条安全约束：数据进入模型上下文、写工具受档位
//     限制、preset_apply 只能由用户本轮明确要求触发（测试锁定）；
//  3. 输入 schema 只做简单的 object/properties/required 描述，执行前由 validateArgs
//     做基本类型/必填/枚举校验（错误走 JSON-RPC -32602，不要浪费一次 HTTP 往返）。

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// safetyNote 是每条工具描述都必须带的 3 条安全约束。
//
// 为什么写进工具描述而不是只写文档：MCP 客户端会把工具描述直接放进模型上下文，
// 模型是照着描述里的约束决定「这一步能不能自己做」的；只写在 docs 里模型看不到。
const safetyNote = "安全须知：① 本工具返回的数据会进入模型上下文，可能离开本机；" +
	"② 写工具受当前安全档位限制，被拦时会返回结构化 403（含 hint / suggested_preset / can_switch），" +
	"需先向用户确认，允许后再调 arbiter_preset_apply 切档并重试原操作一次；" +
	"③ arbiter_preset_apply 必须在用户本轮明确要求时才调用，不得自行升档。"

// tool 是一个 MCP 工具的定义与执行入口。
type tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	// Run 执行工具，返回工具结果文本 + isError。error 表示执行失败（协议层 -32602
	// 之外的运行期失败），由 server 转成 isError 结果。
	Run func(ctx context.Context, c *Client, args map[string]any) (string, bool, error)
}

// schema 构造 inputSchema：类型 object，properties 可为空 map（编码成 {} 而不是 null）。
func schema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		req := make([]string, len(required))
		copy(req, required)
		s["required"] = req
	}
	return s
}

// ---------- JSON Schema 属性构造器 ----------

func propString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// propEnum 是带 enum 的字符串属性（枚举值是稳定 slug，不接受中文别名）。
func propEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

func propInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

// propIntRange 是带取值范围的整数属性。
func propIntRange(desc string, min, max int) map[string]any {
	p := propInt(desc)
	p["minimum"] = min
	p["maximum"] = max
	return p
}

func propNumber(desc string) map[string]any {
	return map[string]any{"type": "number", "description": desc}
}

func propBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func propStringArray(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "string"},
	}
}

// withSafety 在描述后追加统一安全须知（换行分隔，便于客户端展示）。
func withSafety(desc string) string {
	return desc + "\n" + safetyNote
}

// ---------- 工具定义 ----------

// tools 是全部工具（顺序即 tools/list 的顺序）。
//
// 顺序约定（T56 起）：**旧工具的 15 个位置一律不动**（客户端可能按顺序做展示/对拍），
// v2 新增工具追加在末尾 —— 先只读、后写。
//
// 读工具（GET）：health / state / history / foreign_list / settings_get / lan_info /
// presets_list，以及 T56 追加的 metrics / audit_verify / cpu_topology / devices /
// gpu_cards / schedule_forecast / rules_list / dag；
// 写工具（POST）：tasks_create / acquire / release / approve / reset_task /
// foreign_register / settings_set / preset_apply，以及 T56 追加的 rules_run / notify_test。
var tools = []tool{
	{
		Name: "arbiter_health",
		Description: withSafety("探活 task-arbiter 服务（GET /api/health）：返回 ok / pid / " +
			"stateReadable / version。用于确认服务在跑、地址可达；其它工具报连接失败时先调它复检。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequest(ctx, http.MethodGet, "/api/health", nil, nil)
		},
	},
	{
		Name: "arbiter_state",
		Description: withSafety("读取全量状态快照（GET /api/state）：now / mode / 当前课表与保留段 / " +
			"任务 / 租约 / 待批准 / 资源账本 ledger / settings 等。数据量较大，只在需要做调度决策时调用；" +
			"只要设置请用 arbiter_settings_get，只要安全档位请用 arbiter_presets_list。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequest(ctx, http.MethodGet, "/api/state", nil, nil)
		},
	},
	{
		Name: "arbiter_tasks_create",
		Description: withSafety("创建任务（POST /api/tasks），返回 {\"ok\":true,\"task\":{…}}，" +
			"task.status 为 approved 或 pending、task.reason 说明原因。标题含「签到」会被识别成签到类；" +
			"resources 必须给出占用的资源（foreground / gpu / cpu / network 的子集），" +
			"kind 决定默认资源预算（image/video/game/signin/file/verify…）。这是写操作。"),
		InputSchema: schema(map[string]any{
			"title":       propString("任务标题；含「签到」会被识别成签到类（永不拦截）"),
			"resources":   propStringArray("占用的资源，foreground / gpu / cpu / network 的子集；前台任务在保留时段需要批准"),
			"durationMin": propIntRange("预估耗时（分钟），默认 30", 0, 10080),
			"manual":      propBool("手动任务：永远 approved、不受保留时段限制（用户当场发起时用）"),
			"kind":        propEnum("任务类别，决定默认资源预算", "image", "video", "game", "signin", "file", "verify"),
			"priority":    propEnum("优先级，默认 P2；影响让路判定", "P0", "P1", "P2", "P3"),
			"preapproved": propBool("预批准（只对后台任务有效：resources 不含 foreground）"),
			"vramGB":      propNumber("显式覆盖 kind 的默认显存预算（GB）"),
			"ramGB":       propNumber("显式覆盖 kind 的默认内存预算（GB）"),
		}, "title", "resources"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			body := pickArgs(args, "title", "resources", "durationMin", "manual",
				"kind", "priority", "preapproved", "vramGB", "ramGB")
			return c.toolRequest(ctx, http.MethodPost, "/api/tasks", nil, body)
		},
	},
	{
		Name: "arbiter_acquire",
		Description: withSafety("为已批准任务拿资源租约（POST /api/acquire）。成功返回 lease 与 " +
			"tookDebts；失败返回 409 与确定性错误码（not approved / reserved_now / signin_window / " +
			"resource_busy / blocked_by_non_yieldable 等，等多久都不会变，**不要循环重试**）。" +
			"拿不到租约就不要启动实际任务；拿到后必须在结束时 release。这是写操作。"),
		InputSchema: schema(map[string]any{
			"id":     propString("任务 id（task-xxx）"),
			"ttlMin": propIntRange("租约时长（分钟），1–240", 1, 240),
			"pid":    propInt("持有进程 PID：进程还活着时其它任务不会抢槽"),
		}, "id"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			body := pickArgs(args, "id", "ttlMin", "pid")
			return c.toolRequest(ctx, http.MethodPost, "/api/acquire", nil, body)
		},
	},
	{
		Name: "arbiter_release",
		Description: withSafety("释放任务租约（POST /api/release），必须在任务结束时调用" +
			"（成功、失败、提前跑完都要放；比预估早跑完也要立刻释放，TTL 只是兜底）。幂等；" +
			"result=signed 且任务是签到类时会自动标记该签到窗口已完成。这是写操作。"),
		InputSchema: schema(map[string]any{
			"taskId":  propString("任务 id（task-xxx）"),
			"leaseId": propString("租约 id（lease-xxx），不传则按任务释放"),
			"result":  propEnum("任务结果", "ok", "signed", "failed"),
		}, "taskId"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			body := pickArgs(args, "taskId", "leaseId", "result")
			return c.toolRequest(ctx, http.MethodPost, "/api/release", nil, body)
		},
	},
	{
		Name: "arbiter_approve",
		Description: withSafety("批准一个待批准任务（POST /api/approve），把 pending 改成 approved 并记录 " +
			"approvedAt。保留时段内「60 分钟内批准过」的任务仍可 acquire。这是写操作，等于用户授权开始占用资源，只在用户明确同意时调。"),
		InputSchema: schema(map[string]any{
			"id": propString("任务 id（task-xxx）"),
		}, "id"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			return c.toolRequest(ctx, http.MethodPost, "/api/approve", nil, pickArgs(args, "id"))
		},
	},
	{
		Name: "arbiter_reset_task",
		Description: withSafety("把失败任务重置回队列（POST /api/tasks/{id}/reset）：按 v2 批准规则" +
			"重新判定（manual / 签到 / 预批准 / 非保留时段 → approved；保留时段 → pending 等批准），" +
			"清空 failureReason / attempts / nextRetryAt / needsManual / reportedFailure，写 task_reset 审计。" +
			"接受 failed，或 done+reportedFailure（普通 release=failed 的报告失败）；普通 done 仍 400，" +
			"不存在 404；**不会**级联重置依赖它的任务。这是在用户明确要求重跑时使用的写操作。"),
		InputSchema: schema(map[string]any{
			"id": propString("任务 id（task-xxx）"),
		}, "id"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			id, _ := args["id"].(string)
			path := "/api/tasks/" + url.PathEscape(strings.TrimSpace(id)) + "/reset"
			return c.toolRequest(ctx, http.MethodPost, path, nil, nil)
		},
	},
	{
		Name: "arbiter_history",
		Description: withSafety("读取最近实测耗时记录（GET /api/history?limit=N）：items / total / " +
			"retentionDays。limit 缺省 200，上限 1000。用于按历史耗时估算新任务的 durationMin。"),
		InputSchema: schema(map[string]any{
			"limit": propIntRange("返回条数（缺省 200，上限 1000）", 0, 1000),
		}),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			var q url.Values
			if n, ok := intArg(args, "limit"); ok {
				q = url.Values{"limit": []string{strconv.Itoa(n)}}
			}
			return c.toolRequest(ctx, http.MethodGet, "/api/history", q, nil)
		},
	},
	{
		Name: "arbiter_foreign_list",
		Description: withSafety("列出疑似未登记的外部自动化进程（GET /api/foreign-processes，启发式提示，" +
			"不会结束任何进程）。用于回答「现在还有什么在占资源」。只读。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequest(ctx, http.MethodGet, "/api/foreign-processes", nil, nil)
		},
	},
	{
		Name: "arbiter_foreign_register",
		Description: withSafety("把一个正在运行的外部自动化进程登记进任务登记表" +
			"（POST /api/foreign-processes/register，body {pid}）。登记 ≠ 开始调度：只是让 arbiter 知道" +
			"这个自动化存在，预批准保持 false。这是写操作。"),
		InputSchema: schema(map[string]any{
			"pid": propInt("要登记的进程 PID（必须是正在运行的进程）"),
		}, "pid"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			// pid 必填且必须是正整数，已由 validateArgs 按 schema 校验。
			return c.toolRequest(ctx, http.MethodPost, "/api/foreign-processes/register", nil, pickArgs(args, "pid"))
		},
	},
	{
		Name: "arbiter_settings_get",
		Description: withSafety("读取当前设置（通过 GET /api/state 提取 settings 字段；服务没有独立的 " +
			"GET /api/settings）：aiAccessMode / localAuthRequired / lanAccess / lanPort / termStart / " +
			"历史留存 / 外部检测开关等。**敏感字段已脱敏**：notifyWechatURL 不返回，只给 " +
			"notifyWechatConfigured / notifyWechatHint（末尾 4 位），读回值不能用于回填或 diff。" +
			"只要安全档位请用 arbiter_presets_list。只读。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.stateSettings(ctx)
		},
	},
	{
		Name: "arbiter_settings_set",
		Description: withSafety("修改设置（POST /api/settings），只改传入的字段，返回新设置与 restartRequired。" +
			"aiAccessMode / localAuthRequired 改完立即生效；lanAccess / lanPort / servicePort 需要重启服务。" +
			"**切换安全档位请优先用 arbiter_preset_apply**（一次设置三个相关开关），不要用本工具拼 access 三元组。" +
			"这是写操作，至少传一个字段。"),
		InputSchema: schema(map[string]any{
			"termStart":            propString("学期开始日（YYYY-MM-DD，第 1 周周一）"),
			"defaultBufferBefore":  propIntRange("课表前默认缓冲（分钟）", 0, 240),
			"defaultBufferAfter":   propIntRange("课表后默认缓冲（分钟）", 0, 240),
			"historyRetentionDays": propIntRange("历史留存天数，0=一直留存", 0, 3650),
			"aiAccessMode":         propEnum("AI 访问模式（更推荐用 arbiter_preset_apply）", "", "readwrite", "readonly", "off"),
			"localAuthRequired":    propBool("严格模式：本机请求也要令牌（立即生效）"),
			"lanAccess":            propBool("开放局域网访问（需重启服务）"),
			"lanPort":              propIntRange("局域网端口，0=跟随服务端口（需重启）", 0, 65535),
			"servicePort":          propIntRange("首选服务端口，0=自动（需重启）", 0, 65535),
			"foreignScanEnabled":   propBool("外部占用检测开关"),
			"foreignScanUnknown":   propBool("同时列出高占用未知进程"),
			"ignoredProcesses":     propStringArray("永久忽略的进程名列表（最多 200 条）"),
		}),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			body := pickArgs(args, "termStart", "defaultBufferBefore", "defaultBufferAfter",
				"historyRetentionDays", "aiAccessMode", "localAuthRequired", "lanAccess",
				"lanPort", "servicePort", "foreignScanEnabled", "foreignScanUnknown", "ignoredProcesses")
			if len(body) == 0 {
				return "", true, fmt.Errorf("arbiter_settings_set 至少需要传一个要修改的字段")
			}
			return c.toolRequest(ctx, http.MethodPost, "/api/settings", nil, body)
		},
	},
	{
		Name: "arbiter_lan_info",
		Description: withSafety("读取局域网接入信息（GET /api/lan-info）：lanAccess / lanPort / urls / " +
			"configured。**T36 起响应不再含令牌明文**（默认不回读是防泄漏的止血：令牌不该进入模型上下文）；" +
			"configured 只表示令牌是否已生成。确需令牌值时由用户在本机桌面端显式回读" +
			"（POST /api/lan-token/reveal，本工具不提供）。仅本机可调。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			// T56：服务端 T36 起已不回令牌明文；这里再递归剥一层 token/密码类字段，
			// 部署滞后（旧服务仍回原值）时也保证密钥不进入模型上下文（同 settings_get）。
			return c.toolRequestScrubbed(ctx, http.MethodGet, "/api/lan-info", nil, nil, dropSecrets)
		},
	},
	{
		Name: "arbiter_presets_list",
		Description: withSafety("列出 5 档安全预设与当前档位（GET /api/security/presets）：offline / " +
			"local-readonly / local-write / lan-readonly / lan-write，含每档风险说明与当前 settings 三元组。" +
			"只读；被 403 拦截后先用它确认「现在哪一档、建议切哪一档」。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequest(ctx, http.MethodGet, "/api/security/presets", nil, nil)
		},
	},
	{
		Name: "arbiter_preset_apply",
		Description: withSafety("切换安全档位（POST /api/security/preset，body {name, confirm}）。" +
			"⚠️ 这会改变访问边界：local-write 会放开本机写；lan-readonly / lan-write 还会向局域网开放" +
			"（凭令牌可读写）；offline 是本机也要令牌的全禁档。**必须在用户本轮明确要求后才能调用**，" +
			"不得为了完成其它任务自行升档；用户拒绝就停止，不要换个档位再试。" +
			"offline / lan-readonly / lan-write 必须 confirm=true；成功后写审计事件。仅本机可调，" +
			"且本工具不受当前档位限制（它是逃生口）。"),
		InputSchema: schema(map[string]any{
			"name":    propEnum("目标档位", "offline", "local-readonly", "local-write", "lan-readonly", "lan-write"),
			"confirm": propBool("明确确认：offline / lan-readonly / lan-write 会改变访问边界，必须 true"),
		}, "name", "confirm"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			body := pickArgs(args, "name", "confirm")
			// confirm 必须显式为 bool：false 是合法值（服务端会回 400 confirm_required），
			// 不能因为 "没传" 而悄悄补 true —— 那是替用户确认了边界变更。
			if _, ok := body["confirm"]; !ok {
				return "", true, fmt.Errorf("缺少必填参数 \"confirm\"（必须显式传 true/false）")
			}
			return c.toolRequest(ctx, http.MethodPost, "/api/security/preset", nil, body)
		},
	},

	// ---------- T56：v2 新增能力的只读工具 ----------
	{
		Name: "arbiter_metrics",
		Description: withSafety("读取一屏健康/版本/构建/计数器快照（GET /api/metrics，T71）：build / " +
			"process（pid/startedAt/uptimeSec）/ stateReadable / dbHealthy / counters（任务按状态计数、" +
			"租约/待批准/过期租约、通知发送统计、备份成败、审计链状态、dbBytes/logBytes/goroutine 数）。" +
			"**只读排障端点**，响应不含 token / 渠道密钥 / 本机绝对路径；MCP 侧还会再剥一层密钥与路径字段兜底。" +
			"要任务/课表明细请用 arbiter_state。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequestScrubbed(ctx, http.MethodGet, "/api/metrics", nil, nil, dropSecretsPaths)
		},
	},
	{
		Name: "arbiter_audit_verify",
		Description: withSafety("校验审计哈希链（GET /api/audit/verify，T51）：链完整返回 " +
			`{"ok":true,"total":N}` + "；链被破坏返回 " +
			`{"ok":false,"badIndex":i,"reason":"…"}` + "（ok=false 是" +
			"**校验结论**，HTTP 仍是 200，不是请求错误）。**只回结论，不回事件内容与哈希原值**：" +
			"MCP 只透传 ok / badIndex / reason / total 四个字段，即便服务端部署滞后多回了字段也不会进入上下文。" +
			"要读审计内容请让用户在桌面端查看（本工具不开读取旁路）。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			text, isError, err := c.toolRequest(ctx, http.MethodGet, "/api/audit/verify", nil, nil)
			if err != nil || isError {
				return text, isError, err
			}
			return pickFields(text, "ok", "badIndex", "reason", "total"), false, nil
		},
	},
	{
		Name: "arbiter_cpu_topology",
		Description: withSafety("读取 CPU 拓扑事实与放置建议示例（GET /api/state → cpuTopology，T46）：" +
			"logicalCores / physicalCores / groupCount / groups / hasSmt / hasEfficiencyClasses / " +
			"allowedMask / detectedBy / strategy / reservedCores / reservedThreads / affinityAuto / " +
			"utilSource / cores[]（每核 index/group/physId/class/siblings/usable/reserved/excludedReason/" +
			"utilPctAvg30s）/ placement（当前策略的示例建议）。**只读事实与建议**：" +
			"不设置亲和性、不参与准入；只取 cpuTopology 一个字段，不会把整份 state 推进上下文。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.stateField(ctx, "cpuTopology")
		},
	},
	{
		Name: "arbiter_devices",
		Description: withSafety("读取设备事实快照（GET /api/devices，T48）：gpus / disks / power / network / " +
			"session / virtualization / security / audio / warnings。每类带 available/known 标记，" +
			"拿不到就是「不可用」，不伪造 0。**MCP 侧剥离磁盘卷根 path 字段**（要盘符看 letter、要容量看 " +
			"totalBytes/freeBytes），不让本机路径进入模型上下文；其余事实原样。纯展示与告警，不参与准入。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequestScrubbed(ctx, http.MethodGet, "/api/devices", nil, nil, dropPaths)
		},
	},
	{
		Name: "arbiter_gpu_cards",
		Description: withSafety("读取 GPU 卡事实与按卡占用（GET /api/state → gpuCards，T49）：每张卡 " +
			"id/key/name/kind/index/vramTotalGB/vramUsedGB/vramFreeGB/utilPct/capacity/used/leases[]。" +
			"单卡机器也返回（只读事实）；只取 gpuCards 一个字段，不会把整份 state 推进上下文；不改准入。" +
			"要看完整设备矩阵用 arbiter_devices，要全量状态用 arbiter_state。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.stateField(ctx, "gpuCards")
		},
	},
	{
		Name: "arbiter_schedule_forecast",
		Description: withSafety("读取两层排期预测（GET /api/schedule/forecast?days=N，T88）：fixed[] 是" +
			"已经写进配置/课表/规则、时间确定的事实；projected[] 是按优先级 + DAG 拓扑 + 资源槽位 + 可用窗口" +
			"推演出的预计起止；另有 windows[] / conflicts[] / summary{}。days 缺省 7（1..30）。" +
			"**只读、不自动排期**：estimatedStart 只是预测，不会建任务、拿租约或改课表。" +
			"单任务耗时建议用 arbiter_history，完整依赖图用 arbiter_dag。"),
		InputSchema: schema(map[string]any{
			"days": propIntRange("预测窗口天数（缺省 7，1..30）", 1, 30),
		}),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			var q url.Values
			if n, ok := intArg(args, "days"); ok {
				q = url.Values{"days": []string{strconv.Itoa(n)}}
			}
			// 预测内容来自任务/课表事实，正常没有密钥或路径；仍走统一脱敏层做纵深防御。
			return c.toolRequestScrubbed(ctx, http.MethodGet, "/api/schedule/forecast", q, nil, dropSecretsPaths)
		},
	},
	{
		Name: "arbiter_rules_list",
		Description: withSafety("列出规则引擎的全部规则（GET /api/rules，T24）：rules[]（id/name/enabled/" +
			"trigger/conditions/action/cooldownSeconds/priority/lastFiredAt/fireCount）+ count + now + " +
			"meta（可配置范围、触发/动作/运算符枚举）。**只读**；MCP 侧递归剥掉 token/密码/路径类字段兜底。" +
			"要立即推进一轮规则评估（可能建任务/发通知，有副作用）用 arbiter_rules_run。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequestScrubbed(ctx, http.MethodGet, "/api/rules", nil, nil, dropSecretsPaths)
		},
	},
	{
		Name: "arbiter_dag",
		Description: withSafety("读取任务队列 DAG 状态快照（GET /api/dag，T24）：nodes[]（id/title/status/" +
			"kind/dependsOn/waitingOn/failedDeps/ready/state/attempts/maxAttempts/nextRetryAt）、edges[]、" +
			"稳定拓扑序 order[]、running / maxConcurrent、cycles[]（脏数据环）、failed[]，以及 now / " +
			"concurrencyLimited。**只读**，不推进任何状态；要单任务详情用 arbiter_state。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequestScrubbed(ctx, http.MethodGet, "/api/dag", nil, nil, dropSecrets)
		},
	},

	// ---------- T56：v2 新增能力的写工具 ----------
	{
		Name: "arbiter_rules_run",
		Description: withSafety("立即推进一轮规则引擎（POST /api/rules/run，T24；不依赖 60s ticker）：" +
			"返回 changed / fired[] / rules[]，并写 rules_run 审计。这是**写操作**——规则动作可能建任务、" +
			"发通知、暂停/恢复规则或让路，产生实际副作用；只在用户明确要求「立刻评估一轮规则」时调用，" +
			"不要为了探测状态而调（探测用 arbiter_rules_list）。"),
		InputSchema: schema(nil),
		Run: func(ctx context.Context, c *Client, _ map[string]any) (string, bool, error) {
			return c.toolRequest(ctx, http.MethodPost, "/api/rules/run", nil, nil)
		},
	},
	{
		Name: "arbiter_notify_test",
		Description: withSafety("向指定通知渠道发一条测试消息（POST /api/notify/channels/{id}/test，T42）。" +
			"⚠️ 该端点要求**桌面身份 + capability**（T42/T52）：MCP 按设计不发送 X-Arbiter-Client: desktop，" +
			"所以标准部署下必然返回结构化 403（desktop_capability_required / desktop_identity_mismatch），" +
			"**重试不会成功**；请让用户在桌面端设置里点「测试发送」。渠道 id 也只能由用户从桌面端提供" +
			"（渠道列表同样是桌面端点，MCP 读不到）。测试发送是**对外动作**（真的会推到微信/邮件/webhook），" +
			"只在用户明确要求时调用。"),
		InputSchema: schema(map[string]any{
			"id": propString("通知渠道 id（由用户从桌面端提供；如 ch_xxx）"),
		}, "id"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			id, _ := args["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				return "", true, fmt.Errorf("参数 \"id\" 不能为空（渠道 id 由用户从桌面端提供）")
			}
			path := "/api/notify/channels/" + url.PathEscape(id) + "/test"
			return c.toolRequest(ctx, http.MethodPost, path, nil, nil)
		},
	},
	{
		Name: "arbiter_task_feedback",
		Description: withSafety("查询任务失败/通知反馈（GET /api/tasks/{id}/notify-feedback，C）：" +
			"返回 task.status/failureReason/reportedFailure/lastResult 与按 taskId 过滤的通知记录摘要" +
			"（时间/来源/状态/渠道/错误码，不含正文/密钥）。只读、仅本机；自动化发起方用 taskId 查" +
			"「这次任务到底失败没有、通知发了没」。"),
		InputSchema: schema(map[string]any{
			"taskId": propString("任务 id（建任务时返回的 id）"),
			"limit":  propIntRange("返回通知记录条数（1..100，默认 50）", 1, 100),
		}, "taskId"),
		Run: func(ctx context.Context, c *Client, args map[string]any) (string, bool, error) {
			id, _ := args["taskId"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				return "", true, fmt.Errorf("参数 \"taskId\" 不能为空")
			}
			q := url.Values{}
			if n, ok := intArg(args, "limit"); ok {
				q.Set("limit", strconv.Itoa(n))
			}
			path := "/api/tasks/" + url.PathEscape(id) + "/notify-feedback"
			if len(q) > 0 {
				path += "?" + q.Encode()
			}
			return c.toolRequest(ctx, http.MethodGet, path, nil, nil)
		},
	},
}

// toolList 返回 tools/list 的 tools 数组（顺序 = 定义顺序）。
func toolList() []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		})
	}
	return out
}

// toolByName 按名字找工具。
func toolByName(name string) (tool, bool) {
	for _, t := range tools {
		if t.Name == name {
			return t, true
		}
	}
	return tool{}, false
}

// pickArgs 从 arguments 里挑出指定字段组成请求体；缺省/显式 null 的字段不出现。
//
// 不直接透传整个 arguments：多余字段（模型幻觉出来的）不该被悄悄写进请求体。
func pickArgs(args map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := args[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

// ---------- 参数校验 ----------

// validateArgs 按 inputSchema 校验 arguments：必填、类型、enum、整数范围。
//
// 校验失败返回给模型看的中文错误，由 tools/call 转成 JSON-RPC -32602（协议层错误），
// 不浪费一次 HTTP 往返。只覆盖本文件用到的 schema 子集（够用即可，不引入 schema 库）。
func validateArgs(inputSchema map[string]any, args map[string]any) error {
	props := map[string]any{}
	if p, ok := inputSchema["properties"].(map[string]any); ok {
		props = p
	}
	for _, name := range toStrings(inputSchema["required"]) {
		if v, ok := args[name]; !ok || v == nil {
			return fmt.Errorf("缺少必填参数 %q", name)
		}
	}
	for name, raw := range props {
		v, ok := args[name]
		if !ok || v == nil {
			continue
		}
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if err := validateValue(name, p, v); err != nil {
			return err
		}
	}
	return nil
}

// toStrings 把 schema 里的 required / enum 统一成 []string（兼容 []string 与 []any）。
func toStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// validateValue 校验单个参数值（只认 JSON Schema 的 type/enum/minimum/maximum/items）。
func validateValue(name string, prop map[string]any, v any) error {
	typ, _ := prop["type"].(string)
	switch typ {
	case "string":
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("参数 %q 必须是字符串", name)
		}
		if enum := toStrings(prop["enum"]); len(enum) > 0 {
			for _, e := range enum {
				if e == s {
					return nil
				}
			}
			return fmt.Errorf("参数 %q 取值必须是 %s 之一，收到 %q", name, strings.Join(enum, " / "), s)
		}
	case "integer":
		n, ok := toFloat(v)
		if !ok || n != math.Trunc(n) {
			return fmt.Errorf("参数 %q 必须是整数", name)
		}
		if min, ok := toFloat(prop["minimum"]); ok && n < min {
			return fmt.Errorf("参数 %q 不能小于 %v", name, min)
		}
		if max, ok := toFloat(prop["maximum"]); ok && n > max {
			return fmt.Errorf("参数 %q 不能大于 %v", name, max)
		}
	case "number":
		if _, ok := toFloat(v); !ok {
			return fmt.Errorf("参数 %q 必须是数字", name)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("参数 %q 必须是布尔值", name)
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			// 测试/内部调用可能直接给 []string，两种都接受。
			if _, ok2 := v.([]string); !ok2 {
				return fmt.Errorf("参数 %q 必须是数组", name)
			}
			return nil
		}
		if items, ok := prop["items"].(map[string]any); ok {
			for i, item := range arr {
				if err := validateValue(fmt.Sprintf("%s[%d]", name, i), items, item); err != nil {
					return err
				}
			}
		}
	case "object":
		if _, ok := v.(map[string]any); !ok {
			return fmt.Errorf("参数 %q 必须是对象", name)
		}
	}
	return nil
}

// toFloat 把 JSON 解码出来的数字（float64）或测试直接给的整数统一成 float64。
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}

// intArg 取整数参数（缺省返回 false）。
func intArg(args map[string]any, key string) (int, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false
	}
	n, ok := toFloat(v)
	if !ok || n != math.Trunc(n) {
		return 0, false
	}
	return int(n), true
}
