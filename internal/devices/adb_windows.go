//go:build windows

package devices

import (
	"context"
	"os"
	"regexp"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
)

// 本文件实现可选的 Android 模拟器前台检测：
//   adb [-s serial] shell dumpsys window → 解析 mCurrentFocus / mFocusedApp
//
// T3 增强（2026-12-03）：
//   - 多设备：adb devices 里所有在线设备逐个查询（最多 4 个）；
//   - 包名→游戏名映射；
//   - Windows 前台交叉：只有模拟器进程真的在前台时 windowsForeground=true；
//   - 可选参与准入（settings.adbForegroundAdmission，默认关）。
//
// 安全/稳定性：默认关闭；走 adapters.RunHidden（隐藏窗口）；单类超时 3s；只取包名/
// Activity，不记录完整 dumpsys；adbPath/serial 由 settings/env 提供，用 exec 参数传递。

// AdbOptions 是 adb 前台检测的配置。
type AdbOptions struct {
	Enabled bool
	Path    string
	Serial  string
}

// AdbDevice 是单台设备的 dumpsys 前台事实。
type AdbDevice struct {
	Serial   string `json:"serial"`
	OK       bool   `json:"ok"`
	Package  string `json:"package,omitempty"`
	Activity string `json:"activity,omitempty"`
	Game     string `json:"game,omitempty"`
	Focus    string `json:"focus,omitempty"`
	Error    string `json:"error,omitempty"`
}

// AdbForeground 是模拟器内部前台应用事实（JSON 直接进 devices.adb）。
type AdbForeground struct {
	Enabled  bool   `json:"enabled"`
	OK       bool   `json:"ok"`
	Serial   string `json:"serial,omitempty"`
	Package  string `json:"package,omitempty"`
	Activity string `json:"activity,omitempty"`
	Game     string `json:"game,omitempty"`
	// Emulator 是当前 Windows 前台进程里识别到的模拟器 exe（如 mumunxmain.exe）。
	Emulator string `json:"emulator,omitempty"`
	// WindowsForeground 表示模拟器窗口是否当前 Windows 前台窗口。
	WindowsForeground bool `json:"windowsForeground"`
	// Focus 是解析到的原始组件串（pkg/activity），便于排障。
	Focus string `json:"focus,omitempty"`
	// Devices 是本次查询到的所有在线设备（多开）。
	Devices []AdbDevice `json:"devices,omitempty"`
	Error   string      `json:"error,omitempty"`
}

// adbExec 是测试注入点（默认隐藏窗口执行）。
var adbExec = adapters.RunHidden

// foregroundProcName 是测试注入点（默认真实 GetForegroundWindow）。
var foregroundProcName = adapters.ForegroundProcessName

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

// adbGameName 把常见 Android 包名映射成游戏名；未知返回空。
func adbGameName(pkg string) string {
	pkg = strings.TrimSpace(pkg)
	if i := strings.IndexByte(pkg, '/'); i > 0 {
		pkg = pkg[:i]
	}
	base := strings.ToLower(pkg)
	mappings := []struct {
		prefix string
		name   string
	}{
		{"com.mihoyo.yuanshen", "原神"},
		{"com.mihoyo.hkrpg", "崩坏：星穹铁道"},
		{"com.mihoyo.nap", "绝区零"},
		{"com.mihoyo.bh3", "崩坏3"},
		{"com.kurogame.wutheringwaves", "鸣潮"},
		{"com.kurogame.gplay.wutheringwaves", "鸣潮"},
	}
	for _, m := range mappings {
		if base == m.prefix || strings.HasPrefix(base, m.prefix+".") {
			return m.name
		}
	}
	return ""
}

// emulatorProcessPatterns 是 Windows 前台进程里视为“模拟器”的关键词。
var emulatorProcessPatterns = []string{"mumu", "nemuplayer", "nemux", "ldplayer", "leidian", "bluestacks", "emulator"}

func isEmulatorProcess(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	for _, p := range emulatorProcessPatterns {
		if strings.Contains(name, p) {
			return true
		}
	}
	return false
}

// parseAdbDevices 从 `adb devices` 输出里取所有 state=device 的序列号（最多 cap 个）。
func parseAdbDevices(out string, cap int) []string {
	if cap <= 0 {
		cap = 4
	}
	seen := map[string]bool{}
	serials := make([]string, 0, 4)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "device" && !seen[fields[0]] {
			seen[fields[0]] = true
			serials = append(serials, fields[0])
			if len(serials) >= cap {
				break
			}
		}
	}
	return serials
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

// probeAdbForeground 执行一次 adb 查询；任何失败都降级成字段错误，不返回 Go error。
func probeAdbForeground(ctx context.Context, opts AdbOptions) *AdbForeground {
	r := &AdbForeground{Enabled: opts.Enabled}
	if !opts.Enabled {
		return r
	}
	// Windows 前台交叉校验：独立于 adb 是否成功，先记录当前前台进程事实。
	if name := foregroundProcName(); isEmulatorProcess(name) {
		r.Emulator = strings.ToLower(name)
		r.WindowsForeground = true
	}
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		path = "adb"
	}
	serials := []string{}
	if s := strings.TrimSpace(opts.Serial); s != "" {
		serials = []string{s}
	} else {
		out, err := adbExec(ctx, path, "devices")
		if err != nil {
			r.Error = "adb devices 失败：" + cleanAdbError(err)
			return r
		}
		serials = parseAdbDevices(string(out), 4)
		if len(serials) == 0 {
			r.Error = "没有在线 adb 设备（adb devices 无 state=device）"
			return r
		}
	}
	for _, serial := range serials {
		dev := AdbDevice{Serial: serial}
		out, err := adbExec(ctx, path, "-s", serial, "shell", "dumpsys", "window")
		if err != nil {
			dev.Error = "adb dumpsys window 失败：" + cleanAdbError(err)
			r.Devices = append(r.Devices, dev)
			continue
		}
		pkg, activity, focus, ok := ParseAdbWindowDump(string(out))
		if !ok {
			dev.Error = "未找到 mCurrentFocus / mFocusedApp（模拟器可能未进入应用或 dumpsys 格式变化）"
			r.Devices = append(r.Devices, dev)
			continue
		}
		dev.OK, dev.Package, dev.Activity, dev.Focus, dev.Game = true, pkg, activity, focus, adbGameName(pkg)
		r.Devices = append(r.Devices, dev)
		if r.OK {
			continue
		}
		r.OK = true
		r.Serial, r.Package, r.Activity, r.Focus, r.Game = serial, pkg, activity, focus, dev.Game
	}
	if !r.OK {
		r.Error = "所有 adb 设备都没有可识别的前台组件"
		if len(r.Devices) > 0 && r.Devices[0].Error != "" {
			r.Error = r.Devices[0].Error
		}
	}
	return r
}
