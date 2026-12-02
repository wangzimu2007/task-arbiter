package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const legacyFixture = `{
  "schemaVersion": 1,
  "settings": {"termStart": "2026-08-24", "defaultBufferBefore": 10, "defaultBufferAfter": 30},
  "resources": {"gpu": {"capacity": 1, "label": "GPU"}, "cpu": {"capacity": 2, "label": "CPU"}},
  "calendar": [
    {"id": "c1", "title": "高数", "days": [1], "start": "08:00", "end": "09:40",
     "weeks": "1-16", "bufferBefore": 10, "bufferAfter": 20},
    {"id": "c2", "title": "英语", "days": [3], "start": "14:00", "end": "15:40",
     "weeks": "", "bufferBefore": 0, "bufferAfter": 0}
  ],
  "reserved": [
    {"id": "r1", "title": "保留", "days": [1,2,3,4,5,6,7], "start": "09:00", "end": "24:00", "enabled": true},
    {"id": "r2", "title": "停用", "days": [1], "start": "06:00", "end": "07:00", "enabled": false}
  ],
  "signinWindows": [
    {"id": "s1", "title": "早签到", "days": [1,2,3,4,5], "start": "07:20", "end": "07:50", "enabled": true}
  ],
  "registry": [
    {"name": "Daily-All", "title": "日常", "resources": ["foreground","gpu","cpu"],
     "durationMin": 65, "priority": "P1", "preapproved": true, "kind": "game", "enabled": true}
  ],
  "protected": [
    {"id": "p1", "name": "ToDesk", "match": "todesk", "kind": "both", "enabled": true}
  ],
  "tasks": [
    {"id": "task-1", "title": "t", "kind": "file", "priority": "P2", "manual": true,
     "resources": {"gpu": 1}, "durationMin": 5, "status": "running",
     "createdAt": "2026-11-30T20:18:43", "approvedAt": "2026-11-30T20:18:44",
     "warnings": ["w1"]}
  ],
  "leases": [
    {"id": "lease-1", "taskId": "task-1", "title": "t", "resources": {"gpu": 1},
     "holderPid": 1234, "startedAt": "2026-11-30T20:18:43",
     "expiresAt": "2026-11-30T21:18:43", "renews": 2,
     "yieldRequested": {"by": "task-2", "byTitle": "别的任务", "at": "2026-11-30T20:30:00"}}
  ],
  "debts": [
    {"id": "debt-1", "holder": "arbiter", "holderName": "vram-prep",
     "resource": {"kind": "vram", "amountGB": 19.5, "backend": "chat", "model": "strata", "port": 8080},
     "state": "open", "createdAt": "2026-11-30T20:00:00",
     "chain": [{"at": "2026-11-30T20:00:00", "who": "vram-prep", "action": "created"}]}
  ]
}`

func TestStateFromLegacy(t *testing.T) {
	st, err := StateFromLegacy([]byte(legacyFixture))
	if err != nil {
		t.Fatalf("导入失败：%v", err)
	}

	// 时间块：2 个课表 + 1 个启用保留段，停用的 r2 不导入
	if len(st.Timetable.Blocks) != 3 {
		t.Fatalf("块数应为 3，got %d", len(st.Timetable.Blocks))
	}
	if st.Timetable.Blocks[0].ID != "c1" || st.Timetable.Blocks[0].Policy != core.PolicyFree {
		t.Fatalf("第一个块应是课表 c1/free：%+v", st.Timetable.Blocks[0])
	}
	if st.Timetable.Blocks[0].BufferBefore != 10 || st.Timetable.Blocks[0].BufferAfter != 20 {
		t.Fatalf("缓冲没保住：%+v", st.Timetable.Blocks[0])
	}
	if st.Timetable.Blocks[2].ID != "r1" || st.Timetable.Blocks[2].Policy != core.PolicyBusy {
		t.Fatalf("最后应是保留段 r1/busy：%+v", st.Timetable.Blocks[2])
	}
	if st.Timetable.TermStart != "2026-08-24" || st.Timetable.DefaultPolicy != core.PolicyFree {
		t.Fatalf("表头不对：%+v", st.Timetable)
	}

	// 其他实体
	if len(st.Tasks) != 1 || st.Tasks[0].Status != core.TaskRunning {
		t.Fatalf("任务没导进来：%+v", st.Tasks)
	}
	if st.Tasks[0].CreatedAt.Std().Hour() != 20 || st.Tasks[0].ApprovedAt == nil {
		t.Fatalf("任务时间解析不对：%+v", st.Tasks[0])
	}
	if len(st.Leases) != 1 || st.Leases[0].HolderPID != 1234 || st.Leases[0].Renews != 2 {
		t.Fatalf("租约没导进来：%+v", st.Leases)
	}
	if st.Leases[0].YieldRequested == nil || st.Leases[0].YieldRequested.ByTitle != "别的任务" {
		t.Fatalf("让路标记丢了：%+v", st.Leases[0].YieldRequested)
	}
	if len(st.Debts) != 1 || st.Debts[0].Resource.AmountGB != 19.5 || st.Debts[0].Chain[0].Action != "created" {
		t.Fatalf("令牌没导进来：%+v", st.Debts)
	}
	if len(st.Registry) != 1 || !st.Registry[0].Preapproved {
		t.Fatalf("登记表没导进来：%+v", st.Registry)
	}
	if len(st.Protected) != 1 || st.Protected[0].Match != "todesk" {
		t.Fatalf("保护名单没导进来：%+v", st.Protected)
	}
	if len(st.SigninWindows) != 1 || st.SigninWindows[0].ID != "s1" {
		t.Fatalf("签到窗口没导进来：%+v", st.SigninWindows)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "arb.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	st, err := StateFromLegacy([]byte(legacyFixture))
	if err != nil {
		t.Fatalf("导入失败：%v", err)
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("保存失败：%v", err)
	}

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if len(got.Timetable.Blocks) != len(st.Timetable.Blocks) {
		t.Fatalf("块数不一致：%d vs %d", len(got.Timetable.Blocks), len(st.Timetable.Blocks))
	}
	// 顺序必须保持（课表在前）
	if got.Timetable.Blocks[0].ID != "c1" || got.Timetable.Blocks[2].ID != "r1" {
		t.Fatalf("块顺序丢了：%+v", got.Timetable.Blocks)
	}
	if got.Timetable.TermStart != "2026-08-24" || got.Timetable.DefaultPolicy != core.PolicyFree {
		t.Fatalf("表头没落库：%+v", got.Timetable)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].ID != "task-1" {
		t.Fatalf("任务没回来：%+v", got.Tasks)
	}
	if got.Tasks[0].CreatedAt.Format() != "2026-11-30T20:18:43" {
		t.Fatalf("时间格式没保住：%s", got.Tasks[0].CreatedAt.Format())
	}
	if len(got.Leases) != 1 || got.Leases[0].YieldRequested == nil {
		t.Fatalf("租约没回来：%+v", got.Leases)
	}
	if len(got.Debts) != 1 || got.Debts[0].Resource.Backend != "chat" {
		t.Fatalf("令牌没回来：%+v", got.Debts)
	}
	// v1 的 reserved 数组包含停用项（页面要显示），时间块只取启用的
	if len(got.Reserved) != 2 || len(got.SigninWindows) != 1 {
		t.Fatalf("窗口没回来：reserved=%d signin=%d", len(got.Reserved), len(got.SigninWindows))
	}
	disabled := 0
	for _, w := range got.Reserved {
		if !w.Enabled {
			disabled++
		}
	}
	if disabled != 1 {
		t.Fatalf("应保留 1 条停用的保留段，got %d", disabled)
	}
	if len(got.Resources) != 2 || got.Resources["gpu"].Capacity != 1 {
		t.Fatalf("资源没回来：%+v", got.Resources)
	}
	if v, _ := db.StoredSchemaVersion(); v != SchemaVersion {
		t.Fatalf("schemaVersion 应为 %d，got %d", SchemaVersion, v)
	}
}

func TestImportLegacyIntoDB(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "state.json")
	if err := os.WriteFile(src, []byte(legacyFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := Open(filepath.Join(dir, "arb.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	st, err := db.ImportLegacyInto(src)
	if err != nil {
		t.Fatalf("导入失败：%v", err)
	}
	if len(st.Timetable.Blocks) != 3 {
		t.Fatalf("导入后块数不对：%d", len(st.Timetable.Blocks))
	}
	got, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tasks) != 1 || len(got.Leases) != 1 || len(got.Debts) != 1 {
		t.Fatalf("落库不完整：tasks=%d leases=%d debts=%d", len(got.Tasks), len(got.Leases), len(got.Debts))
	}
}

func TestImportBadJSON(t *testing.T) {
	if _, err := StateFromLegacy([]byte("{ broken")); err == nil {
		t.Fatalf("坏 JSON 应报错")
	}
	if _, err := ImportLegacyFile(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Fatalf("不存在的文件应报错")
	}
}

func TestInsertEventAndRecentEvents(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "arb.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	// Save 是「全量替换」：events 表不在删除列表里，审计事件不能被普通保存清掉。
	if err := db.Save(&core.State{Resources: map[string]core.Resource{}}); err != nil {
		t.Fatalf("保存失败：%v", err)
	}
	if err := db.InsertEvent("security_preset_applied", "api",
		`{"preset":"offline","from":{"aiAccessMode":"readonly"},"source":"api"}`, "2026-12-01T10:00:00"); err != nil {
		t.Fatalf("写事件失败：%v", err)
	}
	if err := db.Save(&core.State{Resources: map[string]core.Resource{}}); err != nil {
		t.Fatalf("二次保存失败：%v", err)
	}
	if err := db.InsertEvent("security_preset_applied", "api",
		`{"preset":"local-write","source":"api"}`, "2026-12-01T10:05:00"); err != nil {
		t.Fatalf("写第二条事件失败：%v", err)
	}

	events, err := db.RecentEvents(10)
	if err != nil {
		t.Fatalf("读事件失败：%v", err)
	}
	if len(events) != 2 {
		t.Fatalf("应保留 2 条事件（Save 不清 events），got %d：%+v", len(events), events)
	}
	// 新的在前
	if events[0].At != "2026-12-01T10:05:00" || events[0].Kind != "security_preset_applied" {
		t.Fatalf("最新事件不对：%+v", events[0])
	}
	if events[0].Actor != "api" {
		t.Fatalf("actor 应解析出来：%q", events[0].Actor)
	}
	if !strings.Contains(events[0].Detail, `"preset":"local-write"`) {
		t.Fatalf("detail 应原样带回：%q", events[0].Detail)
	}
	if events[1].Detail == "" || events[1].At != "2026-12-01T10:00:00" {
		t.Fatalf("旧事件不对：%+v", events[1])
	}

	// limit 语义：<=0 当 50；1 只回最新一条
	one, err := db.RecentEvents(1)
	if err != nil || len(one) != 1 || one[0].At != "2026-12-01T10:05:00" {
		t.Fatalf("limit=1 不对：%v %+v", err, one)
	}
	if many, err := db.RecentEvents(0); err != nil || len(many) != 2 {
		t.Fatalf("limit<=0 应回全部（此处 2 条）：%v %d", err, len(many))
	}
}

// TestOpenSetsBusyTimeout：T75-A ④ —— DSN 必须带 busy_timeout(5000)。
//
// 它是在「库写锁」之外的第二道缓冲：备份/导入/手工 sqlite3 之类的短写撞上主进程的
// 瞬时锁冲突时，等一会儿就能自动继续，而不是立刻 database is locked 把写丢掉。
func TestOpenSetsBusyTimeout(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	var ms int
	if err := db.sql.QueryRow(`PRAGMA busy_timeout`).Scan(&ms); err != nil {
		t.Fatalf("读 busy_timeout 失败：%v", err)
	}
	if ms != 5000 {
		t.Fatalf("busy_timeout=%d，期望 5000（DSN 里的 busy_timeout(5000) 没生效）", ms)
	}
}
