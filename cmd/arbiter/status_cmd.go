package main

// `arbiter status` —— 本机排障用的一屏健康检查（T71）。
//
// 用法：
//
//	arbiter status                       # 人类可读
//	arbiter status -json                 # 机器可读（排障脚本/监控/CI 用）
//	arbiter status -addr 127.0.0.1:8790  # 指定端口（默认读 data/addr.txt，再退回 8787）
//	arbiter status -db <库路径>           # 指定要探测的库（默认 data/arbiter.db）
//
// 报告内容：
//  1. 本地构建信息：version / commit / buildTime（ldflags 注入，未注入显示 unknown）；
//  2. 服务端：GET /api/health 与 /api/metrics（版本、uptime、DB 可读、关键计数器）；
//  3. 本地库：只读探测「能不能读」+ 单写者锁是否被别的进程持有。
//
// 退出码：
//
//	0 = 服务可达且 /api/health 报 ok
//	1 = 服务不可达 / health 不正常（报告仍会输出，便于看是哪一步失败）
//	2 = 参数错误（flag 包自身退出，与既存命令一致）
//
// 只读：不写库、不改服务状态。锁探测在「没有别人持锁」时会短暂取得再立刻释放；
// 库文件不存在时跳过锁探测，不会凭空创建锁文件或目录。

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// statusHTTPTimeout 是读 /api/health 与 /api/metrics 的单次超时。
//
// 排障工具不能像服务探活那样等很久：本机/局域网慢到 3 秒还没回，本身就说明有问题。
const statusHTTPTimeout = 3 * time.Second

// statusOptions 是 runStatus 的输入（抽出来便于单测注入 httptest 服务）。
type statusOptions struct {
	// BaseURL 是服务根地址（如 http://127.0.0.1:8787），不带结尾斜杠。
	BaseURL string
	// DBPath 是本地 SQLite 路径（用于可读性与单写者锁探测）。
	DBPath string
	// Timeout 是 HTTP 超时；0 用 statusHTTPTimeout。
	Timeout time.Duration
}

// statusDB 是报告里的「本地库」段。
type statusDB struct {
	Path      string `json:"path"`
	Exists    bool   `json:"exists"`
	Readable  bool   `json:"readable"`
	SizeBytes int64  `json:"sizeBytes"`
	Error     string `json:"error,omitempty"`
}

// statusWriterLock 是报告里的「单写者锁」段。
type statusWriterLock struct {
	Path          string `json:"path"`
	Held          bool   `json:"held"`
	HolderPID     int    `json:"holderPid,omitempty"`
	HolderVersion string `json:"holderVersion,omitempty"`
	Error         string `json:"error,omitempty"`
}

// statusReport 是 `arbiter status -json` 的完整响应。
type statusReport struct {
	OK         bool             `json:"ok"`
	At         string           `json:"at"`
	Endpoint   string           `json:"endpoint"`
	Reachable  bool             `json:"reachable"`
	Build      buildinfo.Info   `json:"build"`
	DB         statusDB         `json:"db"`
	WriterLock statusWriterLock `json:"writerLock"`
	Health     map[string]any   `json:"health,omitempty"`
	Metrics    map[string]any   `json:"metrics,omitempty"`
	Error      string           `json:"error,omitempty"`
}

// statusCmd 是 `arbiter status` 的入口。
func statusCmd(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "以 JSON 输出（排障脚本/监控用）")
	addr := fs.String("addr", "", "服务地址（host:port 或 http://...）；空=读 data/addr.txt，再退回 127.0.0.1:8787")
	dbPath := fs.String("db", defaultDB(), "SQLite 路径（探测可读性与单写者锁）")
	timeout := fs.Duration("timeout", statusHTTPTimeout, "HTTP 超时")
	_ = fs.Parse(args)

	opts := statusOptions{
		BaseURL: resolveStatusBaseURL(*addr),
		DBPath:  *dbPath,
		Timeout: *timeout,
	}
	rep := runStatus(opts)
	if *asJSON {
		if err := writeStatusJSON(os.Stdout, rep); err != nil {
			fmt.Fprintf(os.Stderr, "输出 JSON 失败：%v\n", err)
			os.Exit(1)
		}
	} else {
		writeStatusText(os.Stdout, rep)
	}
	if !rep.OK {
		os.Exit(1)
	}
}

// resolveStatusBaseURL 决定要探测的服务地址：
//  1. 显式 -addr（host:port 或 http(s)://...）；
//  2. 数据目录里的 addr.txt（服务/安装时写入，避免脚本硬编码端口）；
//  3. 回落到默认的 127.0.0.1:8787（v1/v2 的默认端口）。
func resolveStatusBaseURL(addr string) string {
	if s := strings.TrimSpace(addr); s != "" {
		return normalizeBaseURL(s)
	}
	if raw, err := os.ReadFile(addrFile()); err == nil {
		if s := strings.TrimSpace(string(raw)); s != "" {
			return normalizeBaseURL(s)
		}
	}
	return "http://127.0.0.1:8787"
}

// normalizeBaseURL 接受 host:port 或带 scheme 的地址，统一成 http:// 开头、无结尾斜杠。
func normalizeBaseURL(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	lower := strings.ToLower(addr)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		addr = "http://" + addr
	}
	return strings.TrimRight(addr, "/")
}

// runStatus 采集报告并返回退出码（0=OK，1=不 OK）。错误写进报告而不是 panic。
func runStatus(opts statusOptions) statusReport {
	if opts.Timeout <= 0 {
		opts.Timeout = statusHTTPTimeout
	}
	now := time.Now()
	rep := statusReport{
		At:       now.Format(time.RFC3339),
		Endpoint: opts.BaseURL,
		Build:    buildinfo.Snapshot(),
	}

	// 本地库：可读性 + 大小（用只读打开，不创建任何文件）。
	rep.DB = probeDBReadable(opts.DBPath)
	// 单写者锁：只有库文件存在时才探测（否则会凭空创建锁文件/目录）。
	if rep.DB.Exists {
		rep.WriterLock = probeWriterLock(opts.DBPath)
	} else {
		rep.WriterLock = statusWriterLock{Path: store.LockPath(opts.DBPath), Error: "库文件不存在，跳过锁探测"}
	}

	client := &http.Client{Timeout: opts.Timeout}
	health, err := fetchStatusJSON(client, opts.BaseURL+"/api/health")
	if err != nil {
		rep.Error = err.Error()
		return rep
	}
	rep.Reachable = true
	rep.Health = health
	// metrics 失败不影响 ok 判定（老版本服务没有该端点时，status 仍应能报 health/版本）。
	if m, merr := fetchStatusJSON(client, opts.BaseURL+"/api/metrics"); merr == nil {
		rep.Metrics = m
	}
	rep.OK = rep.Reachable && health["ok"] == true
	return rep
}

// fetchStatusJSON 读一个 JSON 对象端点；非 2xx 也算失败（避免把错误体当健康数据）。
func fetchStatusJSON(client *http.Client, url string) (map[string]any, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败：%w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败：%w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s 返回 HTTP %d", url, resp.StatusCode)
	}
	var body map[string]any
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	if err := dec.Decode(&body); err != nil {
		return nil, fmt.Errorf("解析 %s 响应失败：%w", url, err)
	}
	return body, nil
}

// probeDBReadable 只读探测库：存在性 + 能否打开并读出状态。
//
// 用 store.OpenReadOnly（不建文件、不加锁），与 `arbiter verify` 的只读口径一致。
func probeDBReadable(path string) statusDB {
	out := statusDB{Path: path}
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			out.Error = "库文件不存在"
		} else {
			out.Error = "读取库文件失败"
		}
		return out
	}
	out.Exists = true
	if fi.IsDir() {
		out.Error = "库路径是目录"
		return out
	}
	out.SizeBytes = fi.Size()

	db, err := store.OpenReadOnly(path)
	if err != nil {
		out.Error = "只读打开失败：" + err.Error()
		return out
	}
	defer db.Close()
	if _, err := db.Load(); err != nil {
		out.Error = "读取状态失败：" + err.Error()
		return out
	}
	out.Readable = true
	return out
}

// probeWriterLock 探测单写者锁：
//   - 抢不到（LockHeldError）→ held=true + 持有者 pid/版本（排障第一现场）；
//   - 抢到 → 立刻释放，held=false（没人当写者）。
func probeWriterLock(dbPath string) statusWriterLock {
	lockPath := store.LockPath(dbPath)
	lk, err := store.AcquireLock(dbPath)
	if err != nil {
		var held *store.LockHeldError
		if errors.As(err, &held) {
			return statusWriterLock{
				Path:          held.Path,
				Held:          true,
				HolderPID:     held.Holder.PID,
				HolderVersion: held.Holder.Version,
			}
		}
		return statusWriterLock{Path: lockPath, Error: "锁探测失败：" + err.Error()}
	}
	_ = lk.Release()
	return statusWriterLock{Path: lockPath, Held: false}
}

// writeStatusJSON 输出机器可读报告（缩进便于人看，脚本用 jq 解析）。
func writeStatusJSON(out io.Writer, rep statusReport) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

// writeStatusText 输出人类可读报告。
func writeStatusText(out io.Writer, rep statusReport) {
	fmt.Fprintf(out, "task-arbiter %s (commit %s, 构建于 %s)\n",
		rep.Build.Version, rep.Build.Commit, rep.Build.BuildTime)
	fmt.Fprintf(out, "服务：%s  可达=%v\n", rep.Endpoint, rep.Reachable)

	healthLine := "不可达"
	if rep.Reachable {
		healthLine = fmt.Sprintf("ok=%v", rep.Health["ok"])
	}
	if pid, ok := rep.Health["pid"]; ok {
		healthLine += fmt.Sprintf(" pid=%v", pid)
	}
	if up, ok := rep.Health["uptimeSec"]; ok {
		healthLine += fmt.Sprintf(" uptime=%vs", up)
	}
	fmt.Fprintf(out, "健康：%s\n", healthLine)
	if rep.Error != "" {
		fmt.Fprintf(out, "错误：%s\n", rep.Error)
	}

	fmt.Fprintf(out, "数据库：%s\n", rep.DB.Path)
	fmt.Fprintf(out, "  存在=%v 可读=%v 大小=%d 字节", rep.DB.Exists, rep.DB.Readable, rep.DB.SizeBytes)
	if rep.DB.Error != "" {
		fmt.Fprintf(out, "（%s）", rep.DB.Error)
	}
	fmt.Fprintln(out)

	var lockLine string
	switch {
	case rep.WriterLock.Held:
		lockLine = fmt.Sprintf("被进程 pid=%d 持有（版本 %s）", rep.WriterLock.HolderPID, rep.WriterLock.HolderVersion)
	case rep.WriterLock.Error != "":
		lockLine = rep.WriterLock.Error
	default:
		lockLine = "空闲（没有进程持有写锁）"
	}
	fmt.Fprintf(out, "单写者锁：%s\n", lockLine)

	if rep.Metrics != nil {
		fmt.Fprintf(out, "计数器：%s\n", summarizeCounters(rep.Metrics["counters"]))
	}
}

// summarizeCounters 把 /api/metrics.counters 压成一行（缺字段时跳过，不报错）。
func summarizeCounters(v any) string {
	c, ok := v.(map[string]any)
	if !ok {
		return "（服务端没有返回 counters）"
	}
	parts := make([]string, 0, 8)
	if tasks, ok := c["tasks"].(map[string]any); ok {
		parts = append(parts, fmt.Sprintf("tasks=%v", tasks["total"]))
	}
	for _, key := range []string{"leases", "pending", "expiredLeases", "dbBytes", "logBytes", "goroutines"} {
		if val, ok := c[key]; ok {
			parts = append(parts, fmt.Sprintf("%s=%v", key, val))
		}
	}
	if n, ok := c["notify"].(map[string]any); ok {
		parts = append(parts, fmt.Sprintf("通知(sent=%v failed=%v skipped=%v)", n["sent"], n["failed"], n["skipped"]))
	}
	if b, ok := c["backup"].(map[string]any); ok {
		parts = append(parts, fmt.Sprintf("备份(ok=%v failed=%v)", b["ok"], b["failed"]))
	}
	if a, ok := c["audit"].(map[string]any); ok {
		parts = append(parts, fmt.Sprintf("审计%s(total=%v)", a["status"], a["total"]))
	}
	return strings.Join(parts, " ")
}
