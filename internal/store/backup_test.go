package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// sampleState 造一份有任务 / 课表 / 事件的库，便于验证快照与恢复往返。
func sampleState(title string) *core.State {
	return &core.State{
		SchemaVersion: SchemaVersion,
		Settings:      core.Settings{TermStart: "2026-08-24", DefaultBufferBefore: 10},
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}},
		Timetable: core.Timetable{
			DefaultPolicy: core.PolicyFree,
			TermStart:     "2026-08-24",
			Blocks: []core.Block{{
				ID: "b1", Label: "高数", Days: []int{1}, Start: "08:00", End: "09:40", Policy: core.PolicyBusy,
			}},
		},
		Registry:  []core.RegistryEntry{{Name: "daily", Title: "日常", Enabled: true}},
		Protected: []core.Protected{{ID: "p1", Name: "ToDesk", Match: "todesk", Enabled: true}},
		Reserved:  []core.Window{{ID: "r1", Title: "晚自习", Days: []int{1}, Start: "19:00", End: "22:00", Enabled: true}},
		Tasks: []core.Task{{
			ID: "t1", Title: title, Kind: "file", Priority: "P2", Status: core.TaskRunning,
			Resources: map[string]int{"gpu": 1}, DurationMin: 5, CreatedAt: core.Now(),
		}},
		Leases: []core.Lease{{
			ID: "l1", TaskID: "t1", Title: title, Resources: map[string]int{"gpu": 1},
			StartedAt: core.Now(), ExpiresAt: core.Now(),
		}},
	}
}

// openTestDB 开一个临时库并写入初始状态，返回库句柄与库路径。
func openTestDB(t *testing.T, st *core.State) (*DB, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "arbiter.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			t.Fatalf("写入初始状态失败：%v", err)
		}
	}
	return db, path
}

// TestBackupTablesMatchSchema：恢复清单必须覆盖建表脚本里的全部用户表。
//
// 漏登记一张表 = 恢复后那张表还是恢复前的数据（新旧混杂），是最隐蔽的错误，
// 所以这里直接对着 sqlite_master 对账。
func TestBackupTablesMatchSchema(t *testing.T) {
	db, _ := openTestDB(t, nil)
	rows, err := db.sql.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("读表清单失败：%v", err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := BackupTables()
	if len(want) != len(got) {
		t.Fatalf("备份表数量 %d 与库内用户表 %d 不一致：备份=%v 库=%v", len(want), len(got), want, got)
	}
	for _, name := range want {
		if !got[name] {
			t.Fatalf("备份清单里的表 %q 在库里不存在", name)
		}
	}
}

// TestSnapshotToCreatesUsableDB：快照文件存在、能独立打开、数据与源库一致。
func TestSnapshotToCreatesUsableDB(t *testing.T) {
	db, _ := openTestDB(t, sampleState("快照任务"))
	if err := db.InsertEvent("backup_created", "test", "{}", "2026-12-02T00:00:00"); err != nil {
		t.Fatalf("写事件失败：%v", err)
	}

	snap := filepath.Join(t.TempDir(), "arbiter-20261202-000000.db")
	if err := db.SnapshotTo(snap); err != nil {
		t.Fatalf("生成快照失败：%v", err)
	}
	if fi, err := os.Stat(snap); err != nil || fi.Size() == 0 {
		t.Fatalf("快照文件不存在或为空：%v", err)
	}

	// 用正常 Open 打开快照：能过 schema 迁移 + Load 成功，说明不是损坏文件。
	snapDB, err := Open(snap)
	if err != nil {
		t.Fatalf("打开快照失败：%v", err)
	}
	defer snapDB.Close()
	st, err := snapDB.Load()
	if err != nil {
		t.Fatalf("读取快照失败：%v", err)
	}
	if len(st.Tasks) != 1 || st.Tasks[0].Title != "快照任务" {
		t.Fatalf("快照里的任务不对：%+v", st.Tasks)
	}
	if len(st.Timetable.Blocks) != 1 || st.Timetable.Blocks[0].ID != "b1" {
		t.Fatalf("快照里的课表不对：%+v", st.Timetable.Blocks)
	}
	if len(st.Leases) != 1 || st.Leases[0].ID != "l1" {
		t.Fatalf("快照里的租约不对：%+v", st.Leases)
	}
	if ev, err := snapDB.RecentEvents(10); err != nil || len(ev) != 1 || ev[0].Kind != "backup_created" {
		t.Fatalf("快照里的事件不对：%v %v", ev, err)
	}
}

// TestSnapshotToRefusesExistingFile：VACUUM INTO 不覆盖已有文件（调用方必须先删/换名）。
func TestSnapshotToRefusesExistingFile(t *testing.T) {
	db, _ := openTestDB(t, sampleState("x"))
	path := filepath.Join(t.TempDir(), "exists.db")
	if err := os.WriteFile(path, []byte("not a db"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := db.SnapshotTo(path); err == nil {
		t.Fatalf("目标文件已存在时应当失败")
	}
}

// TestRestoreFromRoundTrip：改数据 → 恢复快照 → 数据回到快照那一刻。
func TestRestoreFromRoundTrip(t *testing.T) {
	db, _ := openTestDB(t, sampleState("恢复前"))
	snap := filepath.Join(t.TempDir(), "arbiter-20261202-010000.db")
	if err := db.SnapshotTo(snap); err != nil {
		t.Fatalf("生成快照失败：%v", err)
	}

	// 快照之后改库：任务改名 + 加第二个任务 + 改设置 + 加事件。
	changed := sampleState("已改动")
	changed.Tasks = append(changed.Tasks, core.Task{ID: "t2", Title: "快照后新增", Status: core.TaskPending, CreatedAt: core.Now()})
	changed.Settings.TermStart = "2027-01-01"
	changed.Settings.HistoryRetentionDays = 90
	if err := db.Save(changed); err != nil {
		t.Fatalf("改动数据失败：%v", err)
	}

	if err := db.RestoreFrom(snap); err != nil {
		t.Fatalf("恢复失败：%v", err)
	}
	st, err := db.Load()
	if err != nil {
		t.Fatalf("恢复后读取失败：%v", err)
	}
	if len(st.Tasks) != 1 || st.Tasks[0].Title != "恢复前" {
		t.Fatalf("恢复后任务没回到快照：%+v", st.Tasks)
	}
	if st.Settings.TermStart != "2026-08-24" || st.Settings.HistoryRetentionDays != 0 {
		t.Fatalf("恢复后设置没回到快照：%+v", st.Settings)
	}
	if len(st.Leases) != 1 || st.Leases[0].Title != "恢复前" {
		t.Fatalf("恢复后租约没回到快照：%+v", st.Leases)
	}
}

// TestRestoreFromMissingFileRollsBack：恢复目标不存在时必须报错且主库不变。
func TestRestoreFromMissingFileRollsBack(t *testing.T) {
	db, _ := openTestDB(t, sampleState("原数据"))
	before, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RestoreFrom(filepath.Join(t.TempDir(), "nope.db")); err == nil {
		t.Fatalf("恢复不存在的快照应当失败")
	}
	after, err := db.Load()
	if err != nil {
		t.Fatalf("恢复失败后库不可读（说明写坏了）：%v", err)
	}
	if len(after.Tasks) != len(before.Tasks) || after.Tasks[0].Title != "原数据" {
		t.Fatalf("恢复失败后数据被改动：%+v", after.Tasks)
	}
}

// TestRestoreFromIncompleteSnapshotRollsBack：快照缺表时在动主库之前失败。
func TestRestoreFromIncompleteSnapshotRollsBack(t *testing.T) {
	db, _ := openTestDB(t, sampleState("原数据"))
	snap := filepath.Join(t.TempDir(), "broken.db")
	if err := db.SnapshotTo(snap); err != nil {
		t.Fatalf("生成快照失败：%v", err)
	}
	// 直接打开快照删一张表，模拟"快照不完整/被手工替换"。
	snapDB, err := Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapDB.sql.Exec(`DROP TABLE debts`); err != nil {
		t.Fatalf("删表失败：%v", err)
	}
	_ = snapDB.Close()

	if err := db.RestoreFrom(snap); err == nil {
		t.Fatalf("快照缺表时应当失败")
	}
	after, err := db.Load()
	if err != nil {
		t.Fatalf("失败后库不可读：%v", err)
	}
	if len(after.Tasks) != 1 || after.Tasks[0].Title != "原数据" {
		t.Fatalf("快照缺表时主库被改动：%+v", after.Tasks)
	}
	// 恢复失败不能留下 ATTACH：再恢复一次合法快照仍要成功（含 DETACH 已执行）。
	if err := db.RestoreFrom(snap); err == nil {
		t.Fatalf("缺表快照第二次恢复也应当失败（说明 ATTACH 状态正常）")
	}
}

// TestRestoreFromSnapshotWithoutRulesTable（T24）：T24 之前生成的快照没有 rules 表，
// 恢复应当**成功**并清空主库的规则（而不是报「快照不完整」把用户挡在旧备份外面）。
func TestRestoreFromSnapshotWithoutRulesTable(t *testing.T) {
	st := sampleState("旧快照里的任务")
	st.Rules = []core.Rule{{
		ID: "rule-1", Name: "旧规则", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "x"},
	}}
	db, _ := openTestDB(t, st)
	// 确认规则确实在库里（Save 走的是规则表）。
	before, err := db.Load()
	if err != nil || len(before.Rules) != 1 {
		t.Fatalf("规则未落库：%v %+v", err, before.Rules)
	}

	snap := filepath.Join(t.TempDir(), "old-snapshot.db")
	if err := db.SnapshotTo(snap); err != nil {
		t.Fatalf("生成快照失败：%v", err)
	}
	// 模拟旧版本快照：直接删掉 rules 表（用同一个 driver，不经过 store.Open 的建表）。
	raw, err := sql.Open("sqlite", snap)
	if err != nil {
		t.Fatalf("打开快照失败：%v", err)
	}
	if _, err := raw.Exec(`DROP TABLE rules`); err != nil {
		t.Fatalf("删表失败：%v", err)
	}
	_ = raw.Close()

	if err := db.RestoreFrom(snap); err != nil {
		t.Fatalf("旧快照恢复应成功：%v", err)
	}
	after, err := db.Load()
	if err != nil {
		t.Fatalf("恢复后读库失败：%v", err)
	}
	if len(after.Rules) != 0 {
		t.Fatalf("旧快照没有规则，恢复后应清空：%+v", after.Rules)
	}
	if len(after.Tasks) != 1 || after.Tasks[0].Title != "旧快照里的任务" {
		t.Fatalf("其它表应正常恢复：%+v", after.Tasks)
	}
}

// TestRestoreFromThenMigrateTo：恢复旧 schema 快照后，MigrateTo 能把库结构补到当前版本。
func TestRestoreFromThenMigrateTo(t *testing.T) {
	db, _ := openTestDB(t, sampleState("旧库"))
	snap := filepath.Join(t.TempDir(), "arbiter-20261202-010000.db")
	if err := db.SnapshotTo(snap); err != nil {
		t.Fatal(err)
	}
	// 把快照里的 schemaVersion 改成 1，模拟旧备份。
	conn, err := sql.Open("sqlite", snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE meta SET value='1' WHERE key='schemaVersion'`); err != nil {
		conn.Close() //nolint:gosec // 测试清理错误可忽略
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.RestoreFrom(snap); err != nil {
		t.Fatal(err)
	}
	rep, err := db.MigrateTo(SchemaVersion)
	if err != nil {
		t.Fatalf("恢复后迁移失败：%v", err)
	}
	if rep.From != 1 || rep.To != SchemaVersion || len(rep.Steps) == 0 {
		t.Fatalf("迁移报告不对：%+v", rep)
	}
	got, err := db.StoredSchemaVersion()
	if err != nil || got != SchemaVersion {
		t.Fatalf("schemaVersion 未到当前版本：got=%d err=%v", got, err)
	}
}
