package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// W3 根治：UpdateWithAudit 必须让主状态与登记的审计事件同生共死。
// 用 SQLite 触发器强制 events 插入失败（模拟审计写失败/崩溃前错误）：
//   - 审计插入失败 → 整事务回滚，主状态也不生效（不会出现“状态已提交、审计缺失”）；
//   - 去掉故障后重试 → 状态与审计一起提交，哈希链仍连续可校验；
//   - 回调返回错误（含 ErrSkipSave 语义）→ 不写状态、不写审计。
func TestUpdateWithAuditAtomic(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "atomic.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Save(&core.State{Tasks: []core.Task{{ID: "t1", Title: "old"}}}); err != nil {
		t.Fatal(err)
	}

	// 1) 强制 events 插入失败：主状态必须跟着回滚。
	if _, err := db.sql.Exec(`CREATE TRIGGER fail_events BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT,'audit fail'); END`); err != nil {
		t.Fatal(err)
	}
	err = db.UpdateWithAudit(func(st *core.State, audit AuditFunc) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t2", Title: "must-rollback"})
		audit("w3_atomic_fail", "arbiter", map[string]any{"leaseId": "lease-x"})
		return nil
	})
	if err == nil {
		t.Fatal("events 插入失败时 UpdateWithAudit 应返回错误（整事务回滚）")
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Tasks) != 1 || st.Tasks[0].ID != "t1" {
		t.Fatalf("审计插入失败后主状态应回滚（不得留下 t2）：%+v", st.Tasks)
	}
	events, err := db.RecentEvents(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("回滚后不应有审计事件：%+v", events)
	}
	if _, err := db.sql.Exec(`DROP TRIGGER fail_events`); err != nil {
		t.Fatal(err)
	}

	// 2) 去掉故障后重试：状态与审计一起提交，哈希链完整。
	if err := db.UpdateWithAudit(func(st *core.State, audit AuditFunc) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t2", Title: "atomic-ok"})
		audit("w3_atomic_ok", "arbiter", map[string]any{"leaseId": "lease-y"})
		return nil
	}); err != nil {
		t.Fatalf("故障移除后重试应成功：%v", err)
	}
	st, err = db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Tasks) != 2 || st.Tasks[1].ID != "t2" {
		t.Fatalf("重试成功后应有 t1,t2：%+v", st.Tasks)
	}
	events, err = db.RecentEvents(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "w3_atomic_ok" {
		t.Fatalf("重试成功后应有 1 条审计：%+v", events)
	}
	ver, err := db.VerifyAuditChain()
	if err != nil || !ver.OK || ver.Total != 1 {
		t.Fatalf("状态+审计同事务后哈希链应完整：%+v err=%v", ver, err)
	}

	// 3) 回调返回错误：不写状态、不写审计（W3 首次保存失败/5xx 路径）。
	err = db.UpdateWithAudit(func(st *core.State, audit AuditFunc) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t3", Title: "callback-error"})
		audit("w3_atomic_abort", "arbiter", map[string]any{"leaseId": "lease-z"})
		return errors.New("skip save (simulated ErrSkipSave)")
	})
	if err == nil {
		t.Fatal("回调返回错误应原样返回")
	}
	st, _ = db.Load()
	if len(st.Tasks) != 2 {
		t.Fatalf("回调返回错误不得保存状态：%+v", st.Tasks)
	}
	events, _ = db.RecentEvents(10)
	if len(events) != 1 {
		t.Fatalf("回调返回错误不得追加审计：%+v", events)
	}
}
