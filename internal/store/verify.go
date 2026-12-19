package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// RequiredTables 是 v2 库必须存在的表（verify 的「缺表」判据）。
//
// 与 store.go 里 schema 的 CREATE TABLE 列表保持一致：新增表时必须同步加到这里，
// 否则旧库缺失新表时 verify 不会报错。sqlite_sequence 之类 SQLite 自己维护的表不在其中。
var RequiredTables = []string{
	"meta", "settings", "resources", "blocks", "registry", "protected",
	"windows", "tasks", "leases", "debts", "signin_log", "rules", "events",
}

// VerifyCounts 是 verify 报告里的实体计数（与原 verify 输出逐项对应）。
type VerifyCounts struct {
	Blocks    int `json:"blocks"`
	Tasks     int `json:"tasks"`
	Leases    int `json:"leases"`
	Debts     int `json:"debts"`
	Registry  int `json:"registry"`
	Protected int `json:"protected"`
	SigninLog int `json:"signinLog"`
	Rules     int `json:"rules"`
}

// VerifyReport 是一次只读校验的完整结果。
//
// OK 为 false 时 Problems 逐条列出原因；SchemaVersion 为 -1 表示读不到（缺 meta 表）。
type VerifyReport struct {
	Path                  string       `json:"path"`
	OK                    bool         `json:"ok"`
	SchemaVersion         int          `json:"schemaVersion"`
	ExpectedSchemaVersion int          `json:"expectedSchemaVersion"`
	IntegrityCheck        string       `json:"integrityCheck"`
	Tables                []string     `json:"tables"`
	MissingTables         []string     `json:"missingTables,omitempty"`
	Counts                VerifyCounts `json:"counts"`
	TermStart             string       `json:"termStart"`
	Problems              []string     `json:"problems,omitempty"`
}

// OpenReadOnly 以只读方式打开一个**已存在**的库，绝不创建任何文件。
//
// 语义（T51/T84 共用底层实现）：
//   - 文件不存在 → 直接报错，不建库、不建目录；
//   - 一律 file: URI + mode=ro（modernc 驱动对普通文件名会丢弃查询串，?!mode=ro
//     会被静默忽略并按「读写+创建」打开，见 readOnlyDSN 的注释）；
//   - 没有 -wal 时追加 immutable=1：库内容全在主文件，SQLite 完全不碰 -shm/-wal，
//     数据目录即便只读（收紧 ACL 后）也能校验，且不可能新写文件；
//   - 打开后立刻读一次 sqlite_master，把「不是 SQLite 文件 / 无法打开」这类错误
//     在 Open 阶段暴露（sql.Open 本身是惰性的）。
//
// 结构检查不在这里做：`arbiter verify` 要看全表清单（缺表要如实报告），
// `arbiter audit verify` 的 events/哈希列检查在 OpenAuditReadOnly 里。
func OpenReadOnly(path string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("解析库路径失败：%w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("库文件不存在：%s（verify 只读打开，不会新建库）", abs)
		}
		return nil, fmt.Errorf("库文件不可访问：%w", err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("库路径是目录而不是文件：%s", abs)
	}

	db, err := sql.Open("sqlite", readOnlyDSN(abs))
	if err != nil {
		return nil, fmt.Errorf("只读打开失败：%w", err)
	}
	db.SetMaxOpenConns(1)
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master`).Scan(&n); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("只读打开失败：%w", err)
	}
	return &DB{sql: db, path: abs, readonly: true}, nil
}

// Verify 对当前（只读）连接做一次结构校验，期望库处于当前程序版本 SchemaVersion。
func (d *DB) Verify() (*VerifyReport, error) {
	return d.VerifyExpected(SchemaVersion)
}

// VerifyExpected 与 Verify 相同，但期望的库结构版本由调用方指定。
//
// 用途：迁移/降级演练里，回滚到 v1 的库要用 -expect-schema 1 校验；常规 verify 用
// Verify()（期望当前 SchemaVersion）。report.ExpectedSchemaVersion 如实记录期望值。
func (d *DB) VerifyExpected(expect int) (*VerifyReport, error) {
	rep := &VerifyReport{
		Path:                  d.path,
		SchemaVersion:         -1,
		ExpectedSchemaVersion: expect,
	}

	integrity, ierr := d.integrityCheck()
	rep.IntegrityCheck = integrity
	if !strings.EqualFold(strings.TrimSpace(integrity), "ok") {
		msg := "PRAGMA integrity_check 未通过"
		if integrity != "" {
			msg += "：" + integrity
		}
		if ierr != nil {
			msg += "（" + ierr.Error() + "）"
		}
		rep.Problems = append(rep.Problems, msg)
	}

	tables, err := d.tableNames()
	if err != nil {
		return nil, fmt.Errorf("读取表清单失败：%w", err)
	}
	rep.Tables = tables
	present := make(map[string]bool, len(tables))
	for _, t := range tables {
		present[t] = true
	}
	for _, want := range RequiredTables {
		if !present[want] {
			rep.MissingTables = append(rep.MissingTables, want)
		}
	}
	if len(rep.MissingTables) > 0 {
		rep.Problems = append(rep.Problems, "缺少表："+strings.Join(rep.MissingTables, "、"))
	}

	if present["meta"] {
		ver, verr := d.StoredSchemaVersion()
		if verr != nil {
			rep.Problems = append(rep.Problems, "读取 schemaVersion 失败："+verr.Error())
		} else {
			rep.SchemaVersion = ver
			if ver != expect {
				rep.Problems = append(rep.Problems,
					fmt.Sprintf("schema 版本不匹配：库内 %d，期望 %d", ver, expect))
			}
		}
		if ts, terr := d.meta("timetable.termStart"); terr == nil && ts != "" {
			// meta 里有排课用的学期开始日；与旧 verify 输出（settings.termStart）保持
			// 一致优先用 settings 行的值，meta 只作为兜底（例如 settings 行损坏缺失）。
			rep.TermStart = ts
		}
	}
	if present["settings"] {
		var raw []byte
		err := d.sql.QueryRow(`SELECT data FROM settings WHERE id=1`).Scan(&raw)
		switch {
		case err == sql.ErrNoRows:
			// 没有 settings 行：与 Load 的语义一致（零值设置），不算结构问题。
		case err != nil:
			rep.Problems = append(rep.Problems, "读取 settings 失败："+err.Error())
		default:
			var s core.Settings
			if err := json.Unmarshal(raw, &s); err != nil {
				rep.Problems = append(rep.Problems, "settings 数据不是合法 JSON："+err.Error())
			} else {
				rep.TermStart = s.TermStart
			}
		}
	}

	// 计数失败按「校验问题」记，而不是直接返回错误：这样损坏报告里不会丢掉
	// 前面已经查出来的 integrity / 缺表结论。
	d.fillCounts(rep, present)
	rep.OK = len(rep.Problems) == 0
	return rep, nil
}

// integrityCheck 跑 PRAGMA integrity_check 并把所有结果行拼成一段文本。
//
// 损坏的库不只有「结果为非 ok」一种形态：结构坏到读不动时 Query 本身会返回
// "database disk image is malformed"，或遍历到一半 rows.Err() 才报错 —— 两种
// 情况都要把已读到的行与错误一起带出去，由 Verify 判为不通过。
func (d *DB) integrityCheck() (string, error) {
	rows, err := d.sql.Query(`PRAGMA integrity_check`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return strings.Join(lines, "; "), err
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return strings.Join(lines, "; "), err
	}
	return strings.Join(lines, "; "), nil
}

// tableNames 返回库里实际的表名（排序，含 SQLite 自己建的 sqlite_sequence）。
func (d *DB) tableNames() ([]string, error) {
	rows, err := d.sql.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// fillCounts 统计各实体数量；表不存在时跳过（缺表已经记进 Problems），
// 单表统计失败也记进 Problems 而不中断其它检查。
func (d *DB) fillCounts(rep *VerifyReport, present map[string]bool) {
	targets := []struct {
		table string
		dst   *int
	}{
		{"blocks", &rep.Counts.Blocks},
		{"tasks", &rep.Counts.Tasks},
		{"leases", &rep.Counts.Leases},
		{"debts", &rep.Counts.Debts},
		{"registry", &rep.Counts.Registry},
		{"protected", &rep.Counts.Protected},
		{"signin_log", &rep.Counts.SigninLog},
		{"rules", &rep.Counts.Rules},
	}
	for _, t := range targets {
		if !present[t.table] {
			continue
		}
		var n int
		if err := d.sql.QueryRow(`SELECT COUNT(*) FROM ` + t.table).Scan(&n); err != nil {
			rep.Problems = append(rep.Problems,
				fmt.Sprintf("统计 %s 失败：%v", t.table, err))
			continue
		}
		*t.dst = n
	}
}

// VerifyRestoredState 是 R3-V6 C26：恢复/回滚成功后、解除冻结前的**只读**核验。
// 由 handleRestore 在 WithMaintenance 持锁回调内调用：不取 writeGate/auditGate（避免重入），
// 只使用当前连接的只读查询（VerifyExpected / Load / VerifyAuditChain）与基本状态不变量；
// 任一失败都必须保持冻结/拒绝放行，由调用方决定受控回滚或留冻。
func (d *DB) VerifyRestoredState() error {
	rep, err := d.VerifyExpected(SchemaVersion)
	if err != nil {
		return fmt.Errorf("结构与完整性核验失败：%w", err)
	}
	if rep == nil || !rep.OK {
		if rep == nil {
			return fmt.Errorf("结构与完整性核验失败：无报告")
		}
		return fmt.Errorf("结构与完整性核验失败：%s", strings.Join(rep.Problems, "；"))
	}
	st, err := d.Load()
	if err != nil {
		return fmt.Errorf("业务状态解码失败：%w", err)
	}
	if res, err := d.VerifyAuditChain(); err != nil {
		return fmt.Errorf("审计链核验失败：%w", err)
	} else if !res.OK {
		return fmt.Errorf("审计链校验未通过（badIndex=%d：%s）", res.BadIndex, res.Reason)
	}
	// 必要不变量（共享给在线核验与 recover 候选重开；R3-V7 C32/C33）。
	if err := VerifyBusinessRelations(st); err != nil {
		return err
	}
	return nil
}

// VerifyBusinessRelations 是 R3-V7 C32/C33 的**共享只读**业务关系最小检查。
// 普通租约沿用任务引用；归还租约（debts/repay.go 契约：Lease.TaskID=Debt.ID、
// Debt.State=repaying、Debt.RestoreLeaseID=Lease.ID，且不建同 ID 任务）仅在这三项
// 完全一致时才合法。不按字符串前缀放行、不忽略全部缺失任务、不清租约/删债务/跳过核验。
func VerifyBusinessRelations(st *core.State) error {
	taskIDs := make(map[string]bool, len(st.Tasks))
	for i := range st.Tasks {
		id := st.Tasks[i].ID
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("状态不变量失败：存在空任务 ID（索引 %d）", i)
		}
		if taskIDs[id] {
			return fmt.Errorf("状态不变量失败：任务 ID 重复 %s", id)
		}
		taskIDs[id] = true
	}
	debtByID := make(map[string]*core.Debt, len(st.Debts))
	for i := range st.Debts {
		d := &st.Debts[i]
		if strings.TrimSpace(d.ID) == "" {
			return fmt.Errorf("状态不变量失败：存在空债务 ID（索引 %d）", i)
		}
		if debtByID[d.ID] != nil {
			return fmt.Errorf("状态不变量失败：债务 ID 重复 %s", d.ID)
		}
		debtByID[d.ID] = d
	}
	leaseIDs := make(map[string]bool, len(st.Leases))
	leaseByID := make(map[string]*core.Lease, len(st.Leases))
	for i := range st.Leases {
		l := &st.Leases[i]
		if strings.TrimSpace(l.ID) == "" {
			return fmt.Errorf("状态不变量失败：存在空租约 ID（索引 %d）", i)
		}
		if leaseIDs[l.ID] {
			return fmt.Errorf("状态不变量失败：租约 ID 重复 %s", l.ID)
		}
		leaseIDs[l.ID] = true
		leaseByID[l.ID] = l
		if l.TaskID == "" {
			continue
		}
		if taskIDs[l.TaskID] {
			continue // 普通租约：任务引用
		}
		// 归还租约：债务身份、归还状态、租约 ID 与债务回指三者一致才合法。
		if d := debtByID[l.TaskID]; d != nil && d.State == core.DebtRepaying && d.RestoreLeaseID == l.ID {
			continue
		}
		return fmt.Errorf("状态不变量失败：租约 %s 引用不存在的任务 %s（且不构成合法归还租约）", l.ID, l.TaskID)
	}
	// R3-V8 / C1 R3-V7 §2.1：反向核对债务回指。若 RestoreLeaseID 还能找到租约，
	// 该租约必须确实是本债务的归还租约（TaskID=债务 ID 且不存在同 ID 任务），
	// 不能错指普通任务租约或另一债务的租约；目标已过期/消失（历史债务）仍允许。
	for i := range st.Debts {
		d := &st.Debts[i]
		if d.RestoreLeaseID == "" {
			continue
		}
		l := leaseByID[d.RestoreLeaseID]
		if l == nil {
			continue // 目标已过期/消失：不要求所有历史债务仍持租
		}
		if l.TaskID != d.ID || taskIDs[l.TaskID] {
			return fmt.Errorf("状态不变量失败：债务 %s 的 RestoreLeaseID %s 指向不属于该债务的租约（租约 TaskID=%s）", d.ID, l.ID, l.TaskID)
		}
	}
	for name, r := range st.Resources {
		if r.Capacity < 0 {
			return fmt.Errorf("状态不变量失败：资源 %s 容量为负 %d", name, r.Capacity)
		}
	}
	return nil
}
