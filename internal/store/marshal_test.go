package store

import (
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestMustJSONReturnsErrorInsteadOfPanic 是 T76 的核心回归：
// 不可序列化的值必须返回 error，绝不能 panic（一次写失败曾能崩掉常驻服务）。
func TestMustJSONReturnsErrorInsteadOfPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("mustJSON 不应 panic：%v", r)
		}
	}()

	raw, err := mustJSON(func() {})
	if err == nil {
		t.Fatalf("不可序列化值应返回 error")
	}
	if raw != "" {
		t.Fatalf("失败时不应返回值：%q", raw)
	}
	if err.Error() == "" {
		t.Fatal("错误信息不应为空（要能定位是序列化失败）")
	}

	// 正常值语义不变（JSON 原样、无多余转义）。
	raw, err = mustJSON(map[string]int{"a": 1})
	if err != nil {
		t.Fatalf("正常值不应失败：%v", err)
	}
	if raw != `{"a":1}` {
		t.Fatalf("正常值序列化结果变了：%q", raw)
	}
}

// TestExecJSONPropagatesMarshalError：写事务里序列化失败按普通 error 返回，
// 事务仍可用（证明失败路径没有用 panic 打断调用方）。
func TestExecJSONPropagatesMarshalError(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatalf("开事务失败：%v", err)
	}
	defer tx.Rollback()

	if err := execJSON(tx, `INSERT INTO settings(id,data) VALUES(1,?)`, func() {}); err == nil {
		t.Fatalf("不可序列化值应返回 error")
	}
	// 事务没被 panic 打断：同一事务里继续写合法数据并提交。
	if err := execJSON(tx, `INSERT INTO settings(id,data) VALUES(1,?)`, core.Settings{AIAccessMode: "readonly"}); err != nil {
		t.Fatalf("合法值应能继续写入：%v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交失败：%v", err)
	}
	st, err := db.Settings()
	if err != nil {
		t.Fatalf("读回设置失败：%v", err)
	}
	if st.AIAccessMode != "readonly" {
		t.Fatalf("写回的数据不对：%+v", st)
	}
}

// TestSaveReturnsErrorNotPanicOnWriteFailure：底层写失败（这里直接关库）只返回 error，
// 不 panic —— Save 是所有 API 写的必经路径，不能有 panic 出口。
func TestSaveReturnsErrorNotPanicOnWriteFailure(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关库失败：%v", err)
	}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Save 写失败不应 panic：%v", r)
		}
	}()
	if err := db.Save(&core.State{}); err == nil {
		t.Fatalf("库已关闭时 Save 应返回 error")
	}
}
