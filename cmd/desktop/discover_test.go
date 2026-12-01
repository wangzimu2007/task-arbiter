//go:build windows

package main

// 服务地址发现的单元测试：不连真实端口，全部用环境变量 / 临时目录 / httptest。
//
// 覆盖点：
//   - 环境变量优先级：ARBITER_REMOTE_BASE > ARBITER_URL > ARBITER_ADDR，
//     且命中 env 时不该再去看 addr.txt / 公布文件 / 探测端口；
//   - addr.txt：host:port 与完整 URL 两种写法、trim 空白、exe 同目录优先；
//   - desktop.json（手动指定）：优先于 addr.txt / 服务公布；空 serviceUrl 视为没配；
//   - service-addr.json（服务公布）：优先于端口探测；必须 /api/health 通过才采用，
//     指向死端口时回退到探测；
//   - 并行探测：加宽范围（8780..8850）里的真实端口能找到、按端口升序取第一个、
//     40 个候选并发而不是逐个等超时；
//   - 全失败返回空（调用方走本地库，现有回退行为不退化）。
//
// 每个用例都会把 %LOCALAPPDATA% 指到临时目录：否则会读到这台机器上真实服务发布的
// service-addr.json / 用户 desktop.json，测试结果就依赖环境了。

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// clearDiscoverEnv 把发现用的环境变量清空，并把 %LOCALAPPDATA% / 数据目录指到临时目录。
func clearDiscoverEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"ARBITER_REMOTE_BASE", "ARBITER_URL", "ARBITER_ADDR"} {
		t.Setenv(k, "")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	// 默认清空 PROGRAMDATA：让 publish API 落到 LOCALAPPDATA 临时目录（不碰真实
	// C:\ProgramData\arbiter）。需要验 ProgramData 那一级的用例自己调 withProgramData。
	t.Setenv("PROGRAMDATA", "")
	t.Setenv("ARBITER_DATA_DIR", t.TempDir())
}

// withProgramData 给当前用例指一个临时 %PROGRAMDATA%（测 ProgramData 公布那一级用）。
func withProgramData(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PROGRAMDATA", root)
	return root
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

// publishAddrFile 用生产 API 造一份服务公布文件（模拟服务主动公布）。
//
// 落点跟随生产优先级（%PROGRAMDATA% 优先，写不进去才 LOCALAPPDATA）；用例里
// clearDiscoverEnv 默认清空 PROGRAMDATA，所以这里落在 LOCALAPPDATA 临时目录。
func publishAddrFile(t *testing.T, base string, pid int) {
	t.Helper()
	if _, err := apibase.PublishServiceAddr(base, pid); err != nil {
		t.Fatalf("写服务公布文件失败：%v", err)
	}
}

// writeProgramDataAddrFile 直接往 %PROGRAMDATA%\arbiter\service-addr.json 造一份公布文件。
//
// 为什么不用 PublishServiceAddr：普通用户身份发布 API 会主动跳过 ProgramData
// （写进去后收紧 ACL 自己删不掉），而这里要验的正是"服务以 LocalSystem 跑时写的
// ProgramData 那一份能被桌面端发现"。
func writeProgramDataAddrFile(t *testing.T, base string, pid int) {
	t.Helper()
	path := apibase.ProgramDataServiceAddrPath()
	if path == "" {
		t.Skip("PROGRAMDATA 未设置，跳过 ProgramData 公布用例")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建 ProgramData 目录失败：%v", err)
	}
	rec := map[string]any{"base": normalizeBase(base), "addr": strings.TrimPrefix(normalizeBase(base), "http://"), "pid": pid}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("写 ProgramData 公布文件失败：%v", err)
	}
}

// writeRawDesktopConfig 直接写 desktop.json（用于测空值/坏 JSON 这类 SaveDesktopServiceURL 不会产生的内容）。
func writeRawDesktopConfig(t *testing.T, content string) {
	t.Helper()
	path := desktopConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建配置目录失败：%v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写 desktop.json 失败：%v", err)
	}
}

// TestDiscoverEnvPriority 环境变量是显式配置：命中即返回，不去找 addr.txt、也不探测端口。
func TestDiscoverEnvPriority(t *testing.T) {
	clearDiscoverEnv(t)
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

// TestDiscoverPublished 服务公布的地址优先于端口探测；命中 published 时不该再扫端口。
func TestDiscoverPublished(t *testing.T) {
	clearDiscoverEnv(t)
	published := newHealthServer(t, true)
	publishAddrFile(t, published.URL, os.Getpid())

	probed := false
	withDiscoverDeps(t, []string{}, []int{1}, func(int) string {
		probed = true
		return newHealthServer(t, true).URL
	})

	base, src := discoverServiceBase()
	if base != published.URL || src != addrSourcePublished {
		t.Fatalf("应命中服务公布：base=%q（期望 %q）src=%q", base, published.URL, src)
	}
	if probed {
		t.Fatal("published 命中时不该再探测端口")
	}
}

// TestDiscoverPublishedStaleFallsBackToProbe 公布的地址指向死端口（服务被强杀留下的陈旧文件）
// → 必须回退到端口探测，不能连一个没人监听的地址。
func TestDiscoverPublishedStaleFallsBackToProbe(t *testing.T) {
	clearDiscoverEnv(t)

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // 连接一定失败
	publishAddrFile(t, deadURL, 999999)

	alive := newHealthServer(t, true)
	withDiscoverDeps(t, []string{}, []int{1}, func(int) string { return alive.URL })

	base, src := discoverServiceBase()
	if base != alive.URL || src != addrSourceProbe {
		t.Fatalf("陈旧公布地址应回退探测：base=%q（期望 %q）src=%q", base, alive.URL, src)
	}
}

// TestDiscoverDesktopConfigPriority desktop.json 的手动指定优先于 addr.txt 与服务公布；
// 清除覆盖（空值）后回到自动顺序。
func TestDiscoverDesktopConfigPriority(t *testing.T) {
	clearDiscoverEnv(t)

	configured := newHealthServer(t, true)
	published := newHealthServer(t, true)
	publishAddrFile(t, published.URL, 1)
	addrDir := writeAddrFile(t, "127.0.0.1:18777\n")
	withDiscoverDeps(t, []string{addrDir}, []int{1}, func(int) string { return newHealthServer(t, true).URL })

	if err := SaveDesktopServiceURL(configured.URL); err != nil {
		t.Fatalf("写手动指定失败：%v", err)
	}
	base, src := discoverServiceBase()
	if base != configured.URL || src != addrSourceConfig {
		t.Fatalf("手动指定应最优先（在 addr.txt/公布之前）：base=%q（期望 %q）src=%q", base, configured.URL, src)
	}

	// 清除覆盖：回到 addr.txt（它比 published 优先）
	if err := SaveDesktopServiceURL(""); err != nil {
		t.Fatalf("清除手动指定失败：%v", err)
	}
	base, src = discoverServiceBase()
	if base != "http://127.0.0.1:18777" || src != addrSourceAddrTxt {
		t.Fatalf("清除后应回到 addr.txt：base=%q src=%q", base, src)
	}
}

// TestDiscoverEmptyDesktopConfigIgnored serviceUrl 为空 / 全是空白 = 没配，不能命中 config。
func TestDiscoverEmptyDesktopConfigIgnored(t *testing.T) {
	clearDiscoverEnv(t)
	published := newHealthServer(t, true)
	publishAddrFile(t, published.URL, 1)
	withDiscoverDeps(t, []string{}, []int{1}, func(int) string { return newHealthServer(t, true).URL })

	for _, raw := range []string{`{"serviceUrl":""}`, `{"serviceUrl":"   "}`, `{}`} {
		writeRawDesktopConfig(t, raw)
		if got, err := LoadDesktopConfig(); err != nil || got != "" {
			t.Fatalf("%s 应视为没配：got %q err %v", raw, got, err)
		}
		base, src := discoverServiceBase()
		if base != published.URL || src != addrSourcePublished {
			t.Fatalf("%s 不该命中 config：base=%q src=%q", raw, base, src)
		}
	}
}

// TestDiscoverBrokenDesktopConfigIgnored 坏 JSON 不能把整个发现流程挡住，继续走后面的级。
func TestDiscoverBrokenDesktopConfigIgnored(t *testing.T) {
	clearDiscoverEnv(t)
	published := newHealthServer(t, true)
	publishAddrFile(t, published.URL, 1)
	writeRawDesktopConfig(t, `{"serviceUrl":`) // 半截 JSON
	withDiscoverDeps(t, []string{}, []int{1}, func(int) string { return newHealthServer(t, true).URL })

	base, src := discoverServiceBase()
	if base != published.URL || src != addrSourcePublished {
		t.Fatalf("坏配置应被忽略、继续走公布：base=%q src=%q", base, src)
	}
}

// TestDiscoverProbeCandidates 并行探测的选取语义：同一批里都可达时取端口升序第一个；
// 升序第一个不 ok 时取下一个；两个候选都要真的被探测过。
func TestDiscoverProbeCandidates(t *testing.T) {
	clearDiscoverEnv(t)

	dead := newHealthServer(t, false) // 端口通但 ok==false，不算可达
	alive := newHealthServer(t, true)
	alive2 := newHealthServer(t, true)

	t.Run("都可达取端口升序第一个", func(t *testing.T) {
		probed := map[int]bool{}
		withDiscoverDeps(t, []string{}, []int{111, 222}, func(port int) string {
			probed[port] = true
			if port == 111 {
				return alive.URL
			}
			return alive2.URL
		})
		base, src := discoverServiceBase()
		if base != alive.URL || src != addrSourceProbe {
			t.Fatalf("应按端口升序取第一个：base=%q（期望 %q）src=%q", base, alive.URL, src)
		}
		if !probed[111] || !probed[222] {
			t.Fatalf("两个候选都应被探测过：%v", probed)
		}
	})

	t.Run("升序第一个不可达时取下一个", func(t *testing.T) {
		withDiscoverDeps(t, []string{}, []int{111, 222}, func(port int) string {
			if port == 111 {
				return dead.URL
			}
			return alive.URL
		})
		base, src := discoverServiceBase()
		if base != alive.URL || src != addrSourceProbe {
			t.Fatalf("应跳过 ok==false 取下一个：base=%q（期望 %q）src=%q", base, alive.URL, src)
		}
	})
}

// TestDiscoverProbeRealWidenedPort 在加宽后的真实端口（8849，旧候选 8790..8799 之外）
// 起一个假服务，验证并行探测真的能扫到它（而不是只有测试桩能）。
func TestDiscoverProbeRealWidenedPort(t *testing.T) {
	clearDiscoverEnv(t)

	ln, err := net.Listen("tcp", "127.0.0.1:8849")
	if err != nil {
		t.Skipf("8849 被占用，跳过真实端口探测用例：%v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	// 8845 没人监听：连不上就跳过，继续 8849（同时验证顺序）
	withDiscoverDeps(t, []string{}, []int{8845, 8849}, discoverPortURL)
	base, src := discoverServiceBase()
	if base != "http://127.0.0.1:8849" || src != addrSourceProbe {
		t.Fatalf("应探测到加宽范围里的 8849：base=%q src=%q", base, src)
	}
}

// TestDiscoverProbeIsParallel 默认 71 个候选全「连上但不回话」时必须并发探测：
// 逐个等 150ms 超时要 10.6 秒，并行只该用约两批超时（~300ms）。t.Logf 记录实测耗时。
func TestDiscoverProbeIsParallel(t *testing.T) {
	clearDiscoverEnv(t)

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond) // > 150ms 探测超时：每个候选都会吃满超时
	}))
	t.Cleanup(slow.Close)

	ports := probePorts(discoverProbeFromPort, discoverProbeToPort) // 默认 8780..8850，71 个
	withDiscoverDeps(t, []string{}, ports, func(int) string { return slow.URL })

	start := time.Now()
	base, src := discoverServiceBase()
	elapsed := time.Since(start)
	t.Logf("并行探测 71 个「不回话」候选耗时：%v（逐个超时要 71×150ms=10.65s）", elapsed)

	if base != "" || src != "" {
		t.Fatalf("全超时应返回空（本地库模式），实际 base=%q src=%q", base, src)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("71 个候选并行探测应远快于逐个超时（逐个要 10.65s），实际 %v", elapsed)
	}
}

// TestDiscoverProbeSpecShape 钉住任务约定的探测参数：范围 8780..8850（71 个）、每批 40、超时 150ms。
func TestDiscoverProbeSpecShape(t *testing.T) {
	ports := probePorts(discoverProbeFromPort, discoverProbeToPort)
	if len(ports) != 71 {
		t.Fatalf("探测范围应是 71 个端口，实际 %d", len(ports))
	}
	if ports[0] != 8780 || ports[len(ports)-1] != 8850 {
		t.Fatalf("探测范围应是 8780..8850，实际 %d..%d", ports[0], ports[len(ports)-1])
	}
	// 升序 + 含 8793（任务里点名的示例端口）与加宽尾段 8850
	for i := 1; i < len(ports); i++ {
		if ports[i] != ports[i-1]+1 {
			t.Fatalf("候选端口应连续升序，第 %d 个断了：%v", i, ports[:i+1])
		}
	}
	if discoverProbeBatch != 40 {
		t.Fatalf("每批并发数应为 40，实际 %d", discoverProbeBatch)
	}
	if discoverProbeTimeout != 150*time.Millisecond {
		t.Fatalf("单次探测超时应为 150ms，实际 %v", discoverProbeTimeout)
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

// TestValidateServiceURL 设置卡手动输入的服务地址：只接受 http(s)://host:port。
func TestValidateServiceURL(t *testing.T) {
	ok := map[string]string{
		"http://127.0.0.1:9000":     "http://127.0.0.1:9000",
		" https://localhost:9443/ ": "https://localhost:9443",
		"127.0.0.1:8787":            "http://127.0.0.1:8787", // 容忍省略 scheme
	}
	for in, want := range ok {
		got, err := validateServiceURL(in)
		if err != nil || got != want {
			t.Fatalf("%q 应通过并规整成 %q：got %q err %v", in, want, got, err)
		}
	}

	bad := []string{
		"",
		"   ",
		"ftp://127.0.0.1:9000",
		"http://127.0.0.1",          // 缺端口
		"http://127.0.0.1:0",        // 端口越界
		"http://127.0.0.1:70000",    // 端口越界
		"http://127.0.0.1:9000/api", // 带路径
		"http://127.0.0.1:9000?x=1", // 带参数
	}
	for _, in := range bad {
		if got, err := validateServiceURL(in); err == nil {
			t.Fatalf("%q 应被拒绝，实际通过成 %q", in, got)
		}
	}
}

// writeAppDataAddrFile 直接往 %LOCALAPPDATA%\arbiter\service-addr.json 造一份公布文件。
func writeAppDataAddrFile(t *testing.T, base string, pid int) {
	t.Helper()
	path := apibase.AppDataServiceAddrPath()
	if path == "" {
		t.Skip("LOCALAPPDATA 未设置，跳过 LOCALAPPDATA 公布用例")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建 LOCALAPPDATA 目录失败：%v", err)
	}
	rec := map[string]any{"base": normalizeBase(base), "addr": strings.TrimPrefix(normalizeBase(base), "http://"), "pid": pid}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("写 LOCALAPPDATA 公布文件失败：%v", err)
	}
}

// TestDiscoverPublishedProgramData 公布文件在 %PROGRAMDATA%\arbiter（服务以 LocalSystem
// 跑时写的位置）：桌面端必须能找到 —— 这正是修掉的核心 bug（之前只看 LOCALAPPDATA，
// 而 LocalSystem 的 %LOCALAPPDATA% 是系统 profile，交互用户读不到）。
func TestDiscoverPublishedProgramData(t *testing.T) {
	clearDiscoverEnv(t)
	withProgramData(t)
	alive := newHealthServer(t, true)
	writeProgramDataAddrFile(t, alive.URL, 12345)
	withDiscoverDeps(t, []string{}, []int{1}, func(int) string { return newHealthServer(t, true).URL })

	base, src := discoverServiceBase()
	if base != alive.URL || src != addrSourcePublished {
		t.Fatalf("应命中 ProgramData 公布：base=%q（期望 %q）src=%q", base, alive.URL, src)
	}
}

// TestDiscoverPublishedTriesBoth 两份公布文件都试：
// LOCALAPPDATA 那份陈旧（死端口）时用 ProgramData 那份；LOCALAPPDATA 活着时优先它。
func TestDiscoverPublishedTriesBoth(t *testing.T) {
	clearDiscoverEnv(t)
	withProgramData(t)
	withDiscoverDeps(t, []string{}, []int{1}, func(int) string { return newHealthServer(t, true).URL })

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	writeAppDataAddrFile(t, deadURL, 900) // 陈旧：指向死端口
	alivePD := newHealthServer(t, true)
	writeProgramDataAddrFile(t, alivePD.URL, 901)

	if base, src := discoverServiceBase(); base != alivePD.URL || src != addrSourcePublished {
		t.Fatalf("LOCALAPPDATA 陈旧时应回落 ProgramData：base=%q（期望 %q）src=%q", base, alivePD.URL, src)
	}

	aliveLocal := newHealthServer(t, true)
	writeAppDataAddrFile(t, aliveLocal.URL, 902)
	if base, src := discoverServiceBase(); base != aliveLocal.URL || src != addrSourcePublished {
		t.Fatalf("LOCALAPPDATA 活着时应优先它：base=%q（期望 %q）src=%q", base, aliveLocal.URL, src)
	}
}
