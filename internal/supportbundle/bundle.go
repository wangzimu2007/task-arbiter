// Package supportbundle 生成脱敏诊断包（T6，2026-12-03）。
//
// 参考 Grafana support bundle / Elastic diagnostic：把排障需要的事实（版本、健康、
// schema/verify、审计链校验、设置脱敏快照、最近日志/指标/通知记录）打成一个 zip。
// 绝不包含：数据库文件本体、lan-token、notify-channels.json、backup-key、force-kill
// 凭据、任务正文/通知正文、绝对路径（manifest 只写 basename）。
//
// 只读打开 DB（store.OpenAuditReadOnly），可在服务运行时执行；不会迁移/写库。
package supportbundle

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// Options 是诊断包参数。
type Options struct {
	DBPath   string
	DataDir  string // 空 = DB 所在目录（data/arbiter.db → data）
	OutPath  string
	LogLines int
	Now      time.Time
	Version  string
	Commit   string
	BuildAt  string
}

const defaultLogLines = 300

// Build 生成 zip 并返回实际路径。
func Build(opts Options) (string, error) {
	dbPath := strings.TrimSpace(opts.DBPath)
	if dbPath == "" {
		return "", fmt.Errorf("缺少 db 路径")
	}
	out := strings.TrimSpace(opts.OutPath)
	if out == "" {
		out = "support-bundle-" + time.Now().Format("20060102-150405") + ".zip"
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	n := opts.LogLines
	if n <= 0 {
		n = defaultLogLines
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = filepath.Dir(dbPath)
	}

	db, err := store.OpenAuditReadOnly(dbPath)
	if err != nil {
		return "", fmt.Errorf("只读打开数据库失败：%w", err)
	}
	defer db.Close()

	st, err := db.Load()
	if err != nil {
		return "", fmt.Errorf("读取状态失败：%w", err)
	}
	settings := st.Settings
	verify, verifyErr := db.Verify()
	auditRes, auditErr := db.VerifyAuditChain()
	healthErr := db.Healthy()

	files := map[string][]byte{}
	addJSON := func(name string, v any) {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return
		}
		files[name] = append(b, '\n')
	}
	addJSON("manifest.json", map[string]any{
		"tool":        "arbiter support bundle",
		"format":      "v1",
		"generatedAt": now.Format(time.RFC3339),
		"version":     opts.Version,
		"commit":      opts.Commit,
		"buildTime":   opts.BuildAt,
		"dbFile":      filepath.Base(dbPath),
	})
	addJSON("state-summary.json", summarizeState(st))
	addJSON("settings-redacted.json", core.RedactSettings(settings))
	health := map[string]any{
		"dbHealthy": healthErr == nil,
		"now":       now.Format(time.RFC3339),
	}
	if healthErr != nil {
		health["dbHealthyError"] = sanitizeText(healthErr.Error())
	}
	if verify != nil {
		health["verify"] = verify
	}
	if verifyErr != nil {
		health["verifyError"] = sanitizeText(verifyErr.Error())
	}
	addJSON("health.json", health)
	audit := map[string]any{"ok": false}
	if auditErr != nil {
		audit["error"] = sanitizeText(auditErr.Error())
	} else {
		audit = map[string]any{"ok": auditRes.OK, "total": auditRes.Total, "badIndex": auditRes.BadIndex, "reason": auditRes.Reason}
	}
	addJSON("audit-verify.json", audit)

	// service.log 有两种部署位置：<数据目录>/logs（serve）或仓库 <data 父目录>/logs（服务 workdir）。
	serviceLog := filepath.Join(dataDir, "logs", "service.log")
	if _, err := os.Stat(serviceLog); err != nil {
		alt := filepath.Join(filepath.Dir(dataDir), "logs", "service.log")
		if _, aerr := os.Stat(alt); aerr == nil {
			serviceLog = alt
		}
	}
	// 日志/指标/通知：只取尾部若干行并做敏感串脱敏；文件缺失不视为失败。
	for _, f := range []struct {
		name string
		file string
	}{
		{"service-log-tail.txt", serviceLog},
		{"metrics-tail.csv", filepath.Join(dataDir, "logs", "metrics.csv")},
		{"notify-tail.jsonl", filepath.Join(dataDir, "logs", "notify-deliveries.jsonl")},
	} {
		if b, ok := tailFile(f.file, n); ok {
			files[f.name] = sanitizeBytes(b)
		}
	}
	files["README.txt"] = []byte(readme())

	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return "", fmt.Errorf("创建输出目录失败：%w", err)
	}
	f, err := os.Create(out) //nolint:gosec // 受控路径：Build 只由本机 CLI（arbiter support bundle -out）调用，out 为 CLI 参数或默认带时间戳文件名，非请求输入
	if err != nil {
		return "", fmt.Errorf("创建诊断包失败：%w", err)
	}
	zw := zip.NewWriter(f)
	names := []string{"README.txt", "manifest.json", "state-summary.json", "settings-redacted.json", "health.json", "audit-verify.json", "service-log-tail.txt", "metrics-tail.csv", "notify-tail.jsonl"}
	written := map[string]bool{}
	for _, name := range names {
		b, ok := files[name]
		if !ok {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			_ = f.Close()
			return "", err
		}
		if _, err := w.Write(b); err != nil {
			_ = f.Close()
			return "", err
		}
		written[name] = true
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if !written["manifest.json"] {
		return "", fmt.Errorf("诊断包为空（manifest 缺失）")
	}
	return out, nil
}

func summarizeState(st *core.State) map[string]any {
	statusCounts := map[string]int{}
	var running, pending, failed int
	for _, t := range st.Tasks {
		statusCounts[string(t.Status)]++
	}
	running = statusCounts[string(core.TaskRunning)]
	pending = statusCounts[string(core.TaskPending)]
	failed = statusCounts[string(core.TaskFailed)]
	expired := 0
	for _, l := range st.Leases {
		if l.Expired {
			expired++
		}
	}
	return map[string]any{
		"schemaVersion": st.SchemaVersion,
		"tasks":         len(st.Tasks),
		"tasksByStatus": statusCounts,
		"running":       running,
		"pending":       pending,
		"failed":        failed,
		"leases":        len(st.Leases),
		"expiredLeases": expired,
		"protected":     len(st.Protected),
		"debts":         len(st.Debts),
		"registry":      len(st.Registry),
		"signinLog":     len(st.SigninLog),
		"rules":         len(st.Rules),
	}
}

func readme() string {
	return `task-arbiter support bundle
===========================

这是脱敏排障包，用于排查调度/通知/备份/审计问题。

包含：
- manifest.json            版本/commit/生成时间
- state-summary.json       任务/租约/保护名单等计数（不含任务标题）
- settings-redacted.json   设置（密钥字段已脱敏）
- health.json              DB 健康 + schema/verify
- audit-verify.json        审计哈希链校验
- service-log-tail.txt     服务日志尾部（敏感串已替换）
- metrics-tail.csv         资源趋势尾部
- notify-tail.jsonl        通知投递记录尾部（正文只存哈希）

不包含：数据库本体、lan-token、通知渠道配置/密钥、备份密钥、强杀凭据、
任务/通知正文、绝对路径。
`
}

func tailFile(path string, lines int) ([]byte, bool) {
	f, err := os.Open(path) //nolint:gosec // 受控路径：tailFile 的 path 由 dataDir（CLI -data-dir / DB 父目录）+ 常量日志文件名拼成，非请求输入
	if err != nil {
		return nil, false
	}
	defer f.Close()
	// 文件可能较大：从尾部按块读，避免整份读入内存。
	const chunk = 64 << 10
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return nil, true
	}
	size := info.Size()
	start := size - chunk
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		return nil, false
	}
	text := string(buf)
	// 从尾部取 lines 行；块不够时至少返回当前块。
	parts := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return []byte(strings.Join(parts, "\n") + "\n"), true
}

func sanitizeText(s string) string {
	// 通用 key=value 脱敏：token/password/secret/passphrase/authorization。
	for _, key := range []string{"token", "password", "secret", "passphrase", "authorization"} {
		s = redactKeyValue(s, key)
	}
	return s
}

func sanitizeBytes(b []byte) []byte { return []byte(sanitizeText(string(b))) }

func redactKeyValue(s, key string) string {
	lower := strings.ToLower(s)
	i := strings.Index(lower, key+"=")
	if i < 0 {
		i = strings.Index(lower, key+":")
	}
	if i < 0 {
		return s
	}
	j := i + len(key) + 1
	for j < len(s) && (s[j] == ' ' || s[j] == '"' || s[j] == '\'' || s[j] == ':') {
		j++
	}
	k := j
	for k < len(s) && !strings.ContainsRune(" \t\r\n\"',;", rune(s[k])) {
		k++
	}
	return s[:j] + "***" + s[k:]
}
