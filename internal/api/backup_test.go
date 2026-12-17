package api

import (
	"archive/zip"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// newBackupServer 建一个数据目录独立的测试服务（备份/导出文件落在 t.TempDir 里）。
func newBackupServer(t *testing.T) (*Server, *store.DB) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Save(&core.State{
		SchemaVersion: store.SchemaVersion,
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree, TermStart: "2026-08-24"},
		Tasks: []core.Task{{
			ID: "t1", Title: "恢复前任务", Kind: "file", Status: core.TaskRunning,
			Resources: map[string]int{"gpu": 1}, DurationMin: 5, CreatedAt: core.Now(),
		}},
	}); err != nil {
		t.Fatalf("写初始状态失败：%v", err)
	}
	s := New(db, fakeProbes{})
	s.DataDir = dir
	// T22 身份层：httptest 没有真实 TCP 连接，跳过「进程身份」这一层（cap 仍校验）。
	s.AllowUnverifiedDesktop = true
	return s, db
}

// backupEventKinds 取出审计事件里的 kind（新的在前）。
func backupEventKinds(t *testing.T, db *store.DB) []string {
	t.Helper()
	events, err := db.RecentEvents(50)
	if err != nil {
		t.Fatalf("读事件失败：%v", err)
	}
	kinds := make([]string, 0, len(events))
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

// TestBackupCreateAndListAPI：POST /api/backup 出快照 + 审计事件；GET /api/backups 形状。
func TestBackupCreateAndListAPI(t *testing.T) {
	s, db := newBackupServer(t)

	code, body := post(t, s, "/api/backup", nil)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("创建备份失败：%d %v", code, body)
	}
	name, _ := body["name"].(string)
	if !backup.ValidName(name) {
		t.Fatalf("返回的 name 不是合法备份名：%v", name)
	}
	if p, _ := body["path"].(string); !strings.HasPrefix(p, s.DataDir+string(os.PathSeparator)) {
		t.Fatalf("返回的 path 不在数据目录下：%v", p)
	}
	size, _ := body["size"].(float64)
	if size <= 0 {
		t.Fatalf("返回的 size 应当 > 0：%v", body["size"])
	}
	if created, _ := body["createdAt"].(string); len(created) != len("2026-12-02T01:02:03") {
		t.Fatalf("createdAt 格式不对：%v", created)
	}
	if _, err := os.Stat(filepath.Join(s.DataDir, backup.BackupDirName, name)); err != nil {
		t.Fatalf("快照文件没落盘：%v", err)
	}
	if kinds := backupEventKinds(t, db); len(kinds) == 0 || kinds[0] != "backup_created" {
		t.Fatalf("应写 backup_created 事件（新的在前）：%v", kinds)
	}

	code, list := getDesktop(t, s, "/api/backups")
	if code != http.StatusOK {
		t.Fatalf("列表失败：%d %v", code, list)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("列表应有 1 条：%v", list)
	}
	item, _ := items[0].(map[string]any)
	if item["name"] != name {
		t.Fatalf("列表项 name 不对：%v", item)
	}
	if _, hasPath := item["path"]; hasPath {
		t.Fatalf("列表项不该带 path（避免泄露主机目录）：%v", item)
	}
	if total, _ := list["totalBytes"].(float64); total != size {
		t.Fatalf("totalBytes 不对：%v vs %v", list["totalBytes"], size)
	}
	if ret, _ := list["retentionDays"].(float64); ret != 7 {
		t.Fatalf("默认保留份数应为 7：%v", list["retentionDays"])
	}
	if interval, _ := list["intervalHours"].(float64); interval != 24 {
		t.Fatalf("默认间隔应为 24：%v", list["intervalHours"])
	}
}

// TestBackupAPIReadOnlyGate：只读档（默认）下普通本机代理被 403；桌面端豁免。
func TestBackupAPIReadOnlyGate(t *testing.T) {
	s, _ := newBackupServer(t)

	code, body := postAgent(t, s, "/api/backup", nil)
	if code != http.StatusForbidden || body["error"] != "read_only" {
		t.Fatalf("只读档应 403 read_only，实际：%d %v", code, body)
	}
	code, body = postAgent(t, s, "/api/restore", map[string]any{"name": "arbiter-20261202-010203.db"})
	if code != http.StatusForbidden || body["error"] != "read_only" {
		t.Fatalf("只读档恢复应 403 read_only，实际：%d %v", code, body)
	}
	code, body = postAgent(t, s, "/api/export", nil)
	if code != http.StatusForbidden || body["error"] != "read_only" {
		t.Fatalf("只读档导出应 403 read_only，实际：%d %v", code, body)
	}
	// 列表是读操作，只读档放行。
	if code, _ := getDesktop(t, s, "/api/backups"); code != http.StatusOK {
		t.Fatalf("只读档应允许读备份列表：%d", code)
	}

	// 切到 readwrite 后普通代理可以备份（证明不是"接口不可用"，而是闸门）。
	if code, body := post(t, s, "/api/settings", map[string]any{"aiAccessMode": "readwrite"}); code != http.StatusOK {
		t.Fatalf("切换访问模式失败：%d %v", code, body)
	}
	if code, body := postAgent(t, s, "/api/backup", nil); code != http.StatusOK || body["ok"] != true {
		t.Fatalf("readwrite 下普通代理应能备份：%d %v", code, body)
	}
}

// TestRestoreAPIRoundTrip：恢复返回 preRestoreBackup、数据回到快照、写审计事件。
func TestRestoreAPIRoundTrip(t *testing.T) {
	s, db := newBackupServer(t)

	code, made := post(t, s, "/api/backup", nil)
	if code != http.StatusOK {
		t.Fatalf("创建备份失败：%d %v", code, made)
	}
	name, _ := made["name"].(string)

	// 快照之后改数据（直接改库，模拟用户后续操作）。
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Tasks[0].Title = "备份后改动"
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}

	code, body := post(t, s, "/api/restore", map[string]any{"name": name})
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("恢复失败：%d %v", code, body)
	}
	pre, _ := body["preRestoreBackup"].(string)
	if !strings.HasPrefix(pre, backup.PreRestorePrefix) || !backup.ValidName(pre) {
		t.Fatalf("preRestoreBackup 不对：%v", body)
	}
	if _, err := os.Stat(filepath.Join(s.DataDir, backup.BackupDirName, pre)); err != nil {
		t.Fatalf("恢复前自动备份文件不存在：%v", err)
	}
	if got, _ := body["restoredFrom"].(string); got != name {
		t.Fatalf("restoredFrom 不对：%v", body)
	}

	// 数据回到了快照那天。
	code, state := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("读状态失败：%d", code)
	}
	tasks, _ := state["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("任务数量不对：%v", tasks)
	}
	task, _ := tasks[0].(map[string]any)
	if task["title"] != "恢复前任务" {
		t.Fatalf("恢复后任务没回到快照：%v", task["title"])
	}
	kinds := backupEventKinds(t, db)
	// 恢复会把 events 表也覆盖成快照里的内容，backup_restored 是在恢复**之后**追加的，
	// 所以它一定是当前最新的一条。
	if len(kinds) == 0 || kinds[0] != "backup_restored" {
		t.Fatalf("应写 backup_restored 事件：%v", kinds)
	}
}

// TestRestoreAPIErrors：未知名字 404、非法名字 400、缺 name 400。
func TestRestoreAPIErrors(t *testing.T) {
	s, _ := newBackupServer(t)

	if code, body := post(t, s, "/api/restore", map[string]any{"name": "arbiter-20260101-000000.db"}); code != http.StatusNotFound || body["error"] != "not_found" {
		t.Fatalf("不存在的备份应 404 not_found：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/restore", map[string]any{"name": "../arbiter.db"}); code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("路径穿越应 400 invalid_param：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/restore", map[string]any{}); code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("缺 name 应 400 invalid_param：%d %v", code, body)
	}
}

// TestExportAPI：导出返回可用的 zip（4 条目）+ 审计事件。
//
// T50 起默认加密导出（ABK1 封装，zip 打不开）；本用例验证「生产可读 zip」的旧语义，
// 所以先显式关闭 backupEncrypted。加密导出的真值/解密链路由 backup_enc_test.go 覆盖。
func TestExportAPI(t *testing.T) {
	s, db := newBackupServer(t)
	if code, body := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false}); code != http.StatusOK {
		t.Fatalf("关闭备份加密失败：%d %v", code, body)
	}

	code, body := post(t, s, "/api/export", nil)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("导出失败：%d %v", code, body)
	}
	if body["encrypted"] != false {
		t.Fatalf("关闭加密后导出应 encrypted=false：%v", body)
	}
	path, _ := body["path"].(string)
	if !strings.HasPrefix(path, filepath.Join(s.DataDir, backup.ExportDirName)) {
		t.Fatalf("导出文件不在 exports 目录：%v", path)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("导出 zip 打不开：%v", err)
	}
	defer zr.Close()
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"arbiter.db", "settings.json", "calendar.json", "events.json"} {
		if !names[want] {
			t.Fatalf("zip 缺条目 %s：%v", want, names)
		}
	}
	if kinds := backupEventKinds(t, db); len(kinds) == 0 || kinds[0] != "export_created" {
		t.Fatalf("应写 export_created 事件：%v", kinds)
	}
}

// TestBackupAPIMethodNotAllowed：方法不对时 405（四条路径语义一致）。
func TestBackupAPIMethodNotAllowed(t *testing.T) {
	s, _ := newBackupServer(t)
	if code, _ := getDesktop(t, s, "/api/backup"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/backup 应 405：%d", code)
	}
	if code, _ := getDesktop(t, s, "/api/restore"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/restore 应 405：%d", code)
	}
	if code, _ := getDesktop(t, s, "/api/export"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/export 应 405：%d", code)
	}
}

// TestSettingsBackupFields：校验边界 + 存得住 + 立即生效（restartRequired=false）。
func TestSettingsBackupFields(t *testing.T) {
	s, _ := newBackupServer(t)

	// 默认不出现在 wire 上（nil + omitempty，既有响应字节不变）。
	_, state := getDesktop(t, s, "/api/state")
	settings, _ := state["settings"].(map[string]any)
	for _, k := range []string{"backupRetention", "backupIntervalHours"} {
		if _, exists := settings[k]; exists {
			t.Fatalf("默认设置不该出现字段 %q：%v", k, settings)
		}
	}

	// 边界：越界 400，边界值 200。
	cases := []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"backupRetention": -1}, http.StatusBadRequest},
		{map[string]any{"backupRetention": 91}, http.StatusBadRequest},
		{map[string]any{"backupRetention": 0}, http.StatusOK},
		{map[string]any{"backupRetention": 90}, http.StatusOK},
		{map[string]any{"backupIntervalHours": -1}, http.StatusBadRequest},
		{map[string]any{"backupIntervalHours": 721}, http.StatusBadRequest},
		{map[string]any{"backupIntervalHours": 0}, http.StatusOK},
		{map[string]any{"backupIntervalHours": 720}, http.StatusOK},
	}
	for _, tc := range cases {
		code, body := post(t, s, "/api/settings", tc.body)
		if code != tc.want {
			t.Fatalf("设置 %v 期望 %d，实际 %d %v", tc.body, tc.want, code, body)
		}
		if tc.want == http.StatusOK {
			if rr, _ := body["restartRequired"].(bool); rr {
				t.Fatalf("备份设置不需要重启：%v", body)
			}
		}
	}

	// 存得住：显式 0 也要写进去（能区分"没设置过"和"显式关闭"）。
	if code, body := post(t, s, "/api/settings", map[string]any{"backupRetention": 0, "backupIntervalHours": 0}); code != http.StatusOK {
		t.Fatalf("保存备份设置失败：%d %v", code, body)
	}
	_, state = getDesktop(t, s, "/api/state")
	settings, _ = state["settings"].(map[string]any)
	if v, ok := settings["backupRetention"].(float64); !ok || v != 0 {
		t.Fatalf("显式 0 应出现在响应里：%v", settings)
	}
	if v, ok := settings["backupIntervalHours"].(float64); !ok || v != 0 {
		t.Fatalf("显式 0 应出现在响应里：%v", settings)
	}

	// 列表接口反映生效值（0 = 不自动删 / 关闭定时）。
	_, list := getDesktop(t, s, "/api/backups")
	if ret, _ := list["retentionDays"].(float64); ret != 0 {
		t.Fatalf("retentionDays 应反映显式 0：%v", list["retentionDays"])
	}
	if interval, _ := list["intervalHours"].(float64); interval != 0 {
		t.Fatalf("intervalHours 应反映显式 0：%v", list["intervalHours"])
	}
}

// TestBackupListEmptyDir：从没备份过时返回空数组（不是 null、不是错误）。
func TestBackupListEmptyDir(t *testing.T) {
	s, _ := newBackupServer(t)
	code, body := getDesktop(t, s, "/api/backups")
	if code != http.StatusOK {
		t.Fatalf("空目录列表应 200：%d", code)
	}
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("空目录应返回 []：%v", body["items"])
	}
	if total, _ := body["totalBytes"].(float64); total != 0 {
		t.Fatalf("totalBytes 应为 0：%v", body["totalBytes"])
	}
	// JSON 字节级检查：items 是 [] 而不是 null。
	rec := postRawGet(t, s, "/api/backups")
	if !strings.Contains(rec, `"items":[]`) {
		t.Fatalf("空列表应序列化成 []：%s", rec)
	}
}

// postRawGet 发 GET 并返回原始响应体（用于断言 JSON 形状）。
func postRawGet(t *testing.T, s *Server, path string) string {
	t.Helper()
	code, body := getDesktop(t, s, path)
	if code != http.StatusOK {
		t.Fatalf("GET %s 失败：%d", path, code)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
