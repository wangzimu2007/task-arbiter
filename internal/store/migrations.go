package store

// ---------- 数据库结构版本化迁移（T69） ----------
//
// 历史包袱：v1 时期「每次 Open 都执行一遍 CREATE TABLE IF NOT EXISTS」，等价于
// 没有版本概念 —— 加一列/加一个索引只能继续堆在 CREATE 语句里，旧库靠 IF NOT EXISTS
// 碰运气。本文件把结构变更整理成**显式迁移表**：
//
//   - baselineSchema 是 v1 基线（建表语句，仍然幂等，每次 Open 都跑）；
//   - migrations 是逐版本步骤：每个步骤把库从 v(N-1) 升到 vN，带可选的 Down（降级）；
//   - 每个步骤在**单独事务**里执行：步骤失败 → 该步骤 ROLLBACK，meta.schemaVersion
//     保持在上一个版本，进程报错退出；
//   - 真正要改库之前用 VACUUM INTO 生成一致性**快照备份**（路径见 MigrationReport.Backup），
//     备份失败就中止，一个字节都不改；
//   - 幂等：已经处于目标版本时什么都不做；重复 Open 不会重复执行迁移。
//
// 与 T51 审计链的关系：审计链补列/补链是**数据迁移**，有自己的一次性闸门
// （audit_chain.initializedAt），语义上不能重放，因此仍由 audit_chain.go 在 Open
// 末尾执行；本文件只负责结构版本。
//
// 与 API 契约的关系：/api/state 的 schemaVersion 字段是 v1 对拍契约，恒为
// core.StateVersion（1）；它与本文件的库结构版本**不是**同一个数字，见 core/doc.go。

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SchemaVersion 是当前程序支持的 SQLite 库结构版本（迁移框架的目标版本）。
//
// 升级步骤见 migrations；降级能力见各步骤的 Down。**改这个数字必须同时加一个
// migrations 条目**，否则迁移框架会报「缺少迁移步骤」并在启动时失败（宁可起不来，
// 也不要带着不认识的库结构继续跑）。
const SchemaVersion = 2

// BaselineVersion 是基线结构对应的版本（v1 的全部表，由 baselineSchema 建立）。
// 全新库/旧代码建的空库都从 0 补到 1，然后再执行 1→2… 的版本迁移。
const BaselineVersion = 1

// baselineSchema 是 v1 基线结构（建表语句）。保持全部 IF NOT EXISTS：它每次 Open
// 都幂等执行，用来兜住「旧库缺了后加的表（rules/events）」这类历史情况。
const baselineSchema = `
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
CREATE TABLE IF NOT EXISTS rules (
  id      TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL,
  data    TEXT NOT NULL
);

-- T51：审计日志防篡改哈希链。prev_hash / event_hash 两条新列只增不改；
-- 旧库由 audit_chain.go 的 migrateAuditChain 补列 + 按 id 顺序补链。
CREATE TABLE IF NOT EXISTS events (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  at         TEXT,
  kind       TEXT,
  data       TEXT,
  prev_hash  TEXT NOT NULL DEFAULT '',
  event_hash TEXT NOT NULL DEFAULT ''
);
`

// Migration 是一个版本迁移步骤：把库从 Version-1 升到 Version。
type Migration struct {
	// Version 是步骤执行后达到的库结构版本（必须从 BaselineVersion+1 连号）。
	Version int
	// Name 是便于人读/日志的短名。
	Name string
	// Up 在事务里执行升级；返回 error 时该事务回滚、版本不变。
	Up func(tx *sql.Tx) error
	// Down 在事务里执行降级；nil 表示该步骤不支持降级。
	Down func(tx *sql.Tx) error
}

// migrations 是显式迁移表（顺序 = 版本递增）。
//
// 规则：
//   - 版本必须从 BaselineVersion+1 开始连号，不允许跳号；
//   - 每个 Up 必须**幂等**（对已迁移结构再跑一次也不报错），这样失败重试安全；
//   - Down 只做「撤销结构变更」，不负责恢复数据（数据恢复用变更前快照备份）。
var migrations = []Migration{
	{
		Version: 2,
		Name:    "v2-query-indexes",
		Up:      migrateV2Up,
		Down:    migrateV2Down,
	},
}

// migrateV2Up 增加查询索引（只改索引，不碰数据；CREATE INDEX IF NOT EXISTS 幂等）。
func migrateV2Up(tx *sql.Tx) error {
	stmts := []string{
		`CREATE INDEX IF NOT EXISTS idx_events_kind_at ON events(kind, at)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status)`,
		`CREATE INDEX IF NOT EXISTS idx_leases_expires_at ON leases(expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_debts_state ON debts(state)`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("执行 %q 失败：%w", s, err)
		}
	}
	return nil
}

// migrateV2Down 撤销 v2 索引（DROP INDEX IF EXISTS 幂等；不动任何业务数据）。
func migrateV2Down(tx *sql.Tx) error {
	stmts := []string{
		`DROP INDEX IF EXISTS idx_events_kind_at`,
		`DROP INDEX IF EXISTS idx_tasks_status`,
		`DROP INDEX IF EXISTS idx_leases_expires_at`,
		`DROP INDEX IF EXISTS idx_debts_state`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("执行 %q 失败：%w", s, err)
		}
	}
	return nil
}

// MigrationInfo 是迁移表的外部只读视图（CLI/docs 用，不暴露函数）。
type MigrationInfo struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	HasDown bool   `json:"hasDown"`
}

// SchemaMigrations 返回当前程序全部结构迁移步骤（按版本升序）。
func SchemaMigrations() []MigrationInfo {
	out := make([]MigrationInfo, 0, len(migrations))
	for _, m := range migrations {
		out = append(out, MigrationInfo{Version: m.Version, Name: m.Name, HasDown: m.Down != nil})
	}
	return out
}

// migrationFor 找版本 v 的迁移步骤；找不到返回 nil。
func migrationFor(v int) *Migration {
	for i := range migrations {
		if migrations[i].Version == v {
			return &migrations[i]
		}
	}
	return nil
}

// MigrationStep 是一次实际执行过的迁移步骤（报告用）。
type MigrationStep struct {
	Version   int    `json:"version"`
	Name      string `json:"name"`
	Direction string `json:"direction"` // up / down
}

// MigrationReport 是 MigrateTo / Open 的迁移结果。
type MigrationReport struct {
	Path   string          `json:"path"`
	From   int             `json:"from"`
	To     int             `json:"to"` // 目标版本；失败时为失败发生在的步骤之前的目标
	Steps  []MigrationStep `json:"steps"`
	Backup string          `json:"backup,omitempty"` // 变更前一致性快照；没有改动时为空
	Noop   bool            `json:"noop"`             // 本来就处于目标版本
}

// OpenOptions 控制 Open 的行为。
type OpenOptions struct {
	// TargetVersion 是打开后要达到的库结构版本；0 表示当前 SchemaVersion。
	// 小于当前版本 = 降级（需要对应步骤有 Down），演练/回滚工具用。
	TargetVersion int
	// SkipMigrations 只建基线并把版本补到 1，不执行版本迁移（migrate 命令本身用：
	// 先看清当前版本，再显式 MigrateTo，避免 Open 擅自把库升级）。
	SkipMigrations bool
}

// migrationFailHook 仅供测试注入迁移失败（验证「步骤回滚 + 版本不变 + 有备份」）。
// 生产恒为 nil。
var migrationFailHook func(version int, direction string) error

// SetMigrationFailHookForTest 供跨包测试注入一次迁移失败（验证恢复后迁移失败回滚）。
// 生产代码不得调用；测试结束应传 nil 复位。
func SetMigrationFailHookForTest(fn func(version int, direction string) error) {
	migrationFailHook = fn
}

// SchemaVersionAt 只读指定 SQLite 文件（备份快照）的 meta.schemaVersion；不迁移、不改库。
// 用于恢复前预检：备份版本高于当前支持版本时必须在替换主库前拒绝（R2-08 / R3-V1 C2）。
func SchemaVersionAt(path string) (int, error) {
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return 0, fmt.Errorf("打开备份库失败：%w", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	var raw string
	err = db.QueryRow(`SELECT value FROM meta WHERE key='schemaVersion'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("读取备份 schemaVersion 失败：%w", err)
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("备份 schemaVersion 不是整数（%q）：%w", raw, err)
	}
	return v, nil
}

// OpenWithOptions 打开（不存在则创建）数据库，建基线并按选项迁移。
//
// 顺序：PRAGMA（事务外）→ 基线 DDL + 版本补 1（事务）→ 版本迁移 → 审计链数据迁移。
// 任何一步失败都会关闭连接并返回错误（服务宁可起不来，也不带着坏结构跑）。
func OpenWithOptions(path string, opt OpenOptions) (*DB, error) {
	// R3-V5 C22：打开 SQLite / 执行 PRAGMA 之前检查持久停写哨兵（存在即拒绝写启动）。
	if err := precheckFreezeMarker(path); err != nil {
		return nil, err
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("创建目录失败：%w", err)
		}
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败：%w", err)
	}
	db.SetMaxOpenConns(1) // SQLite 写并发有限，单连接最省心
	if _, err := db.Exec(schemaPragmas); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("设置 PRAGMA 失败：%w", err)
	}
	d := &DB{sql: db, path: path}
	// R3-V4 C10：停写哨兵优先于任何迁移/初始化写；存在哨兵则拒绝启动（保全现场）。
	if err := d.initFreezeSentinel(); err != nil {
		_ = db.Close()
		return nil, err
	}

	stored, err := d.bootstrapSchema()
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	if !opt.SkipMigrations {
		target := opt.TargetVersion
		if target == 0 {
			target = SchemaVersion
		}
		rep, merr := d.MigrateTo(target)
		if merr != nil {
			_ = db.Close()
			if rep != nil && rep.Backup != "" {
				return nil, fmt.Errorf("库结构迁移失败（库仍停在 v%d，变更前备份：%s）：%w",
					rep.From, rep.Backup, merr)
			}
			return nil, fmt.Errorf("库结构迁移失败：%w", merr)
		}
		if len(rep.Steps) > 0 {
			log.Printf("库结构迁移：v%d → v%d，执行 %d 步（%s）；变更前备份：%s",
				rep.From, rep.To, len(rep.Steps), rep.Steps[0].Name, backupOrNone(rep.Backup))
		}
	} else {
		d.version = stored
	}

	// T51：旧库补 prev_hash/event_hash 两列，并按 id 顺序把无哈希的历史事件接上链。
	// 放在结构迁移之后：必要时它依赖 events 表存在。
	if err := d.migrateAuditChain(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("审计链迁移失败：%w", err)
	}
	return d, nil
}

func backupOrNone(p string) string {
	if p == "" {
		return "无（不需要）"
	}
	return p
}

// bootstrapSchema 幂等建基线并把版本补到 1，返回补完后的版本。
//
// 保护规则：库内版本高于程序支持版本（旧程序打开新库）时直接拒绝，不做任何写操作，
// 避免旧代码把新结构当成自己认识的版本继续全量覆盖写。
func (d *DB) bootstrapSchema() (int, error) {
	// 先只读探测：meta 表存在时先把版本读出来，未来版本库在写基线之前就拒绝。
	hasMeta, err := d.tableExists("meta")
	if err != nil {
		return 0, fmt.Errorf("读取表清单失败：%w", err)
	}
	if hasMeta {
		v, verr := d.StoredSchemaVersion()
		if verr != nil {
			return 0, fmt.Errorf("读取库结构版本失败：%w", verr)
		}
		if v > SchemaVersion {
			return 0, fmt.Errorf(
				"库结构版本 v%d 高于本程序支持的 v%d：请升级程序，禁止用旧程序打开新库",
				v, SchemaVersion)
		}
	}

	tx, err := d.sql.Begin()
	if err != nil {
		return 0, fmt.Errorf("开启建表事务失败：%w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(baselineSchema); err != nil {
		return 0, fmt.Errorf("建表失败：%w", err)
	}
	var raw string
	err = tx.QueryRow(`SELECT value FROM meta WHERE key='schemaVersion'`).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		raw = ""
	case err != nil:
		return 0, fmt.Errorf("读取 schemaVersion 失败：%w", err)
	}
	version, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil && strings.TrimSpace(raw) != "" {
		return 0, fmt.Errorf("schemaVersion 不是整数（%q）：%w", raw, err)
	}
	if version > SchemaVersion {
		return 0, fmt.Errorf(
			"库结构版本 v%d 高于本程序支持的 v%d：请升级程序，禁止用旧程序打开新库",
			version, SchemaVersion)
	}
	if version == 0 {
		// 新库，或旧代码「打开过但从未 Save」的库：基线就等于 v1。
		if err := setMetaTx(tx, "schemaVersion", strconv.Itoa(BaselineVersion)); err != nil {
			return 0, err
		}
		version = BaselineVersion
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交建表事务失败：%w", err)
	}
	d.version = version
	return version, nil
}

// tableExists 判断表是否存在（只读探测）。
func (d *DB) tableExists(name string) (bool, error) {
	var n int
	err := d.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MigrateTo 把库结构迁移到 target 版本（target 小于当前 = 降级）。
//
// 语义：
//   - 已经等于 target：Noop，不写库、不备份；
//   - 需要改动时先 VACUUM INTO 生成一致性快照（备份失败即中止，不做任何结构变更）；
//   - 每个步骤在单独事务里执行：Up/Down 失败 → 该步骤回滚，meta.schemaVersion 保持
//     在上一个版本；报告里带已完成步骤与备份路径；
//   - 返回的 error 只在「无法迁移」时非 nil；部分完成时 From/Steps 如实反映。
func (d *DB) MigrateTo(target int) (*MigrationReport, error) {
	if d.readonly {
		return nil, fmt.Errorf("只读连接不允许迁移")
	}
	if err := d.checkWrite(); err != nil {
		return nil, err
	}
	if target < BaselineVersion || target > SchemaVersion {
		return nil, fmt.Errorf("目标版本 v%d 超出支持范围 v%d..v%d",
			target, BaselineVersion, SchemaVersion)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	current, err := d.StoredSchemaVersion()
	if err != nil {
		return nil, fmt.Errorf("读取当前库结构版本失败：%w", err)
	}
	if current == 0 {
		current = BaselineVersion
	}
	rep := &MigrationReport{Path: d.path, From: current, To: target}
	if current == target {
		rep.Noop = true
		d.version = current
		return rep, nil
	}

	// 变更前备份：有数据或降级时都备份（新建空库从 1 升 2 不需要，避免每台新机器
	// 都留一堆空 .bak 文件）。
	if needBackup(current, target, d.hasAnyData()) {
		backup := d.backupPath(current, target)
		if err := d.vacuumInto(backup); err != nil {
			return nil, fmt.Errorf("生成迁移前备份失败（未做任何结构变更）：%w", err)
		}
		rep.Backup = backup
	}

	if target > current {
		for v := current + 1; v <= target; v++ {
			m := migrationFor(v)
			if m == nil {
				return rep, fmt.Errorf("缺少 v%d → v%d 的迁移步骤（SchemaVersion=%d 与 migrations 不一致）",
					v-1, v, SchemaVersion)
			}
			if err := d.applyMigrationStep(m, "up"); err != nil {
				return rep, err
			}
			rep.Steps = append(rep.Steps, MigrationStep{Version: v, Name: m.Name, Direction: "up"})
		}
	} else {
		for v := current; v > target; v-- {
			m := migrationFor(v)
			if m == nil {
				return rep, fmt.Errorf("缺少 v%d 的降级步骤", v)
			}
			if m.Down == nil {
				return rep, fmt.Errorf("不支持降级：v%d → v%d 的步骤 %q 没有 Down", v, v-1, m.Name)
			}
			if err := d.applyMigrationStep(m, "down"); err != nil {
				return rep, err
			}
			rep.Steps = append(rep.Steps, MigrationStep{Version: v, Name: m.Name, Direction: "down"})
		}
	}
	return rep, nil
}

// applyMigrationStep 在单独事务里执行一个步骤并推进 meta.schemaVersion。
// 失败时该事务回滚，版本保持原值（调用方持有 d.mu）。
func (d *DB) applyMigrationStep(m *Migration, direction string) error {
	if migrationFailHook != nil {
		if err := migrationFailHook(m.Version, direction); err != nil {
			return fmt.Errorf("迁移 v%d（%s）被测试钩子中止：%w", m.Version, direction, err)
		}
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return fmt.Errorf("开启迁移事务失败：%w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if direction == "up" {
		if err := m.Up(tx); err != nil {
			return fmt.Errorf("迁移 v%d → v%d（%s）失败，已回滚：%w", m.Version-1, m.Version, m.Name, err)
		}
		if err := setMetaTx(tx, "schemaVersion", strconv.Itoa(m.Version)); err != nil {
			return err
		}
	} else {
		if err := m.Down(tx); err != nil {
			return fmt.Errorf("降级 v%d → v%d（%s）失败，已回滚：%w", m.Version, m.Version-1, m.Name, err)
		}
		if err := setMetaTx(tx, "schemaVersion", strconv.Itoa(m.Version-1)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交迁移 v%d 失败：%w", m.Version, err)
	}
	if direction == "up" {
		d.version = m.Version
	} else {
		d.version = m.Version - 1
	}
	return nil
}

// needBackup 判断本次迁移前是否需要生成快照。
func needBackup(current, target int, hasData bool) bool {
	if current == target {
		return false
	}
	if target < current {
		return true // 降级一定备份（Down 只撤结构，不保证数据可逆）
	}
	return hasData
}

// hasAnyData 粗判库内是否有用户数据（有就备份，没有就省掉空库备份）。
func (d *DB) hasAnyData() bool {
	for _, table := range []string{"events", "tasks", "leases", "debts", "signin_log"} {
		var n int
		if err := d.sql.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			// 表不存在/读失败：按「有数据」保守处理，宁可多备份一次。
			return true
		}
		if n > 0 {
			return true
		}
	}
	return false
}

// backupPath 生成不冲突的备份文件名：<db>.bak-v<from>-to-v<to>-<UTC 时间戳>。
func (d *DB) backupPath(from, to int) string {
	stamp := time.Now().UTC().Format("20060102T150405")
	base := fmt.Sprintf("%s.bak-v%d-to-v%d-%s", d.path, from, to, stamp)
	p := base
	for i := 2; ; i++ {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
		p = fmt.Sprintf("%s-%d", base, i)
	}
}

// setMetaTx 在事务里写 meta（INSERT OR REPLACE），MigrateTo/Save 共用。
func setMetaTx(tx *sql.Tx, key, value string) error {
	if _, err := tx.Exec(
		`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value); err != nil {
		return fmt.Errorf("写 meta[%s] 失败：%w", key, err)
	}
	return nil
}

// MigrationPlan 返回 from → to 的迁移计划（不做任何写操作，dry-run/list 用）。
func MigrationPlan(from, to int) ([]MigrationStep, error) {
	if from < BaselineVersion || to < BaselineVersion || from > SchemaVersion || to > SchemaVersion {
		return nil, fmt.Errorf("版本超出支持范围 v%d..v%d", BaselineVersion, SchemaVersion)
	}
	var steps []MigrationStep
	if to > from {
		for v := from + 1; v <= to; v++ {
			m := migrationFor(v)
			if m == nil {
				return nil, fmt.Errorf("缺少 v%d → v%d 的迁移步骤", v-1, v)
			}
			steps = append(steps, MigrationStep{Version: v, Name: m.Name, Direction: "up"})
		}
	} else if to < from {
		for v := from; v > to; v-- {
			m := migrationFor(v)
			if m == nil {
				return nil, fmt.Errorf("缺少 v%d 的降级步骤", v)
			}
			if m.Down == nil {
				return nil, fmt.Errorf("不支持降级：v%d → v%d 的步骤 %q 没有 Down", v, v-1, m.Name)
			}
			steps = append(steps, MigrationStep{Version: v, Name: m.Name, Direction: "down"})
		}
	}
	return steps, nil
}
