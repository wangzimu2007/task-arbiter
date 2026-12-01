package main

// 服务发现 + 令牌读取测试。
//
// 发现逻辑的路径/探测都写成包内变量，这里替换成临时目录与 httptest 假服务，
// 不读这台机器上真实的 %PROGRAMDATA%/...（也不能被真实公布文件影响）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubPublishedPaths 临时替换公布文件候选路径（t.Cleanup 恢复）。
func stubPublishedPaths(t *testing.T, paths ...string) {
	t.Helper()
	old := publishedAddrPaths
	publishedAddrPaths = func() []string { return paths }
	t.Cleanup(func() { publishedAddrPaths = old })
}

// stubAddrDirs 临时替换 data\addr.txt 的查找目录。
func stubAddrDirs(t *testing.T, dirs ...string) {
	t.Helper()
	old := addrFileDirs
	addrFileDirs = func() []string { return dirs }
	t.Cleanup(func() { addrFileDirs = old })
}

// writeServiceAddr 在 dir 下写一份 service-addr.json，返回文件路径。
func writeServiceAddr(t *testing.T, dir, base string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	path := filepath.Join(dir, serviceAddrFileName)
	data, err := json.Marshal(serviceAddrRecord{Base: base, Addr: strings.TrimPrefix(base, "http://")})
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("写公布文件失败：%v", err)
	}
	return path
}

// startLiveArbiter 起一个 /api/health 返回 {"ok":true} 的假服务。
func startLiveArbiter(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			t.Errorf("健康复核不该请求其它路径：%s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"ok":true,"pid":1,"stateReadable":true,"version":"x"}`))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestNormalizeBase 覆盖两种写法。
func TestNormalizeBase(t *testing.T) {
	cases := map[string]string{
		"":                        "",
		"  ":                      "",
		"127.0.0.1:8787":          "http://127.0.0.1:8787",
		"http://127.0.0.1:8787":   "http://127.0.0.1:8787",
		"http://127.0.0.1:8787/":  "http://127.0.0.1:8787",
		" http://localhost:9000 ": "http://localhost:9000",
	}
	for in, want := range cases {
		if got := normalizeBase(in); got != want {
			t.Fatalf("normalizeBase(%q)=%q，应为 %q", in, got, want)
		}
	}
}

// TestDiscoverExplicitURLWins：-url / ARBITER_URL 优先，且不做健康复核。
func TestDiscoverExplicitURLWins(t *testing.T) {
	live := startLiveArbiter(t)
	stubPublishedPaths(t, writeServiceAddr(t, t.TempDir(), live.URL))
	stubAddrDirs(t, t.TempDir())

	base, source := discoverBase("http://127.0.0.1:1234")
	if base != "http://127.0.0.1:1234" || source != "url" {
		t.Fatalf("显式 URL 应优先：base=%q source=%q", base, source)
	}
}

// TestEnvBase：-url 优先于 ARBITER_URL。
func TestEnvBase(t *testing.T) {
	t.Setenv("ARBITER_URL", "127.0.0.1:8787")
	if got := envBase(""); got != "http://127.0.0.1:8787" {
		t.Fatalf("ARBITER_URL 应生效：%q", got)
	}
	if got := envBase("http://127.0.0.1:9999"); got != "http://127.0.0.1:9999" {
		t.Fatalf("-url 应优先于环境变量：%q", got)
	}
	t.Setenv("ARBITER_URL", "")
	if got := envBase(""); got != "" {
		t.Fatalf("都没有时应为空：%q", got)
	}
}

// TestDiscoverPublishedProgramData：PROGRAMDATA 公布文件优先，且必须过健康复核。
func TestDiscoverPublishedProgramData(t *testing.T) {
	live := startLiveArbiter(t)
	programData := filepath.Join(t.TempDir(), "arbiter")
	writeServiceAddr(t, programData, live.URL)
	stubPublishedPaths(t, filepath.Join(programData, serviceAddrFileName))
	stubAddrDirs(t, t.TempDir())

	base, source := discoverBase("")
	if base != live.URL {
		t.Fatalf("应命中 PROGRAMDATA 公布地址：%q", base)
	}
	if source != "programdata" {
		t.Fatalf("来源应为 programdata：%q", source)
	}
}

// TestDiscoverSkipsStalePublished：第一个公布地址已死 → 跳过，命中第二个。
func TestDiscoverSkipsStalePublished(t *testing.T) {
	live := startLiveArbiter(t)
	dir := t.TempDir()
	stale := writeServiceAddr(t, filepath.Join(dir, "stale"), "http://127.0.0.1:1")
	fresh := writeServiceAddr(t, filepath.Join(dir, "fresh"), live.URL)
	stubPublishedPaths(t, stale, fresh)
	stubAddrDirs(t, t.TempDir())

	base, source := discoverBase("")
	if base != live.URL {
		t.Fatalf("应跳过陈旧公布地址：%q", base)
	}
	if source != "localappdata" {
		t.Fatalf("来源应为 localappdata：%q", source)
	}
}

// TestDiscoverAddrFileFallback：公布文件都没有 → data\addr.txt 兜底（不复核）。
func TestDiscoverAddrFileFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("建 data 目录失败：%v", err)
	}
	content := "\n  127.0.0.1:9911  \n"
	if err := os.WriteFile(filepath.Join(dir, "data", "addr.txt"), []byte(content), 0o644); err != nil {
		t.Fatalf("写 addr.txt 失败：%v", err)
	}
	stubPublishedPaths(t)
	stubAddrDirs(t, dir)

	base, source := discoverBase("")
	if base != "http://127.0.0.1:9911" {
		t.Fatalf("addr.txt 应被采用：%q", base)
	}
	if source != "addr.txt" {
		t.Fatalf("来源应为 addr.txt：%q", source)
	}
}

// TestDiscoverNothing：一个候选都没有 → 空。
func TestDiscoverNothing(t *testing.T) {
	stubPublishedPaths(t)
	stubAddrDirs(t, t.TempDir())
	base, source := discoverBase("")
	if base != "" || source != "" {
		t.Fatalf("应返回空：base=%q source=%q", base, source)
	}
}

// TestReadPublishedBaseWithoutBaseField：旧/手写文件只有 addr 字段也能用。
func TestReadPublishedBaseWithoutBaseField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, serviceAddrFileName)
	if err := os.WriteFile(path, []byte(`{"addr":"127.0.0.1:8787"}`), 0o644); err != nil {
		t.Fatalf("写文件失败：%v", err)
	}
	if got := readPublishedBase(path); got != "http://127.0.0.1:8787" {
		t.Fatalf("只有 addr 时应拼出基址：%q", got)
	}
}

// TestHealthProbeRejectsNonOK：健康复核要求 ok=true。
func TestHealthProbeRejectsNonOK(t *testing.T) {
	cases := []struct {
		name string
		code int
		body string
		want bool
	}{
		{"ok", http.StatusOK, `{"ok":true}`, true},
		{"ok=false", http.StatusOK, `{"ok":false}`, false},
		{"500", http.StatusInternalServerError, `{"ok":true}`, false},
		{"坏 JSON", http.StatusOK, `not-json`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte(c.body))
			}))
			defer ts.Close()
			if got := healthProbe(ts.URL); got != c.want {
				t.Fatalf("healthProbe(%s) 应为 %v", c.name, c.want)
			}
		})
	}
}

// TestLoadTokenExplicitPath：-token-file 内容原样使用（不校验格式）。
func TestLoadTokenExplicitPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.txt")
	if err := os.WriteFile(path, []byte("  custom-token  \n"), 0o600); err != nil {
		t.Fatalf("写令牌文件失败：%v", err)
	}
	token, source := loadToken(path)
	if token != "custom-token" {
		t.Fatalf("应读到显式令牌：%q", token)
	}
	if !strings.Contains(source, "显式令牌文件") {
		t.Fatalf("来源说明不对：%q", source)
	}
}

// TestLoadTokenDefaultProgramData：默认读 %PROGRAMDATA%\arbiter\lan-token.txt（64 hex）。
func TestLoadTokenDefaultProgramData(t *testing.T) {
	programData := t.TempDir()
	t.Setenv("PROGRAMDATA", programData)
	want := strings.Repeat("ab", 32) // 64 hex
	dir := filepath.Join(programData, "arbiter")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, lanTokenFileName), []byte(want+"\n"), 0o600); err != nil {
		t.Fatalf("写令牌文件失败：%v", err)
	}
	token, source := loadToken("")
	if token != want {
		t.Fatalf("应读到默认令牌：%q", token)
	}
	if !strings.Contains(source, "令牌文件") {
		t.Fatalf("来源说明不对：%q", source)
	}
}

// TestLoadTokenInvalidOrDefaultMissing：非法内容忽略；文件不存在不算错误。
func TestLoadTokenInvalidOrDefaultMissing(t *testing.T) {
	programData := t.TempDir()
	t.Setenv("PROGRAMDATA", programData)

	// 1) 缺失 → 空、不算错误
	if token, _ := loadToken(""); token != "" {
		t.Fatalf("没有令牌文件时应返回空：%q", token)
	}

	// 2) 内容不是 64 hex → 忽略
	dir := filepath.Join(programData, "arbiter")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, lanTokenFileName), []byte("not-a-token"), 0o600); err != nil {
		t.Fatalf("写令牌文件失败：%v", err)
	}
	if token, _ := loadToken(""); token != "" {
		t.Fatalf("非法令牌文件应被忽略：%q", token)
	}
}

// TestIsLANToken：64 位 hex 才算合法令牌。
func TestIsLANToken(t *testing.T) {
	if !isLANToken(strings.Repeat("0a", 32)) {
		t.Fatal("64 hex 应为合法令牌")
	}
	for _, bad := range []string{"", "abc", strings.Repeat("zz", 32), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		if isLANToken(bad) {
			t.Fatalf("非法令牌不应通过：%q", bad)
		}
	}
}
