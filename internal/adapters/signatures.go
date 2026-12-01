package adapters

import "strings"

// Signature 是一条「已知自动化程序」的识别规则。
//
// 这是**启发式**识别，不是权威判断：只看进程名/路径包含的关键词，宁可漏判也不做
// 危险动作——命中以后只会在 UI 上提示「发现未登记的外部自动化」，由用户决定登记还是忽略。
type Signature struct {
	Category string
	Pattern  []string // 全小写、包含匹配
}

// KnownSignatures 是内置签名库（顺序即优先级，先命中先返回）。
//
// 关键词按本机实际会跑的工具来：
//   - bettergi   BetterGI（更好的原神）
//   - m7a        三月七小助手 / March7thAssistant（星铁）
//   - emulator   安卓模拟器（MuMu / 雷电 / 蓝叠）——自动化常常跑在模拟器里
//   - game       原神 / 星铁 / 绝区零 / 鸣潮本体，以及鸣潮自动化 ok-ww
//   - script     通用按键脚本（AutoHotkey / PyAutoGUI 系）
var KnownSignatures = []Signature{
	{"bettergi", []string{"bettergi", "bgi"}},
	{"m7a", []string{"march7th", "m7a"}},
	{"emulator", []string{"mumu", "nemuplayer", "ldplayer", "leidian", "bluestacks", "emulator"}},
	{"game", []string{"yuanshen", "genshinimpact", "starrail", "zenlesszonezero", "wuthering", "wuwa", "ok-ww"}},
	{"script", []string{"autohotkey", "ahk", "pyautogui"}},
}

// scriptCmdlinePatterns 是 script 类的「命令行」补充规则。
//
// 为什么单列：python.exe / powershell.exe 这种通用宿主进程只看名字分不清是在跑
// 自动化脚本还是普通脚本，误报会直接把用户自己的工具列成「外部自动化」。所以只有
// 真拿到命令行、且命令行里出现下面这些特征词时才判为 script；拿不到命令行时**不判**。
var scriptCmdlinePatterns = []string{"wrap-task", "bgi", "march7th", "ok-ww", "自动化"}

// scriptHosts 是能套 script 命令行规则的宿主进程名（小写，含扩展名）。
var scriptHosts = []string{"python.exe", "pythonw.exe", "powershell.exe"}

// Classify 判断进程属于哪个已知类别；未命中返回 ""。
//
// name 一般是进程名（如 "BetterGI.exe"），image 是完整路径；两者都参与包含匹配
// （有些工具改名启动，但路径里还留着特征目录）。匹配一律大小写不敏感。
func Classify(name, image string) string {
	return ClassifyWithCmdline(name, image, "")
}

// ClassifyWithCmdline 同 Classify，但额外接受命令行文本（拿不到时传 ""）。
//
// 命令行只用于 script 类的补充规则（见 scriptCmdlinePatterns），其它类别不受影响。
func ClassifyWithCmdline(name, image, cmdline string) string {
	hay := strings.ToLower(strings.TrimSpace(name) + " " + strings.TrimSpace(image))
	for _, sig := range KnownSignatures {
		for _, pat := range sig.Pattern {
			if pat != "" && strings.Contains(hay, pat) {
				return sig.Category
			}
		}
	}
	// 通用宿主进程 + 命令行特征词 → script；没有命令行就不猜（避免误报）。
	if strings.TrimSpace(cmdline) == "" {
		return ""
	}
	if !isScriptHost(name) {
		return ""
	}
	cmd := strings.ToLower(cmdline)
	for _, pat := range scriptCmdlinePatterns {
		if pat != "" && strings.Contains(cmd, pat) {
			return "script"
		}
	}
	return ""
}

// isScriptHost 判断进程名是不是通用脚本宿主（python / powershell）。
func isScriptHost(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, h := range scriptHosts {
		if n == h {
			return true
		}
	}
	return false
}
