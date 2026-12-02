//go:build windows

package devices

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseAdbWindowDumpCurrentFocus(t *testing.T) {
	out := `
WINDOW MANAGER WINDOWS (dumpsys window windows)
  mCurrentFocus=Window{2f4a3b u0 com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity}
  mFocusedApp=ActivityRecord{8b1c2d u0 com.miHoYo.hkrpg/.MainActivity t123}
`
	pkg, activity, focus, ok := ParseAdbWindowDump(out)
	if !ok || pkg != "com.miHoYo.hkrpg" || activity != "com.miHoYo.hkrpg.MainActivity" || focus != "com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity" {
		t.Fatalf("mCurrentFocus 解析不对：pkg=%q act=%q focus=%q ok=%v", pkg, activity, focus, ok)
	}
}

func TestParseAdbWindowDumpFocusedAppFallback(t *testing.T) {
	out := `
  mCurrentFocus=null
  mFocusedApp=ActivityRecord{8b1c2d u0 com.miHoYo.Yuanshen/.MainActivity t123}
`
	pkg, activity, focus, ok := ParseAdbWindowDump(out)
	if !ok || pkg != "com.miHoYo.Yuanshen" || activity != "com.miHoYo.Yuanshen.MainActivity" {
		t.Fatalf("mFocusedApp 回退解析不对：pkg=%q act=%q focus=%q ok=%v", pkg, activity, focus, ok)
	}
}

func TestParseAdbWindowDumpLauncherAndGarbage(t *testing.T) {
	// 桌面 launcher 也是合法前台组件；解析器只报事实，不判断“是不是游戏”。
	out := "  mCurrentFocus=Window{1 u0 com.mumu.launcher/com.mumu.launcher.HomeActivity}"
	if pkg, _, _, ok := ParseAdbWindowDump(out); !ok || pkg != "com.mumu.launcher" {
		t.Fatalf("launcher 应解析成功：pkg=%q ok=%v", pkg, ok)
	}
	if _, _, _, ok := ParseAdbWindowDump("nothing here"); ok {
		t.Fatal("无组件输出不应 ok")
	}
}

func TestAdbOptionsFromEnv(t *testing.T) {
	t.Setenv("ARBITER_ADB_FOREGROUND", "1")
	t.Setenv("ARBITER_ADB_PATH", `C:\Program Files\MuMu\adb.exe`)
	t.Setenv("ARBITER_ADB_SERIAL", "127.0.0.1:16384")
	o := AdbOptionsFromEnv()
	if !o.Enabled || o.Path != `C:\Program Files\MuMu\adb.exe` || o.Serial != "127.0.0.1:16384" {
		t.Fatalf("环境变量解析不对：%+v", o)
	}
	t.Setenv("ARBITER_ADB_FOREGROUND", "0")
	if AdbOptionsFromEnv().Enabled {
		t.Fatal("0/false 应关闭")
	}
}

func TestProbeAdbForegroundAutoSerialAndParse(t *testing.T) {
	old := adbExec
	defer func() { adbExec = old }()
	var calls [][]string
	adbExec = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return []byte("List of devices attached\r\n127.0.0.1:16384\tdevice\r\nemulator-5554\toffline\r\n"), nil
		}
		return []byte("mCurrentFocus=Window{2f4a3b u0 com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity}\n"), nil
	}
	r := probeAdbForeground(context.Background(), AdbOptions{Enabled: true, Path: "adb"})
	if !r.OK || r.Serial != "127.0.0.1:16384" || r.Package != "com.miHoYo.hkrpg" {
		t.Fatalf("探针结果不对：%+v", r)
	}
	if len(calls) != 2 {
		t.Fatalf("应执行 devices + dumpsys 两次，实际 %d：%v", len(calls), calls)
	}
	got := strings.Join(calls[1], " ")
	if !strings.Contains(got, "-s 127.0.0.1:16384 shell dumpsys window") {
		t.Fatalf("dumpsys 参数不对：%s", got)
	}
}

func TestProbeAdbForegroundFailures(t *testing.T) {
	old := adbExec
	defer func() { adbExec = old }()

	// 未启用：直接返回 enabled=false，不执行 adb。
	called := false
	adbExec = func(context.Context, string, ...string) ([]byte, error) { called = true; return nil, nil }
	if r := probeAdbForeground(context.Background(), AdbOptions{}); r.Enabled || called {
		t.Fatalf("未启用不应执行 adb：%+v called=%v", r, called)
	}

	// 没有在线设备。
	adbExec = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("List of devices attached\r\n"), nil
	}
	if r := probeAdbForeground(context.Background(), AdbOptions{Enabled: true, Path: "adb"}); r.OK || !strings.Contains(r.Error, "没有在线") {
		t.Fatalf("无设备应降级：%+v", r)
	}

	// adb 报错。
	adbExec = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("adb server not running")
	}
	if r := probeAdbForeground(context.Background(), AdbOptions{Enabled: true, Path: "adb"}); r.OK || !strings.Contains(r.Error, "adb devices 失败") {
		t.Fatalf("adb 失败应降级：%+v", r)
	}
}
