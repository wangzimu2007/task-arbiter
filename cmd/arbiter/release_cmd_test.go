package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// version 命令：保持 T71 契约 —— 默认**只输出一行** "task-arbiter <version>"
// （cmd/arbiter/buildinfo_ldflags_test.go 断言 TrimSpace 后等于这一行）；
// -json 输出可解析的 version/commit/buildTime/dev（发布脚本/SBOM/排障用）。
func TestPrintVersion(t *testing.T) {
	var buf bytes.Buffer
	printVersion(&buf, false)
	out := buf.String()
	wantPlain := "task-arbiter " + buildinfo.Snapshot().Version + "\n"
	if out != wantPlain {
		t.Fatalf("默认输出必须精确等于 %q，实际：%q", wantPlain, out)
	}

	buf.Reset()
	printVersion(&buf, true)
	var rep map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		t.Fatalf("-json 输出不是合法 JSON：%v\n%s", err, buf.String())
	}
	info := buildinfo.Snapshot()
	if rep["version"] != info.Version {
		t.Fatalf("version 字段应为 %q，实际 %v", info.Version, rep["version"])
	}
	if rep["commit"] != buildinfo.ShortCommit() {
		t.Fatalf("commit 字段应为 %q，实际 %v", buildinfo.ShortCommit(), rep["commit"])
	}
	if rep["buildTime"] != info.BuildTime {
		t.Fatalf("buildTime 字段应为 %q，实际 %v", info.BuildTime, rep["buildTime"])
	}
	if rep["dev"] != buildinfo.IsDev() {
		t.Fatalf("dev 字段应为 %v，实际 %v", buildinfo.IsDev(), rep["dev"])
	}
}

// 新库：migrate 应升到当前版本；降级 -to 1 后索引撤销且留下备份；再升回当前版本。
func TestRunMigrateUpDown(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "migrate.db")

	var buf bytes.Buffer
	if code := runMigrate(p, 0, false, false, false, &buf); code != 0 {
		t.Fatalf("新库 migrate 应退出 0，实际 %d：%s", code, buf.String())
	}
	out := buf.String()
	if !strings.Contains(out, "库结构：v1 → v2") {
		t.Fatalf("输出应说明 v1 → v2，实际：%s", out)
	}
	if v := mustStoredVersion(t, p); v != store.SchemaVersion {
		t.Fatalf("迁移后版本应为 %d，实际 %d", store.SchemaVersion, v)
	}

	buf.Reset()
	if code := runMigrate(p, 1, false, false, false, &buf); code != 0 {
		t.Fatalf("降级应退出 0，实际 %d：%s", code, buf.String())
	}
	if !strings.Contains(buf.String(), "down") {
		t.Fatalf("降级输出应包含 down 步骤：%s", buf.String())
	}
	if v := mustStoredVersion(t, p); v != 1 {
		t.Fatalf("降级后版本应为 1，实际 %d", v)
	}
	if code := indexCount(t, p, "idx_tasks_status"); code != 0 {
		t.Fatalf("降级后 idx_tasks_status 应不存在，实际 %d", code)
	}
	baks, _ := filepath.Glob(filepath.Join(dir, "*.bak-v*-to-v*"))
	if len(baks) == 0 {
		t.Fatalf("降级应生成变更前备份")
	}

	buf.Reset()
	if code := runMigrate(p, 0, false, false, false, &buf); code != 0 {
		t.Fatalf("重新升级应退出 0，实际 %d：%s", code, buf.String())
	}
	if v := mustStoredVersion(t, p); v != store.SchemaVersion {
		t.Fatalf("重新升级后版本应为 %d，实际 %d", store.SchemaVersion, v)
	}
	if code := indexCount(t, p, "idx_tasks_status"); code != 1 {
		t.Fatalf("重新升级后 idx_tasks_status 应存在，实际 %d", code)
	}
}

// -list 列出迁移表；-json 输出可解析报告；-dry-run 不建库不改库。
func TestRunMigrateListAndDryRun(t *testing.T) {
	var buf bytes.Buffer
	if code := runMigrate("ignored.db", 0, false, true, false, &buf); code != 0 {
		t.Fatalf("-list 应退出 0，实际 %d：%s", code, buf.String())
	}
	if !strings.Contains(buf.String(), "v1 → v2") || !strings.Contains(buf.String(), "v2-query-indexes") {
		t.Fatalf("-list 输出缺少迁移步骤：%s", buf.String())
	}

	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.db")
	buf.Reset()
	if code := runMigrate(missing, 0, false, false, true, &buf); code != 0 {
		t.Fatalf("-dry-run 应退出 0，实际 %d：%s", code, buf.String())
	}
	if !strings.Contains(buf.String(), "迁移计划") {
		t.Fatalf("-dry-run 输出应包含迁移计划：%s", buf.String())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("-dry-run 不应创建库文件：%v", err)
	}

	// -json 在真实迁移上输出可解析报告。
	p := filepath.Join(dir, "json.db")
	buf.Reset()
	if code := runMigrate(p, 0, true, false, false, &buf); code != 0 {
		t.Fatalf("JSON migrate 应退出 0，实际 %d：%s", code, buf.String())
	}
	var rep map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		t.Fatalf("迁移报告不是合法 JSON：%v\n%s", err, buf.String())
	}
	if rep["to"] != float64(store.SchemaVersion) {
		t.Fatalf("报告 to 应为 %d：%v", store.SchemaVersion, rep["to"])
	}
	if steps, _ := rep["steps"].([]any); len(steps) != 1 {
		t.Fatalf("报告 steps 应有 1 步：%v", rep["steps"])
	}
}

// 目标版本越界：退出码 2（参数错误），不动库。
func TestRunMigrateInvalidTarget(t *testing.T) {
	var buf bytes.Buffer
	if code := runMigrate(filepath.Join(t.TempDir(), "x.db"), 99, false, false, false, &buf); code != 2 {
		t.Fatalf("越界目标版本应退出 2，实际 %d：%s", code, buf.String())
	}
}

func mustStoredVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	defer db.Close()
	v, err := db.StoredSchemaVersion()
	if err != nil {
		t.Fatalf("读版本失败：%v", err)
	}
	return v
}

// indexCount 用独立连接数索引（不经过 store 迁移逻辑）。
func indexCount(t *testing.T, path, name string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n); err != nil {
		t.Fatalf("查索引失败：%v", err)
	}
	return n
}
