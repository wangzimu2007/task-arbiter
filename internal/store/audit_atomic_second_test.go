package store

import (
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// Codex W3 残余建议：已有旧链尾时，同事务登记两条审计、第二条插入失败 →
// 整事务回滚（第一条审计与主状态都不生效）；移除故障后重试，两条按序进链且
// VerifyAuditChain 通过。
func TestUpdateWithAuditSecondEventFailureRollsBackWholeTx(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "atomic2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// 先有一条旧链尾。
	if err := db.UpdateWithAudit(func(st *core.State, audit AuditFunc) error {
		audit("w3_old_tail", "arbiter", map[string]any{"n": 0})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&core.State{Tasks: []core.Task{{ID: "t1"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`CREATE TRIGGER fail_second_event BEFORE INSERT ON events WHEN NEW.kind = 'w3_second' BEGIN SELECT RAISE(ABORT,'second audit fail'); END`); err != nil {
		t.Fatal(err)
	}
	err = db.UpdateWithAudit(func(st *core.State, audit AuditFunc) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t2"})
		audit("w3_first", "arbiter", map[string]any{"n": 1})
		audit("w3_second", "arbiter", map[string]any{"n": 2})
		return nil
	})
	if err == nil {
		t.Fatal("第二条审计插入失败应返回错误（整事务回滚）")
	}
	st, _ := db.Load()
	if len(st.Tasks) != 1 || st.Tasks[0].ID != "t1" {
		t.Fatalf("第二条审计失败后主状态应回滚（不得留下 t2）：%+v", st.Tasks)
	}
	events, _ := db.RecentEvents(10)
	if len(events) != 1 || events[0].Kind != "w3_old_tail" {
		t.Fatalf("回滚后应只剩旧链尾 1 条（w3_first 也必须回滚）：%+v", events)
	}
	if _, err := db.sql.Exec(`DROP TRIGGER fail_second_event`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateWithAudit(func(st *core.State, audit AuditFunc) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t2"})
		audit("w3_first", "arbiter", map[string]any{"n": 1})
		audit("w3_second", "arbiter", map[string]any{"n": 2})
		return nil
	}); err != nil {
		t.Fatalf("故障移除后重试应成功：%v", err)
	}
	st, _ = db.Load()
	if len(st.Tasks) != 2 || st.Tasks[1].ID != "t2" {
		t.Fatalf("重试成功后应有 t1,t2：%+v", st.Tasks)
	}
	events, _ = db.RecentEvents(10)
	if len(events) != 3 || events[2].Kind != "w3_old_tail" || events[1].Kind != "w3_first" || events[0].Kind != "w3_second" {
		t.Fatalf("旧链尾 + 两条新审计应按序进链：%+v", events)
	}
	ver, err := db.VerifyAuditChain()
	if err != nil || !ver.OK || ver.Total != 3 {
		t.Fatalf("重试后哈希链应完整：%+v err=%v", ver, err)
	}
}
