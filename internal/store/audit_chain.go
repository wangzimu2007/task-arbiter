package store

// 审计事件哈希链（T51）：追加写、旧库补链、只读校验、只读打开。
//
// 存储形状：events 表新增 prev_hash / event_hash 两列（只增不改），
// 原 id/at/kind/data 四列与 data 里 {"actor","detail"} 的 JSON 形状完全保持原样
// —— 这样 /api/audit、导出 zip 的 events.json、备份快照与 v1 契约都不受影响。
//
// 链的定义与算法在 internal/core/audit_chain.go，本文件只负责：
//   1. 旧库补列（ALTER TABLE，幂等）；
//   2. 把没有哈希的历史事件按 id 顺序接上链（一次性迁移，写 audit_chain_backfilled 标记）；
//   3. 并发安全的追加（AppendEvent，专用 auditMu）；
//   4. 从头校验（VerifyAuditChain，只读、不修复）；
//   5. 只读打开（OpenReadOnly，给 CLI 离线校验用，不建表、不迁移、不写库）。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// auditChainColumns 是哈希链在 events 表上新增的两列。
//
// 用 ALTER TABLE 而不是重建表：已部署库里有历史审计数据，重建表有丢数据风险。
// SQLite 的 ALTER TABLE ADD COLUMN 只能加「带常量默认值」的列，这里正好满足。
var auditChainColumns = []struct {
	name string
	ddl  string
}{
	{"prev_hash", `ALTER TABLE events ADD COLUMN prev_hash TEXT NOT NULL DEFAULT ''`},
	{"event_hash", `ALTER TABLE events ADD COLUMN event_hash TEXT NOT NULL DEFAULT ''`},
}

// auditChainInitMetaKey 是「一次性补链闸门」的 meta 键（T51 复审 P1 修复）。
//
// 为什么必须落这道闸门：如果补链只看「event_hash 是否为空」，篡改者只要
// 「改内容 + 把自该条起的 event_hash 清空」，重启就会被静默重新盖章 —— 文档承诺的
// 「清空哈希会判损坏」并不成立。现在第一次 Open 时无论有没有补链都落闸门；此后
// Open 再发现空哈希一律判「链损坏」，只打 ERROR 日志、不修，verify 报
// empty_hash_after_backfill。
//
// 兼容本闸门落地前补过链的库：audit_chain_backfilled 事件本身就是「补过链」的证据。
const auditChainInitMetaKey = "audit_chain.initializedAt"

// migrateAuditChain 给旧库补列、补链，并落下「一次性补链闸门」（由 Open 调用）。
//
// 语义：
//   - 列已存在就跳过 ALTER（幂等）；
//   - **只有第一次被带 T51 的代码打开时才允许补链**；补完（或确认无需补）后写
//     meta 闸门 audit_chain.initializedAt；
//   - 之后每次启动都跑：闸门已存在 + 没有空哈希 → 零写入；闸门已存在 + 出现
//     event_hash 为空的行 → 判链损坏，只打 ERROR、**不补链、不拒绝启动**
//     （服务可用性优先；verify 会明确报错）。
//
// MigrateAuditChainForRestore 是 R3-V6 C26/P2-1：恢复/迁移路径（不经 Open）在维护锁内
// 对旧版（pre-T51，无 prev_hash/event_hash 列）备份做幂等审计链补列/补链。
// 与 Open 的 migrateAuditChain 同一实现；已有链/闸门的篡改态不会被“修好”（VerifyAuditChain 仍会拒）。
func (d *DB) MigrateAuditChainForRestore() error {
	return d.migrateAuditChain()
}

func (d *DB) migrateAuditChain() error {
	if err := d.ensureAuditChainColumns(); err != nil {
		return err
	}
	d.auditMu.Lock()
	defer d.auditMu.Unlock()

	rows, err := d.readAuditRows()
	if err != nil {
		return fmt.Errorf("读取审计事件失败：%w", err)
	}
	initialized, hasMeta, err := d.auditChainInitialized(rows)
	if err != nil {
		return err
	}
	firstEmpty := -1
	for i, r := range rows {
		if r.eventHash == "" {
			firstEmpty = i
			break
		}
	}

	if initialized {
		if firstEmpty >= 0 {
			log.Printf("ERROR 审计哈希链损坏：一次性补链/初始化已完成，但链序第 %d 条（id=%d）的 event_hash 为空；"+
				"拒绝自动补链（防止「清空哈希后重启被静默重新盖章」），verify 会报 empty_hash_after_backfill。",
				firstEmpty, rows[firstEmpty].id)
		}
		if !hasMeta {
			// 老版本补过链、但闸门标志还没写下的库：补写标志（一次性升级，之后零写入）。
			if err := d.setAuditChainInitMeta(); err != nil {
				return fmt.Errorf("写审计链初始化标志失败：%w", err)
			}
		}
		return nil
	}

	// 首次初始化：真正的旧库（有历史事件）补链；全新库没有可补的。
	count, firstID, lastID := 0, int64(0), int64(0)
	if len(rows) > 0 {
		count, firstID, lastID, err = d.backfillAuditChainLocked(rows)
		if err != nil {
			return fmt.Errorf("补链失败：%w", err)
		}
	}
	if count > 0 {
		// 标记事件本身也进链：它是「上面这些历史事件是补链补出来的」的唯一证据。
		// 写它时仍持 auditMu、走 locked 版本 —— 不能调 AppendEvent（会自锁）。
		detail, err := json.Marshal(map[string]any{
			"count":   count,
			"firstId": firstID,
			"lastId":  lastID,
		})
		if err != nil {
			return err
		}
		at := core.TimeOf(time.Now()).Format()
		if _, err := d.appendEventLocked("audit_chain_backfilled", "system", string(detail), at); err != nil {
			return fmt.Errorf("写补链标记事件失败：%w", err)
		}
		log.Printf("审计哈希链已迁移：补链 %d 条历史事件（id %d..%d），链的可信起点为本次补链", count, firstID, lastID)
	}
	// 闸门**最后**落：补链/标记中途失败时下次还能继续；落闸门之后永不自动补链。
	// 顺序不能反——先落闸门再补链，中途崩溃会留下「闸门已开 + 空哈希」的永久损坏态。
	if err := d.setAuditChainInitMeta(); err != nil {
		return fmt.Errorf("写审计链初始化标志失败：%w", err)
	}
	return nil
}

// auditChainInitialized 判断本库是否已经历过 T51 一次性初始化。
//
// 两个证据（任一即可）：meta 闸门标志；或 audit_chain_backfilled 事件（本闸门
// 落地前补过链的库只有后者）。hasMeta 表示闸门标志是否已经存在，供调用方决定
// 要不要补写标志。
func (d *DB) auditChainInitialized(rows []auditRow) (initialized, hasMeta bool, err error) {
	v, err := d.meta(auditChainInitMetaKey)
	if err != nil {
		// 极端库（手工拼的、events 有哈希列但没有 meta 表）：按「未初始化」处理，
		// verify 会报「尚未补链」，而不是整体读失败。
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			v, err = "", nil
		} else {
			return false, false, err
		}
	}
	if strings.TrimSpace(v) != "" {
		return true, true, nil
	}
	for _, r := range rows {
		if r.kind == "audit_chain_backfilled" {
			return true, false, nil
		}
	}
	return false, false, nil
}

// setAuditChainInitMeta 落下「一次性补链闸门」标志（调用方必须持有 auditMu）。
func (d *DB) setAuditChainInitMeta() error {
	_, err := d.sql.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`,
		auditChainInitMetaKey, core.TimeOf(time.Now()).Format())
	return err
}

// ensureAuditChainColumns 按 PRAGMA table_info 判断缺哪列、逐列 ALTER（幂等）。
func (d *DB) ensureAuditChainColumns() error {
	rows, err := d.sql.Query(`PRAGMA table_info(events)`)
	if err != nil {
		return fmt.Errorf("读取 events 表结构失败：%w", err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("解析 events 表结构失败：%w", err)
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	// 必须先关闭游标再做 Exec：sql.DB 只开了一条连接（SetMaxOpenConns(1)），
	// 游标没关时再执行语句会等同一个连接，永远等不到。
	if err := rows.Close(); err != nil {
		return err
	}
	for _, col := range auditChainColumns {
		if have[col.name] {
			continue
		}
		if _, err := d.sql.Exec(col.ddl); err != nil {
			return fmt.Errorf("为 events 表补列 %s 失败：%w", col.name, err)
		}
	}
	return nil
}

// auditRow 是校验/补链用的内存行（data 已解码成 actor/detail 语义字段）。
type auditRow struct {
	id        int64
	at        string
	kind      string
	actor     string
	detail    string
	prevHash  string
	eventHash string
}

// readAuditRows 按 id 升序读出全部事件（链序）。
//
// 事件量很小（只在关键操作时写一条），全表读进内存即可；补链要先读完再写，
// 不能一边开着游标一边 UPDATE（单连接会自锁）。
func (d *DB) readAuditRows() ([]auditRow, error) {
	rows, err := d.sql.Query(`SELECT id, COALESCE(at,''), COALESCE(kind,''), COALESCE(data,''),` +
		` COALESCE(prev_hash,''), COALESCE(event_hash,'') FROM events ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]auditRow, 0, 64)
	for rows.Next() {
		var r auditRow
		var raw string
		if err := rows.Scan(&r.id, &r.at, &r.kind, &raw, &r.prevHash, &r.eventHash); err != nil {
			return nil, err
		}
		// 与 scanEvents 同一套容错：data 不是合法 JSON 时 actor/detail 按空串算，
		// 不能因为一条历史脏数据整条链读不出来。
		var payload struct {
			Actor  string `json:"actor"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal([]byte(raw), &payload) == nil {
			r.actor, r.detail = payload.Actor, payload.Detail
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// backfillAuditChainLocked 把没有 event_hash 的历史事件按 id 顺序补链。
//
// 只在「本库第一次被带 T51 的代码打开」时由 migrateAuditChain 调用（一次性闸门
// 保证不会再调用第二次）；调用方必须已持有 auditMu。已有哈希的行一律不动（信任
// 既有链，是否正确交给 VerifyAuditChain）；只有 event_hash 为空的行才写。
func (d *DB) backfillAuditChainLocked(rows []auditRow) (count int, firstID, lastID int64, err error) {
	prev := core.AuditGenesisPrevHash
	for _, r := range rows {
		if r.eventHash != "" {
			prev = r.eventHash
			continue
		}
		hash := core.AuditEventHash(r.id, r.at, r.kind, r.actor, r.detail, prev)
		if _, err := d.sql.Exec(`UPDATE events SET prev_hash=?, event_hash=? WHERE id=?`,
			prev, hash, r.id); err != nil {
			return count, firstID, lastID, err
		}
		if count == 0 {
			firstID = r.id
		}
		lastID = r.id
		count++
		prev = hash
	}
	return count, firstID, lastID, nil
}

// AppendEvent 追加一条审计事件并接进哈希链（T51 起所有审计写入的唯一入口）。
//
// actor 与 detail 仍按老形状塞进 data 列的 JSON（{"actor":...,"detail":...}），
// 哈希覆盖 id/at/kind/actor/detail + prevHash（算法见 core.AuditEventHash）。
// at 用 "2006-01-02T15:04:05"（与 core.Time.Format 一致）。
//
// 并发安全：auditMu 把「读上一条哈希 → 插入 → 回填本条哈希」串行化，
// 否则两个并发 append 会读到同一个 prevHash，链立刻分叉。
// 写事件失败由调用方决定（本仓库的约定是只打日志、不影响业务结果）。
func (d *DB) AppendEvent(kind, actor, detail, at string) error {
	// R3-V4 C10：直接审计写入也受维护期旁路闸与写冻结约束。
	// 先快查；拿到 auditGate 读锁后再查一次（若等维护结束时已被冻结 → 拒绝写入，
	// 不让旁路事件落到双失败现场）；维护成功时则等维护结束后再追加，不被恢复覆盖。
	d.auditGate.RLock()
	defer d.auditGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.auditMu.Lock()
	defer d.auditMu.Unlock()
	_, err := d.appendEventLocked(kind, actor, detail, at)
	return err
}

// InsertEvent 是 AppendEvent 的旧名（T33/T36 的调用点与既有测试沿用它）。
//
// Deprecated: 新代码请用 AppendEvent；保留签名只为不改已部署调用方。
// 语义与 AppendEvent 完全一致（同样进链），不存在「走旧名就不进链」的旁路。
func (d *DB) InsertEvent(kind, actor, detail, at string) error {
	return d.AppendEvent(kind, actor, detail, at)
}

// appendEventLocked 是 AppendEvent 的实现（调用方必须已持有 auditMu）。
//
// 事件 id 由 AUTOINCREMENT 生成、又是哈希输入，所以只能先插入占位行拿到 id，
// 再在同一事务里回填哈希：对外（commit 之后）看到的每一行都是完整的链节点。
func (d *DB) appendEventLocked(kind, actor, detail, at string) (int64, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := d.appendEventTx(tx, kind, actor, detail, at)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// appendEventTx 在调用方已开启的事务里追加一条完整链节点（id/prev_hash/event_hash）。
// 调用方必须已持有 auditMu，并负责 Commit/Rollback；AppendEvent 与 UpdateWithAudit
// （状态+审计同事务）共用，保证链哈希在任一事务里连续。
func (d *DB) appendEventTx(tx *sql.Tx, kind, actor, detail, at string) (int64, error) {
	payload, err := json.Marshal(map[string]string{"actor": actor, "detail": detail})
	if err != nil {
		return 0, err
	}

	var prev string
	err = tx.QueryRow(`SELECT COALESCE(event_hash,'') FROM events ORDER BY id DESC LIMIT 1`).Scan(&prev)
	if errors.Is(err, sql.ErrNoRows) {
		prev = core.AuditGenesisPrevHash
		err = nil
	}
	if err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO events(at,kind,data,prev_hash,event_hash) VALUES(?,?,?,?,'')`,
		at, kind, string(payload), prev)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	hash := core.AuditEventHash(id, at, kind, actor, detail, prev)
	if _, err := tx.Exec(`UPDATE events SET event_hash=? WHERE id=?`, hash, id); err != nil {
		return 0, err
	}
	return id, nil
}

// AuditVerifyResult 是链校验结果（HTTP 端点与 CLI 共用同一份结论）。
//
// OK=true 时 Total 是链上事件总数；OK=false 时 BadIndex 是第一个出问题的
// 链序下标（0 起，按 id 升序），Reason 是中文原因。
// 没有把 detail/哈希原值放进 Reason：校验端点不返回事件内容，避免变成读取旁路。
type AuditVerifyResult struct {
	OK       bool
	Total    int
	BadIndex int
	Reason   string
}

// AuditAnchor 是审计哈希链的「链头」事实（T71 库外锚）。
//
// 外部锚的用途：哈希链本身检不出「删链尾 / 删光全部事件 / 有写权限者整链重算」；
// 定期把这个链头（条数 + 最后一条 eventHash + 时间）写到库外文件，事后比对即可发现
// 以上三类篡改。字段都是公开事实，不含事件内容。
type AuditAnchor struct {
	Total       int    `json:"total"`
	LastID      int64  `json:"lastId"`
	LastHash    string `json:"lastHash"`
	LastAt      string `json:"lastAt"`
	Initialized bool   `json:"initialized"`
}

// AuditChainHead 只读返回当前链头（不校验整条链；调用方应先 VerifyAuditChain）。
func (d *DB) AuditChainHead() (AuditAnchor, error) {
	rows, err := d.readAuditRows()
	if err != nil {
		return AuditAnchor{}, err
	}
	initialized, _, err := d.auditChainInitialized(rows)
	if err != nil {
		return AuditAnchor{}, err
	}
	out := AuditAnchor{Total: len(rows), Initialized: initialized}
	if len(rows) > 0 {
		last := rows[len(rows)-1]
		out.LastID = last.id
		out.LastHash = last.eventHash
		out.LastAt = last.at
	}
	return out, nil
}

// VerifyAuditChain 从创世事件开始逐条校验整条哈希链（只读，不修复任何数据）。
//
// 能检出：改 detail/at/kind/actor/id、删中间事件、交换两条事件的内容、
// 一次性初始化后清空事件哈希（报 empty_hash_after_backfill）、首次迁移前遗留的
// 空哈希（报「尚未补链」）。
// 检不出：删链尾事件、删光全部事件（total=0 没有「链存在」的锚）、有库写权限的人
// 按新内容整链重算 —— 都需要外部锚，见 docs/AUDIT-LOG.md。
func (d *DB) VerifyAuditChain() (AuditVerifyResult, error) {
	rows, err := d.readAuditRows()
	if err != nil {
		return AuditVerifyResult{}, err
	}
	initialized, _, err := d.auditChainInitialized(rows)
	if err != nil {
		return AuditVerifyResult{}, err
	}
	prev := core.AuditGenesisPrevHash
	for i, r := range rows {
		if r.eventHash == "" {
			reason := "事件缺少 eventHash（历史事件尚未补链）"
			if initialized {
				// 一次性闸门已经落下：此后的空哈希只可能是「被清空 / 链被替换」，
				// 不能再按「旧数据待补链」处理（否则重启会把它静默重新盖章）。
				reason = "empty_hash_after_backfill：一次性补链/初始化后事件哈希为空（被清空或链被替换，拒绝重新盖章）"
			}
			return AuditVerifyResult{
				Total:    len(rows),
				BadIndex: i,
				Reason:   reason,
			}, nil
		}
		if r.prevHash != prev {
			return AuditVerifyResult{
				Total:    len(rows),
				BadIndex: i,
				Reason:   "prevHash 不匹配（中间事件被删除或替换）",
			}, nil
		}
		if want := core.AuditEventHash(r.id, r.at, r.kind, r.actor, r.detail, r.prevHash); want != r.eventHash {
			return AuditVerifyResult{
				Total:    len(rows),
				BadIndex: i,
				Reason:   "eventHash 不匹配（事件内容被篡改）",
			}, nil
		}
		prev = r.eventHash
	}
	return AuditVerifyResult{OK: true, Total: len(rows)}, nil
}

// OpenAuditReadOnly 以只读方式打开已有数据库，并确认它能做审计哈希链校验。
//
// 给 `arbiter audit verify` 离线校验用。与通用 store.OpenReadOnly 的关系：
//   - 共用同一套只读打开（file: URI + mode=ro，无 -wal 时 immutable=1），
//     不建表、不补列、不补链、不写任何文件；
//   - 额外做一步「events 表 + 两列哈希」结构检查，只为了把坏输入错误说清楚
//     （「不是 task-arbiter 库」/「旧库尚未迁移」）。
//
// 所以如果库里还有没补链的历史事件，VerifyAuditChain 会如实报
// 「事件缺少 eventHash（历史事件尚未补链）」，而不是悄悄补上。
// 补链只发生在服务/桌面端正常 Open 时。
func OpenAuditReadOnly(path string) (*DB, error) {
	d, err := OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	// 校验所需的最小结构：events 表 + 两列哈希。只读打开**不迁移**，缺结构时给出
	// 可操作的错误，而不是让后面的 SELECT 报一句 "no such column: prev_hash"。
	if err := d.checkAuditChainReadable(); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

// checkAuditChainReadable 检查只读打开到的库能否做哈希链校验。
//
// 只读不下结论前先看清结构，是为了把三类「坏输入」区分开：
//   - 不是 SQLite / 文件损坏 → PRAGMA 直接报错；
//   - 是 SQLite 但没有 events 表 → 不是 task-arbiter 库；
//   - 有 events 表但没有 hash 列 → 旧库尚未迁移（正常开服务会自动补，verify 不补）。
func (d *DB) checkAuditChainReadable() error {
	rows, err := d.sql.Query(`PRAGMA table_info(events)`)
	if err != nil {
		return fmt.Errorf("读取 events 表结构失败（不是 SQLite 库或文件已损坏）：%w", err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("解析 events 表结构失败：%w", err)
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	// 单连接（SetMaxOpenConns(1)）：先关游标再做后续查询，否则会等同一个连接。
	if err := rows.Close(); err != nil {
		return err
	}
	if len(have) == 0 {
		return fmt.Errorf("库里没有 events 表（不是 task-arbiter 数据库）")
	}
	for _, col := range auditChainColumns {
		if !have[col.name] {
			return fmt.Errorf("数据库尚未迁移到审计哈希链（events 表缺少 %s 列）："+
				"请先用服务或桌面端正常打开一次完成迁移；verify 只读，不自行补链", col.name)
		}
	}
	return nil
}

// readOnlyDSN 构造 SQLite 只读 URI。
//
// Windows 绝对路径（带盘符）要转成 file:///… 这种标准 URI 形式
// （盘符路径在 file: URI 里是特例：必须带前导 / 才能被识别成绝对路径）。
//
// 为什么必须是 file: 形式（而不是 "path?mode=ro"）：modernc 驱动对普通文件名
// 会先去掉查询串再交给 sqlite3_open_v2（与 mattn/go-sqlite3 一致），mode=ro 会被
// 静默忽略、按读写+创建打开；只有 "file:" 开头的名字才带 SQLITE_OPEN_URI，
// 由 SQLite 自己应用 mode/immutable。
//
// 「不写任何文件」的实现方式（T51/T84）：
//   - 始终 mode=ro：SQLite 不会建库、写语句会被驱动拒绝；
//   - 库旁边**没有** -wal 时再加 immutable=1：SQLite 连 -shm/-wal 临时文件都不会
//     创建，校验完目标目录零新增。有 -wal 说明写者（服务/桌面端）正在用 WAL，
//     此时不能 immutable（会读不到尚未 checkpoint 的事件），用 mode=ro 挂在写者
//     已建好的 -shm 上读取，同样不会新建文件。
func readOnlyDSN(path string) string {
	abs := path
	if a, err := filepath.Abs(path); err == nil {
		abs = a
	}
	slash := filepath.ToSlash(abs)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash}
	q := u.Query()
	q.Set("mode", "ro")
	if _, err := os.Stat(path + "-wal"); os.IsNotExist(err) {
		q.Set("immutable", "1")
	}
	u.RawQuery = q.Encode()
	return u.String()
}
