package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
)

// 备份 / 恢复的存储层原语（T32）。
//
// 为什么放在 store 包：快照（VACUUM INTO）与恢复（ATTACH 事务覆盖）都要直接操作
// 数据库连接，而 *sql.DB 是未导出字段；把这段 SQL 关进 store，外部只看到
// SnapshotTo / RestoreFrom 两个方法，不把 SQL 撒到 API 层。
//
// 两个不变式：
//   - 快照是一致性读快照（VACUUM INTO 在一个读事务里完成），**不需要停服务**；
//   - 恢复是「整表覆盖」且**全在一个事务里**，任何一步失败都 ROLLBACK，主库回到
//     恢复前的状态（调用方还会先在恢复前生成 pre-restore 快照，双保险）。

// backupTables 是快照 / 恢复涉及的业务表（顺序 = 建表顺序，父表在前）。
//
// 与 store.go 的 schema 一一对应：**新增表必须登记到这里**，否则旧快照恢复不到它
// （恢复只动这些表，其它表原样保留 —— 不认识的表不碰，避免删掉未来版本的数据）。
// sqlite_sequence 不在内：它是 SQLite 内部表，events 的 AUTOINCREMENT 会按
// max(id) 自动续号，不需要手动同步。
var backupTables = []string{
	"meta",
	"settings",
	"resources",
	"blocks",
	"registry",
	"protected",
	"windows",
	"tasks",
	"leases",
	"debts",
	"signin_log",
	// T24 规则引擎：规则表也要随快照备份/恢复，否则恢复后规则退回旧版本。
	"rules",
	"events",
}

// BackupTables 返回快照 / 恢复涉及的业务表名（副本，调用方可随意修改）。
func BackupTables() []string { return append([]string(nil), backupTables...) }

// quoteSQLString 把字符串包成 SQL 字面量（单引号加倍）。
//
// VACUUM INTO / ATTACH DATABASE 的路径就是 SQL 文本的一部分，不能用参数占位
// （SQLite 这两个语句的「文件名」位置虽然接受表达式，但驱动实现有差异，直接拼
// 字面量最稳）；因此这里必须正确转义，路径里出现单引号也不会打断语句。
// 表名/列名走白名单（backupTables 与快照里读出来的列），不存在注入面。
func quoteSQLString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// quoteIdent 把标识符包成双引号形式（内部双引号加倍）。
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// SnapshotTo 用 VACUUM INTO 把当前库写成一份一致性快照文件。
//
// 目标文件必须**不存在**（SQLite 会拒绝覆盖已有文件）；调用方负责选一个唯一文件名。
// 调用期间持有 d.mu：与「读-改-写」串行，避免 VACUUM 和正在提交的写事务撞上
// （WAL 下并发读也行，但串行最省心，快照本身只要几毫秒到几十毫秒）。
func (d *DB) SnapshotTo(path string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.vacuumInto(path)
}

// vacuumInto 是 SnapshotTo 的实现（调用方已持 d.mu）。
func (d *DB) vacuumInto(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("快照路径为空")
	}
	if _, err := d.sql.Exec(`VACUUM INTO ` + quoteSQLString(path)); err != nil { //nolint:gosec // VACUUM INTO 的文件名位置不支持绑定参数；path 由 internal/backup 生成（备份/临时目录+时间戳文件名），单引号已由 quoteSQLString 翻倍转义
		return fmt.Errorf("生成快照失败：%w", err)
	}
	return nil
}

// backupOptionalTables 是「后加的、允许旧快照缺失」的业务表。
//
// T24 的 rules 表是快照格式 v1 之后新增的：T24 之前生成的快照里没有它。
// 恢复旧快照时：
//   - 不因缺表报错（否则用户升级后回滚/恢复旧备份会直接失败）；
//   - 把主库这张表清空（旧快照代表的世界里没有规则）——不能保留「恢复前」的规则，
//     否则会出现「数据来自旧快照、规则却留在新版本」的混杂状态。
//
// 必选表（其余全部）缺一张仍在动主库之前失败，语义不变。
var backupOptionalTables = map[string]bool{
	"rules": true,
}

// RestoreFrom 用 ATTACH + 事务把快照里的业务表数据覆盖到主库。
//
// 语义：
//  1. ATTACH 快照文件为 backup_src；
//  2. 先校验快照里包含所有**必选**业务表（缺表直接报错，**一个字节都不改主库**）；
//     可选表（backupOptionalTables，后加的表）缺失时按空表处理；
//  3. BEGIN → 逐表 DELETE 主库数据 → 从 backup_src 整表 INSERT → COMMIT；
//     任何一步失败 ROLLBACK，主库保持恢复前状态；缺失的可选表只 DELETE（清空）；
//  4. DETACH。
//
// 不覆盖的表：sqlite_sequence（内部表，保留原值即可）、以及未来版本新增但本函数
// 不认识的表（不碰 = 不丢数据；调用方恢复后由 schemaVersion 决定是否需要迁移）。
func (d *DB) RestoreFrom(path string) (err error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("快照路径为空")
	}
	if err := d.checkWrite(); err != nil {
		return err
	}
	// 仅隔离测试：注入「回滚再次 RestoreWith 失败」（C10 双故障停写）；不影响 SnapshotTo。
	if err := restoreFromFailHookCheck(path); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	ctx := context.Background()
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return fmt.Errorf("取数据库连接失败：%w", err)
	}
	defer conn.Close()

	// ATTACH 的文件名同样拼字面量（转义见 quoteSQLString）。
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE `+quoteSQLString(path)+` AS backup_src`); err != nil {
		return fmt.Errorf("挂载快照失败：%w", err)
	}
	committed := false
	defer func() {
		_, derr := conn.ExecContext(ctx, `DETACH DATABASE backup_src`)
		if derr == nil {
			return
		}
		if committed {
			// 事务已提交：数据已生效；DETACH 失败不能把已提交恢复包装成“已回滚失败”
			// （R3-V5 C21/verifier P3-1）。记录警告，不再改返回值。
			log.Printf("警告：恢复事务已提交后卸载快照失败（数据已提交）：%v", derr)
			return
		}
		if err == nil {
			err = fmt.Errorf("卸载快照失败：%w", derr)
		}
	}()

	// 先校验表齐全：快照可能来自更早版本 / 被手工替换成别的库，缺表时必须在
	// 动主库之前失败。后加的可选表缺失时记下来，恢复阶段清空主库对应表。
	missingOptional := make([]string, 0, 1)
	for _, tbl := range backupTables {
		if err := ensureSnapshotTable(ctx, conn, tbl); err != nil {
			if backupOptionalTables[tbl] {
				missingOptional = append(missingOptional, tbl)
				continue
			}
			return err
		}
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启恢复事务失败：%w", err)
	}
	defer func() { _ = tx.Rollback() }() // COMMIT 成功后 Rollback 是空操作

	// 旧快照缺可选表：把主库那张表清空（旧快照代表的世界里没有这些数据）。
	for _, tbl := range missingOptional {
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+quoteIdent(tbl)); err != nil { //nolint:gosec // 表名来自 backupTables 固定白名单（missingOptional 是其子集），走 quoteIdent 双引号转义，无外部输入
			return fmt.Errorf("清空可选表 %s 失败（已回滚）：%w", tbl, err)
		}
	}
	for _, tbl := range backupTables {
		if containsString(missingOptional, tbl) {
			continue
		}
		if err := restoreTable(ctx, tx, tbl); err != nil {
			return fmt.Errorf("恢复表 %s 失败（已回滚）：%w", tbl, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交恢复事务失败（已回滚）：%w", err)
	}
	committed = true
	return nil
}

// ensureSnapshotTable 确认备份库里存在指定表。
func ensureSnapshotTable(ctx context.Context, conn *sql.Conn, table string) error {
	var n int
	err := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM backup_src.sqlite_master WHERE type='table' AND name=?`, table).Scan(&n)
	if err != nil {
		return fmt.Errorf("读取快照表清单失败：%w", err)
	}
	if n == 0 {
		return fmt.Errorf("快照不完整：缺少表 %s", table)
	}
	return nil
}

// containsString 判断字符串切片里是否含 want。
func containsString(list []string, want string) bool {
	for _, x := range list {
		if x == want {
			return true
		}
	}
	return false
}

// restoreTable 在事务里整表覆盖一张表。
//
// 列清单取「主库列 ∩ 快照列」：快照来自旧版本、少了一列时，主库那列走默认值
// （DDL 里都有 NOT NULL，缺列会在 INSERT 时报错 → 整个事务回滚，不会写半张表）。
// 快照里有主库没有的列则报错：说明快照比当前程序新，硬恢复会丢字段。
func restoreTable(ctx context.Context, tx *sql.Tx, table string) error {
	mainCols, err := tableColumns(ctx, tx, "main."+quoteIdent(table))
	if err != nil {
		return err
	}
	bakCols, err := tableColumns(ctx, tx, "backup_src."+quoteIdent(table))
	if err != nil {
		return err
	}
	bakSet := make(map[string]bool, len(bakCols))
	for _, c := range bakCols {
		bakSet[c] = true
	}
	mainSet := make(map[string]bool, len(mainCols))
	for _, c := range mainCols {
		mainSet[c] = true
	}
	var cols []string
	for _, c := range mainCols {
		if bakSet[c] {
			cols = append(cols, c)
		}
	}
	if len(cols) == 0 {
		return fmt.Errorf("主库与快照没有共同列")
	}
	for _, c := range bakCols {
		if !mainSet[c] {
			return fmt.Errorf("快照包含主库没有的列 %q（快照版本可能更新）", c)
		}
	}

	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quoteIdent(c)
	}
	colList := strings.Join(quoted, ", ")
	if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+quoteIdent(table)); err != nil { //nolint:gosec // 表名来自 backupTables 固定白名单，走 quoteIdent 双引号转义，无外部输入
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO main.`+quoteIdent(table)+` (`+colList+`) SELECT `+colList+` FROM backup_src.`+quoteIdent(table)) //nolint:gosec // 表名来自 backupTables 固定白名单、列名来自 SQLite Columns() 元数据，均经 quoteIdent 转义
	return err
}

// tableColumns 用一个 0 行查询读出表的列名（SELECT * LIMIT 0 的 Columns）。
//
// 不用 pragma_table_info：它在不同 SQLite 版本/驱动下对 schema 参数的支持有差异，
// 而 "SELECT * FROM <schema>.<table> LIMIT 0" 是标准 SQL、还顺带验证了表可读。
func tableColumns(ctx context.Context, tx *sql.Tx, qualified string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+qualified+` LIMIT 0`) //nolint:gosec // qualified 只有两个调用点，均为 "main."/"backup_src." + backupTables 白名单表名的 quoteIdent 结果
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	return cols, nil
}
