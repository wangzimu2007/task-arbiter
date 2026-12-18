package api

// R3-V6 / C1 R3-V5 复审 §2 P1/P2：
//   C26 解冻前核验：坏 JSON/坏审计链新内容 → 受控回滚并核验后解冻、排队写各生效一次；
//       坏回滚目标 → 留冻、排队写全拒、显示阶段；
//   C27 recover 独占工作目录/文件身份/完整性：合法默认位置、重复/越界/out 与暂存重合、
//       同名异源不截断、原件摘要前后不变、关键内容（标题）校验、坏源失败保留现场；
//   C28 mode=memory 按明确打开写法判定：磁盘目录名含 mode=memory 仍写哨兵/拒绝启动；真正内存库不落文件。
// 仅临时 DB/httptest/注入钩子；不碰生产、不注入生产故障。

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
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

// r3v6PlainBackup 生成当前 schema 的明文备份副本（arbiter-20261130-100100.db），返回名称/路径。
func r3v6PlainBackup(t *testing.T, s *Server) (name, path string) {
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
	dst := filepath.Join(filepath.Dir(src), "arbiter-20261130-100100.db")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Base(dst), dst
}

func r3v6SQL(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=10000`); err != nil {
		t.Fatalf("busy_timeout: %v", err)
	}
	// 服务连接可能短暂持有锁（CI -race 下更明显）：遇 SQLITE_BUSY 重试，不把测试夹具环境抖动当失败。
	var lastErr error
	for i := 0; i < 40; i++ {
		if _, err := db.Exec(query, args...); err == nil {
			return
		} else {
			lastErr = err
			if !strings.Contains(strings.ToLower(err.Error()), "locked") && !strings.Contains(strings.ToLower(err.Error()), "busy") {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("sql %q: %v", query, lastErr)
}

func r3v6SHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256HexTest(raw)
}

func sha256HexTest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// C26：新内容坏 JSON → 受控回滚到 pre（核验通过）→ 解冻；排队审批/审计各生效一次。
func TestR3V6_C26_BadJSONNewContentRollsBackVerified(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V6-C26-坏JSON-备份中", map[string]int{"cpu": 1}, nil)
	badName, badPath := r3v6PlainBackup(t, s)
	r3v6SQL(t, badPath, `UPDATE tasks SET data='{' WHERE rowid=(SELECT MIN(rowid) FROM tasks)`)
	targetID := r3v3CreatePending(t, s, "R3V6-C26-坏JSON-目标", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID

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
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v6_after_verified_rollback", "test", `{"x":1}`, "2026-11-30T10:00:00")
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)

	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_verification_failed" {
		t.Fatalf("bad new content should 500 restore_verification_failed: %d %v", rr.code, rr.body)
	}
	if rr.body["verifyPhase"] != "new_content" || rr.body["rolledBack"] != true || rr.body["writesFrozen"] != false {
		t.Fatalf("bad new content + verified rollback should phase=new_content rolledBack=true writesFrozen=false: %v", rr.body)
	}
	ar := <-approveCh
	if ar.code != 200 {
		t.Fatalf("queued approve should succeed once after verified rollback: %d %v", ar.code, ar.body)
	}
	if err := <-appendCh; err != nil {
		t.Fatalf("queued AppendEvent should succeed once after verified rollback: %v", err)
	}
	got := r3v3TaskState(t, s, targetID)
	if got.Status != core.TaskApproved {
		t.Fatalf("queued approval should persist after verified rollback: %+v", got)
	}
	evs := recentEventsByKind(t, s, "r3v6_after_verified_rollback")
	if len(evs) != 1 {
		t.Fatalf("queued event should be appended once, got %d", len(evs))
	}
	if !r3v5HasEvent(t, s, "backup_restore_verification_failed") {
		t.Fatalf("verification failure audit event missing")
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("should be unfrozen after verified rollback")
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["ok"] != true {
		t.Fatalf("health should be 200 after verified rollback: %d %v", code, hb)
	}
	if res, err := s.Store.VerifyAuditChain(); err != nil || !res.OK {
		t.Fatalf("audit chain should verify: %v %+v", err, res)
	}
}

// C26：新内容坏审计链 → 受控回滚并核验 → 解冻；排队写各一次。
func TestR3V6_C26_BadAuditChainNewContentRollsBackVerified(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V6-C26-坏链-备份中", map[string]int{"cpu": 1}, nil)
	if err := s.Store.AppendEvent("r3v6_pre_event", "test", `{"pre":true}`, "2026-11-30T10:00:00"); err != nil {
		t.Fatal(err)
	}
	badName, badPath := r3v6PlainBackup(t, s)
	r3v6SQL(t, badPath, `UPDATE events SET event_hash='deadbeef' WHERE id=(SELECT MAX(id) FROM events)`)
	targetID := r3v3CreatePending(t, s, "R3V6-C26-坏链-目标", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID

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
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v6_bad_chain_after", "test", `{"x":1}`, "2026-11-30T10:00:00")
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_verification_failed" || rr.body["verifyPhase"] != "new_content" || rr.body["rolledBack"] != true || rr.body["writesFrozen"] != false {
		t.Fatalf("bad audit chain should verify-fail then rollback verified: %d %v", rr.code, rr.body)
	}
	if ar := <-approveCh; ar.code != 200 {
		t.Fatalf("queued approve after verified rollback: %d %v", ar.code, ar.body)
	}
	if err := <-appendCh; err != nil {
		t.Fatalf("queued AppendEvent after verified rollback: %v", err)
	}
	if evs := recentEventsByKind(t, s, "r3v6_bad_chain_after"); len(evs) != 1 {
		t.Fatalf("queued event should be once, got %d", len(evs))
	}
	if res, err := s.Store.VerifyAuditChain(); err != nil || !res.OK {
		t.Fatalf("audit chain should verify after rollback: %v %+v", err, res)
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("should be unfrozen")
	}
}

// C26：新内容坏 + 回滚目标（pre）也坏 → 回滚目标核验失败，保持冻结；排队写全拒。
func TestR3V6_C26_BadRollbackTargetStaysFrozen(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V6-C26-坏回滚-备份中", map[string]int{"cpu": 1}, nil)
	badName, badPath := r3v6PlainBackup(t, s)
	r3v6SQL(t, badPath, `UPDATE tasks SET data='{' WHERE rowid=(SELECT MIN(rowid) FROM tasks)`)
	targetID := r3v3CreatePending(t, s, "R3V6-C26-坏回滚-目标", map[string]int{"cpu": 1}, nil)
	// 主库也被破坏：pre-restore 快照（回滚目标）将包含坏 JSON。
	r3v6SQL(t, s.Store.Path(), `UPDATE tasks SET data='{' WHERE id=?`, backupTaskID)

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
	approveCh := make(chan r3v3Result, 1)
	go func() {
		c, b := post(t, s, "/api/approve", map[string]any{"id": targetID, "ttlMin": 5})
		approveCh <- r3v3Result{c, b}
	}()
	appendCh := make(chan error, 1)
	go func() {
		appendCh <- s.Store.AppendEvent("r3v6_bad_rollback_queued", "test", `{"x":1}`, "2026-11-30T10:00:00")
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)
	rr := <-restoreCh
	if rr.code != 500 || rr.body["error"] != "restore_verification_failed" {
		t.Fatalf("bad rollback target should 500 restore_verification_failed: %d %v", rr.code, rr.body)
	}
	if rr.body["verifyPhase"] != "rollback_target" || rr.body["writesFrozen"] != true || rr.body["rolledBack"] != true || rr.body["restartProtected"] != true {
		t.Fatalf("bad rollback target should stay frozen with phase=rollback_target: %v", rr.body)
	}
	ar := <-approveCh
	if ar.code != 503 || ar.body["error"] != "write_frozen" {
		t.Fatalf("queued approve should be rejected while frozen: %d %v", ar.code, ar.body)
	}
	if err := <-appendCh; !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("queued AppendEvent should be rejected while frozen: %v", err)
	}
	if r3v5HasEvent(t, s, "r3v6_bad_rollback_queued") {
		t.Fatalf("queued event must not land in frozen DB")
	}
	if code, hb := get(t, s, "/api/health"); code != 503 || hb["writesFrozen"] != true {
		t.Fatalf("health should be 503 frozen: %d %v", code, hb)
	}
	if !s.Store.WritesFrozen() {
		t.Fatalf("should remain frozen")
	}
	// 仅测试收尾：清冻结算子（临时 DB）。
	_ = s.Store.ClearWriteFreeze()
}

// C27：recover 独占工作目录/out 边界/重复运行/同名异源不截断/原件摘要/关键内容/坏源。
func TestR3V6_C27_RecoverWorkDirIdentityAndIntegrity(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	const title = "R3V6-C27-任务"
	id := r3v3CreatePending(t, s, title, map[string]int{"cpu": 1}, nil)
	name, srcPath := r3v6PlainBackup(t, s)
	srcHashBefore := r3v6SHA(t, srcPath)
	dir := filepath.Dir(srcPath)

	// 1) 合法：新 WorkDir + 默认 Out；标题关键内容正确；原件摘要不变。
	work1 := filepath.Join(t.TempDir(), "work1")
	res, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work1, ExpectTitles: map[string]string{id: title}})
	if err != nil {
		t.Fatalf("legal recover failed: %v", err)
	}
	if res.Out != filepath.Join(work1, "candidate.db") || res.TitleChecks != 1 || !res.IntegrityOK || !res.ReopenOK {
		t.Fatalf("legal recover result unexpected: %+v", res)
	}
	if got := r3v6SHA(t, srcPath); got != srcHashBefore {
		t.Fatalf("source changed after recover")
	}
	// R3-V7 C34：保存 work1 候选与原文暂存摘要；后续重试/异源/失败后必须仍不变。
	work1CandHash := r3v6SHA(t, res.Out)
	work1StageHash := r3v6SHA(t, filepath.Join(work1, "engine", "backups", name))

	// 2) 同 WorkDir 重复运行 → 拒绝（独占新建，不复用/不覆盖）。
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work1}); err == nil {
		t.Fatalf("reusing work-dir must be rejected")
	}

	// 3) Out 越界（不在 WorkDir 内）→ 拒绝。
	work2 := filepath.Join(t.TempDir(), "work2")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work2, Out: filepath.Join(t.TempDir(), "evil.db")}); err == nil {
		t.Fatalf("out outside work-dir must be rejected")
	}

	// 4) Out 与预置暂存/输入重合（engine/backups、input）→ 拒绝。
	work3 := filepath.Join(t.TempDir(), "work3")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work3, Out: filepath.Join(work3, "engine", "backups", name)}); err == nil {
		t.Fatalf("out inside engine/backups must be rejected")
	}
	work4 := filepath.Join(t.TempDir(), "work4")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work4, Out: filepath.Join(work4, "input", name)}); err == nil {
		t.Fatalf("out inside input/ must be rejected")
	}

	// 5) WorkDir 位于恢复源目录内 → 拒绝（不写原现场）。
	srcDirWork := filepath.Join(dir, "nested-work")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: srcDirWork}); err == nil {
		t.Fatalf("work-dir inside source dir must be rejected")
	}

	// 6) 同名异源：另一目录同名文件（不同标题）；不能截断/覆盖第一份；第一份摘要不变。
	otherDir := t.TempDir()
	otherPath := filepath.Join(otherDir, name)
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r3v6SQL(t, otherPath, `UPDATE tasks SET data = REPLACE(data, ?, ?) WHERE id=?`, title, "R3V6-C27-异源", id)
	otherHashBefore := r3v6SHA(t, otherPath)
	work5 := filepath.Join(t.TempDir(), "work5")
	res2, err := backup.RecoverIsolated(backup.RecoverOptions{From: otherPath, WorkDir: work5, ExpectTitles: map[string]string{id: "R3V6-C27-异源"}})
	if err != nil {
		t.Fatalf("same-name other source recover failed: %v", err)
	}
	if res2.FromSHA256 != otherHashBefore {
		t.Fatalf("other source digest mismatch: %s vs %s", res2.FromSHA256, otherHashBefore)
	}
	if r3v6SHA(t, srcPath) != srcHashBefore || r3v6SHA(t, otherPath) != otherHashBefore {
		t.Fatalf("same-name sources must both remain unchanged")
	}
	// 第一份候选仍是原内容（未被异源截断/覆盖）：其 title 校验仍通过。
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: otherPath, WorkDir: filepath.Join(t.TempDir(), "work6"), ExpectTitles: map[string]string{id: title}}); err == nil {
		t.Fatalf("expect-title mismatch must fail")
	}

	// 7) 关键内容（标题）不符 → 失败，不返回候选；work-dir 保留现场；原件不变。
	work7 := filepath.Join(t.TempDir(), "work7")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work7, ExpectTitles: map[string]string{id: "错误标题"}}); err == nil {
		t.Fatalf("wrong expected title must fail")
	}
	if _, err := os.Stat(work7); err != nil {
		t.Fatalf("failed work-dir should be retained for forensics: %v", err)
	}
	if r3v6SHA(t, srcPath) != srcHashBefore {
		t.Fatalf("source changed after failed recover")
	}

	// 8) 坏源（任务 JSON 损坏）→ 完整性/解码失败；不得返回可用候选。
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, name)
	if err := os.WriteFile(badPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r3v6SQL(t, badPath, `UPDATE tasks SET data='{' WHERE rowid=(SELECT MIN(rowid) FROM tasks)`)
	badHashBefore := r3v6SHA(t, badPath)
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: badPath, WorkDir: filepath.Join(t.TempDir(), "work8")}); err == nil {
		t.Fatalf("corrupt source must fail")
	}
	if r3v6SHA(t, badPath) != badHashBefore {
		t.Fatalf("bad source changed")
	}

	// 9) 自定义 Out 在 work-dir 根内 → 允许。
	work9 := filepath.Join(t.TempDir(), "work9")
	out9 := filepath.Join(work9, "custom.db")
	res9, err := backup.RecoverIsolated(backup.RecoverOptions{From: srcPath, WorkDir: work9, Out: out9})
	if err != nil || res9.Out != out9 {
		t.Fatalf("custom out inside work-dir should work: %v %+v", err, res9)
	}
	// R3-V7 C34：重试/异源/失败之后，work1 的候选与暂存文件必须仍与最初摘要一致。
	if got := r3v6SHA(t, res.Out); got != work1CandHash {
		t.Fatalf("work1 candidate changed after later retries/sources: %s != %s", got, work1CandHash)
	}
	if got := r3v6SHA(t, filepath.Join(work1, "engine", "backups", name)); got != work1StageHash {
		t.Fatalf("work1 staging changed after later retries/sources: %s != %s", got, work1StageHash)
	}
}

// C28：mode=memory 按明确打开写法判定；磁盘目录名含 mode=memory 仍持久/写哨兵；真正内存库不落文件。
func TestR3V6_C28_ModeMemoryDetection(t *testing.T) {
	// 磁盘路径：目录名含 mode=memory 的片段——必须按持久库处理。
	dir := filepath.Join(t.TempDir(), "mode=memory")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "arbiter.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FreezeWrites("C28 磁盘库"); err != nil {
		t.Fatalf("freeze disk db: %v", err)
	}
	if !db.RestartProtected() {
		t.Fatalf("disk db with mode=memory in dir must write sentinel / be restart-protected")
	}
	if _, err := os.Stat(dbPath + ".write-frozen"); err != nil {
		t.Fatalf("sentinel missing for disk db with mode=memory dir: %v", err)
	}
	_ = db.Close()
	if db2, err := store.Open(dbPath); err == nil {
		_ = db2.Close()
		t.Fatalf("disk db with sentinel must refuse Open")
	} else if !errors.Is(err, store.ErrWritesFrozen) {
		t.Fatalf("Open should return ErrWritesFrozen: %v", err)
	}

	// 真正内存库：不落哨兵；重启保护不成立（仅内存冻结）。
	mem, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	if err := mem.FreezeWrites("C28 内存库"); err != nil {
		t.Fatalf("freeze memory db: %v", err)
	}
	if mem.RestartProtected() {
		t.Fatalf("in-memory db must not claim restart protection")
	}
	if frozen, _ := mem.WriteFreezeInfo(); !frozen {
		t.Fatalf("memory db should still be frozen in-process")
	}
	if err := mem.ClearWriteFreeze(); err != nil {
		t.Fatalf("clear memory freeze: %v", err)
	}
	_ = mem.Close()
}

// C29：直连 Store 的 calendar 校历 / status-overrides 冻结错误映射 503 write_frozen；
// health 概括不再承诺“所有写入口 503”。
func TestR3V6_C29_DirectWriterFreezeMapping(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.FreezeWrites("C29 测试"); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	defer func() { _ = s.Store.ClearWriteFreeze() }()

	code, body := post(t, s, "/api/status-overrides", map[string]any{
		"title": "C29 冻结写", "date": "2026-12-01", "start": "10:00", "end": "11:00", "status": "reserved",
	})
	if code != 503 || body["error"] != "write_frozen" || body["writesFrozen"] != true || body["restartProtected"] != true {
		t.Fatalf("status-overrides create should 503 write_frozen: %d %v", code, body)
	}
	code, body = doAPI(t, s, http.MethodPut, "/api/calendar", schoolCalPayload, true)
	if code != 503 || body["error"] != "write_frozen" || body["writesFrozen"] != true {
		t.Fatalf("calendar PUT should 503 write_frozen: %d %v", code, body)
	}
	code, body = post(t, s, "/api/status-overrides/delete", map[string]any{"id": "ovr-nope"})
	if code != 503 || body["error"] != "write_frozen" || body["writesFrozen"] != true {
		t.Fatalf("status-overrides delete should 503 write_frozen: %d %v", code, body)
	}
	code, hb := get(t, s, "/api/health")
	if code != 503 || hb["writesFrozen"] != true {
		t.Fatalf("frozen health should be 503: %d %v", code, hb)
	}
	if detail, _ := hb["detail"].(string); detail != "" && (contains(detail, "写入口返回 503") && !contains(detail, "未逐一覆盖")) {
		t.Fatalf("health wording should not claim all write endpoints return 503: %s", detail)
	}
}

// P2-1：旧版（pre-T51）备份 events 无哈希列/无闸门 → 恢复后先幂等补列/补链再核验；不再误拒。
func TestR3V6_C26_OldBackupAuditChainMigrated(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	fixture, err := os.ReadFile(filepath.Join("..", "store", "testdata", "v1-fixture.sql"))
	if err != nil {
		t.Fatalf("read old fixture: %v", err)
	}
	if err := os.MkdirAll(s.BackupManager().BackupDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	oldName := "arbiter-20261130-100130.db"
	oldPath := filepath.Join(s.BackupManager().BackupDir(), oldName)
	odb, err := sql.Open("sqlite", oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := odb.Exec(string(fixture)); err != nil {
		_ = odb.Close()
		t.Fatalf("exec fixture: %v", err)
	}
	_ = odb.Close()
	code, body := post(t, s, "/api/restore", map[string]any{"name": oldName})
	if code != 200 {
		t.Fatalf("old pre-T51 backup restore should succeed after audit-chain migration: %d %v", code, body)
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("old backup restore should not leave frozen")
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatalf("load after old restore: %v", err)
	}
	found := false
	for i := range st.Tasks {
		if st.Tasks[i].ID == "task-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("old fixture task-1 missing after restore")
	}
	if res, err := s.Store.VerifyAuditChain(); err != nil || !res.OK {
		t.Fatalf("audit chain should verify after old backup migration: %v %+v", err, res)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["writesFrozen"] != false {
		t.Fatalf("health after old backup restore: %d %v", code, hb)
	}
}

// P2-2：work-dir 路径别名（symlink/junction 指向恢复源目录）也必须拒绝（若环境不能建 symlink 则跳过）。
func TestR3V6_C27_WorkDirAliasToSourceRejected(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id := r3v3CreatePending(t, s, "R3V6-C27-别名", map[string]int{"cpu": 1}, nil)
	_ = id
	name, srcPath := r3v6PlainBackup(t, s)
	srcDir := t.TempDir()
	if err := os.MkdirAll(srcDir, 0o750); err != nil {
		t.Fatal(err)
	}
	realSrc := filepath.Join(srcDir, name)
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realSrc, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(t.TempDir(), "alias-to-src")
	if err := os.Symlink(srcDir, aliasDir); err != nil {
		t.Skipf("symlink unavailable in this environment: %v", err)
	}
	work := filepath.Join(aliasDir, "newwork")
	if _, err := backup.RecoverIsolated(backup.RecoverOptions{From: realSrc, WorkDir: work}); err == nil {
		t.Fatalf("work-dir via symlink alias into source dir must be rejected")
	}
	if _, err := os.Stat(work); err == nil {
		t.Fatalf("aliased work-dir should not be created")
	}
}

// C1 R3-V6 范围复核：C26 三结果之一——新内容核验通过后放行排队写，各生效一次。
func TestR3V6_C26_NewContentVerifiedQueuedWritesApplyOnce(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	backupTaskID := r3v3CreatePending(t, s, "R3V6-C26-新内容-备份中", map[string]int{"cpu": 1}, nil)
	targetID := r3v3CreatePending(t, s, "R3V6-C26-新内容-目标", map[string]int{"cpu": 1}, nil)
	_ = backupTaskID
	validName, _ := r3v6PlainBackup(t, s)
	// 区分性标记：备份快照之后才创建的 pre-only 任务不在备份内；restore 成功留下的是“新内容”，
	// 若错误地回滚/保留 pre（含 pre-only）则断言失败。
	preOnlyID := r3v3CreatePending(t, s, "R3V6-C26-新内容-pre独有", map[string]int{"cpu": 1}, nil)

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
		c, b := post(t, s, "/api/restore", map[string]any{"name": validName})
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
		appendCh <- s.Store.AppendEvent("r3v6_new_content_queued", "test", `{"x":1}`, "2026-11-30T10:00:00")
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)

	rr := <-restoreCh
	if rr.code != 200 || rr.body["ok"] != true {
		t.Fatalf("valid new content restore should 200 ok: %d %v", rr.code, rr.body)
	}
	if s.Store.WritesFrozen() {
		t.Fatalf("valid new content restore should unfreeze")
	}
	// 新内容被保留：pre-only（备份后创建）必须不在恢复后的状态中。
	if st, err := s.Store.Load(); err != nil {
		t.Fatalf("load after new-content restore: %v", err)
	} else {
		for i := range st.Tasks {
			if st.Tasks[i].ID == preOnlyID {
				t.Fatalf("pre-only task %s must not remain: restore should keep verified new content, not pre", preOnlyID)
			}
		}
	}
	if ar := <-approveCh; ar.code != 200 {
		t.Fatalf("queued approve should succeed once after new-content verification: %d %v", ar.code, ar.body)
	}
	if err := <-appendCh; err != nil {
		t.Fatalf("queued AppendEvent should succeed once after new-content verification: %v", err)
	}
	got := r3v3TaskState(t, s, targetID)
	if got.Status != core.TaskApproved {
		t.Fatalf("queued approval should persist after new-content verification: %+v", got)
	}
	if evs := recentEventsByKind(t, s, "r3v6_new_content_queued"); len(evs) != 1 {
		t.Fatalf("queued event should be appended once, got %d", len(evs))
	}
	if res, err := s.Store.VerifyAuditChain(); err != nil || !res.OK {
		t.Fatalf("audit chain should verify after new-content restore: %v %+v", err, res)
	}
	if code, hb := get(t, s, "/api/health"); code != 200 || hb["writesFrozen"] != false {
		t.Fatalf("health after new-content restore: %d %v", code, hb)
	}
}

// C1 R3-V6 范围复核：VerifyExpected 可能返回 err==nil 但报告 OK=false（如坏 settings JSON）；
// VerifyRestoredState 必须拒绝，不得因为“无 error”就放行。
func TestR3V6_C26_VerifyExpectedNotOKRefused(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_ = r3v3CreatePending(t, s, "R3V6-C26-报告不OK", map[string]int{"cpu": 1}, nil)
	_, srcPath := r3v6PlainBackup(t, s)
	badPath := filepath.Join(t.TempDir(), "report-not-ok.db")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r3v6SQL(t, badPath, `UPDATE settings SET data='{' WHERE id=1`)
	db, err := store.Open(badPath)
	if err != nil {
		t.Fatalf("open corrupt-settings backup: %v", err)
	}
	defer db.Close()
	rep, verr := db.VerifyExpected(store.SchemaVersion)
	if verr != nil {
		t.Fatalf("VerifyExpected expected err=nil on settings JSON problem, got %v", verr)
	}
	if rep == nil || rep.OK {
		t.Fatalf("VerifyExpected should report OK=false for bad settings JSON: %+v", rep)
	}
	if err := db.VerifyRestoredState(); err == nil {
		t.Fatalf("VerifyRestoredState must refuse when report is not OK")
	}
}

// 隔离证明 !rep.OK 守卫：schemaVersion 不匹配（Load/审计链/不变量本可通过）时，
// VerifyExpected 报 OK=false 且 err=nil，VerifyRestoredState 必须仅因报告不 OK 拒绝。
// 用 OpenReadOnly（不迁移）直接检查坏版本库。
func TestR3V6_C26_VerifyExpectedSchemaMismatchRefused(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	_ = r3v3CreatePending(t, s, "R3V6-C26-版本不符", map[string]int{"cpu": 1}, nil)
	_, srcPath := r3v6PlainBackup(t, s)
	badPath := filepath.Join(t.TempDir(), "schema-mismatch.db")
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r3v6SQL(t, badPath, `UPDATE meta SET value='1' WHERE key='schemaVersion'`)
	db, err := store.OpenReadOnly(badPath)
	if err != nil {
		t.Fatalf("open read-only schema-mismatch db: %v", err)
	}
	defer db.Close()
	// 先证明 Load 与审计链本可通过：拒绝只能来自 VerifyExpected 的 rep.OK 守卫。
	if _, lerr := db.Load(); lerr != nil {
		t.Fatalf("Load should succeed for schema-mismatch fixture (isolates rep.OK guard): %v", lerr)
	}
	if ares, aerr := db.VerifyAuditChain(); aerr != nil || !ares.OK {
		t.Fatalf("audit chain should verify for schema-mismatch fixture: %v %+v", aerr, ares)
	}
	rep, verr := db.VerifyExpected(store.SchemaVersion)
	if verr != nil {
		t.Fatalf("VerifyExpected expected err=nil on schema mismatch, got %v", verr)
	}
	if rep == nil || rep.OK {
		t.Fatalf("VerifyExpected should report OK=false on schema mismatch: %+v", rep)
	}
	if err := db.VerifyRestoredState(); err == nil {
		t.Fatalf("VerifyRestoredState must refuse on schema mismatch (rep.OK guard)")
	}
}
