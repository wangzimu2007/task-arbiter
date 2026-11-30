package store

import (
	"testing"
)

// FuzzStateFromLegacy：v1 的 state.json 是外部文件，任何内容都不能让导入 panic。
// 只要求"要么返回错误，要么返回一个可用的 State"，不校验语义。
func FuzzStateFromLegacy(f *testing.F) {
	f.Add([]byte(legacyFixture))
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"calendar":[{"weeks":"1-16"}],"reserved":[]}`))
	f.Add([]byte(`{"calendar":[{"weeks":[1,2,{"bad":1}]}]}`))
	f.Add([]byte(`{"tasks":[{"createdAt":"not-a-time"}]}`))
	f.Add([]byte(`{"leases":[{"expiresAt":null}]}`))
	f.Add([]byte(`{"debts":[{"chain":[{"at":""}]}]}`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		st, err := StateFromLegacy(raw)
		if err != nil {
			return // 报错是合法结果
		}
		if st == nil {
			t.Fatal("没有错误却返回 nil State")
		}
		// 成功解析后，时间块至少要是可用的结构（不 panic 即可）
		for i := range st.Timetable.Blocks {
			_ = st.Timetable.Blocks[i].Start
			_ = st.Timetable.Blocks[i].Weeks.IsEmpty()
		}
	})
}
