package tasks

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// HeaderUserApproveToken 是桌面端签发的一次性「用户明确授权」头。
// 脚本拿 token 调 /api/approve；模型/普通本机进程拿不到 token，仍不能自批。
const HeaderUserApproveToken = apibase.HeaderUserApproveToken

const userApproveTokenTTL = 5 * time.Minute

type userApproveToken struct {
	ExpiresAt time.Time
	Reason    string
}

func (s *Server) issueUserApproveToken(reason string, now time.Time) (string, time.Time) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", time.Time{}
	}
	tok := "uat_" + hex.EncodeToString(buf)
	exp := now.Add(userApproveTokenTTL)
	s.approveMu.Lock()
	if s.approveTokens == nil {
		s.approveTokens = map[string]userApproveToken{}
	}
	s.approveTokens[tok] = userApproveToken{ExpiresAt: exp, Reason: strings.TrimSpace(reason)}
	s.approveMu.Unlock()
	return tok, exp
}

func (s *Server) consumeUserApproveToken(tok string, now time.Time) (string, bool) {
	s.approveMu.Lock()
	defer s.approveMu.Unlock()
	rec, ok := s.approveTokens[tok]
	if !ok {
		return "", false
	}
	delete(s.approveTokens, tok) // 单次使用，无论是否过期
	if !now.Before(rec.ExpiresAt) {
		return "", false
	}
	return rec.Reason, true
}

func (s *Server) handleIssueUserApproveToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "reason 必填：记录用户授权原话"))
		return
	}
	tok, exp := s.issueUserApproveToken(reason, s.CurTime())
	if tok == "" {
		writeJSON(w, http.StatusInternalServerError, errBody("internal_error", "生成 token 失败"))
		return
	}
	RecordEvent(s.Server, "user_approve_token_issued", "desktop", map[string]any{
		"reason": reason, "expiresAt": exp.Format(time.RFC3339), "ttlSec": int(userApproveTokenTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "token": tok, "expiresAt": exp.Format(time.RFC3339),
		"header": HeaderUserApproveToken, "ttlMin": 5,
	})
}
