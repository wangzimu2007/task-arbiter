// Package security 是「安全档位预设」领域：把三个分散的开关（AI 访问模式 /
// 严格模式 / 局域网访问）打包成用户能理解的档位。
//
// 为什么定义在**后端**：桌面设置抽屉只是调用方之一，T27 的 MCP 插件要在对话里
// 切档位、脚本也可能直接打 HTTP。表与语义只写一份（单一事实源），前端只负责展示
// 和后端返回的 current，不在 JS 里再拼一套「推荐组合」。
//
// 设计边界：
//   - 预设只改 aiAccessMode / localAuthRequired / lanAccess 三个字段；
//     lanPort 等其它设置保持原值（不做隐式写入）。
//   - custom 不是可应用档位：它只是「当前组合不在表里」的显示态。
//   - 默认值不变：不加任何初始化副作用，必须用户显式 POST 才改设置。
package security

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 档位 slug。英文 slug 是稳定标识（前端/ MCP 都用它），中文名只用于展示。
const (
	PresetOffline       = "offline"
	PresetLocalReadOnly = "local-readonly"
	PresetLocalWrite    = "local-write"
	PresetLANReadOnly   = "lan-readonly"
	PresetLANWrite      = "lan-write"
	// PresetCustom 是显示态，不是可应用档位：POST 传它会被 400 拒绝。
	PresetCustom = "custom"
)

// 风险等级：high 会改变访问边界（二次确认必须说清后果）。
const (
	DangerLow    = "low"
	DangerMedium = "medium"
	DangerHigh   = "high"
)

// presetAppliedKind 是审计事件的 kind（events 表）。
const presetAppliedKind = "security_preset_applied"

// Preset 是一个安全档位：三个开关的目标值 + 中文文案。
//
// JSON 字段名与前端约定一致；RequiresConfirm=true 的档位 POST 时必须 confirm=true
// （A 类 offline 与 D/D+ 类 lan-*：会改变访问边界，不能一次点击就生效）。
type Preset struct {
	Name              string `json:"name"`
	Label             string `json:"label"`
	Description       string `json:"description"`
	Risk              string `json:"risk"`
	Danger            string `json:"danger"`
	AIAccessMode      string `json:"aiAccessMode"`
	LocalAuthRequired bool   `json:"localAuthRequired"`
	LANAccess         bool   `json:"lanAccess"`
	RequiresConfirm   bool   `json:"requiresConfirm"`
}

// presets 是唯一档位表（顺序 = 前端卡片顺序：由宽到严）。
//
// 每一档都对应一个完整三元组；五个档位两两不同（测试锁定），这样 Match 才能
// 把任意设置唯一映射到「档位或自定义」。
var presets = []Preset{
	{
		Name:              PresetLocalReadOnly,
		Label:             "本机只读（推荐）",
		Description:       "AI 代理只能读、不能改；本机请求免令牌；局域网关闭。",
		Risk:              "只读只防改不防看：代理能读到任务/课表/设置，这些内容会进入它的上下文（云端模型等于上传）。",
		Danger:            DangerLow,
		AIAccessMode:      "readonly",
		LocalAuthRequired: false,
		LANAccess:         false,
	},
	{
		Name:              PresetLocalWrite,
		Label:             "本机可写",
		Description:       "AI 代理可读写本机 API；本机请求免令牌；局域网关闭。",
		Risk:              "代理能改任务、课表与设置，误操作会直接落库；仍只在本机，局域网/其它设备访问不到。",
		Danger:            DangerMedium,
		AIAccessMode:      "readwrite",
		LocalAuthRequired: false,
		LANAccess:         false,
	},
	{
		Name:              PresetOffline,
		Label:             "离线最严",
		Description:       "AI 代理完全禁止；本机请求也要令牌（严格模式）；局域网关闭。",
		Risk:              "代理全禁（桌面端不受影响）：外部脚本/MCP 调不通 API；本机请求也要令牌，忘记令牌的脚本会 403。",
		Danger:            DangerHigh,
		AIAccessMode:      "off",
		LocalAuthRequired: true,
		LANAccess:         false,
		RequiresConfirm:   true,
	},
	{
		Name:              PresetLANReadOnly,
		Label:             "局域网只读共享",
		Description:       "开放局域网访问（凭令牌），AI 代理只读；本机请求也要令牌（严格模式）。",
		Risk:              "开放局域网：同一网络内的设备凭令牌就能读到全部数据并带走；只读只防改不防看。",
		Danger:            DangerHigh,
		AIAccessMode:      "readonly",
		LocalAuthRequired: true,
		LANAccess:         true,
		RequiresConfirm:   true,
	},
	{
		Name:              PresetLANWrite,
		Label:             "局域网可写共享",
		Description:       "开放局域网访问（凭令牌）且 AI 代理可读写；本机请求也要令牌（严格模式）。",
		Risk:              "开放局域网且可写：同网段任何拿到令牌的设备都能改任务/课表/设置；令牌泄露等于控制权泄露。",
		Danger:            DangerHigh,
		AIAccessMode:      "readwrite",
		LocalAuthRequired: true,
		LANAccess:         true,
		RequiresConfirm:   true,
	},
}

// All 返回档位表副本（调用方改不到包内表）。
func All() []Preset {
	out := make([]Preset, len(presets))
	copy(out, presets)
	return out
}

// Lookup 按 slug 找可应用档位；custom / 未知名字返回 false。
func Lookup(name string) (Preset, bool) {
	name = strings.TrimSpace(name)
	for _, p := range presets {
		if p.Name == name {
			return p, true
		}
	}
	return Preset{}, false
}

// WidensExposure 判断「应用 target 档位」是否在放宽访问边界（T52 桌面身份闸的判据）。
//
// 背景（审计残留）：本接口为「逃生口」豁免了 AI 访问模式，readonly 档下本机任意
// 进程都能 POST 切到 lan-write —— 只读档等于形同虚设。T52 起：**放宽必须来自用户
// 自己的桌面端**（RequireDesktopIdentity：桌面标记 + capability + 进程镜像 pin），
// 收紧/同档重复应用仍允许本机代理调用（否则只读/off 下连降档都要桌面端，无法救急；
// 且降档不扩大任何暴露面）。
//
// 什么算放宽：
//   - 打开局域网（lanAccess false→true）—— 整机暴露面扩大，最严重；
//   - AI 访问模式变宽（off < readonly < readwrite）；
//   - 关掉严格模式（localAuthRequired true→false）—— 本机令牌闸门消失。
//
// 当前设置按归一后的三元组比较（空串=readonly，与 Match/中间件同规则）。
//
// T52 复审修复（P0）：旧实现在「关 LAN」时无条件 return false，把 AI 访问模式
// 变宽的判定一起跳过了 —— lan-readonly（readonly+严格模式+LAN）下，本机任意进程
// 只要带上可读的令牌（严格模式的本机令牌）就能 POST local-write，落库成
// readwrite + 免令牌，桌面前提完全绕过。关 LAN 只抵消「局域网暴露」这一项，
// **不能抵消** AI 写权限提升。
func WidensExposure(current core.Settings, target Preset) bool {
	// 先算与 LAN 无关的两项放宽：AI 访问模式变宽 / 严格模式被关掉。
	aiWidens := apibase.AccessModeRank(target.AIAccessMode) > apibase.AccessModeRank(current.AIAccessMode)
	strictLoosens := current.LocalAuthRequired && !target.LocalAuthRequired

	// 打开局域网：整机暴露面扩大，无条件算放宽（与其它项无关）。
	if target.LANAccess && !current.LANAccess {
		return true
	}
	// 关闭局域网：只有「AI 访问模式不变宽」时才算净收紧。
	//
	// 严格模式顺带关闭不算放宽：LAN 关掉后没有外部设备能连进来，而本机令牌文件
	// 对同用户进程可读，严格模式挡不住本机进程 —— 所以 lan-* → local-* 这种
	// 最常见收尾动作不该被要求桌面身份（否则会诱导用户一直开着 LAN）。
	// 但 AI 模式从 readonly 提到 readwrite 是实打实的权限扩大，必须要求桌面身份。
	if current.LANAccess && !target.LANAccess {
		return aiWidens
	}
	return aiWidens || strictLoosens
}

// Apply 把档位写进设置：只动三个访问控制字段，lanPort 等其它字段原样保留。
func Apply(settings *core.Settings, p Preset) {
	settings.AIAccessMode = p.AIAccessMode
	settings.LocalAuthRequired = p.LocalAuthRequired
	settings.LANAccess = p.LANAccess
}

// 归一化 AI 访问模式：空串 = 默认 readonly（与 apibase.AccessModeOrDefault 同规则）。
// 这里不调 apibase 的归一函数是为了让 Match 不依赖 HTTP 层，且测试可以从 core 层验证。
func normAIMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case "readwrite":
		return "readwrite"
	case "off":
		return "off"
	default:
		return "readonly"
	}
}

// Match 把当前设置映射成档位 slug；不匹配任何档位时返回 PresetCustom。
//
// 只看三个开关（aiAccessMode / localAuthRequired / lanAccess），lanPort 不参与：
// 端口不影响「档位」语义。
func Match(settings core.Settings) string {
	mode := normAIMode(settings.AIAccessMode)
	for _, p := range presets {
		if p.AIAccessMode == mode &&
			p.LocalAuthRequired == settings.LocalAuthRequired &&
			p.LANAccess == settings.LANAccess {
			return p.Name
		}
	}
	return PresetCustom
}

// Server = 安全域的处理器 + 共享基座。
type Server struct {
	*apibase.Server
}

// Register 把安全域路由挂到 mux 上。
func Register(mux *http.ServeMux, base *apibase.Server) {
	s := &Server{Server: base}
	mux.HandleFunc(apibase.SecurityPresetsPath, s.handlePresets)
	mux.HandleFunc(apibase.SecurityPresetPath, s.handleApplyPreset)
}

// writeJSON / errBody 是基座同名函数的包内薄别名（与其它领域包一致）。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }

// handlePresets 处理 GET /api/security/presets：
//
// 返回预设表 + 当前设置匹配到的档位（或 custom）+ 中文说明/风险文案，
// 前端据此画 6 张卡片并高亮当前档。
func (s *Server) handlePresets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	var settings core.Settings
	if s.Store != nil {
		st, err := s.Store.Settings()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", err.Error()))
			return
		}
		settings = st
	}
	current := Match(settings)
	currentLabel := "自定义"
	if p, ok := Lookup(current); ok {
		currentLabel = p.Label
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"presets":      All(),
		"custom":       map[string]any{"name": PresetCustom, "label": "自定义", "description": "当前组合不匹配任何预设，保留手动设置。"},
		"current":      current,
		"currentLabel": currentLabel,
		// 当前三个开关的原值（前端用来判断「原为 X」并回填控件）；只读，不含令牌。
		// aiAccessMode 归一后返回：空串 = 默认 readonly，调用方（桌面端 / MCP）不用再记默认规则。
		"settings": map[string]any{
			"aiAccessMode":      normAIMode(settings.AIAccessMode),
			"localAuthRequired": settings.LocalAuthRequired,
			"lanAccess":         settings.LANAccess,
			"lanPort":           settings.LANPort,
		},
	})
}

// applyPresetRequest 是 POST /api/security/preset 的请求体。
type applyPresetRequest struct {
	Name    string `json:"name"`
	Confirm bool   `json:"confirm"`
}

// handleApplyPreset 处理 POST /api/security/preset。
//
// 访问控制：
//   - 仅本机（非 loopback 403 unauthorized；中间件已按令牌先拦一层，这里再兜底）；
//   - 严格模式下的令牌校验在中间件第 1 步，本函数不重复实现。
//
// 语义：
//   - name 必须是 5 个可应用档位之一，custom 也拒绝（它不是可应用档位）；
//   - RequiresConfirm 的档位（offline / lan-*）必须 confirm=true，否则 400 confirm_required；
//   - 只写三个访问控制字段，lanPort 不动；lanAccess 变化 → restartRequired=true；
//   - 成功后写一条审计事件 security_preset_applied（含旧值→新值、来源=api、是否 confirm）。
func (s *Server) handleApplyPreset(w http.ResponseWriter, r *http.Request) {
	if !apibase.IsLoopback(r.RemoteAddr) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req applyPresetRequest
	if !s.Decode(w, r, &req) {
		return
	}
	preset, ok := Lookup(req.Name)
	if !ok {
		writeJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param",
			"name 必须是 offline / local-readonly / local-write / lan-readonly / lan-write 之一"))
		return
	}
	if preset.RequiresConfirm && !req.Confirm {
		writeJSON(w, http.StatusBadRequest, apibase.ErrBody("confirm_required",
			fmt.Sprintf("「%s」会改变访问边界（%s），需要 confirm=true 明确确认", preset.Label, preset.Description)))
		return
	}

	// T52 桌面身份闸：放宽档位必须来自用户自己的桌面端（见 WidensExposure 注释）。
	// 读当前设置失败时按「空设置（= 最严格的 readonly/本机）」保守判断：此时放宽
	// 会被要求桌面身份，收紧照旧放行。
	current := core.Settings{}
	if s.Store != nil {
		if st, err := s.Store.Settings(); err == nil {
			current = st
		} else {
			log.Printf("警告：读当前设置失败，档位切换按最严格基线判断是否需桌面身份：%v", err)
		}
	}
	if WidensExposure(current, preset) && !s.RequireDesktopIdentity(w, r) {
		return
	}

	var oldSettings, newSettings core.Settings
	var restartRequired bool
	s.Lock()
	err := s.Store.Update(func(st *core.State) error {
		oldSettings = st.Settings
		Apply(&st.Settings, preset)
		newSettings = st.Settings
		// lanAccess 决定监听地址（启动时定），变了要重启；其它两个立即生效。
		restartRequired = st.Settings.LANAccess != oldSettings.LANAccess
		return nil
	})
	s.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", err.Error()))
		return
	}

	// 严格模式从关→开时要保证令牌已存在：本机请求此后都要令牌，而令牌是懒生成的
	// （/api/lan-info 在严格模式下也要令牌），不提前生成会把自己锁在门外。
	// 与 admin.handleSettings 的处理保持一致，这里不复制别的逻辑。
	if newSettings.LocalAuthRequired && !oldSettings.LocalAuthRequired {
		s.LANToken()
		log.Printf("安全档位 %s 开启了严格模式：本机请求也要令牌（令牌文件 %s）", preset.Name, s.LANTokenPath())
	}

	// 审计：写失败不影响「设置已经改了」这个事实，只记日志（events 表只增不改结构）。
	// actor 按请求来源记：桌面端（X-Arbiter-Client: desktop）→ "desktop"，其它客户端 → "api"
	// （T33：以前一律写 "api"，桌面端点档位也会被记成 API 触发，审计日志看不准"谁做的"）。
	actor := "api"
	if strings.EqualFold(r.Header.Get(apibase.HeaderClient), apibase.ClientDesktop) {
		actor = "desktop"
	}
	if detail, err := json.Marshal(map[string]any{
		"preset":  preset.Name,
		"from":    accessTriple(oldSettings),
		"to":      accessTriple(newSettings),
		"confirm": req.Confirm,
		"source":  actor,
	}); err != nil {
		log.Printf("警告：安全档位审计事件序列化失败：%v", err)
	} else if err := s.Store.InsertEvent(presetAppliedKind, actor, string(detail), s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：安全档位审计事件写入失败（设置已生效）：%v", err)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"name":            preset.Name,
		"settings":        newSettings,
		"restartRequired": restartRequired,
	})
}

// accessTriple 取出审计事件里的三个访问控制字段（旧值/新值的紧凑表示）。
func accessTriple(s core.Settings) map[string]any {
	return map[string]any{
		"aiAccessMode":      normAIMode(s.AIAccessMode),
		"localAuthRequired": s.LocalAuthRequired,
		"lanAccess":         s.LANAccess,
	}
}
