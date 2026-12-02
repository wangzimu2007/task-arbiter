package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
)

// TestApplyAdbForegroundAdmission：默认关不改行为；只有 adb OK + 模拟器在 Windows 前台才并入。
func TestApplyAdbForegroundAdmission(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	base := richDevices()
	base.ADB = &devices.AdbForeground{
		Enabled: true, OK: true, WindowsForeground: true,
		Package: "com.miHoYo.hkrpg", Game: "崩坏：星穹铁道",
	}
	s.Devices = fakeDevices{base}
	st := freeState()

	// 默认关：不变。
	st.Settings.ADBForegroundAdmission = false
	if got := s.ApplyAdbForegroundAdmission(st, core.ProbeResult{Foreground: []string{"yuanshen.exe"}}); len(got.Foreground) != 1 {
		t.Fatalf("默认关不应并入：%+v", got.Foreground)
	}
	// 打开且交叉满足：并入 adb 包名。
	st.Settings.ADBForegroundAdmission = true
	got := s.ApplyAdbForegroundAdmission(st, core.ProbeResult{Foreground: []string{"yuanshen.exe"}})
	if len(got.Foreground) != 2 || got.Foreground[1] != "adb:com.miHoYo.hkrpg" {
		t.Fatalf("打开后应并入 adb 包名：%+v", got.Foreground)
	}
	// 模拟器不在 Windows 前台：不并入。
	base.ADB.WindowsForeground = false
	s.Devices = fakeDevices{base}
	if got := s.ApplyAdbForegroundAdmission(st, core.ProbeResult{}); len(got.Foreground) != 0 {
		t.Fatalf("不在前台不应并入：%+v", got.Foreground)
	}
	// adb 失败：不并入。
	base.ADB.WindowsForeground = true
	base.ADB.OK = false
	s.Devices = fakeDevices{base}
	if got := s.ApplyAdbForegroundAdmission(st, core.ProbeResult{}); len(got.Foreground) != 0 {
		t.Fatalf("adb 失败不应并入：%+v", got.Foreground)
	}
}
