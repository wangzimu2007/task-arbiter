package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// newVerifyDB 建一个内容正常、已关闭的库文件。
func newVerifyDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "arbiter.db")
	db, err := store.Open(p)
	if err != nil {
		t.Fatalf("开库失败：%v", err)
	}
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Tasks:         []core.Task{{ID: "task-1", Title: "t"}},
	}
	if err := db.Save(st); err != nil {
		db.Close()
		t.Fatalf("保存失败：%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关库失败：%v", err)
	}
	return p
}

// execRW 用可写连接对库执行一条 SQL（构造坏输入用：改 schemaVersion / 删表）。
func execRW(t *testing.T, path, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("打开可写连接失败：%v", err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("执行 %q 失败：%v", stmt, err)
	}
}

func runVerifyForTest(t *testing.T, dbPath string, asJSON bool) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	code := runVerify(dbPath, asJSON, &buf)
	return code, buf.String()
}

// fileNamesOf 返回目录下的文件名（用于断言「坏输入不产生新文件」）。
func fileNamesOf(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败：%v", err)
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// 正常库：退出码 0，输出含 schema/表/完整性三项与实体计数（兼容 migrate.ps1 的 key=数字 解析）。
func TestRunVerifyOK(t *testing.T) {
	p := newVerifyDB(t)
	code, out := runVerifyForTest(t, p, false)
	if code != 0 {
		t.Fatalf("正常库应退出 0，实际 %d：%s", code, out)
	}
	for _, want := range []string{
		fmt.Sprintf("OK schema=%d", store.SchemaVersion), "tables=13/13", "integrity=ok",
		"blocks=0", "tasks=1", "leases=0", "debts=0",
		"registry=0", "protected=0", "signinLog=0", "rules=0", "termStart=2026-08-24",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：%s", want, out)
		}
	}
	dir := filepath.Dir(p)
	if got := fileNamesOf(t, dir); len(got) != 1 || got[0] != "arbiter.db" {
		t.Fatalf("verify 不应新增文件，目录里有 %v", got)
	}
}

// -json：输出机器可读报告，退出码仍然是 0。
func TestRunVerifyJSON(t *testing.T) {
	p := newVerifyDB(t)
	code, out := runVerifyForTest(t, p, true)
	if code != 0 {
		t.Fatalf("正常库 -json 应退出 0，实际 %d：%s", code, out)
	}
	var rep map[string]any
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("输出不是合法 JSON：%v\n%s", err, out)
	}
	if rep["ok"] != true {
		t.Fatalf("ok 应为 true：%v", rep)
	}
	if rep["schemaVersion"] != float64(store.SchemaVersion) {
		t.Fatalf("schemaVersion 应为 %d：%v", store.SchemaVersion, rep["schemaVersion"])
	}
	counts, _ := rep["counts"].(map[string]any)
	if counts["tasks"] != float64(1) {
		t.Fatalf("counts.tasks 应为 1：%v", rep["counts"])
	}
}

// 不存在的路径：非 0 退出 + 明确错误 + 不产生新文件（原实现会新建空库并 OK schema=0）。
func TestRunVerifyMissingPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "nope.db")
	code, out := runVerifyForTest(t, p, false)
	if code == 0 {
		t.Fatalf("不存在的路径应非 0 退出，输出：%s", out)
	}
	if !strings.Contains(out, "FAIL") || !strings.Contains(out, "不存在") {
		t.Fatalf("应给出明确的「不存在」错误：%s", out)
	}
	if got := fileNamesOf(t, dir); len(got) != 0 {
		t.Fatalf("verify 不该新建库文件，目录里有 %v", got)
	}
}

// schema 版本不符（99）：非 0 退出，输出说明库内/期望版本，不新增文件。
func TestRunVerifySchemaMismatch(t *testing.T) {
	p := newVerifyDB(t)
	execRW(t, p, `UPDATE meta SET value='99' WHERE key='schemaVersion'`)

	code, out := runVerifyForTest(t, p, false)
	if code == 0 {
		t.Fatalf("schema 版本不符应非 0 退出，输出：%s", out)
	}
	for _, want := range []string{"schema=99", fmt.Sprintf("expected=%d", store.SchemaVersion), "schema 版本不匹配"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：%s", want, out)
		}
	}
	if got := fileNamesOf(t, filepath.Dir(p)); len(got) != 1 || got[0] != "arbiter.db" {
		t.Fatalf("坏输入校验不应新增文件，目录里有 %v", got)
	}
}

// 缺表：非 0 退出，输出列出缺哪张表，不新增文件。
func TestRunVerifyMissingTable(t *testing.T) {
	p := newVerifyDB(t)
	execRW(t, p, `DROP TABLE rules`)

	code, out := runVerifyForTest(t, p, false)
	if code == 0 {
		t.Fatalf("缺表应非 0 退出，输出：%s", out)
	}
	for _, want := range []string{"missing=rules", "tables=12/13", "缺少表"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：%s", want, out)
		}
	}
	if got := fileNamesOf(t, filepath.Dir(p)); len(got) != 1 || got[0] != "arbiter.db" {
		t.Fatalf("坏输入校验不应新增文件，目录里有 %v", got)
	}
}

// -json 失败路径：仍是合法 JSON（ok=false + problems），退出码非 0。
func TestRunVerifyJSONFailure(t *testing.T) {
	p := newVerifyDB(t)
	execRW(t, p, `UPDATE meta SET value='99' WHERE key='schemaVersion'`)

	code, out := runVerifyForTest(t, p, true)
	if code == 0 {
		t.Fatalf("schema 不符的 -json 也应非 0 退出，输出：%s", out)
	}
	var rep map[string]any
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("失败时输出仍应是合法 JSON：%v\n%s", err, out)
	}
	if rep["ok"] != false {
		t.Fatalf("ok 应为 false：%v", rep)
	}
	problems, _ := rep["problems"].([]any)
	if len(problems) == 0 {
		t.Fatalf("problems 不应为空：%v", rep)
	}
}

// 结构损坏的库：非 0 退出（打开失败或 integrity_check 报错），不新增文件。
func TestRunVerifyCorruptDB(t *testing.T) {
	p := newVerifyDB(t)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(raw) < 4096+8 {
		t.Fatalf("测试库太小（%d 字节），无法构造结构损坏", len(raw))
	}
	raw[4096+3] ^= 0x7F // 第 2 页页头 cell 数：结构损坏
	raw[4096+4] ^= 0x7F
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatalf("写坏库失败：%v", err)
	}

	code, out := runVerifyForTest(t, p, false)
	if code == 0 {
		t.Fatalf("损坏库应非 0 退出，输出：%s", out)
	}
	if !strings.Contains(out, "FAIL") {
		t.Fatalf("应输出 FAIL 与原因：%s", out)
	}
	if got := fileNamesOf(t, filepath.Dir(p)); len(got) != 1 || got[0] != "arbiter.db" {
		t.Fatalf("损坏库校验不应新增文件，目录里有 %v", got)
	}
}
