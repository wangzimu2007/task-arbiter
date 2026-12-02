package store

// T51 审计哈希链的存储层测试：链正确性、篡改检测、旧库迁移、并发追加、只读打开。
//
// 这些用例直接操作临时库（t.TempDir），不碰仓库/生产数据。篡改用例通过
// db.sql.Exec 直接改库，模拟「有 DB 写权限的篡改者」；正常读写只走 DB 的方法。

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// appendAuditN 顺序追加 n 条可区分的事件（detail 带序号，便于断言交换/篡改）。
func appendAuditN(t *testing.T, db *DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := db.AppendEvent("test_event", "test",
			fmt.Sprintf(`{"i":%d}`, i), fmt.Sprintf("2026-12-02T10:00:%02d", i)); err != nil {
			t.Fatalf("追加第 %d 条事件失败：%v", i, err)
		}
	}
}

// execAuditRaw 直接执行一条 SQL（仅测试用，模拟外部改库）。
func execAuditRaw(t *testing.T, db *DB, query string, args ...any) {
	t.Helper()
	if _, err := db.sql.Exec(query, args...); err != nil {
		t.Fatalf("执行 %q 失败：%v", query, err)
	}
}

// listDirNames 返回目录下文件名（排序），用于断言「校验不产生新文件」。
func listDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读目录失败：%v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// dumpAuditRowsAt 用独立连接把 events 全部行（按 id 升序）拍成字符串，
// 用于断言「重启迁移没有改写任何一行」（含被篡改后的状态）。
func dumpAuditRowsAt(t *testing.T, path string) string {
	t.Helper()
	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer raw.Close()
	rows, err := raw.Query(`SELECT id, COALESCE(at,''), COALESCE(kind,''), COALESCE(data,''),` +
		` COALESCE(prev_hash,''), COALESCE(event_hash,'') FROM events ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("读 events 失败：%v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id int64
		var at, kind, data, prev, hash string
		if err := rows.Scan(&id, &at, &kind, &data, &prev, &hash); err != nil {
			t.Fatalf("扫 events 失败：%v", err)
		}
		fmt.Fprintf(&b, "%d|%s|%s|%s|%s|%s\n", id, at, kind, data, prev, hash)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历 events 失败：%v", err)
	}
	return b.String()
}

// 连续 append 后：整链可验证，且每条的 prevHash/eventHash 与算法复算一致。
func TestAuditChainAppendAndVerify(t *testing.T) {
	db := openAuditDB(t)
	appendAuditN(t, db, 5)

	res, err := db.VerifyAuditChain()
	if err != nil {
		t.Fatalf("校验失败：%v", err)
	}
	if !res.OK || res.Total != 5 {
		t.Fatalf("5 条连续事件应校验通过：%+v", res)
	}

	rows, err := db.readAuditRows()
	if err != nil {
		t.Fatalf("读链失败：%v", err)
	}
	prev := core.AuditGenesisPrevHash
	for i, r := range rows {
		if r.prevHash != prev {
			t.Fatalf("第 %d 条 prevHash 应接上一条：got %q want %q", i, r.prevHash, prev)
		}
		want := core.AuditEventHash(r.id, r.at, r.kind, r.actor, r.detail, r.prevHash)
		if r.eventHash != want {
			t.Fatalf("第 %d 条 eventHash 与算法复算不一致：got %q want %q", i, r.eventHash, want)
		}
		if len(r.eventHash) != 64 {
			t.Fatalf("eventHash 应是 64 位小写 hex，实际 %d 位：%q", len(r.eventHash), r.eventHash)
		}
		prev = r.eventHash
	}
}

// 空库：校验通过、total=0（不是错误）。
func TestAuditChainVerifyEmptyDB(t *testing.T) {
	db := openAuditDB(t)
	res, err := db.VerifyAuditChain()
	if err != nil {
		t.Fatalf("空库校验不应报错：%v", err)
	}
	if !res.OK || res.Total != 0 {
		t.Fatalf("空库应 ok=true total=0：%+v", res)
	}
}

// 篡改检测：改 detail / at / kind、删中间事件、交换两条内容、删创世事件，
// 都必须报 badIndex（链序下标，0 起）；只有删链尾检测不到（文档化边界，见下一个用例）。
func TestAuditChainDetectsTampering(t *testing.T) {
	cases := []struct {
		name    string
		tamper  func(t *testing.T, db *DB)
		wantBad int
	}{
		{
			name: "改 detail",
			tamper: func(t *testing.T, db *DB) {
				execAuditRaw(t, db, `UPDATE events SET data=? WHERE id=3`,
					`{"actor":"test","detail":"{\"i\":2,\"tampered\":true}"}`)
			},
			wantBad: 2,
		},
		{
			name: "改 at",
			tamper: func(t *testing.T, db *DB) {
				execAuditRaw(t, db, `UPDATE events SET at=? WHERE id=2`, "2026-12-02T23:59:59")
			},
			wantBad: 1,
		},
		{
			name: "改 kind",
			tamper: func(t *testing.T, db *DB) {
				execAuditRaw(t, db, `UPDATE events SET kind=? WHERE id=2`, "forged_kind")
			},
			wantBad: 1,
		},
		{
			name: "删中间事件",
			tamper: func(t *testing.T, db *DB) {
				execAuditRaw(t, db, `DELETE FROM events WHERE id=3`)
			},
			// 删掉 id=3 后，id=4 成了链序第 3 条（下标 2），它的 prevHash 还指向 id=3。
			wantBad: 2,
		},
		{
			name: "交换两条事件内容",
			tamper: func(t *testing.T, db *DB) {
				var d2, d3 string
				if err := db.sql.QueryRow(`SELECT data FROM events WHERE id=2`).Scan(&d2); err != nil {
					t.Fatalf("读 id=2 失败：%v", err)
				}
				if err := db.sql.QueryRow(`SELECT data FROM events WHERE id=3`).Scan(&d3); err != nil {
					t.Fatalf("读 id=3 失败：%v", err)
				}
				execAuditRaw(t, db, `UPDATE events SET data=? WHERE id=2`, d3)
				execAuditRaw(t, db, `UPDATE events SET data=? WHERE id=3`, d2)
			},
			wantBad: 1,
		},
		{
			name: "删创世事件",
			tamper: func(t *testing.T, db *DB) {
				execAuditRaw(t, db, `DELETE FROM events WHERE id=1`)
			},
			// 原 id=2 的 prevHash 指向已删除的创世哈希，不再是空串 → 第 0 条就坏。
			wantBad: 0,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openAuditDB(t)
			appendAuditN(t, db, 5)
			c.tamper(t, db)

			res, err := db.VerifyAuditChain()
			if err != nil {
				t.Fatalf("校验报错（应返回结论）：%v", err)
			}
			if res.OK {
				t.Fatalf("篡改后仍报 ok=true（漏检）：%+v", res)
			}
			if res.BadIndex != c.wantBad {
				t.Fatalf("badIndex 应为 %d，实际 %d（reason=%q）", c.wantBad, res.BadIndex, res.Reason)
			}
			if res.Reason == "" {
				t.Fatal("ok=false 时必须给出中文原因")
			}
		})
	}
}

// 文档化边界：删链尾没有后继可对拍，哈希链本身检测不到（需要外部锚，见
// docs/AUDIT-LOG.md）。这个用例把「已知检不出」钉成行为，避免误以为能查出来。
func TestAuditChainCannotDetectTailDeletion(t *testing.T) {
	db := openAuditDB(t)
	appendAuditN(t, db, 5)
	execAuditRaw(t, db, `DELETE FROM events WHERE id=5`)

	res, err := db.VerifyAuditChain()
	if err != nil {
		t.Fatalf("校验报错：%v", err)
	}
	if !res.OK || res.Total != 4 {
		t.Fatalf("删链尾后剩余前缀仍自洽（已知边界）：%+v", res)
	}
}

// legacyEventsDB 造一个 T51 之前的库：events 只有 v1 四列，且已有历史事件。
// 返回库路径。
func legacyEventsDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("打开 legacy 库失败：%v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE events (
		id   INTEGER PRIMARY KEY AUTOINCREMENT,
		at   TEXT,
		kind TEXT,
		data TEXT
	)`); err != nil {
		t.Fatalf("建 legacy events 表失败：%v", err)
	}
	rows := []struct{ at, kind, data string }{
		{"2026-11-01T09:00:00", "backup_created", `{"actor":"desktop","detail":"{\"name\":\"a.db\"}"}`},
		{"2026-11-01T10:00:00", "task_approved", `{"actor":"api","detail":"{\"id\":\"t1\"}"}`},
		{"2026-11-02T09:00:00", "settings_updated", `{"actor":"desktop","detail":"{\"changes\":[]}"}`},
	}
	for _, r := range rows {
		if _, err := raw.Exec(`INSERT INTO events(at,kind,data) VALUES(?,?,?)`, r.at, r.kind, r.data); err != nil {
			t.Fatalf("写 legacy 事件失败：%v", err)
		}
	}
	return path
}

// 旧库迁移：Open 自动补列 + 按 id 顺序补链 + 写一条 audit_chain_backfilled 标记；
// 迁移后整链可验证；再次 Open 幂等（不重复写标记、不重复补链）——同时也是
// 「补链标记走 appendEventLocked 不会递归/自锁」的回归用例。
func TestAuditChainMigratesLegacyDB(t *testing.T) {
	path := legacyEventsDB(t)

	db, err := Open(path)
	if err != nil {
		t.Fatalf("迁移打开失败：%v", err)
	}
	res, err := db.VerifyAuditChain()
	if err != nil {
		t.Fatalf("迁移后校验报错：%v", err)
	}
	// 3 条历史事件 + 1 条补链标记。
	if !res.OK || res.Total != 4 {
		t.Fatalf("迁移后应 ok=true total=4：%+v", res)
	}

	var markerDetail string
	if err := db.sql.QueryRow(
		`SELECT COALESCE(data,'') FROM events WHERE kind='audit_chain_backfilled'`).Scan(&markerDetail); err != nil {
		t.Fatalf("读补链标记事件失败：%v", err)
	}
	wantDetail := `{"actor":"system","detail":"{\"count\":3,\"firstId\":1,\"lastId\":3}"}`
	if markerDetail != wantDetail {
		t.Fatalf("补链标记 detail 不对：got %q want %q", markerDetail, wantDetail)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}

	// 再打开一次：幂等，不新增标记。
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("二次打开失败：%v", err)
	}
	defer db2.Close()
	res2, err := db2.VerifyAuditChain()
	if err != nil {
		t.Fatalf("二次打开后校验报错：%v", err)
	}
	if !res2.OK || res2.Total != 4 {
		t.Fatalf("二次打开后仍应是 ok=true total=4（不重复补链）：%+v", res2)
	}
	var markers int
	if err := db2.sql.QueryRow(
		`SELECT COUNT(*) FROM events WHERE kind='audit_chain_backfilled'`).Scan(&markers); err != nil {
		t.Fatalf("统计补链标记失败：%v", err)
	}
	if markers != 1 {
		t.Fatalf("补链标记应只写 1 条，实际 %d 条", markers)
	}

	// 迁移后的新事件继续接在链尾。
	if err := db2.AppendEvent("post_migration", "api", `{"ok":true}`, "2026-12-02T10:00:00"); err != nil {
		t.Fatalf("迁移后追加失败：%v", err)
	}
	res3, err := db2.VerifyAuditChain()
	if err != nil || !res3.OK || res3.Total != 5 {
		t.Fatalf("迁移后追加应仍可验证（total=5）：%+v err=%v", res3, err)
	}
}

// 并发 append：auditMu 串行化「读上一条哈希 + 写新事件」，链不能分叉。
func TestAuditChainConcurrentAppend(t *testing.T) {
	db := openAuditDB(t)
	const workers, perWorker = 8, 3

	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				kind := fmt.Sprintf("concurrent_%d", w)
				detail := fmt.Sprintf(`{"w":%d,"i":%d}`, w, i)
				at := fmt.Sprintf("2026-12-02T11:%02d:%02d", w, i)
				if err := db.AppendEvent(kind, "test", detail, at); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发追加失败：%v", err)
	}

	res, err := db.VerifyAuditChain()
	if err != nil {
		t.Fatalf("并发后校验报错：%v", err)
	}
	if !res.OK || res.Total != workers*perWorker {
		t.Fatalf("并发追加后链应完整、共 %d 条：%+v", workers*perWorker, res)
	}
}

// 只读打开不存在的路径：报错且**不新建库文件**（T51/T84）。
func TestOpenReadOnlyMissingPath(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	if _, err := OpenReadOnly(missing); err == nil {
		t.Fatal("不存在的路径应报错")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("只读打开不能新建库文件：%v", err)
	}
	if names := listDirNames(t, dir); len(names) != 0 {
		t.Fatalf("目录不应新增任何文件：%v", names)
	}
}

// 坏库（不是 SQLite）：报错且不产生新文件。
func TestOpenReadOnlyRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(path, []byte("this is not a sqlite database"), 0o644); err != nil {
		t.Fatalf("写坏文件失败：%v", err)
	}
	before := listDirNames(t, dir)

	db, err := OpenReadOnly(path)
	if err == nil {
		// 打开可能延迟到第一条语句才报错，这里同样要求校验失败。
		if _, verr := db.VerifyAuditChain(); verr == nil {
			db.Close()
			t.Fatal("坏库校验应报错")
		}
		db.Close()
	}
	if after := listDirNames(t, dir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("坏库校验后目录不应变化：before=%v after=%v", before, after)
	}
}

// 正常只读校验：结论正确，且跑完目标目录零新增文件（immutable 策略）。
func TestOpenReadOnlyVerifyNoNewFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	appendAuditN(t, db, 3)
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}

	before := listDirNames(t, dir)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	res, err := ro.VerifyAuditChain()
	if err != nil {
		ro.Close()
		t.Fatalf("只读校验报错：%v", err)
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("只读关闭失败：%v", err)
	}
	if !res.OK || res.Total != 3 {
		t.Fatalf("只读校验结果不对：%+v", res)
	}
	after := listDirNames(t, dir)
	if fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("verify 后目标目录不应新增文件：before=%v after=%v", before, after)
	}
}

// 写者在线（-wal 存在）时也只读校验：能看到未 checkpoint 的最新事件，且不新增文件。
func TestOpenReadOnlyWhileWriterOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "live.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	defer db.Close()
	appendAuditN(t, db, 4)

	before := listDirNames(t, dir)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("写者在线时只读打开失败：%v", err)
	}
	res, err := ro.VerifyAuditChain()
	if err != nil {
		ro.Close()
		t.Fatalf("只读校验报错：%v", err)
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("只读关闭失败：%v", err)
	}
	if !res.OK || res.Total != 4 {
		t.Fatalf("写者在线时只读校验应看到全部 4 条：%+v", res)
	}
	if after := listDirNames(t, dir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("写者在线时 verify 后不应新增文件：before=%v after=%v", before, after)
	}
}

// 只读打开能检出篡改（只报结论，不修复）。
func TestOpenReadOnlyDetectsTamperedDB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tampered.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	appendAuditN(t, db, 4)
	execAuditRaw(t, db, `UPDATE events SET at=? WHERE id=2`, "2000-01-01T00:00:00")
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	defer ro.Close()
	res, err := ro.VerifyAuditChain()
	if err != nil {
		t.Fatalf("只读校验报错：%v", err)
	}
	if res.OK || res.BadIndex != 1 {
		t.Fatalf("应检出第 2 条（下标 1）被篡改：%+v", res)
	}
}

// 未迁移的旧库用只读方式打开：给出可操作错误，且绝不顺手 ALTER/补链。
// 结构检查在审计专用入口 OpenAuditReadOnly 里（通用 OpenReadOnly 只负责只读打开）。
func TestOpenAuditReadOnlyLegacyDBReportsUnmigrated(t *testing.T) {
	path := legacyEventsDB(t)
	if _, err := OpenAuditReadOnly(path); err == nil {
		t.Fatal("未迁移旧库应报错（verify 不迁移）")
	}
}

// 复审回归（P1，「自我修复漏洞」）：旧库正常补链后，篡改者「改内容 + 清空该条起的
// event_hash」再重启，**不能被静默重新盖章** —— 必须判损坏、verify 报
// empty_hash_after_backfill，且事件行一个字节都不变（不重算、不新增标记）。
func TestAuditChainRefusesRebackfillAfterClearHashes(t *testing.T) {
	path := legacyEventsDB(t)

	// 第一次 Open：正常补链 3 条 + 补链标记（total=4），一次性闸门落下。
	db, err := Open(path)
	if err != nil {
		t.Fatalf("首次迁移失败：%v", err)
	}
	res, err := db.VerifyAuditChain()
	if err != nil || !res.OK || res.Total != 4 {
		t.Fatalf("首次迁移后应 ok=true total=4：%+v err=%v", res, err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}

	// 复审复现路径：改 id=2 的 detail，并把 id>=2 的 event_hash 清空。
	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("打开篡改连接失败：%v", err)
	}
	if _, err := raw.Exec(`UPDATE events SET data=? WHERE id=2`,
		`{"actor":"api","detail":"{\"id\":\"t1\",\"tampered\":true}"}`); err != nil {
		raw.Close()
		t.Fatalf("篡改 detail 失败：%v", err)
	}
	if _, err := raw.Exec(`UPDATE events SET event_hash='' WHERE id>=2`); err != nil {
		raw.Close()
		t.Fatalf("清空哈希失败：%v", err)
	}
	raw.Close()
	tamperedDump := dumpAuditRowsAt(t, path)

	// 重启：库损坏不拒绝启动（服务可用性），但绝不补链。
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("损坏库不应拒绝启动：%v", err)
	}
	defer db2.Close()
	res2, err := db2.VerifyAuditChain()
	if err != nil {
		t.Fatalf("损坏库校验报错（应返回结论）：%v", err)
	}
	if res2.OK {
		t.Fatalf("清空哈希后重启被静默重新盖章（自我修复漏洞）：%+v", res2)
	}
	if res2.BadIndex != 1 {
		t.Fatalf("badIndex 应为 1（id=2 是链序第 2 条），实际 %d", res2.BadIndex)
	}
	if !strings.Contains(res2.Reason, "empty_hash_after_backfill") {
		t.Fatalf("reason 应包含 empty_hash_after_backfill，实际 %q", res2.Reason)
	}
	if after := dumpAuditRowsAt(t, path); after != tamperedDump {
		t.Fatalf("重启迁移不应改写任何事件行（重盖章）：\n before=%q\n after=%q", tamperedDump, after)
	}
}

// 同样的一次性闸门也保护「从未补过链的新库」：清空后缀哈希后重启不得重盖章。
func TestAuditChainFreshDBRefusesRebackfillAfterClearHashes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	appendAuditN(t, db, 3)
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}

	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("打开篡改连接失败：%v", err)
	}
	if _, err := raw.Exec(`UPDATE events SET data=? WHERE id=2`,
		`{"actor":"test","detail":"{\"i\":1,\"tampered\":true}"}`); err != nil {
		raw.Close()
		t.Fatalf("篡改失败：%v", err)
	}
	if _, err := raw.Exec(`UPDATE events SET event_hash='' WHERE id>=2`); err != nil {
		raw.Close()
		t.Fatalf("清空哈希失败：%v", err)
	}
	raw.Close()
	tamperedDump := dumpAuditRowsAt(t, path)

	db2, err := Open(path)
	if err != nil {
		t.Fatalf("损坏库不应拒绝启动：%v", err)
	}
	defer db2.Close()
	res, err := db2.VerifyAuditChain()
	if err != nil {
		t.Fatalf("校验报错：%v", err)
	}
	if res.OK {
		t.Fatalf("新库清空哈希后重启被重新盖章：%+v", res)
	}
	if res.BadIndex != 1 || !strings.Contains(res.Reason, "empty_hash_after_backfill") {
		t.Fatalf("应报第 2 条 empty_hash_after_backfill：%+v", res)
	}
	if after := dumpAuditRowsAt(t, path); after != tamperedDump {
		t.Fatalf("重启迁移不应改写任何事件行（重盖章）：\n before=%q\n after=%q", tamperedDump, after)
	}
}

// 迁移完成后再次 Open：内容零写入（事件行逐字节相同 + 闸门时间不变）。
func TestAuditChainSecondOpenAfterMigrationWritesNothing(t *testing.T) {
	path := legacyEventsDB(t)

	db, err := Open(path)
	if err != nil {
		t.Fatalf("首次迁移失败：%v", err)
	}
	initAt1, err := db.meta(auditChainInitMetaKey)
	if err != nil {
		t.Fatalf("读闸门标志失败：%v", err)
	}
	if strings.TrimSpace(initAt1) == "" {
		t.Fatal("首次迁移后必须写下一次性闸门标志")
	}
	rows1 := dumpAuditRowsAt(t, path)
	if err := db.Close(); err != nil {
		t.Fatalf("关闭失败：%v", err)
	}

	db2, err := Open(path)
	if err != nil {
		t.Fatalf("二次打开失败：%v", err)
	}
	defer db2.Close()
	initAt2, err := db2.meta(auditChainInitMetaKey)
	if err != nil {
		t.Fatalf("二次读闸门标志失败：%v", err)
	}
	if initAt2 != initAt1 {
		t.Fatalf("二次打开不应改写闸门标志：%q -> %q", initAt1, initAt2)
	}
	if rows2 := dumpAuditRowsAt(t, path); rows2 != rows1 {
		t.Fatalf("二次打开不应改写事件行：\n before=%q\n after=%q", rows1, rows2)
	}
	res, err := db2.VerifyAuditChain()
	if err != nil || !res.OK || res.Total != 4 {
		t.Fatalf("二次打开后应 ok=true total=4：%+v err=%v", res, err)
	}
}
