package store

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ClearResourcesInitialized 清除“资源已配置”标记（R3-V3 C17，仅供旧档导入缺少 resources
// 字段时使用）：Save 会把任意写入标成已配置，导入后需回退为“未配置”，以便首启播种默认。
func (d *DB) ClearResourcesInitialized() error {
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.sql.Exec(`DELETE FROM meta WHERE key='resources.initialized'`); err != nil {
		return fmt.Errorf("清除 resources.initialized 失败：%w", err)
	}
	return nil
}

// EnsureDefaultResources 是空机/新库的资源初始化（R2-02/03 / R3-V1 A2/A3）。
//
// 语义（区分未配置 / 显式零 / 真实占满）：
//   - meta.resources.initialized 已存在 → 已配置过（含用户显式设为全 0 或全空），绝不回填；
//   - 标记不存在但 resources 表已有行（旧库/导入）→ 只补标记，保留原资源；
//   - 标记不存在且 resources 为空（真正空机新库）→ 写入 defaults + 标记，返回 true。
//
// 仅由 serve/service 启动路径调用；单测/显式 Save 会写标记，不会意外触发默认播种。
func (d *DB) EnsureDefaultResources(defaults map[string]core.Resource) (bool, error) {
	d.writeGate.RLock()
	defer d.writeGate.RUnlock()
	if err := d.checkWrite(); err != nil {
		return false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.sql.Begin()
	if err != nil {
		return false, fmt.Errorf("开启资源初始化事务失败：%w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var raw string
	err = tx.QueryRow(`SELECT value FROM meta WHERE key='resources.initialized'`).Scan(&raw)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("读取 resources.initialized 失败：%w", err)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM resources`).Scan(&n); err != nil {
		return false, fmt.Errorf("读取 resources 表失败：%w", err)
	}
	seeded := false
	if n == 0 {
		for name, r := range defaults {
			if err := execJSON(tx, `INSERT INTO resources(name,data) VALUES(?,?)`, r, name); err != nil {
				return false, err
			}
		}
		seeded = true
	}
	if err := setMetaTx(tx, "resources.initialized", "1"); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交资源初始化失败：%w", err)
	}
	return seeded, nil
}
