//go:build windows

// 本机服务地址发现：桌面端不写死端口。
//
// 发现顺序（前面的优先，命中即返回）：
//  0. ARBITER_REMOTE_BASE          —— 演练/冒烟覆盖，优先级最高，兼容既有单测与脚本
//  1. ARBITER_URL / ARBITER_ADDR   —— 环境变量显式指定（URL 优先于 host:port）
//  2. desktop.json 的 serviceUrl   —— 用户在「设置 → 服务地址」里手动指定
//  3. data\addr.txt                —— exe 同目录优先，其次当前工作目录
//  4. service-addr.json            —— 服务自己公布的地址，两处都试、必须 GET /api/health 通过：
//     a. %LOCALAPPDATA%\arbiter\     （非服务进程/旧版本写的）
//     b. %PROGRAMDATA%\arbiter\      （服务以 LocalSystem 跑时唯一可读的位置）
//  5. 并行探测 127.0.0.1:8780..8850 —— 兜底；每批 40 并发、单次超时 150ms、端口升序取第一个
//  6. 全失败                        —— 返回空串，调用方走本地库模式（现有回退行为不退化）
//
// 返回的 source 用于 App.GetRuntimeInfo 给前端展示：
// "env" | "config" | "addr.txt" | "published" | "probe" | ""（本地模式）。
//
// 为什么 published 要复核 health、而 env / addr.txt / config 不复核：
//   - published 是服务进程写的，进程被强杀后文件会残留（陈旧地址），不验活就可能连到
//     一个已经没人监听的端口；
//   - 后三者是用户显式配置，main 本来就会 probeRemote 一次，失败就回退本地库并记日志
//     —— 在这里静默跳过等于把「配置写错了」藏起来，比失败更难排查。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

// 发现来源标记（与 App.GetRuntimeInfo.addrSource 的取值一致）。
const (
	addrSourceEnv       = "env"
	addrSourceConfig    = "config"
	addrSourceAddrTxt   = "addr.txt"
	addrSourcePublished = "published"
	addrSourceProbe     = "probe"
)

const (
	// discoverProbeTimeout 是并行探测里单次 GET /api/health 的超时。压得很短是故意的：
	// 本机回环上的健康检查正常是毫秒级，150ms 只会在端口「有人监听但不回话」时用满。
	discoverProbeTimeout = 150 * time.Millisecond
	// discoverPublishedTimeout 是复核「服务公布地址」的超时。只有一个地址，给宽一点。
	discoverPublishedTimeout = 500 * time.Millisecond
	// discoverProbeBatch 是每批并发数：71 个候选分 2 批。
	// 最坏耗时约 2×150ms=300ms（远低于 1.5s 的整体预算），所以不需要额外总超时。
	discoverProbeBatch = 40
	// 探测范围：8780..8850。前段覆盖生产/历史端口，尾段覆盖加宽后的动态段（8790..8850）。
	discoverProbeFromPort = 8780
	discoverProbeToPort   = 8850
)

// desktopConfigFileName 是「手动指定服务地址」的配置文件名（与 service-addr.json 同目录）。
const desktopConfigFileName = "desktop.json"

// probePorts 生成 [from, to] 的闭区间端口列表（升序）。
func probePorts(from, to int) []int {
	out := make([]int, 0, to-from+1)
	for p := from; p <= to; p++ {
		out = append(out, p)
	}
	return out
}

// discoverCandidatePorts 是并行探测的候选端口（升序）。
//
// 写成 var 而不是直接循环，是为了让测试能换成 httptest 的随机端口，
// 验证「多个候选里选中可达那个」以及「并行探测」。
var discoverCandidatePorts = probePorts(discoverProbeFromPort, discoverProbeToPort)

// discoverPortURL 把候选端口拼成基址；测试里替换成 httptest.Server 的地址。
var discoverPortURL = func(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

// discoverAddrDirs 返回要找 data\addr.txt 的目录列表：exe 同目录优先，其次当前工作目录。
//
// 写成 var 是为了让测试注入临时目录，不依赖测试进程实际从哪启动。
var discoverAddrDirs = func() []string {
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs, cwd)
	}
	return dirs
}

// normalizeBase 把地址规整成「带 scheme、不带末尾斜杠」的基址。
//
// 兼容 addr.txt / 服务公布文件 / 用户手输的两种写法：127.0.0.1:8787 与 http://127.0.0.1:8787。
func normalizeBase(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}

// readAddrFile 依次在 discoverAddrDirs() 的 data\addr.txt 里找服务地址。
//
// 文件内容取第一个非空行（容忍末尾换行/空白），两种写法都兼容。
// 文件不存在或全是空白就当没配，继续看下一个目录。
func readAddrFile() string {
	for _, dir := range discoverAddrDirs() {
		raw, err := os.ReadFile(filepath.Join(dir, "data", "addr.txt")) //nolint:gosec // 受控路径：discoverAddrDirs() 固定候选（exe 同目录/cwd + 常量 data/addr.txt），非请求输入
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if v := normalizeBase(line); v != "" {
				return v
			}
		}
	}
	return ""
}

// desktopConfig 是 desktop.json 的内容。
//
// 字段分两类，共用同一个文件（T18 起）：
//   - serviceUrl：手动指定服务地址（原有功能，见 discoverServiceBase）；
//   - 其余字段：本机 UI 偏好（主题 / 背景 / 更新检查），读写逻辑在 ui_prefs.go。
//
// 两类字段用 omitempty 共写一个文件：只配了服务地址的旧文件照样能读（缺的字段补默认），
// 「清除服务地址」也不会顺手把主题偏好删掉（见 SaveDesktopServiceURL）。
// 背景不透明度 / 模糊用指针：0 是合法值，指针才能区分「没写过」和「写成 0」。
type desktopConfig struct {
	ServiceURL string `json:"serviceUrl,omitempty"`

	Theme              string `json:"theme,omitempty"`
	Accent             string `json:"accent,omitempty"`
	BackgroundMode     string `json:"backgroundMode,omitempty"`
	BackgroundTexture  string `json:"backgroundTexture,omitempty"`
	BackgroundImage    string `json:"backgroundImage,omitempty"`
	BackgroundOpacity  *int   `json:"backgroundOpacity,omitempty"`
	BackgroundBlur     *int   `json:"backgroundBlur,omitempty"`
	Language           string `json:"language,omitempty"`
	UpdateCheckEnabled bool   `json:"updateCheckEnabled,omitempty"`
	UpdateSource       string `json:"updateSource,omitempty"`
	UpdateManifestURL  string `json:"updateManifestURL,omitempty"`
	GithubOwner        string `json:"githubOwner,omitempty"`
	GithubRepo         string `json:"githubRepo,omitempty"`
}

// isEmpty 报「这份配置没有任何要写的值」：用来决定清除后是否可以直接删文件。
func (c desktopConfig) isEmpty() bool {
	return c.ServiceURL == "" && c.Theme == "" && c.Accent == "" &&
		c.BackgroundMode == "" && c.BackgroundTexture == "" && c.BackgroundImage == "" &&
		c.BackgroundOpacity == nil && c.BackgroundBlur == nil && c.Language == "" &&
		!c.UpdateCheckEnabled && c.UpdateSource == "" && c.UpdateManifestURL == "" &&
		c.GithubOwner == "" && c.GithubRepo == ""
}

// readDesktopConfigFile 读 desktop.json；文件不存在 → 零值 + nil（没配过不是错误）。
func readDesktopConfigFile() (desktopConfig, error) {
	var cfg desktopConfig
	raw, err := os.ReadFile(desktopConfigPath())
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("解析 %s 失败：%w", desktopConfigPath(), err)
	}
	return cfg, nil
}

// writeDesktopConfigFile 原子写 desktop.json；整份配置都为空时删掉文件（= 没有任何本机偏好）。
func writeDesktopConfigFile(cfg desktopConfig) error {
	path := desktopConfigPath()
	if cfg.isEmpty() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return apibase.WriteFileAtomic(path, append(data, '\n'))
}

// desktopConfigDir 返回 desktop.json 所在目录：%LOCALAPPDATA%\arbiter。
//
// 与 service-addr.json 同目录（见 apibase.AppDataDir）；LOCALAPPDATA 缺失时复用
// userDataDir() 的兜底逻辑（<用户目录>\AppData\Local\arbiter\data 的上一级）。
func desktopConfigDir() string {
	if dir := apibase.AppDataDir(); dir != "" {
		return dir
	}
	return filepath.Dir(userDataDir())
}

// desktopConfigPath 返回 desktop.json 的完整路径。
func desktopConfigPath() string {
	return filepath.Join(desktopConfigDir(), desktopConfigFileName)
}

// LoadDesktopConfig 读取用户手动指定的服务地址（desktop.json 的 serviceUrl）。
//
// 文件不存在 → ("", nil)（没配过覆盖，继续自动发现）；JSON 解析失败 → 错误，
// 调用方忽略它继续后面的发现级（坏配置不能把整个启动挡住）。
// 返回值已规整成「带 scheme、不带末尾斜杠」的基址。
func LoadDesktopConfig() (serviceURL string, err error) {
	cfg, err := readDesktopConfigFile()
	if err != nil {
		return "", err
	}
	return normalizeBase(cfg.ServiceURL), nil
}

// SaveDesktopServiceURL 写入「手动指定服务地址」；base 为空 = 清除覆盖。
//
// 只改 serviceUrl 一个字段：同文件里的 UI 偏好（主题 / 背景 / 更新检查）原样保留，
// 用户点「清除覆盖」不会顺手丢主题设置。整份配置都为空时才删掉 desktop.json。
// 原子写（临时文件 + rename），写坏一半的配置不会让下次启动读失败。
func SaveDesktopServiceURL(base string) error {
	cfg, _ := readDesktopConfigFile() // 坏 JSON 也当成空白重写（与本函数原有行为一致）
	cfg.ServiceURL = normalizeBase(base)
	return writeDesktopConfigFile(cfg)
}

// validateServiceURL 校验并规整设置卡里手动输入的服务地址。
//
// 接受 http(s)://host:port（也容忍只写 host:port，会自动补 http://——用户从日志/文档
// 里复制地址时通常不带 scheme）。拒绝：其它协议、缺端口、端口越界、带路径/参数。
func validateServiceURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("服务地址不能为空（想恢复自动发现请点「清除覆盖」）")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("地址格式不正确：%w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("只支持 http:// 或 https:// 开头的地址，收到 %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return "", errors.New("缺少主机名，例如 http://127.0.0.1:9000")
	}
	port := u.Port()
	if port == "" {
		return "", errors.New("必须带端口，例如 http://127.0.0.1:9000")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("端口必须是 1–65535 的数字，收到 %q", port)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("只填 http(s)://主机:端口，不要带路径、参数或 #锚点")
	}
	return scheme + "://" + u.Host, nil
}

// readPublishedBaseAt 读指定位置的「服务公布地址」，返回规整后的基址；读不到返回空串。
//
// 兼容只有 addr 字段的旧/手写文件：base 缺失时用 addr 拼。
func readPublishedBaseAt(path string) string {
	rec, err := apibase.LoadServiceAddrFrom(path)
	if err != nil {
		return ""
	}
	if base := normalizeBase(rec.Base); base != "" {
		return base
	}
	return normalizeBase(rec.Addr)
}

// probeFirstReachable 并行探测候选端口：每批 discoverProbeBatch 个并发，
// 批内按候选顺序（端口升序）取第一个 /api/health ok==true 的，返回它的基址。
//
// 并发而不是逐个探：71 个端口逐个 150ms 最坏要 10 秒，启动路径等不起；
// 并行后最坏约 2×150ms=300ms。批次之间仍是顺序的，保证「按端口号升序」可预测。
func probeFirstReachable(ports []int) (string, bool) {
	for start := 0; start < len(ports); start += discoverProbeBatch {
		end := start + discoverProbeBatch
		if end > len(ports) {
			end = len(ports)
		}
		batch := ports[start:end]
		// URL 只拼一次：测试钩子会记录调用，重复拼会让人误以为探测了两次。
		urls := make([]string, len(batch))
		for i, port := range batch {
			urls[i] = discoverPortURL(port)
		}
		hits := make([]bool, len(batch))
		var wg sync.WaitGroup
		for i := range batch {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				// T76：探测协程 panic 不能带走桌面壳进程（探活失败等价于这批端口不可达）。
				defer safego.Recover("discover-probe")
				hits[i] = probeHealth(urls[i], discoverProbeTimeout)
			}(i)
		}
		wg.Wait()
		for i, ok := range hits {
			if ok {
				return normalizeBase(urls[i]), true
			}
		}
	}
	return "", false
}

// discoverServiceBase 找到本机服务的基址，并带回来源标记。
//
// 找不到（或没有任何候选可达）时返回 ("", "")，调用方据此走本地库模式。
func discoverServiceBase() (base string, source string) {
	// 0) 既有覆盖：ARBITER_REMOTE_BASE（演练/冒烟测试用），优先级最高。
	if v := strings.TrimSpace(os.Getenv("ARBITER_REMOTE_BASE")); v != "" {
		return normalizeBase(v), addrSourceEnv
	}
	// 1) ARBITER_URL：完整 URL；ARBITER_ADDR：host:port，自动补 http://。
	if v := strings.TrimSpace(os.Getenv("ARBITER_URL")); v != "" {
		return normalizeBase(v), addrSourceEnv
	}
	if v := strings.TrimSpace(os.Getenv("ARBITER_ADDR")); v != "" {
		return normalizeBase(v), addrSourceEnv
	}
	// 2) 用户手动指定（设置卡保存到 desktop.json）：坏配置忽略，继续后面的级。
	if v, err := LoadDesktopConfig(); err == nil && v != "" {
		return v, addrSourceConfig
	}
	// 3) data\addr.txt：exe 同目录优先，其次 CWD。
	if v := readAddrFile(); v != "" {
		return v, addrSourceAddrTxt
	}
	// 4) 服务公布的地址：两处都试，且必须复核 /api/health，防止进程被强杀后留下陈旧文件。
	//    - %LOCALAPPDATA%：普通用户跑的 serve / 旧版本写的；
	//    - %PROGRAMDATA%：服务以 LocalSystem 跑时唯一能被交互用户读到的位置（主路径）。
	//    先 LOCALAPPDATA 再 ProgramData，与"公布优先 ProgramData"不冲突：两边都在时
	//    都会过 health 复核，谁活着用谁。
	for _, path := range []string{
		apibase.AppDataServiceAddrPath(),
		apibase.ProgramDataServiceAddrPath(),
	} {
		if v := readPublishedBaseAt(path); v != "" && probeHealth(v, discoverPublishedTimeout) {
			return v, addrSourcePublished
		}
	}
	// 5) 并行探测兜底：端口升序取第一个可达。
	if v, ok := probeFirstReachable(discoverCandidatePorts); ok {
		return v, addrSourceProbe
	}
	// 6) 全失败：空串 = 本地库模式。
	return "", ""
}
