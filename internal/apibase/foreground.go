package apibase

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ForegroundReport 是用户会话代理上报的真实前台事实。
//
// 服务端只把这份事实放内存（TTL 快照），不写 core.State：心跳不应触发
// SQLite 写入；服务重启后事实清零 = unknown（fail-closed），而不是 free。
type ForegroundReport struct {
	OK            bool      `json:"ok"`
	PID           int       `json:"pid,omitempty"`
	Process       string    `json:"process,omitempty"`
	Title         string    `json:"title,omitempty"`
	Path          string    `json:"path,omitempty"`
	SessionID     uint32    `json:"sessionId,omitempty"`
	Source        string    `json:"source,omitempty"`
	Locked        bool      `json:"locked,omitempty"`
	IdleSec       *int64    `json:"idleSec,omitempty"`
	SampledAt     time.Time `json:"sampledAt,omitempty"`
	ProviderToken string    `json:"providerToken,omitempty"`
}

// ForegroundTTL 是上报事实对展示/准入可用的最长年龄。
//
// 准入用更严格的新鲜度：超过 TTL 即 unknown，绝不把陈旧事实当 free。
const ForegroundTTL = 5 * time.Second

// SetForegroundReport 保存最新前台事实（覆盖旧值）。
func (s *Server) SetForegroundReport(rep ForegroundReport) {
	rep.Process = strings.ToLower(strings.TrimSpace(rep.Process))
	rep.Title = strings.TrimSpace(rep.Title)
	rep.Path = strings.ToLower(strings.TrimSpace(rep.Path))
	if rep.Source == "" {
		rep.Source = "desktop"
	}
	now := time.Now()
	if rep.SampledAt.IsZero() || rep.SampledAt.After(now.Add(5*time.Second)) {
		rep.SampledAt = now
	}
	s.foregroundMu.Lock()
	s.foregroundRep = rep
	s.foregroundRecv = now
	s.foregroundMu.Unlock()
	// P1：把真实前台归因到活跃租约的进程树，供 history 记录 foregroundSeen。
	s.noteLeaseForeground(rep)
}

// ForegroundReport 返回最新事实；超过 TTL 返回 ok=false（unknown）。
func (s *Server) ForegroundReport() (ForegroundReport, bool) {
	s.foregroundMu.RLock()
	rep, recv := s.foregroundRep, s.foregroundRecv
	s.foregroundMu.RUnlock()
	if recv.IsZero() || time.Since(recv) > ForegroundTTL {
		return ForegroundReport{}, false
	}
	return rep, true
}

// HeaderForegroundProvider 是 provider token 的请求头名（仅内部桌面进程使用）。
const HeaderForegroundProvider = "X-Arbiter-Foreground-Token"

// ServeForegroundProviderToken 由**完整桌面身份**签发一次性进程 token；不算业务权限。
func (s *Server) ServeForegroundProviderToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	if !s.RequireDesktopIdentity(w, r) {
		return
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		WriteJSON(w, http.StatusInternalServerError, ErrBody("internal_error", "随机源失败"))
		return
	}
	token := hex.EncodeToString(buf)
	s.foregroundMu.Lock()
	s.foregroundToken = token
	s.foregroundMu.Unlock()
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "token": token})
}

func (s *Server) foregroundTokenOK(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	s.foregroundMu.RLock()
	want := s.foregroundToken
	s.foregroundMu.RUnlock()
	if want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1
}

// ServeForegroundReport 接收用户会话代理的真实前台上报（桌面 capability）。
func (s *Server) ServeForegroundReport(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var rep ForegroundReport
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&rep); err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json", "前台事实 JSON 无效"))
		return
	}
	if rep.PID < 0 {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", "pid 不能为负"))
		return
	}
	if !s.foregroundTokenOK(rep.ProviderToken) {
		WriteJSON(w, http.StatusForbidden, ErrBody("provider_token_required", "前台事实必须带有效 provider token"))
		return
	}
	rep.ProviderToken = ""
	if len(rep.Title) > 256 {
		rep.Title = rep.Title[:256]
	}
	s.SetForegroundReport(rep)
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ServeForeground 返回当前前台事实（只读，桌面能力；无事实返回 ok=false）。
func (s *Server) ServeForeground(w http.ResponseWriter, r *http.Request) {
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	rep, ok := s.ForegroundReport()
	WriteJSON(w, http.StatusOK, map[string]any{"ok": ok, "foreground": rep, "ttlSec": int(ForegroundTTL / time.Second)})
}

// ApplyForegroundReport 把用户会话 provider 的最新事实合并进 ProbeResult。
//
// 只读缓存，不持状态锁；调用方应在 acquire 的状态锁外先取 probe，再在锁内用它。
// 事实过期/缺失时 ForegroundKnown=false：绝不用旧的进程存在列表冒充“未知”。
func (s *Server) ApplyForegroundReport(p *core.ProbeResult) {
	if p == nil {
		return
	}
	rep, ok := s.ForegroundReport()
	if !ok {
		p.ForegroundKnown = false
		return
	}
	// 即使拿不到可见前台窗口（锁屏/安全桌面/provider 降级为 OK=false），
	// Locked/IdleSec 仍是有效事实：不能因为 PID=0 就丢掉它们，否则 acquire
	// 会把“用户锁屏离开”误判成“有前台窗口”，进而被进程列表兜底拒绝。
	if rep.IdleSec != nil {
		idle := *rep.IdleSec
		// 防御性钳制：provider 若仍上报 32 位回绕后的巨大 idle（如 4.29e9 秒），
		// 不能把正在使用电脑的用户误判为“离场”。超过可信上限（约 24.8 天）的
		// idle 无法可靠判断，按 0（保守留在场）处理；正常 299/300 秒边界不受影响。
		// 真实采集端已在 foreground_windows.go 按 32 位模差修复（R2-11 / B2）。
		if idle < 0 || idle > 0x7FFFFFFF/1000 {
			idle = 0
		}
		p.ForegroundIdleSec = idle
	}
	p.ForegroundLocked = rep.Locked
	if !rep.OK || rep.PID <= 0 {
		p.ForegroundKnown = false
		return
	}
	p.ForegroundKnown = true
	p.ForegroundPID = rep.PID
	p.ForegroundProcess = strings.ToLower(strings.TrimSpace(rep.Process))
	p.ForegroundTitle = strings.TrimSpace(rep.Title)
	p.ForegroundPath = strings.ToLower(strings.TrimSpace(rep.Path))
	p.ForegroundSessionID = rep.SessionID
	patterns := s.ForegroundPatterns
	if len(patterns) == 0 {
		patterns = p.Foreground
	}
	if foregroundGameMatch(p.ForegroundProcess, p.ForegroundTitle, p.ForegroundPath, patterns) {
		p.ForegroundIsGame = true
	}
}

// foregroundGameMatch 判定前台窗口是否游戏：模式可匹配进程名（兼容原逻辑）、
// 窗口标题或完整安装路径。后两者用于进程名随版本变化的游戏（如鸣潮 4.0 的
// Client-Win64-Shipping.exe，路径含 Wuthering Waves、标题「鸣潮」）。
func foregroundGameMatch(process, title, path string, patterns []string) bool {
	proc := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(process)), ".exe")
	tt := strings.ToLower(strings.TrimSpace(title))
	pp := strings.ToLower(strings.TrimSpace(path))
	for _, g := range patterns {
		gg := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(g)), ".exe")
		if gg == "" {
			continue
		}
		if proc != "" && (strings.Contains(proc, gg) || strings.Contains(gg, proc)) {
			return true
		}
		if tt != "" && strings.Contains(tt, gg) {
			return true
		}
		if pp != "" && strings.Contains(pp, gg) {
			return true
		}
	}
	return false
}
