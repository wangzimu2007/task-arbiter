//go:build windows

package devices

import (
	"context"
	"os"
	"regexp"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
)

// 本文件实现可选的 Android 模拟器前台检测（T 追加）：
//   adb [-s serial] shell dumpsys window → 解析 mCurrentFocus / mFocusedApp
//
// 为什么需要：MuMu/雷电等模拟器在 Windows 里只是一个进程，游戏本体跑在 Android 里；
// 只看 Windows 前台窗口无法知道模拟器里当前是哪个游戏/应用。开启后 /api/devices 与
// /api/state.devices 会带 adb 字段（只展示，不参与租约/准入）。
//
// 安全/稳定性：
//   - 默认关闭（settings.adbForegroundEnabled 或 ARBITER_ADB_FOREGROUND=1 才执行）；
//   - 走 adapters.RunHidden（隐藏窗口、CREATE_NO_WINDOW），不会抢前台；
//   - 单类超时沿用 devices.SectionTimeout（3s），adb 卡住只影响 adb 字段；
//   - 输出只取包名/Activity，不记录完整 dumpsys（里面可能含窗口列表等）；
//   - adbPath/serial 由 settings/env 提供，用 exec 参数传递，不经 shell 拼接。

// AdbOptions 是 adb 前台检测的配置。
type AdbOptions struct {
	Enabled bool
	Path    string
	Serial  string
}

// AdbForeground 是模拟器内部前台应用事实（JSON 直接进 devices.adb）。
type AdbForeground struct {
	Enabled  bool   `json:"enabled"`
	OK       bool   `json:"ok"`
	Serial   string `json:"serial,omitempty"`
	Package  string `json:"package,omitempty"`
	Activity string `json:"activity,omitempty"`
	// Focus 是解析到的原始组件串（pkg/activity），便于排障。
	Focus string `json:"focus,omitempty"`
	Error string `json:"error,omitempty"`
}

// adbExec 是测试注入点（默认隐藏窗口执行）。
var adbExec = adapters.RunHidden

func adbEnabledFromEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on", "enable", "enabled":
		return true
	}
	return false
}

// AdbOptionsFromEnv 读取 ARBITER_ADB_FOREGROUND / ARBITER_ADB_PATH / ARBITER_ADB_SERIAL。
func AdbOptionsFromEnv() AdbOptions {
	path := strings.TrimSpace(os.Getenv("ARBITER_ADB_PATH"))
	if path == "" {
		path = "adb"
	}
	return AdbOptions{
		Enabled: adbEnabledFromEnv(os.Getenv("ARBITER_ADB_FOREGROUND")),
		Path:    path,
		Serial:  strings.TrimSpace(os.Getenv("ARBITER_ADB_SERIAL")),
	}
}

var (
	// 例：mCurrentFocus=Window{2f4a3b u0 com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity}
	adbCurrentFocusRe = regexp.MustCompile(`mCurrentFocus=Window\{[^}]*?\s([A-Za-z0-9_][A-Za-z0-9_.]*)/([A-Za-z0-9_.$]+)[^}]*\}`)
	// 例：mFocusedApp=ActivityRecord{... u0 com.miHoYo.hkrpg/.MainActivity t123}
	adbFocusedAppRe = regexp.MustCompile(`mFocusedApp=ActivityRecord\{[^}]*?\s([A-Za-z0-9_][A-Za-z0-9_.]*)/([A-Za-z0-9_.$]+)[^}]*\}`)
)

// ParseAdbWindowDump 从 `dumpsys window` 输出里解析当前前台组件。
//
// 优先 mCurrentFocus（窗口焦点），没有时回退 mFocusedApp（应用焦点）；Activity 以
// 「.」开头时补全包名。返回 ok=false 表示输出里没有可识别的组件（例如模拟器启动中）。
func ParseAdbWindowDump(out string) (pkg, activity, focus string, ok bool) {
	if m := adbCurrentFocusRe.FindStringSubmatch(out); len(m) == 3 {
		return normalizeAdbComponent(m[1], m[2])
	}
	if m := adbFocusedAppRe.FindStringSubmatch(out); len(m) == 3 {
		return normalizeAdbComponent(m[1], m[2])
	}
	return "", "", "", false
}

func normalizeAdbComponent(pkg, activity string) (string, string, string, bool) {
	pkg = strings.TrimSpace(pkg)
	activity = strings.TrimSpace(activity)
	if pkg == "" {
		return "", "", "", false
	}
	switch {
	case strings.HasPrefix(activity, "."):
		activity = pkg + activity
	case activity != "" && !strings.Contains(activity, "."):
		activity = pkg + "." + activity
	}
	if activity == "" {
		activity = pkg
	}
	return pkg, activity, pkg + "/" + activity, true
}

// firstAdbDevice 从 `adb devices` 输出里选第一个 state=device 的序列号。
func firstAdbDevice(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "device" {
			return fields[0]
		}
	}
	return ""
}

func cleanAdbError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.Join(strings.Fields(err.Error()), " ")
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	return msg
}

// probeAdbForeground 执行一次 adb 查询；任何失败都降级成字段错误，不返回 Go error
// （由 section 采集器统一处理超时；这里只把失败事实放进 ADB 对象）。
func probeAdbForeground(ctx context.Context, opts AdbOptions) *AdbForeground {
	r := &AdbForeground{Enabled: opts.Enabled}
	if !opts.Enabled {
		return r
	}
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		path = "adb"
	}
	serial := strings.TrimSpace(opts.Serial)
	if serial == "" {
		out, err := adbExec(ctx, path, "devices")
		if err != nil {
			r.Error = "adb devices 失败：" + cleanAdbError(err)
			return r
		}
		serial = firstAdbDevice(string(out))
		if serial == "" {
			r.Error = "没有在线 adb 设备（adb devices 无 state=device）"
			return r
		}
	}
	r.Serial = serial
	out, err := adbExec(ctx, path, "-s", serial, "shell", "dumpsys", "window")
	if err != nil {
		r.Error = "adb dumpsys window 失败：" + cleanAdbError(err)
		return r
	}
	pkg, activity, focus, ok := ParseAdbWindowDump(string(out))
	if !ok {
		r.Error = "未找到 mCurrentFocus / mFocusedApp（模拟器可能未进入应用或 dumpsys 格式变化）"
		return r
	}
	r.OK, r.Package, r.Activity, r.Focus = true, pkg, activity, focus
	return r
}
