package api

// R3-V4 / C10（C1 R3-V3 复审 §3 C10）：恢复双失败「停写保全副本」+ 审计旁路闸的隔离验收。
// 仅临时 DB/httptest/假时钟/注入钩子；不碰生产，不在生产注入故障。

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// r3v4MakeOldBackup 生成一个 schemaVersion=1 的明文备份（用于触发 v2 迁移失败/回滚路径），
// 返回备份文件名与路径；调用方负责 s 的备份加密设置。参照 R3-V3 C10 测试的同一构造。
func r3v4MakeOldBackup(t *testing.T, s *Server) (name, path string) {
	t.Helper()
	if code, body := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false}); code != 200 {
		t.Fatalf("close backup encryption: %d %v", code, body)
	}
	code, bb := post(t, s, "/api/backup", map[string]any{})
	if code != 200 {
		t.Fatalf("backup: %d %v", code, bb)
	}
	src, _ := bb["path"].(string)
	if src == "" {
		t.Fatalf("backup path missing: %v", bb)
	}
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE meta SET value='1' WHERE key='schemaVersion'`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()
	oldPath := filepath.Join(filepath.Dir(src), "arbiter-20261130-100020.db")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Base(oldPath), oldPath
}

func r3v4ReadyHasReason(body map[string]any, want string) bool {
	raw, _ := body["reasons"].([]any)
	for _, x := range raw {
		if s, _ := x.(string); s == want {
			return true
		}
	}
	return false
}

// 双故障：恢复迁移失败 + 自动回滚再次 RestoreWith 失败 → 立即停写保全副本；
// 写入口 503 write_frozen、health 503/ok=false、state 可读、ready 503 write_frozen；
// 失败审计已写；重启被哨兵拦住；按人工恢复（清哨兵→恢复 pre-restore）后写恢复。
func TestR3V4_C10_DoubleFailureFreezesWritesAndManualRecovery(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "C10-双失败-备份中任务", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID
	oldName, oldPath := r3v4MakeOldBackup(t, s)
	backupDir := filepath.Dir(oldPath)
	targetID := r3v3CreatePending(t, s, "C10-双失败-目标", map[string]int{"cpu": 1}, nil)

	// 迁移失败（立即） + 回滚的 RestoreWith 再次失败（仅 pre-restore 路径）。
	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			return errors.New("注入：v2 迁移失败")
		}
		return nil
	})
	defer store.SetMigrationFailHookForTest(nil)
	store.SetRestoreFromFailHookForTest(func(path string) error {
		if strings.Contains(filepath.Base(path), "pre-restore") {
			return errors.New("注入：回滚再次 RestoreWith 失败（磁盘不足模拟）")
		}
		return nil
	})
	defer store.SetRestoreFromFailHookForTest(nil)

	code, rb := post(t, s, "/api/restore", map[string]any{"name": oldName})
	if code != 500 || rb["error"] != "restore_migration_failed" {
		t.Fatalf("双失败应 500 restore_migration_failed：%d %v", code, rb)
	}
	if rb["rolledBack"] != false || rb["writesFrozen"] != true {
		t.Fatalf("双失败应 rolledBack=false+writesFrozen=true：%v", rb)
	}
	if re, _ := rb["rollbackError"].(string); !strings.Contains(re, "注入：回滚再次") {
		t.Fatalf("应带真实 rollbackError：%v", rb)
	}
	pre, _ := rb["preRestoreBackup"].(string)
	if pre == "" {
		t.Fatalf("应保留 preRestoreBackup 供人工恢复：%v", rb)
	}
	prePath := filepath.Join(backupDir, pre)
	if _, err := os.Stat(prePath); err != nil {
		t.Fatalf("preRestoreBackup 文件应存在于备份目录：%v（path=%s）", err, prePath)
	}
	sentinel := s.Store.Path() + ".write-frozen"
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("应写停写哨兵 %s：%v", sentinel, err)
	}

	// 健康/就绪/状态：停写但可读。
	if code, hb := get(t, s, "/api/health"); code != 503 || hb["ok"] != false || hb["writesFrozen"] != true {
		t.Fatalf("冻结后 health 应 503/ok=false/writesFrozen=true：%d %v", code, hb)
	}
	code, sb := getDesktop(t, s, "/api/state")
	if code != 200 || sb["writesFrozen"] != true {
		t.Fatalf("冻结后桌面 state 应 200 可读+writesFrozen=true：%d %v", code, sb)
	}
	if reason, _ := sb["writeFreezeReason"].(string); reason == "" {
		t.Fatalf("桌面 state 应带 writeFreezeReason：%v", sb)
	}
	code, esb := get(t, s, "/api/state")
	if code != 200 || esb["writesFrozen"] != true {
		t.Fatalf("冻结后外部 state 应 200 可读+writesFrozen=true：%d %v", code, esb)
	}
	if _, has := esb["writeFreezeReason"]; has {
		t.Fatalf("外部 state 不应带冻结原因详情：%v", esb)
	}
	if code, rdy := get(t, s, "/api/ready"); code != 503 || !r3v4ReadyHasReason(rdy, "write_frozen") {
		t.Fatalf("冻结后 ready 应 503+write_frozen：%d %v", code, rdy)
	}

	// 失败审计（在冻结前写）应存在，带 writesFrozen/rollbackError。
	evs := recentEventsByKind(t, s, "backup_restore_migration_failed")
	if len(evs) == 0 || evs[0].Fields["writesFrozen"] != true {
		t.Fatalf("双失败审计应在冻结前落盘并标 writesFrozen：%v", evs)
	}
	if re, _ := evs[0].Fields["rollbackError"].(string); !strings.Contains(re, "注入：回滚再次") {
		t.Fatalf("双失败审计应带 rollbackError：%v", evs[0].Fields)
	}

	// 所有写入口 503 write_frozen；直接 Store 写/AppendEvent 返回 ErrWritesFrozen。
	for _, tc := range []struct {
		name string
		path string
		body map[string]any
	}{
		{"approve", "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}},
		{"acquire", "/api/acquire", map[string]any{"id": targetID, "ttlMin": 5}},
		{"create", "/api/tasks", map[string]any{"title": "C10-冻结后创建", "kind": "file", "resources": map[string]int{"cpu": 1}, "durationMin": 5, "manual": true}},
		{"restore", "/api/restore", map[string]any{"name": filepath.Base(pre)}},
	} {
		code, body := post(t, s, tc.path, tc.body)
		if code != 503 || body["error"] != "write_frozen" {
			t.Fatalf("%s 冻结后应 503 write_frozen：%d %v", tc.name, code, body)
		}
	}
	if err := s.Store.AppendEvent("r3v4_bypass_frozen", "test", `{"x":1}`, "2026-11-30T10:00:00"); !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("冻结后 AppendEvent 应 ErrWritesFrozen：%v", err)
	}
	if err := s.Store.Update(func(st *core.State) error { return nil }); !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("冻结后 Update 应 ErrWritesFrozen：%v", err)
	}

	// 重启保护：哨兵存在时 Open 拒绝（保全现场，不自动写/迁移）。
	if db2, err := store.Open(s.Store.Path()); err == nil {
		_ = db2.Close()
		t.Fatalf("存在停写哨兵时 Open 应拒绝")
	} else if !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("Open 应返回 ErrWritesFrozen：%v", err)
	}

	// 人工恢复（受控测试）：清除故障注入（模拟人工恢复时不再有磁盘/迁移故障）→清冻结算子
	// →恢复 pre-restore→写恢复。
	store.SetRestoreFromFailHookForTest(nil)
	store.SetMigrationFailHookForTest(nil)
	if err := s.Store.ClearWriteFreeze(); err != nil {
		t.Fatalf("ClearWriteFreeze: %v", err)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("ClearWriteFreeze 应删除哨兵：%v", err)
	}
	code, mrb := post(t, s, "/api/restore", map[string]any{"name": filepath.Base(pre)})
	if code != 200 {
		t.Fatalf("人工恢复 pre-restore 应 200：%d %v", code, mrb)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["ok"] != true || hb["writesFrozen"] != false {
		t.Fatalf("人工恢复后 health 应 200/ok=true/writesFrozen=false：%d %v", code, hb)
	}
	if code, ab := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5}); code != 200 {
		t.Fatalf("人工恢复后写应恢复（approve）：%d %v", code, ab)
	}
	if got := r3v3TaskState(t, s, targetID); got.Status != core.TaskApproved {
		t.Fatalf("人工恢复后目标应可批准：%+v", got)
	}
}

// 审计旁路闸：维护期内直接 AppendEvent 必须等待维护结束，不能落入被恢复/回滚替换的事件表
// 窗口；维护成功后事件仍存在且审计链完整。
func TestR3V4_C10_AuditBypassWaitsForMaintenance(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "C10-旁路-备份中任务", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID
	oldName, _ := r3v4MakeOldBackup(t, s)
	targetID := r3v3CreatePending(t, s, "C10-旁路-目标", map[string]int{"cpu": 1}, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			once.Do(func() { close(entered) })
			<-release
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
		t.Fatal("migration hook not reached")
	}

	// 维护期内：直接 AppendEvent（旧实现另一把 auditMu，能立即写入并在回滚窗口被覆盖/丢失）。
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v4_bypass_event", "test", `{"marker":"bypass"}`, "2026-11-30T10:00:00")
	}()
	select {
	case err := <-appendCh:
		t.Fatalf("直接 AppendEvent 不应在维护期内完成（应等 auditGate）：err=%v", err)
	case <-time.After(300 * time.Millisecond):
		// 预期：被维护期旁路闸挡住
	}
	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_migration_failed" || rr.body["rolledBack"] != true {
		t.Fatalf("迁移失败后自动回滚应成功：%d %v", rr.code, rr.body)
	}
	select {
	case err := <-appendCh:
		if err != nil {
			t.Fatalf("维护结束后 AppendEvent 应成功：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AppendEvent did not finish after maintenance")
	}
	// 事件没有被恢复/回滚覆盖；两条任务都在（回滚恢复主库）；审计链完整。
	evs := recentEventsByKind(t, s, "r3v4_bypass_event")
	if len(evs) != 1 || evs[0].Fields["marker"] != "bypass" {
		t.Fatalf("旁路事件应在维护结束后落盘且不被覆盖：%v", evs)
	}
	if got := r3v3TaskState(t, s, backupTaskID); got.ID == "" {
		t.Fatalf("回滚后备份中任务应存在")
	}
	if got := r3v3TaskState(t, s, targetID); got.ID == "" {
		t.Fatalf("回滚后目标任务应存在")
	}
	res, err := s.Store.VerifyAuditChain()
	if err != nil || !res.OK {
		t.Fatalf("审计链应完整：%v %+v", err, res)
	}
}

// 预防性对照：写冻结后重启 Open 被哨兵拦住（上面双失败测试已覆盖）；此处单测直接验证
// FreezeWrites/ClearWriteFreeze 的哨兵往返与 ErrWritesFrozen 文本，便于独立排障。
func TestR3V4_C10_FreezeSentinelRoundTrip(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if db.WritesFrozen() {
		t.Fatal("新库不应冻结")
	}
	if err := db.FreezeWrites("测试冻结"); err != nil {
		t.Fatal(err)
	}
	if !db.WritesFrozen() {
		t.Fatal("应冻结")
	}
	if _, err := os.Stat(db.Path() + ".write-frozen"); err != nil {
		t.Fatalf("哨兵应存在：%v", err)
	}
	if err := db.AppendEvent("x", "t", "{}", "2026-11-30T10:00:00"); !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("冻结后 AppendEvent：%v", err)
	}
	if _, err := store.Open(db.Path()); err == nil || !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("哨兵存在时 Open 应 ErrWritesFrozen：%v", err)
	}
	if err := db.ClearWriteFreeze(); err != nil {
		t.Fatal(err)
	}
	db2, err := store.Open(db.Path())
	if err != nil {
		t.Fatalf("清哨兵后 Open 应成功：%v", err)
	}
	defer db2.Close()
	if db2.WritesFrozen() {
		t.Fatal("清哨兵后不应冻结")
	}
	_ = fmt.Sprintf("ok")
}
