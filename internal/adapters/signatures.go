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

// F1-S1（C1 F1 ScopeReview §2）：新角色/置信度/证据来源。
// 旧 Classify/classifyCategory 语义保持不变；新 role 与旧 category 独立计算。
const (
	RoleAutomation      = "automation"
	RoleGame            = "game"
	RoleEmulator        = "emulator"
	RoleHelperInstaller = "helper_installer"
	RoleUnknown         = "unknown"

	ConfidenceHigh = "high"
	ConfidenceLow  = "low"

	MatchName = "name"
	MatchPath = "path"
	MatchNone = "none"
)

// ProcessClassification 是 F1-S1 的附加解释；LegacyCategory 由旧 Classify 原样给出。
type ProcessClassification struct {
	LegacyCategory string
	Role           string
	Confidence     string
	Match          string
}

type exactRoleEntry struct {
	role string
	conf string
}

// exactProcessRoles：仅以**完整可执行文件名**（去首尾空白、大小写不敏感）精确匹配。
// C1 条件：
//   - 高置信 automation 仅 BetterGI.exe / March7thAssistant.exe / ok-ww.exe 三个；
//   - 启动器/通用解释器（March7th Launcher.exe、AutoHotkey*.exe 逐个列名）只给低置信；
//   - 安装器/更新器/模拟器辅助（WuWa+.exe、crashpad_handler.exe 等）→ helper_installer/low；
//   - 游戏/模拟器主程序精确名可为 high 角色（通知资格仍按 role 排除）；
//   - 不用前缀/短词/通配符晋升 high；不裁任意末扩展名（如 WuWa+.exe.old 不命中）。
var exactProcessRoles = map[string]exactRoleEntry{
	// high automation（仅 3 个）
	"bettergi.exe":          {RoleAutomation, ConfidenceHigh},
	"march7thassistant.exe": {RoleAutomation, ConfidenceHigh},
	"ok-ww.exe":             {RoleAutomation, ConfidenceHigh},
	// 启动器/通用解释器：低置信线索，不通知
	"march7th launcher.exe": {RoleAutomation, ConfidenceLow},
	"autohotkey.exe":        {RoleAutomation, ConfidenceLow},
	"autohotkeyu64.exe":     {RoleAutomation, ConfidenceLow},
	"autohotkeyu32.exe":     {RoleAutomation, ConfidenceLow},
	"autohotkeya32.exe":     {RoleAutomation, ConfidenceLow},
	// 安装器/更新器/模拟器辅助：低置信，不通知
	"wuwa+.exe":             {RoleHelperInstaller, ConfidenceLow},
	"crashpad_handler.exe":  {RoleHelperInstaller, ConfidenceLow},
	"echo_server.exe":       {RoleHelperInstaller, ConfidenceLow},
	"adb.exe":               {RoleHelperInstaller, ConfidenceLow},
	"aria2.exe":             {RoleHelperInstaller, ConfidenceLow},
	"mumuremoteservice.exe": {RoleHelperInstaller, ConfidenceLow},
	"mumunxservice.exe":     {RoleHelperInstaller, ConfidenceLow},
	// 游戏/模拟器主程序：精确名可为 high 角色；通知资格由 role 排除
	"genshinimpact.exe":   {RoleGame, ConfidenceHigh},
	"starrail.exe":        {RoleGame, ConfidenceHigh},
	"zenlesszonezero.exe": {RoleGame, ConfidenceHigh},
	"wuthering waves.exe": {RoleGame, ConfidenceHigh},
	"mumuplayer.exe":      {RoleEmulator, ConfidenceHigh},
	"ldvboxheadless.exe":  {RoleEmulator, ConfidenceHigh},
}

// helperPathTokens：明确辅助/安装器目录证据；精确 high automation 名落在这些目录时
// 视为名称/路径冲突，不推 high（C1 §2 “精确角色与可靠辅助证据冲突…不推高置信”）。
var helperPathTokens = []string{"_wuwaplus", "wuwa-echo", "bgi-scan"}

// ClassifyProcess 返回 F1-S1 分类（旧 category + 新 role/confidence/match）。
// 角色判断只用进程名/镜像路径；不采集 cmdline；不因路径把低置信线索晋升 high。
func ClassifyProcess(name, image string) ProcessClassification {
	legacy := Classify(name, image)
	n := strings.ToLower(strings.TrimSpace(name))
	img := strings.ToLower(strings.TrimSpace(image))
	if e, ok := exactProcessRoles[n]; ok {
		conf := e.conf
		if e.role == RoleAutomation && conf == ConfidenceHigh {
			for _, tok := range helperPathTokens {
				if tok != "" && strings.Contains(img, tok) {
					conf = ConfidenceLow // 名称/路径冲突：不推 high
					break
				}
			}
		}
		return ProcessClassification{LegacyCategory: legacy, Role: e.role, Confidence: conf, Match: MatchName}
	}
	if legacy != "" {
		// 弱名称命中（旧签名子串）→ name/low；否则是路径证据 → path/low；角色不明用 unknown。
		lowerName := n
		for _, sig := range KnownSignatures {
			for _, pat := range sig.Pattern {
				if pat != "" && strings.Contains(lowerName, pat) {
					return ProcessClassification{LegacyCategory: legacy, Role: RoleUnknown, Confidence: ConfidenceLow, Match: MatchName}
				}
			}
		}
		return ProcessClassification{LegacyCategory: legacy, Role: RoleUnknown, Confidence: ConfidenceLow, Match: MatchPath}
	}
	return ProcessClassification{LegacyCategory: "", Role: RoleUnknown, Confidence: ConfidenceLow, Match: MatchNone}
}
