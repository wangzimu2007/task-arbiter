package core

import "strings"

// RegistryModeBackground 是 RegistryEntry.Mode 的 background 值。
const RegistryModeBackground = "background"

// BackfillRegistryModes 为历史/新环境里 kind=runtime-batch 且 mode 为空的登记项
// 补上 background。只改字段，不参与准入/调度；返回被补的 name，便于审计。
//
// Runtime-Batch 系列有 GPU、无前台，属于后台批处理；补 mode 不改变其行为。
func BackfillRegistryModes(st *State) []string {
	if st == nil {
		return nil
	}
	var names []string
	for i := range st.Registry {
		e := &st.Registry[i]
		if strings.TrimSpace(e.Mode) != "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(e.Kind), "runtime-batch") {
			e.Mode = RegistryModeBackground
			names = append(names, e.Name)
		}
	}
	return names
}
