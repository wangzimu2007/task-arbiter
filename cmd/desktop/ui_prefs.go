//go:build windows

// 桌面端「外观 + 更新检查」绑定（T18）。
//
// 分工：
//   - 所有偏好写在本机 %LOCALAPPDATA%\arbiter\desktop.json（与「手动指定服务地址」同一份文件，
//     见 discover.go 的 desktopConfig）；不碰服务端 API，也不进库。
//   - 前端只负责渲染；主题 / 背景参数的取值校验、版本比较都在这里，前端另有纯函数镜像，
//     保证「界面上看到的」和「这里校验的」规则一致（theme.test.js 两边都钉）。
//   - 更新检查只联网查询并提示，**绝不下载/安装**：返回结果给前端画横幅，安装交给用户自己点链接。
//
// 返回给前端的 JSON 字段（GetUIPrefs）：
//
//	theme / accent / backgroundMode / backgroundTexture / backgroundImage /
//	backgroundOpacity / backgroundBlur / language /
//	updateCheckEnabled / updateSource / updateManifestURL / githubOwner / githubRepo
//
// 说明：backgroundTexture 与 updateSource 是 T18 为了「4 种内置纹理」「三态更新源」新增的
// 辅助字段（需求列的字段全部保留）；读旧文件缺这两个字段时按默认值推导。
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// 主题预设（值 = CSS 的 html[data-theme] 标识；中文名见对应注释，前端会显示）。
	uiThemePaper   = "paper"   // 纸白（默认，现状）
	uiThemeDark    = "dark"    // 深色
	uiThemeMorandi = "morandi" // 莫兰迪
	uiThemeIndigo  = "indigo"  // 靛蓝
	uiThemeForest  = "forest"  // 森绿
	uiThemeAmber   = "amber"   // 暖橙
	uiThemeMono    = "mono"    // 极简黑白

	defaultTheme             = uiThemePaper
	defaultAccent            = "#c93b3b"
	defaultBackgroundMode    = "none"
	defaultBackgroundTexture = "dots"
	defaultBackgroundOpacity = 35
	defaultBackgroundBlur    = 0

	// maxBackgroundBytes：自定义背景图上限 20MB（需求硬约束）。
	maxBackgroundBytes = 20 << 20
	// updateHTTPTimeout：更新检查单次请求超时（需求硬约束 8s）。
	updateHTTPTimeout = 8 * time.Second
	// maxUpdateResponseBytes：更新接口响应上限，防呆（正常 release 描述远小于 1MB）。
	maxUpdateResponseBytes = 1 << 20
)

var (
	uiThemeIDs = []string{uiThemePaper, uiThemeDark, uiThemeMorandi, uiThemeIndigo, uiThemeForest, uiThemeAmber, uiThemeMono}
	// backgroundModes：无 / 内置纹理 / 自定义图片（三选一，纹理与图片互斥）。
	backgroundModes = []string{"none", "texture", "image"}
	// backgroundTextures：内置纹理（纯 CSS 渐变/几何，不引入外部图片）。
	backgroundTextures = []string{"dots", "grid", "diagonal", "aurora"}
	// updateSources：未配置 / GitHub Release / 自定义 manifest URL。
	updateSources = []string{"none", "github", "custom"}

	hexColorRE     = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	repoNameRE     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	backgroundExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".bmp": true}

	// updateHTTPClient / githubAPIBase / repoReleasesURL 是测试注入点：
	// 默认走真实 GitHub 与 8 秒超时；用例里换成 httptest 地址，不联网。
	updateHTTPClient = &http.Client{Timeout: updateHTTPTimeout}
	githubAPIBase    = "https://api.github.com"
)

// uiPrefs 是 GetUIPrefs 的响应体（字段名与前端约定一致，小驼峰）。
type uiPrefs struct {
	Theme              string `json:"theme"`
	Accent             string `json:"accent"`
	BackgroundMode     string `json:"backgroundMode"`
	BackgroundTexture  string `json:"backgroundTexture"`
	BackgroundImage    string `json:"backgroundImage"`
	BackgroundOpacity  int    `json:"backgroundOpacity"`
	BackgroundBlur     int    `json:"backgroundBlur"`
	Language           string `json:"language"`
	UpdateCheckEnabled bool   `json:"updateCheckEnabled"`
	UpdateSource       string `json:"updateSource"`
	UpdateManifestURL  string `json:"updateManifestURL"`
	GithubOwner        string `json:"githubOwner"`
	GithubRepo         string `json:"githubRepo"`
}

// defaultUIPrefs 返回全默认偏好（每个字段都有确定的默认值，前端不用再猜）。
func defaultUIPrefs() uiPrefs {
	return uiPrefs{
		Theme:             defaultTheme,
		Accent:            defaultAccent,
		BackgroundMode:    defaultBackgroundMode,
		BackgroundTexture: defaultBackgroundTexture,
		BackgroundOpacity: defaultBackgroundOpacity,
		BackgroundBlur:    defaultBackgroundBlur,
		UpdateSource:      "none",
	}
}

// normalizeUIPrefs 把 desktop.json 里读到的配置规整成合法偏好：
// 非法/缺失 → 默认值；0–100 / 0–20 越界 → clamp（读旧文件时宽进）。
//
// 保存路径不宽进：SaveUIPrefs 先严格校验，非法值直接报中文错误（需求要求）。
func normalizeUIPrefs(cfg desktopConfig) uiPrefs {
	p := defaultUIPrefs()
	if containsString(uiThemeIDs, cfg.Theme) {
		p.Theme = cfg.Theme
	}
	if hexColorRE.MatchString(strings.TrimSpace(cfg.Accent)) {
		p.Accent = strings.ToLower(strings.TrimSpace(cfg.Accent))
	}
	if containsString(backgroundModes, cfg.BackgroundMode) {
		p.BackgroundMode = cfg.BackgroundMode
	}
	if containsString(backgroundTextures, cfg.BackgroundTexture) {
		p.BackgroundTexture = cfg.BackgroundTexture
	}
	if cfg.BackgroundOpacity != nil {
		p.BackgroundOpacity = clampInt(*cfg.BackgroundOpacity, 0, 100)
	}
	if cfg.BackgroundBlur != nil {
		p.BackgroundBlur = clampInt(*cfg.BackgroundBlur, 0, 20)
	}
	p.BackgroundImage = safeBackgroundBasename(cfg.BackgroundImage)
	p.Language = strings.TrimSpace(cfg.Language)
	p.UpdateCheckEnabled = cfg.UpdateCheckEnabled
	p.UpdateManifestURL = strings.TrimSpace(cfg.UpdateManifestURL)
	p.GithubOwner = strings.TrimSpace(cfg.GithubOwner)
	p.GithubRepo = strings.TrimSpace(cfg.GithubRepo)

	// 更新源三态：显式字段优先；旧文件没有 updateSource 时按填了哪些字段推导。
	src := strings.TrimSpace(cfg.UpdateSource)
	switch {
	case containsString(updateSources, src):
		// 显式值直接用
	case p.GithubOwner != "" && p.GithubRepo != "":
		src = "github"
	case p.UpdateManifestURL != "":
		src = "custom"
	default:
		src = "none"
	}
	p.UpdateSource = src
	// 互斥：一个源只留它自己的字段，避免「切了源但旧值还在」的幽灵配置。
	switch src {
	case "github":
		p.UpdateManifestURL = ""
	case "custom":
		p.GithubOwner, p.GithubRepo = "", ""
	default:
		p.UpdateManifestURL, p.GithubOwner, p.GithubRepo = "", "", ""
	}
	// 纹理与自定义图片互斥：非 image 模式不留图片名。
	if p.BackgroundMode != "image" {
		p.BackgroundImage = ""
	}
	return p
}

// loadUIPrefs 读 desktop.json 并规整；坏 JSON 按默认值处理（不能因为偏好坏了就打不开界面）。
func loadUIPrefs() uiPrefs {
	cfg, err := readDesktopConfigFile()
	if err != nil {
		return defaultUIPrefs()
	}
	return normalizeUIPrefs(cfg)
}

// GetUIPrefs 返回本机 UI 偏好 JSON（前端启动时 / 打开设置抽屉时各拉一次）。
func (a *App) GetUIPrefs() (string, error) {
	b, err := json.Marshal(loadUIPrefs())
	return string(b), err
}

// validateUIPrefs 严格校验前端提交的偏好：非法值返回中文错误（不静默 clamp）。
func validateUIPrefs(p *uiPrefs) error {
	if !containsString(uiThemeIDs, p.Theme) {
		return fmt.Errorf("主题 %q 不在预设范围（可选：%s）", p.Theme, strings.Join(uiThemeIDs, " / "))
	}
	p.Accent = strings.TrimSpace(p.Accent)
	if !hexColorRE.MatchString(p.Accent) {
		return fmt.Errorf("强调色 %q 不是合法颜色：要 #rgb 或 #rrggbb 的十六进制值", p.Accent)
	}
	p.Accent = strings.ToLower(p.Accent)
	if !containsString(backgroundModes, p.BackgroundMode) {
		return fmt.Errorf("背景模式 %q 不合法（可选：none / texture / image）", p.BackgroundMode)
	}
	p.BackgroundTexture = strings.TrimSpace(p.BackgroundTexture)
	if p.BackgroundTexture == "" {
		p.BackgroundTexture = defaultBackgroundTexture
	}
	if !containsString(backgroundTextures, p.BackgroundTexture) {
		return fmt.Errorf("内置纹理 %q 不合法（可选：%s）", p.BackgroundTexture, strings.Join(backgroundTextures, " / "))
	}
	if p.BackgroundOpacity < 0 || p.BackgroundOpacity > 100 {
		return fmt.Errorf("背景不透明度必须是 0–100 的整数，收到 %d", p.BackgroundOpacity)
	}
	if p.BackgroundBlur < 0 || p.BackgroundBlur > 20 {
		return fmt.Errorf("背景模糊必须是 0–20 的整数，收到 %d", p.BackgroundBlur)
	}
	// 图片模式必须有已导入的图片；其它模式清空图片名（纹理与图片互斥）。
	if p.BackgroundMode == "image" {
		name := safeBackgroundBasename(p.BackgroundImage)
		if name == "" || name != strings.TrimSpace(p.BackgroundImage) {
			return errors.New("自定义图片模式需要先导入一张图片（文件名不合法或为空）")
		}
		if _, err := os.Stat(filepath.Join(backgroundImageDir(), name)); err != nil {
			return fmt.Errorf("背景图片 %q 不在背景目录里，请重新导入", name)
		}
		p.BackgroundImage = name
	} else {
		p.BackgroundImage = ""
	}
	p.Language = strings.TrimSpace(p.Language)
	switch p.Language {
	case "", "auto", "zh", "en":
	default:
		return fmt.Errorf("语言 %q 不合法（可选：auto / zh / en，留空跟随默认）", p.Language)
	}
	p.UpdateSource = strings.TrimSpace(p.UpdateSource)
	if !containsString(updateSources, p.UpdateSource) {
		return fmt.Errorf("更新源 %q 不合法（可选：none / github / custom）", p.UpdateSource)
	}
	p.UpdateManifestURL = strings.TrimSpace(p.UpdateManifestURL)
	p.GithubOwner = strings.TrimSpace(p.GithubOwner)
	p.GithubRepo = strings.TrimSpace(p.GithubRepo)
	switch p.UpdateSource {
	case "github":
		if !repoNameRE.MatchString(p.GithubOwner) || !repoNameRE.MatchString(p.GithubRepo) {
			return errors.New("GitHub 更新源需要填 owner 与 repo（只允许字母数字与 _ . -）")
		}
		p.UpdateManifestURL = ""
	case "custom":
		if err := validateUpdateURL(p.UpdateManifestURL); err != nil {
			return fmt.Errorf("自定义更新源 URL 不合法：%w", err)
		}
		p.GithubOwner, p.GithubRepo = "", ""
	default:
		p.UpdateManifestURL, p.GithubOwner, p.GithubRepo = "", "", ""
	}
	return nil
}

// SaveUIPrefs 校验并保存 UI 偏好（只覆盖偏好字段，serviceUrl 等原样保留）。
func (a *App) SaveUIPrefs(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("偏好内容为空")
	}
	var p uiPrefs
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("偏好 JSON 解析失败：%w", err)
	}
	if err := validateUIPrefs(&p); err != nil {
		return err
	}
	cfg, _ := readDesktopConfigFile() // 坏 JSON 也重写（与清除服务地址同一策略）
	cfg.Theme = p.Theme
	cfg.Accent = p.Accent
	cfg.BackgroundMode = p.BackgroundMode
	cfg.BackgroundTexture = p.BackgroundTexture
	cfg.BackgroundImage = p.BackgroundImage
	opacity, blur := p.BackgroundOpacity, p.BackgroundBlur
	cfg.BackgroundOpacity = &opacity
	cfg.BackgroundBlur = &blur
	cfg.Language = p.Language
	cfg.UpdateCheckEnabled = p.UpdateCheckEnabled
	cfg.UpdateSource = p.UpdateSource
	cfg.UpdateManifestURL = p.UpdateManifestURL
	cfg.GithubOwner = p.GithubOwner
	cfg.GithubRepo = p.GithubRepo
	return writeDesktopConfigFile(cfg)
}

// ---------- 背景图片：导入 / 清除 / 读取 ----------

// backgroundImageDir 返回背景图片目录 %LOCALAPPDATA%\arbiter\backgrounds。
func backgroundImageDir() string {
	return filepath.Join(desktopConfigDir(), "backgrounds")
}

// safeBackgroundBasename 只接受「纯文件名」（自家目录里的东西），挡掉路径穿越。
func safeBackgroundBasename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	base := filepath.Base(name)
	if base != name || strings.ContainsAny(name, `/\:`) || name == "." || name == ".." {
		return ""
	}
	if !backgroundExts[strings.ToLower(filepath.Ext(base))] {
		return ""
	}
	return base
}

// imageExtOf 返回小写扩展名（含点）。
func imageExtOf(path string) string {
	return strings.ToLower(filepath.Ext(path))
}

// sniffImageExt 按文件头判断图片类型，返回 (扩展名, 是否识别)。
//
// 只看扩展名不够：用户可能把 .txt 改成 .png 拖进来，拷进自家目录后前端会渲染成破图。
// 支持 png / jpeg / webp / bmp 四种需求内格式。
func sniffImageExt(head []byte) (string, bool) {
	if len(head) >= 8 && head[0] == 0x89 && head[1] == 'P' && head[2] == 'N' && head[3] == 'G' {
		return ".png", true
	}
	if len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF {
		return ".jpg", true
	}
	if len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP" {
		return ".webp", true
	}
	if len(head) >= 2 && head[0] == 'B' && head[1] == 'M' {
		return ".bmp", true
	}
	return "", false
}

// copyBackgroundImage 校验并拷贝一张图片到 %LOCALAPPDATA%\arbiter\backgrounds，
// 返回新文件名（bg-<时间戳>.<ext>）。校验失败返回中文错误。
//
// 拷贝而不是引用原路径：原文件被移动/删除后背景不能变破图；时间戳文件名也避免重名覆盖。
func copyBackgroundImage(srcPath string) (string, error) {
	ext := imageExtOf(srcPath)
	if !backgroundExts[ext] {
		return "", fmt.Errorf("只支持 png / jpg / jpeg / webp / bmp 图片，收到 %q", ext)
	}
	st, err := os.Stat(srcPath)
	if err != nil {
		return "", fmt.Errorf("读取图片失败：%w", err)
	}
	if st.IsDir() {
		return "", errors.New("选中的是一个文件夹，请选择图片文件")
	}
	if st.Size() <= 0 {
		return "", errors.New("图片文件是空的")
	}
	if st.Size() > maxBackgroundBytes {
		return "", fmt.Errorf("图片太大（%.1f MB），上限 20 MB", float64(st.Size())/(1<<20))
	}
	in, err := os.Open(srcPath) //nolint:gosec // 受控路径：srcPath 来自系统文件对话框的用户显式选择，非外部请求输入
	if err != nil {
		return "", fmt.Errorf("打开图片失败：%w", err)
	}
	defer in.Close()
	head := make([]byte, 12)
	n, _ := io.ReadFull(in, head)
	if _, ok := sniffImageExt(head[:n]); !ok {
		return "", errors.New("文件内容不像 png / jpg / webp / bmp 图片（扩展名与实际格式不符）")
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("读取图片失败：%w", err)
	}

	dir := backgroundImageDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("创建背景目录失败：%w", err)
	}
	// 扩展名归一：jpeg → jpg（给前端一个确定的可渲染后缀）。
	if ext == ".jpeg" {
		ext = ".jpg"
	}
	name, err := nextBackgroundName(dir, ext)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, ".bg-*.tmp")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败：%w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("拷贝图片失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("写入图片失败：%w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return "", fmt.Errorf("保存背景图片失败：%w", err)
	}
	return name, nil
}

// nextBackgroundName 生成 bg-<yyyyMMdd-HHmmss>[-n].<ext>，同秒重复时加序号（不覆盖旧图）。
func nextBackgroundName(dir, ext string) (string, error) {
	stamp := time.Now().Format("20060102-150405")
	for i := 0; i < 1000; i++ {
		name := "bg-" + stamp + ext
		if i > 0 {
			name = fmt.Sprintf("bg-%s-%d%s", stamp, i+1, ext)
		}
		if _, err := os.Stat(filepath.Join(dir, name)); os.IsNotExist(err) {
			return name, nil
		}
	}
	return "", errors.New("同一秒内背景图片过多，请稍后再试")
}

// ImportBackgroundImage 弹系统文件对话框选图，校验后拷贝进自家背景目录，返回新文件名。
//
// 取消选择 → ("", nil)（不是错误）；格式/大小不对 → 中文错误。
func (a *App) ImportBackgroundImage() (string, error) {
	if appCtx == nil {
		return "", errors.New("桌面窗口还没准备好，请稍后再试")
	}
	path, err := runtime.OpenFileDialog(appCtx, runtime.OpenDialogOptions{
		Title: "选择背景图片（png / jpg / jpeg / webp / bmp，≤ 20 MB）",
		Filters: []runtime.FileFilter{
			{DisplayName: "图片 (*.png;*.jpg;*.jpeg;*.webp;*.bmp)", Pattern: "*.png;*.jpg;*.jpeg;*.webp;*.bmp"},
		},
	})
	if err != nil {
		return "", fmt.Errorf("打开文件对话框失败：%w", err)
	}
	if strings.TrimSpace(path) == "" {
		return "", nil // 用户取消
	}
	return copyBackgroundImage(path)
}

// ClearBackgroundImage 删除当前自定义背景（只删自家背景目录里的文件）并清空偏好。
func (a *App) ClearBackgroundImage() error {
	cfg, _ := readDesktopConfigFile()
	name := safeBackgroundBasename(cfg.BackgroundImage)
	if name == "" {
		// 没有图片（或名字不合法）：只把字段清掉，不碰任何路径。
		if cfg.BackgroundImage != "" {
			cfg.BackgroundImage = ""
			return writeDesktopConfigFile(cfg)
		}
		return nil
	}
	path := filepath.Join(backgroundImageDir(), name)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除背景图片失败：%w", err)
	}
	cfg.BackgroundImage = ""
	return writeDesktopConfigFile(cfg)
}

// GetBackgroundImageDataURL 把当前自定义背景读成 data URL 给前端渲染。
//
// 为什么不用 file:// / 自定义资源路由：WebView2 里 file:// 受安全限制，而 data URL
// 在 headless 测试（file:// 加载 index.html）与真窗口里都走同一条路径，行为一致。
// 没有自定义背景时返回 ("", nil)。
func (a *App) GetBackgroundImageDataURL() (string, error) {
	cfg, _ := readDesktopConfigFile()
	name := safeBackgroundBasename(cfg.BackgroundImage)
	if name == "" {
		return "", nil
	}
	path := filepath.Join(backgroundImageDir(), name)
	st, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("读取背景图片失败：%w", err)
	}
	if st.Size() > maxBackgroundBytes {
		return "", errors.New("背景图片超过 20 MB，请重新导入")
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：backgroundImageDir() 固定目录 + safeBackgroundBasename 净化后的纯文件名（挡穿越），非请求输入
	if err != nil {
		return "", fmt.Errorf("读取背景图片失败：%w", err)
	}
	mime := "image/png"
	switch imageExtOf(name) {
	case ".jpg":
		mime = "image/jpeg"
	case ".webp":
		mime = "image/webp"
	case ".bmp":
		mime = "image/bmp"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// ---------- 更新检查（双源，只提示不安装） ----------

// updateResult 是 CheckUpdate 的响应体。error 字段给前端展示可读原因（不是 Go error，
// 这样前端 await 不会进 catch，界面照常渲染「检查失败」而不是崩掉）。
type updateResult struct {
	Configured     bool   `json:"configured"`
	HasUpdate      bool   `json:"hasUpdate"`
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion,omitempty"`
	URL            string `json:"url,omitempty"`
	Notes          string `json:"notes,omitempty"`
	Error          string `json:"error,omitempty"`
}

// CheckUpdate 按本机偏好请求更新源并比较版本；未配置 → {configured:false} 且不算错误。
//
// 版本比较规则（与前端 theme.test.js 的镜像函数一致）：
//  1. 去掉前导 v/V、去空白；截掉 '-' 起的预发布后缀与 '+' 起的构建元数据；
//  2. 按点分成若干段数字（1–4 段，缺的补 0），从左到右比较；
//  3. 数字部分相同 = 不更新（所以 latest 是 1.2.3-dev、current 是 1.2.3 时不算更新）；
//  4. 解析不出数字 → 视为不可比较：返回 error 提示，不提示更新（绝不误报）。
func (a *App) CheckUpdate() (string, error) {
	p := loadUIPrefs()
	res := updateResult{Configured: false, CurrentVersion: core.Version}
	owner, repo, manifest := p.GithubOwner, p.GithubRepo, p.UpdateManifestURL
	source := p.UpdateSource
	if source == "none" {
		b, _ := json.Marshal(res)
		return string(b), nil
	}
	res.Configured = true

	var (
		latest, link, notes string
		err                 error
	)
	switch source {
	case "github":
		latest, link, notes, err = fetchGithubLatest(owner, repo)
	case "custom":
		latest, link, notes, err = fetchCustomManifest(manifest)
	default:
		err = fmt.Errorf("未知更新源 %q", source)
	}
	if err != nil {
		res.Error = err.Error()
		b, _ := json.Marshal(res)
		return string(b), nil
	}
	res.LatestVersion = latest
	res.URL = link
	res.Notes = notes
	if newest, ok := compareVersions(core.Version, latest); !ok {
		res.Error = fmt.Sprintf("版本号无法比较（当前 %q / 最新 %q），已跳过更新提示", core.Version, latest)
	} else if newest < 0 {
		res.HasUpdate = true
	}
	b, err := json.Marshal(res)
	return string(b), err
}

// fetchGithubLatest 请求 GitHub releases/latest（带 User-Agent，8 秒超时）。
func fetchGithubLatest(owner, repo string) (version, link, notes string, err error) {
	if !repoNameRE.MatchString(owner) || !repoNameRE.MatchString(repo) {
		return "", "", "", errors.New("GitHub owner/repo 不合法：只允许字母数字与 _ . -")
	}
	api := strings.TrimRight(githubAPIBase, "/") + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/releases/latest"
	req, err := http.NewRequest(http.MethodGet, api, nil)
	if err != nil {
		return "", "", "", fmt.Errorf("构造 GitHub 请求失败：%w", err)
	}
	req.Header.Set("User-Agent", "task-arbiter-desktop/"+core.Version)
	req.Header.Set("Accept", "application/vnd.github+json")
	body, err := doUpdateRequest(req)
	if err != nil {
		return "", "", "", err
	}
	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		return "", "", "", fmt.Errorf("GitHub 返回的内容不是合法 JSON：%w", err)
	}
	tag := strings.TrimSpace(rel.TagName)
	if tag == "" {
		return "", "", "", errors.New("GitHub 最新 Release 缺少 tag_name（可能还没有发布 Release）")
	}
	link = strings.TrimSpace(rel.HTMLURL)
	if link != "" {
		if err := validateUpdateURL(link); err != nil {
			link = "" // 链接不合法就不给按钮，别让用户点到怪地址
		}
	}
	return normalizeVersionTag(tag), link, strings.TrimSpace(rel.Body), nil
}

// fetchCustomManifest 请求自定义 manifest URL，期望 JSON {version,url,notes}。
func fetchCustomManifest(manifestURL string) (version, link, notes string, err error) {
	if err := validateUpdateURL(manifestURL); err != nil {
		return "", "", "", fmt.Errorf("自定义更新源 URL 不合法：%w", err)
	}
	req, err := http.NewRequest(http.MethodGet, manifestURL, nil)
	if err != nil {
		return "", "", "", fmt.Errorf("构造更新请求失败：%w", err)
	}
	req.Header.Set("User-Agent", "task-arbiter-desktop/"+core.Version)
	body, err := doUpdateRequest(req)
	if err != nil {
		return "", "", "", err
	}
	var m struct {
		Version string `json:"version"`
		URL     string `json:"url"`
		Notes   string `json:"notes"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return "", "", "", fmt.Errorf("更新 manifest 不是合法 JSON：%w", err)
	}
	ver := strings.TrimSpace(m.Version)
	if ver == "" {
		return "", "", "", errors.New("更新 manifest 缺少 version 字段")
	}
	link = strings.TrimSpace(m.URL)
	if link != "" {
		if err := validateUpdateURL(link); err != nil {
			return "", "", "", fmt.Errorf("更新 manifest 的 url 不合法：%w", err)
		}
	}
	return normalizeVersionTag(ver), link, strings.TrimSpace(m.Notes), nil
}

// doUpdateRequest 发请求并做可读错误映射（网络失败 / HTTP 状态码）。
func doUpdateRequest(req *http.Request) ([]byte, error) {
	resp, err := updateHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("联网检查更新失败（%s）：请检查网络或代理设置", err.Error())
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxUpdateResponseBytes+1))
	if readErr != nil {
		return nil, fmt.Errorf("读取更新响应失败：%w", readErr)
	}
	if len(body) > maxUpdateResponseBytes {
		return nil, errors.New("更新响应超过 1 MB，已拒绝解析")
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("更新地址返回 404：GitHub 仓库或 Release 不存在，请检查 owner/repo 与是否已发布 Release")
	case resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0":
		return nil, errors.New("GitHub API 触发限流（403），请稍后再试")
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, fmt.Errorf("更新地址返回 HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func validateUpdateURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("URL 不能为空")
	}
	if len(raw) > 2048 {
		return errors.New("URL 太长（上限 2048 字符）")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("格式不正确：%w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("只支持 http:// 或 https://，收到 %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("缺少主机名")
	}
	return nil
}

// ---------- 版本比较（纯函数，ui_prefs_test.go 与前端镜像函数共用同一套规则） ----------

// normalizeVersionTag 去掉空白与前导 v/V（GitHub tag 常见 v1.2.3）。
func normalizeVersionTag(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	return s
}

// parseVersionParts 解析版本号：截断 '-' 后预发布与 '+' 后构建元数据，按点拆 1–4 段非负整数。
// 返回 (段, 是否合法)；合法但段数不足时由调用方补 0。
func parseVersionParts(s string) ([]int, bool) {
	s = normalizeVersionTag(s)
	if s == "" {
		return nil, false
	}
	if i := strings.IndexAny(s, "+"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexAny(s, "-"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return nil, false
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return nil, false
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return nil, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// compareVersions 比较两个版本：a<b → -1，a==b → 0，a>b → 1；任一非法 → (0,false)。
func compareVersions(a, b string) (int, bool) {
	pa, okA := parseVersionParts(a)
	pb, okB := parseVersionParts(b)
	if !okA || !okB {
		return 0, false
	}
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x < y {
			return -1, true
		}
		if x > y {
			return 1, true
		}
	}
	return 0, true
}

// isNewerVersion 报告 latest 是否比 current 新；任一版本非法 → false（宁可不提示也不误报）。
func isNewerVersion(current, latest string) bool {
	cmp, ok := compareVersions(current, latest)
	return ok && cmp < 0
}

// ---------- 小工具 ----------

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
