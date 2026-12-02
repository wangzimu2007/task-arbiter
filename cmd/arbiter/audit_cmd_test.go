package main

// `arbiter audit verify` 的命令行测试（T51）。
//
// 重点覆盖「只读、不新建文件」与退出码契约（T51/T84）：
//   - 路径不存在 / 坏库 / 未迁移旧库 → 退出码 1，且目录零新增文件；
//   - 链完整 → 0；被篡改 → 1；
//   - 用法错误 → 2。

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/store"

	_ "modernc.org/sqlite"
)

// dirNames 返回目录下文件名（排序），用于断言「verify 不产生新文件」。
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败：%v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// execAuditSQL 直接执行 SQL（测试里造数据/模拟篡改）。
func execAuditSQL(t *testing.T, path, query string, args ...any) {
	t.Helper()
	raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(query, args...); err != nil {
		t.Fatalf("执行 SQL 失败：%v", err)
	}
}

// createLegacyAuditDB 造一个 T51 之前的库（events 只有四列 + 一条历史事件）。
func createLegacyAuditDB(t *testing.T, path string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("打开 legacy 库失败：%v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE events (
		id   INTEGER PRIMARY KEY AUTOINCREMENT,
		at   TEXT,
		kind TEXT,
		data TEXT
	)`); err != nil {
		t.Fatalf("建 legacy events 表失败：%v", err)
	}
	if _, err := raw.Exec(`INSERT INTO events(at,kind,data) VALUES(?,?,?)`,
		"2026-11-01T09:00:00", "backup_created",
		`{"actor":"desktop","detail":"{\"name\":\"old.db\"}"}`); err != nil {
		t.Fatalf("写 legacy 事件失败：%v", err)
	}
}

// captureStdout 捕获 fn 期间的 stdout（用于断言 -json 输出形状）。
func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("建管道失败：%v", err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	_ = r.Close()
	return code, string(buf[:n])
}

func TestAuditVerifyCmdReadOnlyAndExitCodes(t *testing.T) {
	dir := t.TempDir()

	// 1) 路径不存在 → 1，且不能顺手建库。
	missing := filepath.Join(dir, "missing.db")
	if code := auditMain([]string{"verify", "-db", missing}); code != 1 {
		t.Fatalf("不存在的路径应退出码 1，实际 %d", code)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("audit verify 不能新建库文件：%v", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("目录不应新增文件：%v", names)
	}

	// 2) 坏库（不是 SQLite）→ 1，且不产生新文件。
	bad := filepath.Join(dir, "bad.db")
	if err := os.WriteFile(bad, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatalf("写坏文件失败：%v", err)
	}
	before := dirNames(t, dir)
	if code := auditMain([]string{"verify", "-db", bad}); code != 1 {
		t.Fatalf("坏库应退出码 1，实际 %d", code)
	}
	if after := dirNames(t, dir); len(after) != len(before) {
		t.Fatalf("坏库 verify 不应新增文件：before=%v after=%v", before, after)
	}

	// 3) 正常库 → 0；跑完目录零新增（含 -json 模式）。
	good := filepath.Join(dir, "audit.db")
	db, err := store.Open(good)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	for i := 0; i < 3; i++ {
		if err := db.AppendEvent("test_event", "test", `{"i":`+string(rune('0'+i))+`}`, "2026-12-02T10:00:00"); err != nil {
			t.Fatalf("追加事件失败：%v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}
	before = dirNames(t, dir)
	if code := auditMain([]string{"verify", "-db", good}); code != 0 {
		t.Fatalf("链完整应退出码 0，实际 %d", code)
	}
	if code := auditMain([]string{"verify", "-db", good, "-json"}); code != 0 {
		t.Fatalf("链完整 -json 应退出码 0，实际 %d", code)
	}
	if after := dirNames(t, dir); len(after) != len(before) {
		t.Fatalf("verify 后不应新增文件：before=%v after=%v", before, after)
	}

	// -json 输出可被脚本解析：{ok:true,total:3}。
	code, out := captureStdout(t, func() int {
		return auditMain([]string{"verify", "-db", good, "-json"})
	})
	if code != 0 {
		t.Fatalf("-json 退出码应为 0，实际 %d（输出 %q）", code, out)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("-json 输出不是合法 JSON：%q err=%v", out, err)
	}
	if parsed["ok"] != true || parsed["total"] != float64(3) {
		t.Fatalf("-json 内容不对：%v", parsed)
	}

	// 4) 篡改 detail → 1。
	execAuditSQL(t, good, `UPDATE events SET data=? WHERE id=2`,
		`{"actor":"test","detail":"{\"i\":1,\"tampered\":true}"}`)
	if code := auditMain([]string{"verify", "-db", good}); code != 1 {
		t.Fatalf("篡改后应退出码 1，实际 %d", code)
	}

	// 5) 未迁移旧库 → 1（如实报「缺少哈希列」），且不补链/不新增文件。
	legacy := filepath.Join(dir, "legacy.db")
	createLegacyAuditDB(t, legacy)
	before = dirNames(t, dir)
	if code := auditMain([]string{"verify", "-db", legacy}); code != 1 {
		t.Fatalf("未迁移旧库应退出码 1，实际 %d", code)
	}
	if after := dirNames(t, dir); len(after) != len(before) {
		t.Fatalf("旧库 verify 不应新增文件：before=%v after=%v", before, after)
	}
	// 旧库结构必须保持原样（没有 prev_hash 列）：verify 只读、不迁移。
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(legacy)+"?mode=ro")
	if err != nil {
		t.Fatalf("只读打开旧库失败：%v", err)
	}
	var cols int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('events') WHERE name IN ('prev_hash','event_hash')`).Scan(&cols); err != nil {
		raw.Close()
		t.Fatalf("读旧库结构失败：%v", err)
	}
	raw.Close()
	if cols != 0 {
		t.Fatalf("verify 不应给旧库补列，实际发现 %d 个哈希列", cols)
	}

	// 6) 用法错误 → 2。
	if code := auditMain(nil); code != 2 {
		t.Fatalf("缺少子命令应退出码 2，实际 %d", code)
	}
	if code := auditMain([]string{"nope"}); code != 2 {
		t.Fatalf("未知子命令应退出码 2，实际 %d", code)
	}
}

// TestAuditAnchorCmd：库外锚（T71）——链完整才写、每次追加一行、篡改后拒绝写。
func TestAuditAnchorCmd(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "audit.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	for i := 0; i < 3; i++ {
		if err := db.AppendEvent("test_event", "test", `{"i":`+string(rune('0'+i))+`}`, "2026-12-02T10:00:00"); err != nil {
			t.Fatalf("追加事件失败：%v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}
	out := filepath.Join(t.TempDir(), "anchors", "audit-anchor.jsonl")
	readAnchor := func() []map[string]any {
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("读锚文件失败：%v", err)
		}
		var rows []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("锚行不是合法 JSON：%q err=%v", line, err)
			}
			rows = append(rows, m)
		}
		return rows
	}

	code, stdout := captureStdout(t, func() int {
		return auditMain([]string{"anchor", "-db", dbPath, "-out", out})
	})
	if code != 0 {
		t.Fatalf("首次 anchor 应退出码 0，实际 %d（stdout=%q）", code, stdout)
	}
	rows := readAnchor()
	if len(rows) != 1 || rows[0]["total"] != float64(3) || rows[0]["lastHash"] == "" || rows[0]["anchoredAt"] == "" {
		t.Fatalf("锚内容不对：%+v", rows)
	}
	if code := auditMain([]string{"anchor", "-db", dbPath, "-out", out}); code != 0 {
		t.Fatalf("第二次 anchor 应退出码 0，实际 %d", code)
	}
	if rows := readAnchor(); len(rows) != 2 {
		t.Fatalf("第二次应追加一行，实际 %d 行", len(rows))
	}

	// 篡改链：拒绝追加锚（锚文件行数不变）。
	execAuditSQL(t, dbPath, `UPDATE events SET data=? WHERE id=2`, `{"tampered":true}`)
	before, _ := os.ReadFile(out)
	if code := auditMain([]string{"anchor", "-db", dbPath, "-out", out}); code != 1 {
		t.Fatalf("链被篡改时 anchor 应退出码 1，实际 %d", code)
	}
	after, _ := os.ReadFile(out)
	if string(before) != string(after) {
		t.Fatalf("链不完整时不应写锚：before=%q after=%q", before, after)
	}

	// 缺 -out → 用法错误 2。
	if code := auditMain([]string{"anchor", "-db", dbPath}); code != 2 {
		t.Fatalf("缺 -out 应退出码 2，实际 %d", code)
	}
}
