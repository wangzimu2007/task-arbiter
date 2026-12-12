package main

// 本机任务服务发现：MCP server 启动时不写死端口。
//
// 顺序（前面的优先，命中即返回）：
//  0. -url 参数 / ARBITER_URL 环境变量 —— 显式指定，优先级最高（不做健康复核：
//     用户显式配置写错了要立刻暴露出来，而不是静默跳到别的来源）；
//  1. %PROGRAMDATA%\arbiter\service-addr.json —— 服务以 LocalSystem 运行时唯一
//     可被交互用户读到的公布位置（主路径）；
//  2. %LOCALAPPDATA%\arbiter\service-addr.json —— 普通用户跑的 serve / 旧版本写的；
//  3. data\addr.txt —— exe 同目录优先，其次当前工作目录（手工配置的兜底）。
//
// 与 cmd/desktop/discover.go 的差异（这里是精简版，只保留 MCP 需要的部分）：
//   - 不做 8780..8850 并行端口探测：MCP 拿不到服务时应该如实报错让用户启动服务，
//     而不是随手连上本机某个碰巧开着的端口；
//   - 公布文件必须过 GET /api/health 复核（服务被强杀后文件会残留陈旧地址）；
//   - data\addr.txt 是用户显式配置，不复核（与桌面端一致）。
//
// 路径约定与 internal/apibase/publish.go 的 ServiceAddrPaths / ProgramDataLANTokenPath
// 保持一致；这里不 import apibase 是为了让 MCP 二进制只依赖标准库（apibase 会连带
// store → sqlite 驱动，一个 stdio 小工具不该背那个体积）。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// serviceAddrFileName 是服务公布地址的文件名（与 apibase.ServiceAddrFileName 一致）。
	serviceAddrFileName = "service-addr.json"
	// lanTokenFileName 是局域网令牌副本文件名（与 apibase 的 lanTokenFileName 一致）。
	lanTokenFileName = "lan-token.txt" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据

	// healthProbeTimeout 是复核公布地址时单次 GET /api/health 的超时。
	// 本机回环健康检查正常是毫秒级，800ms 只会在「端口有人监听但不回话」时用满。
	healthProbeTimeout = 800 * time.Millisecond
)

// programDataDir 返回 %PROGRAMDATA%\arbiter；PROGRAMDATA 为空时返回空串。
func programDataDir() string {
	base := strings.TrimSpace(os.Getenv("PROGRAMDATA"))
	if base == "" {
		return ""
	}
	return filepath.Join(base, "arbiter")
}

// appDataDir 返回 %LOCALAPPDATA%\arbiter；LOCALAPPDATA 为空时返回空串。
func appDataDir() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		return ""
	}
	return filepath.Join(base, "arbiter")
}

// programDataLANTokenPath 返回 %PROGRAMDATA%\arbiter\lan-token.txt（严格模式令牌副本）。
func programDataLANTokenPath() string {
	dir := programDataDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, lanTokenFileName)
}

// publishedAddrPaths 返回公布文件的候选路径（ProgramData 优先，其次 LOCALAPPDATA）。
//
// 写成变量只为单测注入（测试里用 t.Setenv 改 PROGRAMDATA/LOCALAPPDATA 也够用，
// 但变量更直接，且能避免测试进程读到自己机器上的真实公布文件）。
var publishedAddrPaths = func() []string {
	out := make([]string, 0, 2)
	if p := programDataDir(); p != "" {
		out = append(out, filepath.Join(p, serviceAddrFileName))
	}
	if p := appDataDir(); p != "" {
		out = append(out, filepath.Join(p, serviceAddrFileName))
	}
	return out
}

// addrFileDirs 返回要找 data\addr.txt 的目录：exe 同目录优先，其次当前工作目录。
// 写成变量便于单测注入临时目录（不依赖测试进程实际从哪里启动）。
var addrFileDirs = func() []string {
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs, cwd)
	}
	return dirs
}

// healthProbe 复核一个基址是否真的活着（GET /api/health 返回 ok=true）。
// 写成变量便于单测替换成 httptest 的假服务。
var healthProbe = func(base string) bool {
	req, err := http.NewRequest(http.MethodGet, base+"/api/health", nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: healthProbeTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		OK *bool `json:"ok"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false
	}
	return body.OK != nil && *body.OK
}

// normalizeBase 把地址规整成「带 scheme、不带末尾斜杠」的基址。
//
// 兼容两种写法：127.0.0.1:8787 与 http://127.0.0.1:8787
// （addr.txt / 公布文件 / 用户手输都可能不带 scheme）。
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

// serviceAddrRecord 是 service-addr.json 里我们关心的字段（其余字段忽略）。
type serviceAddrRecord struct {
	Base string `json:"base"`
	Addr string `json:"addr"`
}

// readPublishedBase 读指定位置的公布文件，返回规整后的基址；读不到返回空串。
// 兼容只有 addr 字段的旧/手写文件：base 缺失时用 addr 拼。
func readPublishedBase(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：publishedAddrPaths() 固定候选（PROGRAMDATA/LOCALAPPDATA + 常量 service-addr.json），非请求输入
	if err != nil {
		return ""
	}
	var rec serviceAddrRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return ""
	}
	if base := normalizeBase(rec.Base); base != "" {
		return base
	}
	return normalizeBase(rec.Addr)
}

// readAddrFile 依次在 addrFileDirs() 的 data\addr.txt 里找服务地址。
// 文件内容取第一个非空行（容忍末尾换行/空白）；都不存在当没配。
func readAddrFile() string {
	for _, dir := range addrFileDirs() {
		raw, err := os.ReadFile(filepath.Join(dir, "data", "addr.txt")) //nolint:gosec // 受控路径：addrFileDirs() 固定候选（exe 同目录/cwd + 常量 data/addr.txt），非请求输入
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

// envBase 返回显式指定的基址：-url 参数优先，其次 ARBITER_URL 环境变量。
//
// 注意不使用 ARBITER_REMOTE_BASE（桌面端演练用的覆盖变量）：MCP 是独立进程，
// 用户会在 DSH 配置里显式给 -url 或 ARBITER_URL，不该被无关的演练变量劫持。
func envBase(flagURL string) string {
	if v := normalizeBase(flagURL); v != "" {
		return v
	}
	return normalizeBase(os.Getenv("ARBITER_URL"))
}

// discoverBase 按顺序找本机服务，返回基址与来源标记（"url"/"programdata"/
// "localappdata"/"addr.txt"/""）。找不到返回 ("", "")。
func discoverBase(flagURL string) (base, source string) {
	// 0) 显式指定：不复核（写错了要暴露）。
	if v := envBase(flagURL); v != "" {
		return v, "url"
	}
	// 1) 公布文件：必须过 /api/health 复核，防止进程被强杀后残留的陈旧地址。
	paths := publishedAddrPaths()
	labels := []string{"programdata", "localappdata"}
	for i, path := range paths {
		v := readPublishedBase(path)
		if v == "" {
			continue
		}
		if healthProbe(v) {
			label := "published"
			if i < len(labels) {
				label = labels[i]
			}
			return v, label
		}
	}
	// 2) data\addr.txt：用户显式配置，不复核。
	if v := readAddrFile(); v != "" {
		return v, "addr.txt"
	}
	return "", ""
}
