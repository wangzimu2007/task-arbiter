package tasks

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func cleanupFixture(t *testing.T, now time.Time, tasks []core.Task, leases []core.Lease) (*Server, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Save(&core.State{Tasks: tasks, Leases: leases}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Server: &apibase.Server{Store: db, Now: func() time.Time { return now }}}
	return s, db
}

func postCleanup(s *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/cleanup", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleTaskCleanup(rec, req)
	return rec
}

func cleanupEvents(t *testing.T, db *store.DB) []store.Event {
	t.Helper()
	events, err := db.RecentEvents(200)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Event
	for _, e := range events {
		if e.Kind == "task_cleanup" {
			out = append(out, e)
		}
	}
	return out
}

// S1：自动清理前必须保护仍有执行意图的任务——有效批准、待重试、近期恢复、
// 需要人工、未知创建时间、被未完成任务依赖、仍被租约引用；只删“真正闲置”的。
func TestTaskCleanupProtectsActiveIntent(t *testing.T) {
	now := time.Now()
	rec := core.TimeOf(now.Add(-2 * time.Hour))
	old := now.Add(-10 * 24 * time.Hour)
	approvalAt := core.TimeOf(now.Add(-30 * time.Minute))
	retryAt := core.TimeOf(now.Add(5 * time.Minute))
	tasks := []core.Task{
		{ID: "t-old", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-approval", Status: core.TaskApproved, CreatedAt: core.TimeOf(old),
			ApprovedAt: &approvalAt, ApprovalTTLMin: 60},
		{ID: "t-retry", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), NextRetryAt: &retryAt},
		{ID: "t-recover", Status: core.TaskApproved, CreatedAt: core.TimeOf(old),
			Interrupt: &core.InterruptSnapshot{RecoveredAt: &rec}},
		{ID: "t-needs", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), NeedsManual: true},
		{ID: "t-zero", Status: core.TaskApproved},
		{ID: "t-dep-pre", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-dep-child", Status: core.TaskPending, CreatedAt: core.TimeOf(now), DependsOn: []string{"t-dep-pre"}},
		{ID: "t-fresh", Status: core.TaskApproved, CreatedAt: core.TimeOf(now.Add(-time.Hour))},
		{ID: "t-lease", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), LeaseID: "lease-x"},
	}
	leases := []core.Lease{{ID: "lease-x", TaskID: "t-lease"}}
	s, db := cleanupFixture(t, now, tasks, leases)

	rec0 := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":true}`)
	if rec0.Code != http.StatusOK {
		t.Fatalf("dry-run code=%d body=%s", rec0.Code, rec0.Body.String())
	}
	body := rec0.Body.String()
	if !strings.Contains(body, `"matched":["t-old"]`) {
		t.Fatalf("dry-run 只应匹配 t-old：%s", body)
	}
	for _, want := range []string{
		`"id":"t-approval","reason":"approval_valid"`,
		`"id":"t-retry","reason":"retry_pending"`,
		`"id":"t-recover","reason":"recently_recovered"`,
		`"id":"t-needs","reason":"needs_manual"`,
		`"id":"t-zero","reason":"unknown_activity"`,
		`"id":"t-dep-pre","reason":"dependency_referenced"`,
		`"id":"t-lease","reason":"active_lease"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("skipped 应含 %s：%s", want, body)
		}
	}
	if strings.Contains(body, `"t-fresh"`) || strings.Contains(body, `"t-dep-child"`) {
		t.Errorf("7 天内/非 approved 不应进入 matched：%s", body)
	}

	// 宽筛选执行：保护对象全部保留，只删 t-old；即使显式列出保护 ID 也必须重核跳过。
	rec1 := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if rec1.Code != http.StatusOK {
		t.Fatalf("cleanup code=%d body=%s", rec1.Code, rec1.Body.String())
	}
	if !strings.Contains(rec1.Body.String(), `"deleted":["t-old"]`) {
		t.Fatalf("只应删 t-old：%s", rec1.Body.String())
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	remaining := map[string]bool{}
	for _, task := range st.Tasks {
		remaining[task.ID] = true
	}
	if remaining["t-old"] {
		t.Fatal("t-old 应被删除")
	}
	for _, id := range []string{"t-approval", "t-retry", "t-recover", "t-needs", "t-zero", "t-dep-pre", "t-dep-child", "t-fresh", "t-lease"} {
		if !remaining[id] {
			t.Errorf("保护对象 %s 不应被删除", id)
		}
	}
}

// 依赖保护是“仍被未完成任务引用”：依赖方 done 后，前驱才可清理。
func TestTaskCleanupDependencyRelease(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	tasks := []core.Task{
		{ID: "t-pre", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-child", Status: core.TaskDone, CreatedAt: core.TimeOf(now), DependsOn: []string{"t-pre"}},
		{ID: "t-pre2", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-child2", Status: core.TaskApproved, CreatedAt: core.TimeOf(now), DependsOn: []string{"t-pre2"}},
	}
	s, db := cleanupFixture(t, now, tasks, nil)
	rec := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":true}`)
	body := rec.Body.String()
	if !strings.Contains(body, `"matched":["t-pre"]`) {
		t.Fatalf("t-pre 的依赖已 done，应可清；t-pre2 仍被 approved 子任务依赖，不应匹配：%s", body)
	}
	if !strings.Contains(body, `"id":"t-pre2","reason":"dependency_referenced"`) {
		t.Fatalf("t-pre2 应因被未完成子任务依赖而跳过：%s", body)
	}
	rec2 := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if !strings.Contains(rec2.Body.String(), `"deleted":["t-pre"]`) {
		t.Fatalf("只应删 t-pre：%s", rec2.Body.String())
	}
	st, _ := db.Load()
	for _, task := range st.Tasks {
		if task.ID == "t-pre2" || task.ID == "t-child2" {
			return
		}
	}
	t.Fatal("t-pre2/t-child2 应保留")
}

// ids 严格语义：传空/全空白 → 400（不放大范围）；非空只清这些 ID；执行时重核
// 预览后新获批的任务并跳过。
func TestTaskCleanupIDsStrict(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	tasks := []core.Task{
		{ID: "t-a", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-b", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-c", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
	}
	s, db := cleanupFixture(t, now, tasks, nil)
	for _, body := range []string{
		`{"status":"approved","ids":[],"dryRun":true}`,
		`{"status":"approved","ids":["  ","\t"],"dryRun":true}`,
		`{"status":"approved","ids":[" "],"dryRun":false}`,
	} {
		if rec := postCleanup(s, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("空/全空白 ids 应 400：%s → code=%d body=%s", body, rec.Code, rec.Body.String())
		}
	}
	// 预览匹配 t-a；随后 t-a 刚获批 → 执行同 ID 必须重核并跳过。
	if rec := postCleanup(s, `{"status":"approved","olderThanMin":10080,"ids":["t-a"],"dryRun":true}`); !strings.Contains(rec.Body.String(), `"matched":["t-a"]`) {
		t.Fatalf("预览应匹配 t-a：%s", rec.Body.String())
	}
	approvalAt := core.TimeOf(now.Add(-10 * time.Minute))
	if err := db.Update(func(st *core.State) error {
		for i := range st.Tasks {
			if st.Tasks[i].ID == "t-a" {
				st.Tasks[i].ApprovedAt = &approvalAt
				st.Tasks[i].ApprovalTTLMin = 60
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := postCleanup(s, `{"status":"approved","olderThanMin":10080,"ids":["t-a"],"dryRun":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("执行 code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"deleted":[]`) || !strings.Contains(rec.Body.String(), `"id":"t-a","reason":"approval_valid"`) {
		t.Fatalf("预览后获批的 t-a 应被重核跳过：%s", rec.Body.String())
	}
	// 显式 ids 只清 t-b；t-c 不在 ids 内不受影响。
	rec2 := postCleanup(s, `{"status":"approved","olderThanMin":10080,"ids":["t-b"],"dryRun":false}`)
	if !strings.Contains(rec2.Body.String(), `"deleted":["t-b"]`) {
		t.Fatalf("ids 应只删 t-b：%s", rec2.Body.String())
	}
	st, _ := db.Load()
	ids := map[string]bool{}
	for _, task := range st.Tasks {
		ids[task.ID] = true
	}
	if ids["t-b"] || !ids["t-a"] || !ids["t-c"] {
		t.Fatalf("应保留 t-a（保护）与 t-c（不在 ids）；实际=%v", ids)
	}
}

// S2：删除与 task_cleanup 审计同事务——
//   - 保存失败 → 500，任务仍在、无删除审计；移除故障后重试只记一次；
//   - 审计插入失败 → 500，任务仍在、无新审计；移除故障后重试成功；
//   - dryRun 只读：保存触发器存在也不会触发保存，返回 200 matched。
func TestTaskCleanupAtomic(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	s, db := cleanupFixture(t, now, []core.Task{
		{ID: "t-save", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
	}, nil)
	raw, err := sql.Open("sqlite", db.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	exec := func(q string) {
		t.Helper()
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	// 1) 状态保存失败：500；任务仍在；无 task_cleanup 审计。
	exec(`CREATE TRIGGER fail_cleanup_save BEFORE INSERT ON settings BEGIN SELECT RAISE(ABORT,'cleanup save fail'); END`)
	rec := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("保存失败应 500：code=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ := db.Load()
	if len(st.Tasks) != 1 || st.Tasks[0].ID != "t-save" {
		t.Fatalf("保存失败后任务应仍在：%+v", st.Tasks)
	}
	if ev := cleanupEvents(t, db); len(ev) != 0 {
		t.Fatalf("保存失败不得留下删除审计：%+v", ev)
	}
	exec(`DROP TRIGGER fail_cleanup_save`)
	rec = postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":["t-save"]`) {
		t.Fatalf("故障移除后重试应成功：code=%d body=%s", rec.Code, rec.Body.String())
	}
	if ev := cleanupEvents(t, db); len(ev) != 1 {
		t.Fatalf("成功重试应只记 1 条删除审计：%d", len(ev))
	}

	// 2) 审计插入失败：500；任务仍在；不新增审计；移除故障后重试成功。
	if err := db.Update(func(st *core.State) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t-audit", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	exec(`CREATE TRIGGER fail_cleanup_events BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT,'cleanup audit fail'); END`)
	rec = postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("审计失败应 500：code=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ = db.Load()
	found := false
	for _, task := range st.Tasks {
		if task.ID == "t-audit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("审计失败后任务应回滚保留：%+v", st.Tasks)
	}
	if ev := cleanupEvents(t, db); len(ev) != 1 {
		t.Fatalf("审计失败不得新增删除审计：%d", len(ev))
	}
	exec(`DROP TRIGGER fail_cleanup_events`)
	rec = postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":["t-audit"]`) {
		t.Fatalf("审计故障移除后重试应成功：code=%d body=%s", rec.Code, rec.Body.String())
	}
	if ev := cleanupEvents(t, db); len(ev) != 2 {
		t.Fatalf("应为 2 条删除审计（每次成功一条）：%d", len(ev))
	}
	if ver, err := db.VerifyAuditChain(); err != nil || !ver.OK {
		t.Fatalf("删除+审计同事务后哈希链应完整：%+v err=%v", ver, err)
	}

	// 3) dryRun 只读：即使保存必失败，也不触发保存、不报错，matched 正确。
	if err := db.Update(func(st *core.State) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "t-dry", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	exec(`CREATE TRIGGER fail_dry_save BEFORE INSERT ON settings BEGIN SELECT RAISE(ABORT,'dry-run must not save'); END`)
	rec = postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"matched":["t-dry"]`) {
		t.Fatalf("dryRun 应只读返回 200，不得触发保存：code=%d body=%s", rec.Code, rec.Body.String())
	}
	exec(`DROP TRIGGER fail_dry_save`)
	st, _ = db.Load()
	still := false
	for _, task := range st.Tasks {
		if task.ID == "t-dry" {
			still = true
		}
	}
	if !still {
		t.Fatal("dryRun 不得删除任务")
	}
}
