//go:build windows

// 本机服务地址发现：桌面端不再写死 8787。
//
// 发现顺序（前面的优先，命中即返回）：
//  0. ARBITER_REMOTE_BASE —— 既有覆盖，优先级最高，兼容已有单测/演练脚本
//  1. ARBITER_URL        —— 完整 URL，如 http://127.0.0.1:8790
//  2. ARBITER_ADDR       —— host:port，如 127.0.0.1:8790（自动补 http://）
//  3. data\addr.txt      —— exe 同目录优先，其次当前工作目录；兼容 host:port 与完整 URL
//  4. 候选端口探测        —— 127.0.0.1 的 8787/8788/8790..8799，第一个 /api/health ok==true 的用
//  5. 全失败             —— 返回空串，调用方走本地库模式（现有回退行为不退化）
//
// 返回的 source 用于 App.GetRuntimeInfo 给前端展示：
// "env" | "addr.txt" | "probe" | ""（本地模式）。
package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 发现来源标记（与 GetRuntimeInfo.addrSource 的取值一致）。
const (
	addrSourceEnv     = "env"
	addrSourceAddrTxt = "addr.txt"
	addrSourceProbe   = "probe"
)

// discoverProbeTimeout 是候选端口单次探测超时：启动路径上不能因为服务没起卡太久。
const discoverProbeTimeout = 500 * time.Millisecond

// discoverCandidatePorts 是候选端口，按顺序探测：8787 生产、8788 备用、8790..8799 动态段。
//
// 写成 var 而不是硬编码循环，是为了让测试能换成 httptest 的随机端口，
// 验证「多个候选里选中可达那个」。
var discoverCandidatePorts = []int{
	8787, 8788,
	8790, 8791, 8792, 8793, 8794, 8795, 8796, 8797, 8798, 8799,
}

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
// 兼容 addr.txt 的两种写法：127.0.0.1:8787 与 http://127.0.0.1:8787。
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
		raw, err := os.ReadFile(filepath.Join(dir, "data", "addr.txt"))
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

// discoverServiceBase 找到本机服务的基址，并带回来源标记。
//
// 找不到（或没有任何候选可达）时返回 ("", "")，调用方据此走本地库模式。
// 注意：env / addr.txt 这两种**显式配置**只做解析、不在这里探活——调用方仍会用
// probeRemote 验证一次，不可达就回退本地库，避免把配置错误静默吞掉。
func discoverServiceBase() (base string, source string) {
	// 0) 既有覆盖：ARBITER_REMOTE_BASE（演练/冒烟测试用），优先级最高。
	if v := strings.TrimSpace(os.Getenv("ARBITER_REMOTE_BASE")); v != "" {
		return normalizeBase(v), addrSourceEnv
	}
	// 1) ARBITER_URL：完整 URL。
	if v := strings.TrimSpace(os.Getenv("ARBITER_URL")); v != "" {
		return normalizeBase(v), addrSourceEnv
	}
	// 2) ARBITER_ADDR：host:port，自动补 http://。
	if v := strings.TrimSpace(os.Getenv("ARBITER_ADDR")); v != "" {
		return normalizeBase(v), addrSourceEnv
	}
	// 3) data\addr.txt：exe 同目录优先，其次 CWD。
	if v := readAddrFile(); v != "" {
		return v, addrSourceAddrTxt
	}
	// 4) 候选端口探测：第一个 /api/health ok==true 的用。
	for _, port := range discoverCandidatePorts {
		b := discoverPortURL(port)
		if probeHealth(b, discoverProbeTimeout) {
			return normalizeBase(b), addrSourceProbe
		}
	}
	// 5) 全失败：空串 = 本地库模式。
	return "", ""
}
