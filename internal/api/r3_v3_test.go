package api

// R3-V3 定向回归（C10 恢复原子性/回滚窗口 + C11 批准一致性/重批）。
// 仅使用临时 DB/httptest/假时钟/测试钩子，不碰生产。

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

type r3v3Result struct {
	code int
	body map[string]any
}

func r3v3CreatePending(t *testing.T, s *Server, title string, resources map[string]int, extra map[string]any) string {
	t.Helper()
	req := map[string]any{"title": title, "kind": "file", "resources": resources, "durationMin": 30}
	for k, v := range extra {
		req[k] = v
	}
	code, body := post(t, s, "/api/tasks", req)
	if code != 200 {
		t.Fatalf("create %q: %d %v", title, code, body)
	}
	return body["task"].(map[string]any)["id"].(string)
}

func r3v3TaskState(t *testing.T, s *Server, id string) core.Task {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return st.Tasks[i]
		}
	}
	t.Fatalf("task %s not found", id)
	return core.Task{}
}

// ---- C10：恢复维护期写屏障 ----

func TestR3V3_C10_MaintenanceBarrierBlocksApprovalAndAcquire(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	approveID := r3v3CreatePending(t, s, "C10-审批目标", map[string]int{"cpu": 1}, nil)
	// 手动任务 → approved；用于并发 acquire。
	code, tb := post(t, s, "/api/tasks", map[string]any{
		"title": "C10-排队领取", "kind": "file", "resources": map[string]int{"cpu": 1}, "durationMin": 30, "manual": true,
	})
	if code != 200 {
		t.Fatalf("create acquire target: %d %v", code, tb)
	}
	acquireID := tb["task"].(map[string]any)["id"].(string)

	entered := make(chan struct{})
	release := make(chan struct{})
	maintenanceDone := make(chan error, 1)
	go func() {
		maintenanceDone <- s.Store.WithMaintenance(func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered

	approveCh := make(chan r3v3Result, 1)
	acquireCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": approveID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	go func() {
		c, b := post(t, s, "/api/acquire", map[string]any{"id": acquireID, "ttlMin": 20})
		acquireCh <- r3v3Result{c, b}
	}()

	// 维护窗内：审批（直接 Store.Update）与领取（UpdateWithAudit）都必须等待，不能先成功后
	// 被恢复/回滚覆盖。
	select {
	case r := <-approveCh:
		t.Fatalf("approve completed during maintenance: %d %v", r.code, r.body)
	case r := <-acquireCh:
		t.Fatalf("acquire completed during maintenance: %d %v", r.code, r.body)
	case <-time.After(250 * time.Millisecond):
	}
	close(release)
	if err := <-maintenanceDone; err != nil {
		t.Fatalf("WithMaintenance: %v", err)
	}
	ar := <-approveCh
	acq := <-acquireCh
	if ar.code != 200 {
		t.Fatalf("approve after maintenance: %d %v", ar.code, ar.body)
	}
	if acq.code != 200 {
		t.Fatalf("acquire after maintenance: %d %v", acq.code, acq.body)
	}
	if got := r3v3TaskState(t, s, approveID); got.Status != core.TaskApproved || got.ApprovedAt == nil {
		t.Fatalf("approval should persist after maintenance: %+v", got)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range st.Leases {
		if l.TaskID == acquireID {
			found = true
		}
	}
	if !found {
		t.Fatalf("queued acquire lease should persist after maintenance; leases=%+v", st.Leases)
	}
}

// 主库与备份内容不同：备份来自「已有任务」的快照，主库随后新增审批目标任务；
// 恢复旧 schema 备份时注入 v2 迁移失败 → 自动回滚到预备份；期间排队的 approve 在
// 回滚完成前不得提交，回滚后按恢复出的主库执行并持久化（不能成功后被吞）。
func TestR3V3_C10_MigrationFailureRollbackPreservesQueuedApproval(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "C10-备份中任务", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID

	// 生成明文备份（内容 = 当前主库：只有「备份中任务」）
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
	oldBackup := filepath.Join(filepath.Dir(src), "arbiter-20261130-100010.db")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldBackup, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 主库在备份后新增任务：主库（2 个任务）≠ 备份（1 个任务）
	targetID := r3v3CreatePending(t, s, "C10-并发批准", map[string]int{"cpu": 1}, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.SetMigrationFailHookForTest(func(v int, dir string) error {
		if v == 2 && dir == "up" {
			once.Do(func() { close(entered) })
			<-release
			return errors.New("注入：v2 迁移失败")
		}
		return nil
	})
	defer store.SetMigrationFailHookForTest(nil)

	restoreCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/restore", map[string]any{"name": filepath.Base(oldBackup)})
		restoreCh <- r3v3Result{c, b}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("migration hook not reached")
	}
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	// 迁移失败 + 回滚期间：approve 必须等整个维护窗结束；不能在回滚前成功。
	select {
	case r := <-approveCh:
		t.Fatalf("approve completed before rollback finished: %d %v", r.code, r.body)
	case <-time.After(250 * time.Millisecond):
	}
	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_migration_failed" {
		t.Fatalf("restore should 500 restore_migration_failed: %d %v", rr.code, rr.body)
	}
	if rr.body["rolledBack"] != true {
		t.Fatalf("should auto rollback: %v", rr.body)
	}
	if pre, _ := rr.body["preRestoreBackup"].(string); pre == "" {
		t.Fatalf("preRestoreBackup missing: %v", rr.body)
	}
	ar := <-approveCh
	if ar.code != 200 {
		t.Fatalf("queued approve after rollback: %d %v", ar.code, ar.body)
	}
	got := r3v3TaskState(t, s, targetID)
	if got.Status != core.TaskApproved || got.ApprovedAt == nil {
		t.Fatalf("queued approval must persist on restored main (not lost by rollback): %+v", got)
	}
	// 回滚恢复的是主库：备份中任务与备份后新增任务都应在。
	if gotBackup := r3v3TaskState(t, s, backupTaskID); gotBackup.ID == "" {
		t.Fatalf("backup task missing after rollback")
	}
}

// ---- C11：批准一致性 / 失效 / 重批 ----

func TestR3V3_C11_InvalidationBeforeEarlyReturns(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	at := func(s *Server, ts time.Time) { s.Now = func() time.Time { return ts } }

	t.Run("retry_cooldown_then_clock_rollback", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		at(s, base)
		id := r3v3CreatePending(t, s, "C11-冷却后回拨", map[string]int{"cpu": 1}, nil)
		r3fixApprove(t, s, id, 5)
		// 过期时命中重试冷却（旧实现会先返回 retry_pending，批准未失效）。
		next := core.TimeOf(base.Add(10 * time.Minute))
		if err := s.Store.Update(func(st *core.State) error {
			for i := range st.Tasks {
				if st.Tasks[i].ID == id {
					st.Tasks[i].NextRetryAt = &next
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		at(s, base.Add(6*time.Minute))
		code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
		if code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("过期（即使有冷却）应先失效并 409 pending_reserved，实际 %d %v", code, body)
		}
		got := r3v3TaskState(t, s, id)
		if got.Status != core.TaskPending || got.ApprovalInvalidatedAt == nil || got.ApprovedAt != nil {
			t.Fatalf("失效应持久化 pending+ApprovalInvalidatedAt: %+v", got)
		}
		// 清冷却 + 时钟回拨到批准后 2 分钟（正年龄窗口）：旧批准不得复活。
		if err := s.Store.Update(func(st *core.State) error {
			for i := range st.Tasks {
				if st.Tasks[i].ID == id {
					st.Tasks[i].NextRetryAt = nil
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		at(s, base.Add(2*time.Minute))
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("冷却清除+回拨后旧批准不得复活：%d %v", code, body)
		}
	})

	t.Run("dependency_blocked_then_clock_rollback", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		at(s, base)
		// 前驱先保持 pending（不 done）；目标依赖它。
		depCode, depBody := post(t, s, "/api/tasks", map[string]any{"title": "C11-前驱", "kind": "file", "resources": map[string]int{"cpu": 1}, "durationMin": 30})
		if depCode != 200 {
			t.Fatalf("create dep: %d %v", depCode, depBody)
		}
		depID := depBody["task"].(map[string]any)["id"].(string)
		id := r3v3CreatePending(t, s, "C11-依赖后回拨", map[string]int{"cpu": 1}, map[string]any{"dependsOn": []string{depID}})
		r3fixApprove(t, s, id, 5)
		at(s, base.Add(6*time.Minute))
		code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
		if code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("过期（即使依赖未齐）应先失效并 409 pending_reserved，实际 %d %v", code, body)
		}
		// 依赖完成 + 回拨到正年龄窗口：旧批准不得复活。
		if err := s.Store.Update(func(st *core.State) error {
			for i := range st.Tasks {
				if st.Tasks[i].ID == depID {
					st.Tasks[i].Status = core.TaskDone
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		at(s, base.Add(2*time.Minute))
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("依赖完成+回拨后旧批准不得复活：%d %v", code, body)
		}
	})
}

func TestR3V3_C11_InvalidatedPendingReapprovalAudit(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	s := newTestServer(t, reservedState(), goodProbe())
	s.Now = func() time.Time { return base }
	id := r3v3CreatePending(t, s, "C11-重批目标", map[string]int{"cpu": 1}, nil)
	r3fixApprove(t, s, id, 5)

	s.Now = func() time.Time { return base.Add(6 * time.Minute) }
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["code"] != "pending_reserved" {
		t.Fatalf("过期应 409 pending_reserved：%d %v", code, body)
	}
	got := r3v3TaskState(t, s, id)
	if got.Status != core.TaskPending || got.ApprovalInvalidatedAt == nil || got.ApprovedAt != nil {
		t.Fatalf("失效后应为 pending+marker：%+v", got)
	}
	// 旧桌面依赖 state.pending 列表：失效任务必须出现，才能从原任务点批准。
	code, stBody := get(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("state: %d", code)
	}
	foundPending := false
	for _, x := range stBody["pending"].([]any) {
		if m, ok := x.(map[string]any); ok && m["id"] == id {
			foundPending = true
			if m["approvalInvalidatedAt"] == nil {
				t.Fatalf("pending 视图应带 approvalInvalidatedAt：%v", m)
			}
		}
	}
	if !foundPending {
		t.Fatalf("失效任务应出现在 pending 列表（重批入口）：%v", stBody["pending"])
	}

	// 重批：同一 ID，重新选期限；审计记录真实前态 pending + reapproval。
	code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5})
	if code != 200 {
		t.Fatalf("reapprove: %d %v", code, body)
	}
	got = r3v3TaskState(t, s, id)
	if got.Status != core.TaskApproved || got.ApprovedAt == nil || got.ApprovalInvalidatedAt != nil {
		t.Fatalf("重批后应 approved 且清除失效标记：%+v", got)
	}
	evs := recentEventsByKind(t, s, "task_approved")
	if len(evs) == 0 {
		t.Fatal("缺 task_approved 审计")
	}
	last := evs[0]
	if last.Fields["from"] != "pending" || last.Fields["to"] != "approved" {
		t.Fatalf("审计 from/to 应为 pending→approved：%v", last.Fields)
	}
	if last.Fields["reapproval"] != true {
		t.Fatalf("重批审计应带 reapproval=true：%v", last.Fields)
	}
	if _, ok := last.Fields["approvalInvalidatedAt"]; !ok {
		t.Fatalf("重批审计应带 approvalInvalidatedAt：%v", last.Fields)
	}
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
		t.Fatalf("重批后应可领取：%d %v", code, body)
	}
	// 普通重复批准仍拒绝。
	if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "bad_state" {
		t.Fatalf("普通重复批准应 409 bad_state：%d %v", code, body)
	}

	// 普通（未失效）pending 首批：审计 from=pending、无 reapproval。
	id2 := r3v3CreatePending(t, s, "C11-普通待批", map[string]int{"cpu": 1}, nil)
	if code, body := post(t, s, "/api/approve", map[string]any{"id": id2, "ttlMin": 5}); code != 200 {
		t.Fatalf("普通 pending 首批：%d %v", code, body)
	}
	evs2 := recentEventsByKind(t, s, "task_approved")
	if len(evs2) == 0 || evs2[0].Fields["from"] != "pending" {
		t.Fatalf("普通首批审计 from 应为 pending：%v", evs2)
	}
	if _, has := evs2[0].Fields["reapproval"]; has {
		t.Fatalf("普通首批不应带 reapproval：%v", evs2[0].Fields)
	}
}

func TestR3V3_C11_ExplicitApprovalNotAuthorizedByExpired(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	s := newTestServer(t, reservedState(), goodProbe())
	s.Now = func() time.Time { return base }
	id := r3v3CreatePending(t, s, "C11-显式动作", map[string]int{"cpu": 1}, nil)
	r3fixApprove(t, s, id, 5)

	s.Now = func() time.Time { return base.Add(6 * time.Minute) }
	ex := map[string]any{"module": "audio", "action": "clone"}
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5, "execution": ex})
	if code != 403 || body["error"] != "explicit_approval_required" {
		t.Fatalf("过期批准不得承担显式动作授权，应 403 explicit_approval_required：%d %v", code, body)
	}
	got := r3v3TaskState(t, s, id)
	if got.Status != core.TaskPending || got.ApprovalInvalidatedAt == nil {
		t.Fatalf("显式拒绝也应持久化失效：%+v", got)
	}
	// 重新批准后同一显式动作可领取。
	if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
		t.Fatalf("reapprove: %d %v", code, body)
	}
	code, body = post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5, "execution": ex})
	if code != 200 {
		t.Fatalf("重批后显式动作应可领取：%d %v", code, body)
	}
}

