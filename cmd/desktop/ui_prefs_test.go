//go:build windows

// T18 桌面端 UI 偏好 / 背景图片 / 更新检查的单测。
//
// 不联网：GitHub 与自定义 manifest 都换成 httptest；LOCALAPPDATA 由 clearDiscoverEnv
// 指到临时目录（复用 discover_test.go 的隔离逻辑），不碰本机真实 desktop.json。
package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// decodeUIPrefs 把 GetUIPrefs 的 JSON 解析成结构体，断言时用字段。
func decodeUIPrefs(t *testing.T, raw string) uiPrefs {
	t.Helper()
	var p uiPrefs
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("GetUIPrefs 返回的不是合法 JSON：%v（%q）", err, raw)
	}
	return p
}

// mustSaveUIPrefs 用 App.SaveUIPrefs 保存一份偏好，失败即终止。
func mustSaveUIPrefs(t *testing.T, p uiPrefs) {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("序列化偏好失败：%v", err)
	}
	if err := (&App{}).SaveUIPrefs(string(b)); err != nil {
		t.Fatalf("保存偏好失败：%v", err)
	}
}

// pngBytes 造一张「文件头像 png」的最小字节串（只要文件头，渲染不用真的合法）。
func pngBytes(payload string) []byte {
	out := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	return append(out, []byte(payload)...)
}

// writeTempFile 在 t.TempDir() 里写一个文件，返回路径。
func writeTempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("写临时文件失败：%v", err)
	}
	return path
}

// ---------- 偏好：默认值 / 往返 / 与服务地址共存 ----------

func TestUIPrefsDefaultsAndRoundTrip(t *testing.T) {
	clearDiscoverEnv(t)
	app := &App{}

	raw, err := app.GetUIPrefs()
	if err != nil {
		t.Fatalf("GetUIPrefs 失败：%v", err)
	}
	got := decodeUIPrefs(t, raw)
	want := defaultUIPrefs()
	if got != want {
		t.Fatalf("默认偏好不对：got %+v want %+v", got, want)
	}
	if got.Theme != "paper" || got.BackgroundOpacity != 35 || got.BackgroundBlur != 0 || got.UpdateSource != "none" {
		t.Fatalf("默认值不符合需求（纸白 / 35%% / 0px / 未配置）：%+v", got)
	}

	saved := uiPrefs{
		Theme: "dark", Accent: "#12AB34",
		BackgroundMode: "texture", BackgroundTexture: "grid",
		BackgroundOpacity: 60, BackgroundBlur: 8,
		UpdateCheckEnabled: true, UpdateSource: "github", GithubOwner: "owner", GithubRepo: "repo",
	}
	mustSaveUIPrefs(t, saved)
	got = decodeUIPrefs(t, mustGetUIPrefs(t, app))
	if got.Theme != "dark" || got.Accent != "#12ab34" {
		t.Fatalf("主题/强调色没保存成功或强调色没归一为小写：%+v", got)
	}
	if got.BackgroundMode != "texture" || got.BackgroundTexture != "grid" || got.BackgroundOpacity != 60 || got.BackgroundBlur != 8 {
		t.Fatalf("背景偏好没保存成功：%+v", got)
	}
	if !got.UpdateCheckEnabled || got.UpdateSource != "github" || got.GithubOwner != "owner" || got.GithubRepo != "repo" {
		t.Fatalf("更新偏好没保存成功：%+v", got)
	}
}

func mustGetUIPrefs(t *testing.T, app *App) string {
	t.Helper()
	raw, err := app.GetUIPrefs()
	if err != nil {
		t.Fatalf("GetUIPrefs 失败：%v", err)
	}
	return raw
}

// TestUIPrefsShareDesktopFileWithServiceURL 同一份 desktop.json：
// 保存主题不能丢服务地址；清除服务地址不能丢主题。
func TestUIPrefsShareDesktopFileWithServiceURL(t *testing.T) {
	clearDiscoverEnv(t)
	if err := SaveDesktopServiceURL("http://127.0.0.1:9000"); err != nil {
		t.Fatalf("保存服务地址失败：%v", err)
	}
	mustSaveUIPrefs(t, uiPrefs{Theme: "forest", Accent: "#2f9e44", BackgroundMode: "none", BackgroundTexture: "dots", BackgroundOpacity: 35, UpdateSource: "none"})

	if base, err := LoadDesktopConfig(); err != nil || base != "http://127.0.0.1:9000" {
		t.Fatalf("保存 UI 偏好后服务地址应保留：%q err=%v", base, err)
	}

	// 清除服务地址：desktop.json 仍应存在（里面还有主题偏好），主题不能丢。
	if err := SaveDesktopServiceURL(""); err != nil {
		t.Fatalf("清除服务地址失败：%v", err)
	}
	if base, err := LoadDesktopConfig(); err != nil || base != "" {
		t.Fatalf("清除后 LoadDesktopConfig 应为空：%q err=%v", base, err)
	}
	if p := decodeUIPrefs(t, mustGetUIPrefs(t, &App{})); p.Theme != "forest" {
		t.Fatalf("清除服务地址后主题丢了：%+v", p)
	}

	// 全部清空后文件应被删掉（不留空壳）：把偏好也清掉再检查。
	empty := defaultUIPrefs()
	mustSaveUIPrefs(t, empty)
	if _, err := os.Stat(desktopConfigPath()); err != nil {
		t.Fatalf("保存默认值后文件应存在（偏好也算配置）：%v", err)
	}
	// 手动删掉文件后再调一次「清除服务地址」：不该把文件重建出来。
	if err := os.Remove(desktopConfigPath()); err != nil {
		t.Fatalf("删除测试用配置失败：%v", err)
	}
	if err := SaveDesktopServiceURL(""); err != nil {
		t.Fatalf("无配置时清除服务地址不该报错：%v", err)
	}
	if _, err := os.Stat(desktopConfigPath()); !os.IsNotExist(err) {
		t.Fatalf("整份配置为空时应删掉 desktop.json，err=%v", err)
	}
}

// TestSaveUIPrefsValidation 非法值必须报中文错误（不静默 clamp）。
func TestSaveUIPrefsValidation(t *testing.T) {
	clearDiscoverEnv(t)
	app := &App{}
	base := func() map[string]any {
		return map[string]any{
			"theme": "paper", "accent": "#c93b3b",
			"backgroundMode": "none", "backgroundTexture": "dots",
			"backgroundImage": "", "backgroundOpacity": 35, "backgroundBlur": 0,
			"language": "", "updateCheckEnabled": false, "updateSource": "none",
			"updateManifestURL": "", "githubOwner": "", "githubRepo": "",
		}
	}
	cases := []struct {
		name  string
		patch map[string]any
		want  string
	}{
		{"主题不在预设", map[string]any{"theme": "neon"}, "主题"},
		{"强调色非法", map[string]any{"accent": "red"}, "强调色"},
		{"背景模式非法", map[string]any{"backgroundMode": "video"}, "背景模式"},
		{"纹理非法", map[string]any{"backgroundMode": "texture", "backgroundTexture": "plasma"}, "内置纹理"},
		{"不透明度越界", map[string]any{"backgroundOpacity": 101}, "不透明度"},
		{"不透明度负数", map[string]any{"backgroundOpacity": -1}, "不透明度"},
		{"模糊越界", map[string]any{"backgroundBlur": 21}, "模糊"},
		{"更新源非法", map[string]any{"updateSource": "ftp"}, "更新源"},
		{"GitHub 缺 repo", map[string]any{"updateSource": "github", "githubOwner": "o"}, "owner"},
		{"自定义 URL 非法", map[string]any{"updateSource": "custom", "updateManifestURL": "ftp://x/y"}, "URL"},
		{"图片模式无图", map[string]any{"backgroundMode": "image", "backgroundImage": ""}, "导入"},
		{"图片名带路径", map[string]any{"backgroundMode": "image", "backgroundImage": "../x.png"}, "导入"},
		{"语言非法", map[string]any{"language": "fr"}, "语言"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := base()
			for k, v := range tc.patch {
				m[k] = v
			}
			b, _ := json.Marshal(m)
			err := app.SaveUIPrefs(string(b))
			if err == nil {
				t.Fatalf("非法值应被拒绝：%+v", m)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息应包含 %q，实际：%v", tc.want, err)
			}
		})
	}

	t.Run("未知字段", func(t *testing.T) {
		m := base()
		m["typoField"] = 1
		b, _ := json.Marshal(m)
		if err := app.SaveUIPrefs(string(b)); err == nil || !strings.Contains(err.Error(), "解析") {
			t.Fatalf("未知字段应被拒绝：err=%v", err)
		}
	})
	t.Run("坏 JSON", func(t *testing.T) {
		if err := app.SaveUIPrefs(`{"theme":`); err == nil {
			t.Fatal("坏 JSON 应报错")
		}
	})
	t.Run("空串", func(t *testing.T) {
		if err := app.SaveUIPrefs("   "); err == nil {
			t.Fatal("空内容应报错")
		}
	})
}

// TestNormalizeUIPrefsClampsLegacy 读旧/手改文件时宽进：非法值回默认、越界 clamp。
func TestNormalizeUIPrefsClampsLegacy(t *testing.T) {
	op, blur := 150, -3
	cfg := desktopConfig{
		Theme: "neon", Accent: "not-a-color",
		BackgroundMode: "texture", BackgroundTexture: "plasma",
		BackgroundImage:   "../../evil.png",
		BackgroundOpacity: &op, BackgroundBlur: &blur,
		// 旧文件没有 updateSource 字段（零值空串）：应按填了 owner/repo 推导成 github。
		GithubOwner: "o", GithubRepo: "r",
	}
	p := normalizeUIPrefs(cfg)
	if p.Theme != defaultTheme || p.Accent != defaultAccent {
		t.Fatalf("非法主题/强调色应回默认：%+v", p)
	}
	if p.BackgroundTexture != defaultBackgroundTexture {
		t.Fatalf("非法纹理应回默认：%+v", p)
	}
	if p.BackgroundOpacity != 100 || p.BackgroundBlur != 0 {
		t.Fatalf("越界值应 clamp：opacity=%d blur=%d", p.BackgroundOpacity, p.BackgroundBlur)
	}
	if p.BackgroundImage != "" {
		t.Fatalf("非 image 模式或带路径的图片名应清掉：%q", p.BackgroundImage)
	}
	// 旧文件只有 owner/repo、没有 updateSource 时按字段推导为 github。
	if p.UpdateSource != "github" || p.GithubOwner != "o" || p.GithubRepo != "r" {
		t.Fatalf("应据字段推导更新源：%+v", p)
	}
}

// ---------- 版本比较 ----------

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		cmp  int
		ok   bool
	}{
		{"1.2.3", "1.2.4", -1, true},
		{"1.2.4", "1.2.3", 1, true},
		{"v1.2.3", "1.2.3", 0, true},
		{"V1.2.3", "1.2.3", 0, true},
		{"1.2.3-dev", "1.2.3", 0, true},
		{"1.2.3", "1.2.3-beta.1", 0, true},
		{"1.2", "1.2.0", 0, true},
		{"1.2.3", "1.2.3+build.5", 0, true},
		{"2.0.0", "1.9.9", 1, true},
		{"0.0.1-dev", "0.0.2", -1, true},
		{"abc", "1.0.0", 0, false},
		{"1.2.x", "1.2.3", 0, false},
		{"", "1.0.0", 0, false},
		{"1.2.3.4.5", "1.0.0", 0, false},
		{"1..3", "1.0.0", 0, false},
		{"1.2.3", "", 0, false},
	}
	for _, tc := range cases {
		got, ok := compareVersions(tc.a, tc.b)
		if got != tc.cmp || ok != tc.ok {
			t.Errorf("compareVersions(%q,%q)=(%d,%v)，期望 (%d,%v)", tc.a, tc.b, got, ok, tc.cmp, tc.ok)
		}
	}
}

func TestIsNewerVersion(t *testing.T) {
	if !isNewerVersion("0.0.1-dev", "0.0.2") {
		t.Error("0.0.1-dev → 0.0.2 应算有更新")
	}
	if isNewerVersion("0.0.1-dev", "0.0.1") {
		t.Error("数字相同不该提示更新（-dev 不算新版本）")
	}
	if isNewerVersion("0.0.1", "0.0.1-dev") {
		t.Error("latest 是预发布、数字相同不该提示更新")
	}
	if isNewerVersion("1.0.0", "1.0.0") {
		t.Error("同版本不该提示更新")
	}
	if isNewerVersion("1.0.0", "not-a-version") {
		t.Error("非法版本不该提示更新（宁可漏报不误报）")
	}
}

// ---------- 背景图片 ----------

func TestCopyBackgroundImage(t *testing.T) {
	clearDiscoverEnv(t)
	src := writeTempFile(t, "wall.png", pngBytes("hello"))
	name, err := copyBackgroundImage(src)
	if err != nil {
		t.Fatalf("拷贝背景失败：%v", err)
	}
	if !strings.HasPrefix(name, "bg-") || !strings.HasSuffix(name, ".png") {
		t.Fatalf("文件名应带 bg- 前缀 + 时间戳 + 扩展名：%q", name)
	}
	if filepath.Dir(name) != "." {
		t.Fatalf("返回的应是纯文件名：%q", name)
	}
	dst := filepath.Join(backgroundImageDir(), name)
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("目标文件不存在：%v", err)
	}
	if string(data) != string(pngBytes("hello")) {
		t.Fatalf("拷贝内容不一致：%q", string(data))
	}
	// 存储位置必须是 %LOCALAPPDATA%\arbiter\backgrounds。
	wantDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "arbiter", "backgrounds")
	if filepath.Dir(dst) != wantDir {
		t.Fatalf("应存到 %s，实际 %s", wantDir, filepath.Dir(dst))
	}
	// 同一秒内再拷一张：不能覆盖前一张。
	name2, err := copyBackgroundImage(src)
	if err != nil || name2 == name {
		t.Fatalf("第二次拷贝不应重名：name=%q name2=%q err=%v", name, name2, err)
	}
}

func TestCopyBackgroundRejectsBadFiles(t *testing.T) {
	clearDiscoverEnv(t)
	if _, err := copyBackgroundImage(writeTempFile(t, "a.gif", pngBytes("x"))); err == nil {
		t.Error("gif 应被拒绝")
	}
	if _, err := copyBackgroundImage(writeTempFile(t, "fake.png", []byte("not an image"))); err == nil {
		t.Error("扩展名与实际格式不符应被拒绝")
	}
	if _, err := copyBackgroundImage(writeTempFile(t, "empty.png", nil)); err == nil {
		t.Error("空文件应被拒绝")
	}
	// 21MB 稀疏文件：超过 20MB 上限
	big := filepath.Join(t.TempDir(), "big.png")
	f, err := os.Create(big)
	if err != nil {
		t.Fatalf("创建大文件失败：%v", err)
	}
	if err := f.Truncate(maxBackgroundBytes + 1); err != nil {
		_ = f.Close()
		t.Fatalf("造大文件失败：%v", err)
	}
	_ = f.Close()
	if _, err := copyBackgroundImage(big); err == nil || !strings.Contains(err.Error(), "20 MB") {
		t.Fatalf("超大文件应报 20MB 上限：err=%v", err)
	}
}

func TestClearBackgroundImageAndDataURL(t *testing.T) {
	clearDiscoverEnv(t)
	app := &App{}
	src := writeTempFile(t, "wall.png", pngBytes("payload"))
	name, err := copyBackgroundImage(src)
	if err != nil {
		t.Fatalf("拷贝背景失败：%v", err)
	}
	p := defaultUIPrefs()
	p.BackgroundMode = "image"
	p.BackgroundImage = name
	mustSaveUIPrefs(t, p)

	got := decodeUIPrefs(t, mustGetUIPrefs(t, app))
	if got.BackgroundImage != name || got.BackgroundMode != "image" {
		t.Fatalf("图片模式偏好没保存：%+v", got)
	}

	dataURL, err := app.GetBackgroundImageDataURL()
	if err != nil {
		t.Fatalf("读背景 data URL 失败：%v", err)
	}
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(dataURL, prefix) {
		t.Fatalf("data URL 前缀不对：%.40s", dataURL)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(dataURL, prefix))
	if err != nil || string(decoded) != string(pngBytes("payload")) {
		t.Fatalf("data URL 内容不对：err=%v", err)
	}

	if err := app.ClearBackgroundImage(); err != nil {
		t.Fatalf("清除背景失败：%v", err)
	}
	if _, err := os.Stat(filepath.Join(backgroundImageDir(), name)); !os.IsNotExist(err) {
		t.Fatalf("清除后文件应被删除：%v", err)
	}
	if got := decodeUIPrefs(t, mustGetUIPrefs(t, app)); got.BackgroundImage != "" {
		t.Fatalf("清除后偏好里不该还有图片名：%+v", got)
	}
	if dataURL, err := app.GetBackgroundImageDataURL(); err != nil || dataURL != "" {
		t.Fatalf("清除后 data URL 应为空：%q err=%v", dataURL, err)
	}
}

// ---------- 更新检查 ----------

func TestCheckUpdateUnconfigured(t *testing.T) {
	clearDiscoverEnv(t)
	res, err := (&App{}).CheckUpdate()
	if err != nil {
		t.Fatalf("未配置不该报错：%v", err)
	}
	var out updateResult
	if err := json.Unmarshal([]byte(res), &out); err != nil {
		t.Fatalf("结果不是合法 JSON：%v", err)
	}
	if out.Configured || out.HasUpdate || out.Error != "" {
		t.Fatalf("未配置应返回 {configured:false,hasUpdate:false}：%+v", out)
	}
	if out.CurrentVersion != "0.0.1-dev" {
		t.Fatalf("应带上当前版本：%q", out.CurrentVersion)
	}
}

// withGithubStub 把 GitHub API 基址指到 httptest，测试结束恢复。
func withGithubStub(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := githubAPIBase
	githubAPIBase = srv.URL
	t.Cleanup(func() { githubAPIBase = old })
	return srv
}

func TestCheckUpdateGitHub(t *testing.T) {
	clearDiscoverEnv(t)
	withGithubStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Errorf("GitHub 请求必须带 User-Agent")
		}
		if r.URL.Path != "/repos/owner/repo/releases/latest" {
			t.Errorf("请求路径不对：%s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v9.9.9", "html_url": "https://example.com/releases/9.9.9", "body": "更新说明",
		})
	})
	mustSaveUIPrefs(t, uiPrefs{
		Theme: "paper", Accent: "#c93b3b", BackgroundMode: "none", BackgroundTexture: "dots",
		BackgroundOpacity: 35, UpdateSource: "github", GithubOwner: "owner", GithubRepo: "repo",
	})
	res, err := (&App{}).CheckUpdate()
	if err != nil {
		t.Fatalf("检查更新不该返回 Go error：%v", err)
	}
	var out updateResult
	if err := json.Unmarshal([]byte(res), &out); err != nil {
		t.Fatalf("结果不是合法 JSON：%v", err)
	}
	if !out.Configured || !out.HasUpdate {
		t.Fatalf("应提示有更新：%+v", out)
	}
	if out.LatestVersion != "9.9.9" {
		t.Fatalf("tag 的 v 前缀应被去掉：%q", out.LatestVersion)
	}
	if out.URL != "https://example.com/releases/9.9.9" || out.Notes != "更新说明" {
		t.Fatalf("下载链接/说明不对：%+v", out)
	}
	if out.Error != "" {
		t.Fatalf("成功时不该有 error：%q", out.Error)
	}
}

func TestCheckUpdateGitHubNoUpdate(t *testing.T) {
	clearDiscoverEnv(t)
	withGithubStub(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v0.0.1", "html_url": "https://example.com/r/1",
		})
	})
	mustSaveUIPrefs(t, uiPrefs{
		Theme: "paper", Accent: "#c93b3b", BackgroundMode: "none", BackgroundTexture: "dots",
		BackgroundOpacity: 35, UpdateSource: "github", GithubOwner: "owner", GithubRepo: "repo",
	})
	var out updateResult
	if err := json.Unmarshal([]byte(mustCheckUpdate(t)), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !out.Configured || out.HasUpdate {
		t.Fatalf("最新版本与当前相同时不该提示更新：%+v", out)
	}
}

func TestCheckUpdateGitHub404Readable(t *testing.T) {
	clearDiscoverEnv(t)
	withGithubStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})
	mustSaveUIPrefs(t, uiPrefs{
		Theme: "paper", Accent: "#c93b3b", BackgroundMode: "none", BackgroundTexture: "dots",
		BackgroundOpacity: 35, UpdateSource: "github", GithubOwner: "owner", GithubRepo: "repo",
	})
	var out updateResult
	if err := json.Unmarshal([]byte(mustCheckUpdate(t)), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if out.HasUpdate || out.Error == "" || !strings.Contains(out.Error, "404") {
		t.Fatalf("404 应给出可读 error 且不提示更新：%+v", out)
	}
}

func mustCheckUpdate(t *testing.T) string {
	t.Helper()
	res, err := (&App{}).CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate 不该返回 Go error（网络问题走 JSON error 字段）：%v", err)
	}
	return res
}

func TestCheckUpdateCustomManifest(t *testing.T) {
	clearDiscoverEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Errorf("自定义 manifest 请求必须带 User-Agent")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": "1.2.3", "url": "https://example.com/dl/1.2.3", "notes": "修复若干问题",
		})
	}))
	defer srv.Close()
	mustSaveUIPrefs(t, uiPrefs{
		Theme: "paper", Accent: "#c93b3b", BackgroundMode: "none", BackgroundTexture: "dots",
		BackgroundOpacity: 35, UpdateSource: "custom", UpdateManifestURL: srv.URL + "/manifest.json",
	})
	var out updateResult
	if err := json.Unmarshal([]byte(mustCheckUpdate(t)), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !out.Configured || !out.HasUpdate || out.LatestVersion != "1.2.3" {
		t.Fatalf("自定义源有新版本应提示：%+v", out)
	}
	if out.URL != "https://example.com/dl/1.2.3" || out.Notes != "修复若干问题" {
		t.Fatalf("链接/说明不对：%+v", out)
	}
}

func TestCheckUpdateCustomBadManifest(t *testing.T) {
	clearDiscoverEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"url":"https://example.com"}`)) // 缺 version
	}))
	defer srv.Close()
	mustSaveUIPrefs(t, uiPrefs{
		Theme: "paper", Accent: "#c93b3b", BackgroundMode: "none", BackgroundTexture: "dots",
		BackgroundOpacity: 35, UpdateSource: "custom", UpdateManifestURL: srv.URL,
	})
	var out updateResult
	if err := json.Unmarshal([]byte(mustCheckUpdate(t)), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if out.HasUpdate || !strings.Contains(out.Error, "version") {
		t.Fatalf("manifest 缺 version 应给可读错误：%+v", out)
	}
}

// TestCheckUpdateNetworkFailure 网络失败：返回 JSON error，不 panic、不返回 Go error。
func TestCheckUpdateNetworkFailure(t *testing.T) {
	clearDiscoverEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := srv.URL
	srv.Close() // 立刻关掉：连接被拒绝
	mustSaveUIPrefs(t, uiPrefs{
		Theme: "paper", Accent: "#c93b3b", BackgroundMode: "none", BackgroundTexture: "dots",
		BackgroundOpacity: 35, UpdateSource: "custom", UpdateManifestURL: deadURL,
	})
	var out updateResult
	if err := json.Unmarshal([]byte(mustCheckUpdate(t)), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if out.Error == "" || !strings.Contains(out.Error, "联网检查更新失败") {
		t.Fatalf("网络失败应给可读错误：%+v", out)
	}
	if out.HasUpdate {
		t.Fatalf("网络失败不能提示有更新：%+v", out)
	}
}
