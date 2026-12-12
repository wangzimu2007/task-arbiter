package store

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// legacyFile 对应 v1 的 state.json 结构（只取 v2 需要的字段）。
type legacyFile struct {
	SchemaVersion int                        `json:"schemaVersion"`
	Settings      core.Settings              `json:"settings"`
	Resources     map[string]core.Resource   `json:"resources"`
	Tasks         []core.Task                `json:"tasks"`
	Leases        []core.Lease               `json:"leases"`
	Debts         []core.Debt                `json:"debts"`
	Protected     []core.Protected           `json:"protected"`
	Registry      []core.RegistryEntry       `json:"registry"`
	Reserved      []core.Window              `json:"reserved"`
	Calendar      []core.LegacyCalendarEvent `json:"calendar"`
	SigninWindows []core.Window              `json:"signinWindows"`
}

// StateFromLegacy 把 v1 state.json 的字节转成 v2 的 core.State。
//
// 转换规则（与 V2-PLAN 第十三节一致）：
//   - calendar[]  → 时间块，policy=free，source=semester（排在前面：只为界面/兼容顺序）
//   - reserved[]  → 时间块，policy=busy，source=manual（停用的不导入）
//   - 未覆盖时段默认 free
//   - 重叠裁决不看数组顺序，由 priority → 窄块 → busy → 晚开始 决定
func StateFromLegacy(raw []byte) (*core.State, error) {
	var lf legacyFile
	if err := json.Unmarshal(raw, &lf); err != nil {
		return nil, fmt.Errorf("解析 v1 state 失败：%w", err)
	}
	if lf.Resources == nil {
		lf.Resources = map[string]core.Resource{}
	}
	termStart := lf.Settings.TermStart
	tt := core.TimetableFromLegacy(lf.Calendar, lf.Reserved, termStart)

	st := &core.State{
		// v1 state.json 的 schemaVersion 是契约版本；库结构版本由 store 迁移框架管理，
		// 不是这个字段（见 core.StateVersion / store.SchemaVersion）。
		SchemaVersion: core.StateVersion,
		Settings:      lf.Settings,
		Resources:     lf.Resources,
		Tasks:         lf.Tasks,
		Leases:        lf.Leases,
		Debts:         lf.Debts,
		Protected:     lf.Protected,
		Registry:      lf.Registry,
		Reserved:      lf.Reserved,
		SigninWindows: lf.SigninWindows,
		Timetable:     tt,
	}
	return st, nil
}

// ImportLegacyFile 读文件并转换。
func ImportLegacyFile(path string) (*core.State, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：ImportLegacyFile 只由 cmd/arbiter import -from / serve -import 的本机 CLI 参数调用，非请求输入
	if err != nil {
		return nil, fmt.Errorf("读 v1 state 失败：%w", err)
	}
	return StateFromLegacy(raw)
}

// ImportLegacyInto 读 v1 state.json 并直接写进数据库。
func (d *DB) ImportLegacyInto(path string) (*core.State, error) {
	st, err := ImportLegacyFile(path)
	if err != nil {
		return nil, err
	}
	if err := d.Save(st); err != nil {
		return nil, fmt.Errorf("导入后保存失败：%w", err)
	}
	return st, nil
}
