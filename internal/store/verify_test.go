package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// newSeededDBFile 建一个内容正常、连接已关闭的库文件（WAL 已被 checkpoint 掉）。
func newSeededDBFile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "arbiter.db")
	db, err := Open(p)
	if err != nil {
		t.Fatalf("开库失败：%v", err)
	}
	st := &core.State{
		SchemaVersion: SchemaVersion,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Tasks:         []core.Task{{ID: "task-1", Title: "t"}},
		Registry:      []core.RegistryEntry{{Name: "Daily-All", Enabled: true}},
		Protected:     []core.Protected{{ID: "p1", Enabled: true}},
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

// fileNames 返回目录下的文件名（排序后）。
func fileNames(t *testing.T, dir string) []string {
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

// 打开只读连接不能产生任何新文件（-wal/-shm/-journal 都不行）。
func TestOpenReadOnlyCreatesNoFiles(t *testing.T) {
	dir := t.TempDir()
	p := newSeededDBFile(t, dir)

	db, err := OpenReadOnly(p)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	rep, err := db.Verify()
	if err != nil {
		db.Close()
		t.Fatalf("校验失败：%v", err)
	}
	if !rep.OK {
		db.Close()
		t.Fatalf("正常库应通过校验，Problems=%v", rep.Problems)
	}
	if rep.SchemaVersion != SchemaVersion {
		db.Close()
		t.Fatalf("schema 应为 %d，实际 %d", SchemaVersion, rep.SchemaVersion)
	}
	if rep.IntegrityCheck != "ok" {
		db.Close()
		t.Fatalf("integrity_check 应为 ok，实际 %q", rep.IntegrityCheck)
	}
	if len(rep.MissingTables) != 0 {
		db.Close()
		t.Fatalf("不应缺表，实际 %v", rep.MissingTables)
	}
	if rep.Counts.Tasks != 1 || rep.Counts.Registry != 1 || rep.Counts.Protected != 1 {
		db.Close()
		t.Fatalf("实体计数不对：%+v", rep.Counts)
	}
	if rep.TermStart != "2026-08-24" {
		db.Close()
		t.Fatalf("termStart 应为 2026-08-24，实际 %q", rep.TermStart)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭只读连接失败：%v", err)
	}

	got := fileNames(t, dir)
	if len(got) != 1 || got[0] != "arbiter.db" {
		t.Fatalf("只读校验不应产生新文件，目录里有 %v", got)
	}
}

// 库文件不存在 → 报错且不建文件。
func TestOpenReadOnlyMissingFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "nope.db")
	if _, err := OpenReadOnly(p); err == nil {
		t.Fatal("不存在的库应报错")
	} else if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误信息应说明文件不存在，实际：%v", err)
	}
	if got := fileNames(t, dir); len(got) != 0 {
		t.Fatalf("verify 不该创建任何文件，目录里有 %v", got)
	}
}

// 只读连接不允许写：Save 直接拒绝，裸 SQL 写也被 SQLite 拒绝。
func TestOpenReadOnlyRejectsWrites(t *testing.T) {
	dir := t.TempDir()
	p := newSeededDBFile(t, dir)
	db, err := OpenReadOnly(p)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	defer db.Close()

	if err := db.Save(&core.State{SchemaVersion: SchemaVersion, Resources: map[string]core.Resource{}}); err == nil {
		t.Fatal("只读连接的 Save 应被拒绝")
	}
	if _, err := db.sql.Exec(`UPDATE meta SET value=value WHERE key='schemaVersion'`); err == nil {
		t.Fatal("只读连接不应能执行写 SQL（mode=ro 应让 SQLite 拒绝）")
	}
}

// 库内 schemaVersion 与期望不符 → 报错并说明两边版本（原实现忽略错误、从不比较）。
func TestVerifyDetectsSchemaMismatch(t *testing.T) {
	dir := t.TempDir()
	p := newSeededDBFile(t, dir)

	rw, err := Open(p)
	if err != nil {
		t.Fatalf("打开可写连接失败：%v", err)
	}
	if _, err := rw.sql.Exec(`UPDATE meta SET value='99' WHERE key='schemaVersion'`); err != nil {
		rw.Close()
		t.Fatalf("改 schemaVersion 失败：%v", err)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("关库失败：%v", err)
	}

	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	defer ro.Close()
	rep, err := ro.Verify()
	if err != nil {
		t.Fatalf("校验失败：%v", err)
	}
	if rep.OK {
		t.Fatal("schema 版本不符时不该通过")
	}
	if rep.SchemaVersion != 99 {
		t.Fatalf("报告里的库内版本应为 99，实际 %d", rep.SchemaVersion)
	}
	if rep.ExpectedSchemaVersion != SchemaVersion {
		t.Fatalf("期望版本应为 %d，实际 %d", SchemaVersion, rep.ExpectedSchemaVersion)
	}
	joined := strings.Join(rep.Problems, "; ")
	if !strings.Contains(joined, "schema") || !strings.Contains(joined, "99") {
		t.Fatalf("Problems 应说明版本不符，实际 %v", rep.Problems)
	}
}

// 缺表 → 报错并列出缺哪张表。
func TestVerifyDetectsMissingTable(t *testing.T) {
	dir := t.TempDir()
	p := newSeededDBFile(t, dir)

	rw, err := Open(p)
	if err != nil {
		t.Fatalf("打开可写连接失败：%v", err)
	}
	if _, err := rw.sql.Exec(`DROP TABLE rules`); err != nil {
		rw.Close()
		t.Fatalf("删表失败：%v", err)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("关库失败：%v", err)
	}

	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	defer ro.Close()
	rep, err := ro.Verify()
	if err != nil {
		t.Fatalf("校验失败：%v", err)
	}
	if rep.OK {
		t.Fatal("缺表时不该通过")
	}
	if len(rep.MissingTables) != 1 || rep.MissingTables[0] != "rules" {
		t.Fatalf("缺失表应只有 rules，实际 %v", rep.MissingTables)
	}
	joined := strings.Join(rep.Problems, "; ")
	if !strings.Contains(joined, "缺少表") || !strings.Contains(joined, "rules") {
		t.Fatalf("Problems 应说明缺表，实际 %v", rep.Problems)
	}
}

// 库文件被结构破坏 → integrity_check 非 ok，校验不通过。
func TestVerifyDetectsCorruption(t *testing.T) {
	dir := t.TempDir()
	p := newSeededDBFile(t, dir)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读库文件失败：%v", err)
	}
	// 至少两页（默认页大小 4096），才有 b-tree 页可破坏。
	if len(raw) < 4096+8 {
		t.Fatalf("测试库太小（%d 字节），无法构造结构损坏", len(raw))
	}
	// 改第 2 页页头的 cell 数（偏移 3..4）：页结构自相矛盾，integrity_check 必报错。
	raw[4096+3] ^= 0x7F
	raw[4096+4] ^= 0x7F
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatalf("写坏库文件失败：%v", err)
	}

	ro, err := OpenReadOnly(p)
	if err != nil {
		// 少数损坏形态在打开阶段就被 SQLite 拒绝：同样是「校验不通过」，但本用例
		// 刻意验证 integrity_check 这条路径，所以要求能打开。
		t.Fatalf("损坏库应能只读打开、由 integrity_check 报错，实际打开失败：%v", err)
	}
	defer ro.Close()
	rep, err := ro.Verify()
	if err != nil {
		t.Fatalf("校验应返回报告而不是硬错误：%v", err)
	}
	if rep.OK {
		t.Fatalf("损坏库不该通过，integrity=%q", rep.IntegrityCheck)
	}
	if strings.EqualFold(strings.TrimSpace(rep.IntegrityCheck), "ok") {
		t.Fatalf("integrity_check 应报非 ok，实际 %q", rep.IntegrityCheck)
	}
}

// 服务在跑（-wal/-shm 存在）时也能只读校验；读连接不新增文件。
func TestVerifyWhileWriterHoldsWAL(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "arbiter.db")

	writer, err := Open(p)
	if err != nil {
		t.Fatalf("开库失败：%v", err)
	}
	defer writer.Close()
	if err := writer.Save(&core.State{
		SchemaVersion: SchemaVersion,
		Resources:     map[string]core.Resource{},
		Tasks:         []core.Task{{ID: "task-1", Title: "t"}},
	}); err != nil {
		t.Fatalf("保存失败：%v", err)
	}
	// 写入后 -wal/-shm 存在，确认测试前提。
	if _, err := os.Stat(p + "-wal"); err != nil {
		t.Fatalf("测试前提不成立：-wal 应在写入后存在：%v", err)
	}

	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatalf("活库只读打开失败：%v", err)
	}
	rep, err := ro.Verify()
	if err != nil {
		ro.Close()
		t.Fatalf("校验失败：%v", err)
	}
	if !rep.OK {
		ro.Close()
		t.Fatalf("活库校验应通过，Problems=%v", rep.Problems)
	}
	if rep.Counts.Tasks != 1 {
		ro.Close()
		t.Fatalf("应读到最新提交（tasks=1），实际 %d", rep.Counts.Tasks)
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("关闭只读连接失败：%v", err)
	}

	// 只读连接只允许有 db/-wal/-shm 这三个文件，没有额外新建。
	for _, name := range fileNames(t, dir) {
		switch name {
		case "arbiter.db", "arbiter.db-wal", "arbiter.db-shm":
		default:
			t.Fatalf("只读校验新增了文件：%s", name)
		}
	}
}

// DSN 规则：无 -wal 时加 immutable=1；有 -wal 时绝不能用（会忽略未 checkpoint 的提交）。
// 实现与审计链只读校验共用 store.readOnlyDSN（T51/T84 合并后同一份）。
func TestReadonlyDSNImmutableRule(t *testing.T) {
	dir := t.TempDir()
	p := newSeededDBFile(t, dir)
	if dsn := readOnlyDSN(p); !strings.Contains(dsn, "mode=ro") || !strings.Contains(dsn, "immutable=1") {
		t.Fatalf("无 -wal 时应 mode=ro + immutable=1，实际 %q", dsn)
	}
	if err := os.WriteFile(p+"-wal", nil, 0o644); err != nil {
		t.Fatalf("构造 -wal 失败：%v", err)
	}
	if dsn := readOnlyDSN(p); strings.Contains(dsn, "immutable") {
		t.Fatalf("有 -wal 时不能用 immutable=1，实际 %q", dsn)
	} else if !strings.Contains(dsn, "mode=ro") {
		t.Fatalf("有 -wal 时仍应 mode=ro，实际 %q", dsn)
	}
}
