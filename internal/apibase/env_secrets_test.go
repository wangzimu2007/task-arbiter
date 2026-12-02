package apibase

// T53：令牌/密钥环境变量注入（LAN 令牌 + 桌面 capability）。
//
// 优先级与安全影响写在代码注释与 docs/OPERATIONS.md / docs/DESKTOP.md：
// 环境变量 > 文件 > 自动生成；环境变量值不落盘。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLANTokenFromEnv：合法环境变量优先，且**不写令牌文件**。
func TestLANTokenFromEnv(t *testing.T) {
	tok := strings.Repeat("ab", lanTokenBytes)
	t.Setenv(EnvLANToken, tok)
	dir := t.TempDir()
	s := &Server{DataDir: dir}

	if got := s.LANToken(); got != tok {
		t.Fatalf("应使用环境变量令牌：got %q want %q", got, tok)
	}
	if !s.LANTokenEnvManaged() {
		t.Fatal("LANTokenEnvManaged 应为 true")
	}
	if _, err := os.Stat(filepath.Join(dir, lanTokenFileName)); !os.IsNotExist(err) {
		t.Fatalf("环境变量注入时不该落盘令牌文件：err=%v", err)
	}
	// 环境变量令牌可被常规令牌比较命中（LAN 请求鉴权走 tokenMatches）。
	if !s.tokenMatches(tok) {
		t.Fatal("环境变量令牌应能通过 tokenMatches")
	}
}

// TestLANTokenInvalidEnvFallsBack：不合法环境变量忽略，落回文件/生成路径。
func TestLANTokenInvalidEnvFallsBack(t *testing.T) {
	t.Setenv(EnvLANToken, "not-a-hex-token")
	dir := t.TempDir()
	s := &Server{DataDir: dir}

	got := s.LANToken()
	if !isLANToken(got) {
		t.Fatalf("应回退到自动生成 64 位 hex 令牌：%q", got)
	}
	if s.LANTokenEnvManaged() {
		t.Fatal("不合法环境变量不该被视为 managed")
	}
	if _, err := os.Stat(filepath.Join(dir, lanTokenFileName)); err != nil {
		t.Fatalf("回退路径应把令牌写成文件：%v", err)
	}
}

// TestRotateLANTokenRejectsEnvManaged：环境变量管理时轮换返回 409 env_managed，
// 且不会覆盖内存令牌（避免「轮换假成功」）。
func TestRotateLANTokenRejectsEnvManaged(t *testing.T) {
	tok := strings.Repeat("cd", lanTokenBytes)
	t.Setenv(EnvLANToken, tok)
	s := &Server{DataDir: t.TempDir()}
	// T52 起轮换要求完整桌面身份链；单测没有真实 TCP 反查，按本包测试惯例跳过
	// 「进程身份」这一层（cap 仍必须正确），这样才验证得到「env 管理 → 409」。
	s.AllowUnverifiedDesktop = true
	if got := s.LANToken(); got != tok {
		t.Fatalf("前置：令牌应来自环境变量，got %q", got)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/lan-token/rotate", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8787"
	// T52 起轮换要求完整桌面身份链（loopback + 桌面标记 + capability + pin）；
	// 本用例验证的是「环境变量管理时 409」，所以先把前面几层按测试惯例喂满。
	req.Header.Set(HeaderClient, ClientDesktop)
	req.Header.Set(HeaderDesktopCap, s.DesktopCapability())
	rec := httptest.NewRecorder()
	s.ServeLANTokenRotate(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("环境变量管理时轮换应 409，实际 %d %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != "env_managed" {
		t.Fatalf("错误码应为 env_managed：%q", code)
	}
	if got := s.LANToken(); got != tok {
		t.Fatalf("拒绝轮换后内存令牌不该变化：got %q", got)
	}
}

// TestDesktopCapabilityFromEnv：环境变量优先、可匹配、不写文件。
func TestDesktopCapabilityFromEnv(t *testing.T) {
	cap := strings.Repeat("ef", desktopCapBytes)
	t.Setenv(EnvDesktopCap, cap)
	dir := t.TempDir()
	s := &Server{DataDir: dir}

	if got := s.DesktopCapability(); got != cap {
		t.Fatalf("应使用环境变量 capability：got %q want %q", got, cap)
	}
	if !s.DesktopCapabilityMatches(cap) {
		t.Fatal("环境变量 capability 应能通过 DesktopCapabilityMatches")
	}
	if !s.DesktopCapEnvManaged() {
		t.Fatal("DesktopCapEnvManaged 应为 true")
	}
	if _, err := os.Stat(filepath.Join(dir, DesktopCapFileName)); !os.IsNotExist(err) {
		t.Fatalf("环境变量注入时不该落盘 capability 文件：err=%v", err)
	}
}

// TestDesktopCapabilityInvalidEnvFallsBack：不合法环境变量忽略并回退生成。
func TestDesktopCapabilityInvalidEnvFallsBack(t *testing.T) {
	t.Setenv(EnvDesktopCap, "too-short")
	s := &Server{DataDir: t.TempDir()}

	got := s.DesktopCapability()
	if len(got) != desktopCapBytes*2 || strings.Contains(got, "too-short") {
		t.Fatalf("应回退到随机 capability：%q", got)
	}
	if s.DesktopCapEnvManaged() {
		t.Fatal("不合法环境变量不该被视为 managed")
	}
}

// TestEnsureDesktopCapabilityEnvManaged：Ensure 分支在环境变量下不写文件、不 panic。
func TestEnsureDesktopCapabilityEnvManaged(t *testing.T) {
	cap := strings.Repeat("12", desktopCapBytes)
	t.Setenv(EnvDesktopCap, cap)
	s := &Server{DataDir: t.TempDir()}
	s.EnsureDesktopCapability()
	if got := s.DesktopCapability(); got != cap {
		t.Fatalf("Ensure 后应仍是环境变量值：%q", got)
	}
	if _, err := os.Stat(filepath.Join(s.DataDir, DesktopCapFileName)); !os.IsNotExist(err) {
		t.Fatalf("Ensure 不该落盘：err=%v", err)
	}
}
