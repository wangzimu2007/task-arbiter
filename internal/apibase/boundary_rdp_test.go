package apibase

// T74 场景 D：RDP / 多会话下的桌面身份与路径选择。
//
// 背景（威胁模型与部署形态见 docs/DESKTOP.md、docs/BOUNDARIES.md）：
//   - 服务以 LocalSystem 跑在 session 0，桌面壳跑在交互用户 session 1（本机或 RDP）；
//   - 服务进程的 %LOCALAPPDATA% 是系统 profile，交互用户读不到 → 共享文件必须放
//     %PROGRAMDATA%；%LOCALAPPDATA% 只作为「普通用户自己跑 serve」的回落；
//   - 服务重启轮换的 capability / pin / service-addr 都是机器级事实，多用户共享是
//     设计而不是串号；per-user 回落路径如果指错用户，只会 fail-closed 找不到 pin。
//
// 本文件用假 PROGRAMDATA/LOCALAPPDATA + 注入的进程反查来模拟「服务 session 0 /
// 两个 RDP 用户」；真实 RDP 会话与跨会话进程句柄权限属于环境缺口（见文档）。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withEnvDirs 设置假的 %PROGRAMDATA% / %LOCALAPPDATA%（t.Setenv 自动恢复）。
func withEnvDirs(t *testing.T, programData, localAppData string) {
	t.Helper()
	t.Setenv("PROGRAMDATA", programData)
	t.Setenv("LOCALAPPDATA", localAppData)
}

// 服务 session 0（LocalSystem）：LOCALAPPDATA 指向系统 profile、ProgramData 共享；
// 桌面 session 1（交互用户）：LOCALAPPDATA 是用户 profile。两边的 ProgramData 相同。
func TestSession0AndSession1ShareProgramDataButNotLocalAppData(t *testing.T) {
	root := t.TempDir()
	programData := filepath.Join(root, "ProgramData")
	serviceLocal := filepath.Join(root, "systemprofile", "AppData", "Local")
	userLocal := filepath.Join(root, "Users", "alice", "AppData", "Local")

	withEnvDirs(t, programData, serviceLocal)
	if got, want := ProgramDataDir(), filepath.Join(programData, "arbiter"); got != want {
		t.Fatalf("服务侧 ProgramData 路径：got %q want %q", got, want)
	}
	if got, want := AppDataDir(), filepath.Join(serviceLocal, "arbiter"); got != want {
		t.Fatalf("服务侧 LOCALAPPDATA 路径：got %q want %q", got, want)
	}
	serviceCapPaths := (&Server{DataDir: root}).DesktopCapabilityPaths()

	withEnvDirs(t, programData, userLocal)
	if got, want := AppDataDir(), filepath.Join(userLocal, "arbiter"); got != want {
		t.Fatalf("桌面侧 LOCALAPPDATA 路径：got %q want %q", got, want)
	}
	userCapPaths := (&Server{DataDir: root}).DesktopCapabilityPaths()

	// 机器级路径（capability 的首选/共享位置）两边必须一致：这是 session 0 → session 1
	// 唯一能读到的地方。
	if serviceCapPaths[0] != userCapPaths[0] {
		t.Fatalf("capability 首选路径应机器级共享：服务=%q 用户=%q", serviceCapPaths[0], userCapPaths[0])
	}
	if !strings.Contains(serviceCapPaths[0], "ProgramData") {
		t.Fatalf("capability 首选应在 ProgramData：%q", serviceCapPaths[0])
	}
	// 回落路径是各自的用户目录（互不可见）——不同用户不会读到对方的 per-user 副本。
	if serviceCapPaths[1] == userCapPaths[1] {
		t.Fatalf("per-user 回落路径不应相同：%q", serviceCapPaths[1])
	}
	// 机器级令牌副本同源。
	if got := ProgramDataLANTokenPath(); !strings.HasPrefix(got, filepath.Join(programData, "arbiter")) {
		t.Fatalf("局域网令牌副本应在 ProgramData：%q", got)
	}
}

// ProgramData 缺失（普通用户自己跑 serve / 非 Windows）：回落 per-user；
// 两个用户同时登录时各自的 capability 文件互不干扰（不串号）。
func TestPerUserFallbackIsolatedBetweenUsers(t *testing.T) {
	root := t.TempDir()
	alice := filepath.Join(root, "Users", "alice", "AppData", "Local")
	bob := filepath.Join(root, "Users", "bob", "AppData", "Local")

	withEnvDirs(t, "", alice)
	alicePaths := (&Server{DataDir: root}).DesktopCapabilityPaths()
	withEnvDirs(t, "", bob)
	bobPaths := (&Server{DataDir: root}).DesktopCapabilityPaths()

	if len(alicePaths) == 0 || len(bobPaths) == 0 {
		t.Fatal("应至少有一个回落路径")
	}
	if alicePaths[0] == bobPaths[0] {
		t.Fatalf("无 ProgramData 时两个用户的首选路径不应相同：%q", alicePaths[0])
	}
	if !strings.Contains(alicePaths[0], "alice") || !strings.Contains(bobPaths[0], "bob") {
		t.Fatalf("per-user 路径应各自落在用户目录：alice=%q bob=%q", alicePaths[0], bobPaths[0])
	}
	// service-addr 公布文件同理：先 ProgramData，再 per-user，最后数据目录。
	if got := ServiceAddrPaths()[0]; got != filepath.Join(bob, "arbiter", ServiceAddrFileName) {
		t.Fatalf("无 ProgramData 时公布文件首选 per-user（bob）：%q", got)
	}
}

// RDP 多会话：pin 在 ProgramData（机器级），同一安装路径的桌面壳在任意用户会话里
// 都能通过身份校验；换一个「另一个用户的同名人肉拷贝」则路径不匹配 → fail-closed。
func TestDesktopIdentityAcrossRDPUsers(t *testing.T) {
	root := t.TempDir()
	programData := filepath.Join(root, "ProgramData")
	pinDir := filepath.Join(programData, "arbiter")
	installDir := filepath.Join(root, "Program Files", "Arbiter")
	exePath := filepath.Join(installDir, "arbiter-desktop.exe")
	otherUserCopy := filepath.Join(root, "Users", "bob", "Desktop", "arbiter-desktop.exe")

	if err := os.MkdirAll(pinDir, 0o755); err != nil {
		t.Fatalf("建 pin 目录失败：%v", err)
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatalf("建安装目录失败：%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(otherUserCopy), 0o755); err != nil {
		t.Fatalf("建另一用户目录失败：%v", err)
	}
	content := []byte("fake desktop exe for identity test")
	if err := os.WriteFile(exePath, content, 0o644); err != nil {
		t.Fatalf("写假 exe 失败：%v", err)
	}
	if err := os.WriteFile(otherUserCopy, content, 0o644); err != nil {
		t.Fatalf("写另一用户拷贝失败：%v", err)
	}
	sum := sha256.Sum256(content)
	pin := map[string]any{"path": exePath, "sha256": hex.EncodeToString(sum[:])}
	raw, _ := json.Marshal(pin)
	if err := os.WriteFile(filepath.Join(pinDir, DesktopExePinFileName), raw, 0o644); err != nil {
		t.Fatalf("写 pin 失败：%v", err)
	}

	// 两个不同的交互用户（不同 LOCALAPPDATA）：pin 仍从 ProgramData 解析到同一个。
	withEnvDirs(t, programData, filepath.Join(root, "Users", "alice", "AppData", "Local"))
	newServer := func(image string) *Server {
		return &Server{
			ListenAddr: "127.0.0.1:8787",
			DesktopIdentity: &DesktopIdentity{
				CallerPID: func(serverPort int, remoteAddr string) int {
					if serverPort != 8787 {
						t.Fatalf("身份反查应使用服务端口 8787，got %d", serverPort)
					}
					return 4321
				},
				ImagePath:    func(pid int) (string, error) { return image, nil },
				FileWritable: func(path string) (bool, error) { return false, nil },
			},
		}
	}
	rdpReq := func(remote string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		r.Header.Set(HeaderClient, ClientDesktop)
		r.RemoteAddr = remote
		return r
	}

	// session 1 控制台与 RDP session 2：同一用户跑同一安装路径 → 都可信。
	for _, remote := range []string{"127.0.0.1:50001", "127.0.0.1:50002"} {
		ok, reason := newServer(exePath).VerifyDesktopIdentity(rdpReq(remote))
		if !ok || reason != "ok" {
			t.Fatalf("同一安装路径的桌面端（%s）应通过身份校验：ok=%v reason=%s", remote, ok, reason)
		}
	}
	// 另一个用户拷贝了同名 exe 到自己的目录：路径不匹配 → fail-closed。
	ok, reason := newServer(otherUserCopy).VerifyDesktopIdentity(rdpReq("127.0.0.1:50003"))
	if ok || reason != "image_path_mismatch" {
		t.Fatalf("非安装路径的进程应被拒：ok=%v reason=%s", ok, reason)
	}
	// 部署漏收紧 ACL（目标可被非管理员写）：即使哈希一致也拒绝。
	s := newServer(exePath)
	s.DesktopIdentity.FileWritable = func(string) (bool, error) { return true, nil }
	if ok, reason := s.VerifyDesktopIdentity(rdpReq("127.0.0.1:50004")); ok || reason != "image_writable" {
		t.Fatalf("目标可写时应 fail-closed：ok=%v reason=%s", ok, reason)
	}
	// 服务端口未知（启动早期 / 测试注入缺失）：无法反查调用方 → 拒绝而不是放行。
	s = newServer(exePath)
	s.ListenAddr = ""
	if ok, reason := s.VerifyDesktopIdentity(rdpReq("127.0.0.1:50005")); ok || reason != "listen_port_unknown" {
		t.Fatalf("端口未知时应 fail-closed：ok=%v reason=%s", ok, reason)
	}

	// 进程内调用（本地库模式）：RemoteAddr 源端口恒为 0 → 无需 PID 反查。
	inProc := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	inProc.Header.Set(HeaderClient, ClientDesktop)
	inProc.RemoteAddr = "127.0.0.1:0"
	if ok, reason := newServer(exePath).VerifyDesktopIdentity(inProc); !ok || reason != "in_process" {
		t.Fatalf("进程内调用应可信：ok=%v reason=%s", ok, reason)
	}
}

// pin 缺失（如另一个用户会话里只有自己 per-user 的旧 pin，ProgramData 没有）：
// 必须 fail-closed，不能串到别的用户的目录去找。
func TestDesktopPinDoesNotCrossUsers(t *testing.T) {
	root := t.TempDir()
	aliceLocal := filepath.Join(root, "Users", "alice", "AppData", "Local")
	bobLocal := filepath.Join(root, "Users", "bob", "AppData", "Local")
	if err := os.MkdirAll(filepath.Join(aliceLocal, "arbiter"), 0o755); err != nil {
		t.Fatalf("建 alice 目录失败：%v", err)
	}
	// alice 的 per-user pin（ProgramData 缺失场景）。
	pin := map[string]any{"path": filepath.Join(root, "alice-install", "arbiter-desktop.exe"), "sha256": strings.Repeat("a", 64)}
	raw, _ := json.Marshal(pin)
	if err := os.WriteFile(filepath.Join(aliceLocal, "arbiter", DesktopExePinFileName), raw, 0o644); err != nil {
		t.Fatalf("写 alice pin 失败：%v", err)
	}

	// bob 登录：PROGRAMDATA 为空、bob 的 LOCALAPPDATA 里没有 pin → 解析失败。
	withEnvDirs(t, "", bobLocal)
	s := &Server{DataDir: root}
	if _, err := s.loadDesktopPin(); err == nil {
		t.Fatal("bob 会话不应读到 alice 的 pin（必须 fail-closed）")
	}
	// 同一个进程切回 alice：能找到自己的 pin。
	withEnvDirs(t, "", aliceLocal)
	s = &Server{DataDir: root}
	pinLoaded, err := s.loadDesktopPin()
	if err != nil || pinLoaded == nil {
		t.Fatalf("alice 应能读到自己 per-user 的 pin：pin=%v err=%v", pinLoaded, err)
	}
}

// 桌面端标记的请求才走身份层；普通本机读（脚本/CLI）不做进程反查。
func TestDesktopIdentityOnlyForDesktopFlaggedRequests(t *testing.T) {
	s := &Server{ListenAddr: "127.0.0.1:8787"}
	plain := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	plain.RemoteAddr = "127.0.0.1:50001"
	if ok, reason := s.VerifyDesktopIdentity(plain); ok || reason != "not_desktop" {
		t.Fatalf("非桌面标记请求不应走身份层：ok=%v reason=%s", ok, reason)
	}
	// 远程地址源端口解析：正常端口 / 0（进程内）/ 非法 → 0 / -1，行为不同。
	cases := map[string]int{
		"127.0.0.1:54321": 54321,
		"127.0.0.1:0":     0,
		"[::1]:8787":      8787,
		"":                -1,
		"not-an-addr":     -1,
	}
	for addr, want := range cases {
		if got := desktopRemotePort(addr); got != want {
			t.Fatalf("desktopRemotePort(%q)=%d want %d", addr, got, want)
		}
	}
}
