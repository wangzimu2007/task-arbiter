//go:build windows

package main

// T32 桌面绑定测试：备份 / 恢复 / 导出四个绑定方法只做转发，这里验证
// 1) 本地库模式下真的能生成快照、能列出、能恢复、能导出；
// 2) 参数/错误语义原样透传（未知备份名 → not_found）；
// 3) 没有窗口上下文时不弹框（ExportData 返回"窗口尚未就绪"而不是 panic）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
)

func TestBackupBindingsLocalMode(t *testing.T) {
	app, _ := newTestApp(t)

	// BackupNow → 快照落盘
	raw, err := app.BackupNow()
	if err != nil {
		t.Fatalf("BackupNow 失败：%v", err)
	}
	var made map[string]any
	if err := json.Unmarshal([]byte(raw), &made); err != nil {
		t.Fatalf("BackupNow 返回不是 JSON：%v %s", err, raw)
	}
	if made["ok"] != true {
		t.Fatalf("BackupNow 应 ok：%s", raw)
	}
	name, _ := made["name"].(string)
	if !backup.ValidName(name) {
		t.Fatalf("备份名不合法：%v", name)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(app.dbPath), backup.BackupDirName, name)); statErr != nil {
		t.Fatalf("快照文件没落盘：%v", statErr)
	}

	// ListBackups → 能看到刚生成的快照
	raw, err = app.ListBackups()
	if err != nil {
		t.Fatalf("ListBackups 失败：%v", err)
	}
	var list struct {
		Items []struct {
			Name      string `json:"name"`
			Size      int64  `json:"size"`
			CreatedAt string `json:"createdAt"`
		} `json:"items"`
		TotalBytes int64 `json:"totalBytes"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatalf("ListBackups 返回不是 JSON：%v %s", err, raw)
	}
	if len(list.Items) != 1 || list.Items[0].Name != name || list.Items[0].Size <= 0 {
		t.Fatalf("备份列表不对：%s", raw)
	}

	// RestoreBackup → 成功 + 恢复前自动备份
	raw, err = app.RestoreBackup(name)
	if err != nil {
		t.Fatalf("RestoreBackup 失败：%v", err)
	}
	var restored map[string]any
	if err := json.Unmarshal([]byte(raw), &restored); err != nil {
		t.Fatalf("RestoreBackup 返回不是 JSON：%v %s", err, raw)
	}
	if restored["ok"] != true {
		t.Fatalf("恢复应 ok：%s", raw)
	}
	pre, _ := restored["preRestoreBackup"].(string)
	if !strings.HasPrefix(pre, backup.PreRestorePrefix) || !backup.ValidName(pre) {
		t.Fatalf("恢复前自动备份名不对：%v", pre)
	}

	// 未知备份名 → 404 语义透传（不是 5xx，所以不走 error 返回）。
	raw, err = app.RestoreBackup("arbiter-20260101-000000.db")
	if err != nil {
		t.Fatalf("未知备份名不该当 5xx 抛错：%v", err)
	}
	var missing map[string]any
	if err := json.Unmarshal([]byte(raw), &missing); err != nil {
		t.Fatalf("未知备份名返回不是 JSON：%v %s", err, raw)
	}
	if missing["error"] != "not_found" {
		t.Fatalf("未知备份名应返回 not_found：%s", raw)
	}
}

func TestExportDataWithoutWindow(t *testing.T) {
	app, _ := newTestApp(t)
	// 窗口上下文为空（单测/启动早期）：生成 zip 但弹不出「另存为」，必须如实报错而不是 panic。
	raw, err := app.ExportData()
	if err == nil {
		t.Fatalf("没有窗口上下文时应返回错误")
	}
	var res map[string]any
	if jsonErr := json.Unmarshal([]byte(raw), &res); jsonErr != nil {
		t.Fatalf("ExportData 返回不是 JSON：%v %s", jsonErr, raw)
	}
	if res["ok"] != false {
		t.Fatalf("没有窗口时 ok 应为 false：%s", raw)
	}
	if msg, _ := res["error"].(string); !strings.Contains(msg, "窗口") {
		t.Fatalf("错误提示应说明窗口未就绪：%s", raw)
	}
}
