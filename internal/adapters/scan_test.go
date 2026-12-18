package adapters

import (
	"runtime"
	"testing"
	"time"
)

// TestClassify 验证签名库的类别判定（表驱动）。
//
// 只测纯字符串逻辑：进程枚举真机测试在 TestScanProcessesReal，CI/开发机上可以跳过。
func TestClassify(t *testing.T) {
	cases := []struct {
		name, image, want string
	}{
		// 已知自动化：进程名命中
		{"BetterGI.exe", `D:\software\BetterGI\BetterGI.exe`, "bettergi"},
		{"March7thAssistant.exe", `D:\M7A\March7thAssistant.exe`, "m7a"},
		{"MuMuPlayer.exe", `C:\Program Files\MuMu\MuMuPlayer.exe`, "emulator"},
		{"LdVBoxHeadless.exe", `C:\LDPlayer\LdVBoxHeadless.exe`, "emulator"},
		{"GenshinImpact.exe", `D:\Genshin\GenshinImpact.exe`, "game"},
		{"StarRail.exe", `D:\StarRail\StarRail.exe`, "game"},
		{"ok-ww.exe", `D:\ok-ww\ok-ww.exe`, "game"},
		{"AutoHotkey.exe", `C:\Program Files\AutoHotkey\AutoHotkey.exe`, "script"},
		// 路径命中（进程名被改过，但路径里还留着特征目录）
		{"renamed.exe", `D:\software\BetterGI\renamed.exe`, "bettergi"},
		// 大小写不敏感
		{"BETTERGI.EXE", `D:\BETTERGI\BETTERGI.EXE`, "bettergi"},
		{"march7thassistant.exe", `d:\m7a\march7thassistant.exe`, "m7a"},
		// 未命中
		{"notepad.exe", `C:\Windows\notepad.exe`, ""},
		{"explorer.exe", `C:\Windows\explorer.exe`, ""},
		{"python.exe", `C:\Python311\python.exe`, ""}, // 只有名字时不能判 script
		{"", "", ""},
	}
	for _, c := range cases {
		if got := Classify(c.name, c.image); got != c.want {
			t.Errorf("Classify(%q, %q) = %q，期望 %q", c.name, c.image, got, c.want)
		}
	}
}

// TestClassifyWithCmdline 验证 script 类的命令行补充规则。
func TestClassifyWithCmdline(t *testing.T) {
	cases := []struct {
		name, image, cmdline, want string
	}{
		// python / powershell 宿主 + 命令行特征词 → script
		{"python.exe", `C:\Python311\python.exe`, `python E:\tools\wrap-task.ps1 -Task bgi`, "script"},
		{"pythonw.exe", `C:\Python311\pythonw.exe`, `pythonw D:\March7thAssistant\main.py`, "script"},
		{"powershell.exe", `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, `powershell -File E:\自动化\run.ps1`, "script"},
		{"python.exe", `C:\Python311\python.exe`, `python ok-ww\main.py`, "script"},
		// 命令行是普通内容 → 不判
		{"python.exe", `C:\Python311\python.exe`, `python train.py --epochs 10`, ""},
		{"powershell.exe", `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, `powershell -c Get-Date`, ""},
		// 拿不到命令行 → 不判（避免误报）
		{"python.exe", `C:\Python311\python.exe`, "", ""},
		// 非脚本宿主：命令行里有关键词也不判 script
		{"notepad.exe", `C:\Windows\notepad.exe`, `notepad wrap-task.txt`, ""},
		// 已知签名优先于命令行规则
		{"BetterGI.exe", `D:\software\BetterGI\BetterGI.exe`, `BetterGI.exe bgi`, "bettergi"},
	}
	for _, c := range cases {
		if got := ClassifyWithCmdline(c.name, c.image, c.cmdline); got != c.want {
			t.Errorf("ClassifyWithCmdline(%q, %q, %q) = %q，期望 %q",
				c.name, c.image, c.cmdline, got, c.want)
		}
	}
}

// TestScanProcessesReal 只在 Windows 真机上跑：不列具体进程断言，只要求能枚举、
// 字段合法（PID > 0、名字非空），确认 Win32 调用没写错。
func TestScanProcessesReal(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("非 Windows 平台不枚举进程")
	}
	procs, err := ScanProcesses()
	if err != nil {
		t.Fatalf("枚举进程失败：%v", err)
	}
	if len(procs) == 0 {
		t.Fatalf("Windows 上至少应有本进程之外的系统进程")
	}
	for _, p := range procs {
		if p.PID <= 0 || p.Name == "" {
			t.Fatalf("进程条目非法：%+v", p)
		}
	}
	// 至少应有能取到路径的进程（当前用户自己的进程），证明 QueryFullProcessImageName 生效。
	withImage := 0
	for _, p := range procs {
		if p.Image != "" {
			withImage++
		}
	}
	if withImage == 0 {
		t.Fatalf("所有进程都拿不到镜像路径，QueryFullProcessImageName 可能调用有误")
	}

	// 启动时间必须落在合理区间：FILETIME 是 1601 起算的 100ns 单位，换算最容易写错。
	// 2026-12-01 真机踩坑：x/sys 的 Filetime.Nanoseconds() 已是 Unix 纳秒，再减一次
	// 1601 偏移会把启动时间算成 7292 年 —— 这条断言就是防止它再回来。
	now := time.Now()
	withMem, withStart := 0, 0
	for _, p := range procs {
		if p.WorkingSetMB > 0 {
			withMem++
		}
		if p.StartedAt.IsZero() {
			continue
		}
		withStart++
		if p.StartedAt.After(now.Add(24*time.Hour)) || p.StartedAt.Before(time.Date(2000, 1, 1, 0, 0, 0, 0, time.Local)) {
			t.Fatalf("进程 %s 启动时间不合理：%v", p.Name, p.StartedAt)
		}
	}
	if withStart == 0 {
		t.Fatalf("所有进程都取不到启动时间，GetProcessTimes 可能调用有误")
	}
	// 同理，内存计数至少对部分进程有效（psapi 调用没写错）。
	if withMem == 0 {
		t.Fatalf("所有进程都读不到工作集内存，GetProcessMemoryInfo 可能调用有误")
	}
}

// F1-S1（C1 F1 ScopeReview §2）：高/低置信、角色与旧 category 独立。
func TestClassifyProcessF1S1(t *testing.T) {
	cases := []struct {
		name, image               string
		legacy, role, conf, match string
	}{
		{"BetterGI.exe", `D:\software\BetterGI\BetterGI.exe`, "bettergi", "automation", "high", "name"},
		{" March7thAssistant.exe ", `D:\M7A\March7thAssistant.exe`, "m7a", "automation", "high", "name"},
		{"ok-ww.exe", `D:\ok-ww\ok-ww.exe`, "game", "automation", "high", "name"},
		{"BETTERGI.EXE", `D:\software\BetterGI\BETTERGI.EXE`, "bettergi", "automation", "high", "name"},
		{"March7th Launcher.exe", `D:\M7A\March7th Launcher.exe`, "m7a", "automation", "low", "name"},
		{"AutoHotkey.exe", `C:\AutoHotkey\AutoHotkey.exe`, "script", "automation", "low", "name"},
		{"AutoHotkeyU64.exe", `C:\AutoHotkey\AutoHotkeyU64.exe`, "script", "automation", "low", "name"},
		{"WuWa+.exe", `E:\GameMods\WWMI-Mods\工具\_WuWaPlus\解包\full\WuWa+.exe`, "game", "helper_installer", "low", "name"},
		{"WuWa+.exe.old", `E:\GameMods\WWMI-Mods\工具\_WuWaPlus\解包\full\WuWa+.exe.old`, "game", "unknown", "low", "name"},
		{"crashpad_handler.exe", `C:\Program Files\Netease\MuMu\nx_main\crashpad_handler.exe`, "emulator", "helper_installer", "low", "name"},
		{"echo_server.exe", `E:\Tools\wuwa-echo\vendor\echo-policy-calc\target\release\echo_server.exe`, "game", "helper_installer", "low", "name"},
		{"pythonw.exe", `E:\Tools\ok-ww\data\apps\ok-ww\python\pythonw.exe`, "game", "unknown", "low", "path"},
		{"stopwatch.exe", `E:\Tools\bgi-scan\bin\stopwatch.exe`, "bettergi", "unknown", "low", "path"},
		{"renamed.exe", `D:\software\BetterGI\renamed.exe`, "bettergi", "unknown", "low", "path"},
		{"GenshinImpact.exe", `D:\Genshin\GenshinImpact.exe`, "game", "game", "high", "name"},
		{"GenshinImpact.exe", `D:\software\BetterGI\GenshinImpact.exe`, "bettergi", "game", "high", "name"},
		{"Wuthering Waves.exe", `D:\Wuthering Waves\Wuthering Waves.exe`, "game", "game", "high", "name"},
		{"MuMuPlayer.exe", `C:\Program Files\Netease\MuMu\MuMuPlayer.exe`, "emulator", "emulator", "high", "name"},
		{"BetterGI.exe", `E:\GameMods\WWMI-Mods\工具\_WuWaPlus\BetterGI.exe`, "bettergi", "automation", "low", "name"},
		{"BetterGI", `D:\software\BetterGI\BetterGI`, "bettergi", "unknown", "low", "name"},
		{"notepad.exe", `C:\Windows\notepad.exe`, "", "unknown", "low", "none"},
		{"pythonw.exe", `E:\somewhere\pythonw.exe`, "", "unknown", "low", "none"},
		{"", "", "", "unknown", "low", "none"},
	}
	for _, c := range cases {
		got := ClassifyProcess(c.name, c.image)
		if got.LegacyCategory != c.legacy || got.Role != c.role || got.Confidence != c.conf || got.Match != c.match {
			t.Errorf("ClassifyProcess(%q,%q)=%+v want legacy=%q role=%q conf=%q match=%q", c.name, c.image, got, c.legacy, c.role, c.conf, c.match)
		}
	}
}
