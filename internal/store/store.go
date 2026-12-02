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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	_ "modernc.org/sqlite"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// SchemaVersion 是当前库结构版本。
const SchemaVersion = 1

const schema = `
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;

CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
  id   INTEGER PRIMARY KEY CHECK (id = 1),
  data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS resources (
  name TEXT PRIMARY KEY,
  data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS blocks (
  id     TEXT PRIMARY KEY,
  policy TEXT NOT NULL,
  source TEXT,
  data   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS registry (
  name    TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS protected (
  id      TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS windows (
  kind TEXT NOT NULL,
  id   TEXT NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (kind, id)
);

CREATE TABLE IF NOT EXISTS tasks (
  id     TEXT PRIMARY KEY,
  status TEXT NOT NULL,
  data   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS leases (
  id         TEXT PRIMARY KEY,
  task_id    TEXT,
  expires_at TEXT,
  data       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS debts (
  id     TEXT PRIMARY KEY,
  holder TEXT,
  state  TEXT NOT NULL,
  data   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS signin_log (
  date      TEXT NOT NULL,
  window_id TEXT NOT NULL,
  ok        INTEGER NOT NULL,
  data      TEXT NOT NULL,
  PRIMARY KEY (date, window_id)
);

-- T24 规则引擎：一条规则一行的完整 JSON（与 tasks 同一套「关键列 + data JSON」形状）。
-- CREATE TABLE IF NOT EXISTS 在每次 Open 都跑，已部署的旧库打开即自动补表，无需迁移。
CREATE TABLE IF NOT EXISTS rules (
  id      TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

-- T51：审计日志防篡改哈希链。prev_hash / event_hash 两条新列只增不改；
-- 已部署的旧库由 Open 里的 migrateAuditChain 补列 + 按 id 顺序补链（见 audit_chain.go）。
CREATE TABLE IF NOT EXISTS events (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  at         TEXT,
  kind       TEXT,
  data       TEXT,
  prev_hash  TEXT NOT NULL DEFAULT '',
  event_hash TEXT NOT NULL DEFAULT ''
);
`

// DB 是 store 的句柄。
type DB struct {
	sql  *sql.DB
	path string
	mu   sync.Mutex // 串行化所有「读-改-写」，避免丢更新

	// auditMu 串行化审计事件的「读上一条哈希 + 写新事件」（T51）。
	//
	// 为什么单独一把锁、不共用 mu：审计写入可能发生在 d.Update(fn) 的 fn 里
	// （fn 持有 mu），共用会自锁；而 events 与业务状态是两张独立的表，
	// 用专用锁既保证链连续，又不影响业务事务的串行化粒度。
	auditMu sync.Mutex

	// readonly 表示这是只读连接（OpenReadOnly / verify 专用）：Save 直接拒绝，
	// 不依赖 SQLite 那层 "attempt to write a readonly database" 才发现写错对象。
	readonly bool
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

// Open 打开（不存在则创建）数据库并跑迁移。
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建目录失败：%w", err)
		}
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败：%w", err)
	}
	db.SetMaxOpenConns(1) // SQLite 写并发有限，单连接最省心
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("建表失败：%w", err)
	}
	d := &DB{sql: db, path: path}
	// T51：旧库补 prev_hash/event_hash 两列，并按 id 顺序把无哈希的历史事件接上链。
	// 放在 Open 里做（一次性迁移）：之后所有读路径都假设列存在、历史事件有哈希。
	if err := d.migrateAuditChain(); err != nil {
		db.Close()
		return nil, fmt.Errorf("审计链迁移失败：%w", err)
	}
	return d, nil
}

// Close 关闭数据库。
func (d *DB) Close() error { return d.sql.Close() }

// Path 返回数据库路径。
func (d *DB) Path() string { return d.path }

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
func (d *DB) Save(st *core.State) error {
	if d.readonly {
		return errors.New("只读连接不允许写库")
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, t := range []string{"settings", "resources", "blocks", "registry", "protected", "windows", "tasks", "leases", "debts", "signin_log", "rules"} {
		if _, err := tx.Exec("DELETE FROM " + t); err != nil {
			return err
		}
	}
	setMeta := func(k, v string) error {
		_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v)
		return err
	}
	if err := setMeta("schemaVersion", strconv.Itoa(SchemaVersion)); err != nil {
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
	return tx.Commit()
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
	st := &core.State{SchemaVersion: SchemaVersion, Resources: map[string]core.Resource{}}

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
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	return d.Save(st)
}

// UpdateIf 只在 changed 返回 true 时保存（过期清理用，避免每分钟空写）。
func (d *DB) UpdateIf(changed func(*core.State) bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	if !changed(st) {
		return nil
	}
	return d.Save(st)
}

// UpdateAlways 无论结果都保存（用于"返回 409 但确实写了标记"的场景，如让路请求）。
func (d *DB) UpdateAlways(fn func(*core.State)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.Load()
	if err != nil {
		return err
	}
	fn(st)
	return d.Save(st)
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
		if strings.HasSuffix(kind, "*") {
			conds = append(conds, "kind LIKE ?")
			args = append(args, strings.TrimSuffix(kind, "*")+"%")
		} else {
			conds = append(conds, "kind = ?")
			args = append(args, kind)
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
