package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// makeV1DB 用 testdata/v1-fixture.sql 在 dir 下构造一个 v1 旧库，返回路径。
//
// 为什么用 SQL 夹具而不是二进制 .db：仓库 .gitignore 忽略 *.db（数据文件不进仓库），
// 文本 SQL 可 review、可 diff，执行到空库上就是一份 v1 库。
func makeV1DB(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "v1-fixture.sql"))
	if err != nil {
		t.Fatalf("读 v1 夹具失败：%v", err)
	}
	p := filepath.Join(dir, "v1.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatalf("打开空库失败：%v", err)
	}
	if _, err := db.Exec(string(raw)); err != nil {
		db.Close()
		t.Fatalf("执行 v1 夹具失败：%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭 v1 夹具失败：%v", err)
	}
	return p
}

// rawSchemaVersion 用独立连接读 meta.schemaVersion（不经过 store 迁移逻辑）。
func rawSchemaVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()
	var raw string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='schemaVersion'`).Scan(&raw); err != nil {
		t.Fatalf("读 schemaVersion 失败：%v", err)
	}
	var v int
	if v, err = strconv.Atoi(strings.TrimSpace(raw)); err != nil {
		t.Fatalf("schemaVersion 不是整数（%q）：%v", raw, err)
	}
	return v
}

// indexExists 判断索引是否存在。
func indexExists(t *testing.T, path, name string) bool {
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
	return n > 0
}

// backupFiles 返回目录下的迁移前备份文件（<db>.bak-v*-to-v*）。
func backupFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "*.bak-v*-to-v*"))
	if err != nil {
		t.Fatalf("列备份文件失败：%v", err)
	}
	return m
}

var v2Indexes = []string{
	"idx_events_kind_at",
	"idx_tasks_status",
	"idx_leases_expires_at",
	"idx_debts_state",
}

// 新库：Open 后直接到当前版本，索引齐全，verify 通过；重复 Open 幂等且不产生备份。
func TestOpenFreshReachesCurrentSchema(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "fresh.db")

	db, err := Open(p)
	if err != nil {
		t.Fatalf("Open 新库失败：%v", err)
	}
	if v, _ := db.StoredSchemaVersion(); v != SchemaVersion {
		t.Fatalf("新库版本应为 %d，实际 %d", SchemaVersion, v)
	}
	st, err := db.Load()
	if err != nil {
		t.Fatalf("Load 失败：%v", err)
	}
	// API 契约版本恒为 1，不随库结构版本变化（A/B 对拍要求）。
	if st.SchemaVersion != core.StateVersion {
		t.Fatalf("State.SchemaVersion 应为契约版本 %d，实际 %d", core.StateVersion, st.SchemaVersion)
	}
	rep, err := db.Verify()
	if err != nil || !rep.OK {
		t.Fatalf("verify 应通过：err=%v problems=%v", err, rep.Problems)
	}
	for _, idx := range v2Indexes {
		if !indexExists(t, p, idx) {
			t.Fatalf("新库缺少索引 %s", idx)
		}
	}
	if bak := backupFiles(t, dir); len(bak) != 0 {
		t.Fatalf("新库迁移不应产生备份，实际：%v", bak)
	}
	db.Close()

	db2, err := Open(p)
	if err != nil {
		t.Fatalf("重复 Open 失败：%v", err)
	}
	if v, _ := db2.StoredSchemaVersion(); v != SchemaVersion {
		t.Fatalf("重复 Open 后版本应为 %d，实际 %d", SchemaVersion, v)
	}
	db2.Close()
	if bak := backupFiles(t, dir); len(bak) != 0 {
		t.Fatalf("幂等 Open 不应新增备份，实际：%v", bak)
	}
}

// v1 旧库：升级到当前版本；数据一条不少；变更前有备份；T51 哈希列被补上；
// 再次 Open 幂等（不重复备份）。
func TestOpenUpgradesV1Fixture(t *testing.T) {
	dir := t.TempDir()
	p := makeV1DB(t, dir)

	if v := rawSchemaVersion(t, p); v != 1 {
		t.Fatalf("夹具版本应为 1，实际 %d", v)
	}

	db, err := Open(p)
	if err != nil {
		t.Fatalf("Open v1 库失败：%v", err)
	}
	if v, _ := db.StoredSchemaVersion(); v != SchemaVersion {
		t.Fatalf("升级后版本应为 %d，实际 %d", SchemaVersion, v)
	}
	if bak := backupFiles(t, dir); len(bak) != 1 {
		t.Fatalf("升级有数据旧库应生成 1 份变更前备份，实际：%v", bak)
	}

	st, err := db.Load()
	if err != nil {
		t.Fatalf("Load 失败：%v", err)
	}
	if st.SchemaVersion != core.StateVersion {
		t.Fatalf("API 契约版本应为 %d，实际 %d", core.StateVersion, st.SchemaVersion)
	}
	checks := []struct {
		name string
		got  int
		want int
	}{
		{"tasks", len(st.Tasks), 1},
		{"leases", len(st.Leases), 1},
		{"debts", len(st.Debts), 1},
		{"rules", len(st.Rules), 1},
		{"registry", len(st.Registry), 1},
		{"protected", len(st.Protected), 1},
		{"reserved", len(st.Reserved), 1},
		{"signinWindows", len(st.SigninWindows), 1},
		{"signinLog", len(st.SigninLog), 1},
		{"blocks", len(st.Timetable.Blocks), 1},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("升级后 %s 数量应为 %d，实际 %d（数据丢失）", c.name, c.want, c.got)
		}
	}
	if st.Settings.TermStart != "2026-08-24" {
		t.Errorf("settings.termStart 应保留，实际 %q", st.Settings.TermStart)
	}

	// T51：旧 events 表没有哈希列，Open 时应补列并补链（不能因为结构迁移而失效）。
	// 补链会额外写一条 audit_chain_backfilled 标记事件，所以是 3 条历史 + 1 条标记。
	var events, hashed, markers int
	if err := db.sql.QueryRow(
		`SELECT COUNT(*), COUNT(NULLIF(event_hash,'')), COUNT(CASE WHEN kind='audit_chain_backfilled' THEN 1 END) FROM events`,
	).Scan(&events, &hashed, &markers); err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	if events != 4 || hashed != 4 || markers != 1 {
		t.Fatalf("审计事件应有 3 条历史 + 1 条补链标记且全部已补链，实际 events=%d hashed=%d markers=%d",
			events, hashed, markers)
	}

	for _, idx := range v2Indexes {
		if !indexExists(t, p, idx) {
			t.Fatalf("升级后缺少索引 %s", idx)
		}
	}
	rep, err := db.Verify()
	if err != nil || !rep.OK {
		t.Fatalf("升级后 verify 应通过：err=%v problems=%v", err, rep.Problems)
	}
	db.Close()

	// 幂等：再开一次不迁移、不再备份。
	db2, err := Open(p)
	if err != nil {
		t.Fatalf("重复 Open 失败：%v", err)
	}
	db2.Close()
	if bak := backupFiles(t, dir); len(bak) != 1 {
		t.Fatalf("重复 Open 不应新增备份，实际：%v", bak)
	}
}

// 已经在目标版本：MigrateTo 是 Noop，不产生备份。
func TestMigrateToNoop(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "noop.db")
	db, err := Open(p)
	if err != nil {
		t.Fatalf("Open 失败：%v", err)
	}
	defer db.Close()

	rep, err := db.MigrateTo(SchemaVersion)
	if err != nil {
		t.Fatalf("MigrateTo 当前版本失败：%v", err)
	}
	if !rep.Noop || len(rep.Steps) != 0 {
		t.Fatalf("应为 Noop 且无步骤，实际 %+v", rep)
	}
	if rep.Backup != "" {
		t.Fatalf("Noop 不应生成备份，实际 %s", rep.Backup)
	}
}

// 降级 → 校验 → 再升级：索引被撤销/恢复，数据不受影响。
func TestMigrateDownAndUp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "down.db")
	db, err := Open(p)
	if err != nil {
		t.Fatalf("Open 失败：%v", err)
	}
	st := &core.State{
		Resources: map[string]core.Resource{"cpu": {Capacity: 2}},
		Tasks:     []core.Task{{ID: "task-1", Title: "任务", Status: core.TaskApproved}},
		Settings:  core.Settings{TermStart: "2026-08-24"},
	}
	if err := db.Save(st); err != nil {
		db.Close()
		t.Fatalf("Save 失败：%v", err)
	}

	rep, err := db.MigrateTo(BaselineVersion)
	if err != nil {
		t.Fatalf("降级失败：%v", err)
	}
	if len(rep.Steps) != 1 || rep.Steps[0].Direction != "down" {
		t.Fatalf("降级步骤不对：%+v", rep.Steps)
	}
	if rep.Backup == "" {
		t.Fatalf("降级必须生成备份")
	}
	if v, _ := db.StoredSchemaVersion(); v != BaselineVersion {
		t.Fatalf("降级后版本应为 %d，实际 %d", BaselineVersion, v)
	}
	for _, idx := range v2Indexes {
		if indexExists(t, p, idx) {
			t.Fatalf("降级后索引 %s 应被撤销", idx)
		}
	}
	if rep, err := db.VerifyExpected(BaselineVersion); err != nil || !rep.OK {
		t.Fatalf("降级后按 v1 校验应通过：err=%v problems=%v", err, rep.Problems)
	}
	// 默认期望当前版本时，v1 库应如实报版本不匹配。
	if rep, err := db.Verify(); err != nil || rep.OK {
		t.Fatalf("v1 库按当前版本校验应不通过：err=%v ok=%v", err, rep.OK)
	}
	if st, err := db.Load(); err != nil || len(st.Tasks) != 1 {
		t.Fatalf("降级后数据应保留：err=%v tasks=%v", err, st)
	}

	up, err := db.MigrateTo(SchemaVersion)
	if err != nil {
		t.Fatalf("重新升级失败：%v", err)
	}
	if len(up.Steps) != 1 || up.Steps[0].Direction != "up" {
		t.Fatalf("升级步骤不对：%+v", up.Steps)
	}
	for _, idx := range v2Indexes {
		if !indexExists(t, p, idx) {
			t.Fatalf("重新升级后缺少索引 %s", idx)
		}
	}
	db.Close()

	// 再 Open 应幂等到当前版本。
	db2, err := Open(p)
	if err != nil {
		t.Fatalf("降级/升级后 Open 失败：%v", err)
	}
	if v, _ := db2.StoredSchemaVersion(); v != SchemaVersion {
		t.Fatalf("最终版本应为 %d，实际 %d", SchemaVersion, v)
	}
	db2.Close()
}

// 迁移步骤失败：该步骤回滚，版本不变、索引不建，但变更前备份已生成。
func TestMigrateFailureRollsBack(t *testing.T) {
	dir := t.TempDir()
	p := makeV1DB(t, dir)

	migrationFailHook = func(version int, direction string) error {
		if version == 2 {
			return errors.New("注入的迁移失败")
		}
		return nil
	}
	t.Cleanup(func() { migrationFailHook = nil })

	if _, err := Open(p); err == nil {
		t.Fatalf("注入失败后 Open 应返回错误")
	} else if !strings.Contains(err.Error(), "注入的迁移失败") {
		t.Fatalf("错误信息应包含注入原因，实际：%v", err)
	}

	if v := rawSchemaVersion(t, p); v != 1 {
		t.Fatalf("失败后库版本必须停在 v1，实际 v%d", v)
	}
	for _, idx := range v2Indexes {
		if indexExists(t, p, idx) {
			t.Fatalf("失败后索引 %s 不应存在（步骤应回滚）", idx)
		}
	}
	if bak := backupFiles(t, dir); len(bak) != 1 {
		t.Fatalf("失败也应留下变更前备份，实际：%v", bak)
	}

	// 清掉故障注入后重试应成功。
	migrationFailHook = nil
	db, err := Open(p)
	if err != nil {
		t.Fatalf("故障清除后 Open 应成功：%v", err)
	}
	if v, _ := db.StoredSchemaVersion(); v != SchemaVersion {
		t.Fatalf("重试后版本应为 %d，实际 %d", SchemaVersion, v)
	}
	db.Close()
}

// 未来版本库（meta.schemaVersion 高于程序支持）必须拒绝打开，且不做任何写操作。
func TestOpenRejectsFutureSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "future.db")
	db, err := Open(p)
	if err != nil {
		t.Fatalf("Open 失败：%v", err)
	}
	db.Close()
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	if _, err := raw.Exec(`UPDATE meta SET value='99' WHERE key='schemaVersion'`); err != nil {
		t.Fatalf("改版本失败：%v", err)
	}
	raw.Close()

	if _, err := Open(p); err == nil {
		t.Fatalf("未来版本库应拒绝打开")
	} else if !strings.Contains(err.Error(), "高于") {
		t.Fatalf("错误信息应说明版本过高，实际：%v", err)
	}
	if v := rawSchemaVersion(t, p); v != 99 {
		t.Fatalf("拒绝打开不应改库版本，实际 v%d", v)
	}
}

// SkipMigrations 打开旧版本库后 Save，不应把库版本写成程序版本（结构要与版本一致）。
func TestSaveKeepsOpenedVersion(t *testing.T) {
	dir := t.TempDir()
	p := makeV1DB(t, dir)
	db, err := OpenWithOptions(p, OpenOptions{SkipMigrations: true})
	if err != nil {
		t.Fatalf("OpenWithOptions 失败：%v", err)
	}
	if v, _ := db.StoredSchemaVersion(); v != BaselineVersion {
		t.Fatalf("SkipMigrations 应停在 v%d，实际 v%d", BaselineVersion, v)
	}
	if err := db.Save(&core.State{Resources: map[string]core.Resource{}}); err != nil {
		db.Close()
		t.Fatalf("Save 失败：%v", err)
	}
	db.Close()
	if v := rawSchemaVersion(t, p); v != BaselineVersion {
		t.Fatalf("Save 不应改库版本，实际 v%d", v)
	}
}

// MigrationPlan 计划与迁移表连号。
func TestMigrationPlan(t *testing.T) {
	steps, err := MigrationPlan(BaselineVersion, SchemaVersion)
	if err != nil {
		t.Fatalf("生成升级计划失败：%v", err)
	}
	if len(steps) != SchemaVersion-BaselineVersion {
		t.Fatalf("升级计划步数应为 %d，实际 %d", SchemaVersion-BaselineVersion, len(steps))
	}
	for i, s := range steps {
		if s.Version != BaselineVersion+i+1 || s.Direction != "up" {
			t.Fatalf("第 %d 步不对：%+v", i, s)
		}
	}
	down, err := MigrationPlan(SchemaVersion, BaselineVersion)
	if err != nil {
		t.Fatalf("生成降级计划失败：%v", err)
	}
	if len(down) != len(steps) || down[0].Direction != "down" {
		t.Fatalf("降级计划不对：%+v", down)
	}
	if same, err := MigrationPlan(SchemaVersion, SchemaVersion); err != nil || len(same) != 0 {
		t.Fatalf("同版本计划应为空：steps=%v err=%v", same, err)
	}
	if _, err := MigrationPlan(0, SchemaVersion); err == nil {
		t.Fatalf("越界版本应报错")
	}
}
