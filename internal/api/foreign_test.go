package api

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/api/admin"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// fakeScan 替换 admin.ScanProcesses（测试注入点），返回固定进程表并统计扫描次数。
// 每个用例结束恢复原扫描函数并清掉 3 秒缓存/会话忽略，避免用例之间串状态。
func fakeScan(t *testing.T, procs []adapters.ProcInfo) *int {
	t.Helper()
	calls := 0
	old := admin.ScanProcesses
	admin.ScanProcesses = func() ([]adapters.ProcInfo, error) {
		calls++
		return procs, nil
	}
	admin.ResetForeignScanState()
	t.Cleanup(func() {
		admin.ScanProcesses = old
		admin.ResetForeignScanState()
	})
	return &calls
}

func ptrBool(v bool) *bool { return &v }

// foreignItems 从 GET /api/foreign-processes 的响应体里取出 items。
func foreignItems(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("items 不是数组：%#v", body)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		m, ok := x.(map[string]any)
		if !ok {
			t.Fatalf("item 不是对象：%#v", x)
		}
		out = append(out, m)
	}
	return out
}

// findItem 按 pid 找一行。
func findItem(t *testing.T, items []map[string]any, pid int) map[string]any {
	t.Helper()
	for _, it := range items {
		if int(it["pid"].(float64)) == pid {
			return it
		}
	}
	t.Fatalf("没找到 pid=%d 的条目：%v", pid, items)
	return nil
}

// TestForeignProcessesShape 验证 GET 的响应形状与基础字段。
func TestForeignProcessesShape(t *testing.T) {
	started := time.Date(2026, 11, 30, 8, 0, 0, 0, time.Local)
	fakeScan(t, []adapters.ProcInfo{
		{PID: 111, Name: "BetterGI.exe", Image: `D:\software\BetterGI\BetterGI.exe`,
			StartedAt: started, WorkingSetMB: 420.5},
		// 系统关键进程：不列出
		{PID: 222, Name: "svchost.exe", Image: `C:\Windows\System32\svchost.exe`,
			StartedAt: started, WorkingSetMB: 30},
		// 本服务/桌面端自身：不列出
		{PID: os.Getpid(), Name: "arbiter.exe", Image: `E:\task-arbiter-v2\arbiter.exe`,
			StartedAt: started, WorkingSetMB: 10},
	})
	s := newTestServer(t, freeState(), goodProbe())
	code, body := getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET 失败：%d %v", code, body)
	}
	if body["scannedAt"] == nil || body["scannedAt"] == "" {
		t.Fatalf("scannedAt 缺失：%v", body)
	}
	if body["scanEnabled"] != true {
		t.Fatalf("启用扫描时 scanEnabled 应为 true：%v", body)
	}
	items := foreignItems(t, body)
	if len(items) != 1 {
		t.Fatalf("只应列出 BetterGI.exe 一条：%v", items)
	}
	it := items[0]
	if int(it["pid"].(float64)) != 111 || it["name"] != "BetterGI.exe" {
		t.Fatalf("基础字段不对：%v", it)
	}
	if it["image"] != `D:\software\BetterGI\BetterGI.exe` {
		t.Fatalf("image 不对：%v", it["image"])
	}
	if it["startedAt"] != "2026-11-30T08:00:00" {
		t.Fatalf("startedAt 格式不对：%v", it["startedAt"])
	}
	if int(it["runningMin"].(float64)) != 120 {
		t.Fatalf("runningMin 应为 120：%v", it["runningMin"])
	}
	if it["workingSetMB"].(float64) != 420.5 {
		t.Fatalf("workingSetMB 不对：%v", it["workingSetMB"])
	}
	if it["category"] != "bettergi" {
		t.Fatalf("category 应为 bettergi：%v", it["category"])
	}
	if it["foreground"] != false || it["registered"] != false || it["ignored"] != false ||
		it["protected"] != false || it["registryName"] != "" {
		t.Fatalf("默认标记不对：%v", it)
	}
}

// TestForeignProcessMarks 验证 registered / protected / ignored 三条标记规则。
func TestForeignProcessMarks(t *testing.T) {
	st := freeState()
	st.Registry = []core.RegistryEntry{
		{Name: "BetterGI", Title: "BetterGI.exe", Resources: []string{"cpu"}, Enabled: true},
	}
	st.Protected = []core.Protected{
		{ID: "p1", Name: "MuMu", Match: "mumu", Kind: "process", Enabled: true},
		// 停用的保护项不算
		{ID: "p2", Name: "Notepad", Match: "notepad", Kind: "process", Enabled: false},
	}
	st.Settings.IgnoredProcesses = []string{"mumuplayer.exe"}
	fakeScan(t, []adapters.ProcInfo{
		{PID: 111, Name: "BetterGI.exe", Image: `D:\BetterGI\BetterGI.exe`, WorkingSetMB: 400},
		{PID: 222, Name: "MuMuPlayer.exe", Image: `C:\MuMu\MuMuPlayer.exe`, WorkingSetMB: 900},
		// 未知的高占用进程：开关关着时不该出现
		{PID: 333, Name: "bigtool.exe", Image: `C:\tools\bigtool.exe`, WorkingSetMB: 800},
	})
	s := newTestServer(t, st, goodProbe())

	code, body := getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET 失败：%d %v", code, body)
	}
	items := foreignItems(t, body)
	if len(items) != 2 {
		t.Fatalf("未知进程不应列出（开关默认关）：%v", items)
	}
	betterGI := findItem(t, items, 111)
	if betterGI["registered"] != true || betterGI["registryName"] != "BetterGI.exe" {
		t.Fatalf("已登记标记不对：%v", betterGI)
	}
	mumu := findItem(t, items, 222)
	if mumu["protected"] != true {
		t.Fatalf("保护名单命中应为 protected=true：%v", mumu)
	}
	if mumu["ignored"] != true {
		t.Fatalf("永久忽略名单命中应为 ignored=true：%v", mumu)
	}

	// 打开「同时显示高占用未知进程」后，bigtool.exe 应出现且 category 为空
	if code, resp := post(t, s, "/api/settings", map[string]any{"foreignScanUnknown": true}); code != 200 {
		t.Fatalf("打开未知进程开关失败：%d %v", code, resp)
	}
	code, body = getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET 失败：%d %v", code, body)
	}
	items = foreignItems(t, body)
	if len(items) != 3 {
		t.Fatalf("开启未知进程后应有 3 条：%v", items)
	}
	unknown := findItem(t, items, 333)
	if unknown["category"] != "" {
		t.Fatalf("未知进程 category 应为空：%v", unknown)
	}
}

// TestForeignScanDisabled 验证显式关闭后连进程枚举都不做。
func TestForeignScanDisabled(t *testing.T) {
	st := freeState()
	st.Settings.ForeignScanEnabled = ptrBool(false)
	calls := fakeScan(t, []adapters.ProcInfo{
		{PID: 111, Name: "BetterGI.exe", Image: `D:\BetterGI\BetterGI.exe`},
	})
	s := newTestServer(t, st, goodProbe())
	code, body := getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("关闭检测时 GET 也应 200：%d %v", code, body)
	}
	if body["scanEnabled"] != false {
		t.Fatalf("关闭检测时 scanEnabled 应为 false：%v", body)
	}
	if items := foreignItems(t, body); len(items) != 0 {
		t.Fatalf("关闭后不应列出任何进程：%v", items)
	}
	if *calls != 0 {
		t.Fatalf("关闭后不应调用进程扫描，实际调用 %d 次", *calls)
	}
}

// TestForeignRegister 验证登记语义：追加 Kind=external 的登记项、幂等、404/400。
func TestForeignRegister(t *testing.T) {
	fakeScan(t, []adapters.ProcInfo{
		{PID: 4242, Name: "BetterGI.exe", Image: `D:\BetterGI\BetterGI.exe`},
	})
	s := newTestServer(t, freeState(), goodProbe())

	code, body := post(t, s, "/api/foreign-processes/register", map[string]any{"pid": 4242})
	if code != 200 || body["ok"] != true {
		t.Fatalf("登记失败：%d %v", code, body)
	}
	entry := body["entry"].(map[string]any)
	if entry["name"] != "BetterGI" || entry["title"] != "BetterGI.exe" {
		t.Fatalf("登记项名称不对：%v", entry)
	}
	if entry["kind"] != "external" || entry["priority"] != "P2" || entry["durationMin"].(float64) != 0 ||
		entry["preapproved"] != false || entry["enabled"] != true {
		t.Fatalf("登记项默认字段不对：%v", entry)
	}
	if res := entry["resources"].([]any); len(res) != 1 || res[0] != "cpu" {
		t.Fatalf("登记项资源应为 [cpu]：%v", entry["resources"])
	}

	// 重复登记同一个进程：幂等，不追加重复行
	if code, body = post(t, s, "/api/foreign-processes/register", map[string]any{"pid": 4242}); code != 200 {
		t.Fatalf("重复登记失败：%d %v", code, body)
	}
	_, stBody := getDesktop(t, s, "/api/state")
	if n := len(stBody["registry"].([]any)); n != 1 {
		t.Fatalf("重复登记后登记表应仍为 1 条，实际 %d", n)
	}

	// 已退出的 PID → 404 not_found
	code, body = post(t, s, "/api/foreign-processes/register", map[string]any{"pid": 999})
	if code != 404 || body["error"] != "not_found" {
		t.Fatalf("不存在的 pid 应 404 not_found：%d %v", code, body)
	}
	// 非法 PID → 400
	if code, body = post(t, s, "/api/foreign-processes/register", map[string]any{"pid": -1}); code != 400 ||
		body["error"] != "invalid_param" {
		t.Fatalf("非法 pid 应 400：%d %v", code, body)
	}

	// 登记后 GET 应标记 registered
	code, body = getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET 失败：%d %v", code, body)
	}
	it := findItem(t, foreignItems(t, body), 4242)
	if it["registered"] != true || it["registryName"] != "BetterGI.exe" {
		t.Fatalf("登记后 GET 未标记：%v", it)
	}
}

// TestForeignIgnore 验证永久 / 仅本次两种忽略。
func TestForeignIgnore(t *testing.T) {
	fakeScan(t, []adapters.ProcInfo{
		{PID: 101, Name: "BetterGI.exe", Image: `D:\BetterGI\BetterGI.exe`},
		{PID: 102, Name: "AutoHotkey.exe", Image: `C:\AutoHotkey\AutoHotkey.exe`},
	})
	s := newTestServer(t, freeState(), goodProbe())

	// 永久忽略：名字会 trim + 小写后落库
	if code, body := post(t, s, "/api/foreign-processes/ignore",
		map[string]any{"name": " BetterGI.exe ", "permanent": true}); code != 200 || body["ok"] != true {
		t.Fatalf("永久忽略失败：%d %v", code, body)
	}
	// 重复忽略：幂等
	if code, body := post(t, s, "/api/foreign-processes/ignore",
		map[string]any{"name": "bettergi.exe", "permanent": true}); code != 200 {
		t.Fatalf("重复忽略失败：%d %v", code, body)
	}
	_, stBody := getDesktop(t, s, "/api/state")
	settings := stBody["settings"].(map[string]any)
	ignored := settings["ignoredProcesses"].([]any)
	if len(ignored) != 1 || ignored[0] != "bettergi.exe" {
		t.Fatalf("永久忽略名单应只有一条 bettergi.exe：%v", ignored)
	}

	// 仅本次忽略
	if code, body := post(t, s, "/api/foreign-processes/ignore",
		map[string]any{"name": "AutoHotkey.exe", "permanent": false}); code != 200 {
		t.Fatalf("会话忽略失败：%d %v", code, body)
	}
	code, body := getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET 失败：%d %v", code, body)
	}
	items := foreignItems(t, body)
	if findItem(t, items, 101)["ignored"] != true || findItem(t, items, 102)["ignored"] != true {
		t.Fatalf("永久/会话忽略都应标记 ignored：%v", items)
	}

	// 清掉进程内会话状态：永久忽略仍在，仅本次的应恢复提示
	admin.ResetForeignScanState()
	code, body = getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET 失败：%d %v", code, body)
	}
	items = foreignItems(t, body)
	if findItem(t, items, 101)["ignored"] != true {
		t.Fatalf("永久忽略重启后仍应生效：%v", findItem(t, items, 101))
	}
	if findItem(t, items, 102)["ignored"] != false {
		t.Fatalf("仅本次忽略清空后应恢复提示：%v", findItem(t, items, 102))
	}

	// 空名字 → 400
	if code, body = post(t, s, "/api/foreign-processes/ignore", map[string]any{"name": "  "}); code != 400 ||
		body["error"] != "invalid_param" {
		t.Fatalf("空 name 应 400：%d %v", code, body)
	}
}

// TestForeignSettingsRoundtrip 验证三个设置字段的往返、默认值与非法输入。
func TestForeignSettingsRoundtrip(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	code, body := post(t, s, "/api/settings", map[string]any{
		"foreignScanEnabled": false,
		"foreignScanUnknown": true,
		"ignoredProcesses":   []string{" BetterGI.exe ", "bettergi.exe", "", "X.exe"},
	})
	if code != 200 {
		t.Fatalf("保存设置失败：%d %v", code, body)
	}
	settings := body["settings"].(map[string]any)
	if settings["foreignScanEnabled"] != false {
		t.Fatalf("foreignScanEnabled 应为 false：%v", settings["foreignScanEnabled"])
	}
	if settings["foreignScanUnknown"] != true {
		t.Fatalf("foreignScanUnknown 应为 true：%v", settings["foreignScanUnknown"])
	}
	if got := fmt.Sprint(settings["ignoredProcesses"]); got != "[bettergi.exe x.exe]" {
		t.Fatalf("忽略名单应 trim+小写+去重：%s", got)
	}

	// 只改一个字段：其它字段不能被清空
	code, body = post(t, s, "/api/settings", map[string]any{"foreignScanEnabled": true})
	if code != 200 {
		t.Fatalf("保存设置失败：%d %v", code, body)
	}
	settings = body["settings"].(map[string]any)
	if settings["foreignScanEnabled"] != true {
		t.Fatalf("foreignScanEnabled 应为 true：%v", settings["foreignScanEnabled"])
	}
	if settings["foreignScanUnknown"] != true {
		t.Fatalf("没传的 foreignScanUnknown 不应被清掉：%v", settings["foreignScanUnknown"])
	}
	if got := fmt.Sprint(settings["ignoredProcesses"]); got != "[bettergi.exe x.exe]" {
		t.Fatalf("没传的忽略名单不应被清掉：%s", got)
	}

	// 超过 200 条 → 400
	tooMany := make([]string, 0, 201)
	for i := 0; i < 201; i++ {
		tooMany = append(tooMany, fmt.Sprintf("tool-%d.exe", i))
	}
	if code, body = post(t, s, "/api/settings", map[string]any{"ignoredProcesses": tooMany}); code != 400 ||
		body["error"] != "invalid_param" {
		t.Fatalf("超过 200 条应 400：%d %v", code, body)
	}

	// 类型错误 → 400 invalid_json
	if code, body = post(t, s, "/api/settings", map[string]any{"foreignScanEnabled": "yes"}); code != 400 ||
		body["error"] != "invalid_json" {
		t.Fatalf("类型错误应 400：%d %v", code, body)
	}

	// 默认值：新库里没设置过 → 不出现在 settings 里，且检测默认开启
	s2 := newTestServer(t, freeState(), goodProbe())
	_, stBody := getDesktop(t, s2, "/api/state")
	if _, has := stBody["settings"].(map[string]any)["foreignScanEnabled"]; has {
		t.Fatalf("默认状态不应把 foreignScanEnabled 写进库：%v", stBody["settings"])
	}
	if !admin.ForeignScanOn(core.Settings{}) {
		t.Fatalf("ForeignScanOn(零值设置) 应为 true（默认开启）")
	}
	if admin.ForeignScanOn(core.Settings{ForeignScanEnabled: ptrBool(false)}) {
		t.Fatalf("显式 false 应关闭检测")
	}
}

// TestMatchRegistryAndProtected 验证抽出来的两个纯函数。
func TestMatchRegistryAndProtected(t *testing.T) {
	entries := []core.RegistryEntry{
		{Name: "BetterGI", Title: "BetterGI.exe"},
		{Name: "三月七", Title: "March7thAssistant.exe"},
	}
	// Name 包含进程名（去掉 .exe）
	if name, ok := admin.MatchRegistry(entries, "BetterGI.exe"); !ok || name != "BetterGI.exe" {
		t.Fatalf("BetterGI.exe 应命中登记表：%v %v", name, ok)
	}
	// Title 大小写不敏感
	if _, ok := admin.MatchRegistry(entries, "march7thassistant.exe"); !ok {
		t.Fatalf("march7thassistant.exe 应命中登记表")
	}
	if _, ok := admin.MatchRegistry(entries, "notepad.exe"); ok {
		t.Fatalf("notepad.exe 不应命中登记表")
	}

	protected := []core.Protected{
		{ID: "p1", Name: "RustDesk", Match: "rustdesk", Enabled: true},
		{ID: "p2", Name: "MuMu", Match: "mumu", Enabled: false},
	}
	if !admin.IsProtected(protected, "RustDesk.exe", "") {
		t.Fatalf("RustDesk.exe 应命中保护名单")
	}
	if admin.IsProtected(protected, "MuMuPlayer.exe", "") {
		t.Fatalf("停用的保护项不应命中")
	}
	if admin.IsProtected(protected, "notepad.exe", "") {
		t.Fatalf("notepad.exe 不应命中保护名单")
	}
	// 镜像路径也参与命中（进程名被改过时仍能识别）；路径不含 match 时不应误报
	if admin.IsProtected(protected, "renamed.exe", `C:\Program Files\Tailscale\tailscale-ipn.exe`) {
		t.Fatalf("路径不含 match 时不应命中")
	}
}

// F1-S1：新角色/置信度/证据来源/notifyEligible；旧 category/顺序/入选范围保持不变。
func TestForeignF1S1RolesEligibilityAndLegacy(t *testing.T) {
	fakeScan(t, []adapters.ProcInfo{
		{PID: 1001, Name: "BetterGI.exe", Image: `D:\software\BetterGI\BetterGI.exe`},
		{PID: 1002, Name: "ok-ww.exe", Image: `D:\ok-ww\ok-ww.exe`},
		{PID: 1003, Name: "GenshinImpact.exe", Image: `D:\Genshin\GenshinImpact.exe`},
		{PID: 1004, Name: "WuWa+.exe", Image: `E:\GameMods\WWMI-Mods\工具\_WuWaPlus\解包\full\WuWa+.exe`},
		{PID: 1005, Name: "pythonw.exe", Image: `E:\Tools\ok-ww\data\apps\ok-ww\python\pythonw.exe`},
		{PID: 1006, Name: "stopwatch.exe", Image: `E:\Tools\bgi-scan\bin\stopwatch.exe`},
		{PID: 1007, Name: "AutoHotkey.exe", Image: `C:\AutoHotkey\AutoHotkey.exe`},
		{PID: 1008, Name: "March7th Launcher.exe", Image: `D:\M7A\March7th Launcher.exe`},
		{PID: 1009, Name: "BetterGI.exe", Image: `E:\GameMods\WWMI-Mods\工具\_WuWaPlus\BetterGI.exe`},
		{PID: 1010, Name: "bigtool.exe", Image: `C:\tools\bigtool.exe`, WorkingSetMB: 600},
	})
	st := freeState()
	st.Settings.ForeignScanUnknown = true
	st.Registry = []core.RegistryEntry{{Name: "BetterGI", Title: "BetterGI.exe", Resources: []string{"cpu"}, Enabled: true}}
	st.Protected = []core.Protected{{ID: "p1", Name: "ok-ww", Match: "ok-ww", Kind: "process", Enabled: true}}
	st.Settings.IgnoredProcesses = []string{"autohotkey.exe"}
	s := newTestServer(t, st, goodProbe())
	code, body := getDesktop(t, s, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET: %d %v", code, body)
	}
	items := foreignItems(t, body)
	if len(items) != 10 {
		t.Fatalf("expected 10 items (all selected by old inclusion + unknown): %v", items)
	}
	check := func(pid int, legacy, role, conf, match string, eligible bool) {
		t.Helper()
		it := findItem(t, items, pid)
		if it["category"] != legacy || it["role"] != role || it["confidence"] != conf || it["match"] != match {
			t.Fatalf("pid %d classification: %v", pid, it)
		}
		v, ok := it["notifyEligible"]
		if !ok {
			t.Fatalf("pid %d missing notifyEligible (false must be explicit): %v", pid, it)
		}
		if v != eligible {
			t.Fatalf("pid %d notifyEligible=%v want=%v: %v", pid, v, eligible, it)
		}
	}
	check(1001, "bettergi", "automation", "high", "name", false)
	check(1002, "game", "automation", "high", "name", false)
	check(1003, "game", "game", "high", "name", false)
	check(1004, "game", "helper_installer", "low", "name", false)
	check(1005, "game", "unknown", "low", "path", false)
	check(1006, "bettergi", "unknown", "low", "path", false)
	check(1007, "script", "automation", "low", "name", false)
	check(1008, "m7a", "automation", "low", "name", false)
	check(1009, "bettergi", "automation", "low", "name", false)
	check(1010, "", "unknown", "low", "none", false)
	st2 := freeState()
	st2.Settings.ForeignScanUnknown = true
	s2 := newTestServer(t, st2, goodProbe())
	code, body = getDesktop(t, s2, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET2: %d %v", code, body)
	}
	items2 := foreignItems(t, body)
	settle := findItem(t, items2, 1001)
	if settle["notifyEligible"] != true || settle["role"] != "automation" || settle["confidence"] != "high" || settle["match"] != "name" {
		t.Fatalf("unregistered BetterGI should be notifyEligible: %v", settle)
	}
	okww := findItem(t, items2, 1002)
	if okww["notifyEligible"] != true || okww["category"] != "game" {
		t.Fatalf("unregistered ok-ww should be eligible with legacy game: %v", okww)
	}
	if _, ok := settle["category"]; !ok {
		t.Fatalf("legacy category field missing")
	}
	if code, rb := post(t, s2, "/api/foreign-processes/ignore", map[string]any{"name": "BetterGI.exe", "permanent": true}); code != 200 {
		t.Fatalf("ignore BetterGI: %d %v", code, rb)
	}
	code, body = getDesktop(t, s2, "/api/foreign-processes")
	if code != 200 {
		t.Fatalf("GET3: %d %v", code, body)
	}
	settle2 := findItem(t, foreignItems(t, body), 1001)
	if settle2["ignored"] != true || settle2["notifyEligible"] != false {
		t.Fatalf("ignored BetterGI must lose eligibility: %v", settle2)
	}
}
