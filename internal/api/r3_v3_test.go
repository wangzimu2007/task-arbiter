package api

// R3-V3 定向回归（C10 恢复原子性/回滚窗口 + C11 批准一致性/重批）。
// 仅使用临时 DB/httptest/假时钟/测试钩子，不碰生产。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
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

// ---- C12/C13/C14：单桌面/零容量/混合让路 ----

func TestR3V3_C12_SingleDesktopForeground(t *testing.T) {
	st := &core.State{
		Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 2}, "network": {Capacity: 1}},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
	}
	s := newTestServer(t, st, goodProbe())
	r3fixAway(s)

	// 新配置 foreground>1 直接拒绝。
	if code, body := post(t, s, "/api/resources", map[string]any{"resources": map[string]any{
		"cpu": map[string]any{"capacity": 2}, "foreground": map[string]any{"capacity": 2},
	}}); code != 400 {
		t.Fatalf("foreground=2 应 400 拒绝：%d %v", code, body)
	}
	// 旧库/导入值 foreground=2：读回 effective=1，实际也按 1 排他。
	_, r := getDesktop(t, s, "/api/resources")
	eff := r["effective"].(map[string]any)
	if eff["foreground"] != float64(1) {
		t.Fatalf("legacy foreground=2 的 effective 应为 1：%v", eff)
	}
	mk := func(title string) string {
		code, body := post(t, s, "/api/tasks", map[string]any{"title": title, "kind": "file", "resources": map[string]int{"foreground": 1}, "durationMin": 10, "manual": true})
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	id1, id2 := mk("C12-前台1"), mk("C12-前台2")
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id1, "ttlMin": 10}); code != 200 {
		t.Fatalf("first foreground acquire: %d %v", code, body)
	}
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id2, "ttlMin": 10}); code == 200 {
		t.Fatalf("单活动桌面下第二个前台任务不得同时获租：%d %v", code, body)
	}
	_, stBody := getDesktop(t, s, "/api/state")
	leases := stBody["leases"].([]any)
	if len(leases) != 1 {
		t.Fatalf("foreground 租约应只有 1 个：%v", leases)
	}
	slots := stBody["slots"].(map[string]any)
	fg := slots["foreground"].(map[string]any)
	if fg["capacity"] != float64(1) || fg["used"] != float64(1) {
		t.Fatalf("state.slots.foreground 应为 cap1/used1：%v", fg)
	}
}

func TestR3V3_C13_NetworkZeroDisablesAndEffective(t *testing.T) {
	st := &core.State{
		Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
	}
	s := newTestServer(t, st, goodProbe())
	r3fixAway(s)

	code, body := post(t, s, "/api/resources", map[string]any{"resources": map[string]any{
		"cpu": map[string]any{"capacity": 2}, "gpu": map[string]any{"capacity": 1},
		"foreground": map[string]any{"capacity": 1}, "network": map[string]any{"capacity": 0},
	}})
	if code != 200 {
		t.Fatalf("网络显式 0 配置：%d %v", code, body)
	}
	eff := body["effective"].(map[string]any)
	if eff["network"] != float64(0) {
		t.Fatalf("network 显式 0 的 effective 应为 0：%v", eff)
	}
	// 审计与状态同事务（resources_updated 带 before/after/effective）。
	evs := recentEventsByKind(t, s, "resources_updated")
	if len(evs) == 0 {
		t.Fatal("缺 resources_updated 审计")
	}
	if ev, ok := evs[0].Fields["effective"].(map[string]any); !ok || ev["network"] != float64(0) {
		t.Fatalf("审计 effective 应含 network=0：%v", evs[0].Fields)
	}

	id := r3v3CreatePending(t, s, "C13-网络任务", map[string]int{"network": 1}, map[string]any{"durationMin": 30})
	// 自由时段：网络任务自动 approved；network=0 应直接禁用拒绝。
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 10}); code != 409 || body["disabled"] != true {
		t.Fatalf("network=0 时应 409 disabled：%d %v", code, body)
	}
	// 重新配置 network=1 后同一任务可领取。
	code, body = post(t, s, "/api/resources", map[string]any{"resources": map[string]any{
		"cpu": map[string]any{"capacity": 2}, "gpu": map[string]any{"capacity": 1},
		"foreground": map[string]any{"capacity": 1}, "network": map[string]any{"capacity": 1},
	}})
	if code != 200 || body["effective"].(map[string]any)["network"] != float64(1) {
		t.Fatalf("恢复 network=1：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 10}); code != 200 {
		t.Fatalf("network=1 后应可领取：%d %v", code, body)
	}

	// 未配置 network（旧库）：兼容按 1；/api/resources 的 effective 显示 1。
	st2 := &core.State{
		Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "foreground": {Capacity: 1}},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
	}
	s2 := newTestServer(t, st2, goodProbe())
	r3fixAway(s2)
	_, r2 := getDesktop(t, s2, "/api/resources")
	if r2["effective"].(map[string]any)["network"] != float64(1) {
		t.Fatalf("未配置 network 的 effective 应兼容为 1：%v", r2["effective"])
	}
	id2 := r3v3CreatePending(t, s2, "C13-未配置网络", map[string]int{"network": 1}, map[string]any{"durationMin": 30})
	if code, body := post(t, s2, "/api/acquire", map[string]any{"id": id2, "ttlMin": 10}); code != 200 {
		t.Fatalf("未配置 network 旧行为应可领取：%d %v", code, body)
	}
}

func TestR3V3_C14_MixedOverCapacityNoYield(t *testing.T) {
	st := &core.State{
		Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
	}
	s := newTestServer(t, st, goodProbe())
	// 可让路的网络持有者（P1；请求者 P0）。
	code, hb := post(t, s, "/api/tasks", map[string]any{
		"title": "C14-网络持有者", "kind": "file", "resources": map[string]int{"network": 1}, "durationMin": 30, "priority": "P1", "manual": true,
	})
	if code != 200 {
		t.Fatalf("holder create: %d %v", code, hb)
	}
	holderID := hb["task"].(map[string]any)["id"].(string)
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": holderID, "ttlMin": 20}); code != 200 {
		t.Fatalf("holder acquire: %d %v", code, body)
	}
	// 请求者：CPU3 > 总容量 2，同时网络短缺；应先判硬约束 → 无任何让路标记。
	reqID := r3v3CreatePending(t, s, "C14-混合超额", map[string]int{"cpu": 3, "network": 1}, map[string]any{"priority": "P0"})
	code, body := post(t, s, "/api/acquire", map[string]any{"id": reqID, "ttlMin": 10})
	if code != 409 || body["error"] != "resource_busy" || body["overCapacity"] != true {
		t.Fatalf("混合超总量应 409 overCapacity：%d %v", code, body)
	}
	if _, has := body["holders"]; has {
		t.Fatalf("硬约束拒绝不应带 holders：%v", body)
	}
	if d, _ := body["detail"].(string); !strings.Contains(d, "CPU 需求 3 份 > 总容量 2 份") {
		t.Fatalf("应解释 CPU 超总量：%v", body["detail"])
	}
	_, stBody := getDesktop(t, s, "/api/state")
	for _, x := range stBody["leases"].([]any) {
		m := x.(map[string]any)
		if m["taskId"] == holderID && m["yieldRequested"] != nil {
			t.Fatalf("混合超额不得向网络持有者写 yieldRequested：%v", m)
		}
	}
	if n := len(stBody["leases"].([]any)); n != 1 {
		t.Fatalf("只应有原网络租约 1 个，实际 %d", n)
	}
}

// ---- C15：标题签到跨入口统一（默认关；兼容开启保留） ----

func TestR3V3_C15_SigninTitleCompatYieldAndScoring(t *testing.T) {
	titleOnly := core.Task{Kind: "file", Title: "每日签到"}
	if core.IsSigninTask(&titleOnly, false) || !core.IsSigninTask(&titleOnly, true) {
		t.Fatalf("core.IsSigninTask 默认应不认标题、兼容开启才认")
	}
	if !core.IsYieldableWith(&titleOnly, false) || core.IsYieldableWith(&titleOnly, true) {
		t.Fatalf("让路资格：默认标题不授权；兼容开启时标题签到不可让路")
	}
	if s, _ := priority.Score(titleOnly, priority.Context{}); s != 0 {
		t.Fatalf("默认标题签到不应加分，实际 %d", s)
	}
	if s, _ := priority.Score(titleOnly, priority.Context{SigninTitleCompat: true}); s != 50 {
		t.Fatalf("兼容开启标题签到应 +50，实际 %d", s)
	}

	mkServer := func(compat bool) *Server {
		st := &core.State{
			Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
		}
		s := newTestServer(t, st, goodProbe())
		if compat {
			if code, body := post(t, s, "/api/settings", map[string]any{"signinTitleCompat": true}); code != 200 {
				t.Fatalf("enable compat: %d %v", code, body)
			}
		}
		return s
	}
	scenario := func(t *testing.T, compat bool) (int, map[string]any, map[string]any) {
		t.Helper()
		s := mkServer(compat)
		// 持有者：普通 GPU 任务，仅标题含“签到”、P3、非手动。
		code, hb := post(t, s, "/api/tasks", map[string]any{
			"title": "签到保留任务", "kind": "file", "resources": map[string]int{"gpu": 1}, "durationMin": 30, "priority": "P3",
		})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		holderID := hb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": holderID, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire (compat=%v): %d %v", compat, code, body)
		}
		// 请求者 P0 要同一 GPU；默认应可要求让路；兼容开启时持有者按签到不可让路。
		rid := r3v3CreatePending(t, s, "C15-请求者", map[string]int{"gpu": 1}, map[string]any{"priority": "P0"})
		code, body := post(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
		_, stBody := getDesktop(t, s, "/api/state")
		var holderLease map[string]any
		for _, x := range stBody["leases"].([]any) {
			m := x.(map[string]any)
			if m["taskId"] == holderID {
				holderLease = m
			}
		}
		if holderLease == nil {
			t.Fatalf("holder lease missing (compat=%v)", compat)
		}
		return code, body, holderLease
	}

	code, body, lease := scenario(t, false)
	if code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("默认关闭兼容：标题签到持有者应可被要求让路（409 yield_requested），实际 %d %v", code, body)
	}
	if lease["yieldRequested"] == nil {
		t.Fatalf("默认关闭兼容：应写 yieldRequested：%v", lease)
	}
	code, body, lease = scenario(t, true)
	if code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("兼容开启：标题签到持有者不可让路（409 blocked_by_non_yieldable），实际 %d %v", code, body)
	}
	if lease["yieldRequested"] != nil {
		t.Fatalf("兼容开启：不应写 yieldRequested：%v", lease)
	}
}

// ---- C16：C3 剩余披露（普通/网络 409、holders、byTitle、state） ----

func TestR3V3_C16_External409AndStateNoRawTitles(t *testing.T) {
	const marker = "R3V3-MARKER-标题-C:/Users/R3V3/secret.docx --token R3V3-ARG"
	mkState := func() *core.State {
		return &core.State{
			Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
		}
	}
	// 1) 普通不可让路冲突：外部 409 的 holders/detail 不得含原文；桌面保留 holders 标题。
	t.Run("ordinary_blocked", func(t *testing.T) {
		run := func(desktop bool) (int, map[string]any, string) {
			s := newTestServer(t, mkState(), goodProbe())
			code, hb := post(t, s, "/api/tasks", map[string]any{
				"title": marker, "kind": "file", "resources": map[string]int{"gpu": 1}, "durationMin": 30, "priority": "P1", "manual": true,
			})
			if code != 200 {
				t.Fatalf("holder create: %d %v", code, hb)
			}
			hid := hb["task"].(map[string]any)["id"].(string)
			if code, body := post(t, s, "/api/acquire", map[string]any{"id": hid, "ttlMin": 20}); code != 200 {
				t.Fatalf("holder acquire: %d %v", code, body)
			}
			rid := r3v3CreatePending(t, s, "C16-请求者", map[string]int{"gpu": 1}, map[string]any{"priority": "P0"})
			var c int
			var b map[string]any
			if desktop {
				c, b = post(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
			} else {
				c, b = postAgent(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
			}
			raw, _ := json.Marshal(b)
			return c, b, string(raw)
		}
		ec, eb, eraw := run(false)
		if ec != 409 || eb["error"] != "blocked_by_non_yieldable" {
			t.Fatalf("external blocked: %d %v", ec, eb)
		}
		if strings.Contains(eraw, marker) || strings.Contains(eraw, "R3V3-MARKER") {
			t.Fatalf("外部 409 不得含原文标题（含别名/拼接）：%s", eraw)
		}
		holders := eb["holders"].([]any)
		if h := holders[0].(map[string]any); h["title"] != "[redacted]" {
			t.Fatalf("外部 holders.title 应脱敏：%v", h)
		}
		if d, _ := eb["detail"].(string); strings.Contains(d, "R3V3") {
			t.Fatalf("外部 detail 不得拼接标题：%v", eb["detail"])
		}
		dc, db, draw := run(true)
		if dc != 409 || db["error"] != "blocked_by_non_yieldable" {
			t.Fatalf("desktop blocked: %d %v", dc, db)
		}
		if !strings.Contains(draw, marker) {
			t.Fatalf("受信桌面应保留标题展示（holders）：%s", draw)
		}
	})

	// 2) 让路请求：外部 409 的 holders/blockers/byTitle 全脱敏；state 的 leases.yieldRequested.byTitle
	//    也不得泄漏；桌面保留原文。
	t.Run("yield_and_state_byTitle", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		code, hb := post(t, s, "/api/tasks", map[string]any{
			"title": marker, "kind": "file", "resources": map[string]int{"gpu": 1}, "durationMin": 30, "priority": "P2",
		})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		hid := hb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": hid, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire: %d %v", code, body)
		}
		rid := r3v3CreatePending(t, s, "C16-让路请求者", map[string]int{"gpu": 1}, map[string]any{"priority": "P0"})
		code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
		if code != 409 || body["error"] != "yield_requested" {
			t.Fatalf("external yield: %d %v", code, body)
		}
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "R3V3-MARKER") {
			t.Fatalf("外部 yield 409 不得含原文标题：%s", raw)
		}
		hs := body["holders"].([]any)
		if h := hs[0].(map[string]any); h["title"] != "[redacted]" {
			t.Fatalf("外部 yield holders.title 应脱敏：%v", h)
		}
		if h := hs[0].(map[string]any); h["byTitle"] != nil {
			t.Fatalf("外部 yield holders 不应出现 byTitle：%v", h)
		}
		// state 外部：leases[].yieldRequested.byTitle 必须脱敏；桌面完整。
		_, ext := get(t, s, "/api/state")
		lease := ext["leases"].([]any)[0].(map[string]any)
		yr, _ := lease["yieldRequested"].(map[string]any)
		if yr == nil || yr["byTitle"] != "[redacted]" {
			t.Fatalf("外部 state leases.yieldRequested.byTitle 应脱敏：%v", lease["yieldRequested"])
		}
		_, desk := getDesktop(t, s, "/api/state")
		dlease := desk["leases"].([]any)[0].(map[string]any)
		dyr, _ := dlease["yieldRequested"].(map[string]any)
		if dyr == nil || dyr["byTitle"] != "C16-让路请求者" {
			t.Fatalf("受信桌面 state 应保留 yieldRequested.byTitle：%v", dlease["yieldRequested"])
		}
	})

	// 3) 网络冲突：外部 holders/title 与 detail 不得含原文。
	t.Run("network_conflict", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		code, hb := post(t, s, "/api/tasks", map[string]any{
			"title": marker, "kind": "file", "resources": map[string]int{"network": 1}, "durationMin": 30, "priority": "P1", "manual": true, "networkClass": "stream",
		})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		hid := hb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": hid, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire: %d %v", code, body)
		}
		rid := r3v3CreatePending(t, s, "C16-网络请求者", map[string]int{"network": 1}, map[string]any{"priority": "P0", "networkClass": "stream"})
		code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
		if code != 409 {
			t.Fatalf("network conflict should 409: %d %v", code, body)
		}
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "R3V3-MARKER") {
			t.Fatalf("外部网络 409 不得含原文标题：%s", raw)
		}
	})
}

// ---- C19：release 不匹配契约 ----

func TestR3V3_C19_ReleaseMismatch(t *testing.T) {
	st := &core.State{
		Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
	}
	s := newTestServer(t, st, goodProbe())
	mk := func(title string) string {
		code, body := post(t, s, "/api/tasks", map[string]any{"title": title, "kind": "file", "resources": map[string]int{"cpu": 1}, "durationMin": 30, "manual": true})
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	a, b := mk("C19-任务A"), mk("C19-任务B")
	code, ab := post(t, s, "/api/acquire", map[string]any{"id": a, "ttlMin": 20})
	if code != 200 {
		t.Fatalf("acquire A: %d %v", code, ab)
	}
	leaseA := ab["lease"].(map[string]any)["id"].(string)

	// 用 leaseA + taskId B（不匹配）：保持 R1 幂等契约 → 200 released:null，且 A 的租约仍在；
	// 调用方必须核对 released（不能把 200 当成已释放）。不引入 409 lease_mismatch（会破坏
	// TestR1_02_ReleaseRound/conflicting_pair 的已关闭契约）。
	code, body := post(t, s, "/api/release", map[string]any{"taskId": b, "leaseId": leaseA, "result": "ok"})
	if code != 200 || body["released"] != nil {
		t.Fatalf("不匹配 release 应幂等 200 released:null：%d %v", code, body)
	}
	_, sb := getDesktop(t, s, "/api/state")
	if n := len(sb["leases"].([]any)); n != 1 {
		t.Fatalf("不匹配 release 不应释放租约：leases=%d", n)
	}
	// 正确组合释放 A：200 released=taskA，租约清空。
	code, body = post(t, s, "/api/release", map[string]any{"taskId": a, "leaseId": leaseA, "result": "ok"})
	if code != 200 || body["released"] != a {
		t.Fatalf("正确释放应 200 released=%s：%d %v", a, code, body)
	}
	_, sb = getDesktop(t, s, "/api/state")
	if n := len(sb["leases"].([]any)); n != 0 {
		t.Fatalf("释放后租约应清空：%d", n)
	}
	// 完全不存在的租约：v1 幂等 200 released:null 保留。
	code, body = post(t, s, "/api/release", map[string]any{"taskId": "task-nope", "leaseId": "lease-nope", "result": "ok"})
	if code != 200 || body["released"] != nil {
		t.Fatalf("不存在租约应幂等 200 released:null：%d %v", code, body)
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
	code, stBody := getDesktop(t, s, "/api/state")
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

