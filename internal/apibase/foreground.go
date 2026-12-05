package apibase

import (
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
	OK        bool      `json:"ok"`
	PID       int       `json:"pid,omitempty"`
	Process   string    `json:"process,omitempty"`
	Title     string    `json:"title,omitempty"`
	SessionID uint32    `json:"sessionId,omitempty"`
	Source    string    `json:"source,omitempty"`
	Locked    bool      `json:"locked,omitempty"`
	IdleSec   *int64    `json:"idleSec,omitempty"`
	SampledAt time.Time `json:"sampledAt,omitempty"`
}

// ForegroundTTL 是上报事实对展示/准入可用的最长年龄。
//
// 准入用更严格的新鲜度：超过 TTL 即 unknown，绝不把陈旧事实当 free。
const ForegroundTTL = 5 * time.Second

// SetForegroundReport 保存最新前台事实（覆盖旧值）。
func (s *Server) SetForegroundReport(rep ForegroundReport) {
	rep.Process = strings.ToLower(strings.TrimSpace(rep.Process))
	rep.Title = strings.TrimSpace(rep.Title)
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
	if !ok || !rep.OK || rep.PID <= 0 {
		p.ForegroundKnown = false
		return
	}
	p.ForegroundKnown = true
	p.ForegroundPID = rep.PID
	p.ForegroundProcess = strings.ToLower(strings.TrimSpace(rep.Process))
	p.ForegroundTitle = strings.TrimSpace(rep.Title)
	p.ForegroundSessionID = rep.SessionID
	proc := strings.TrimSuffix(strings.ToLower(p.ForegroundProcess), ".exe")
	patterns := s.ForegroundPatterns
	if len(patterns) == 0 {
		patterns = p.Foreground
	}
	for _, g := range patterns {
		gg := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(g)), ".exe")
		if gg != "" && (strings.Contains(proc, gg) || strings.Contains(gg, proc)) {
			p.ForegroundIsGame = true
			break
		}
	}
}
