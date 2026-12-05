package api

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// QR 配对是旧手输码之外的**两阶段**安全流：
//
//	桌面签发 60s 一次性 QR 码 -> 手机 claim（创建 pending 请求，不发会话）
//	-> 桌面 pending 列表 -> 桌面 confirm -> 手机 status 轮询拿 cookie。
//
// 旧 /api/mobile/pair 保持原样；QR 路径全部在 /api/mobile/qr/ 下，独立状态机。
const (
	MobileQRCodePath    = "/api/mobile/qr/code"
	MobileQRClaimPath   = "/api/mobile/qr/claim"
	MobileQRStatusPath  = "/api/mobile/qr/status"
	MobileQRPendingPath = "/api/mobile/qr/pending"
	MobileQRConfirmPath = "/api/mobile/qr/confirm"

	mobileQRCodeTTL    = 60 * time.Second
	mobileQRRequestTTL = 2 * time.Minute
	mobileQRMaxCodes   = 8
	mobileQRMaxReqs    = 16
)

type mobileQRCode struct {
	hash      string
	expiresAt time.Time
}

type mobileQRRequest struct {
	id            string
	createdAt     time.Time
	expiresAt     time.Time
	status        string // pending / approved / denied
	host          string
	userAgent     string
	device        string
	model         string
	deviceName    string
	screen        string
	language      string
	timezone      string
	tailscaleUser string
	session       *mobileSessionRecord
	sessionToken  string
}

type mobileQRState struct {
	mu       sync.Mutex
	codes    []*mobileQRCode
	requests []*mobileQRRequest
}

var mobileQRStates sync.Map // *mobileAuth -> *mobileQRState

func qrState(ma *mobileAuth) *mobileQRState {
	if v, ok := mobileQRStates.Load(ma); ok {
		return v.(*mobileQRState)
	}
	st := &mobileQRState{}
	actual, _ := mobileQRStates.LoadOrStore(ma, st)
	return actual.(*mobileQRState)
}

// qrPruneLocked 清掉过期码/请求；过期请求的会话也不保留。
func (st *mobileQRState) qrPruneLocked(now time.Time) {
	keptCodes := st.codes[:0]
	for _, c := range st.codes {
		if now.Before(c.expiresAt) {
			keptCodes = append(keptCodes, c)
		}
	}
	st.codes = keptCodes
	keptReqs := st.requests[:0]
	for _, r := range st.requests {
		if now.Before(r.expiresAt) {
			keptReqs = append(keptReqs, r)
		}
	}
	st.requests = keptReqs
}

func mobileQRUserAgent(r *http.Request) string {
	ua := strings.TrimSpace(r.UserAgent())
	if len(ua) > 120 {
		ua = ua[:120]
	}
	return ua
}

// mobileDeviceLabel 从 UA 给出便于用户辨认的设备描述；只用于展示，绝不用于授权。
func mobileDeviceLabel(ua string) string {
	l := strings.ToLower(ua)
	switch {
	case strings.Contains(l, "harmonyos") || strings.Contains(l, "harmony"):
		return "鸿蒙 / HarmonyOS"
	case strings.Contains(l, "android"):
		return "Android"
	case strings.Contains(l, "iphone") || strings.Contains(l, "ipad"):
		return "iPhone / iPad"
	case strings.Contains(l, "windows"):
		return "Windows"
	case strings.Contains(l, "macintosh") || strings.Contains(l, "mac os"):
		return "macOS"
	case strings.Contains(l, "linux"):
		return "Linux"
	default:
		return "未知设备"
	}
}

// mobileModelFromUA 尽量从 UA 中提取机型代码；只用于展示，拿不到就空。
func mobileModelFromUA(ua string) string {
	if m := regexp.MustCompile(`(?i)HarmonyOS;\s*([^;)]+)`).FindStringSubmatch(ua); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	if m := regexp.MustCompile(`(?i)Android[^;]*;\s*([^;)]+?)\s+Build`).FindStringSubmatch(ua); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// handleQRCode 处理 POST /api/mobile/qr/code：桌面签发 60s 一次性 QR 码。
func (ma *mobileAuth) handleQRCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !ma.srv.RequireDesktopIdentity(w, r) {
		return
	}
	code, err := secureRandomToken(mobilePairingCodeBytes)
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
		return
	}
	now := ma.srv.CurTime()
	qr := qrState(ma)
	qr.mu.Lock()
	qr.qrPruneLocked(now)
	// 每次签发/刷新只保留当前这一个 QR 码：旧码立即失效，避免多个二维码同时可用。
	if len(qr.codes) >= mobileQRMaxCodes {
		qr.mu.Unlock()
		w.Header().Set("Retry-After", "30")
		apibase.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too_many_pairing_codes"})
		return
	}
	qr.codes = nil
	qr.codes = append(qr.codes, &mobileQRCode{hash: mobileHash(code), expiresAt: now.Add(mobileQRCodeTTL)})
	qr.mu.Unlock()
	ma.audit("mobile_qr_issued", "desktop", map[string]any{
		"expiresAt":  now.Add(mobileQRCodeTTL).Format(mobileTimeLayout),
		"ttlSeconds": int(mobileQRCodeTTL / time.Second),
	})
	host := ""
	if hosts := mobileAllowedHosts(); len(hosts) > 0 {
		host = hosts[0]
	}
	pairURL := ""
	if host != "" {
		pairURL = "https://" + host + "/m#qr=" + code
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"code":       code,
		"expiresAt":  now.Add(mobileQRCodeTTL).Format(mobileTimeLayout),
		"ttlSeconds": int(mobileQRCodeTTL / time.Second),
		"pairUrl":    pairURL,
	})
}

// handleQRClaim 处理 POST /api/mobile/qr/claim：手机提交 QR 码，创建待桌面确认的请求。
func (ma *mobileAuth) handleQRClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !mobileJSONContentType(r) {
		apibase.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "json_required"})
		return
	}
	var req struct {
		Code       string `json:"code"`
		DeviceName string `json:"deviceName"`
		Screen     string `json:"screen"`
		Language   string `json:"language"`
		Timezone   string `json:"timezone"`
	}
	if err := decodeMobileJSON(w, r, &req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "请求体不是合法 JSON"))
		return
	}
	code := normalizeMobilePairingCode(req.Code)
	if !validMobilePairingCode(code) {
		ma.failPairing(w, r, code)
		return
	}
	now := ma.srv.CurTime()
	qr := qrState(ma)
	qr.mu.Lock()
	qr.qrPruneLocked(now)
	matched := -1
	for i, c := range qr.codes {
		if subtleCompare(c.hash, mobileHash(code)) {
			matched = i
			break
		}
	}
	if matched < 0 {
		qr.mu.Unlock()
		ma.failPairing(w, r, code)
		return
	}
	qr.codes = append(qr.codes[:matched], qr.codes[matched+1:]...)
	if len(qr.requests) >= mobileQRMaxReqs {
		qr.mu.Unlock()
		apibase.WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too_many_pairing_requests"})
		return
	}

	token, err := secureRandomToken(mobileSessionTokenBytes)
	if err != nil {
		qr.mu.Unlock()
		apibase.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
		return
	}
	requestID, err := secureRandomToken(mobilePairingCodeBytes)
	if err != nil {
		qr.mu.Unlock()
		apibase.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
		return
	}
	sess := &mobileSessionRecord{
		id:         "ms-" + core.NewID(12),
		hash:       mobileHash(token),
		createdAt:  now,
		expiresAt:  now.Add(mobileSessionTTL),
		scopes:     mobileSessionScopes(),
		device:     mobileDeviceLabel(r.UserAgent()),
		model:      mobileModelFromUA(r.UserAgent()),
		deviceName: clipMobileDisplay(req.DeviceName, 48),
		screen:     clipMobileDisplay(req.Screen, 24),
		language:   clipMobileDisplay(req.Language, 24),
		timezone:   clipMobileDisplay(req.Timezone, 48),
		userAgent:  mobileQRUserAgent(r),
		lastSeenAt: now,
	}
	pairReq := &mobileQRRequest{
		id:            "qr-" + requestID,
		createdAt:     now,
		expiresAt:     now.Add(mobileQRRequestTTL),
		status:        "pending",
		host:          mobileAuditHost(r),
		userAgent:     mobileQRUserAgent(r),
		device:        mobileDeviceLabel(r.UserAgent()),
		model:         mobileModelFromUA(r.UserAgent()),
		tailscaleUser: strings.TrimSpace(r.Header.Get("Tailscale-User-Login")),
		session:       sess,
		sessionToken:  token,
	}
	pairReq.deviceName = clipMobileDisplay(req.DeviceName, 48)
	pairReq.screen = clipMobileDisplay(req.Screen, 24)
	pairReq.language = clipMobileDisplay(req.Language, 24)
	pairReq.timezone = clipMobileDisplay(req.Timezone, 48)
	qr.requests = append(qr.requests, pairReq)
	qr.mu.Unlock()

	ma.mu.Lock()
	ma.sessions = append(ma.sessions, sess)
	ma.mu.Unlock()
	ma.clearPairFailures(r, code)
	ma.audit("mobile_pair_requested", "mobile", map[string]any{
		"requestId": pairReq.id,
		"host":      pairReq.host,
		"expiresAt": pairReq.expiresAt.Format(mobileTimeLayout),
	})
	apibase.WriteJSON(w, http.StatusAccepted, map[string]any{
		"ok":          true,
		"status":      "pending",
		"requestId":   pairReq.id,
		"expiresAt":   pairReq.expiresAt.Format(mobileTimeLayout),
		"pollAfterMs": 1500,
	})
}

// handleQRStatus 处理 GET /api/mobile/qr/status：手机轮询；只有桌面 approve 后才发 cookie。
func (ma *mobileAuth) handleQRStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !mobileJSONContentType(r) {
		apibase.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "json_required"})
		return
	}
	var statusReq struct {
		RequestID string `json:"requestId"`
	}
	if err := decodeMobileJSON(w, r, &statusReq); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "请求体不是合法 JSON"))
		return
	}
	id := strings.TrimSpace(statusReq.RequestID)
	if id == "" {
		apibase.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	now := ma.srv.CurTime()
	qr := qrState(ma)
	qr.mu.Lock()
	qr.qrPruneLocked(now)
	var req *mobileQRRequest
	matched := -1
	for i, x := range qr.requests {
		if subtleCompare(x.id, id) {
			req = x
			matched = i
			break
		}
	}
	if req == nil {
		qr.mu.Unlock()
		apibase.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "request_not_found"})
		return
	}
	if req.status == "denied" {
		ma.removeQRSessionLocked(qr, matched)
		qr.mu.Unlock()
		apibase.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "pair_denied"})
		return
	}
	if req.status != "approved" {
		qr.mu.Unlock()
		apibase.WriteJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}
	// approved：一次性下发 cookie，然后删除请求。
	ma.setSessionCookie(w, req.sessionToken, req.session.expiresAt)
	// 只删配对请求，保留会话：cookie 刚要生效，删掉会话会让手机紧接着 401。
	removeQRRequestLocked(qr, matched)
	qr.mu.Unlock()
	ma.audit("mobile_paired", "mobile", map[string]any{
		"sessionId": req.session.id,
		"expiresAt": req.session.expiresAt.Format(mobileTimeLayout),
		"scopes":    req.session.scopes,
		"host":      req.host,
	})
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"status":    "approved",
		"expiresAt": req.session.expiresAt.Format(mobileTimeLayout),
		"scopes":    req.session.scopes,
	})
}

// removeQRRequestLocked 只删除配对请求，不碰已签发的会话。
func removeQRRequestLocked(qr *mobileQRState, idx int) {
	if idx < 0 || idx >= len(qr.requests) {
		return
	}
	qr.requests = append(qr.requests[:idx], qr.requests[idx+1:]...)
}

func (ma *mobileAuth) removeQRSessionLocked(qr *mobileQRState, idx int) {
	req := qr.requests[idx]
	qr.requests = append(qr.requests[:idx], qr.requests[idx+1:]...)
	if req.session == nil {
		return
	}
	ma.mu.Lock()
	for i := range ma.sessions {
		if ma.sessions[i] == req.session {
			ma.sessions = append(ma.sessions[:i], ma.sessions[i+1:]...)
			break
		}
	}
	ma.mu.Unlock()
}

// handleQRPending 处理 GET /api/mobile/qr/pending：桌面查看待确认请求。
func (ma *mobileAuth) handleQRPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !ma.srv.RequireDesktopIdentity(w, r) {
		return
	}
	now := ma.srv.CurTime()
	qr := qrState(ma)
	qr.mu.Lock()
	qr.qrPruneLocked(now)
	items := make([]map[string]any, 0, 4)
	for _, x := range qr.requests {
		if x.status != "pending" {
			continue
		}
		items = append(items, map[string]any{
			"requestId": x.id, "createdAt": x.createdAt.Format(mobileTimeLayout),
			"expiresAt": x.expiresAt.Format(mobileTimeLayout),
			"host":      x.host, "userAgent": x.userAgent,
			"device": x.device, "model": x.model, "deviceName": x.deviceName,
			"screen": x.screen, "language": x.language, "timezone": x.timezone,
			"tailscaleUser": x.tailscaleUser,
		})
	}
	qr.mu.Unlock()
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleQRConfirm 处理 POST /api/mobile/qr/confirm：桌面 approve/deny。
func (ma *mobileAuth) handleQRConfirm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !ma.srv.RequireDesktopIdentity(w, r) {
		return
	}
	var req struct {
		RequestID string `json:"requestId"`
		Approve   bool   `json:"approve"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err := json.Unmarshal(body, &req); err != nil || strings.TrimSpace(req.RequestID) == "" {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "需要 requestId 和 approve"))
		return
	}
	now := ma.srv.CurTime()
	qr := qrState(ma)
	qr.mu.Lock()
	qr.qrPruneLocked(now)
	found := false
	for _, x := range qr.requests {
		if subtleCompare(x.id, strings.TrimSpace(req.RequestID)) {
			if x.status != "pending" {
				qr.mu.Unlock()
				apibase.WriteJSON(w, http.StatusConflict, map[string]any{"error": "request_not_pending"})
				return
			}
			if req.Approve {
				x.status = "approved"
			} else {
				x.status = "denied"
			}
			found = true
			break
		}
	}
	qr.mu.Unlock()
	if !found {
		apibase.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "request_not_found"})
		return
	}
	kind := "mobile_pair_denied"
	if req.Approve {
		kind = "mobile_pair_confirmed"
	}
	ma.audit(kind, "desktop", map[string]any{"requestId": strings.TrimSpace(req.RequestID)})
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func subtleCompare(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func clipMobileDisplay(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len([]rune(s)) > max {
		return string([]rune(s)[:max])
	}
	return s
}
