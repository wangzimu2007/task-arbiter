package backup

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// 固定时钟，让文件名与 CreatedAt 都是确定的（本地时区）。
var testNow = time.Date(2026, 12, 2, 1, 2, 3, 0, time.Local)

// newTestManager 开一个临时库 + 数据目录，返回 Manager 与库路径。
func newTestManager(t *testing.T, st *core.State) (*Manager, *store.DB) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			t.Fatalf("写入状态失败：%v", err)
		}
	}
	m := New(db, root)
	clock := testNow
	m.Now = func() time.Time { return clock }
	return m, db
}

func stateWithTask(title string) *core.State {
	// T50：备份默认加密（机器密钥）。既有用例大量直接打开快照/导出 zip 验证内容，
	// 这里显式关闭加密保持「明文、可直接 SQLite/解压」的老语义；加密路径（默认开、
	// 口令、篡改、密钥丢失等）由 crypto_test.go 与 api 的专项测试覆盖。
	plain := false
	return &core.State{
		SchemaVersion: store.SchemaVersion,
		Settings:      core.Settings{TermStart: "2026-08-24", BackupEncrypted: &plain},
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree, TermStart: "2026-08-24"},
		Tasks: []core.Task{{
			ID: "t1", Title: title, Kind: "file", Status: core.TaskRunning,
			Resources: map[string]int{"gpu": 1}, DurationMin: 5, CreatedAt: core.Now(),
		}},
	}
}

// TestSnapshotNamingAndList：快照命名 / 大小 / 创建时间 / 列表项去掉绝对路径。
func TestSnapshotNamingAndList(t *testing.T) {
	m, _ := newTestManager(t, stateWithTask("原始任务"))
	info, err := m.Snapshot()
	if err != nil {
		t.Fatalf("快照失败：%v", err)
	}
	if info.Name != "arbiter-20261202-010203.db" {
		t.Fatalf("文件名不对：%s", info.Name)
	}
	if filepath.Dir(info.Path) != m.BackupDir() {
		t.Fatalf("快照不在备份目录：%s", info.Path)
	}
	if info.Size <= 0 {
		t.Fatalf("大小应当 > 0：%d", info.Size)
	}
	if info.CreatedAt != "2026-12-02T01:02:03" {
		t.Fatalf("创建时间不对：%s", info.CreatedAt)
	}

	list, err := m.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("列表不对：%v %v", list, err)
	}
	items := Items(list)
	if len(items) != 1 || items[0].Name != info.Name || items[0].Size != info.Size {
		t.Fatalf("列表项不对：%+v", items)
	}
	// 列表项结构上就没有 path 字段（JSON 里不会出现绝对路径）。
	b, _ := json.Marshal(items[0])
	if strings.Contains(string(b), "path") || strings.Contains(string(b), string(filepath.Separator)) {
		t.Fatalf("列表项泄露了路径：%s", b)
	}
}

// TestSameSecondSnapshotsGetUniqueNames：同一秒连续备份不覆盖，加 -2 后缀。
func TestSameSecondSnapshotsGetUniqueNames(t *testing.T) {
	m, _ := newTestManager(t, stateWithTask("x"))
	a, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if a.Name == b.Name {
		t.Fatalf("同一秒两次快照重名：%s", a.Name)
	}
	if b.Name != "arbiter-20261202-010203-2.db" {
		t.Fatalf("第二份应带 -2 后缀：%s", b.Name)
	}
	if !ValidName(a.Name) || !ValidName(b.Name) {
		t.Fatalf("生成的名字必须能通过 ValidName：%s %s", a.Name, b.Name)
	}
}

// TestRetainOnlyDeletesAutoSnapshots：滚动保留只删 arbiter-*.db，其它文件一律不碰。
func TestRetainOnlyDeletesAutoSnapshots(t *testing.T) {
	m, _ := newTestManager(t, stateWithTask("x"))
	dir := m.BackupDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 造 5 份自动快照（时间递增），外加 1 份 pre-restore、1 份用户自己的文件、1 个导出 zip。
	clock := testNow
	m.Now = func() time.Time { return clock }
	for i := 0; i < 5; i++ {
		if _, err := m.Snapshot(); err != nil {
			t.Fatalf("第 %d 份快照失败：%v", i+1, err)
		}
		clock = clock.Add(time.Hour)
	}
	prePath := filepath.Join(dir, "pre-restore-20261202-000000.db")
	if err := os.WriteFile(prePath, []byte("pre"), 0o644); err != nil {
		t.Fatal(err)
	}
	userPath := filepath.Join(dir, "我的笔记.txt")
	if err := os.WriteFile(userPath, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(dir, "arbiter-export-20261202-000000.zip")
	if err := os.WriteFile(zipPath, []byte("zip"), 0o644); err != nil {
		t.Fatal(err)
	}

	deleted, err := m.Retain(2)
	if err != nil {
		t.Fatalf("滚动删除失败：%v", err)
	}
	if len(deleted) != 3 {
		t.Fatalf("应删除 3 份旧快照，实际 %d：%v", len(deleted), deleted)
	}
	list, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 { // 2 份自动 + 1 份 pre-restore
		t.Fatalf("保留后列表应有 3 项（2 自动 + 1 pre-restore），实际 %d：%+v", len(list), list)
	}
	if _, err := os.Stat(userPath); err != nil {
		t.Fatalf("用户文件被删了：%v", err)
	}
	if _, err := os.Stat(zipPath); err != nil {
		t.Fatalf("导出 zip 被删了：%v", err)
	}
	if _, err := os.Stat(prePath); err != nil {
		t.Fatalf("pre-restore 不在滚动删除范围，被删了：%v", err)
	}
	// 留下的自动快照必须是**最新**两份（1 小时后、2 小时后的那两份 → 时间最大）。
	var autos []string
	for _, it := range list {
		if autoNameRe.MatchString(it.Name) {
			autos = append(autos, it.Name)
		}
	}
	if len(autos) != 2 || autos[0] < autos[1] {
		t.Fatalf("留下的自动快照不对（应按时间倒序、最新两份）：%v", autos)
	}
	if autos[0] != "arbiter-20261202-050203.db" || autos[1] != "arbiter-20261202-040203.db" {
		t.Fatalf("留下的不是最新两份：%v", autos)
	}

	// keep=0 = 不自动删除。
	if deleted, err := m.Retain(0); err != nil || len(deleted) != 0 {
		t.Fatalf("Retain(0) 不应删任何文件：%v %v", deleted, err)
	}
}

// TestRestoreCreatesPreRestoreAndRollsDataBack：恢复前自动备份 + 数据回到快照。
func TestRestoreCreatesPreRestoreAndRollsDataBack(t *testing.T) {
	m, db := newTestManager(t, stateWithTask("快照内容"))
	snap, err := m.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	// 快照之后改数据。
	if err := db.Save(stateWithTask("恢复前改动")); err != nil {
		t.Fatal(err)
	}

	pre, err := m.Restore(snap.Name)
	if err != nil {
		t.Fatalf("恢复失败：%v", err)
	}
	if !strings.HasPrefix(pre, PreRestorePrefix) || !ValidName(pre) {
		t.Fatalf("恢复前自动备份命名不对：%s", pre)
	}
	prePath := filepath.Join(m.BackupDir(), pre)
	if _, err := os.Stat(prePath); err != nil {
		t.Fatalf("恢复前自动备份文件不存在：%v", err)
	}

	// 主库数据回到快照。
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Tasks) != 1 || st.Tasks[0].Title != "快照内容" {
		t.Fatalf("主库没回到快照：%+v", st.Tasks)
	}

	// pre-restore 文件里是「恢复前」的数据（真的可用，不是空壳）。
	preDB, err := store.Open(prePath)
	if err != nil {
		t.Fatalf("打开恢复前备份失败：%v", err)
	}
	defer preDB.Close()
	preState, err := preDB.Load()
	if err != nil {
		t.Fatalf("读取恢复前备份失败：%v", err)
	}
	if len(preState.Tasks) != 1 || preState.Tasks[0].Title != "恢复前改动" {
		t.Fatalf("恢复前备份内容不对：%+v", preState.Tasks)
	}
}

// TestRestoreRejectsBadNames：未知/非法名字分别映射 ErrNotFound / ErrInvalidName。
func TestRestoreRejectsBadNames(t *testing.T) {
	m, _ := newTestManager(t, stateWithTask("x"))
	if _, err := m.Restore("arbiter-20260101-000000.db"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的备份应返回 ErrNotFound：%v", err)
	}
	for _, bad := range []string{"", "../arbiter.db", "arbiter.db", "foo-20260101-000000.db", "arbiter-20260101-000000.txt"} {
		if _, err := m.Restore(bad); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("非法名字 %q 应返回 ErrInvalidName：%v", bad, err)
		}
	}
}

// TestExportZipContainsFourFilesAndUsableDB：导出 zip 含 4 个文件且数据库可打开。
func TestExportZipContainsFourFilesAndUsableDB(t *testing.T) {
	st := stateWithTask("导出任务")
	st.Timetable.Blocks = []core.Block{{ID: "b1", Label: "高数", Days: []int{1}, Start: "08:00", End: "09:40", Policy: core.PolicyBusy}}
	m, db := newTestManager(t, st)
	if err := db.InsertEvent("backup_created", "test", `{"name":"x"}`, "2026-12-02T01:00:00"); err != nil {
		t.Fatal(err)
	}

	info, err := m.Export()
	if err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	if info.Name != "arbiter-export-20261202-010203.zip" {
		t.Fatalf("导出文件名不对：%s", info.Name)
	}
	if info.Size <= 0 {
		t.Fatalf("导出大小应当 > 0：%d", info.Size)
	}
	if _, err := os.Stat(info.Path); err != nil {
		t.Fatalf("导出文件不存在：%v", err)
	}
	// 临时快照必须清掉，导出目录里只剩 zip。
	entries, err := os.ReadDir(m.ExportDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != info.Name {
		t.Fatalf("导出目录应只剩 zip，实际：%v", entries)
	}

	zr, err := zip.OpenReader(info.Path)
	if err != nil {
		t.Fatalf("打开 zip 失败：%v", err)
	}
	defer zr.Close()
	got := map[string]*zip.File{}
	for _, f := range zr.File {
		got[f.Name] = f
	}
	want := []string{"arbiter.db", "settings.json", "calendar.json", "events.json"}
	if len(got) != len(want) {
		t.Fatalf("zip 条目数不对：have=%d want=%d（%v）", len(got), len(want), got)
	}
	for _, name := range want {
		if got[name] == nil {
			t.Fatalf("zip 缺少 %s", name)
		}
	}

	// 快照数据库可打开且数据一致。
	dbEntry := got["arbiter.db"]
	rc, err := dbEntry.Open()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(t.TempDir(), "from-zip.db")
	if err := os.WriteFile(snapPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	snapDB, err := store.Open(snapPath)
	if err != nil {
		t.Fatalf("zip 里的数据库打不开：%v", err)
	}
	defer snapDB.Close()
	snapState, err := snapDB.Load()
	if err != nil {
		t.Fatalf("zip 里的数据库读不出：%v", err)
	}
	if len(snapState.Tasks) != 1 || snapState.Tasks[0].Title != "导出任务" {
		t.Fatalf("zip 里的任务不对：%+v", snapState.Tasks)
	}

	// settings.json / calendar.json / events.json 内容可解析。
	readJSON := func(name string, dst any) {
		t.Helper()
		f := got[name]
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("打开 %s 失败：%v", name, err)
		}
		defer rc.Close()
		if err := json.NewDecoder(rc).Decode(dst); err != nil {
			t.Fatalf("%s 不是合法 JSON：%v", name, err)
		}
	}
	var settings core.Settings
	readJSON("settings.json", &settings)
	if settings.TermStart != "2026-08-24" {
		t.Fatalf("settings.json 内容不对：%+v", settings)
	}
	var calendar struct {
		Blocks []core.Block `json:"blocks"`
	}
	readJSON("calendar.json", &calendar)
	if len(calendar.Blocks) != 1 || calendar.Blocks[0].ID != "b1" {
		t.Fatalf("calendar.json 内容不对：%+v", calendar)
	}
	var events []store.Event
	readJSON("events.json", &events)
	if len(events) != 1 || events[0].Kind != "backup_created" {
		t.Fatalf("events.json 内容不对：%+v", events)
	}
}

// TestExportRedactsSecrets：T36 起导出 zip 的 settings.json / events.json 脱敏：
//   - settings.json 不含 notifyWechatURL，只留 notifyWechatConfigured / Hint；
//   - events.json 里历史 events 的敏感 from/to 被清洗成 [REDACTED]；
//   - arbiter.db 快照本身仍含真实值（不改库结构无法脱敏）—— 导出物必须按机密保护，
//     见 docs/BACKUP.md；T50 起默认加密导出（本用例显式关闭加密以验证脱敏与明文 zip 语义）。
func TestExportRedactsSecrets(t *testing.T) {
	const secret = "https://sctapi.ftqq.com/EXPORT-T36-SECRET.send"
	st := stateWithTask("导出脱敏")
	st.Settings.NotifyWechatURL = secret
	m, db := newTestManager(t, st)

	// 旧版 settingsDiff 的历史事件：detail 里带着 from/to 原值。
	legacy := `{"changes":[{"field":"notifyWechatURL","from":"https://old.example/EXPORT-T36-SECRET.send",` +
		`"to":"` + secret + `"}],"source":"desktop"}`
	if err := db.InsertEvent("settings_updated", "desktop", legacy, "2026-12-02T00:59:00"); err != nil {
		t.Fatal(err)
	}
	// 新格式事件（只有标记，不含原值）。
	fresh := `{"changes":[{"field":"notifyWechatURL","secret":true,"changed":true}],"source":"desktop"}`
	if err := db.InsertEvent("settings_updated", "desktop", fresh, "2026-12-02T01:00:00"); err != nil {
		t.Fatal(err)
	}

	info, err := m.Export()
	if err != nil {
		t.Fatalf("导出失败：%v", err)
	}
	zr, err := zip.OpenReader(info.Path)
	if err != nil {
		t.Fatalf("打开 zip 失败：%v", err)
	}
	defer zr.Close()
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	readEntry := func(name string) string {
		t.Helper()
		f := files[name]
		if f == nil {
			t.Fatalf("zip 缺少 %s", name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("打开 %s 失败：%v", name, err)
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", name, err)
		}
		return string(b)
	}

	settingsRaw := readEntry("settings.json")
	if strings.Contains(settingsRaw, "EXPORT-T36-SECRET") {
		t.Fatalf("settings.json 不得含微信 URL 原值：%s", settingsRaw)
	}
	if !strings.Contains(settingsRaw, `"notifyWechatConfigured": true`) {
		t.Fatalf("settings.json 应带脱敏标记：%s", settingsRaw)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(settingsRaw), &settings); err != nil {
		t.Fatalf("settings.json 不是合法 JSON：%v", err)
	}
	if _, has := settings["notifyWechatURL"]; has {
		t.Fatalf("settings.json 不得出现 notifyWechatURL：%v", settings)
	}
	if settings["notifyWechatHint"] != "sctapi.ftqq.com…CRET" {
		t.Fatalf("settings.json 应带「主机+key 末 4 位」提示：%v", settings)
	}

	eventsRaw := readEntry("events.json")
	if strings.Contains(eventsRaw, "EXPORT-T36-SECRET") {
		t.Fatalf("events.json 不得含敏感原值：%s", eventsRaw)
	}
	if !strings.Contains(eventsRaw, "[REDACTED]") {
		t.Fatalf("历史事件的敏感 from/to 应被清洗成 [REDACTED]：%s", eventsRaw)
	}
	// events.json 里 detail 是一个 JSON 字符串，内层引号会被转义（\"secret\":true）。
	if !strings.Contains(eventsRaw, `secret\":true`) {
		t.Fatalf("新格式事件应保留 secret 标记：%s", eventsRaw)
	}

	// 已知边界：zip 里的数据库快照仍含原值（T36 不做库结构改造；T50 的加密是外层信封，默认开）。
	dbRaw, err := files["arbiter.db"].Open()
	if err != nil {
		t.Fatal(err)
	}
	snapBytes, err := io.ReadAll(dbRaw)
	_ = dbRaw.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snapBytes), "EXPORT-T36-SECRET") {
		// 这条不是失败：只是记录「DB 仍含密钥」的已知边界；若以后加密/脱敏改了这里再更新文档。
		t.Logf("注意：快照 DB 未搜到密钥原值（可能是 SQLite 页编码/压缩），文档口径仍按“含密钥”保护")
	}
}

// TestAutoOnlySnapshotsWhenIntervalReached：到点才拍 + 拍完按保留份数滚动。
func TestAutoOnlySnapshotsWhenIntervalReached(t *testing.T) {
	m, _ := newTestManager(t, stateWithTask("auto"))
	clock := testNow
	m.Now = func() time.Time { return clock }

	if _, created, err := m.Auto(24, 7); err != nil || !created {
		t.Fatalf("首次检查应创建快照：created=%v err=%v", created, err)
	}
	clock = clock.Add(time.Hour)
	if _, created, err := m.Auto(24, 7); err != nil || created {
		t.Fatalf("1 小时后不应再拍：created=%v err=%v", created, err)
	}
	clock = clock.Add(23 * time.Hour)
	if _, created, err := m.Auto(24, 7); err != nil || !created {
		t.Fatalf("满 24 小时应再拍：created=%v err=%v", created, err)
	}

	// 间隔 0 = 关闭定时快照。
	if _, created, err := m.Auto(0, 7); err != nil || created {
		t.Fatalf("interval=0 不应创建：created=%v err=%v", created, err)
	}

	// 保留 1 份：拍完自动删旧。
	clock = clock.Add(24 * time.Hour)
	if _, created, err := m.Auto(24, 1); err != nil || !created {
		t.Fatalf("第三次自动快照应创建：created=%v err=%v", created, err)
	}
	list, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	auto := 0
	for _, it := range list {
		if autoNameRe.MatchString(it.Name) {
			auto++
		}
	}
	if auto != 1 {
		t.Fatalf("保留 1 份后自动快照应剩 1 份，实际 %d：%+v", auto, list)
	}
}

// TestAutoOnceReadsSettings：AutoOnce 走设置表（默认 24 小时 / 7 份，关掉则不拍）。
func TestAutoOnceReadsSettings(t *testing.T) {
	m, db := newTestManager(t, stateWithTask("auto"))
	clock := testNow
	m.Now = func() time.Time { return clock }

	m.AutoOnce() // 默认设置（nil → 24 小时）应拍一份
	list, _ := m.List()
	if len(list) != 1 {
		t.Fatalf("AutoOnce 默认设置应拍一份，实际 %d", len(list))
	}

	// 显式关闭（0 小时）：不再拍。
	zero := 0
	st, _ := db.Load()
	st.Settings.BackupIntervalHours = &zero
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(48 * time.Hour)
	m.AutoOnce()
	list, _ = m.List()
	if len(list) != 1 {
		t.Fatalf("关闭定时后不应再拍，实际 %d 份", len(list))
	}
}

// TestRunOnceRecordsLastAndFailure：T59 的可观测性 —— RunOnce 记录上次结果，
// 未到间隔为 Skipped，备份目录不可用时 OK=false 且 Last 能读到错误摘要。
func TestRunOnceRecordsLastAndFailure(t *testing.T) {
	m, _ := newTestManager(t, stateWithTask("runonce"))
	clock := testNow
	m.Now = func() time.Time { return clock }

	if _, ok := m.Last(); ok {
		t.Fatalf("还没跑过时 Last 应为 ok=false")
	}

	res := m.RunOnce()
	if !res.OK || !res.Created || res.Name == "" || res.Retention != core.DefaultBackupRetention {
		t.Fatalf("首次 RunOnce 应成功创建并带上保留份数：%+v", res)
	}
	last, ok := m.Last()
	if !ok || !last.Created || last.Name != res.Name || last.At != clock {
		t.Fatalf("Last 应记录本次结果：ok=%v last=%+v", ok, last)
	}

	// 同一时钟再跑：未到间隔 → Skipped（OK 仍为 true）。
	res = m.RunOnce()
	if !res.OK || !res.Skipped || res.Created {
		t.Fatalf("未到间隔应 Skipped：%+v", res)
	}

	// 让备份目录不可用：RunOnce 失败可观测，Last 能读到错误。
	backupDir := m.BackupDir()
	if err := os.RemoveAll(backupDir); err != nil {
		t.Fatalf("清理备份目录失败：%v", err)
	}
	if err := os.WriteFile(backupDir, []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("构造失败场景失败：%v", err)
	}
	clock = clock.Add(48 * time.Hour)
	res = m.RunOnce()
	if res.OK || res.Error == "" {
		t.Fatalf("备份目录不可用应失败：%+v", res)
	}
	last, ok = m.Last()
	if !ok || last.OK || last.Error == "" {
		t.Fatalf("Last 应保留失败结果：ok=%v last=%+v", ok, last)
	}
}

// TestRunOnceRetainFailureKeepsCreatedTrue：T59 复审语义修正 —— 快照拍成但滚动清理
// 失败时，RunOnce 必须保持 Created=true / OK=false（不能把「新备份已落盘」误报成没拍成）。
func TestRunOnceRetainFailureKeepsCreatedTrue(t *testing.T) {
	m, db := newTestManager(t, stateWithTask("retain-fail"))
	clock := testNow
	m.Now = func() time.Time { return clock }
	keep := 1
	st, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	st.Settings.BackupRetention = &keep
	if err := db.Save(st); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}

	// 先拍一份「旧备份」，并打开文件句柄 —— Windows 下打开中的文件删不掉，
	// 这样 Retain 会在删除旧备份时失败（精确构造「快照成功 + 清理失败」组合）。
	old, err := m.Snapshot()
	if err != nil {
		t.Fatalf("预置旧备份失败：%v", err)
	}
	f, err := os.Open(old.Path)
	if err != nil {
		t.Fatalf("打开旧备份失败：%v", err)
	}
	defer func() { _ = f.Close() }()

	clock = clock.Add(24 * time.Hour)
	res := m.RunOnce()
	if res.OK {
		t.Skip("当前 OS 允许删除被打开的文件，无法构造 Retain 失败（该组合语义在 Windows 上验证）")
	}
	if !res.Created || res.Name == "" {
		t.Fatalf("快照已拍成时 Created 必须为 true（即使清理失败）：%+v", res)
	}
	if res.Name == old.Name {
		t.Fatalf("应生成第二份快照：%+v", res)
	}
	if res.Error == "" {
		t.Fatalf("清理失败应记录错误：%+v", res)
	}
	if list, lerr := m.List(); lerr != nil || len(list) != 2 {
		t.Fatalf("清理失败时两份文件都应还在（旧备份删除失败、新备份保留）：%d %v", len(list), lerr)
	}
	last, ok := m.Last()
	if !ok || !last.Created || last.OK {
		t.Fatalf("Last 应保留「已创建 + 有错误」的结果：ok=%v last=%+v", ok, last)
	}
}

// TestValidName：命名白名单（路径穿越/非本功能命名一律拒绝）。
func TestValidName(t *testing.T) {
	ok := []string{"arbiter-20261202-010203.db", "arbiter-20261202-010203-2.db", "pre-restore-20261202-010203.db"}
	for _, name := range ok {
		if !ValidName(name) {
			t.Fatalf("%q 应当合法", name)
		}
	}
	bad := []string{"", "arbiter.db", "arbiter-20261202-010203.txt", "../arbiter-20261202-010203.db",
		"arbiter-20261202-010203.db/../x", "foo-20261202-010203.db", "ARBITER-20261202-010203.db"}
	for _, name := range bad {
		if ValidName(name) {
			t.Fatalf("%q 不应当合法", name)
		}
	}
}
