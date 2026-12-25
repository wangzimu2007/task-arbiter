package tasks

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/gpucards"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// ---------- 请求体 ----------

// resourceArg 同时接受两种 v1 见过的写法：
//
//	["foreground","gpu"]        —— wrap-task.ps1 从登记表直接拿的就是数组
//	{"foreground":1,"gpu":1}    —— A/B 与手工调用用对象
//
// v1 的 Python 两种都吃；v2 之前只吃对象，导致 wrap-task 收到 400 后 fail-open。
type resourceArg map[string]int

func (r *resourceArg) UnmarshalJSON(b []byte) error {
	var arr []string
	if err := json.Unmarshal(b, &arr); err == nil {
		m := make(map[string]int, len(arr))
		for _, k := range arr {
			m[k] = 1
		}
		*r = m
		return nil
	}
	var obj map[string]int
	if err := json.Unmarshal(b, &obj); err == nil {
		*r = obj
		return nil
	}
	return fmt.Errorf("resources 必须是字符串数组或 {资源:数量} 对象")
}

type taskReq struct {
	Title       string      `json:"title"`
	Resources   resourceArg `json:"resources"`
	DurationMin *int        `json:"durationMin"`
	Manual      bool        `json:"manual"`
	Preapproved bool        `json:"preapproved"`
	Kind        string      `json:"kind"`
	Priority    string      `json:"priority"`
	// runtime batch 元数据；batchId 非空时 create/acquire 幂等。
	BatchID        string   `json:"batchId"`
	OnBehalfOf     string   `json:"onBehalfOf"`
	MaxConcurrent  int      `json:"maxConcurrent"`
	EstimatedItems int      `json:"estimatedItems"`
	VramGB         *float64 `json:"vramGB"`
	RamGB          *float64 `json:"ramGB"`
	// ExclusiveGPU：整卡独占（本地 LLM/媒体重任务）。只影响资源准入，不豁免批准。
	ExclusiveGPU bool `json:"exclusiveGpu"`
	// U3：短时用户授权 grant；只有桌面签发的 grant 能免逐条批准。
	GrantID string `json:"grantId"`
	// P2：多模块 authorizationDetails[] 消费范围（可选；旧调用不传保持旧行为）。
	Module string `json:"module"`
	Action string `json:"action"`
	// CARD-A Phase1/2：可选 network 等级与速率预算。
	NetworkClass string  `json:"networkClass"`
	NetworkKBps  float64 `json:"networkKBps"`
	// ---- T24 任务队列 DAG：依赖与重试策略（都是可选项，不传行为与之前一致）----
	// DependsOn 是前驱任务 id 列表：全部 done 之后才允许 acquire；防环在写入口校验。
	DependsOn []string `json:"dependsOn"`
	// MaxAttempts 是含首次的尝试次数：0/1 = 不重试（v1 语义），2..20 = 失败自动重排。
	MaxAttempts *int `json:"maxAttempts"`
	// RetryDelaySec 是失败后重新排队的延迟秒数（0 = 默认 60）。
	RetryDelaySec *int `json:"retryDelaySec"`
	// 内部：允许预置 id（对拍/测试用，不对外暴露）
	ID string `json:"-"`
}

// validateResourceGB 校验请求里显式声明的 vramGB / ramGB 取值范围（T77）。
//
// 为什么必须在入口拦：core.Admit 的显存判定是 `need.VramGB > 0` 才比较、内存判定是
// `realRam < need.RamGB+headroom`；传负值会让这两处比较整段失去意义（传 -1 等于
// 绕过显存/内存闸门）。nil 表示请求没带这个字段（沿用 kind 默认预算，合法）；
// 0 合法，表示该任务显式不需要这类资源。
func validateResourceGB(name string, v *float64) error {
	if v == nil {
		return nil
	}
	x := *v
	switch {
	case math.IsNaN(x) || math.IsInf(x, 0):
		return fmt.Errorf("%s 必须是有限数值（实际 %v）", name, x)
	case x < 0:
		return fmt.Errorf("%s 不能为负（实际 %g）：负值会让资源闸门失效", name, x)
	case x > core.MaxTaskResourceGB:
		return fmt.Errorf("%s 不能超过 %d GB（实际 %g）", name, core.MaxTaskResourceGB, x)
	}
	return nil
}

// runtimeBatchMissingVram 判断一个 runtime-batch 的 GPU 任务是否未声明显存峰值。
// runtime-batch 由 C-core 媒体作业提交；Admit 只在 VramGB>0 时比较显存余量，
// 所以 GPU runtime-batch 必须显式带 vramGB（job 的真实峰值），不能缺省为 0。
func runtimeBatchMissingVram(kind string, resources map[string]int, vramGB *float64) bool {
	if !strings.EqualFold(strings.TrimSpace(kind), "runtime-batch") {
		return false
	}
	if vramGB != nil && *vramGB > 0 {
		return false
	}
	for k, n := range resources {
		if n > 0 && strings.HasPrefix(strings.ToLower(k), "gpu") {
			return true
		}
	}
	return false
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	var req taskReq
	if !s.Decode(w, r, &req) {
		return
	}
	req.Module = strings.TrimSpace(req.Module)
	req.Action = strings.TrimSpace(req.Action)
	if (req.Module == "") != (req.Action == "") {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "module/action 必须同时提供"))
		return
	}
	if len(req.Module) > 64 || len(req.Action) > 64 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "module/action 最长 64 字符"))
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填"))
		return
	}
	batchID := strings.TrimSpace(req.BatchID)
	onBehalfOf := strings.TrimSpace(req.OnBehalfOf)
	if len(batchID) > 128 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "batchId 最长 128 字符"))
		return
	}
	if len(onBehalfOf) > 256 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "onBehalfOf 最长 256 字符"))
		return
	}
	if req.MaxConcurrent < 0 || req.MaxConcurrent > 1024 || req.EstimatedItems < 0 || req.EstimatedItems > 1000000 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "maxConcurrent/estimatedItems 超出范围"))
		return
	}
	valid := map[string]bool{"foreground": true, "cpu": true, "network": true}
	if len(req.Resources) == 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "resources 不能为空"))
		return
	}
	// T49：GPU 卡键（gpu / gpu:1 / gpu:2 … / igpu）由卡模型校验存在性；
	// 一台机器一次只能指定一张卡（两张卡=两个槽位，任务模型里没有这种语义）。
	cardKeys := gpucards.SplitCardKeys(req.Resources)
	if len(cardKeys) > 1 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			"一次只能指定一张 GPU 卡（收到 "+strings.Join(cardKeys, "、")+"）"))
		return
	}
	cardModel := s.GPUCardModel()
	for k, n := range req.Resources {
		if n <= 0 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "资源数量必须大于 0"))
			return
		}
		if gpucards.IsCardKey(k) {
			if ok, why := cardModel.ValidateKey(k); !ok {
				writeJSON(w, http.StatusBadRequest, errBody("invalid_param", why))
				return
			}
			continue
		}
		if !valid[k] {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "未知资源 "+k))
			return
		}
	}
	// T77：显式资源声明先校验范围，再落库。vramGB/ramGB 是 *float64（缺省 vs 0 语义
	// 不同），所以传指针而不是解引用后的值。
	for _, gb := range []struct {
		name string
		val  *float64
	}{{"vramGB", req.VramGB}, {"ramGB", req.RamGB}} {
		if err := validateResourceGB(gb.name, gb.val); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
			return
		}
	}
	// runtime-batch 是 C-core 媒体作业的通用 kind；声明 GPU 却不带 vramGB 会让
	// Admit 的显存闸门看到 0 而放行（B-4 2026-12-26：14.3GB 需求与 10GB 游戏并存）。
	// 这里在入口直接拒，要求提交方按 job 真实峰值声明 vramGB；非 runtime-batch 不变。
	if runtimeBatchMissingVram(req.Kind, req.Resources, req.VramGB) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "kind=runtime-batch 且声明 GPU 时必须提供 vramGB>0（按 job 峰值；不要用 0 绕过显存准入）"))
		return
	}
	dur := 30
	if req.DurationMin != nil {
		dur = *req.DurationMin
	}
	if dur <= 0 || dur > 24*60 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "durationMin 必须在 1..1440"))
		return
	}
	networkClass := strings.ToLower(strings.TrimSpace(req.NetworkClass))
	if !core.ValidNetworkClass(networkClass) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "networkClass 只能是 stream/bulk/normal/light"))
		return
	}
	if networkClass != "" && req.Resources["network"] <= 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "networkClass 要求声明 network 资源"))
		return
	}
	if math.IsNaN(req.NetworkKBps) || math.IsInf(req.NetworkKBps, 0) || req.NetworkKBps < 0 || req.NetworkKBps > 10000000 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "networkKBps 必须在 0..10000000"))
		return
	}
	if req.NetworkKBps > 0 && req.Resources["network"] <= 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "networkKBps 要求声明 network 资源"))
		return
	}
	// T24 重试策略的取值范围：0/1 = 不重试；上限挡手滑输入。
	maxAttempts := 0
	if req.MaxAttempts != nil {
		maxAttempts = *req.MaxAttempts
	}
	if maxAttempts < 0 || maxAttempts > core.MaxTaskAttempts {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			fmt.Sprintf("maxAttempts 必须在 0..%d（0/1 = 不重试）", core.MaxTaskAttempts)))
		return
	}
	retryDelaySec := 0
	if req.RetryDelaySec != nil {
		retryDelaySec = *req.RetryDelaySec
	}
	if retryDelaySec < 0 || retryDelaySec > core.MaxRuleRetryDelaySeconds {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			fmt.Sprintf("retryDelaySec 必须在 0..%d", core.MaxRuleRetryDelaySeconds)))
		return
	}
	var dependsOn []string
	for _, dep := range req.DependsOn {
		dependsOn = append(dependsOn, strings.TrimSpace(dep))
	}
	// T22 加固：P-1 是「人工钦定的最高档」，只有桌面端（capability）能创建。
	// 这条接口在只读档白名单里（调度脚本要能建任务），所以不能只靠访问模式 ——
	// 否则任意本机脚本都能自助建 P-1 触发让路链（review 实测攻击链第 4 步）。
	if tier, ok := priority.NormalizeTier(req.Priority); ok && tier == "P-1" {
		if !s.allowP1Desktop(w, r) {
			return
		}
	}

	// T58：进入待批准的任务在响应写完后投一条通知（异步，不阻塞建任务）。
	var pendingTask *core.Task
	grantUsed := false
	grantID := strings.TrimSpace(req.GrantID)
	committed := s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		now := s.CurTime()
		// batchId 幂等：同一 batch 重复 create 返回已有 task，不重复建任务/占资源。
		if batchID != "" {
			for i := range st.Tasks {
				if st.Tasks[i].BatchID == batchID {
					ctx := apibase.PriorityContext(st, now)
					return http.StatusOK, map[string]any{
						"ok": true, "task": priority.Enrich(st.Tasks[i], ctx), "idempotent": true,
					}
				}
			}
		}
		id := "task-" + core.NewID(8)
		// T24：依赖必须在写入口就校验（存在/不自依赖/不成环），不能等到 acquire 才发现。
		if err := taskqueue.ValidateDeps(st.Tasks, id, dependsOn); err != nil {
			return http.StatusBadRequest, errBody("invalid_param", err.Error())
		}
		if grantID != "" {
			if s.ConsumeApprovalGrant == nil {
				return http.StatusForbidden, errBody("grant_unavailable", "grant 服务未初始化")
			}
			var errCode string
			var code int
			if (req.Module != "" || req.Action != "") && s.ConsumeApprovalGrantScoped != nil {
				errCode, code = s.ConsumeApprovalGrantScoped(grantID, batchID, req.Module, req.Action, map[string]int(req.Resources), req.VramGB)
			} else {
				errCode, code = s.ConsumeApprovalGrant(grantID, batchID, map[string]int(req.Resources), req.VramGB)
			}
			if code != 0 {
				return code, errBody(errCode, "grant 校验失败："+errCode)
			}
			grantUsed = true
		}
		t := core.Task{
			ID:             id,
			Title:          req.Title,
			Kind:           req.Kind,
			Priority:       req.Priority,
			BatchID:        batchID,
			OnBehalfOf:     onBehalfOf,
			MaxConcurrent:  req.MaxConcurrent,
			EstimatedItems: req.EstimatedItems,
			Manual:         req.Manual,
			Preapproved:    req.Preapproved,
			Resources:      map[string]int(req.Resources),
			DurationMin:    dur,
			NetworkClass:   networkClass,
			NetworkKBps:    req.NetworkKBps,
			VramGB:         req.VramGB,
			RamGB:          req.RamGB,
			ExclusiveGPU:   req.ExclusiveGPU,
			Status:         core.TaskApproved,
			CreatedAt:      core.TimeOf(now),
			DependsOn:      dependsOn,
			MaxAttempts:    maxAttempts,
			RetryDelaySec:  retryDelaySec,
		}
		if t.Kind == "" {
			t.Kind = "file"
		}
		// S1：manual/preapproved 是授权，不是普通声明。
		// 只有桌面端可自称 manual；preapproved 只从 registry 派生。
		claimedManual, claimedPreapproved := req.Manual, req.Preapproved
		if !apibase.IsDesktopRequest(r) {
			req.Manual = false
			t.Manual = false
			pre, source, ok := registryPreapproved(st, req.Title)
			if ok && pre {
				req.Preapproved = true
				t.Preapproved = true
				t.Warnings = append(t.Warnings, "preapproved 来自 registry: "+source)
				t.PreapprovedSource = "registry:" + source
			} else {
				req.Preapproved = false
				t.Preapproved = false
				if claimedPreapproved {
					t.Warnings = append(t.Warnings, "非桌面来源自报 preapproved 已忽略（无 registry 派生）")
				}
			}
			if claimedManual {
				t.Warnings = append(t.Warnings, "非桌面来源自报 manual 已忽略；manual 只允许桌面端")
			}
		}
		// U3：grant 是桌面签发的授权，必须在上面「非桌面自报 preapproved 忽略」之后设置，
		// 否则会被当成自报覆盖成 pending。
		if grantUsed {
			t.Preapproved = true
			t.GrantID = grantID
			t.Warnings = append(t.Warnings, "approval grant: "+grantID)
		}
		if t.Preapproved && t.PreapprovedSource == "" {
			t.PreapprovedSource = "desktop"
		}
		t.Warnings = append(t.Warnings, shapeWarnings(&t)...)
		// 个人签到标题兼容：只有在 settings.signinTitleCompat 显式开启时才生效；
		// 留下 warnings 便于 task_created 审计与界面说明（通用默认不按标题授权）。
		if st.Settings.SigninTitleCompat && !strings.EqualFold(strings.TrimSpace(t.Kind), "signin") && strings.Contains(t.Title, "签到") {
			t.Warnings = append(t.Warnings, "signin 标题兼容已启用（settings.signinTitleCompat=true）：标题含“签到”按签到类处理")
		}
		// 建任务时**不**伪造优先级：空 priority = 交给机器评分（见 docs/PRIORITY.md）。
		// 调用方显式传了优先级才算人工钉住（Effective 读它判定 source=explicit）。
		// 批准规则（与 v1 一致）：manual / 签到 / 后台预批准 / 空闲时段 → approved；否则 pending。
		// 与 reset 端点共用 applyCreateApprovalRule，避免两处判定漂移。
		applyCreateApprovalRule(st, &t, now)
		decision := decideApproval(st, &t, now)
		st.Tasks = append(st.Tasks, t)
		after(func() {
			if detail, err := json.Marshal(map[string]any{
				"taskId": t.ID, "status": t.Status, "decisionCode": decision.Code,
				"decisionSource": decision.Source, "policyRevision": decision.PolicyRevision,
				"priority": decision.Priority,
				"batchId":  t.BatchID, "onBehalfOf": t.OnBehalfOf,
				"claimedManual":      req.Manual,
				"claimedPreapproved": req.Preapproved, "warnings": t.Warnings, "grantId": t.GrantID,
			}); err == nil {
				_ = s.Store.AppendEvent("task_created", ActorOfRequest(r), string(detail), now.Format("2006-01-02T15:04:05"))
			}
			if grantUsed {
				RecordEvent(s.Server, "runtime_batch_grant_used", ActorOfRequest(r), map[string]any{
					"taskId": t.ID, "grantId": grantID, "batchId": t.BatchID, "title": t.Title,
				})
			}
			if t.Status == core.TaskPending {
				cp := t
				pendingTask = &cp
			}
		})
		// 响应里的 task 带读时计算字段（优先级分/明细/生效档位/来源）；t 是本地副本，
		// enrich 结果不会随 Save 落库（计算字段不持久化）。
		ctx := apibase.PriorityContext(st, now)
		return http.StatusOK, map[string]any{"ok": true, "task": priority.Enrich(t, ctx), "decision": decisionView(decision)}
	})
	// 一次性授权在内存中独立消费。写库失败也要如实审计消费，不能声称任务已创建。
	if grantUsed && !committed {
		RecordEvent(s.Server, "runtime_batch_grant_used", ActorOfRequest(r), map[string]any{
			"grantId": grantID, "batchId": batchID, "stateCommitted": false,
		})
	}
	// 通知分发在锁外/异步进行，失败只记日志。
	if pendingTask != nil {
		s.NotifyTaskPending(pendingTask)
	}
}

func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	actor := ActorOfRequest(r)
	approveReason := ""
	// S1：默认只允许桌面 capability；用户明确授权后由桌面签发一次性 token，
	// 脚本凭 token 批准，actor=user-explicit；模型/普通本机进程拿不到 token。
	if tok := strings.TrimSpace(r.Header.Get(HeaderUserApproveToken)); tok != "" {
		reason, ok := s.consumeUserApproveToken(tok, s.CurTime())
		if !ok {
			writeJSON(w, http.StatusForbidden, errBody("user_approve_token_invalid", "补跑授权 token 无效/过期/已使用"))
			return
		}
		actor = "user-explicit"
		approveReason = reason
	} else if !s.RequireDesktopCapability(w, r) {
		return
	}
	var req struct {
		ID     string `json:"id"`
		TTLMin *int   `json:"ttlMin"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	ttl := 60
	if req.TTLMin != nil {
		if *req.TTLMin < 5 || *req.TTLMin > 240 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "ttlMin 必须在 5..240 分钟"))
			return
		}
		ttl = *req.TTLMin
	}
	// 实现与 Wails 桌面壳共用（api.Server.ApproveTask 只做转发），避免两套逻辑漂移。
	// actor 用来区分「用户点批准」与「本机 AI 代理调接口」——审计日志要能看出来。
	// T70：requestId 同时写进审计 detail 与结构化日志，便于把请求/日志/审计串起来。
	body, code := ApproveTaskAsTTLWithReason(s.Server, req.ID, ttl, actor, approveReason, obslog.RequestID(r))
	writeJSON(w, code, body)
	if code == http.StatusOK {
		logTaskEvent(r, "task approved", req.ID, "")
	}
}
func (s *Server) handleAcquire(w http.ResponseWriter, r *http.Request) {
	// OBS：透明记录 409 响应并在 handler 返回后写 acquire_rejected 审计；
	// 不改变任何 return 分支/状态码/响应字节。
	// R3-V3 C16：非受信桌面统一脱敏响应体里的标题字段（title/label/*Title，含 holders/
	// blockers/byTitle/foreground 等）；受信桌面保留必要展示。审计 writer 在脱敏层内侧，
	// 仍看到原始响应用于 acquire_rejected 审计（本机审计，不外发）。
	red := &apibase.RedactingResponseWriter{ResponseWriter: w, Enabled: !apibase.IsDesktopRequest(r)}
	defer red.Flush()
	aw := &acquireAuditWriter{ResponseWriter: red}
	w = aw
	auditTaskID := ""
	defer func() { s.auditAcquireRejected(r, aw, auditTaskID) }()
	// T53 优雅停止：停止流程开始后不再签发新租约（已运行任务的 release/renew 不受影响）。
	// 放在 Decode 之前：停止期间连请求体都不必读，客户端能立刻拿到 503 + Retry-After。
	if s.RejectIfStopping(w) {
		return
	}
	var req struct {
		ID     string `json:"id"`
		TTLMin *int   `json:"ttlMin"`
		// PID 是持有者进程（v1 契约：wrap-task 在 acquire 时带 pid，服务端写进
		// lease.holderPid，过期宽限判定会用它判活）。T46 的自动 CPU 亲和性绑定
		// 也用它作为目标进程；0 = 未提供（旧客户端/手工调用），自动绑定会跳过。
		PID int `json:"pid"`
		// P0：真实前台接管。空/avoid = 普通前台任务；takeover = 明确请求接管。
		// takeover 首版只允许 manual 任务，避免后台定时任务抢用户前台。
		ForegroundIntent string `json:"foregroundIntent"`
		TargetPID        int    `json:"targetPid"`
		// BatchID 是 runtime batch 的幂等键；老调用方不传保持旧行为。
		BatchID string `json:"batchId"`
		// HandoffFromTaskID 是“用户已同意把当前 manual 前台租约交给本次任务”的显式凭据。
		HandoffFromTaskID string `json:"handoffFromTaskId"`
		// U3：待批准任务可用桌面签发的 grant 免逐条批准。
		GrantID string `json:"grantId"`
		// P1：可选执行范围；提供时 acquire 响应返回一次性 executionToken。
		Execution *struct {
			Module string `json:"module"`
			Action string `json:"action"`
		} `json:"execution"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	auditTaskID = req.ID
	if req.PID < 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "pid 必须是非负整数"))
		return
	}
	if req.Execution != nil {
		req.Execution.Module = strings.TrimSpace(req.Execution.Module)
		req.Execution.Action = strings.TrimSpace(req.Execution.Action)
		if req.Execution.Module == "" || req.Execution.Action == "" {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "execution.module/action 不能为空"))
			return
		}
		if len(req.Execution.Module) > 64 || len(req.Execution.Action) > 64 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "execution.module/action 最长 64 字符"))
			return
		}
	}
	// T70：成功签发租约后补一条结构化日志（taskId/leaseId/requestId 可关联审计与排障）。
	var acquiredTaskID, acquiredLeaseID string
	var handoffEvent map[string]any
	committed := s.WithStatePersistAfterAudit(w, func(st *core.State, after apibase.AfterCommit, audit apibase.AuditFunc) (int, map[string]any) {
		now := s.CurTime()
		// T21：先把抢占状态机推进一步 —— 让路宽限期已过 → 持有者转「需人工处理」；
		// preempted 冷却到期 → 自动重排队。定时器每分钟也推一次，这里顺手推是为了
		// 让本次 acquire 看到最新状态（测试里也不必等定时器）。事件属于旁路记录。
		sweepEvents, _ := preempt.Sweep(st, now)
		after(func() { s.recordPreemptEvents(sweepEvents, "arbiter") })
		// 未到期但 holder 已死的租约先回收：否则会让 acquire 误报 blocked_by_non_yieldable。
		if reaped := s.reapDeadLeases(st, now); len(reaped) > 0 {
			// W3 根治：回收审计与主状态同一 SQLite 事务（UpdateWithAudit）；不再 after 补写。
			// 主状态保存失败或审计插入失败都会整事务回滚；成功/已提交 4xx 则一起提交。
			for _, l := range reaped {
				audit("lease_reaped_dead_holder", "arbiter", map[string]any{
					"taskId": l.TaskID, "leaseId": l.ID, "title": l.Title,
					"holderPid": l.HolderPID, "expiresAt": l.ExpiresAt, "reason": core.DeadHolderReapReason,
				})
			}
		}

		t := FindTask(st, req.ID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		// R3-V3 C11 / R2-18：批准有效性在 acquire 最前面统一评估并失效（同一 now/同一 scope），
		// 早于显式批准检查、状态检查、依赖/冷却/并发等所有可能提前返回的分支。否则：
		//   - 过期批准仍会被 taskExplicit 当成显式批准（显式动作越权）；
		//   - 过期取租先被依赖/冷却挡住后再回拨时钟，旧批准可能复活；
		//   - 失效后仍 approved，桌面 pending 列表看不到重批入口。
		// 失效 → pending + ApprovalInvalidatedAt；下面「invalidated pending」分支保留
		// 409 pending_reserved（保留时段）与独立放行理由（可用时段等）语义。
		invalidateStaleApproval(st, t, now)
		if req.Execution != nil && requiresExplicit(req.Execution.Module, req.Execution.Action) && !taskExplicit(t) {
			return http.StatusForbidden, errBody("explicit_approval_required", "该动作需要用户显式批准：请先在桌面端批准任务")
		}
		reqBatchID := strings.TrimSpace(req.BatchID)
		if reqBatchID != "" {
			if t.BatchID == "" || t.BatchID != reqBatchID {
				return http.StatusConflict, errBody("batch_mismatch", "batchId 与任务不一致")
			}
			// 同一 batch 重复 acquire：返回同一个活跃 lease，不重复占用资源。
			if l := core.HolderLease(st.Leases, t.ID); l != nil {
				resp := map[string]any{
					"ok": true, "idempotent": true, "batchId": t.BatchID,
					"holderPid": l.HolderPID,
				}
				after(func() {
					leaseOut := *l
					reportToken := s.IssueLeaseReportToken(l.ID, l.ExpiresAt.Std())
					leaseOut.ReportTokenHash = s.LeaseReportTokenHash(l.ID)
					taskOut := *t
					RecordEvent(s.Server, "runtime_batch_lease_acquired", ActorOfRequest(r), map[string]any{
						"taskId": t.ID, "leaseId": l.ID, "batchId": t.BatchID,
						"onBehalfOf": t.OnBehalfOf, "idempotent": true,
					})
					resp["lease"], resp["task"], resp["reportToken"] = leaseOut, taskOut, reportToken
					attachExecutionToken(s.Server, resp, t.ID, l.ID, req.Execution, taskExplicit(t))
				})
				return http.StatusOK, resp
			}
			if t.Status == core.TaskRunning {
				after(func() {
					RecordEvent(s.Server, "runtime_batch_lease_lost", ActorOfRequest(r), map[string]any{
						"taskId": t.ID, "batchId": t.BatchID, "status": string(t.Status),
					})
				})
				return http.StatusConflict, map[string]any{
					"error": "runtime_batch_lease_lost", "code": "runtime_batch_lease_lost",
					"detail":  "runtime batch 处于 running 但没有活跃 lease；请重新建 batch 或人工核对",
					"batchId": t.BatchID,
				}
			}
		}
		// U3：pending 任务带 grantId 时，消费 grant 并自动批准；已批准任务不重复消费。
		if grantID := strings.TrimSpace(req.GrantID); grantID != "" {
			if t.Status == core.TaskPending {
				if s.ConsumeApprovalGrant == nil {
					return http.StatusForbidden, errBody("grant_unavailable", "grant 服务未初始化")
				}
				var errCode string
				var code int
				if req.Execution != nil && s.ConsumeApprovalGrantScoped != nil {
					errCode, code = s.ConsumeApprovalGrantScoped(grantID, t.BatchID, req.Execution.Module, req.Execution.Action, t.Resources, t.VramGB)
				} else {
					errCode, code = s.ConsumeApprovalGrant(grantID, t.BatchID, t.Resources, t.VramGB)
				}
				if code != 0 {
					return code, errBody(errCode, "grant 校验失败："+errCode)
				}
				t.Status = core.TaskApproved
				t.Preapproved = true
				t.GrantID = grantID
				approvedAt := core.TimeOf(now)
				t.ApprovedAt = &approvedAt
				// 成功授权重建批准：清掉失效标记（R3-V4 / C1 C11），避免后续被误判为“可重批”。
				t.ApprovalInvalidatedAt = nil
				t.ApprovalScope = scheduleRevision(st)
				t.Reason = "approval grant: " + grantID
				// 内存授权此时已实际消费，审计不依赖后续租约签发成功。
				RecordEvent(s.Server, "runtime_batch_grant_used", ActorOfRequest(r), map[string]any{
					"taskId": t.ID, "grantId": grantID, "batchId": t.BatchID, "title": t.Title,
				})
			} else if t.GrantID != grantID {
				return http.StatusConflict, errBody("grant_not_needed", "任务已有其他批准，grant 未消费")
			}
		}
		// 让路中断（preempted）不是「待批准」：error 仍用 v1 的 "not approved"
		// （客户端把它当确定性拒绝，不会 fail-open 乱跑），只**追加**状态与恢复时间，
		// 让调用方/界面能解释「为什么现在不能跑、多久后会自动回来、要不要人工恢复」。
		if t.Status == core.TaskPreempted {
			detail := "任务处于让路中断（preempted），冷却到期后会自动重新排队"
			if t.NeedsManual {
				detail = "任务让路中断后需人工恢复：POST /api/tasks/resume"
			}
			return http.StatusConflict, map[string]any{
				"error":          "not approved",
				"status":         string(core.TaskPreempted),
				"detail":         detail,
				"retryAfterSec":  preempt.RequeueRemaining(t, now),
				"manualRequired": t.NeedsManual,
				"preemptedAt":    t.PreemptedAt,
				"preemptReason":  t.PreemptReason,
			}
		}
		if t.Status != core.TaskApproved {
			if t.BatchID != "" {
				return http.StatusConflict, map[string]any{
					"error": "blocked_by_arbiter_approval", "code": "blocked_by_arbiter_approval",
					"status": string(t.Status), "approvalRequired": true,
					"desktopCapabilityRequired": true, "batchId": t.BatchID,
					"detail": "runtime batch 需要桌面端批准后才能 acquire",
				}
			}
			// R3-V3 C11：失效后被转为 pending 的任务，保留 409 pending_reserved（保留时段）
			// 语义；若存在独立放行理由（可用时段/manual/预批准等）仍可放行，不伪造 ApprovedAt。
			if t.Status == core.TaskPending && t.ApprovalInvalidatedAt != nil {
				if d := decideApproval(st, t, now); !d.Allow {
					return http.StatusConflict, map[string]any{
						"error": "reserved_now", "code": d.Code,
						"detail":   "已进入保留时段，需要批准（原批准已失效，请重新批准）",
						"decision": map[string]any{"effect": "defer", "code": d.Code, "reason": d.Reason, "source": d.Source},
					}
				}
			} else {
				// v1 的原文案就是这个（不带 code 风格），客户端按字符串判断
				return http.StatusConflict, map[string]any{
					"error": "not approved", "status": string(t.Status),
				}
			}
		}
		// 兼容 2026-12-26 之前已创建/已批准的旧 runtime-batch：它们没有 vramGB，
		// 若继续放行会重新打开“无显存声明”的绕过口；领取时拒绝并要求重建（带 vramGB）。
		if runtimeBatchMissingVram(t.Kind, t.Resources, t.VramGB) {
			return http.StatusConflict, map[string]any{
				"error": "vram_declaration_required", "code": "vram_declaration_required",
				"detail": "runtime-batch 声明 GPU 但任务未带 vramGB；请重建任务并按 job 峰值填写 vramGB（旧任务不再放行）",
			}
		}
		// T24 任务队列 DAG 的三道闸（都在批准之后、资源判定之前，错误码各自独立）：
		//   a) 失败重试冷却：NextRetryAt 未到 → retry_pending（到点自动可跑）；
		//   b) 依赖未满足：前驱没全 done → dependency_blocked（前驱 failed 的会级联放弃）；
		//   c) 全局并发上限：同时运行任务数 ≥ settings.maxConcurrentTasks → concurrency_limit。
		if t.NextRetryAt != nil && now.Before(t.NextRetryAt.Std()) {
			remain := int(math.Ceil(t.NextRetryAt.Std().Sub(now).Seconds()))
			if remain < 1 {
				remain = 1
			}
			return http.StatusConflict, map[string]any{
				"error":         "retry_pending",
				"detail":        "失败重试冷却中，到点后才能重新开始",
				"retryAfterSec": remain,
				"nextRetryAt":   t.NextRetryAt,
				"attempts":      t.Attempts,
				"maxAttempts":   t.MaxAttempts,
			}
		}
		if ds := taskqueue.DependenciesMet(st, t); !ds.Ready {
			detail := "依赖任务尚未全部完成"
			if len(ds.Failed) > 0 {
				detail = "依赖任务失败，本任务不会自动开始（可修依赖后重建）"
			}
			if len(ds.Missing) > 0 {
				detail = "依赖的任务已不存在"
			}
			return http.StatusConflict, map[string]any{
				"error":     "dependency_blocked",
				"detail":    detail,
				"waitingOn": apibase.OrEmpty(ds.WaitingOn),
				"failed":    apibase.OrEmpty(ds.Failed),
				"missing":   apibase.OrEmpty(ds.Missing),
			}
		}
		signin := isSigninTask(st, t)
		networkClass := core.NetworkClassForTask(t)
		networkKBps := core.NetworkKBpsForTask(t)
		// 签到类永不拦截：并发上限、前台闸、槽位/让路、探针/账本全部跳过。
		// 普通任务仍走下面的完整闸门，不能为了签到放宽。
		if !signin {
			if limit := st.Settings.MaxConcurrentTasks; limit > 0 {
				if running := taskqueue.RunningCount(st); running >= limit {
					return http.StatusConflict, map[string]any{
						"error":         "concurrency_limit",
						"detail":        fmt.Sprintf("同时运行任务已达上限 %d，等有任务释放后再试", limit),
						"limit":         limit,
						"running":       running,
						"retryAfterSec": 60,
					}
				}
			}
		}

		// 1) 签到窗口：非签到任务不得占前台
		if !signin && requiresForeground(t) {
			if win := apibase.CurrentSignin(st, now); win != nil {
				return http.StatusConflict, map[string]any{
					"error": "signin_window", "detail": "签到窗口：前台留给签到",
					"retryAfterSec": signinRetryAfter(win, now), "window": win,
				}
			}
		}
		// 2) 保留时段：create/reset/acquire 共用同一份纯批准判定。
		// 这里不重复手写 manual/preapproved/foreground 条件，避免状态与能力漂移。
		if d := decideApproval(st, t, now); !d.Allow {
			return http.StatusConflict, map[string]any{
				"error": "reserved_now", "code": d.Code,
				"detail":   "已进入保留时段，需要批准（前台任务必须刚刚批准过）",
				"decision": map[string]any{"effect": "defer", "code": d.Code, "reason": d.Reason, "source": d.Source},
			}
		}
		// 3) 槽位 + 让路（T21：用 T20 的生效档位 + 机器分判定谁能要求谁让路，
		//    不再只看显式 priority 字段；P-1 / 签到 / 游戏 / 手动 / 需人工 永不让）。
		//
		// T49 多 GPU 按卡分配：先把任务声明（可能只是 gpu）解析成「实际卡键」，
		// 之后槽位/让路/租约全部按这张卡算。卡模型来自设备事实层；设备层不可用
		// （-probe fake / 非 Windows / 只有一块独显）时模型是 legacy，资源键与判定
		// 完全沿用旧路径（A/B 对拍走的就是这条）。
		probe := core.ProbeResult{}
		if s.Probes != nil {
			probe = s.Probes.Snapshot()
		}
		// P2：可选把 adb 模拟器前台并入 foreground 槽位判定（默认关闭）。
		probe = s.ApplyAdbForegroundAdmission(st, probe)
		// P0：用户会话 provider 的真实前台事实（短 TTL；缺失则 ForegroundKnown=false）。
		s.ApplyForegroundReport(&probe)
		// B：用户显式声明的当前可用/离开块（currentAway）也视为空闲。
		// R2-12 / R3-V1 B3：只有「生效策略为 free」时才可把离开块当作 userAway；
		// 宽 free 与窄 busy 重叠且 busy 胜出时，落败的 free 块不得覆盖活跃窗口保护。
		// 保留 CurrentBlockInfo 的显示语义（/api/state 的 currentAway/currentReserved
		// 只作展示），这里按 PolicyAt 的胜出结果决定是否 away。
		effPresence, _ := st.Timetable.PolicyAt(now)
		probe.ForegroundAway = effPresence == core.PolicyFree && apibase.CurrentBlockInfo(st, now, core.PolicyFree) != nil
		// P0：前台接管/用户前台判定。缺省 avoid 保持安全；takeover 首版只允许 manual。
		intent := strings.ToLower(strings.TrimSpace(req.ForegroundIntent))
		if intent == "" {
			intent = "avoid"
		}
		if intent != "avoid" && intent != "takeover" {
			return http.StatusBadRequest, errBody("invalid_param", "foregroundIntent 只能是 avoid/takeover")
		}
		if req.TargetPID < 0 {
			return http.StatusBadRequest, errBody("invalid_param", "targetPid 不能为负")
		}
		admission := st
		var handoffFrom *core.Task
		if !signin && requiresForeground(t) {
			// B：用户明确空闲/锁屏时，真实前台不算“用户正在使用”；允许计划任务自行接管。
			// 阈值 5 分钟，避免用户短暂停顿就被抢前台。provider 未上报 idle 时按 0 处理。
			userAway := probe.ForegroundAway || probe.ForegroundLocked || probe.ForegroundIdleSec >= core.ForegroundIdleBypassSec
			if intent == "takeover" {
				if !t.Manual {
					return http.StatusConflict, map[string]any{
						"error":  "takeover_approval_required",
						"code":   "takeover_approval_required",
						"detail": "takeover 只允许 manual 任务；请由用户/桌面端确认后重试",
					}
				}
				// 如果请求方只给了 handoffFromTaskId，先从旧租约取 targetPid；
				// 之后一律要求 targetPid>0、provider 已知、PID 匹配。
				if req.TargetPID <= 0 && strings.TrimSpace(req.HandoffFromTaskID) != "" {
					for i := range st.Leases {
						if st.Leases[i].TaskID == req.HandoffFromTaskID {
							req.TargetPID = st.Leases[i].TargetPID
							break
						}
					}
				}
				if req.TargetPID <= 0 {
					return http.StatusConflict, map[string]any{
						"error": "resource_busy", "code": "target_identity_required",
						"detail":     "takeover 必须提供 targetPid，不能接管未知前台",
						"foreground": foregroundFacts(probe, r),
					}
				}
				if !probe.ForegroundKnown || probe.ForegroundPID <= 0 {
					return http.StatusConflict, map[string]any{
						"error": "resource_busy", "code": "foreground_probe_unavailable",
						"detail":     "真实前台未知，拒绝 takeover；请确认桌面端/provider 正常后重试",
						"foreground": foregroundFacts(probe, r),
					}
				}
				if probe.ForegroundPID != req.TargetPID {
					return http.StatusConflict, map[string]any{
						"error": "resource_busy", "code": "target_identity_mismatch",
						"detail":     "targetPid 与真实前台不一致，请刷新前台 PID 后重试",
						"foreground": foregroundFacts(probe, r),
					}
				}
				// 显式 handoff：用户把当前 manual 前台任务交给本次任务。
				// 单进程锁 + 整库事务内完成“移除旧租约/旧任务 done/签发新租约”；
				// 不杀旧进程；旧 holder 之后重复 release 是幂等的。
				if strings.TrimSpace(req.HandoffFromTaskID) != "" {
					if strings.TrimSpace(req.HandoffFromTaskID) == t.ID {
						return http.StatusConflict, errBody("invalid_param", "不能从自己 handoff")
					}
					oldIdx := -1
					for i := range st.Leases {
						if st.Leases[i].TaskID == req.HandoffFromTaskID {
							oldIdx = i
							break
						}
					}
					oldTask := FindTask(st, req.HandoffFromTaskID)
					if oldIdx < 0 || oldTask == nil || !oldTask.Manual {
						return http.StatusConflict, map[string]any{
							"error": "resource_busy", "code": "foreground_other_task",
							"detail": "handoff 来源任务不存在/没有 active 租约/不是 manual 任务",
						}
					}
					oldLease := st.Leases[oldIdx]
					if oldLease.TargetPID > 0 && req.TargetPID > 0 && oldLease.TargetPID != req.TargetPID {
						return http.StatusConflict, map[string]any{
							"error": "resource_busy", "code": "target_identity_mismatch",
							"detail": "handoff 来源租约的 targetPid 与本次 targetPid 不一致",
						}
					}
					if req.TargetPID == 0 {
						req.TargetPID = oldLease.TargetPID
					}
					// 拒绝也会保存让路等状态。用独立切片预演移交，让路仍写原租约。
					view := *st
					view.Leases = make([]core.Lease, 0, len(st.Leases))
					view.Leases = append(view.Leases, st.Leases[:oldIdx]...)
					view.Leases = append(view.Leases, st.Leases[oldIdx+1:]...)
					admission = &view
					handoffFrom = oldTask
					handoffEvent = map[string]any{
						"fromTaskId": oldTask.ID, "fromLeaseId": oldLease.ID,
						"toTaskId": t.ID, "targetPid": req.TargetPID,
					}
				} else {
					t.ForegroundIntent = "takeover"
					t.TargetPID = req.TargetPID
				}
				// 显式 takeover：只在服务端内存里放行本次前台闸门，不伪造进程存在事实。
				probe.ForegroundBypass = true
			} else if probe.ForegroundKnown && probe.ForegroundPID > 0 && !userAway {
				code := "foreground_user_other"
				if probe.ForegroundIsGame {
					code = "foreground_user_playing"
				}
				return http.StatusConflict, map[string]any{
					"error": "resource_busy", "code": code,
					"detail":     "真实前台是用户窗口；请使用 foregroundIntent=takeover（manual）或等用户空闲",
					"foreground": foregroundFacts(probe, r),
				}
			} else if !probe.ForegroundKnown && len(probe.Foreground) > 0 && !userAway {
				return http.StatusConflict, map[string]any{
					"error": "resource_busy", "code": "foreground_probe_unavailable",
					"detail":     "真实前台未知（桌面端未上报或已过期），但检测到游戏进程；请打开桌面端或显式 takeover",
					"foreground": foregroundFacts(probe, r),
				}
			} else if !probe.ForegroundKnown && !userAway {
				// R2-10 / R3-V1 B1：真实前台未知（从未上报 / 报告过期 / 桌面端断流）时，
				// 不能因为“游戏进程列表为空”就当成用户已离开并放行前台任务；未知即保守拒绝。
				// 明确锁屏 / idle>=300 / 胜出的 free 离开块（userAway）仍按设计放行。
				return http.StatusConflict, map[string]any{
					"error": "resource_busy", "code": "foreground_probe_unavailable",
					"detail":     "真实前台未知（桌面端未上报或已过期）；请打开桌面端后重试，或等用户空闲",
					"foreground": foregroundFacts(probe, r),
				}
			}
		}
		// 运行时队列批与 manual/local holder 的稳定冲突码：必须在 slot/preempt
		// 逻辑之前判定，否则会先返回 yield_requested/blocked_by_non_yieldable。
		if core.IsQueueBatchTask(t) {
			if core.HasManualEngineHolder(admission) {
				return http.StatusConflict, errBody("engine_owned_by_manual", "manual-engine holder 正持有 GPU；队列保持 pending，不自动抢占")
			}
			if core.HasLocalModelHolder(admission) {
				return http.StatusConflict, errBody("external_model_holder", "local-model holder 正持有 GPU；需由 LLM 域释放后再 acquire")
			}
		}
		cardModel := s.GPUCardModelWithProbe(probe)
		declaredCards := gpucards.SplitCardKeys(t.Resources)
		effective := t.Resources
		cardDecision := gpucards.Decision{}
		if cardModel.Mode == gpucards.ModeCards && len(declaredCards) > 0 {
			need := s.Policy.NeedFor(t.Kind, t.VramGB, t.RamGB)
			cardDecision = gpucards.Resolve(cardModel, t.Resources, need.VramGB, admission.Leases, probe,
				core.ReservedAmount(st, "vram"), gpucards.ConfigOf(core.AdmitConfigForTask(s.Policy, t)), t.ExclusiveGPU)
			if cardDecision.Key == "" {
				// 声明的卡不存在（规则/旧库里可能残留）：直接给中文原因，不排进假槽位。
				return http.StatusConflict, errBody("resource_busy", cardDecision.Reason)
			}
			effective = replaceCardKey(t.Resources, cardDecision.Key)
		}
		capacity := map[string]int{}
		for k, v := range cardModel.ResourceView(st.Resources) {
			capacity[k] = core.EffectiveCapacity(k, v.Capacity) // C12：foreground 生效上限 1
		}
		// CARD-A：network 不再按布尔独占，而按权重累计。capacity 仍是 1.0：
		// 重任务 0.9、轻任务 0.01；两个重任务仍互斥，长任务+签到/巡检可共存。
		networkWeight := core.NetworkWeightForTask(t)
		networkRaw, networkConfigured := capacity["network"]
		networkCap := networkRaw
		if !networkConfigured {
			// C13：只有「未配置 network」才兼容旧行为按 1；显式 capacity=0 表示真禁用。
			networkCap = 1
		}
		networkDisabled := networkConfigured && networkCap <= 0
		networkUsed := core.NetworkUsed(admission.Leases)
		// Phase2：budget>0 时进入速率模式；此时 network 由速率预算判定，不再被权重容量挡。
		// budget=0 保持权重模式，完全兼容未配置的用户。
		rateBudget := st.Settings.NetworkBudgetKBps
		rateMode := rateBudget > 0
		// C14 / R2-42：先判整单硬约束（整数槽位的「需求 > 总容量」），再决定是否发任何
		// 让路（尤其网络让路）。否则 CPU3>总2 + 网络短缺 + 可让路网络持有者时，会先写
		// 网络 yieldRequested，但整单根本不可能满足。纯槽位三例与单独网络让路不受影响。
		cpuLight := !signin && t.CPUSlotExempt()
		earlyNeed := withoutResource(effective, "network")
		if cpuLight {
			earlyNeed = withoutResource(earlyNeed, "cpu")
		}
		earlyCap := make(map[string]int, len(capacity))
		for k, v := range capacity {
			if k == "network" || (cpuLight && k == "cpu") {
				continue
			}
			earlyCap[k] = core.EffectiveCapacity(k, v)
		}
		if !signin {
			if over := core.OverCapacity(earlyNeed, earlyCap); len(over) > 0 {
				return http.StatusConflict, overCapacityBody(over)
			}
		}
		// C13：network 显式 0 = 真禁用；需要网络的任务直接拒绝（不落入网络让路/速率层）。
		if !signin && networkDisabled && effective["network"] > 0 {
			body := errBody("resource_busy", "network 已禁用（显式容量 0）；请通过 PUT/POST /api/resources 配置 network 容量后再申请网络任务")
			body["slot"] = "network"
			body["capacity"] = 0
			body["disabled"] = true
			return http.StatusConflict, body
		}
		// R3-V4 / C1 C14：速率模式下若“单请求本身”已超过总预算（非轻量），任何让路都无法
		// 满足整单；先直接拒绝，不向更低等级持有者发无效让路。轻量任务保留 burst 通道不变。
		if !signin && !networkDisabled && rateMode && networkClass != core.NetworkClassLight && networkKBps > rateBudget {
			body := errBody("resource_busy", fmt.Sprintf("network 单请求速率 %.0f KB/s 超过总预算 %.0f KB/s，无法通过让路满足", networkKBps, rateBudget))
			body["slot"] = "network"
			body["overBudget"] = true
			body["networkKBps"] = networkKBps
			body["rateBudgetKBps"] = rateBudget
			return http.StatusConflict, body
		}
		if !signin && !rateMode && !networkDisabled && effective["network"] > 0 && networkUsed+networkWeight > float64(networkCap)+1e-9 {
			// CARD-A：仅严格更高 P 级可请求低 P 级 network 租约让路；同级不互踢。
			if ok, body := s.requestNetworkYield(st, t, now, after); ok {
				return http.StatusConflict, body
			}
			holders := make([]map[string]any, 0, 4)
			retryAfterSec := 0
			for _, l := range admission.Leases {
				if l.Resources["network"] <= 0 {
					continue
				}
				eta := l.ExpiresAt.Std()
				secs := int(time.Until(eta).Seconds())
				if secs < 0 {
					secs = 0
				}
				if retryAfterSec == 0 || (secs > 0 && secs < retryAfterSec) {
					retryAfterSec = secs
				}
				holders = append(holders, map[string]any{
					"taskId": l.TaskID, "title": l.Title, "leaseId": l.ID,
					"class": core.NetworkClassOfLease(l), "weight": core.NetworkWeightOfLease(l),
					"networkKBps": l.NetworkKBps, "expiresAt": eta.Format(time.RFC3339),
				})
			}
			body := errBody("resource_busy", fmt.Sprintf("network 槽位不足：已用 %.2f/%.2f（stream .8 / bulk .6 / normal .15 / light .01）", networkUsed, float64(networkCap)))
			body["slot"] = "network"
			body["used"] = networkUsed
			body["capacity"] = networkCap
			body["weight"] = networkWeight
			body["networkClass"] = networkClass
			body["networkKBps"] = networkKBps
			body["holders"] = holders
			body["retryAfterSec"] = retryAfterSec
			return http.StatusConflict, body
		}
		// Phase2：可选速率预算（KB/s）。light 任务保留 burst 通道，不受速率预留限制；
		// budget=0 时关闭速率层，完全兼容旧行为。
		rateUsed := core.NetworkRateUsedKBps(admission.Leases)
		if !signin && rateMode && networkKBps > 0 && networkClass != core.NetworkClassLight &&
			rateUsed+networkKBps > rateBudget+1e-9 {
			if ok, body := s.requestNetworkYield(st, t, now, after); ok {
				return http.StatusConflict, body
			}
			holders := make([]map[string]any, 0, 4)
			retryAfterSec := 0
			for _, l := range admission.Leases {
				if l.Resources["network"] <= 0 {
					continue
				}
				eta := l.ExpiresAt.Std()
				secs := int(time.Until(eta).Seconds())
				if secs < 0 {
					secs = 0
				}
				if retryAfterSec == 0 || (secs > 0 && secs < retryAfterSec) {
					retryAfterSec = secs
				}
				holders = append(holders, map[string]any{
					"taskId": l.TaskID, "title": l.Title, "leaseId": l.ID,
					"class": core.NetworkClassOfLease(l), "weight": core.NetworkWeightOfLease(l),
					"networkKBps": l.NetworkKBps, "expiresAt": eta.Format(time.RFC3339),
				})
			}
			body := errBody("resource_busy", fmt.Sprintf("network 速率预算不足：已预留 %.0f/%.0f KB/s", rateUsed, rateBudget))
			body["slot"] = "network"
			body["rateUsedKBps"] = rateUsed
			body["rateBudgetKBps"] = rateBudget
			body["networkKBps"] = networkKBps
			body["holders"] = holders
			body["retryAfterSec"] = retryAfterSec
			return http.StatusConflict, body
		}
		// Phase3：CPU 短任务（≤15min 且不占前台）不占 CPU 槽位（cpuLight 已在网络/硬约束前算好）；
		// 只影响槽位，不跳过内存/GPU 判定。
		// network 由上面的权重/速率检查负责；余下资源仍走原有 int 槽位闸门。
		admitNeed := withoutResource(effective, "network")
		if cpuLight {
			admitNeed = withoutResource(admitNeed, "cpu")
		}
		admitCapacity := make(map[string]int, len(capacity))
		for k, v := range capacity {
			if k == "network" || (cpuLight && k == "cpu") {
				continue
			}
			admitCapacity[k] = core.EffectiveCapacity(k, v)
		}
		if signin {
			// 签到豁免会跳过槽位；这里把超占事实写进日志/审计，避免“看不见”。
			capMap := core.CapacityOf(st)
			for res, need := range effective {
				if need <= 0 {
					continue
				}
				info := core.SlotsOf(st.Leases, capMap, res)
				projected := info.Used + need
				if projected > info.Capacity {
					after(func() {
						log.Printf("[WARN] signin bypass: %s over commit %s (used %d / cap %d)", t.Title, res, projected, info.Capacity)
						RecordEvent(s.Server, "signin_overcommit", ActorOfRequest(r), map[string]any{
							"taskId": t.ID, "title": t.Title, "resource": res,
							"need": need, "used": projected, "capacity": info.Capacity,
						})
					})
				}
			}
		}
		if !signin {
			if ok, why := core.Allocate(admission.Leases, admitNeed, admitCapacity); !ok {
				// R2-42 / R3-V1 A4：单项需求本身超过总容量时，让路也不可能满足；
				// 直接解释拒绝，不向任何持有者发无效让路请求。（C14 已在网络让路前预检；
				// 这里保留兜底，覆盖网络之外资源或后续逻辑差异。）
				if over := core.OverCapacity(admitNeed, admitCapacity); len(over) > 0 {
					return http.StatusConflict, overCapacityBody(over)
				}
				// 只把「实际短缺资源」的持有者当作 blocker：CPU 容量 2 已用 1、再要 1
				// 时 CPU 并不短缺，不能把无关的 CPU 持有者算进来（R2-42 / A4）。
				blockers := core.ShortageBlockers(admission.Leases, admitNeed, admitCapacity)
				prioCtx := apibase.PriorityContext(st, now)
				cfg := preempt.DefaultConfig()
				holders := make([]map[string]any, 0, len(blockers))
				preemptable := len(blockers) > 0
				blockedByManual := false
				for _, b := range blockers {
					holder := FindTask(st, b.TaskID)
					if holder == nil {
						// 孤儿租约（任务记录已不在）：沿用 T20 之前的 P2 口径，避免改变历史行为。
						holder = &core.Task{ID: b.TaskID, Title: b.Title, Priority: "P2"}
					}
					l := preempt.FindLease(st, b.ID, "")
					needsManual := holder.NeedsManual ||
						(l != nil && l.YieldRequested != nil && l.YieldRequested.TimedOut)
					yieldable := priority.CanPreempt(*t, *holder, prioCtx)
					enriched := priority.Enrich(*holder, prioCtx)
					holders = append(holders, map[string]any{
						"taskId":       holder.ID,
						"title":        holder.Title,
						"leaseId":      b.ID,
						"expiresAt":    b.ExpiresAt.Std().Format(time.RFC3339),
						"yieldable":    yieldable && !needsManual,
						"needsManual":  needsManual,
						"priorityTier": enriched.PriorityTier,
					})
					if needsManual || !yieldable {
						preemptable = false
					}
					if needsManual {
						blockedByManual = true
					}
				}
				if preemptable {
					// 让路请求带宽限期（RequestYield 幂等：已有请求不刷新截止时间，防无限宽限）。
					var requestEvents []preempt.Event
					for i := range st.Leases {
						if !isBlockingLease(blockers, st.Leases[i].ID) {
							continue
						}
						if preempt.RequestYield(&st.Leases[i], *t, now, cfg) {
							l := st.Leases[i]
							requestEvents = append(requestEvents, preempt.Event{
								Kind: preempt.KindYieldRequested,
								Detail: map[string]any{
									"taskId": l.TaskID, "title": l.Title,
									"by": t.ID, "byTitle": t.Title,
									"graceSec": int(cfg.YieldGrace / time.Second),
									"deadline": l.YieldRequested.Deadline.Format(),
								},
							})
						}
					}
					after(func() { s.recordPreemptEvents(requestEvents, ActorOfRequest(r)) })
					retry := int(cfg.YieldGrace / time.Second)
					for i := range st.Leases {
						if !isBlockingLease(blockers, st.Leases[i].ID) {
							continue
						}
						if r := preempt.YieldRemaining(&st.Leases[i], now); r > 0 && r < retry {
							retry = r
						}
					}
					if retry < 5 {
						retry = 5
					}
					return http.StatusConflict, map[string]any{
						"error":         "yield_requested",
						"detail":        "已在请求让路（宽限期内到安全点释放后重试）",
						"retryAfterSec": retry,
						"graceSec":      int(cfg.YieldGrace / time.Second),
						"holders":       holders,
						"blockers":      blockers,
					}
				}
				if len(blockers) > 0 {
					whyWithCard := why
					if name := blockedCardName(cardModel, blockers); name != "" && !strings.Contains(whyWithCard, name) {
						whyWithCard += "（" + name + "）"
					}
					detail := "占用的任务不可让路（签到/游戏/手动/P-1）：" + blockedDetail(whyWithCard, holders)
					if blockedByManual {
						detail = "持有者让路超时/需人工处理（阶段 1 不杀进程）：" + blockedDetail(whyWithCard, holders)
					}
					body := errBody("blocked_by_non_yieldable", detail)
					body["holders"] = holders
					return http.StatusConflict, body
				}
				return http.StatusConflict, errBody("resource_busy", why)
			}
		}
		// 3.5) 按卡准入：槽位过了还要看「所选卡」的显存/算力。
		//     独显用该卡 nvidia-smi 数据（缺数据时只有整机唯一独显允许聚合探针兜底）；
		//     核显用共享显存预算 min(igpuSharedBudgetGB, RAM/4) 且只放小任务。
		if cardModel.Mode == gpucards.ModeCards && len(declaredCards) > 0 && !cardDecision.OK {
			return http.StatusConflict, errBody("resource_busy", cardDecision.Reason)
		}
		// 4) 资源准入（探针 + 账本）
		//
		// 卡模式下 GPU 已经按卡判过，这里用去掉卡键的任务副本调 Admit：既避免聚合
		// 探针（nvidia-smi 的 GPU 0）把 GPU 再判一遍、也避免 gpu:1 这种键被当成
		// 「未知资源」漏判。内存/CPU/前台/非 GPU 槽位仍由 Admit 原样判定。
		admitTask := t
		if cardModel.Mode == gpucards.ModeCards && len(declaredCards) > 0 {
			clone := *t
			clone.Resources = withoutCardKeys(effective)
			admitTask = &clone
		}
		if admitTask.Resources["network"] > 0 {
			clone := *admitTask
			clone.Resources = withoutResource(admitTask.Resources, "network")
			admitTask = &clone
		}
		if !signin {
			// 运行时队列批与 manual/local holder 的稳定冲突码；这里只读判定，
			// 不做自动 yield/抢占（本卡最小版）。
			// （真正的早停点在 slot/preempt 之前，见上方 core.IsQueueBatchTask。）
			if ok, why := core.Admit(admission, admitTask, probe, s.Policy); !ok {
				return http.StatusConflict, errBody("resource_busy", why)
			}
		}
		// 5) 全部准入条件满足后，才将移交和新租约一起写入状态。
		if handoffFrom != nil {
			st.Leases = admission.Leases
			handoffFrom.Status = core.TaskDone
			handoffFrom.LeaseID = ""
			handoffFrom.LastResult = "handoff"
			handoffFrom.Reason = "前台已移交给 " + t.ID
			t.ForegroundIntent = "takeover"
			t.TargetPID = req.TargetPID
		}
		ttl := t.DurationMin
		if req.TTLMin != nil && *req.TTLMin > 0 {
			ttl = *req.TTLMin
		}
		if ttl > 240 {
			ttl = 240
		}
		// T22 加固：记录调用方 PID（从请求的 TCP 源端口反查，客户端自报的 PID 一律不信）。
		// 反查失败 = 0：租约照发（调度不因此中断），但后续进程树上报与强杀会以
		// holder_unknown fail-closed 拒绝 —— 绝不把「没记录」当成「谁都行」。
		holderPID := s.RequestHolderPID(r.RemoteAddr)
		// T22 安全语义：holderPid 以服务端按 TCP 源端口反查为准，客户端自报 PID 不可信。
		// 反查不可用（0：非 Windows/测试环境/失败）时保留 v1 兼容回退到请求 pid，
		// 供 T46 自动绑定/过期判活使用；生产 Windows 服务模式反查正常，不会走回退。
		leaseHolderPID := holderPID
		if leaseHolderPID <= 0 {
			leaseHolderPID = req.PID
		}
		expiresAt := now.Add(time.Duration(ttl) * time.Minute)
		lease := core.Lease{
			ID:             "lease-" + core.NewID(8),
			TaskID:         t.ID,
			Title:          t.Title,
			BatchID:        t.BatchID,
			OnBehalfOf:     t.OnBehalfOf,
			MaxConcurrent:  t.MaxConcurrent,
			EstimatedItems: t.EstimatedItems,
			TargetPID:      t.TargetPID,
			Resources:      effective,
			CPUSlotExempt:  cpuLight,
			NetworkWeight:  networkWeight,
			NetworkClass:   networkClass,
			NetworkKBps:    networkKBps,
			// v1 契约：acquire 请求可带 pid（wrap-task 传自己的 PID），写进 holderPid。
			// v2 之前漏了这个字段，导致过期宽限判活永远拿不到 PID；T46 自动绑定也依赖它。
			HolderPID: leaseHolderPID,
			StartedAt: core.TimeOf(now),
			ExpiresAt: core.TimeOf(expiresAt),
		}
		if t.ForegroundIntent == "takeover" {
			lease.ForegroundMode = "takeover"
		}
		// T49：记录实际使用的卡（卡键 + 人话名称）。没有设备事实时为空，
		// omitempty 保证旧响应字节不变。
		if keys := gpucards.SplitCardKeys(effective); len(keys) == 1 {
			if card, ok := cardModel.CardByKey(keys[0]); ok {
				lease.GPUCard = keys[0]
				lease.GPUCardName = card.Name
			}
		}
		st.Leases = append(st.Leases, lease)
		t.Status = core.TaskRunning
		t.LeaseID = lease.ID
		// T49：任务上也记录「最近一次运行用的卡」（租约是权威占用，任务是历史解释）。
		t.GPUCard = lease.GPUCard
		t.GPUCardName = lease.GPUCardName
		// T24：开始跑了，清掉失败重试等待点（下一轮失败会重新算）。
		t.NextRetryAt = nil
		// 复制一份响应快照：规则引擎可能给 st.Tasks 追加任务（切片扩容），
		// 之后不能再依赖指向旧底层数组的 *t。
		taskOut := *t
		// T24：acquire 顺手推进一步规则引擎（事件触发规则看到本次 acquire）。
		// 无启用规则时 AdvanceRules 直接返回 nil，不采探针、无额外开销。
		ruleEvents := s.AdvanceRules(st, now, []ruleengine.Event{{
			Kind: core.RuleEventAcquire, TaskID: t.ID, TaskTitle: t.Title,
		}})
		body := map[string]any{"ok": true, "task": taskOut, "holderPid": holderPID}
		after(func() {
			s.RecordRuleEvents(ruleEvents, "arbiter")
			if lease.BatchID != "" {
				RecordEvent(s.Server, "runtime_batch_lease_acquired", ActorOfRequest(r), map[string]any{
					"taskId": taskOut.ID, "leaseId": lease.ID, "batchId": lease.BatchID,
					"onBehalfOf": lease.OnBehalfOf, "idempotent": false,
				})
			}
			// per-lease 上报令牌：明文只在本次响应返回一次，服务端只留 SHA-256 哈希
			// （内存索引，lease 存活期间有效；不落库、不进 /api/state、不进日志）。
			reportToken := s.IssueLeaseReportToken(lease.ID, expiresAt)
			lease.ReportTokenHash = s.LeaseReportTokenHash(lease.ID)
			leaseOut := lease
			body["reportToken"] = reportToken
			attachExecutionToken(s.Server, body, leaseOut.TaskID, leaseOut.ID, req.Execution, taskExplicit(&taskOut))
			// 签发已经落库。自动绑定是可选操作，仅成功时才回填实际核组。
			if st.Settings.CPUAffinityAuto {
				placement, applied := s.ApplyCommittedAffinity(lease, probe, ActorOfRequest(r))
				if applied {
					leaseOut.SuggestedCores = append([]int(nil), placement.SuggestedCores...)
					// 只增字段：告诉调用方实际绑了哪些核（wrap-task 日志/排障用）。
					body["cpuAffinity"] = map[string]any{
						"applied":  true,
						"cores":    placement.SuggestedCores,
						"mask":     placement.Mask,
						"strategy": placement.Strategy,
					}
				}
			}
			body["lease"] = leaseOut
			acquiredTaskID, acquiredLeaseID = leaseOut.TaskID, leaseOut.ID
		})
		return http.StatusOK, body
	})
	if committed && acquiredLeaseID != "" {
		if handoffEvent != nil && aw.status == http.StatusOK {
			RecordEvent(s.Server, "foreground_handoff", ActorOfRequest(r), handoffEvent)
		}
		logTaskEvent(r, "task acquired", acquiredTaskID, acquiredLeaseID)
	}
}

// replaceCardKey 把任务 resources 里的 GPU 卡键替换成实际落到的卡键
// （gpu:1 / igpu …），其余资源原样保留。key 为空时原样返回。
func replaceCardKey(res map[string]int, key string) map[string]int {
	if key == "" {
		return res
	}
	out := make(map[string]int, len(res))
	for k, v := range res {
		if gpucards.IsCardKey(k) {
			continue
		}
		out[k] = v
	}
	out[key] = 1
	return out
}

// priorityRank 越小优先级越高：P-1=0, P0=1 ... P3=4；非法/自动走 P2。
func priorityRank(tier string) int {
	switch tier {
	case "P-1":
		return 0
	case "P0":
		return 1
	case "P1":
		return 2
	case "P2":
		return 3
	case "P3":
		return 4
	}
	return 3
}

// requestNetworkYield 在 network 不足时，尝试让「严格更低优先级」的 network 租约让路。
// 只设置 yield 请求（由低优先级 wrapper 轮询后退出），不直接杀进程；同级/更高持有者不动。
func (s *Server) requestNetworkYield(st *core.State, t *core.Task, now time.Time, after apibase.AfterCommit) (bool, map[string]any) {
	ctx := apibase.PriorityContext(st, now)
	newTier := priority.Enrich(*t, ctx).PriorityTier
	newRank := priorityRank(newTier)
	bestIdx := -1
	bestRank := -1
	for i := range st.Leases {
		l := &st.Leases[i]
		if l.Resources["network"] <= 0 {
			continue
		}
		holder := FindTask(st, l.TaskID)
		if holder == nil || !core.IsYieldableWith(holder, st.Settings.SigninTitleCompat) {
			continue
		}
		holderTier := priority.Enrich(*holder, ctx).PriorityTier
		rank := priorityRank(holderTier)
		if rank <= newRank {
			continue
		}
		if bestIdx < 0 || rank > bestRank {
			bestIdx, bestRank = i, rank
		}
	}
	if bestIdx < 0 {
		return false, nil
	}
	l := &st.Leases[bestIdx]
	cfg := preempt.DefaultConfig()
	_ = preempt.RequestYield(l, *t, now, cfg)
	holders := []map[string]any{{
		"taskId": l.TaskID, "title": l.Title, "leaseId": l.ID,
		"class": core.NetworkClassOfLease(*l), "weight": core.NetworkWeightOfLease(*l),
		"networkKBps": core.NetworkKBpsOfLease(*l),
		"expiresAt":   l.ExpiresAt.Std().Format(time.RFC3339),
	}}
	detail, _ := json.Marshal(map[string]any{
		"byTaskId": t.ID, "byTitle": t.Title,
		"holderTaskId": l.TaskID, "holderTitle": l.Title, "leaseId": l.ID,
	})
	after(func() {
		_ = s.Store.AppendEvent("network_yield_requested", ActorOfRequest(nil), string(detail), now.Format("2006-01-02T15:04:05"))
	})
	body := errBody("yield_requested", "已请求低优先级任务让出 network，等待其退出后重试")
	body["code"] = "yield_requested"
	body["holders"] = holders
	body["retryAfterSec"] = int(cfg.YieldGrace / time.Second)
	body["yieldRequested"] = true
	return true, body
}

// withoutResource 复制一份去掉指定资源的资源表；不修改入参。
func withoutResource(res map[string]int, name string) map[string]int {
	out := make(map[string]int, len(res))
	for k, v := range res {
		if k == name {
			continue
		}
		out[k] = v
	}
	return out
}

// withoutCardKeys 复制一份「去掉 GPU 卡键」的资源表：卡模式下 GPU 已按卡判定，
// 调 core.Admit 时用它避免聚合探针把 GPU 再判一遍。
func withoutCardKeys(res map[string]int) map[string]int {
	out := make(map[string]int, len(res))
	for k, v := range res {
		if gpucards.IsCardKey(k) {
			continue
		}
		out[k] = v
	}
	return out
}

// blockedCardName 从真正挡路的租约资源里找卡名；不猜 cardDecision.Key。
func blockedCardName(model gpucards.Model, blockers []core.Lease) string {
	for _, b := range blockers {
		for key := range b.Resources {
			if !gpucards.IsCardKey(key) {
				continue
			}
			if card, ok := model.CardByKey(key); ok {
				return card.Name
			}
		}
	}
	return ""
}

// blockedDetail 生成 blocked_by_non_yieldable 的可读说明：真实资源不足 + 占用任务/租约/解锁时间。
// 不再用 cardDecision.Key 猜卡，也不输出「槽位不足：可用 1/1」这类自相矛盾文案。
// R3-V3 C16：detail 不再拼接任务标题（标题可能含路径/参数；外部 409 不得从拼接文本
// 重新泄漏）。只按任务 ID / 租约 ID / 解锁时间解释；受信桌面仍可在 holders[].title 看标题。
func blockedDetail(why string, holders []map[string]any) string {
	parts := make([]string, 0, len(holders))
	for _, h := range holders {
		taskID := strings.TrimSpace(fmt.Sprint(h["taskId"]))
		leaseID := strings.TrimSpace(fmt.Sprint(h["leaseId"]))
		expires := strings.TrimSpace(fmt.Sprint(h["expiresAt"]))
		hasTask := taskID != "" && taskID != "<nil>"
		hasLease := leaseID != "" && leaseID != "<nil>"
		if !hasTask && !hasLease {
			continue
		}
		part := ""
		if hasTask {
			part = "任务 " + taskID
		} else {
			part = "租约 " + leaseID
		}
		if hasLease && hasTask {
			part += " 租约 " + leaseID
		}
		if expires != "" && expires != "<nil>" {
			part += "，至 " + expires
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return why
	}
	return why + "；占用：" + strings.Join(parts, "、")
}

// isBlockingLease 判断租约 id 是否在冲突列表里（让路请求只发给真正挡路的租约）。
func isBlockingLease(blockers []core.Lease, leaseID string) bool {
	for _, b := range blockers {
		if b.ID == leaseID {
			return true
		}
	}
	return false
}

// isYieldResult 判断 release 的 result 是否是「到安全点主动让路」。
//
// v1 的 wrap-task.ps1 收到让路请求后按 result="yielded" 释放（退出码 4），
// 是阶段 1 唯一的内置让路信号；"preempted" 是给集成方更直白的等价别名。
func isYieldResult(result string) bool {
	r := strings.ToLower(strings.TrimSpace(result))
	return r == "yielded" || r == "preempted"
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID            string   `json:"id"`
		TaskID        string   `json:"taskId"`
		LeaseID       string   `json:"leaseId"`
		Result        string   `json:"result"`
		BatchID       string   `json:"batchId"`
		ExitCode      *int     `json:"exitCode"`
		DurationSec   *float64 `json:"durationSec"`
		RunStatusPath string   `json:"runStatusPath"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	// 兼容 taskId 和旧版 id。若同时给出 leaseId，必须匹配同一轮执行。
	if strings.TrimSpace(req.ID) == "" {
		req.ID = strings.TrimSpace(req.TaskID)
	}
	// CARD-2 可选字段校验（缺省 = 老行为）。
	if req.ExitCode != nil && (*req.ExitCode < 0 || *req.ExitCode > 255) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "exitCode 必须在 0..255"))
		return
	}
	if req.DurationSec != nil && (*req.DurationSec < 0 || math.IsNaN(*req.DurationSec) || math.IsInf(*req.DurationSec, 0)) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "durationSec 必须是非负数"))
		return
	}
	req.RunStatusPath = strings.TrimSpace(req.RunStatusPath)
	if len(req.RunStatusPath) > 512 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "runStatusPath 最长 512 字符"))
		return
	}
	// T70：成功释放租约后补一条结构化日志（taskId/leaseId/result/requestId）。
	var logTaskID, logLeaseID, logResult string
	var reportedFailure bool
	var reportedTitle, reportedResult, reportedRuleID string
	var releaseBatchID string
	committed := s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		now := s.CurTime()
		// R3-V3 C19（勘误）：保持 R1 已关闭的幂等契约——同时给 taskId 与不属于它的 leaseId 时
		// 返回 200 released:null 且**不释放任何租约**（TestR1_02_ReleaseRound/conflicting_pair
		// 明确钉住）；调用方必须核对 released 是否等于自己的 taskId；不引入 409 lease_mismatch。
		idx := -1
		for i := range st.Leases {
			l := &st.Leases[i]
			if req.LeaseID != "" {
				// 旧轮次迟到的 release 不能回退到按任务释放新租约。
				if l.ID != req.LeaseID || (req.ID != "" && l.TaskID != req.ID) {
					continue
				}
			} else if req.ID == "" || l.TaskID != req.ID {
				continue
			}
			idx = i
			break
		}
		if idx < 0 {
			// v1 的 release 是幂等的：没有匹配的租约也返回 ok
			return http.StatusOK, map[string]any{"ok": true, "released": nil}
		}
		lease := st.Leases[idx]
		taskID := lease.TaskID
		fgSeen, fgProc := s.LeaseForeground(lease.ID)
		if b := strings.TrimSpace(req.BatchID); b != "" && lease.BatchID != b {
			return http.StatusConflict, errBody("batch_mismatch", "batchId 与租约不一致")
		}
		releaseBatchID = lease.BatchID
		// T1 enforce：非 holder 的释放不再放行；桌面身份是已校验的逃生口。
		if !s.checkLeaseHolder(r, &lease, "lease_release") {
			return http.StatusForbidden, notLeaseHolderBody()
		}
		after(func() {
			s.ForgetLeaseForeground(lease.ID)
			s.ForgetLeaseReportToken(lease.ID)
		})
		// 实测耗时：租约从拿到到释放的真实时长，用于校准登记表里的 durationMin
		started := lease.StartedAt.Std()
		title := lease.Title

		// T21：让路 → 进入 preempted（暂停/中断快照），而不是 done。
		// 不记录实测耗时：被中断的一轮不是完整运行，拿去校准 durationMin 会失真。
		// 若租约上是一次已失效的请求（请求方被删/完成），降级为普通完成，避免多排一轮。
		if isYieldResult(req.Result) && !preempt.YieldRequestIsStale(st, &lease) {
			t := FindTask(st, taskID)
			if t != nil {
				snap, events := preempt.EnterPreempted(st, t, &lease, now, preempt.DefaultConfig())
				st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
				// T24：让路事件触发规则（例如「有任务被让路 → 发通知」）。
				ruleEvents := s.AdvanceRules(st, now, []ruleengine.Event{{
					Kind: core.RuleEventPreempt, TaskID: t.ID, TaskTitle: t.Title,
				}})
				after(func() {
					s.recordPreemptEvents(events, ActorOfRequest(r))
					s.RecordRuleEvents(ruleEvents, "arbiter")
				})
				logTaskID, logLeaseID, logResult = taskID, lease.ID, "preempted"
				body := map[string]any{
					"ok": true, "released": taskID, "result": req.Result,
					"preempted": true, "task": t,
				}
				if snap != nil {
					body["interrupt"] = snap
					body["requeueAt"] = snap.RequeueAt
				}
				return http.StatusOK, body
			}
			// 任务记录已不在：退回「只释放租约」，不造快照。
			st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
			logTaskID, logLeaseID = taskID, lease.ID
			return http.StatusOK, map[string]any{"ok": true, "released": taskID}
		}

		ended := now
		actualMin := ended.Sub(started).Minutes()
		if actualMin < 0 {
			actualMin = 0
		}
		st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
		logTaskID, logLeaseID, logResult = taskID, lease.ID, req.Result
		after(func() {
			fgSeenPtr := fgSeen
			s.RecordDuration(title, taskID, started, ended, actualMin, req.Result,
				apibase.RunResultFields{
					ExitCode: req.ExitCode, DurationSec: req.DurationSec, RunStatusPath: req.RunStatusPath,
					ForegroundSeen: &fgSeenPtr, ForegroundProcess: fgProc,
				})
		})

		// T24 任务队列 DAG 的状态机（失败 → 重试/放弃 → 级联依赖失败）：
		// 只有显式声明 maxAttempts>1 的任务才启用重试；没声明的保持 v1 语义
		// （release 一律 done），所以已有的 A/B 契约与调度脚本行为不变。
		var (
			retryOut         *taskqueue.RetryDecision
			failedDependents []taskqueue.Failure
			taskSignals      []ruleengine.Event
			finalStatus      core.TaskStatus
			finalAttempts    int
			finalFailure     string
			finalNextRetry   *core.Time
		)
		if t := FindTask(st, taskID); t != nil {
			t.LeaseID = ""
			// 正常完成/失败释放后，旧的人工标记不应继续污染状态。
			t.NeedsManual = false
			t.ManualReason = ""
			t.LastResult = strings.TrimSpace(req.Result)
			appliedRetry := false
			if isFailureResult(req.Result) {
				reason := "执行失败（result=" + strings.TrimSpace(req.Result) + "）"
				d := taskqueue.ApplyRetry(t, reason, now)
				if d.Enabled {
					appliedRetry = true
					retryOut = &d
					if d.Exhausted {
						failedDependents = taskqueue.FailDependents(st, t.ID, t.FailureReason, now)
						taskSignals = append(taskSignals, ruleengine.Event{
							Kind: core.RuleEventTaskFail, TaskID: t.ID, TaskTitle: t.Title,
						})
					} else {
						taskSignals = append(taskSignals, ruleengine.Event{
							Kind: core.RuleEventTaskRetry, TaskID: t.ID, TaskTitle: t.Title,
						})
					}
				} else {
					// 未启用重试：保持 v1 status=done，但保留报告失败事实并通知发起方/用户。
					t.ReportedFailure = reason
					reportedFailure = true
					reportedTitle, reportedResult = t.Title, t.LastResult
					reportedRuleID = ruleIDFromTaskOrigin(t.Origin)
				}
			}
			if !appliedRetry {
				t.Status = core.TaskDone
				if req.Result != "" {
					t.Reason = req.Result
				}
				taskSignals = append(taskSignals, ruleengine.Event{
					Kind: core.RuleEventTaskDone, TaskID: t.ID, TaskTitle: t.Title,
				})
				// 签到任务报成功 → 立刻解除窗口拦截，剩下的时间还给别人（v1 行为）
				if isSigninTask(st, t) {
					switch strings.ToLower(req.Result) {
					case "ok", "signed", "success", "done":
						apibase.MarkSigninDone(st, "", true, s.CurTime())
					}
				}
			}
			finalStatus = t.Status
			finalAttempts = t.Attempts
			finalFailure = t.FailureReason
			finalNextRetry = t.NextRetryAt
		}
		// 事件触发规则：release 是总事件，done/failed/retry 是细分事件。
		taskSignals = append(taskSignals, ruleengine.Event{
			Kind: core.RuleEventRelease, TaskID: taskID, TaskTitle: title,
		})
		ruleEvents := s.AdvanceRules(st, now, taskSignals)
		after(func() {
			s.RecordRuleEvents(ruleEvents, "arbiter")
			s.recordQueueEvents(retryOut, failedDependents, taskID, title, ruleIDFromStTask(st, taskID), now)
		})

		body := map[string]any{
			"ok": true, "released": taskID, "result": req.Result,
			"actualDurationMin": math.Round(actualMin*10) / 10,
		}
		// 只增字段：只有声明了重试策略（或真的转 failed）的任务才出现这些字段，
		// 普通任务的 release 响应字节与加功能前完全一致（A/B 契约不变）。
		if retryOut != nil {
			body["retryScheduled"] = retryOut.Retry
			body["attempts"] = finalAttempts
			body["exhausted"] = retryOut.Exhausted
			body["status"] = string(finalStatus)
			if finalNextRetry != nil {
				body["nextRetryAt"] = finalNextRetry
			}
		}
		if finalFailure != "" {
			body["failureReason"] = finalFailure
		}
		if len(failedDependents) > 0 {
			body["failedDependents"] = failedDependents
		}
		return http.StatusOK, body
	})
	if !committed || logLeaseID == "" {
		return
	}
	logTaskEvent(r, "lease released", logTaskID, logLeaseID, "result", logResult)
	s.RevokeExecutionTokensForTask(logTaskID)
	if releaseBatchID != "" {
		RecordEvent(s.Server, "runtime_batch_lease_released", ActorOfRequest(r), map[string]any{
			"taskId": logTaskID, "leaseId": logLeaseID, "batchId": releaseBatchID, "result": logResult,
		})
	}
	if reportedFailure {
		s.NotifyTaskReportedFailure(logTaskID, reportedTitle, reportedResult, reportedRuleID, req.ExitCode, req.RunStatusPath)
	}
}

// isFailureResult 判断 release 的 result 是否是「执行失败」。
//
// v1 没有失败语义（release 一律 done）；T24 只在任务显式声明了重试策略
// （maxAttempts>1）时才把 failed/fail/error 当作失败进入重试状态机。
func isFailureResult(result string) bool {
	r := strings.ToLower(strings.TrimSpace(result))
	return r == "failed" || r == "fail" || r == "error"
}

// recordQueueEvents 写任务队列 DAG 的状态机审计事件（重试排期/放弃/依赖级联失败）。
//
// 与 preempt 事件同一套旁路语义：写失败只记日志，不影响已经生效的状态。
// T58：最终失败/依赖失败同时投通知（重试排期不打扰——它还会自己跑）。
func (s *Server) recordQueueEvents(retry *taskqueue.RetryDecision, deps []taskqueue.Failure, taskID, title, ruleID string, now time.Time) {
	if retry != nil {
		detail := map[string]any{
			"taskId": taskID, "title": title,
			"attempts": retry.Attempts, "at": core.TimeOf(now).Format(),
		}
		if retry.Retry {
			RecordEvent(s.Server, KindTaskRetryScheduled, "arbiter", detail)
		} else {
			RecordEvent(s.Server, KindTaskFailed, "arbiter", detail)
			s.NotifyTaskFinalFailure(taskID, title, retry.Attempts, "", ruleID)
		}
	}
	for _, f := range deps {
		RecordEvent(s.Server, KindTaskDepFailed, "arbiter", map[string]any{
			"id": f.ID, "title": f.Title, "reason": f.Reason,
		})
		s.NotifyTaskDepFailed(f.ID, f.Title, f.Reason)
	}
}

func (s *Server) handleRenew(w http.ResponseWriter, r *http.Request) {
	// R3-V4 / C1 C16：非受信桌面的 /api/renew 响应（lease.title / yieldRequested.byTitle）脱敏；
	// 受信桌面保留原文。
	red := &apibase.RedactingResponseWriter{ResponseWriter: w, Enabled: !apibase.IsDesktopRequest(r)}
	defer red.Flush()
	w = red
	var req struct {
		ID      string `json:"id"`
		TTLMin  *int   `json:"ttlMin"`
		BatchID string `json:"batchId"`
		Hold    bool   `json:"hold"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		l := core.HolderLease(st.Leases, req.ID)
		if l == nil {
			return http.StatusNotFound, errBody("lease_not_found", "任务没有租约")
		}
		if b := strings.TrimSpace(req.BatchID); b != "" && l.BatchID != b {
			return http.StatusConflict, errBody("batch_mismatch", "batchId 与租约不一致")
		}
		if !s.checkLeaseHolder(r, l, "lease_renew") {
			return http.StatusForbidden, notLeaseHolderBody()
		}
		// 非 holder 已在 checkLeaseHolder 前拦截；这里不再重复审计。
		// 普通任务 TTL 上限 240；P-1/model 长持有租约允许到 12h，给桌面续租用。
		maxTTL := 240
		if t := FindTask(st, req.ID); t != nil && (t.Priority == "P-1" || t.Kind == "model") {
			maxTTL = 720
		}
		ttl := 30
		if req.TTLMin != nil {
			if *req.TTLMin < 1 || *req.TTLMin > maxTTL {
				return http.StatusBadRequest, errBody("invalid_param", fmt.Sprintf("ttlMin 必须在 1..%d", maxTTL))
			}
			ttl = *req.TTLMin
		}
		now := s.CurTime()
		if err := core.Renew(l, time.Duration(ttl)*time.Minute, now); err != nil {
			return http.StatusConflict, errBody("lease_expired", "租约已过期，请重新申请")
		}
		if l.BatchID != "" {
			after(func() {
				kind := "runtime_batch_lease_renewed"
				if req.Hold {
					kind = "runtime_batch_lease_held"
				}
				RecordEvent(s.Server, kind, ActorOfRequest(r), map[string]any{
					"taskId": req.ID, "batchId": l.BatchID, "hold": req.Hold,
				})
			})
		}
		body := map[string]any{"ok": true, "lease": l, "batchId": l.BatchID, "hold": req.Hold}
		// R3-V4 C16：外部只回白名单字段（lease 无 title/yieldRequested/processReport 等）；
		// 桌面保留完整续租信息。
		if !apibase.IsDesktopRequest(r) {
			body = apibase.RenewForExternal(body)
		}
		return http.StatusOK, body
	})
}

func (s *Server) handleTaskDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	var deletedID string
	s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		idx := -1
		for i := range st.Tasks {
			if st.Tasks[i].ID == req.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		// 删除前留一份副本：任务从 state 里拿掉后，审计事件还要记标题/原状态。
		cp := st.Tasks[idx]
		deleted := &cp
		// T1 enforce：带 active lease 的任务，非 holder 不得删除；无 lease 的清理保持兼容。
		for i := range st.Leases {
			if st.Leases[i].TaskID == req.ID {
				if !s.checkLeaseHolder(r, &st.Leases[i], "task_delete") {
					return http.StatusForbidden, notLeaseHolderBody()
				}
				break
			}
		}
		st.Tasks = append(st.Tasks[:idx], st.Tasks[idx+1:]...)
		for i := range st.Leases {
			if st.Leases[i].TaskID == req.ID {
				leaseID := st.Leases[i].ID
				after(func() { s.ForgetLeaseReportToken(leaseID) })
				st.Leases = append(st.Leases[:i], st.Leases[i+1:]...)
				break
			}
		}
		// 不在这里硬清别人租约上的 yieldRequested：保留请求标记，让 release/sweep
		// 通过 YieldRequestIsStale 判定“请求方已删”，避免把主动 yielded 误降级。
		after(func() {
			// 审计事件旁路写：失败只记日志，删除结果照旧成功。
			RecordTaskDeleted(s.Server, ActorOfRequest(r), deleted, obslog.RequestID(r))
			deletedID = deleted.ID
		})
		return http.StatusOK, map[string]any{"ok": true, "returnedDebts": []string{}}
	})
	if deletedID != "" {
		s.RevokeExecutionTokensForTask(deletedID)
		logTaskEvent(r, "task deleted", deletedID, "")
	}
}

// ---------- 让路查询 / 主动让路 / preempted 恢复（T21） ----------

// handleYield 同时服务两种让路调用：
//
//	GET  /api/yield?taskId=…   持有者轮询「有没有人在请我让路」（v1 语义，响应只增字段）
//	POST /api/yield {"taskId":…} 持有者上报「我已到安全点」→ 释放租约、进入 preempted
//
// POST 变体是为“能暂停的客户端”准备的：不需要等进程结束，到安全点即可让路；
// v1 的 wrap-task.ps1 走的是 release result=yielded 那条路，两者最终进同一个状态机。
func (s *Server) handleYield(w http.ResponseWriter, r *http.Request) {
	// R3-V4 / C1 C16：非受信桌面的 /api/yield 响应统一脱敏（GET 的 request.byTitle、POST 的
	// task.title 等）；受信桌面保留原文。
	red := &apibase.RedactingResponseWriter{ResponseWriter: w, Enabled: !apibase.IsDesktopRequest(r)}
	defer red.Flush()
	w = red
	switch r.Method {
	case http.MethodGet:
		s.handleYieldStatus(w, r)
	case http.MethodPost:
		s.handleYieldAck(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET / POST"))
	}
}

func (s *Server) handleYieldStatus(w http.ResponseWriter, r *http.Request) {
	taskID := r.URL.Query().Get("taskId")
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	l := core.HolderLease(st.Leases, taskID)
	if l == nil || l.YieldRequested == nil {
		writeJSON(w, http.StatusOK, map[string]any{"yield": false})
		return
	}
	body := map[string]any{
		"yield":         true,
		"request":       l.YieldRequested,
		"timedOut":      l.YieldRequested.TimedOut,
		"retryAfterSec": preempt.YieldRemaining(l, s.CurTime()),
	}
	if l.YieldRequested.Deadline != nil {
		body["deadline"] = l.YieldRequested.Deadline
	}
	// R3-V4 C16：外部调用者只回字段白名单（无 request.byTitle 等自由文本）；桌面保留完整。
	// request 在内部是 *core.YieldRequest 结构；外部先转成白名单 map（by/at/deadline），
	// 避免结构体直接回传时带出 byTitle，也便于白名单统一裁剪。
	if !apibase.IsDesktopRequest(r) {
		if yr := l.YieldRequested; yr != nil {
			req := map[string]any{"by": yr.By, "at": yr.At}
			if yr.Deadline != nil {
				req["deadline"] = yr.Deadline
			}
			body["request"] = req
		}
		body = apibase.YieldStatusForExternal(body)
	}
	writeJSON(w, http.StatusOK, body)
}

// handleYieldAck 处理持有者的「已到安全点」上报：释放租约并进入 preempted。
//
// 只有存在待处理让路请求时才允许（没有请求时让路没有意义，也避免调用方误把
// 正常释放变成 preempted）。租约不存在 → 404 lease_not_found。
func (s *Server) handleYieldAck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID string `json:"taskId"`
		ID     string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = strings.TrimSpace(req.ID)
	}
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "taskId 必填"))
		return
	}
	s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		now := s.CurTime()
		l := core.HolderLease(st.Leases, taskID)
		if l == nil {
			return http.StatusNotFound, errBody("lease_not_found", "任务没有租约（可能已结束）")
		}
		if l.YieldRequested == nil {
			return http.StatusConflict, errBody("no_yield_request", "没有待处理的让路请求，无需主动让路")
		}
		t := FindTask(st, taskID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		snap, events := preempt.EnterPreempted(st, t, l, now, preempt.DefaultConfig())
		for i := range st.Leases {
			if st.Leases[i].ID == l.ID {
				st.Leases = append(st.Leases[:i], st.Leases[i+1:]...)
				break
			}
		}
		// T24：让路事件触发规则（与 release result=yielded 路径同一套语义）。
		ruleEvents := s.AdvanceRules(st, now, []ruleengine.Event{{
			Kind: core.RuleEventPreempt, TaskID: t.ID, TaskTitle: t.Title,
		}})
		after(func() {
			s.recordPreemptEvents(events, ActorOfRequest(r))
			s.RecordRuleEvents(ruleEvents, "arbiter")
		})
		body := map[string]any{"ok": true, "preempted": true, "task": t}
		if snap != nil {
			body["interrupt"] = snap
			body["requeueAt"] = snap.RequeueAt
		}
		// R3-V4 C16：外部只回白名单字段（task/interrupt 无 title/byTitle/reason/preemptReason
		// 等自由文本）；桌面保留完整。
		if !apibase.IsDesktopRequest(r) {
			body = apibase.YieldAckForExternal(body)
		}
		return http.StatusOK, body
	})
}

// handleTaskResume 人工恢复一个 preempted 任务：立即回到 approved（可再次 acquire），
// 并清掉连续让路计数与「需人工处理」标记。
//
// 语义：POST /api/tasks/resume {"id":"task-xxx"}；只有 preempted 能恢复（其它状态 400）。
func (s *Server) handleTaskResume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		now := s.CurTime()
		if req.ID == "" {
			return http.StatusBadRequest, errBody("invalid_param", "id 不能为空")
		}
		t := FindTask(st, req.ID)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		if t.Status != core.TaskPreempted && !t.NeedsManual {
			return http.StatusBadRequest, errBody("invalid_param",
				"只有 preempted 或 needsManual 任务可以恢复，当前状态 "+string(t.Status))
		}
		resumed, events, ok := preempt.Resume(st, req.ID, now)
		if !ok || resumed == nil {
			return http.StatusConflict, errBody("bad_state", "恢复失败：任务状态已变化")
		}
		after(func() { s.recordPreemptEvents(events, ActorOfRequest(r)) })
		return http.StatusOK, map[string]any{"ok": true, "task": resumed, "interrupt": resumed.Interrupt}
	})
}

// ruleIDFromTaskOrigin 从任务 Origin（\"rule:<id>\"）解析规则 ID。
func ruleIDFromTaskOrigin(origin string) string {
	origin = strings.TrimSpace(origin)
	const prefix = "rule:"
	if strings.HasPrefix(origin, prefix) {
		return strings.TrimSpace(strings.TrimPrefix(origin, prefix))
	}
	return ""
}

// ruleIDFromStTask 从状态里找任务并解析规则 ID（找不到返回空）。
func ruleIDFromStTask(st *core.State, taskID string) string {
	if st == nil {
		return ""
	}
	if t := FindTask(st, taskID); t != nil {
		return ruleIDFromTaskOrigin(t.Origin)
	}
	return ""
}

// shapeWarnings 只做声明形状的可观测检查，不拒绝（P2a 的 dry-run/Audit 阶段）。
func shapeWarnings(t *core.Task) []string {
	var w []string
	_, fg := t.Resources["foreground"]
	hasGPU := len(gpucards.SplitCardKeys(t.Resources)) > 0
	switch strings.ToLower(strings.TrimSpace(t.Kind)) {
	case "game":
		if !fg {
			w = append(w, "kind=game 但未声明 foreground（实际可能占前台）")
		}
		if !hasGPU {
			w = append(w, "kind=game 但未声明 gpu（实际可能占显存）")
		}
	case "game-bg":
		if fg {
			w = append(w, "kind=game-bg 不应声明 foreground")
		}
	case "image", "video", "model":
		if !hasGPU {
			w = append(w, "kind="+t.Kind+" 但未声明 gpu（默认预算含显存）")
		}
	}
	return w
}

// overCapacityBody 构造「单项需求 > 总容量」的统一 409 响应（R3-V3 C14：网络让路前预检
// 与 Allocate 兜底共用同一文案/字段，避免两处漂移）。
func overCapacityBody(over map[string][2]int) map[string]any {
	keys := make([]string, 0, len(over))
	for k := range over {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s 需求 %d 份 > 总容量 %d 份", core.ResourceDisplay(k), over[k][0], over[k][1]))
	}
	detail := "申请量超过总容量，无法通过让路满足：" + strings.Join(parts, "；")
	body := errBody("resource_busy", detail)
	body["overCapacity"] = true
	return body
}

// foregroundFacts 组装拒绝响应里的前台事实。
//
// R2-31 / R3-V1 C3：原始窗口标题只给受信桌面（X-Arbiter-Client: desktop）保留；
// 普通本机第三方消费者/本机代理只拿到必要忙闲与拒绝解释（process/isGame/pid/...），
// 窗口标题脱敏为 "[redacted]"。窗口标题完整事实仍可由受信桌面经 /api/foreground 读取。
func foregroundFacts(p core.ProbeResult, r *http.Request) map[string]any {
	title := "[redacted]"
	if apibase.IsDesktopRequest(r) {
		title = p.ForegroundTitle
	}
	fg := map[string]any{
		"ok": p.ForegroundKnown, "pid": p.ForegroundPID,
		"process": p.ForegroundProcess, "title": title,
		"sessionId": p.ForegroundSessionID, "isGame": p.ForegroundIsGame,
		"idleSec": p.ForegroundIdleSec, "locked": p.ForegroundLocked, "away": p.ForegroundAway,
		"detected": apibase.OrEmpty(p.Foreground),
	}
	return fg
}

// registryPreapproved 只从服务端登记表派生 preapproved；不采信任务请求里的同名字段。
func registryPreapproved(st *core.State, title string) (bool, string, bool) {
	if st == nil {
		return false, "", false
	}
	t := strings.TrimSpace(title)
	for i := range st.Registry {
		e := st.Registry[i]
		if !e.Enabled {
			continue
		}
		if strings.EqualFold(e.Name, t) || strings.EqualFold(e.Title, t) {
			return e.Preapproved, e.Name, true
		}
	}
	return false, "", false
}

func attachExecutionToken(s *apibase.Server, body map[string]any, taskID, leaseID string, ex *struct {
	Module string `json:"module"`
	Action string `json:"action"`
}, explicit bool) {
	if ex == nil {
		return
	}
	token, expiresAt := s.IssueExecutionToken(taskID, leaseID, ex.Module, ex.Action, explicit)
	if token == "" {
		return
	}
	body["executionToken"] = token
	body["executionTokenExpiresAt"] = expiresAt.Format(time.RFC3339)
}

func taskExplicit(t *core.Task) bool {
	if t == nil {
		return false
	}
	return t.Manual || t.ApprovedAt != nil
}

func requiresExplicit(module, action string) bool {
	if module == "audio" && action == "clone" {
		return true
	}
	// 群聊原文外发到云模型属于数据外发，不能由 batch grant 自动放行。
	return module == "wechat-todo" && action == "summarize-cloud"
}
