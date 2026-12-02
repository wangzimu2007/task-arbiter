package tasks

// T22 加固第一轮：强制终止的「功能开关 + 密码保护」HTTP 端点。
//
// 端点（全部要求：本机 + 桌面端标记 + 正确 capability；详见 docs/API-v1.md）：
//
//	GET  /api/preempt/guard           → {enabled, configured, lockedSeconds}
//	POST /api/preempt/guard/enable    {password}                   首次设置密码并启用 / 验证后启用
//	POST /api/preempt/guard/disable   {password}                   验证后关闭（保留密码文件）
//	POST /api/preempt/guard/password  {oldPassword,newPassword}    改密码（撤销全部已发令牌）
//	POST /api/preempt/auth            {password}                   → {token, expiresAt}（默认 5 分钟）
//
// 安全约束：
//   - 密码/哈希/令牌绝不进日志、state、错误信息；审计只记动作与来源；
//   - 密码错误按来源限流（连续 5 次锁 60 秒），锁定期间返回 429 preempt_locked；
//   - 改密码 / 关闭开关都会撤销已签发的短时令牌（fail-closed）。

import (
	"errors"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// guardStatusBody 是 GET /api/preempt/guard 的响应体。
type guardStatusBody struct {
	Enabled       bool `json:"enabled"`
	Configured    bool `json:"configured"`
	LockedSeconds int  `json:"lockedSeconds"`
}

// requireDesktopGuard 是 guard 管理端点的统一闸门（本机 + 桌面标记 + capability）。
func (s *Server) requireDesktopGuard(w http.ResponseWriter, r *http.Request) bool {
	return s.RequireDesktopCapability(w, r)
}

// guardErrorResponse 把 apibase.GuardError 映射成 HTTP 状态码与错误体。
func guardErrorResponse(err error) (int, map[string]any) {
	var ge *apibase.GuardError
	if !errors.As(err, &ge) {
		return http.StatusInternalServerError, errBody("internal_error", "强制终止密码操作失败")
	}
	switch ge.Code {
	case apibase.GuardCodeLocked:
		body := errBody("preempt_locked", ge.Detail)
		body["retryAfterSec"] = ge.LockedSeconds
		return http.StatusTooManyRequests, body
	case apibase.GuardCodeBadPassword:
		body := errBody("bad_password", ge.Detail)
		if ge.LockedSeconds > 0 {
			body["retryAfterSec"] = ge.LockedSeconds
		}
		return http.StatusUnauthorized, body
	case apibase.GuardCodeWeakPassword:
		return http.StatusBadRequest, errBody("weak_password", ge.Detail)
	case apibase.GuardCodeNotConfigured:
		return http.StatusConflict, errBody("not_configured", ge.Detail)
	default:
		return http.StatusInternalServerError, errBody("internal_error", ge.Detail)
	}
}

// guardLockedSeconds 从错误里取「锁定剩余秒数」（非锁定错误返回 0）。
func guardLockedSeconds(err error) int {
	var ge *apibase.GuardError
	if errors.As(err, &ge) {
		return ge.LockedSeconds
	}
	return 0
}

// recordGuardFailureEvent 写一条 preempt_auth_failed 审计（不含密码，只记来源与动作）。
func (s *Server) recordGuardFailureEvent(r *http.Request, action string, lockedSeconds int) {
	RecordEvent(s.Server, preempt.KindPreemptAuthFailed, "desktop", map[string]any{
		"action":        action,
		"source":        apibase.GuardSourceForAudit(r.RemoteAddr),
		"lockedSeconds": lockedSeconds,
	})
}

// handlePreemptGuardStatus 处理 GET /api/preempt/guard。
func (s *Server) handlePreemptGuardStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireDesktopGuard(w, r) {
		return
	}
	settings, err := s.Store.Settings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, guardStatusBody{
		Enabled:       settings.ForceKillEnabled,
		Configured:    s.ForceKillConfigured(),
		LockedSeconds: s.PreemptLockedRemaining(r.RemoteAddr),
	})
}

// handlePreemptGuardEnable 处理 POST /api/preempt/guard/enable。
//
// 未配置过密码：校验策略 → 设置密码 → 打开开关；
// 已配置：校验密码 → 打开开关。两步都要求桌面 capability + 桌面身份。
//
// 复审 B（首启抢注）：未配置密码时，本机任何拿到桌面身份的进程都能「先下手为强」
// 设置密码。本轮做不到阻止（等身份层 cap+进程校验），所以至少让**首次启用**留一条
// 独立审计事件，用户在审计日志里能看到「谁在什么时候第一次设置了强杀密码」。
func (s *Server) handlePreemptGuardEnable(w http.ResponseWriter, r *http.Request) {
	if !s.requireDesktopGuard(w, r) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	firstTime := !s.ForceKillConfigured()
	if firstTime {
		// 首次启用 = 设置密码；密码策略错误由 SetForceKillPassword 返回 weak_password。
		if err := s.SetForceKillPassword(req.Password); err != nil {
			code, body := guardErrorResponse(err)
			writeJSON(w, code, body)
			return
		}
	} else if err := s.VerifyForceKillPasswordForManagement(r.RemoteAddr, req.Password); err != nil {
		s.recordGuardFailureEvent(r, "enable", guardLockedSeconds(err))
		code, body := guardErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	settingsOut, err := s.setForceKillEnabled(true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
		return
	}
	RecordEvent(s.Server, preempt.KindForceKillGuardEnabled, "desktop", map[string]any{
		"enabled": true,
	})
	if firstTime {
		// 同一请求里紧跟着写一条「首次设置密码」审计：含来源 IP 与 actor，
		// 不含密码/哈希（RecordEvent 的 detail 会被原样写进 events 表）。
		RecordEvent(s.Server, preempt.KindForceKillGuardFirstEnabled, "desktop", map[string]any{
			"firstTime": true,
			"source":    apibase.GuardSourceForAudit(r.RemoteAddr),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"enabled":    true,
		"configured": true,
		"firstTime":  firstTime,
		"settings":   settingsOut,
	})
}

// handlePreemptGuardDisable 处理 POST /api/preempt/guard/disable。
//
// 必须验证密码；关闭后保留密码文件（下次启用不用重设密码）。关闭即撤销已发令牌。
// 复审 C：管理端点用「不查锁定、不计数」的密码校验 —— auth 被刷锁时仍能关闭强杀。
func (s *Server) handlePreemptGuardDisable(w http.ResponseWriter, r *http.Request) {
	if !s.requireDesktopGuard(w, r) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if err := s.VerifyForceKillPasswordForManagement(r.RemoteAddr, req.Password); err != nil {
		s.recordGuardFailureEvent(r, "disable", guardLockedSeconds(err))
		code, body := guardErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	settingsOut, err := s.setForceKillEnabled(false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
		return
	}
	s.RevokePreemptTokens()
	RecordEvent(s.Server, preempt.KindForceKillGuardDisabled, "desktop", map[string]any{
		"enabled": false,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"enabled":    false,
		"configured": s.ForceKillConfigured(),
		"settings":   settingsOut,
	})
}

// handlePreemptGuardPassword 处理 POST /api/preempt/guard/password。
//
// 复审 C：管理端点用「不查锁定、不计数」的密码校验（auth 被刷锁时仍能改密码自救）。
func (s *Server) handlePreemptGuardPassword(w http.ResponseWriter, r *http.Request) {
	if !s.requireDesktopGuard(w, r) {
		return
	}
	var req struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if err := s.VerifyForceKillPasswordForManagement(r.RemoteAddr, req.OldPassword); err != nil {
		s.recordGuardFailureEvent(r, "password", guardLockedSeconds(err))
		code, body := guardErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	if err := s.SetForceKillPassword(req.NewPassword); err != nil {
		code, body := guardErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	RecordEvent(s.Server, preempt.KindForceKillPasswordChanged, "desktop", map[string]any{
		"passwordChanged": true,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "configured": true})
}

// handlePreemptAuth 处理 POST /api/preempt/auth：用密码换短时授权令牌。
func (s *Server) handlePreemptAuth(w http.ResponseWriter, r *http.Request) {
	if !s.requireDesktopGuard(w, r) {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if err := s.VerifyForceKillPassword(r.RemoteAddr, req.Password); err != nil {
		s.recordGuardFailureEvent(r, "auth", guardLockedSeconds(err))
		code, body := guardErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	token, expiresAt := s.IssuePreemptToken()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"token":     token,
		"expiresAt": core.TimeOf(expiresAt),
	})
}

// setForceKillEnabled 把功能开关写进 settings（不改密码文件），返回更新后的设置。
//
// 单独持锁走 Store.Load/Save：guard 端点需要自己决定错误响应，不能套 WithState
// （那会把错误体写死成 internal_error 且拿不到结果）。不打印任何密码相关内容。
func (s *Server) setForceKillEnabled(enabled bool) (core.Settings, error) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return core.Settings{}, err
	}
	st.Settings.ForceKillEnabled = enabled
	if err := s.Store.Save(st); err != nil {
		return core.Settings{}, err
	}
	return st.Settings, nil
}

// allowP1Desktop 判断「这次请求能不能创建/钉住 P-1 任务」，不行就直接写 403。
//
// P-1 是人工钦定的最高档（独占强杀发起权）：只允许本机桌面端 + 正确 capability。
// 注意这里**不是**走访问模式白名单 —— /api/tasks 与 /api/tasks/priority 在只读档
// 白名单里，光靠访问模式挡不住本机脚本自助建 P-1（review 实测攻击链第 4 步）。
func (s *Server) allowP1Desktop(w http.ResponseWriter, r *http.Request) bool {
	if apibase.IsLoopback(r.RemoteAddr) && apibase.IsDesktopRequest(r) &&
		s.DesktopCapabilityMatches(r.Header.Get(apibase.HeaderDesktopCap)) {
		return true
	}
	writeJSON(w, http.StatusForbidden, errBody("p1_requires_desktop",
		"P-1 是人工钦定的最高档，只能由桌面端设置（需要 X-Arbiter-Desktop-Cap）；普通本机脚本不能自助建/钉 P-1"))
	return false
}
