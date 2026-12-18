package api

// R3-V5 / C1 R3-V4 复审 §2–4 的隔离验收：
//   C20 双失败同步点：排队审批/取租/直接审计/第二次维护不得落入故障库；成功回滚对照各生效一次；
//   C22 持久标志不可创建（不替换）、解除失败（保持冻结）、审计失败（故障记录兜底）、重启保护；
//   C23 /api/leases/keep 冻结错误映射 503；
//   C24 C11 旧失效前台任务不先 acquire 直接前台授权；
//   C21 默认加密/显式明文 pre-restore 在独立副本经受支持恢复路径还原（不直接替库）。
// 仅临时 DB/httptest/假时钟/注入钩子；不碰生产、不注入生产故障。

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// r3v5OldPlaintextBackup 生成 schemaVersion=1 的明文旧备份（当前主库内容），返回名称/路径。
func r3v5OldPlaintextBackup(t *testing.T, s *Server) (name, path string) {
	t.Helper()
	if code, body := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false}); code != 200 {
		t.Fatalf("close backup encryption: %d %v", code, body)
	}
	code, bb := post(t, s, "/api/backup", map[string]any{})
	if code != 200 {
		t.Fatalf("backup: %d %v", code, bb)
	}
	src, _ := bb["path"].(string)
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE meta SET value='1' WHERE key='schemaVersion'`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()
	oldPath := filepath.Join(filepath.Dir(src), "arbiter-20261130-100030.db")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Base(oldPath), oldPath
}

func r3v5HasEvent(t *testing.T, s *Server, kind string) bool {
	t.Helper()
	evs, err := s.Store.RecentEvents(200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

// C20：维护锁已持、冻结尚未置位时设同步点；排队审批/取租/直接审计/第二次维护/第二次恢复。
// 双失败后：排队者全部被拒、无事件/审批/租约落入故障库；失败审计（维护内）可追溯；链完整。
func TestR3V5_C20_DoubleFailureSyncPointQueuedWritesRejected(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V5-C20-备份中", map[string]int{"cpu": 1}, nil)
	oldName, _ := r3v5OldPlaintextBackup(t, s)
	_ = backupTaskID
	targetID := r3v3CreatePending(t, s, "R3V5-C20-目标", map[string]int{"cpu": 1}, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.SetRestorePreFreezeSyncHookForTest(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	defer store.SetRestorePreFreezeSyncHookForTest(nil)
	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			return errors.New("注入：v2 迁移失败")
		}
		return nil
	})
	defer store.SetMigrationFailHookForTest(nil)
	store.SetRestoreFromFailHookForTest(func(path string) error {
		if strings.Contains(filepath.Base(path), "pre-restore") {
			return errors.New("注入：回滚再次 RestoreWith 失败")
		}
		return nil
	})
	defer store.SetRestoreFromFailHookForTest(nil)

	restoreCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/restore", map[string]any{"name": oldName})
		restoreCh <- r3v3Result{c, b}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("pre-freeze sync hook not reached")
	}

	// 排队：审批、取租、直接审计、第二次维护、第二次恢复（都在维护锁持有期间启动）。
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	acquireCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/acquire", map[string]any{"id": targetID, "ttlMin": 5})
		acquireCh <- r3v3Result{c, b}
	}()
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v5_queued_event", "test", `{"marker":"queued"}`, "2026-11-30T10:00:00")
	}()
	maintCh := make(chan error, 1)
	go func() {
		maintCh <- s.Store.WithMaintenance(func() error { return nil })
	}()
	secondRestoreCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/restore", map[string]any{"name": oldName})
		secondRestoreCh <- r3v3Result{c, b}
	}()

	// 冻结尚未置位、锁尚未释放：所有排队者必须阻塞（不能写入）。
	time.Sleep(300 * time.Millisecond)
	for name, ch := range map[string]chan r3v3Result{"approve": approveCh, "acquire": acquireCh, "second_restore": secondRestoreCh} {
		select {
		case r := <-ch:
			t.Fatalf("%s completed before maintenance release/freeze: %d %v", name, r.code, r.body)
		default:
		}
	}
	select {
	case err := <-appendCh:
		t.Fatalf("AppendEvent completed before maintenance/freeze: %v", err)
	default:
	}
	select {
	case err := <-maintCh:
		t.Fatalf("second WithMaintenance completed before first release: %v", err)
	default:
	}

	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_migration_failed" {
		t.Fatalf("double failure should 500 restore_migration_failed: %d %v", rr.code, rr.body)
	}
	if rr.body["rolledBack"] != false || rr.body["writesFrozen"] != true || rr.body["restartProtected"] != true {
		t.Fatalf("double failure should rolledBack=false writesFrozen=true restartProtected=true: %v", rr.body)
	}
	if re, _ := rr.body["rollbackError"].(string); !strings.Contains(re, "注入：回滚再次") {
		t.Fatalf("rollbackError missing: %v", rr.body)
	}
	if _, has := rr.body["faultRecord"]; !has {
		t.Fatalf("faultRecord missing: %v", rr.body)
	}

	ar := <-approveCh
	if ar.code != 503 || ar.body["error"] != "write_frozen" {
		t.Fatalf("queued approve after double failure should 503 write_frozen: %d %v", ar.code, ar.body)
	}
	aq := <-acquireCh
	if aq.code != 503 || aq.body["error"] != "write_frozen" {
		t.Fatalf("queued acquire after double failure should 503 write_frozen: %d %v", aq.code, aq.body)
	}
	if err := <-appendCh; !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("queued AppendEvent after double failure should ErrWritesFrozen: %v", err)
	}
	if err := <-maintCh; !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("second WithMaintenance after double failure should ErrWritesFrozen: %v", err)
	}
	sr := <-secondRestoreCh
	if sr.code != 503 || sr.body["error"] != "write_frozen" {
		t.Fatalf("second restore after double failure should 503 write_frozen: %d %v", sr.code, sr.body)
	}

	// 故障库中不得有排队事件/审批/租约；失败审计（维护内）存在；链完整。
	if r3v5HasEvent(t, s, "r3v5_queued_event") {
		t.Fatalf("queued event leaked into failed DB")
	}
	if !r3v5HasEvent(t, s, "backup_restore_migration_failed") {
		t.Fatalf("failure audit event missing (should be written under maintenance)")
	}
	// 回滚失败时主库可能停在目标备份内容（target 不在）；若在，也绝不能是 approved。
	_, fb := getDesktop(t, s, "/api/state")
	for _, x := range fb["tasks"].([]any) {
		m := x.(map[string]any)
		if m["id"] == targetID && (m["status"] == string(core.TaskApproved) || m["approvedAt"] != nil) {
			t.Fatalf("queued approval must not apply to failed DB: %v", m)
		}
	}
	if _, sb := get(t, s, "/api/state"); len(sb["leases"].([]any)) != 0 {
		t.Fatalf("no lease should exist after double failure: %v", sb["leases"])
	}
	if res, err := s.Store.VerifyAuditChain(); err != nil || !res.OK {
		t.Fatalf("audit chain should verify: %v %+v", err, res)
	}
}

// C20 对照：成功回滚后，同步点排队的审批/审计各生效恰好一次；链完整。
func TestR3V5_C20_RollbackSuccessQueuedWritesApplyOnce(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V5-C20-回滚对照-备份中", map[string]int{"cpu": 1}, nil)
	oldName, _ := r3v5OldPlaintextBackup(t, s)
	targetID := r3v3CreatePending(t, s, "R3V5-C20-回滚对照-目标", map[string]int{"cpu": 1}, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.SetRestorePreFreezeSyncHookForTest(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	defer store.SetRestorePreFreezeSyncHookForTest(nil)
	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			return errors.New("注入：v2 迁移失败（回滚应成功）")
		}
		return nil
	})
	defer store.SetMigrationFailHookForTest(nil)

	restoreCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/restore", map[string]any{"name": oldName})
		restoreCh <- r3v3Result{c, b}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("pre-freeze sync hook not reached")
	}
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v5_queued_ok", "test", `{"marker":"once"}`, "2026-11-30T10:00:00")
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case r := <-approveCh:
		t.Fatalf("approve completed before rollback/unfreeze: %d %v", r.code, r.body)
	default:
	}
	select {
	case err := <-appendCh:
		t.Fatalf("AppendEvent completed before rollback/unfreeze: %v", err)
	default:
	}
	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["rolledBack"] != true || rr.body["writesFrozen"] != false {
		t.Fatalf("rollback success should rolledBack=true writesFrozen=false: %d %v", rr.code, rr.body)
	}
	ar := <-approveCh
	if ar.code != 200 {
		t.Fatalf("queued approve after successful rollback should succeed once: %d %v", ar.code, ar.body)
	}
	if err := <-appendCh; err != nil {
		t.Fatalf("queued AppendEvent after successful rollback should succeed: %v", err)
	}
	got := r3v3TaskState(t, s, targetID)
	if got.Status != core.TaskApproved || got.ApprovedAt == nil {
		t.Fatalf("queued approval should persist once: %+v", got)
	}
	if gotBackup := r3v3TaskState(t, s, backupTaskID); gotBackup.ID == "" {
		t.Fatalf("backup task should exist after rollback")
	}
	evs := recentEventsByKind(t, s, "r3v5_queued_ok")
	if len(evs) != 1 {
		t.Fatalf("queued event should be appended exactly once, got %d", len(evs))
	}
	if res, err := s.Store.VerifyAuditChain(); err != nil || !res.OK {
		t.Fatalf("audit chain should verify: %v %+v", err, res)
	}
}

// C22：哨兵不可创建 → 不替换、不产生 pre-restore；内存冻结、重启保护未确认；清冻结算子后恢复。
func TestR3V5_C22_MarkerPersistFailureNoReplace(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V5-C22-备份中", map[string]int{"cpu": 1}, nil)
	oldName, _ := r3v5OldPlaintextBackup(t, s)
	targetID := r3v3CreatePending(t, s, "R3V5-C22-目标", map[string]int{"cpu": 1}, nil)
	backupDir := filepath.Dir(filepath.Join(s.BackupManager().BackupDir(), oldName))
	before, _ := os.ReadDir(backupDir)

	store.SetFreezeMarkerFailHookForTest(errors.New("注入：停写哨兵不可创建"))
	defer store.SetFreezeMarkerFailHookForTest(nil)

	code, body := post(t, s, "/api/restore", map[string]any{"name": oldName})
	if code != 500 || body["error"] != "restore_failed" {
		t.Fatalf("marker persist failure should 500 restore_failed: %d %v", code, body)
	}
	if body["writesFrozen"] != true || body["restartProtected"] != false {
		t.Fatalf("should be writesFrozen=true restartProtected=false: %v", body)
	}
	if d, _ := body["detail"].(string); !strings.Contains(d, "重启保护未确认") || !strings.Contains(d, "未进行任何替换") {
		t.Fatalf("detail should state no replace + restart protection unconfirmed: %v", body["detail"])
	}
	// 主库未被替换/回滚改动：两个任务仍在；未生成新的 pre-restore/备份。
	if got := r3v3TaskState(t, s, backupTaskID); got.ID == "" {
		t.Fatalf("backup task should remain (no replace)")
	}
	if got := r3v3TaskState(t, s, targetID); got.ID == "" {
		t.Fatalf("target should remain (no replace)")
	}
	after, _ := os.ReadDir(backupDir)
	if len(after) != len(before) {
		t.Fatalf("no pre-restore/backup should be generated on marker failure: before=%d after=%d", len(before), len(after))
	}
	if code, hb := get(t, s, "/api/health"); code != 503 || hb["restartProtected"] != false {
		t.Fatalf("frozen health should 503 with restartProtected=false: %d %v", code, hb)
	}
	if code, _ := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}); code != 503 {
		t.Fatalf("writes should be frozen: %d", code)
	}
	store.SetFreezeMarkerFailHookForTest(nil)
	if err := s.Store.ClearWriteFreeze(); err != nil {
		t.Fatalf("clear freeze: %v", err)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["ok"] != true {
		t.Fatalf("health should recover after clear: %d %v", code, hb)
	}
	if code, ab := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}); code != 200 {
		t.Fatalf("writes should recover after clear: %d %v", code, ab)
	}
}

// C22：恢复/回滚成功但解除冻结失败 → 保持冻结、哨兵仍在、重启保护成立；清哨兵后才恢复写。
func TestR3V5_C22_UnfreezeFailureKeepsFrozen(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V5-C22-解除-备份中", map[string]int{"cpu": 1}, nil)
	oldName, _ := r3v5OldPlaintextBackup(t, s)
	targetID := r3v3CreatePending(t, s, "R3V5-C22-解除-目标", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID

	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			return errors.New("注入：v2 迁移失败（回滚成功）")
		}
		return nil
	})
	defer store.SetMigrationFailHookForTest(nil)
	store.SetFreezeMarkerRemoveFailHookForTest(errors.New("注入：解除时删除哨兵失败"))
	defer store.SetFreezeMarkerRemoveFailHookForTest(nil)

	code, body := post(t, s, "/api/restore", map[string]any{"name": oldName})
	if code != 500 || body["error"] != "restore_failed" {
		t.Fatalf("unfreeze failure should 500 restore_failed: %d %v", code, body)
	}
	if body["writesFrozen"] != true || body["restartProtected"] != true || body["rolledBack"] != true {
		t.Fatalf("unfreeze failure should writesFrozen=true restartProtected=true rolledBack=true: %v", body)
	}
	if d, _ := body["detail"].(string); !strings.Contains(d, "解除停写失败") {
		t.Fatalf("detail should mention unfreeze failure: %v", body["detail"])
	}
	if _, err := os.Stat(s.Store.Path() + ".write-frozen"); err != nil {
		t.Fatalf("sentinel should remain after remove failure: %v", err)
	}
	if code, _ := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}); code != 503 {
		t.Fatalf("writes must remain frozen after unfreeze failure: %d", code)
	}
	if code, hb := get(t, s, "/api/health"); code != 503 || hb["writesFrozen"] != true || hb["restartProtected"] != true {
		t.Fatalf("health should stay 503 frozen with restartProtected=true: %d %v", code, hb)
	}
	store.SetFreezeMarkerRemoveFailHookForTest(nil)
	if err := s.Store.ClearWriteFreeze(); err != nil {
		t.Fatalf("clear freeze: %v", err)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 {
		t.Fatalf("health should recover after sentinel removed: %d %v", code, hb)
	}
	if code, ab := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}); code != 200 {
		t.Fatalf("writes should recover after unfreeze: %d %v", code, ab)
	}
}

// C22：失败审计写失败不阻止停写；独立故障记录可追溯；冻结/重启保护仍成立。
func TestR3V5_C22_AuditFailureStillFreezesWithFaultRecord(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V5-C22-审计-备份中", map[string]int{"cpu": 1}, nil)
	oldName, _ := r3v5OldPlaintextBackup(t, s)
	targetID := r3v3CreatePending(t, s, "R3V5-C22-审计-目标", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID

	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			return errors.New("注入：v2 迁移失败")
		}
		return nil
	})
	defer store.SetMigrationFailHookForTest(nil)
	store.SetRestoreFromFailHookForTest(func(path string) error {
		if strings.Contains(filepath.Base(path), "pre-restore") {
			return errors.New("注入：回滚再次 RestoreWith 失败")
		}
		return nil
	})
	defer store.SetRestoreFromFailHookForTest(nil)
	store.SetAuditUnderMaintenanceFailHookForTest(errors.New("注入：维护内失败审计写失败"))
	defer store.SetAuditUnderMaintenanceFailHookForTest(nil)

	code, body := post(t, s, "/api/restore", map[string]any{"name": oldName})
	if code != 500 || body["error"] != "restore_migration_failed" {
		t.Fatalf("double failure with audit fail should 500 restore_migration_failed: %d %v", code, body)
	}
	if body["writesFrozen"] != true || body["restartProtected"] != true {
		t.Fatalf("audit failure must not block freeze: %v", body)
	}
	if ae, _ := body["failureAuditError"].(string); !strings.Contains(ae, "注入：维护内失败审计写失败") {
		t.Fatalf("failureAuditError should be reported: %v", body)
	}
	fr, _ := body["faultRecord"].(string)
	if fr == "" {
		t.Fatalf("faultRecord should be reported: %v", body)
	}
	if _, err := os.Stat(s.Store.Path() + ".restore-failure.json"); err != nil {
		t.Fatalf("fault record file should exist: %v", err)
	}
	if r3v5HasEvent(t, s, "backup_restore_migration_failed") {
		t.Fatalf("audit event should not exist when audit write hook failed")
	}
	if code, _ := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}); code != 503 {
		t.Fatalf("writes should remain frozen: %d", code)
	}
	store.SetAuditUnderMaintenanceFailHookForTest(nil)
	if err := s.Store.ClearWriteFreeze(); err != nil {
		t.Fatalf("clear freeze: %v", err)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 {
		t.Fatalf("health should recover: %d %v", code, hb)
	}
}

// C22：Open 在 sql.Open/PRAGMA 之前检查哨兵；失败打开不应改动库文件。
func TestR3V5_C22_OpenRefusesBeforeTouchingDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "arbiter.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&core.State{SchemaVersion: store.SchemaVersion, Settings: core.Settings{}}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.FreezeWrites("测试：Open 前置哨兵"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()
	rawBefore, _ := os.ReadFile(dbPath)
	if db2, err := store.Open(dbPath); err == nil {
		_ = db2.Close()
		t.Fatalf("Open must refuse when sentinel exists")
	} else if !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("Open should return ErrWritesFrozen: %v", err)
	}
	rawAfter, _ := os.ReadFile(dbPath)
	if string(rawBefore) != string(rawAfter) {
		t.Fatalf("Open must not modify DB file when sentinel exists")
	}
}

// C23：桌面 /api/leases/keep 直连 Store.Update 的冻结错误应映射为 503 write_frozen。
func TestR3V5_C23_LeaseKeepFreezeMapping(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, tb := post(t, s, "/api/tasks", map[string]any{
		"title": "R3V5-C23-P1", "kind": "model", "priority": "P-1",
		"resources": map[string]int{"cpu": 1}, "durationMin": 30, "manual": true,
	})
	if code != 200 {
		t.Fatalf("create P-1: %d %v", code, tb)
	}
	id := tb["task"].(map[string]any)["id"].(string)
	if err := s.Store.FreezeWrites("测试：C23"); err != nil {
		t.Fatal(err)
	}
	until := s.CurTime().Add(time.Hour).Format(time.RFC3339)
	code, body := postAsDesktop(t, s, "/api/leases/keep", map[string]any{"taskId": id, "until": until})
	if code != 503 || body["error"] != "write_frozen" {
		t.Fatalf("frozen /api/leases/keep should 503 write_frozen: %d %v", code, body)
	}
	if err := s.Store.ClearWriteFreeze(); err != nil {
		t.Fatal(err)
	}
	code, body = postAsDesktop(t, s, "/api/leases/keep", map[string]any{"taskId": id, "until": until})
	if code != 200 || body["ok"] != true {
		t.Fatalf("unfrozen /api/leases/keep should 200: %d %v", code, body)
	}
}

// C24：旧失效前台任务不先 acquire，桌面直接前台授权可办理；普通客户端 403；普通批准不授予特别授权。
func TestR3V5_C24_LegacyForegroundGrantWithoutAcquire(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	s := newTestServer(t, reservedState(), goodProbe())
	s.Now = func() time.Time { return base }
	r3fixAway(s)
	code, tb := post(t, s, "/api/tasks", map[string]any{
		"title": "R3V5-C24-旧失效前台", "kind": "file",
		"resources": map[string]int{"foreground": 1, "cpu": 1}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("create fg: %d %v", code, tb)
	}
	id := tb["task"].(map[string]any)["id"].(string)
	r3fixApprove(t, s, id, 5)
	r3v4LegacyCombo(t, s, id, base.Add(6*time.Minute))
	// 待批视图可见（旧组合），但尚未 acquire、状态仍为 approved。
	_, sb := getDesktop(t, s, "/api/state")
	found := false
	for _, x := range sb["pending"].([]any) {
		if m, ok := x.(map[string]any); ok && m["id"] == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("legacy combo should be visible in pending view")
	}
	if got := r3v3TaskState(t, s, id); got.Status != core.TaskApproved || got.ApprovedAt != nil {
		t.Fatalf("before grant legacy status should be approved+ApprovedAt nil: %+v", got)
	}
	// 普通客户端不能办理特别授权。
	if code, _ := postAgent(t, s, "/api/tasks/"+id+"/foreground-grant", nil); code != 403 {
		t.Fatalf("non-desktop foreground grant should 403: %d", code)
	}
	// 不先 acquire，桌面直接前台授权应 200；重建批准并清失效标记。
	if code, body := postAsDesktop(t, s, "/api/tasks/"+id+"/foreground-grant", nil); code != 200 {
		t.Fatalf("legacy foreground grant without acquire should 200: %d %v", code, body)
	}
	got := r3v3TaskState(t, s, id)
	if got.Status != core.TaskApproved || got.Manual != true || got.ApprovedAt == nil || got.ApprovalInvalidatedAt != nil {
		t.Fatalf("foreground grant should set manual/approvedAt/clear marker: %+v", got)
	}
	if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "bad_state" {
		t.Fatalf("after foreground grant, ordinary approve should 409 bad_state: %d %v", code, body)
	}

	// 对照：旧失效前台任务走普通 approval（非特别授权）不授予 Manual/接管；之后再前台授权 409。
	code, tb2 := post(t, s, "/api/tasks", map[string]any{
		"title": "R3V5-C24-普通批准不替代", "kind": "file",
		"resources": map[string]int{"foreground": 1, "cpu": 1}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("create fg2: %d %v", code, tb2)
	}
	id2 := tb2["task"].(map[string]any)["id"].(string)
	r3fixApprove(t, s, id2, 5)
	r3v4LegacyCombo(t, s, id2, base.Add(6*time.Minute))
	if code, body := post(t, s, "/api/approve", map[string]any{"id": id2, "ttlMin": 5}); code != 200 {
		t.Fatalf("ordinary approve legacy task: %d %v", code, body)
	}
	got2 := r3v3TaskState(t, s, id2)
	if got2.Manual != false || got2.ApprovedAt == nil {
		t.Fatalf("ordinary approve must not grant manual/foreground takeover: %+v", got2)
	}
	if code, _ := postAsDesktop(t, s, "/api/tasks/"+id2+"/foreground-grant", nil); code != 409 {
		t.Fatalf("ordinary-approved task should not be foreground-grantable: %d", code)
	}
}

// C21：默认加密/显式明文 pre-restore 在独立副本经受支持 RestoreWith 还原；
// 原件不动；核验独有记录/版本/审计/写/重启；格式识别（ABK1 vs 明文）。
func TestR3V5_C21_IsolatedPreRestoreRecovery(t *testing.T) {
	for _, encrypted := range []bool{true, false} {
		name := "plaintext"
		if encrypted {
			name = "default_encrypted"
		}
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, reservedState(), goodProbe())
			backupTaskID := r3v3CreatePending(t, s, "R3V5-C21-恢复前独有-备份中", map[string]int{"cpu": 1}, nil)
			oldName, oldPath := r3v5OldPlaintextBackup(t, s)
			targetID := r3v3CreatePending(t, s, "R3V5-C21-恢复前独有-目标", map[string]int{"cpu": 1}, nil)
			backupDir := filepath.Dir(oldPath)
			if code, body := post(t, s, "/api/settings", map[string]any{"backupEncrypted": encrypted}); code != 200 {
				t.Fatalf("set backupEncrypted=%v: %d %v", encrypted, code, body)
			}
			store.SetMigrationFailHookForTest(func(v int, dir string) error {
				if v == 2 && dir == "up" {
					return errors.New("注入：v2 迁移失败（回滚成功）")
				}
				return nil
			})
			defer store.SetMigrationFailHookForTest(nil)
			code, rb := post(t, s, "/api/restore", map[string]any{"name": oldName})
			if code != 500 || rb["rolledBack"] != true {
				t.Fatalf("restore should fail migration then rollback: %d %v", code, rb)
			}
			pre, _ := rb["preRestoreBackup"].(string)
			if pre == "" {
				t.Fatalf("preRestoreBackup missing: %v", rb)
			}
			prePath := filepath.Join(backupDir, pre)
			_, herr := backup.ReadHeader(prePath)
			if encrypted {
				if herr != nil {
					t.Fatalf("default pre-restore should be encrypted (ABK1): %v", herr)
				}
			} else if !errors.Is(herr, backup.ErrNotEncrypted) {
				t.Fatalf("explicit plaintext pre-restore should be plaintext: %v", herr)
			}
			store.SetMigrationFailHookForTest(nil)

			// 独立恢复副本：新空库 + 独立目录 + 复制 pre-restore 与机器密钥（同机同用户）；
			// 不复制/不修改原库与哨兵。仅经受支持 RestoreWith 还原。
			recDir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(recDir, "backups"), 0o750); err != nil {
				t.Fatal(err)
			}
			copyFile := func(src, dst string) {
				t.Helper()
				raw, err := os.ReadFile(src)
				if err != nil {
					t.Fatalf("read %s: %v", src, err)
				}
				if err := os.WriteFile(dst, raw, 0o600); err != nil {
					t.Fatalf("write %s: %v", dst, err)
				}
			}
			copyFile(prePath, filepath.Join(recDir, "backups", pre))
			if keyPath := s.BackupManager().MachineKeyPath(); keyPath != "" {
				if _, err := os.Stat(keyPath); err == nil {
					copyFile(keyPath, filepath.Join(recDir, "backup-key.bin"))
				}
			}
			recDB, err := store.Open(filepath.Join(recDir, "arbiter.db"))
			if err != nil {
				t.Fatalf("open isolated db: %v", err)
			}
			recM := backup.New(recDB, recDir)
			if _, err := recM.RestoreWith(pre, ""); err != nil {
				_ = recDB.Close()
				t.Fatalf("isolated supported restore (%s) failed: %v", name, err)
			}
			st, err := recDB.Load()
			if err != nil {
				_ = recDB.Close()
				t.Fatalf("load isolated state: %v", err)
			}
			has := func(id string) bool {
				for i := range st.Tasks {
					if st.Tasks[i].ID == id {
						return true
					}
				}
				return false
			}
			if !has(backupTaskID) || !has(targetID) {
				_ = recDB.Close()
				t.Fatalf("isolated recovery missing pre-restore unique records: backup=%v target=%v", has(backupTaskID), has(targetID))
			}
			if st.SchemaVersion != core.StateVersion {
				_ = recDB.Close()
				t.Fatalf("isolated state schema=%d want %d", st.SchemaVersion, core.StateVersion)
			}
			if res, err := recDB.VerifyAuditChain(); err != nil || !res.OK {
				_ = recDB.Close()
				t.Fatalf("isolated audit chain should verify: %v %+v", err, res)
			}
			// 隔离候选库可读可写、重启后仍可读（不解除原库冻结；仅候选副本）。
			if err := recDB.Update(func(st *core.State) error {
				for i := range st.Tasks {
					if st.Tasks[i].ID == targetID {
						st.Tasks[i].Reason = "isolated-recovery-verified"
					}
				}
				return nil
			}); err != nil {
				_ = recDB.Close()
				t.Fatalf("isolated candidate write failed: %v", err)
			}
			_ = recDB.Close()
			recDB2, err := store.Open(filepath.Join(recDir, "arbiter.db"))
			if err != nil {
				t.Fatalf("reopen isolated candidate: %v", err)
			}
			st2, err := recDB2.Load()
			if err != nil {
				_ = recDB2.Close()
				t.Fatalf("load reopened candidate: %v", err)
			}
			ok := false
			for i := range st2.Tasks {
				if st2.Tasks[i].ID == targetID && st2.Tasks[i].Reason == "isolated-recovery-verified" {
					ok = true
				}
			}
			_ = recDB2.Close()
			if !ok {
				t.Fatalf("isolated candidate write not durable after reopen")
			}
			// 原库未动：两个任务仍在、未冻结。
			if got := r3v3TaskState(t, s, backupTaskID); got.ID == "" {
				t.Fatalf("original backup task missing")
			}
			if got := r3v3TaskState(t, s, targetID); got.ID == "" {
				t.Fatalf("original target missing")
			}
			if s.Store.WritesFrozen() {
				t.Fatalf("original should not be frozen after successful rollback (candidate recovery must not touch original)")
			}
		})
	}
}
