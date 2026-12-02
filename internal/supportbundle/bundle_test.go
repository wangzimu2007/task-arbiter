package supportbundle

import (
	"archive/zip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func TestBuildIncludesRedactedFacts(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(filepath.Join(dataDir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "arbiter.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	off := false
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Settings: core.Settings{
			NotifyWechatURL: "https://sctapi.ftqq.com/SECRET.send",
			NotifyEnabled:   &off,
		},
		Tasks: []core.Task{
			{ID: "task-run", Title: "机密任务标题", Status: core.TaskRunning, LeaseID: "lease-1"},
			{ID: "task-pending", Title: "待批准", Status: core.TaskPending},
		},
		Leases: []core.Lease{{ID: "lease-1", TaskID: "task-run", HolderPID: 1234}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("保存状态失败：%v", err)
	}
	if err := db.InsertEvent("test_event", "test", `{"ok":true}`, time.Now().Format(time.RFC3339)); err != nil {
		t.Fatalf("插事件失败：%v", err)
	}
	_ = db.Close()

	if err := os.WriteFile(filepath.Join(dataDir, "logs", "service.log"), []byte("line1\nX-Arbiter-Token=abc123secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "bundle.zip")
	got, err := Build(Options{
		DBPath: dbPath, DataDir: dataDir, OutPath: out, LogLines: 10,
		Version: "test-version", Commit: "abc123", BuildAt: "2026-12-03T02:00:00Z",
		Now: time.Date(2026, 12, 3, 2, 0, 0, 0, time.Local),
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got != out {
		t.Fatalf("返回路径不对：%s", got)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("zip 打不开：%v", err)
	}
	defer zr.Close()
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		files[f.Name] = b
	}
	for _, want := range []string{"README.txt", "manifest.json", "state-summary.json", "settings-redacted.json", "health.json", "audit-verify.json", "service-log-tail.txt"} {
		if _, ok := files[want]; !ok {
			t.Fatalf("缺条目 %s（实际 %v）", want, keys(files))
		}
	}
	if strings.Contains(string(files["settings-redacted.json"]), "SECRET") {
		t.Fatalf("settings 泄漏了推送 URL：%s", files["settings-redacted.json"])
	}
	var settings map[string]any
	if err := json.Unmarshal(files["settings-redacted.json"], &settings); err != nil {
		t.Fatalf("settings JSON 坏：%v", err)
	}
	if settings["notifyWechatConfigured"] != true {
		t.Fatalf("应保留 configured 事实：%v", settings)
	}
	if strings.Contains(string(files["service-log-tail.txt"]), "abc123secret") || !strings.Contains(string(files["service-log-tail.txt"]), "***") {
		t.Fatalf("日志未脱敏：%s", files["service-log-tail.txt"])
	}
	var summary map[string]any
	if err := json.Unmarshal(files["state-summary.json"], &summary); err != nil {
		t.Fatalf("summary JSON 坏：%v", err)
	}
	if summary["tasks"] != float64(2) || summary["running"] != float64(1) {
		t.Fatalf("summary 计数不对：%v", summary)
	}
	if _, ok := summary["taskTitles"]; ok {
		t.Fatal("诊断包不应包含任务标题")
	}
}

func TestBuildToleratesMissingLogs(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "arbiter.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Save(&core.State{SchemaVersion: store.SchemaVersion})
	_ = db.Close()
	out := filepath.Join(dir, "b.zip")
	if _, err := Build(Options{DBPath: dbPath, OutPath: out, LogLines: 5}); err != nil {
		t.Fatalf("缺日志不应失败：%v", err)
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
