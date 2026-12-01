// Package store 负责持久化：SQLite（modernc.org/sqlite，纯 Go 免 cgo）、建表迁移、
// 以及从 v1 的 state.json 导入。
//
// 第一版策略：关键列（id/status/holder/expires_at…）单独建列便于以后查询，
// 完整对象仍以 data JSON 保存，保证往返无损。
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

CREATE TABLE IF NOT EXISTS events (
  id   INTEGER PRIMARY KEY AUTOINCREMENT,
  at   TEXT,
  kind TEXT,
  data TEXT
);
`

// DB 是 store 的句柄。
type DB struct {
	sql  *sql.DB
	path string
	mu   sync.Mutex // 串行化所有「读-改-写」，避免丢更新
}

// Open 打开（不存在则创建）数据库并跑迁移。
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建目录失败：%w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败：%w", err)
	}
	db.SetMaxOpenConns(1) // SQLite 写并发有限，单连接最省心
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("建表失败：%w", err)
	}
	return &DB{sql: db, path: path}, nil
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

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Save 全量替换保存（单事务）。
func (d *DB) Save(st *core.State) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, t := range []string{"settings", "resources", "blocks", "registry", "protected", "windows", "tasks", "leases", "debts", "signin_log"} {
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

	if _, err := tx.Exec(`INSERT INTO settings(id,data) VALUES(1,?)`, mustJSON(st.Settings)); err != nil {
		return err
	}
	for name, r := range st.Resources {
		if _, err := tx.Exec(`INSERT INTO resources(name,data) VALUES(?,?)`, name, mustJSON(r)); err != nil {
			return err
		}
	}
	for _, b := range st.Timetable.Blocks {
		if _, err := tx.Exec(`INSERT INTO blocks(id,policy,source,data) VALUES(?,?,?,?)`,
			b.ID, string(b.Policy), b.Source, mustJSON(b)); err != nil {
			return err
		}
	}
	for _, e := range st.Registry {
		if _, err := tx.Exec(`INSERT INTO registry(name,enabled,data) VALUES(?,?,?)`,
			e.Name, boolInt(e.Enabled), mustJSON(e)); err != nil {
			return err
		}
	}
	for _, p := range st.Protected {
		if _, err := tx.Exec(`INSERT INTO protected(id,enabled,data) VALUES(?,?,?)`,
			p.ID, boolInt(p.Enabled), mustJSON(p)); err != nil {
			return err
		}
	}
	for _, w := range st.Reserved {
		if _, err := tx.Exec(`INSERT INTO windows(kind,id,data) VALUES('reserved',?,?)`, w.ID, mustJSON(w)); err != nil {
			return err
		}
	}
	for _, w := range st.SigninWindows {
		if _, err := tx.Exec(`INSERT INTO windows(kind,id,data) VALUES('signin',?,?)`, w.ID, mustJSON(w)); err != nil {
			return err
		}
	}
	for _, t := range st.Tasks {
		if _, err := tx.Exec(`INSERT INTO tasks(id,status,data) VALUES(?,?,?)`,
			t.ID, string(t.Status), mustJSON(t)); err != nil {
			return err
		}
	}
	for _, l := range st.Leases {
		if _, err := tx.Exec(`INSERT INTO leases(id,task_id,expires_at,data) VALUES(?,?,?,?)`,
			l.ID, l.TaskID, l.ExpiresAt.Format(), mustJSON(l)); err != nil {
			return err
		}
	}
	for _, e := range st.SigninLog {
		if _, err := tx.Exec(`INSERT INTO signin_log(date,window_id,ok,data) VALUES(?,?,?,?)`,
			e.Date, e.WindowID, boolInt(e.OK), mustJSON(e)); err != nil {
			return err
		}
	}
	for _, dbt := range st.Debts {
		if _, err := tx.Exec(`INSERT INTO debts(id,holder,state,data) VALUES(?,?,?,?)`,
			dbt.ID, dbt.Holder, string(dbt.State), mustJSON(dbt)); err != nil {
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
// events 表在本功能之前就存在（id/at/kind/data 四列），这里只加读写方法、
// 不改表结构 —— 已部署的库直接可用，不需要迁移。
type Event struct {
	ID     int64  `json:"id"`
	At     string `json:"at"`
	Kind   string `json:"kind"`
	Actor  string `json:"actor,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// InsertEvent 追加一条审计事件。
//
// actor 与 detail 一起塞进 data 列的 JSON（{"actor":...,"detail":...}）：
// 表结构保持原样，未来换成结构化列时读侧也只改这个方法。
// detail 由调用方决定内容（本仓库放 JSON 字符串，便于事后解析旧值→新值）。
// at 用 "2006-01-02T15:04:05"（与 core.Time.Format 一致）。
func (d *DB) InsertEvent(kind, actor, detail, at string) error {
	payload, err := json.Marshal(map[string]string{"actor": actor, "detail": detail})
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`INSERT INTO events(at,kind,data) VALUES(?,?,?)`, at, kind, string(payload))
	return err
}

// RecentEvents 读最近 limit 条审计事件（新的在前）；limit<=0 时按 50 处理。
//
// 只读方法：审计写过什么要能查，否则「记了事件」等于没记。不做分页 ——
// 数据量小（安全设置变更才写一条），要更多条就传更大的 limit。
func (d *DB) RecentEvents(limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.sql.Query(
		`SELECT id, COALESCE(at,''), COALESCE(kind,''), COALESCE(data,'') FROM events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var raw string
		if err := rows.Scan(&e.ID, &e.At, &e.Kind, &raw); err != nil {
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
