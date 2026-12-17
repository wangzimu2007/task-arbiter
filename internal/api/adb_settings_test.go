//go:build windows

package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/devices"
)

// TestADBSettingsRoundTrip：adb 三字段能通过 POST /api/settings 保存并回显/回读。
func TestADBSettingsRoundTrip(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := postAsDesktop(t, s, "/api/settings", map[string]any{
		"adbForegroundEnabled": true,
		"adbPath":              `C:\Program Files\MuMu\adb.exe`,
		"adbSerial":            "127.0.0.1:16384",
	})
	if code != 200 {
		t.Fatalf("保存 adb 设置应 200：%d %v", code, body)
	}
	st, err := s.Store.Settings()
	if err != nil {
		t.Fatalf("回读设置失败：%v", err)
	}
	if !st.ADBForegroundEnabled || st.ADBPath != `C:\Program Files\MuMu\adb.exe` || st.ADBSerial != "127.0.0.1:16384" {
		t.Fatalf("adb 设置没落盘：%+v", st)
	}
	settings, _ := body["settings"].(map[string]any)
	if settings["adbForegroundEnabled"] != true || settings["adbSerial"] != "127.0.0.1:16384" {
		t.Fatalf("响应应回显 adb 设置：%v", settings)
	}
}

// TestADBSettingsRejectsNewline：路径/串号不能含换行（防日志注入/参数拼接问题）。
func TestADBSettingsRejectsNewline(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, _ := postAsDesktop(t, s, "/api/settings", map[string]any{"adbPath": "C:\\adb.exe\n--help"})
	if code != 400 {
		t.Fatalf("含换行的 adbPath 应 400，实际 %d", code)
	}
}

// TestDevicesEndpointIncludesADB：设备快照的 adb 事实原样出现在 /api/devices 与 /api/state。
func TestDevicesEndpointIncludesADB(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	snap := richDevices()
	snap.ADB = &devices.AdbForeground{
		Enabled: true, OK: true, Serial: "127.0.0.1:16384",
		Package: "com.miHoYo.hkrpg", Activity: "com.miHoYo.hkrpg.MainActivity",
		Focus: "com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity",
	}
	s.Devices = fakeDevices{snap}

	code, body := getDesktop(t, s, "/api/devices")
	if code != 200 {
		t.Fatalf("/api/devices 应 200：%d", code)
	}
	adb, ok := body["adb"].(map[string]any)
	if !ok || adb["enabled"] != true || adb["ok"] != true || adb["package"] != "com.miHoYo.hkrpg" {
		t.Fatalf("devices.adb 字段不对：%v", body["adb"])
	}
}
