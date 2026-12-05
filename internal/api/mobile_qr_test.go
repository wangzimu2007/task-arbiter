package api

import (
	"net/http"
	"testing"
)

func TestMobileQRDesktopConfirmation(t *testing.T) {
	s, _ := newMobileTestServer(t)

	rec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileQRCodePath, headers: mobileDesktopHeaders(s),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("签发 QR 码应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMobileBody(t, rec)
	code, _ := body["code"].(string)
	if code == "" || body["pairUrl"] == "" {
		t.Fatalf("QR 响应缺 code/pairUrl：%v", body)
	}

	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileQRClaimPath, host: mobileTestHost,
		body: map[string]any{"code": code},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("QR claim 应 202，实际 %d %s", rec.Code, rec.Body.String())
	}
	requestID, _ := decodeMobileBody(t, rec)["requestId"].(string)
	if requestID == "" {
		t.Fatalf("claim 缺 requestId")
	}

	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileQRStatusPath,
		host: mobileTestHost,
		body: map[string]any{"requestId": requestID},
	})
	if rec.Code != http.StatusOK || decodeMobileBody(t, rec)["status"] != "pending" {
		t.Fatalf("确认前 status 应为 pending：%d %s", rec.Code, rec.Body.String())
	}

	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileQRPendingPath, headers: mobileDesktopHeaders(s),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pending 列表应 200，实际 %d", rec.Code)
	}
	pending, _ := decodeMobileBody(t, rec)["items"].([]any)
	if len(pending) != 1 {
		t.Fatalf("pending 应有 1 条，实际 %d", len(pending))
	}

	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileQRConfirmPath, headers: mobileDesktopHeaders(s),
		body: map[string]any{"requestId": requestID, "approve": true},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面确认应 200，实际 %d %s", rec.Code, rec.Body.String())
	}

	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileQRStatusPath,
		host: mobileTestHost,
		body: map[string]any{"requestId": requestID},
	})
	if rec.Code != http.StatusOK || decodeMobileBody(t, rec)["status"] != "approved" {
		t.Fatalf("确认后 status 应为 approved：%d %s", rec.Code, rec.Body.String())
	}
	cookie := sessionCookieFrom(t, rec)
	if cookie == nil {
		t.Fatalf("approved 响应应下发会话 cookie")
	}
	// 确认后会话必须真的可用，否则手机会在 loadState 立刻 401。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileStatePath, host: mobileTestHost, cookie: cookie,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("确认后 state 应 200，实际 %d %s", rec.Code, rec.Body.String())
	}

	// 重放同一个 requestId 不应再发 cookie。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileQRStatusPath,
		host: mobileTestHost,
		body: map[string]any{"requestId": requestID},
	})
	if rec.Code == http.StatusOK && decodeMobileBody(t, rec)["status"] == "approved" {
		t.Fatalf("QR requestId 不应可重放")
	}
}
