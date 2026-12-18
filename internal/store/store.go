// Package store 负责持久化：SQLite（modernc.org/sqlite，纯 Go 免 cgo）、建表迁移、
// 以及从 v1 的 state.json 导入。
//
// 第一版策略：关键列（id/status/holder/expires_at…）单独建列便于以后查询，
// 完整对象仍以 data JSON 保存，保证往返无损。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 库结构版本、基线 DDL 与版本化迁移都在 migrations.go：
//   - SchemaVersion 是当前程序的库结构版本（见 migrations.go）；
//   - 每次 Open 先幂等执行基线 DDL（建表 IF NOT EXISTS），再按 meta.schemaVersion
//     逐版本执行显式迁移步骤（事务 + 变更前快照备份）。
//
// 本文件保留 schemaPragmas（PRAGMA 不能在事务里执行，必须单独跑）。
const schemaPragmas = `
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;
`

// DB 是 store 的句柄。
type DB struct {
	sql  *sql.DB
	path string
	mu   sync.Mutex // 串行化所有「读-改-写」，避免丢更新
	// writeGate 是维护期写屏障（R3-V3 C10 / R2-08）：普通状态写（Save/Update*/UpdateWithAudit）
	// 取读锁；恢复流程（WithMaintenance）取写锁，保证「预检→预备份→替换→迁移→失败回滚」期间
	// 没有任何状态写能提交后被回滚覆盖。状态写入口取读锁；直接 AppendEvent 由 auditGate 旁路闸
	// 在维护期等待（R3-V4 C10）；快照/迁移自身不取 writeGate（避免恢复内部自锁）。
	writeGate sync.RWMutex

	// auditGate 是审计旁路闸（R3-V4 C10）：直接 AppendEvent 取读锁；维护期
	// WithMaintenance 在 writeGate 之后取写锁，使恢复窗口内的旁路审计等待维护结束，
	// 不再落入被替换/回滚的事件表窗口。UpdateWithAudit 的审计与状态同事务、受
	// writeGate 保护，不取 auditGate（避免与维护期内写路径自锁）。
	auditGate sync.RWMutex

	// frozen / freezeReason / freezeFile：恢复双失败后的停写保全（见 freeze.go）。
	// 读仍可用；所有写入口（含 AppendEvent/Restore/Migrate/维护期）返回 ErrWritesFrozen；
	// 哨兵文件 <db>.write-frozen 让重启后仍拒绝写，直到人工恢复并清哨兵。
	frozen       atomic.Bool
	freezeReason atomic.Value // string
	freezeFile   string

	// auditMu 串行化审计事件的「读上一条哈希 + 写新事件」（T51）。
	//
	// 为什么单独一把锁、不共用 mu：审计写入可能发生在 d.Update(fn) 的 fn 里
	// （fn 持有 mu），共用会自锁；而 events 与业务状态是两张独立的表，
	// 用专用锁既保证链连续，又不影响业务事务的串行化粒度。
	auditMu sync.Mutex

	// readonly 表示这是只读连接（OpenReadOnly / verify 专用）：Save 直接拒绝，
	// 不依赖 SQLite 那层 "attempt to write a readonly database" 才发现写错对象。
	readonly bool

	// version 是本连接打开时库所处的结构版本（由 bootstrap/MigrateTo 维护）。
	// Save 写 meta.schemaVersion 时用它，保证「Save 不会把库版本写成程序版本」：
	// 用 SkipMigrations 打开的旧版本库，Save 后版本仍与结构一致。
	version int
}

// dsn 给 SQLite 连接串加 busy_timeout(5000)：并发写时先等 5 秒再报错，而不是立刻
// 抛 "database is locked" 把一次业务写丢掉。
//
// 为什么只加这一个参数：库的写者排他由库写锁（lock.go）保证，busy_timeout 是第二道
// 缓冲——备份/导入/手工 sqlite3 之类的短写撞上主进程的瞬时锁冲突时，等一会儿就能
// 自动继续。modernc 驱动支持普通文件名后跟 ?_pragma=...（查询串不会进入文件名），
// 见 modernc.org/sqlite 的 DSN 文档。
func dsn(path string) string {
	return path + "?_pragma=busy_timeout(5000)"
}

// Open 打开（不存在则创建）数据库并把库结构迁移到当前版本（实现见 migrations.go）。
func Open(path string) (*DB, error) {
	return OpenWithOptions(path, OpenOptions{})
}

// Close 关闭数据库。
func (d *DB) Close() error { return d.sql.Close() }

// Path 返回数据库路径。
func (d *DB) Path() string { return d.path }

// ReadOnly 报告本连接是否只读（OpenReadOnly / verify 专用）。
//
// T70：GET /api/ready 用它区分「写者实例」（必须持有库写锁）与「只读实例」
// （桌面壳本地只读回退，不要求锁）。读写实例拿不到写锁时不是就绪状态 —— 那正是
// 单写者保证被破坏的信号（见 docs/SINGLE-WRITER.md）。
func (d *DB) ReadOnly() bool { return d != nil && d.readonly }

// StoredSchemaVersion 返回库里记录的 schema 版本（未写入时为 0）。
func (d *DB) StoredSchemaVersion() (int, error) {
	v, err := d.meta("schemaVersion")
	if err != nil || v == "" {
		return 0, err
	}
	return strconv.Atoi(v)
}

func (d *DB) meta(key string) (string, error) {
	var v string
	err := d.sql.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// mustJSON 序列化 v；失败返回 error 而**不再 panic**（T76）。
//
// 为什么必须改：Save 在写事务里逐个实体调用它，一次不可序列化的写入会让
// panic 穿出事务、直接崩掉以 LocalSystem 常驻的服务。返回 error 后按普通写失败
// 处理：事务回滚、错误冒泡到 HTTP 500 或 ticker 日志，进程继续存活。
func mustJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("序列化失败：%w", err)
	}
	return string(b), nil
}

// execJSON 执行一条「data 列 JSON 是最后一个参数」的 INSERT：
// 先序列化 v，再把它追加到 args 末尾执行。
//
// 为什么集中成一个函数：Save 里 12 处写 JSON 的 INSERT 都是这个形状（data 在最后一列），
// 错误处理只留一份，避免某个调用点漏写 return 又把 panic/丢写带回来。
func execJSON(tx *sql.Tx, query string, v any, args ...any) error {
	raw, err := mustJSON(v)
	if err != nil {
		return err
	}
	all := make([]any, 0, len(args)+1)
	all = append(all, args...)
	all = append(all, raw)
	_, err = tx.Exec(query, all...)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Save 全量替换保存（单事务）。只读连接（OpenReadOnly）一律拒绝写。
// R3-V3 C10：公开 Save 取维护期读锁；Update* 内部走 saveState（不再嵌套取锁）。
func (d *DB) Save(st *core.State) error {
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	return d.saveState(st)
}

// saveState 是 Save 的无闸实现（调用方已持 writeGate 读锁或处于维护写锁内）。
func (d *DB) saveState(st *core.State) error {
	if d.readonly {
		return errors.New("只读连接不允许写库")
	}
	if err := d.checkWrite(); err != nil {
		return err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := d.saveTx(tx, st); err != nil {
		return err
	}
	return tx.Commit()
}

// saveTx 在调用方已开启的事务里全量写状态（Save 与 UpdateWithAudit 共用）。
// 调用方负责 Commit/Rollback；本函数只执行写语句，返回 nil 表示可提交。
func (d *DB) saveTx(tx *sql.Tx, st *core.State) error {
	for _, t := range []string{"settings", "resources", "blocks", "registry", "protected", "windows", "tasks", "leases", "debts", "signin_log", "rules"} {
		if _, err := tx.Exec("DELETE FROM " + t); err != nil { //nolint:gosec // 表名取自本函数内固定 11 张库表的字面量切片，DELETE 的表名不支持绑定参数，无外部输入
			return err
		}
	}
	setMeta := func(k, v string) error {
		_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v)
		return err
	}
	if err := setMeta("schemaVersion", strconv.Itoa(d.version)); err != nil {
		return err
	}
	def := st.Timetable.DefaultPolicy
	if def == "" {
		def = core.PolicyFree
	}
	if err := setMeta("timetable.defaultPolicy", string(def)); err != nil {
		return err
	}
	if err := setMeta("timetable.termStart", st.Timetable.TermStart); err != nil {
		return err
	}
	// 无论本次写入的资源是空还是显式零，都视为“已配置”，后续启动不再自动播种默认容量
	// （R2-02/03：区分未配置与显式零容量）。
	if err := setMeta("resources.initialized", "1"); err != nil {
		return err
	}

	if err := execJSON(tx, `INSERT INTO settings(id,data) VALUES(1,?)`, st.Settings); err != nil {
		return err
	}
	for name, r := range st.Resources {
		if err := execJSON(tx, `INSERT INTO resources(name,data) VALUES(?,?)`, r, name); err != nil {
			return err
		}
	}
	for _, b := range st.Timetable.Blocks {
		if err := execJSON(tx, `INSERT INTO blocks(id,policy,source,data) VALUES(?,?,?,?)`,
			b, b.ID, string(b.Policy), b.Source); err != nil {
			return err
		}
	}
	for _, e := range st.Registry {
		if err := execJSON(tx, `INSERT INTO registry(name,enabled,data) VALUES(?,?,?)`,
			e, e.Name, boolInt(e.Enabled)); err != nil {
			return err
		}
	}
	for _, p := range st.Protected {
		if err := execJSON(tx, `INSERT INTO protected(id,enabled,data) VALUES(?,?,?)`,
			p, p.ID, boolInt(p.Enabled)); err != nil {
			return err
		}
	}
	for _, w := range st.Reserved {
		if err := execJSON(tx, `INSERT INTO windows(kind,id,data) VALUES('reserved',?,?)`, w, w.ID); err != nil {
			return err
		}
	}
	for _, w := range st.SigninWindows {
		if err := execJSON(tx, `INSERT INTO windows(kind,id,data) VALUES('signin',?,?)`, w, w.ID); err != nil {
			return err
		}
	}
	for _, t := range st.Tasks {
		if err := execJSON(tx, `INSERT INTO tasks(id,status,data) VALUES(?,?,?)`,
			t, t.ID, string(t.Status)); err != nil {
			return err
		}
	}
	for _, l := range st.Leases {
		if err := execJSON(tx, `INSERT INTO leases(id,task_id,expires_at,data) VALUES(?,?,?,?)`,
			l, l.ID, l.TaskID, l.ExpiresAt.Format()); err != nil {
			return err
		}
	}
	for _, e := range st.SigninLog {
		if err := execJSON(tx, `INSERT INTO signin_log(date,window_id,ok,data) VALUES(?,?,?,?)`,
			e, e.Date, e.WindowID, boolInt(e.OK)); err != nil {
			return err
		}
	}
	for _, dbt := range st.Debts {
		if err := execJSON(tx, `INSERT INTO debts(id,holder,state,data) VALUES(?,?,?,?)`,
			dbt, dbt.ID, dbt.Holder, string(dbt.State)); err != nil {
			return err
		}
	}
	for _, r := range st.Rules {
		if err := execJSON(tx, `INSERT INTO rules(id,enabled,data) VALUES(?,?,?)`,
			r, r.ID, boolInt(r.Enabled)); err != nil {
			return err
		}
	}
	return nil
}

// Settings 只读 settings 单行（不 Load 整库）。
//
// 为什么单独开一个：访问控制中间件每个请求都要判断 AI 访问模式，整库 Load 会把
// tasks/leases/debts 全表读一遍，流量再小也不该这么花。
func (d *DB) Settings() (core.Settings, error) {
	var st core.Settings
	err := d.scanJSON(`SELECT data FROM settings WHERE id=1`, &st)
	return st, err
}

// Load 读出完整状态。
func (d *DB) Load() (*core.State, error) {
	// SchemaVersion 字段是 /api/state 的 v1 契约版本（恒为 1），不是库结构版本；
	// 库结构版本见 store.SchemaVersion / StoredSchemaVersion。
	st := &core.State{SchemaVersion: core.StateVersion, Resources: map[string]core.Resource{}}

	if err := d.scanJSON(`SELECT data FROM settings WHERE id=1`, &st.Settings); err != nil {
		return nil, err
	}
	def, err := d.meta("timetable.defaultPolicy")
	if err != nil {
		return nil, err
	}
	if def != "" {
		st.Timetable.DefaultPolicy = core.Policy(def)
	}
	if ts, err := d.meta("timetable.termStart"); err != nil {
		return nil, err
	} else {
		st.Timetable.TermStart = ts
	}

	if err := d.each(`SELECT name, data FROM resources`, func(key string, raw []byte) error {
		var r core.Resource
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		st.Resources[key] = r
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT id, data FROM blocks ORDER BY rowid`, func(key string, raw []byte) error {
		var b core.Block
		if err := json.Unmarshal(raw, &b); err != nil {
			return err
		}
		st.Timetable.Blocks = append(st.Timetable.Blocks, b)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT name, data FROM registry`, func(key string, raw []byte) error {
		var e core.RegistryEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		st.Registry = append(st.Registry, e)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT id, data FROM protected`, func(key string, raw []byte) error {
		var p core.Protected
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		st.Protected = append(st.Protected, p)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT kind || ':' || id, data FROM windows`, func(key string, raw []byte) error {
		var w core.Window
		if err := json.Unmarshal(raw, &w); err != nil {
			return err
		}
		if len(key) > 9 && key[:9] == "reserved:" {
			st.Reserved = append(st.Reserved, w)
		} else {
			st.SigninWindows = append(st.SigninWindows, w)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT id, data FROM tasks`, func(key string, raw []byte) error {
		var t core.Task
		if err := json.Unmarshal(raw, &t); err != nil {
			return err
		}
		st.Tasks = append(st.Tasks, t)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT id, data FROM leases`, func(key string, raw []byte) error {
		var l core.Lease
		if err := json.Unmarshal(raw, &l); err != nil {
			return err
		}
		st.Leases = append(st.Leases, l)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT date || ':' || window_id, data FROM signin_log`, func(key string, raw []byte) error {
		var e core.SigninLogEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		st.SigninLog = append(st.SigninLog, e)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT id, data FROM debts`, func(key string, raw []byte) error {
		var dbt core.Debt
		if err := json.Unmarshal(raw, &dbt); err != nil {
			return err
		}
		st.Debts = append(st.Debts, dbt)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := d.each(`SELECT id, data FROM rules`, func(key string, raw []byte) error {
		var r core.Rule
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		st.Rules = append(st.Rules, r)
		return nil
	}); err != nil {
		return nil, err
	}
	return st, nil
}

func (d *DB) scanJSON(q string, dst any) error {
	var raw []byte
	err := d.sql.QueryRow(q).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

// each 逐行读取 (key, data)。
func (d *DB) each(q string, cb func(key string, raw []byte) error) error {
	rows, err := d.sql.Query(q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		if err := cb(key, raw); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Update 在互斥下执行「读-改-写」；fn 返回 error 时不保存。
func (d *DB) Update(fn func(*core.State) error) error {
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	return d.saveState(st)
}

// UpdateIf 只在 changed 返回 true 时保存（过期清理用，避免每分钟空写）。
func (d *DB) UpdateIf(changed func(*core.State) bool) error {
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	if !changed(st) {
		return nil
	}
	return d.saveState(st)
}

// UpdateAlways 无论结果都保存（用于"返回 409 但确实写了标记"的场景，如让路请求）。
func (d *DB) UpdateAlways(fn func(*core.State)) error {
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	fn(st)
	return d.saveState(st)
}

// AuditFunc 登记一条要写进 events 表的审计事件（由 UpdateWithAudit 在同一个 SQLite
// 事务里插入；detail 序列化失败只打日志，与 RecordEvent 的旁路语义一致）。
type AuditFunc = func(kind, actor string, detail map[string]any)

// UpdateWithAudit 在“读-改-写”的同一个 SQLite 事务里保存主状态并追加登记的审计事件。
//
// 与 Update 的区别：Update 之后调用方再走 AppendEvent 是第二个事务（提交后崩溃/审计
// 写失败会漏审计）；UpdateWithAudit 让状态与审计同生共死：
//   - fn 返回 error（含 ErrSkipSave）→ 不提交、不写审计；
//   - 状态写失败或审计插入失败 → 整事务回滚（主状态也不生效），调用方按 500 处理；
//   - 成功 → 状态与审计链节点一起提交，不可能出现“状态已提交但该条审计未写”。
//
// 注意：fn 内若直接调用 RecordEvent（走 AppendEvent 独立事务），不属于本事务；要求
// 原子性的审计必须通过 audit 回调登记。锁序：mu → auditMu；AppendEvent 只取 auditMu。
func (d *DB) UpdateWithAudit(fn func(*core.State, AuditFunc) error) error {
	if d.readonly {
		return errors.New("只读连接不允许写库")
	}
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	type pendingAudit struct{ kind, actor, at, detail string }
	var pending []pendingAudit
	audit := func(kind, actor string, detail map[string]any) {
		raw, err := json.Marshal(detail)
		if err != nil {
			log.Printf("警告：任务审计事件 %s 序列化失败：%v", kind, err)
			return
		}
		pending = append(pending, pendingAudit{
			kind: kind, actor: actor, at: time.Now().Format("2006-01-02T15:04:05"), detail: string(raw),
		})
	}
	if err := fn(st, audit); err != nil {
		return err
	}
	d.auditMu.Lock()
	defer d.auditMu.Unlock()
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := d.saveTx(tx, st); err != nil {
		return err
	}
	for _, p := range pending {
		if _, err := d.appendEventTx(tx, p.kind, p.actor, p.detail, p.at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Event 是 events 表的一行：审计事件（谁在什么时候做了什么）。
//
// events 表在 T33 之前就存在（id/at/kind/data 四列）；T51 只**新增两列**
// （prev_hash / event_hash），老库由 Open 自动补列并补链，读侧字段只增不改：
// id/at/kind/actor/detail 的名字、顺序、语义与 v1 完全一致。
type Event struct {
	ID     int64  `json:"id"`
	At     string `json:"at"`
	Kind   string `json:"kind"`
	Actor  string `json:"actor,omitempty"`
	Detail string `json:"detail,omitempty"`

	// T51：哈希链字段（omitempty：万一历史行没补链成功也不会输出空串干扰调用方）。
	// PrevHash 是链上一条事件的 EventHash，创世事件为空串；
	// EventHash 是本事件的 SHA-256（算法见 core.AuditEventHash）。
	PrevHash  string `json:"prevHash,omitempty"`
	EventHash string `json:"eventHash,omitempty"`
}

// RecentEvents 读最近 limit 条审计事件（新的在前）；limit<=0 时按 50 处理。
//
// 只读方法：审计写过什么要能查，否则「记了事件」等于没记。不分页 ——
// 要分页/过滤请用 Events。保留本方法是因为备份导出（events.json）与既有测试
// 都按「最近 N 条」取，语义更直接。
func (d *DB) RecentEvents(limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.Query(
		`SELECT id, COALESCE(at,''), COALESCE(kind,''), COALESCE(data,''),`+
			` COALESCE(prev_hash,''), COALESCE(event_hash,'') FROM events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEvents(rows)
}

// Events 按条件分页查询审计事件（新的在前），返回 (当页条目, 过滤后总数)。
//
// 参数语义与 GET /api/audit 一致：
//   - limit/offset：分页；limit<=0 按 50、offset<0 按 0 处理（HTTP 层的范围校验在别处）；
//   - kind：空=不限；以 "*" 结尾=前缀匹配（如 "backup*"）；否则精确匹配；
//   - actor：空=不限；与 data JSON 里的 actor 精确匹配（events 表结构不改，actor 在 JSON 里）；
//   - since："2006-01-02T15:04:05" 起（含，按字符串比较；事件时间就是该格式，字典序=时间序）；
//     空=不限。RFC3339 → 本地格式的换算由 HTTP 层负责。
//
// 事件量很小（只在关键操作时写一条），但查询仍走 SQL 过滤 + COUNT，避免把全表读进内存。
func (d *DB) Events(limit, offset int, kind, actor, since string) ([]Event, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	conds := make([]string, 0, 3)
	args := make([]any, 0, 3)
	if kind != "" {
		// kind 支持逗号分隔的多个模式（OR）：前端「分类」筛选需要「任务/安全…」
		// 这类跨多个 kind 前缀的快速过滤，同时保持单模式精确/前缀语义不变。
		parts := strings.Split(kind, ",")
		ors := make([]string, 0, len(parts))
		for _, k := range parts {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if strings.HasSuffix(k, "*") {
				ors = append(ors, "kind LIKE ?")
				args = append(args, strings.TrimSuffix(k, "*")+"%")
			} else {
				ors = append(ors, "kind = ?")
				args = append(args, k)
			}
		}
		switch len(ors) {
		case 0:
			// 全是空项：按不过滤处理
		case 1:
			conds = append(conds, ors[0])
		default:
			conds = append(conds, "("+strings.Join(ors, " OR ")+")")
		}
	}
	if actor != "" {
		// actor 存在 data 列的 JSON 里（{"actor":...,"detail":...}）。json_valid 兜底：
		// 历史数据可能不是合法 JSON，那种行的 actor 按空处理，不能让整个查询报错。
		conds = append(conds, "CASE WHEN json_valid(data) THEN json_extract(data,'$.actor') ELSE '' END = ?")
		args = append(args, actor)
	}
	if since != "" {
		conds = append(conds, "COALESCE(at,'') >= ?")
		args = append(args, since)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM events"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := d.sql.Query(
		"SELECT id, COALESCE(at,''), COALESCE(kind,''), COALESCE(data,''),"+
			" COALESCE(prev_hash,''), COALESCE(event_hash,'') FROM events"+where+
			" ORDER BY id DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, err := scanEvents(rows)
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// scanEvents 把 events 查询结果读成 Event 列表（RecentEvents / Events 共用同一套解码）。
func scanEvents(rows *sql.Rows) ([]Event, error) {
	out := []Event{}
	for rows.Next() {
		var e Event
		var raw string
		if err := rows.Scan(&e.ID, &e.At, &e.Kind, &raw, &e.PrevHash, &e.EventHash); err != nil {
			return nil, err
		}
		var payload struct {
			Actor  string `json:"actor"`
			Detail string `json:"detail"`
		}
		// data 不是合法 JSON 时只丢 actor/detail，不丢整行（历史数据可能手工塞过）
		if json.Unmarshal([]byte(raw), &payload) == nil {
			e.Actor, e.Detail = payload.Actor, payload.Detail
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Healthy 做一次极轻量的可用性检查（不读全表），给 /api/health 用。
func (d *DB) Healthy() error {
	var one int
	return d.sql.QueryRow(`SELECT 1`).Scan(&one)
}

// HasEnabledRules 只查 rules 表判断有没有启用规则（不 Load 整库）。
//
// 给 cmd/arbiter 的 60s ticker 用：没有启用规则时不必采样探针（Windows 上要查
// 真实 GPU/内存/进程），也不必进规则推进分支。读失败按「没有」处理并返回 false：
// 下一轮再试，不能因为规则表查询失败把租约/抢占清理一起卡住。
func (d *DB) HasEnabledRules() bool {
	var n int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM rules WHERE enabled=1`).Scan(&n); err != nil {
		return false
	}
	return n > 0
}
