package apibase

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// executionTokenRecord 是 broker 签发的一次性执行凭据。
// 只存内存：服务重启即失效；明文只返回给 acquire 调用方一次。
type executionTokenRecord struct {
	TaskID    string
	LeaseID   string
	Module    string
	Action    string
	ExpiresAt time.Time
	Explicit  bool
	Used      bool
}

const ExecutionTokenTTL = 5 * time.Minute

// IssueExecutionToken 为一次 lease 签发 execution token。
func (s *Server) IssueExecutionToken(taskID, leaseID, module, action string, explicit bool) (string, time.Time) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", time.Time{}
	}
	token := hex.EncodeToString(buf)
	exp := s.CurTime().Add(ExecutionTokenTTL)
	s.executionMu.Lock()
	if s.executionTokens == nil {
		s.executionTokens = map[string]*executionTokenRecord{}
	}
	s.executionTokens[token] = &executionTokenRecord{
		TaskID: strings.TrimSpace(taskID), LeaseID: strings.TrimSpace(leaseID),
		Module: strings.TrimSpace(module), Action: strings.TrimSpace(action),
		ExpiresAt: exp, Explicit: explicit,
	}
	s.executionMu.Unlock()
	return token, exp
}

// VerifyExecutionToken 原子消费一次 token；失败返回稳定错误码。
func (s *Server) VerifyExecutionToken(token, taskID, module, action string) (string, string, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "execution_required", false
	}
	s.executionMu.Lock()
	defer s.executionMu.Unlock()
	rec := s.executionTokens[token]
	if rec == nil || rec.Used {
		return "", "execution_invalid", false
	}
	if !s.CurTime().Before(rec.ExpiresAt) {
		return "", "execution_expired", false
	}
	if rec.TaskID != strings.TrimSpace(taskID) ||
		rec.Module != strings.TrimSpace(module) ||
		rec.Action != strings.TrimSpace(action) {
		return "", "execution_mismatch", false
	}
	rec.Used = true
	return rec.ExpiresAt.Format(time.RFC3339), "", rec.Explicit
}

// RevokeExecutionTokensForTask 清理某任务未消费的 token（release/delete 时调用）。
func (s *Server) RevokeExecutionTokensForTask(taskID string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	s.executionMu.Lock()
	for token, rec := range s.executionTokens {
		if rec.TaskID == taskID {
			delete(s.executionTokens, token)
		}
	}
	s.executionMu.Unlock()
}

// ServeExecutionVerify 是执行层在跑重 action 前的本地校验端点。
// 鉴权由 AccessMiddleware 统一处理；token 本身是能力凭据。
func (s *Server) ServeExecutionVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req struct {
		Token  string `json:"token"`
		TaskID string `json:"taskId"`
		Module string `json:"module"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_json", "执行凭据 JSON 无效"))
		return
	}
	if strings.TrimSpace(req.TaskID) == "" || strings.TrimSpace(req.Module) == "" || strings.TrimSpace(req.Action) == "" {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", "taskId/module/action 必填"))
		return
	}
	expiresAt, errCode, explicit := s.VerifyExecutionToken(req.Token, req.TaskID, req.Module, req.Action)
	if errCode != "" {
		WriteJSON(w, http.StatusForbidden, ErrBody(errCode, "执行凭据校验失败"))
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "taskId": strings.TrimSpace(req.TaskID),
		"module": strings.TrimSpace(req.Module), "action": strings.TrimSpace(req.Action),
		"expiresAt": expiresAt, "explicit": explicit,
	})
}
