//go:build windows

package devices

import (
	"context"
	"strings"
	"testing"
)

func TestAdbGameNameMapping(t *testing.T) {
	cases := map[string]string{
		"com.miHoYo.Yuanshen":              "原神",
		"com.miHoYo.hkrpg":                 "崩坏：星穹铁道",
		"com.miHoYo.Nap":                   "绝区零",
		"com.miHoYo.bh3":                   "崩坏3",
		"com.kurogame.wutheringwaves":      "鸣潮",
		"com.miHoYo.hkrpg/com.miHoYo.Main": "崩坏：星穹铁道",
		"com.example.other":                "",
	}
	for pkg, want := range cases {
		if got := adbGameName(pkg); got != want {
			t.Fatalf("adbGameName(%q)=%q want %q", pkg, got, want)
		}
	}
}

func TestProbeAdbMultiDeviceAndWindowsForeground(t *testing.T) {
	oldExec, oldFg := adbExec, foregroundProcName
	defer func() { adbExec, foregroundProcName = oldExec, oldFg }()
	foregroundProcName = func() string { return "MuMuNxMain.exe" }
	adbExec = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "devices" {
			return []byte("List of devices attached\r\n127.0.0.1:16384\tdevice\r\n127.0.0.1:16386\tdevice\r\n"), nil
		}
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "16386") {
			return []byte("mCurrentFocus=Window{1 u0 com.miHoYo.Yuanshen/com.miHoYo.Yuanshen.MainActivity}\n"), nil
		}
		return []byte("mCurrentFocus=Window{2 u0 com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity}\n"), nil
	}
	r := probeAdbForeground(context.Background(), AdbOptions{Enabled: true, Path: "adb"})
	if !r.OK || !r.WindowsForeground || r.Emulator != "mumunxmain.exe" {
		t.Fatalf("Windows 前台交叉字段不对：%+v", r)
	}
	if len(r.Devices) != 2 {
		t.Fatalf("应查询到 2 台设备：%+v", r.Devices)
	}
	if r.Package != "com.miHoYo.hkrpg" || r.Game != "崩坏：星穹铁道" {
		t.Fatalf("首台设备/游戏映射不对：%+v", r)
	}
	if r.Devices[1].Game != "原神" {
		t.Fatalf("第二台游戏映射不对：%+v", r.Devices[1])
	}
}

func TestProbeAdbWindowsForegroundFalseWhenOtherApp(t *testing.T) {
	oldExec, oldFg := adbExec, foregroundProcName
	defer func() { adbExec, foregroundProcName = oldExec, oldFg }()
	foregroundProcName = func() string { return "chrome.exe" }
	adbExec = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "devices" {
			return []byte("List of devices attached\r\n127.0.0.1:16384\tdevice\r\n"), nil
		}
		return []byte("mCurrentFocus=Window{1 u0 com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity}\n"), nil
	}
	r := probeAdbForeground(context.Background(), AdbOptions{Enabled: true, Path: "adb"})
	if !r.OK || r.WindowsForeground || r.Emulator != "" {
		t.Fatalf("非模拟器前台时不应标记 WindowsForeground：%+v", r)
	}
}
