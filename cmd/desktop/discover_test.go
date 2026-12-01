//go:build windows

package main

// 服务地址发现的单元测试：不连真实端口，全部用环境变量 / 临时目录 / httptest。
//
// 覆盖点：
//   - 环境变量优先级：ARBITER_REMOTE_BASE > ARBITER_URL > ARBITER_ADDR，
//     且命中 env 时不该再去看 addr.txt / 探测端口；
//   - addr.txt：host:port 与完整 URL 两种写法、trim 空白、exe 同目录优先；
//   - 候选端口探测：多个候选里选中 /api/health ok==true 的那个（顺序也断言）；
//   - 全失败返回空（调用方走本地库，现有回退行为不退化）。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// clearDiscoverEnv 把三个发现用的环境变量清空，避免宿主环境串味。
func clearDiscoverEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"ARBITER_REMOTE_BASE", "ARBITER_URL", "ARBITER_ADDR"} {
		t.Setenv(k, "")
	}
}

// withDiscoverDeps 替换 addr.txt 查找目录、候选端口与拼接函数，测试结束自动还原。
// dirs 传 nil 表示「没有任何 addr.txt」。
func withDiscoverDeps(t *testing.T, dirs []string, ports []int, url func(int) string) {
	t.Helper()
	oldDirs, oldPorts, oldURL := discoverAddrDirs, discoverCandidatePorts, discoverPortURL
	discoverAddrDirs = func() []string { return dirs }
	discoverCandidatePorts = ports
	discoverPortURL = url
	t.Cleanup(func() {
		discoverAddrDirs, discoverCandidatePorts, discoverPortURL = oldDirs, oldPorts, oldURL
	})
}

// newHealthServer 起一个只回答 /api/health 的假服务，ok 决定 body 里的 ok 字段。
func newHealthServer(t *testing.T, ok bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if ok {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":false}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// writeAddrFile 在临时目录下造 data\addr.txt，返回该目录（模拟 exe 同目录或 CWD）。
func writeAddrFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("建 data 目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "addr.txt"), []byte(content), 0o644); err != nil {
		t.Fatalf("写 addr.txt 失败：%v", err)
	}
	return dir
}

// TestDiscoverEnvPriority 环境变量是显式配置：命中即返回，不去找 addr.txt、也不探测端口。
func TestDiscoverEnvPriority(t *testing.T) {
	// 先准备一个「如果被读到就会命中」的 addr.txt，以及一个「如果被探测就会命中」的探测计划；
	// 环境变量命中时两者都不该被使用。
	addrDir := writeAddrFile(t, "127.0.0.1:18888\n")
	probed := false
	withDiscoverDeps(t, []string{addrDir}, []int{1}, func(int) string {
		probed = true
		return newHealthServer(t, true).URL
	})

	t.Run("ARBITER_URL 完整 URL", func(t *testing.T) {
		clearDiscoverEnv(t)
		t.Setenv("ARBITER_URL", "http://127.0.0.1:8790")
		base, src := discoverServiceBase()
		if base != "http://127.0.0.1:8790" || src != addrSourceEnv {
			t.Fatalf("ARBITER_URL 应命中 env：base=%q src=%q", base, src)
		}
	})

	t.Run("ARBITER_URL 去掉末尾斜杠", func(t *testing.T) {
		clearDiscoverEnv(t)
		t.Setenv("ARBITER_URL", "  http://127.0.0.1:8790/  ")
		if base, src := discoverServiceBase(); base != "http://127.0.0.1:8790" || src != addrSourceEnv {
			t.Fatalf("应 trim 空白与末尾斜杠：base=%q src=%q", base, src)
		}
	})

	t.Run("ARBITER_ADDR 补 http://", func(t *testing.T) {
		clearDiscoverEnv(t)
		t.Setenv("ARBITER_ADDR", "127.0.0.1:8791")
		if base, src := discoverServiceBase(); base != "http://127.0.0.1:8791" || src != addrSourceEnv {
			t.Fatalf("ARBITER_ADDR 应补 http:// 命中 env：base=%q src=%q", base, src)
		}
	})

	t.Run("ARBITER_URL 优先于 ARBITER_ADDR", func(t *testing.T) {
		clearDiscoverEnv(t)
		t.Setenv("ARBITER_URL", "http://127.0.0.1:8790")
		t.Setenv("ARBITER_ADDR", "127.0.0.1:8791")
		if base, _ := discoverServiceBase(); base != "http://127.0.0.1:8790" {
			t.Fatalf("URL 应优先于 ADDR，实际 %q", base)
		}
	})

	t.Run("ARBITER_REMOTE_BASE 优先级最高（兼容既有覆盖）", func(t *testing.T) {
		clearDiscoverEnv(t)
		t.Setenv("ARBITER_REMOTE_BASE", "http://127.0.0.1:18999")
		t.Setenv("ARBITER_URL", "http://127.0.0.1:8790")
		t.Setenv("ARBITER_ADDR", "127.0.0.1:8791")
		base, src := discoverServiceBase()
		if base != "http://127.0.0.1:18999" || src != addrSourceEnv {
			t.Fatalf("ARBITER_REMOTE_BASE 应最高：base=%q src=%q", base, src)
		}
	})

	if probed {
		t.Fatal("环境变量命中时不该走到候选端口探测")
	}
}

// TestDiscoverAddrTxt addr.txt 优先于候选探测；两种写法都兼容；exe 同目录优先于 CWD。
func TestDiscoverAddrTxt(t *testing.T) {
	clearDiscoverEnv(t)
	probed := false
	withDiscoverDeps(t, nil, []int{1}, func(int) string {
		probed = true
		return newHealthServer(t, true).URL
	})

	t.Run("host:port 写法", func(t *testing.T) {
		dir := writeAddrFile(t, "127.0.0.1:8788\n")
		withDiscoverDeps(t, []string{dir}, []int{1}, discoverPortURL)
		base, src := discoverServiceBase()
		if base != "http://127.0.0.1:8788" || src != addrSourceAddrTxt {
			t.Fatalf("addr.txt 应命中 addr.txt：base=%q src=%q", base, src)
		}
	})

	t.Run("完整 URL 写法且 trim 空白", func(t *testing.T) {
		dir := writeAddrFile(t, "  http://127.0.0.1:8890/  \r\n")
		withDiscoverDeps(t, []string{dir}, []int{1}, discoverPortURL)
		base, src := discoverServiceBase()
		if base != "http://127.0.0.1:8890" || src != addrSourceAddrTxt {
			t.Fatalf("应兼容完整 URL 并 trim：base=%q src=%q", base, src)
		}
	})

	t.Run("exe 同目录优先于 CWD", func(t *testing.T) {
		exeDir := writeAddrFile(t, "127.0.0.1:8801\n")
		cwdDir := writeAddrFile(t, "127.0.0.1:8802\n")
		withDiscoverDeps(t, []string{exeDir, cwdDir}, []int{1}, discoverPortURL)
		if base, _ := discoverServiceBase(); base != "http://127.0.0.1:8801" {
			t.Fatalf("应优先 exe 同目录的 addr.txt，实际 %q", base)
		}
	})

	t.Run("第一个目录没有文件时看下一个", func(t *testing.T) {
		empty := t.TempDir()
		second := writeAddrFile(t, "127.0.0.1:8803\n")
		withDiscoverDeps(t, []string{empty, second}, []int{1}, discoverPortURL)
		if base, _ := discoverServiceBase(); base != "http://127.0.0.1:8803" {
			t.Fatalf("应回退到第二个目录，实际 %q", base)
		}
	})

	t.Run("没有 addr.txt 时才探测端口", func(t *testing.T) {
		probed = false
		alive := newHealthServer(t, true)
		withDiscoverDeps(t, []string{}, []int{1}, func(int) string {
			probed = true
			return alive.URL
		})
		base, src := discoverServiceBase()
		if base != alive.URL || src != addrSourceProbe {
			t.Fatalf("无 addr.txt 应走探测：base=%q src=%q", base, src)
		}
		if !probed {
			t.Fatal("应真的探测过候选端口")
		}
	})
}

// TestDiscoverProbeCandidates 候选端口逐个探测：不可达的跳过，选中第一个 ok==true 的；
// 顺序也断言（先 111 后 222），避免「碰巧连上最后一个」的假通过。
func TestDiscoverProbeCandidates(t *testing.T) {
	clearDiscoverEnv(t)

	dead := newHealthServer(t, false) // 端口通但 ok==false，不算可达
	alive := newHealthServer(t, true)

	var order []int
	withDiscoverDeps(t, []string{}, []int{111, 222}, func(port int) string {
		order = append(order, port)
		if port == 111 {
			return dead.URL
		}
		return alive.URL
	})

	base, src := discoverServiceBase()
	if base != alive.URL || src != addrSourceProbe {
		t.Fatalf("应选中可达的那个：base=%q（期望 %q）src=%q", base, alive.URL, src)
	}
	if len(order) != 2 || order[0] != 111 || order[1] != 222 {
		t.Fatalf("应按候选顺序探测（先 111 后 222），实际 %v", order)
	}
}

// TestDiscoverAllFail 候选全失败（含连不上的死端口）时返回空：调用方走本地库。
func TestDiscoverAllFail(t *testing.T) {
	clearDiscoverEnv(t)

	dead := newHealthServer(t, false)
	deadHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(deadHTTP.Close)
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close() // 连接一定失败

	urls := map[int]string{1: dead.URL, 2: deadHTTP.URL, 3: closedURL}
	withDiscoverDeps(t, []string{}, []int{1, 2, 3}, func(port int) string { return urls[port] })

	base, src := discoverServiceBase()
	if base != "" || src != "" {
		t.Fatalf("全失败应返回空（本地库模式），实际 base=%q src=%q", base, src)
	}
}
