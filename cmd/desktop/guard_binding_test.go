//go:build windows

package main

// T22 加固第二轮：桌面端 capability 读取 / 远程 403 重读 / guard 绑定转发。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestReadDesktopCapabilityFrom 覆盖 capability 文件读取：候选顺序、空白容忍、全空报错。
func TestReadDesktopCapabilityFrom(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.txt")
	empty := filepath.Join(dir, "empty.txt")
	good := filepath.Join(dir, "desktop-cap.txt")
	if err := os.WriteFile(empty, []byte("  \n"), 0o600); err != nil {
		t.Fatalf("写空文件失败：%v", err)
	}
	// 后端写的是 cap+"\n"：读取要 TrimSpace。
	if err := os.WriteFile(good, []byte("deadbeefcafe\n"), 0o600); err != nil {
		t.Fatalf("写能力文件失败：%v", err)
	}

	if got, err := readDesktopCapabilityFrom([]string{good}); err != nil || got != "deadbeefcafe" {
		t.Fatalf("应读到 capability 且去掉换行：got=%q err=%v", got, err)
	}
	// 第一档缺失/为空 → 继续看第二档（ProgramData → LOCALAPPDATA 的回落语义）。
	if got, err := readDesktopCapabilityFrom([]string{missing, empty, good}); err != nil || got != "deadbeefcafe" {
		t.Fatalf("应回落到后面的候选文件：got=%q err=%v", got, err)
	}
	// 全部读不到：返回空串 + error（调用方据此给可读提示）。
	if got, err := readDesktopCapabilityFrom([]string{missing, empty}); err == nil || got != "" {
		t.Fatalf("读不到应返回空串和 error：got=%q err=%v", got, err)
	}
	if got, err := readDesktopCapabilityFrom(nil); err == nil || got != "" {
		t.Fatalf("没有候选路径也应报错：got=%q err=%v", got, err)
	}
}

// TestDesktopCapabilityPathsFollowEnv 钉住路径推导：只跟随 PROGRAMDATA / LOCALAPPDATA，
// 不写死本机盘符或用户名。
func TestDesktopCapabilityPathsFollowEnv(t *testing.T) {
	programData := t.TempDir()
	localAppData := t.TempDir()
	t.Setenv("PROGRAMDATA", programData)
	t.Setenv("LOCALAPPDATA", localAppData)

	paths := desktopCapabilityPaths()
	if len(paths) != 2 {
		t.Fatalf("应有两个候选路径：%v", paths)
	}
	if paths[0] != filepath.Join(programData, "arbiter", "desktop-cap.txt") {
		t.Fatalf("第一档应是 ProgramData：%s", paths[0])
	}
	if paths[1] != filepath.Join(localAppData, "arbiter", "desktop-cap.txt") {
		t.Fatalf("第二档应是 LOCALAPPDATA：%s", paths[1])
	}
}

// TestDesktopCapabilityCacheReload 覆盖桌面端缓存：首次读 → Reload 后读到轮换后的新值。
func TestDesktopCapabilityCacheReload(t *testing.T) {
	programData := t.TempDir()
	t.Setenv("PROGRAMDATA", programData)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	capFile := filepath.Join(programData, "arbiter", "desktop-cap.txt")
	if err := os.MkdirAll(filepath.Dir(capFile), 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	if err := os.WriteFile(capFile, []byte("old-cap\n"), 0o600); err != nil {
		t.Fatalf("写能力文件失败：%v", err)
	}

	var d desktopCapability
	if got := d.Get(); got != "old-cap" {
		t.Fatalf("首次读取应拿到 old-cap：%q", got)
	}
	if !d.Available() || d.CapabilityPath() != capFile {
		t.Fatalf("缓存状态不对：available=%v path=%q", d.Available(), d.CapabilityPath())
	}
	// 服务重启轮换：文件换成新值，Get 仍返回缓存（不每次请求都读盘）。
	if err := os.WriteFile(capFile, []byte("new-cap\n"), 0o600); err != nil {
		t.Fatalf("覆盖能力文件失败：%v", err)
	}
	if got := d.Get(); got != "old-cap" {
		t.Fatalf("Get 应返回缓存值：%q", got)
	}
	if got := d.Reload(); got != "new-cap" {
		t.Fatalf("Reload 应读到轮换后的新值：%q", got)
	}
}

// captureAPI 是一个只记录 HandleJSON 请求的 arbiterAPI 替身（不碰真库/真服务），
// 用来直接验证桌面绑定把 authToken / password 放进了正确的请求体。
type captureAPI struct {
	method string
	path   string
	body   map[string]any
}

func (f *captureAPI) StateSnapshot() (map[string]any, error) { return map[string]any{}, nil }
func (f *captureAPI) ApproveTask(string) (map[string]any, int) {
	return map[string]any{"ok": true}, http.StatusOK
}
func (f *captureAPI) DeleteTask(string) (map[string]any, int) {
	return map[string]any{"ok": true}, http.StatusOK
}
func (f *captureAPI) ReleaseTask(string) (map[string]any, int) {
	return map[string]any{"ok": true}, http.StatusOK
}
func (f *captureAPI) TimetableTemplate(string) (string, int) { return "{}", http.StatusOK }
func (f *captureAPI) HandleJSON(method, path string, body []byte) (map[string]any, int) {
	f.method, f.path = method, path
	f.body = map[string]any{}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &f.body); err != nil {
			f.body = map[string]any{"_parse_error": err.Error()}
		}
	}
	return map[string]any{"ok": true}, http.StatusOK
}

var _ arbiterAPI = (*captureAPI)(nil)

// TestForceKillTaskSendsAuthTokenBody：强杀绑定必须把 authToken 放进 body 并显式 confirm，
// 其余三个参数原样透传（服务端不再凭按钮点击次数推断意图）。
func TestForceKillTaskSendsAuthTokenBody(t *testing.T) {
	f := &captureAPI{}
	a := &App{srv: f}
	res, err := a.ForceKillTask("task-1", "lease-1", "task-p1", "tok-abc")
	if err != nil {
		t.Fatalf("ForceKillTask 不应有 error：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) {
		t.Fatalf("应透传服务端响应：%s", res)
	}
	if f.method != "POST" || f.path != "/api/preempt/force-kill" {
		t.Fatalf("调用路径不对：%s %s", f.method, f.path)
	}
	want := map[string]any{"taskId": "task-1", "leaseId": "lease-1", "byTaskId": "task-p1", "confirm": true, "authToken": "tok-abc"}
	for k, v := range want {
		if f.body[k] != v {
			t.Fatalf("body[%s] 应为 %v，实际 %v（body=%v）", k, v, f.body[k], f.body)
		}
	}
}

// TestGuardBindingsSendPasswordBodies：guard 管理把 password / oldPassword+newPassword
// 放进对应请求体（只验证形状；密码不进日志/响应是服务端职责）。
func TestGuardBindingsSendPasswordBodies(t *testing.T) {
	cases := []struct {
		name   string
		call   func(*App) (string, error)
		path   string
		assert func(*testing.T, map[string]any)
	}{
		{"enable", func(a *App) (string, error) { return a.EnableForceKillGuard("pw-123456") },
			"/api/preempt/guard/enable", func(t *testing.T, b map[string]any) {
				if b["password"] != "pw-123456" {
					t.Fatalf("enable body 缺 password：%v", b)
				}
			}},
		{"disable", func(a *App) (string, error) { return a.DisableForceKillGuard("pw-123456") },
			"/api/preempt/guard/disable", func(t *testing.T, b map[string]any) {
				if b["password"] != "pw-123456" {
					t.Fatalf("disable body 缺 password：%v", b)
				}
			}},
		{"password", func(a *App) (string, error) { return a.ChangeForceKillGuardPassword("old-pw", "new-pw") },
			"/api/preempt/guard/password", func(t *testing.T, b map[string]any) {
				if b["oldPassword"] != "old-pw" || b["newPassword"] != "new-pw" {
					t.Fatalf("改密 body 缺 old/newPassword：%v", b)
				}
			}},
		{"auth", func(a *App) (string, error) { return a.PreemptAuth("pw-123456") },
			"/api/preempt/auth", func(t *testing.T, b map[string]any) {
				if b["password"] != "pw-123456" {
					t.Fatalf("auth body 缺 password：%v", b)
				}
			}},
		{"guard-status", func(a *App) (string, error) { return a.GetForceKillGuard() },
			"/api/preempt/guard", func(t *testing.T, b map[string]any) {
				if len(b) != 0 {
					t.Fatalf("GET 状态不应带 body：%v", b)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &captureAPI{}
			a := &App{srv: f}
			if _, err := tc.call(a); err != nil {
				t.Fatalf("绑定不应有 error：%v", err)
			}
			if f.path != tc.path {
				t.Fatalf("路径应为 %s，实际 %s", tc.path, f.path)
			}
			tc.assert(t, f.body)
		})
	}
}

// 服务轮换后旧值 403 → 桌面端重读文件 → 重试一次成功（普通读不带也照常）。
func TestRemoteAPICapabilityHeaderAndRetry(t *testing.T) {
	programData := t.TempDir()
	t.Setenv("PROGRAMDATA", programData)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	capFile := filepath.Join(programData, "arbiter", "desktop-cap.txt")
	if err := os.MkdirAll(filepath.Dir(capFile), 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	if err := os.WriteFile(capFile, []byte("rotated-away\n"), 0o600); err != nil {
		t.Fatalf("写能力文件失败：%v", err)
	}

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		got := r.Header.Get("X-Arbiter-Desktop-Cap")
		if got == "rotated-away" {
			// 模拟服务重启：旧 capability 已失效。顺带把文件轮换成新值（真实服务行为）。
			_ = os.WriteFile(capFile, []byte("fresh-cap\n"), 0o600)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"desktop_capability_required","detail":"capability 已轮换"}`))
			return
		}
		if r.URL.Path == "/api/preempt/auth" && got != "fresh-cap" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"desktop_capability_required"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	r := newRemoteAPI(srv.URL)
	out, code, err := r.do(http.MethodPost, "/api/preempt/auth", []byte(`{"password":"x"}`))
	if err != nil {
		t.Fatalf("重试后不应有网络错误：%v", err)
	}
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("403 后应重读 capability 并重试成功：%d %v", code, out)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("应恰好重试一次（共 2 次请求）：%d", got)
	}

	// 普通读（/api/state）不要求 capability：即使文件读不到也照常发请求。
	if err := os.Remove(capFile); err != nil {
		t.Fatalf("删能力文件失败：%v", err)
	}
	r2 := newRemoteAPI(srv.URL)
	r2.cap.Reload() // 明确进入「读不到」状态
	out, code, err = r2.do(http.MethodGet, "/api/state", nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("普通读不应受 capability 缺失影响：code=%d err=%v out=%v", code, err, out)
	}
	// 敏感操作在客户端就给出可读错误（不发请求）。
	out, code, err = r2.do(http.MethodPost, "/api/preempt/guard/enable", []byte(`{"password":"x"}`))
	if err != nil {
		t.Fatalf("读不到 capability 不应是 Go error：%v", err)
	}
	if code != http.StatusForbidden || out["error"] != "desktop_capability_unavailable" {
		t.Fatalf("敏感操作应返回可读的 desktop_capability_unavailable：%d %v", code, out)
	}
	if !strings.Contains(out["detail"].(string), "desktop-cap") && !strings.Contains(out["detail"].(string), "能力文件") {
		t.Fatalf("错误详情应说明读不到能力文件：%v", out["detail"])
	}
}

// TestGuardBindingsForward 覆盖五个 guard/令牌绑定的转发（本地进程内模式自动带 capability）：
// 首次启用=设置密码 → 状态配置成功 → 改密码（旧密码校验）→ 关闭 → 再启用。
func TestGuardBindingsForward(t *testing.T) {
	app, _, clock, _ := newForceKillApp(t)

	status, err := app.GetForceKillGuard()
	if err != nil {
		t.Fatalf("读 guard 状态不应是服务端错误：%v", err)
	}
	var st struct {
		Enabled    bool `json:"enabled"`
		Configured bool `json:"configured"`
	}
	if err := json.Unmarshal([]byte(status), &st); err != nil {
		t.Fatalf("guard 状态不是 JSON：%s", status)
	}
	if st.Enabled || st.Configured {
		t.Fatalf("默认应是「未启用、未配置」：%s", status)
	}

	// 密码太短：weak_password 原样返回给前端提示。
	out, err := app.EnableForceKillGuard("123")
	if err != nil {
		t.Fatalf("弱密码应是 4xx 业务错误：%v", err)
	}
	if !strings.Contains(out, "weak_password") {
		t.Fatalf("短密码应返回 weak_password：%s", out)
	}

	// 首次启用=设置密码：成功后 enabled + configured。
	out, err = app.EnableForceKillGuard("first-password")
	if err != nil {
		t.Fatalf("首次启用不应是服务端错误：%v", err)
	}
	if !strings.Contains(out, `"enabled":true`) || !strings.Contains(out, `"configured":true`) {
		t.Fatalf("首次启用应同时打开开关并配置密码：%s", out)
	}

	// 改密码：旧密码错误 → bad_password（管理端点不计失败、不触发锁定）。
	out, _ = app.ChangeForceKillGuardPassword("wrong-pass", "second-password")
	if !strings.Contains(out, "bad_password") {
		t.Fatalf("旧密码错误应返回 bad_password：%s", out)
	}
	// 用正确旧密码改密码成功。
	out, err = app.ChangeForceKillGuardPassword("first-password", "second-password")
	if err != nil || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("改密码应成功：%s（err=%v）", out, err)
	}

	// 关闭：必须验证（新）密码；关闭后 enabled=false、configured 仍 true。
	out, _ = app.DisableForceKillGuard("first-password")
	if !strings.Contains(out, "bad_password") {
		t.Fatalf("旧密码已失效，关闭应返回 bad_password：%s", out)
	}
	out, err = app.DisableForceKillGuard("second-password")
	if err != nil || !strings.Contains(out, `"enabled":false`) || !strings.Contains(out, `"configured":true`) {
		t.Fatalf("关闭后应 enabled=false 且保留密码：%s（err=%v）", out, err)
	}

	// 已配置过密码时再启用：走「验证后启用」（不换密码）。
	out, err = app.EnableForceKillGuard("second-password")
	if err != nil || !strings.Contains(out, `"enabled":true`) {
		t.Fatalf("验证密码后应能再次启用：%s（err=%v）", out, err)
	}

	// PreemptAuth：错误密码 → bad_password；正确 → token + expiresAt（默认 5 分钟）。
	out, _ = app.PreemptAuth("nope-wrong")
	if !strings.Contains(out, "bad_password") {
		t.Fatalf("错误密码换令牌应返回 bad_password：%s", out)
	}
	tokenOut, err := app.PreemptAuth("second-password")
	if err != nil {
		t.Fatalf("换令牌不应是服务端错误：%v", err)
	}
	var tok struct {
		OK        bool      `json:"ok"`
		Token     string    `json:"token"`
		ExpiresAt core.Time `json:"expiresAt"`
	}
	if err := json.Unmarshal([]byte(tokenOut), &tok); err != nil || !tok.OK || tok.Token == "" {
		t.Fatalf("应返回 token：%s（err=%v）", tokenOut, err)
	}
	// 令牌有效期默认 5 分钟（与服务端 PreemptTokenTTL 一致）；允许时钟整整秒误差。
	ttl := tok.ExpiresAt.Time.Sub(*clock)
	if ttl < 4*time.Minute+50*time.Second || ttl > 5*time.Minute+10*time.Second {
		t.Fatalf("令牌有效期应约 5 分钟：%v", ttl)
	}

	// 锁定路径（复审 C：阈值 8 次/90s，只对 auth 计数）：连续 8 次错密码
	// → 第 8 次仍是 bad_password 但带 retryAfterSec；之后正确密码也被锁。
	var last string
	for i := 0; i < 8; i++ {
		last, _ = app.PreemptAuth("definitely-wrong")
	}
	if !strings.Contains(last, "bad_password") || !strings.Contains(last, "retryAfterSec") {
		t.Fatalf("第 8 次错密码应是带锁定倒计时的 bad_password：%s", last)
	}
	locked, _ := app.PreemptAuth("second-password")
	if !strings.Contains(locked, "preempt_locked") || !strings.Contains(locked, "retryAfterSec") {
		t.Fatalf("超过失败上限后应锁定并给出倒计时：%s", locked)
	}
}
