package store

import (
	"fmt"
	"path/filepath"
	"testing"
)

// openAuditDB 打开一个临时库（每个用例独立，不碰仓库数据）。
func openAuditDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedAuditEvents 按固定顺序写 8 条事件，覆盖 4 种 kind 前缀 / 2 种 actor / 2 天。
// 返回的切片下标 = 写入顺序（0 最早），查询结果应按 id 倒序（7 最新）。
func seedAuditEvents(t *testing.T, db *DB) {
	t.Helper()
	rows := []struct{ kind, actor, detail, at string }{
		{"backup_created", "desktop", `{"name":"arbiter-1.db"}`, "2026-12-01T09:00:00"},
		{"backup_created", "api", `{"name":"arbiter-2.db"}`, "2026-12-01T10:00:00"},
		{"backup_restored", "desktop", `{"name":"arbiter-1.db"}`, "2026-12-01T11:00:00"},
		{"security_preset_applied", "api", `{"preset":"offline"}`, "2026-12-01T12:00:00"},
		{"task_priority_pinned", "desktop", `{"id":"t1","pinned":"P0"}`, "2026-12-02T09:00:00"},
		{"task_approved", "desktop", `{"id":"t1","title":"任务"}`, "2026-12-02T10:00:00"},
		{"settings_updated", "api", `{"changes":[]}`, "2026-12-02T11:00:00"},
		{"task_deleted", "desktop", `{"id":"t2"}`, "2026-12-02T12:00:00"},
	}
	for _, r := range rows {
		if err := db.InsertEvent(r.kind, r.actor, r.detail, r.at); err != nil {
			t.Fatalf("写事件失败：%v", err)
		}
	}
}

// 分页 / 排序 / 精确 kind / 前缀 kind / actor / since / total 各维度。
func TestEventsPaginationAndFilters(t *testing.T) {
	db := openAuditDB(t)
	seedAuditEvents(t, db)

	// 默认（limit<=0 按 50）：全部 8 条，新的在前。
	all, total, err := db.Events(0, 0, "", "", "")
	if err != nil {
		t.Fatalf("Events 失败：%v", err)
	}
	if total != 8 || len(all) != 8 {
		t.Fatalf("默认查询应有 8 条、total=8，got len=%d total=%d", len(all), total)
	}
	if all[0].Kind != "task_deleted" || all[7].Kind != "backup_created" {
		t.Fatalf("应按 id 倒序（新→旧）：首 %q 尾 %q", all[0].Kind, all[7].Kind)
	}
	// actor/detail 从 data JSON 解出来（读侧与 RecentEvents 同一套语义）。
	if all[0].Actor != "desktop" || all[0].Detail != `{"id":"t2"}` {
		t.Fatalf("actor/detail 解码不对：%+v", all[0])
	}

	// 分页：第 1 页 3 条 / 第 2 页 3 条 / 越界页空但 total 不变。
	page1, total, err := db.Events(3, 0, "", "", "")
	if err != nil || total != 8 || len(page1) != 3 {
		t.Fatalf("第 1 页不对：err=%v total=%d len=%d", err, total, len(page1))
	}
	if page1[0].Kind != "task_deleted" || page1[1].Kind != "settings_updated" || page1[2].Kind != "task_approved" {
		t.Fatalf("第 1 页顺序不对：%+v", page1)
	}
	page2, total, err := db.Events(3, 3, "", "", "")
	if err != nil || total != 8 || len(page2) != 3 {
		t.Fatalf("第 2 页不对：err=%v total=%d len=%d", err, total, len(page2))
	}
	if page2[0].Kind != "task_priority_pinned" || page2[2].Kind != "backup_restored" {
		t.Fatalf("第 2 页顺序不对：%+v", page2)
	}
	page3, total, err := db.Events(3, 6, "", "", "")
	if err != nil || total != 8 || len(page3) != 2 {
		t.Fatalf("第 3 页应 2 条：err=%v total=%d len=%d", err, total, len(page3))
	}
	empty, total, err := db.Events(3, 99, "", "", "")
	if err != nil || total != 8 || len(empty) != 0 {
		t.Fatalf("越界页应空、total 仍 8：err=%v total=%d len=%d", err, total, len(empty))
	}

	// kind 精确匹配：backup_created 只有 2 条，新的在前。
	created, total, err := db.Events(50, 0, "backup_created", "", "")
	if err != nil || total != 2 || len(created) != 2 {
		t.Fatalf("kind 精确过滤不对：err=%v total=%d len=%d", err, total, len(created))
	}
	if created[0].At != "2026-12-01T10:00:00" || created[1].At != "2026-12-01T09:00:00" {
		t.Fatalf("kind 过滤结果顺序不对：%+v", created)
	}

	// kind 前缀匹配（"*" 结尾）：backup* 覆盖 created + restored 共 3 条。
	backups, total, err := db.Events(50, 0, "backup*", "", "")
	if err != nil || total != 3 || len(backups) != 3 {
		t.Fatalf("kind 前缀过滤不对：err=%v total=%d len=%d", err, total, len(backups))
	}

	// actor 过滤：desktop 5 条 / api 3 条（actor 在 data JSON 里）。
	desktop, total, err := db.Events(50, 0, "", "desktop", "")
	if err != nil || total != 5 || len(desktop) != 5 {
		t.Fatalf("actor=desktop 过滤不对：err=%v total=%d len=%d", err, total, len(desktop))
	}
	for _, e := range desktop {
		if e.Actor != "desktop" {
			t.Fatalf("actor 过滤混进别的 actor：%+v", e)
		}
	}
	// 组合过滤：actor=desktop + kind 前缀 backup* → 2 条（created/restored 各一）。
	combo, total, err := db.Events(50, 0, "backup*", "desktop", "")
	if err != nil || total != 2 || len(combo) != 2 {
		t.Fatalf("组合过滤不对：err=%v total=%d len=%d", err, total, len(combo))
	}

	// since 过滤（含边界）：12-02 起 4 条。
	since, total, err := db.Events(50, 0, "", "", "2026-12-02T00:00:00")
	if err != nil || total != 4 || len(since) != 4 {
		t.Fatalf("since 过滤不对：err=%v total=%d len=%d", err, total, len(since))
	}
	late, total, err := db.Events(50, 0, "", "", "2026-12-03T00:00:00")
	if err != nil || total != 0 || len(late) != 0 {
		t.Fatalf("since 超出范围应 0 条：err=%v total=%d len=%d", err, total, len(late))
	}
}

// 空库：items 是空数组（不是 nil/错误），total=0。
func TestEventsEmptyDB(t *testing.T) {
	db := openAuditDB(t)
	items, total, err := db.Events(50, 0, "", "", "")
	if err != nil {
		t.Fatalf("空库查询失败：%v", err)
	}
	if total != 0 || items == nil || len(items) != 0 {
		t.Fatalf("空库应返回空数组 + total=0：total=%d items=%v", total, items)
	}
}

// limit<=0 按 50 处理（与 RecentEvents 一致）。
func TestEventsDefaultLimit(t *testing.T) {
	db := openAuditDB(t)
	for i := 0; i < 60; i++ {
		if err := db.InsertEvent("settings_updated", "api", fmt.Sprintf(`{"i":%d}`, i), "2026-12-01T00:00:00"); err != nil {
			t.Fatalf("写事件失败：%v", err)
		}
	}
	items, total, err := db.Events(0, 0, "", "", "")
	if err != nil {
		t.Fatalf("Events 失败：%v", err)
	}
	if total != 60 || len(items) != 50 {
		t.Fatalf("limit<=0 应回 50 条、total=60，got len=%d total=%d", len(items), total)
	}
}

// data 列不是合法 JSON 的历史数据不能把 actor 过滤搞崩（json_valid 兜底）。
func TestEventsActorFilterToleratesBadJSON(t *testing.T) {
	db := openAuditDB(t)
	if err := db.InsertEvent("settings_updated", "api", `{"ok":true}`, "2026-12-01T00:00:00"); err != nil {
		t.Fatalf("写事件失败：%v", err)
	}
	// 直接塞一行坏 JSON（模拟历史手工数据 / 旧格式）。
	if _, err := db.sql.Exec(`INSERT INTO events(at,kind,data) VALUES(?,?,?)`,
		"2026-12-01T01:00:00", "legacy_event", "not-json"); err != nil {
		t.Fatalf("写坏 JSON 行失败：%v", err)
	}
	items, total, err := db.Events(50, 0, "", "api", "")
	if err != nil {
		t.Fatalf("actor 过滤遇到坏 JSON 不应报错：%v", err)
	}
	if total != 1 || len(items) != 1 || items[0].Kind != "settings_updated" {
		t.Fatalf("坏 JSON 行应被 actor 过滤排除：total=%d items=%+v", total, items)
	}
	// 不按 actor 过滤时坏 JSON 行仍可读（actor/detail 为空，不丢整行）。
	all, total, err := db.Events(50, 0, "", "", "")
	if err != nil || total != 2 || len(all) != 2 {
		t.Fatalf("无过滤应读回 2 行：err=%v total=%d len=%d", err, total, len(all))
	}
	if all[0].Kind != "legacy_event" || all[0].Actor != "" || all[0].Detail != "" {
		t.Fatalf("坏 JSON 行应只丢 actor/detail：%+v", all[0])
	}
}

// TestEventsMultipleKindPatterns：kind 支持逗号分隔的多个模式（OR），供历史分类 chips 使用。
func TestEventsMultipleKindPatterns(t *testing.T) {
	db := openAuditDB(t)
	seedAuditEvents(t, db)

	rows, total, err := db.Events(50, 0, "task*,security_preset_applied", "", "")
	if err != nil || total != 4 || len(rows) != 4 {
		t.Fatalf("逗号多模式应命中 4 条：err=%v total=%d len=%d", err, total, len(rows))
	}
	_, total, err = db.Events(50, 0, "backup*,export*", "", "")
	if err != nil || total != 3 {
		t.Fatalf("备份/导出分类应为 3 条：err=%v total=%d", err, total)
	}
	_, total, err = db.Events(50, 0, "task_approved,task_deleted", "", "")
	if err != nil || total != 2 {
		t.Fatalf("精确多值应为 2 条：err=%v total=%d", err, total)
	}
	_, total, err = db.Events(50, 0, " , settings_updated , ", "", "")
	if err != nil || total != 1 {
		t.Fatalf("空白项应被忽略、只剩 settings_updated=1：err=%v total=%d", err, total)
	}
}
