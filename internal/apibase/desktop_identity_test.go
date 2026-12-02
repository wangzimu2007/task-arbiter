package apibase

// T22 加固身份层单元测试：pin 解析、路径归一、每次重新哈希、ACL 自检 fail-closed。
//
// 全部用注入式依赖（PinPaths / CallerPID / ImagePath / FileWritable），不依赖真实
// TCP 连接与真实桌面端进程；真实链路在真机验证里跑。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// writeTestExe 写一个假桌面端 exe，返回路径与真实 SHA-256。
func writeTestExe(t *testing.T, name, content string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("写测试 exe 失败：%v", err)
	}
	hash, err := sha256File(path)
	if err != nil {
		t.Fatalf("算测试 exe 哈希失败：%v", err)
	}
	return path, hash
}

// writeTestPin 写一个 pin 文件。
func writeTestPin(t *testing.T, pinPath, exePath, hash string) {
	t.Helper()
	raw, err := json.Marshal(desktopExePin{Path: exePath, SHA256: hash, UpdatedAt: "2026-12-02T11:00:00"})
	if err != nil {
		t.Fatalf("序列化 pin 失败：%v", err)
	}
	if err := os.WriteFile(pinPath, raw, 0o644); err != nil {
		t.Fatalf("写 pin 失败：%v", err)
	}
}

// identityTestServer 建一个强制身份校验、依赖全部注入的测试服务。
//
// FileWritable 默认注入「不可写（ACL 可信）」——真实 ACL 自检在 windows 专项测试/真机
// 覆盖；这里只测身份逻辑，避免测试机临时目录的 ACL 干扰。
func identityTestServer(t *testing.T, pinPath, imagePath string, callerPID int) *Server {
	t.Helper()
	s := newAccessServer(t, core.Settings{})
	s.AllowUnverifiedDesktop = false
	s.DesktopIdentity = &DesktopIdentity{
		PinPaths:     []string{pinPath},
		CallerPID:    func(serverPort int, remoteAddr string) int { return callerPID },
		ImagePath:    func(pid int) (string, error) { return imagePath, nil },
		FileWritable: func(path string) (bool, error) { return false, nil },
	}
	return s
}

// TestReadDesktopPinFile：pin 文件格式校验（绝对路径 + 64 hex）。
func TestReadDesktopPinFile(t *testing.T) {
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "desktop-exe.json")
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary")

	writeTestPin(t, pinPath, exe, hash)
	pin, err := readDesktopPinFile(pinPath)
	if err != nil || !sameExePath(pin.Path, exe) || pin.SHA256 != hash {
		t.Fatalf("合法 pin 应解析成功：%+v err=%v", pin, err)
	}

	// 非绝对路径 / 哈希长度不对 / 非十六进制 / 坏 JSON 全部拒绝。
	bad := []string{
		`{"path":"arbiter.exe","sha256":"` + hash + `"}`,
		`{"path":"` + strings.ReplaceAll(exe, `\`, `\\`) + `","sha256":"abcd"}`,
		`{"path":"` + strings.ReplaceAll(exe, `\`, `\\`) + `","sha256":"` + strings.Repeat("z", 64) + `"}`,
		`{not-json`,
	}
	for i, raw := range bad {
		p := filepath.Join(dir, "bad"+string(rune('a'+i))+".json")
		if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
			t.Fatalf("写坏 pin 失败：%v", err)
		}
		if _, err := readDesktopPinFile(p); err == nil {
			t.Fatalf("坏 pin 应报错（用例 %d）：%s", i, raw)
		}
	}
}

// TestNormalizeExePath：大小写、分隔符、\\?\ 前缀、尾分隔符都归一。
func TestNormalizeExePath(t *testing.T) {
	a := `C:\Program Files\Arbiter\arbiter.exe`
	b := `c:/program files/arbiter/ARBITER.EXE`
	if !sameExePath(a, b) {
		t.Fatalf("大小写/分隔符不同应视为同一路径：%q vs %q", normalizeExePath(a), normalizeExePath(b))
	}
	if !sameExePath(`\\?\C:\Tools\arbiter.exe`, `C:\Tools\arbiter.exe`) {
		t.Fatalf(`\\?\ 前缀应被忽略`)
	}
	if !sameExePath(`C:\Tools\arbiter.exe\`, `C:\Tools\arbiter.exe`) {
		t.Fatalf("尾分隔符应被忽略")
	}
	if sameExePath(`C:\Tools\arbiter.exe`, `C:\Tools\other.exe`) {
		t.Fatalf("不同文件名不能视为同一路径")
	}
}

// TestVerifyDesktopIdentityTrusted：pin + PID + 镜像路径 + 哈希全对 → 通过。
func TestVerifyDesktopIdentityTrusted(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary-v1")
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)

	s := identityTestServer(t, pinPath, exe, 4242)
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(HeaderClient, ClientDesktop)
	if ok, reason := s.VerifyDesktopIdentity(req); !ok || reason != "ok" {
		t.Fatalf("完全匹配的身份应通过：ok=%v reason=%s", ok, reason)
	}
	// 路径大小写/分隔符不同也应通过（Windows 语义）。
	s.DesktopIdentity.ImagePath = func(int) (string, error) {
		return strings.ToUpper(strings.ReplaceAll(exe, `\`, `/`)), nil
	}
	if ok, reason := s.VerifyDesktopIdentity(req); !ok {
		t.Fatalf("路径大小写/分隔符归一后应通过：reason=%s", reason)
	}
}

// TestVerifyDesktopIdentityFailClosed：任一条件不满足 → 不可信（reason 不含秘密值）。
func TestVerifyDesktopIdentityFailClosed(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary-v1")
	otherExe, otherHash := writeTestExe(t, "other.exe", "other-binary")
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)

	newReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set(HeaderClient, ClientDesktop)
		return req
	}
	cases := []struct {
		name   string
		mutate func(*Server)
		reason string
	}{
		{"PID 反查失败", func(s *Server) {
			s.DesktopIdentity.CallerPID = func(int, string) int { return 0 }
		}, "caller_pid_unknown"},
		{"镜像路径不同", func(s *Server) {
			s.DesktopIdentity.ImagePath = func(int) (string, error) { return otherExe, nil }
		}, "image_path_mismatch"},
		{"镜像哈希不匹配（pin 是旧哈希）", func(s *Server) {
			writeTestPin(t, pinPath, exe, otherHash) // pin 指向 exe 路径但哈希是别的
		}, "image_hash_mismatch"},
		{"pin 缺失", func(s *Server) {
			_ = os.Remove(pinPath)
		}, "pin_unavailable"},
		{"监听端口未知", func(s *Server) {
			s.ListenAddr = ""
			// 恢复 pin，确保失败原因确实是端口未知
			writeTestPin(t, pinPath, exe, hash)
		}, "listen_port_unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 每个用例独立重建 pin 文件，避免用例之间的顺序耦合。
			writeTestPin(t, pinPath, exe, hash)
			s := identityTestServer(t, pinPath, exe, 4242)
			c.mutate(s)
			ok, reason := s.VerifyDesktopIdentity(newReq())
			if ok {
				t.Fatalf("该场景必须 fail-closed（reason 期望 %s）", c.reason)
			}
			if reason != c.reason {
				t.Fatalf("失败原因应为 %s，实际 %s", c.reason, reason)
			}
			// reason 里不应出现路径/哈希/PID 的值。
			if strings.Contains(reason, exe) || strings.Contains(reason, hash) {
				t.Fatalf("失败原因不得包含路径/哈希：%s", reason)
			}
		})
	}
}

// TestVerifyDesktopIdentityInProcessAndEscapes：进程内（源端口 0）与测试逃生开关的语义。
func TestVerifyDesktopIdentityInProcessAndEscapes(t *testing.T) {
	// 没有任何 pin：真实 HTTP 请求必须失败。
	s := identityTestServer(t, filepath.Join(t.TempDir(), "missing.json"), "", 0)
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(HeaderClient, ClientDesktop)
	if ok, _ := s.VerifyDesktopIdentity(req); ok {
		t.Fatalf("没有 pin 的真实 HTTP 桌面请求必须 fail-closed")
	}
	// 进程内调用：RemoteAddr 源端口 0（api.Server.HandleJSON 的约定）→ 可信。
	req.RemoteAddr = "127.0.0.1:0"
	if ok, reason := s.VerifyDesktopIdentity(req); !ok || reason != "in_process" {
		t.Fatalf("进程内调用应可信：ok=%v reason=%s", ok, reason)
	}
	// 测试/A-B 逃生开关：只跳过进程身份（cap 仍由中间件校验）。
	s.AllowUnverifiedDesktop = true
	req.RemoteAddr = "127.0.0.1:54321"
	if ok, reason := s.VerifyDesktopIdentity(req); !ok || reason != "unverified_allowed" {
		t.Fatalf("AllowUnverifiedDesktop 应放行：ok=%v reason=%s", ok, reason)
	}
	// 不带桌面标记：不进入身份链路。
	req.Header.Del(HeaderClient)
	if ok, reason := s.VerifyDesktopIdentity(req); ok || reason != "not_desktop" {
		t.Fatalf("无桌面标记应返回 not_desktop：ok=%v reason=%s", ok, reason)
	}
}

// TestDesktopIdentityMiddlewareAndNoLeak：中间件返回 403 desktop_identity_mismatch，
// 且响应里不泄露 pin 路径 / 哈希。
func TestDesktopIdentityMiddlewareAndNoLeak(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary-v1")
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)

	s := identityTestServer(t, pinPath, exe, 0) // PID 反查失败 → 身份不可信
	rec := doAccess(s, http.MethodGet, "/api/state", "127.0.0.1:1234", desktopHeadersFor(s))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("身份不可信应 403：%d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%s", rec.Body.String())
	}
	if body["error"] != DesktopIdentityMismatchError {
		t.Fatalf("错误码应为 %s：%v", DesktopIdentityMismatchError, body)
	}
	raw := strings.ToLower(rec.Body.String())
	for _, secret := range []string{strings.ToLower(exe), hash, pinPath, "4242"} {
		if secret != "" && strings.Contains(raw, strings.ToLower(secret)) {
			t.Fatalf("身份失败响应泄露了内部细节 %q：%s", secret, rec.Body.String())
		}
	}
	// 同一服务把 PID 换成正确值 → 放行（末端 handler 200）。
	s.DesktopIdentity.CallerPID = func(int, string) int { return 4242 }
	if rec := doAccess(s, http.MethodGet, "/api/state", "127.0.0.1:1234", desktopHeadersFor(s)); rec.Code != http.StatusOK {
		t.Fatalf("身份可信后应放行：%d %s", rec.Code, rec.Body.String())
	}
}

// TestDesktopPinReloadsAndDetectsContentChange：pin 按 mtime 重载；exe 内容一变就
// 校验失败（没有哈希缓存，每次重新读文件）。
func TestDesktopPinReloadsAndDetectsContentChange(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary-v1")
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)
	s := identityTestServer(t, pinPath, exe, 4242)
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(HeaderClient, ClientDesktop)
	if ok, _ := s.VerifyDesktopIdentity(req); !ok {
		t.Fatalf("初始身份应通过")
	}

	// 1) exe 内容变（同尺寸、恢复 mtime 也一样）→ 每次重新哈希 → 与 pin 哈希不匹配。
	fs := strings.Repeat("A", len("desktop-binary-v1"))
	if err := os.WriteFile(exe, []byte(fs), 0o755); err != nil {
		t.Fatalf("改写测试 exe 失败：%v", err)
	}
	if ok, reason := s.VerifyDesktopIdentity(req); ok || reason != "image_hash_mismatch" {
		t.Fatalf("exe 内容变化后应哈希不匹配：ok=%v reason=%s", ok, reason)
	}

	// 2) 部署脚本更新 pin（新哈希 + mtime）→ 重载后通过。
	newHash, err := sha256File(exe)
	if err != nil {
		t.Fatalf("算新哈希失败：%v", err)
	}
	writeTestPin(t, pinPath, exe, newHash)
	pinFuture := time.Now().Add(4 * time.Second)
	if err := os.Chtimes(pinPath, pinFuture, pinFuture); err != nil {
		t.Fatalf("改 pin mtime 失败：%v", err)
	}
	if ok, reason := s.VerifyDesktopIdentity(req); !ok {
		t.Fatalf("pin 更新后应通过：reason=%s", reason)
	}
}

// TestDesktopIdentityWritableTargetRejected（第五轮 P1-2 #4）：pin 目标可被非管理员改写
// → 拒绝桌面身份（403 desktop_image_untrusted），不看哈希。
func TestDesktopIdentityWritableTargetRejected(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary-v1")
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)
	s := identityTestServer(t, pinPath, exe, 4242)
	s.DesktopIdentity.FileWritable = func(path string) (bool, error) { return true, nil }

	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(HeaderClient, ClientDesktop)
	ok, reason := s.VerifyDesktopIdentity(req)
	if ok || reason != "image_writable" {
		t.Fatalf("目标可写应 fail-closed：ok=%v reason=%s", ok, reason)
	}
	// 中间件返回专属错误码，提示部署 ACL 未收紧。
	rec := doAccess(s, http.MethodGet, "/api/state", "127.0.0.1:1234", desktopHeadersFor(s))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("目标可写应 403：%d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%s", rec.Body.String())
	}
	if body["error"] != DesktopImageUntrustedError {
		t.Fatalf("错误码应为 %s：%v", DesktopImageUntrustedError, body)
	}
}

// TestDesktopIdentityACLCheckErrorFailsClosed：ACL 检查失败（无法确认不可写）→ fail-closed，
// 同样按「部署不可信」返回 desktop_image_untrusted。
func TestDesktopIdentityACLCheckErrorFailsClosed(t *testing.T) {
	exe, hash := writeTestExe(t, "arbiter.exe", "desktop-binary-v1")
	pinPath := filepath.Join(t.TempDir(), "desktop-exe.json")
	writeTestPin(t, pinPath, exe, hash)
	s := identityTestServer(t, pinPath, exe, 4242)
	s.DesktopIdentity.FileWritable = func(string) (bool, error) { return false, errors.New("acl read failed") }
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set(HeaderClient, ClientDesktop)
	if ok, reason := s.VerifyDesktopIdentity(req); ok || reason != "image_acl_unavailable" {
		t.Fatalf("ACL 读取失败应 fail-closed：ok=%v reason=%s", ok, reason)
	}
	rec := doAccess(s, http.MethodGet, "/api/state", "127.0.0.1:1234", desktopHeadersFor(s))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), DesktopImageUntrustedError) {
		t.Fatalf("ACL 读取失败应 403 %s：%d %s", DesktopImageUntrustedError, rec.Code, rec.Body.String())
	}
}
