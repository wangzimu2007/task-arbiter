package adapters

import (
	"os"
	"strings"
)

// defaultForegroundPatterns 是探针「前台游戏」判定的默认进程名模式。
//
// 注意：探针的实现是把 tasklist 的全部进程名与这些模式做包含匹配，因此它回答的是
// 「这些游戏进程是否在跑」，不是严格的 Windows 当前前台窗口；真正的前台 PID 由
// ScanProcesses 的 GetForegroundWindow 逻辑标记。
// wuthering / wuthering waves / 鸣潮 / client-win64-shipping：鸣潮 4.0 实际进程名为
// Client-Win64-Shipping.exe，仅按 exe 名会漏；ApplyForegroundReport 会同时匹配
// 窗口标题与安装路径（含 Wuthering Waves / 鸣潮），未来版本改 exe 名仍可识别。
var defaultForegroundPatterns = []string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail", "wuthering", "wuthering waves", "鸣潮", "client-win64-shipping"}

// DefaultForegroundPatterns 返回生效的前台进程模式：
//   - 环境变量 ARBITER_FOREGROUND_PATTERNS（逗号/分号分隔，大小写不敏感）优先；
//   - 否则用内置四个游戏进程（原神/星铁/绝区零）。
//
// 修改后需要重启服务/桌面端（探针在启动时构造）。
func DefaultForegroundPatterns() []string {
	raw := strings.TrimSpace(os.Getenv("ARBITER_FOREGROUND_PATTERNS"))
	if raw == "" {
		return append([]string(nil), defaultForegroundPatterns...)
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' })
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), defaultForegroundPatterns...)
	}
	return out
}
