package api

// R3-V7 / C1 R3-V6 复审 §2–5：
//   C32 P1：合法归还租约（Lease.TaskID=债务ID、Debt.State=repaying、RestoreLeaseID 回指，无同 ID 任务）
//           被共享业务关系统一识别；健康原库缺件不误冻；坏新内容回滚到含合法归还租约的 pre 可解冻；
//           真孤儿/错误回指仍拒；普通任务租约不变。
//   C33 P2：recover 候选重开复用同一 VerifyBusinessRelations（在线/离线一致）。
// 仅临时 DB/httptest；不碰生产、不注入生产故障。

import (
	"encoding/json"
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

// r3v7StartRepay 走真实 /api/debts + /api/debts/repay-start 路径生成合法归还租约
// （与 TestRepayStartCreatesLease 相同契约：Lease.TaskID=Debt.ID，State=repaying，RestoreLeaseID）。
func r3v7StartRepay(t *testing.T, s *Server) (debtID, leaseID string) {
	t.Helper()
	debtID = addDebt(t, s, 5)
	code, body := post(t, s, "/api/debts/repay-start", map[string]any{"id": debtID})
	if code != 200 {
		t.Fatalf("repay-start: %d %v", code, body)
	}
	lease, _ := body["lease"].(map[string]any)
	if lease == nil || lease["taskId"] != debtID {
		t.Fatalf("repay lease contract unexpected: %v", body)
	}
	return debtID, lease["id"].(string)
}

func r3v7CopyBackup(t *testing.T, src, name string) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(filepath.Dir(src), name)
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

func r3v7HasLease(t *testing.T, s *Server, leaseID, taskID string) bool {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range st.Leases {
		if st.Leases[i].ID == leaseID && st.Leases[i].TaskID == taskID {
			return true
		}
	}
	return false
}

func r3v7RunQueuedRestore(t *testing.T, s *Server, name, targetID string) (r3v3Result, r3v3Result, error, int, int) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.SetRestorePreFreezeSyncHookForTest(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	defer store.SetRestorePreFreezeSyncHookForTest(nil)
	restoreCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/restore", map[string]any{"name": name})
		restoreCh <- r3v3Result{c, b}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("sync hook not reached")
	}
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v7_queued", "test", `{"x":1}`, "2026-12-18T22:00:00")
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)
	return <-restoreCh, <-approveCh, <-appendCh, 0, 0
}

// C32：合法归还租约的新内容通过核验；排队审批/审计各生效一次。
func TestR3V7_C32_LegalRepaymentLeaseNewContentAccepted(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	debtID, leaseID := r3v7StartRepay(t, s)
	targetID := r3v3CreatePending(t, s, "R3V7-C32-合法新内容-目标", map[string]int{"cpu": 1}, nil)
	validName, _ := r3v6PlainBackup(t, s)

	rr, ar, aerr, _, _ := r3v7RunQueuedRestore(t, s, validName, targetID)
	if rr.code != 200 || rr.body["ok"] != true {
		t.Fatalf("legal repayment lease new content should 200: %d %v", rr.code, rr.body)
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("should be unfrozen")
	}
	if ar.code != 200 {
		t.Fatalf("queued approve after legal repayment restore: %d %v", ar.code, ar.body)
	}
	if aerr != nil {
		t.Fatalf("queued AppendEvent after legal repayment restore: %v", aerr)
	}
	if got := r3v3TaskState(t, s, targetID); got.Status != core.TaskApproved {
		t.Fatalf("target should be approved: %+v", got)
	}
	if evs := recentEventsByKind(t, s, "r3v7_queued"); len(evs) != 1 {
		t.Fatalf("queued event should be once, got %d", len(evs))
	}
	if !r3v7HasLease(t, s, leaseID, debtID) {
		t.Fatalf("legal repayment lease missing after restore")
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["writesFrozen"] != false {
		t.Fatalf("health after legal repayment restore: %d %v", code, hb)
	}
}

// C32：健康原库含合法归还租约 + 请求缺件 → 正常 404，不得误冻；排队写照常一次。
func TestR3V7_C32_MissingFileHealthyOriginalWithRepaymentLease(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	debtID, leaseID := r3v7StartRepay(t, s)
	targetID := r3v3CreatePending(t, s, "R3V7-C32-缺件-目标", map[string]int{"cpu": 1}, nil)

	rr, ar, aerr, _, _ := r3v7RunQueuedRestore(t, s, "arbiter-20990101-000000.db", targetID)
	if rr.code != 404 || rr.body["error"] != "not_found" {
		t.Fatalf("missing file + healthy legal repayment lease should 404 not_found: %d %v", rr.code, rr.body)
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("healthy original must not stay frozen after missing file")
	}
	if ar.code != 200 || aerr != nil {
		t.Fatalf("queued writes after missing-file 404: approve=%d %v append=%v", ar.code, ar.body, aerr)
	}
	if got := r3v3TaskState(t, s, targetID); got.Status != core.TaskApproved {
		t.Fatalf("target should be approved: %+v", got)
	}
	if evs := recentEventsByKind(t, s, "r3v7_queued"); len(evs) != 1 {
		t.Fatalf("queued event should be once, got %d", len(evs))
	}
	if !r3v7HasLease(t, s, leaseID, debtID) {
		t.Fatalf("legal repayment lease should remain")
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["writesFrozen"] != false {
		t.Fatalf("health should be 200 after missing-file 404: %d %v", code, hb)
	}
}

// C32：坏新内容回滚到含合法归还租约的 pre → 回滚核验通过、解冻；不是 rollback_target 误冻。
func TestR3V7_C32_BadNewContentRollsBackToLegalPre(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	debtID, leaseID := r3v7StartRepay(t, s)
	_ = r3v3CreatePending(t, s, "R3V7-C32-坏内容-备份中", map[string]int{"cpu": 1}, nil)
	badName, badPath := r3v6PlainBackup(t, s)
	r3v6SQL(t, badPath, `UPDATE tasks SET data='{' WHERE rowid=(SELECT MIN(rowid) FROM tasks)`)
	targetID := r3v3CreatePending(t, s, "R3V7-C32-坏内容回滚-目标", map[string]int{"cpu": 1}, nil)

	rr, ar, aerr, _, _ := r3v7RunQueuedRestore(t, s, badName, targetID)
	if rr.code != 500 || rr.body["error"] != "restore_verification_failed" {
		t.Fatalf("bad new content should 500 restore_verification_failed: %d %v", rr.code, rr.body)
	}
	if rr.body["verifyPhase"] != "new_content" || rr.body["rolledBack"] != true || rr.body["writesFrozen"] != false {
		t.Fatalf("bad new content with legal pre should rollback verified/unfrozen: %v", rr.body)
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("legal pre rollback should unfreeze")
	}
	if ar.code != 200 || aerr != nil {
		t.Fatalf("queued writes after verified rollback to legal pre: approve=%d %v append=%v", ar.code, ar.body, aerr)
	}
	if got := r3v3TaskState(t, s, targetID); got.Status != core.TaskApproved {
		t.Fatalf("target should be approved: %+v", got)
	}
	if evs := recentEventsByKind(t, s, "r3v7_queued"); len(evs) != 1 {
		t.Fatalf("queued event should be once, got %d", len(evs))
	}
	if !r3v7HasLease(t, s, leaseID, debtID) {
		t.Fatalf("legal repayment lease should remain after rollback")
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["writesFrozen"] != false {
		t.Fatalf("health after legal-pre rollback: %d %v", code, hb)
	}
}

// C32：真孤儿/错误回指拒绝；普通任务/合法归还租约通过（共享关系表测）。
func TestR3V7_C32_BusinessRelationsTable(t *testing.T) {
	task := core.Task{ID: "task-1", Status: core.TaskPending}
	normalLease := core.Lease{ID: "lease-normal", TaskID: "task-1"}
	debts := []core.Debt{
		{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-repay"},
		{ID: "debt-2", State: "open", RestoreLeaseID: "lease-open"},
		{ID: "debt-3", State: core.DebtRepaying, RestoreLeaseID: "lease-other"},
	}
	legalRepay := core.Lease{ID: "lease-repay", TaskID: "debt-1"}
	badState := core.Lease{ID: "lease-open", TaskID: "debt-2"}
	badBackref := core.Lease{ID: "lease-badref", TaskID: "debt-3"}
	orphan := core.Lease{ID: "lease-orphan", TaskID: "debt-missing"}
	prefixLike := core.Lease{ID: "lease-prefix", TaskID: "debt-not-real"}
	cases := []struct {
		name   string
		leases []core.Lease
		debts  []core.Debt
		wantOK bool
	}{
		{"normal task lease", []core.Lease{normalLease}, nil, true},
		{"legal repayment lease", []core.Lease{legalRepay}, debts, true},
		{"repayment wrong state", []core.Lease{badState}, debts, false},
		{"repayment wrong restore backref", []core.Lease{badBackref}, debts, false},
		{"orphan no task/debt", []core.Lease{orphan}, debts, false},
		{"prefix-looking must not pass", []core.Lease{prefixLike}, debts, false},
		{"normal task + legal repayment mixed", []core.Lease{normalLease, legalRepay}, debts, true},
	}
	for _, c := range cases {
		st := &core.State{Tasks: []core.Task{task}, Leases: c.leases, Debts: c.debts, Resources: map[string]core.Resource{}}
		err := store.VerifyBusinessRelations(st)
		if c.wantOK && err != nil {
			t.Errorf("%s: expected OK, got %v", c.name, err)
		}
		if !c.wantOK && err == nil {
			t.Errorf("%s: expected rejection, got nil", c.name)
		}
	}
}

// C32：坏备份把债务状态改成 open → 归还租约成孤儿 → 新内容拒绝并回滚到合法 pre（不误冻）。
func TestR3V7_C32_OrphanBackupRejected(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	debtID, leaseID := r3v7StartRepay(t, s)
	_, goodPath := r3v6PlainBackup(t, s)
	badName := "arbiter-20261130-100101.db"
	badPath := r3v7CopyBackup(t, goodPath, badName)
	r3v6SQL(t, badPath, `UPDATE debts SET data = REPLACE(data, '"state":"repaying"', '"state":"open"') WHERE id=?`, debtID)
	targetID := r3v3CreatePending(t, s, "R3V7-C32-孤儿-目标", map[string]int{"cpu": 1}, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.SetRestorePreFreezeSyncHookForTest(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	defer store.SetRestorePreFreezeSyncHookForTest(nil)
	restoreCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/restore", map[string]any{"name": badName})
		restoreCh <- r3v3Result{c, b}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("sync hook not reached")
	}
	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_verification_failed" || rr.body["verifyPhase"] != "new_content" {
		t.Fatalf("orphan backup should be rejected as new_content: %d %v", rr.code, rr.body)
	}
	if rr.body["rolledBack"] != true || rr.body["writesFrozen"] != false {
		t.Fatalf("orphan new content should roll back to legal pre and unfreeze: %v", rr.body)
	}
	if !r3v7HasLease(t, s, leaseID, debtID) {
		t.Fatalf("legal repayment lease should remain after rollback")
	}
	if got := r3v3TaskState(t, s, targetID); got.Status != core.TaskPending {
		t.Fatalf("target should stay pending (no queued write): %+v", got)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["writesFrozen"] != false {
		t.Fatalf("health after orphan rejection + legal rollback: %d %v", code, hb)
	}
}

// C33：recover 候选重开复用同一业务关系检查：合法归还租约候选通过，孤儿候选拒绝。
func TestR3V7_C33_RecoverSharedBusinessRelations(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	_ = r3v3CreatePending(t, s, "R3V7-C33-任务", map[string]int{"cpu": 1}, nil)
	debtID, _ := r3v7StartRepay(t, s)
	_, srcPath := r3v6PlainBackup(t, s)

	workOK := filepath.Join(t.TempDir(), "work-ok")
	res, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: workOK})
	if err != nil {
		t.Fatalf("recover legal repayment lease candidate should succeed: %v", err)
	}
	if !res.IntegrityOK || !res.AuditOK || !res.ReopenOK {
		t.Fatalf("legal candidate verification incomplete: %+v", res)
	}
	// 候选库内合法归还租约仍在（共享关系检查通过）。
	if db, err := store.Open(res.Out); err != nil {
		t.Fatalf("open legal candidate: %v", err)
	} else {
		st, lerr := db.Load()
		_ = db.Close()
		if lerr != nil {
			t.Fatalf("load legal candidate: %v", lerr)
		}
		found := false
		for i := range st.Leases {
			if st.Leases[i].TaskID == debtID {
				found = true
			}
		}
		if !found {
			t.Fatalf("legal repayment lease missing in candidate")
		}
	}
	// 孤儿样本：把备份中债务状态改为 open（同 ID 不再构成合法归还租约）。
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, filepath.Base(srcPath))
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r3v6SQL(t, badPath, `UPDATE debts SET data = REPLACE(data, '"state":"repaying"', '"state":"open"') WHERE id=?`, debtID)
	badHash := r3v6SHA(t, badPath)
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: badPath, WorkDir: filepath.Join(t.TempDir(), "work-bad")}); err == nil {
		t.Fatalf("orphan candidate must be rejected (shared VerifyBusinessRelations)")
	}
	if r3v6SHA(t, badPath) != badHash {
		t.Fatalf("orphan source changed by failed recover")
	}
}

// 保证 errors 包在需要时被使用（防止以后删断言后编译失败）；当前仅用于类型断言。
var _ = errors.Is

// C34：核验失败→回滚通过→最终解除失败时，最后一份故障记录合并最初核验失败与解除失败；
// recover 探针用唯一 probeId（排除继承旧探针）。
func TestR3V7_C34_MergedFaultAndUniqueProbe(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	_ = r3v3CreatePending(t, s, "R3V7-C34-故障-备份中", map[string]int{"cpu": 1}, nil)
	badName, badPath := r3v6PlainBackup(t, s)
	r3v6SQL(t, badPath, `UPDATE tasks SET data='{' WHERE rowid=(SELECT MIN(rowid) FROM tasks)`)
	store.SetFreezeMarkerRemoveFailHookForTest(errors.New("注入：解除时删除哨兵失败"))
	defer store.SetFreezeMarkerRemoveFailHookForTest(nil)
	code, body := post(t, s, "/api/restore", map[string]any{"name": badName})
	if code != 500 || body["error"] != "restore_failed" {
		t.Fatalf("verify failure + unfreeze failure should 500 restore_failed: %d %v", code, body)
	}
	if body["verifyPhase"] != "new_content" || body["writesFrozen"] != true {
		t.Fatalf("response should include verifyPhase/writesFrozen: %v", body)
	}
	raw, err := os.ReadFile(s.Store.Path() + ".restore-failure.json")
	if err != nil {
		t.Fatalf("fault record missing: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("fault record json: %v", err)
	}
	recDetail, _ := rec["detail"].(map[string]any)
	if recDetail == nil || recDetail["phase"] != "unfreeze_failed" || recDetail["endFreezeError"] == "" {
		t.Fatalf("fault record should record final unfreeze failure: %v", rec)
	}
	ff, _ := recDetail["firstFailure"].(map[string]any)
	if ff == nil || ff["phase"] != "new_content" || ff["error"] == "" || ff["rolledBack"] != true {
		t.Fatalf("fault record must merge first verification failure: %v", rec)
	}
	store.SetFreezeMarkerRemoveFailHookForTest(nil)
	_ = s.Store.ClearWriteFreeze()

	// 唯一探针：同一合法备份连续两次 recover → probeId 非空且不相同；候选事件含本次 probeId。
	s2 := newTestServer(t, reservedState(), goodProbe())
	_ = r3v3CreatePending(t, s2, "R3V7-C34-探针", map[string]int{"cpu": 1}, nil)
	_, src := r3v6PlainBackup(t, s2)
	r1, err := backup.RecoverIsolated(backup.RecoverOptions{From: src, WorkDir: filepath.Join(t.TempDir(), "p1")})
	if err != nil {
		t.Fatalf("recover1: %v", err)
	}
	r2, err := backup.RecoverIsolated(backup.RecoverOptions{From: src, WorkDir: filepath.Join(t.TempDir(), "p2")})
	if err != nil {
		t.Fatalf("recover2: %v", err)
	}
	if r1.ProbeID == "" || r2.ProbeID == "" || r1.ProbeID == r2.ProbeID {
		t.Fatalf("probeId must be nonempty and unique: %q vs %q", r1.ProbeID, r2.ProbeID)
	}
	db, err := store.Open(r1.Out)
	if err != nil {
		t.Fatalf("open probe candidate: %v", err)
	}
	defer db.Close()
	evs, err := db.RecentEvents(200)
	if err != nil {
		t.Fatalf("read probe events: %v", err)
	}
	foundExact := false
	for _, e := range evs {
		if e.Kind == "recovery_probe" && strings.Contains(e.Detail, `"probeId":"`+r1.ProbeID+`"`) {
			foundExact = true
		}
		if e.Kind == "recovery_probe" && strings.Contains(e.Detail, `"probeId":"`+r2.ProbeID+`"`) {
			t.Fatalf("candidate1 must not contain candidate2 probeId")
		}
	}
	if !foundExact {
		t.Fatalf("probeId %s not found in candidate events", r1.ProbeID)
	}
}

// C35：源在 data/backups 下时，work-dir 不得落在数据根其他子目录；数据根外可运行。
func TestR3V7_C35_DataRootProtection(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	_ = r3v3CreatePending(t, s, "R3V7-C35-数据根", map[string]int{"cpu": 1}, nil)
	_, src := r3v6PlainBackup(t, s)
	dataRoot := filepath.Dir(filepath.Dir(src)) // <data>/backups/<file>
	if !strings.EqualFold(filepath.Base(filepath.Dir(src)), "backups") {
		t.Fatalf("unexpected backup dir: %s", src)
	}
	siblingWork := filepath.Join(dataRoot, "other-work")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: src, WorkDir: siblingWork}); err == nil {
		t.Fatalf("work-dir inside data root (sibling of backups) must be rejected")
	}
	if _, err := os.Stat(siblingWork); err == nil {
		t.Fatalf("sibling work-dir must not be created")
	}
	outsideWork := filepath.Join(t.TempDir(), "outside-work")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: src, WorkDir: outsideWork}); err != nil {
		t.Fatalf("work-dir outside data root should succeed: %v", err)
	}
	// 源在 backups 的更深子目录时也要保护数据根（C35 verifier 反例）。
	nestedDir := filepath.Join(dataRoot, "backups", "sub")
	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	nestedSrc := filepath.Join(nestedDir, filepath.Base(src))
	if err := os.WriteFile(nestedSrc, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	nestedWork := filepath.Join(dataRoot, "other-work-nested")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: nestedSrc, WorkDir: nestedWork}); err == nil {
		t.Fatalf("work-dir inside data root must be rejected for source under backups/sub too")
	}
	if _, err := os.Stat(nestedWork); err == nil {
		t.Fatalf("nested work-dir must not be created")
	}
}

// C36：冻结 health 区分连接可应答与业务状态可读；坏 settings 时 stateDecodable=false 且说明非空。
func TestR3V7_C36_HealthReadabilityWording(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	if err := s.Store.FreezeWrites("C36 测试"); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	code, hb := get(t, s, "/api/health")
	if code != 503 || hb["writesFrozen"] != true {
		t.Fatalf("frozen health should be 503: %d %v", code, hb)
	}
	if hb["stateReadable"] != true || hb["stateDecodable"] != true {
		t.Fatalf("healthy frozen DB should be stateReadable/stateDecodable true: %v", hb)
	}
	detail, _ := hb["detail"].(string)
	if detail == "" || !strings.Contains(detail, "连接可应答") || !strings.Contains(detail, "业务状态可读") {
		t.Fatalf("frozen detail should distinguish connection vs business state: %q", detail)
	}
	// 破坏业务 JSON：连接仍可应答（SELECT 1），但 Load 失败 → stateDecodable=false。
	r3v6SQL(t, s.Store.Path(), `UPDATE settings SET data='{' WHERE id=1`)
	code, hb = get(t, s, "/api/health")
	if code != 503 || hb["writesFrozen"] != true {
		t.Fatalf("frozen health should remain 503: %d %v", code, hb)
	}
	if hb["stateReadable"] != true || hb["stateDecodable"] != false {
		t.Fatalf("bad settings should be readable connection but not decodable: %v", hb)
	}
	detail, _ = hb["detail"].(string)
	if detail == "" || !strings.Contains(detail, "连接可应答") || !strings.Contains(detail, "业务状态不可读") {
		t.Fatalf("bad business state detail should say not readable: %q", detail)
	}
	_ = s.Store.ClearWriteFreeze()
}

type r3v7RestartStub struct{ protected bool }

func (s r3v7RestartStub) RestartProtected() bool { return s.protected }

// C36 readable=false 时至多说明“连接不可应答”，不能仍写“连接可应答”。
func TestR3V7_C36_HealthReadableFalseWording(t *testing.T) {
	d := freezeHealthDetail(r3v7RestartStub{protected: true}, false, false)
	if d == "" || strings.Contains(d, "连接可应答") || !strings.Contains(d, "连接不可应答") {
		t.Fatalf("readable=false detail must not claim responsive: %q", d)
	}
	d2 := freezeHealthDetail(r3v7RestartStub{protected: true}, true, false)
	if strings.Contains(d2, "连接不可应答") || !strings.Contains(d2, "业务状态不可读") {
		t.Fatalf("readable=true unreadable detail wrong: %q", d2)
	}
}
