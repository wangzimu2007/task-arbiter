//go:build windows

package main

// D1：手机配对绑定的回归测试。
//
// 两块：
//  1) 转发形状：App.IssueMobilePairing 必须只调 HandleJSON("POST", "/api/mobile/pairing")，
//     且不自己构造请求体（桌面层不生成码/不参与语义）。
//  2) 真服务契约：用 newTestApp 起真 Server + 真库，走进程内桌面身份链签发，
//     断言响应含 code/expiresAt/ttlSeconds/scopes，码是 64 hex 且每次不同。
//
// 注意：这里**不打印码**，也不把码写进失败消息（与审计/日志「不写明文」同一口径；
// 断言只用长度/字符集/是否相等，失败消息只描述形状）。

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// TestIssueMobilePairingForwardsOnly 验证桌面绑定是纯转发：
// 路径/方法固定，且请求体为空（码只能由服务端生成）。
func TestIssueMobilePairingForwardsOnly(t *testing.T) {
	f := &captureAPI{}
	a := &App{srv: f}

	res, err := a.IssueMobilePairing()
	if err != nil {
		t.Fatalf("IssueMobilePairing 不应有 error：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) {
		t.Fatalf("应透传服务端响应：%s", res)
	}
	if f.method != "POST" || f.path != "/api/mobile/pairing" {
		t.Fatalf("调用不对：%s %s（应为 POST /api/mobile/pairing）", f.method, f.path)
	}
	if len(f.body) != 0 {
		t.Fatalf("桌面端不应自己构造配对请求体，实际 body=%v", f.body)
	}
}

// TestIssueMobilePairingRealServer 走真 Server 的完整桌面身份链（回环 + desktop 标记 +
// 本进程 capability；进程 pin 在单测里由 AllowUnverifiedDesktop 跳过）签发配对码，
// 断言服务端契约字段，并确认两次签发结果不同（不存在桌面层缓存/复用）。
func TestIssueMobilePairingRealServer(t *testing.T) {
	app, _ := newTestApp(t)

	type pairingResp struct {
		OK         bool     `json:"ok"`
		Code       string   `json:"code"`
		ExpiresAt  string   `json:"expiresAt"`
		TTLSeconds int      `json:"ttlSeconds"`
		Scopes     []string `json:"scopes"`
	}
	issue := func() pairingResp {
		t.Helper()
		raw, err := app.IssueMobilePairing()
		if err != nil {
			t.Fatalf("签发配对码失败：%v", err)
		}
		var out pairingResp
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("配对响应不是合法 JSON：%v", err)
		}
		if !out.OK {
			t.Fatalf("配对响应 ok 应为 true：%s", raw)
		}
		// 只断言形状，不把码本身写进失败消息。
		if len(out.Code) != 64 {
			t.Fatalf("配对码应为 64 位 hex，实际长度 %d", len(out.Code))
		}
		if _, err := hex.DecodeString(out.Code); err != nil {
			t.Fatalf("配对码不是合法 hex：%v", err)
		}
		if out.ExpiresAt == "" {
			t.Fatalf("缺少 expiresAt")
		}
		if out.TTLSeconds != 300 {
			t.Fatalf("配对码 TTL 应为 300 秒（≤5 分钟），实际 %d", out.TTLSeconds)
		}
		wantScopes := []string{"read", "approve"}
		if len(out.Scopes) != len(wantScopes) || out.Scopes[0] != wantScopes[0] || out.Scopes[1] != wantScopes[1] {
			t.Fatalf("scope 应只有 read/approve，实际 %v", out.Scopes)
		}
		return out
	}

	first := issue()
	second := issue()
	if first.Code == second.Code {
		t.Fatalf("两次签发的配对码相同：不存在一次性/随机语义")
	}
	if first.ExpiresAt != second.ExpiresAt {
		// 同一测试固定时钟（newTestApp 的 Now），两次签发应得到同一过期时刻；
		// 不同说明桌面层在改写时间字段（它不该碰响应的任何字段）。
		t.Fatalf("桌面绑定不应改写 expiresAt：%q != %q", first.ExpiresAt, second.ExpiresAt)
	}
}
