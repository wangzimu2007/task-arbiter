package admin

import (
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 外部（未登记）自动化进程检测。
//
// 定位：**启发式提示，绝不自动处理**。本文件只负责「看一眼、报给用户」，
// 全部写动作都是用户主动点出来的（登记 / 忽略），没有任何结束进程的代码路径。
//
// 三个端点（v1 没有，只增不改）：
//   - GET  /api/foreign-processes          列出疑似外部自动化（3 秒缓存）
//   - POST /api/foreign-processes/register 把某个 PID 登记进任务登记表
//   - POST /api/foreign-processes/ignore   忽略某个进程名（永久 / 仅本次）

// foreignItem 是 GET /api/foreign-processes 响应里的一行。
type foreignItem struct {
	PID            int        `json:"pid"`
	Name           string     `json:"name"`
	Image          string     `json:"image"`
	StartedAt      *core.Time `json:"startedAt,omitempty"`
	RunningMin     int        `json:"runningMin"`
	WorkingSetMB   float64    `json:"workingSetMB"`
	Category       string     `json:"category"`
	Role           string     `json:"role"`
	Confidence     string     `json:"confidence"`
	Match          string     `json:"match"`
	NotifyEligible bool       `json:"notifyEligible"`
	Foreground     bool       `json:"foreground"`
	Registered     bool       `json:"registered"`
	RegistryName   string     `json:"registryName"`
	Ignored        bool       `json:"ignored"`
	Protected      bool       `json:"protected"`
}

const (
	// foreignScanCacheTTL 是扫描结果缓存时长：桌面端页面可见时 10 秒刷一次，
	// 但多个窗口/多次手动刷新不该每次都全量枚举进程。
	foreignScanCacheTTL = 3 * time.Second
	// foreignUnknownMinMB 是「高占用未知进程」的入围内存阈值（MB）。
	foreignUnknownMinMB = 512
	// maxIgnoredProcesses 是永久忽略名单上限（与 POST /api/settings 的校验一致）。
	maxIgnoredProcesses = 200
)

// ScanProcesses 是进程扫描入口（可替换：单测注入假进程表）。
// 生产路径就是 adapters.ScanProcesses；导出成变量只是为了让测试不必真扫本机进程。
var ScanProcesses = adapters.ScanProcesses

var (
	foreignCacheMu    sync.Mutex
	foreignCacheAt    time.Time
	foreignCacheProcs []adapters.ProcInfo

	foreignSessionMu      sync.Mutex
	foreignSessionIgnored = map[string]bool{}
)

// ResetForeignScanState 清空扫描缓存与「仅本次忽略」表。
//
// 只给测试用：这两块都是进程内状态，测试之间不能串（否则前一个用例扫到的假进程
// 会被后一个用例的 3 秒缓存命中）。生产代码没有任何地方调用它。
func ResetForeignScanState() {
	foreignCacheMu.Lock()
	foreignCacheProcs, foreignCacheAt = nil, time.Time{}
	foreignCacheMu.Unlock()
	foreignSessionMu.Lock()
	foreignSessionIgnored = map[string]bool{}
	foreignSessionMu.Unlock()
}

// ForeignScanOn 返回外部占用检测是否启用：字段三态，nil = 默认开启。
func ForeignScanOn(s core.Settings) bool {
	if s.ForeignScanEnabled == nil {
		return true
	}
	return *s.ForeignScanEnabled
}

// ignoreKey 是进程名/忽略名单的比较键：trim + 小写。
func ignoreKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// trimExeSuffix 去掉文件名末尾的 .exe（只看最后一个点，够用且不会误伤 "a.b.exe"）。
func trimExeSuffix(name string) string {
	if i := strings.LastIndex(name, "."); i > 0 {
		return name[:i]
	}
	return name
}

// NormalizeIgnoredProcesses 规范化永久忽略名单：trim → 小写 → 去空 → 去重，保持原顺序。
func NormalizeIgnoredProcesses(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		k := ignoreKey(raw)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsIgnored 判断进程名是否在永久忽略名单里（大小写不敏感，兼容带/不带 .exe 的写法）。
func IsIgnored(list []string, procName string) bool {
	n := ignoreKey(procName)
	if n == "" {
		return false
	}
	base := trimExeSuffix(n)
	for _, raw := range list {
		k := ignoreKey(raw)
		if k == "" {
			continue
		}
		if k == n || k == base || strings.Contains(n, k) {
			return true
		}
	}
	return false
}

// MatchRegistry 在登记表里找这个进程是否已登记；命中返回登记项标题。
//
// 规则（大小写不敏感）：登记项的 Name/Title 包含进程名或去掉 .exe 的进程名。
// 例：登记项 {Name:"BetterGI", Title:"BetterGI.exe"} 命中进程 "BetterGI.exe"。
func MatchRegistry(entries []core.RegistryEntry, procName string) (string, bool) {
	n := ignoreKey(procName)
	if n == "" {
		return "", false
	}
	cands := []string{n, trimExeSuffix(n)}
	for _, e := range entries {
		name, title := ignoreKey(e.Name), ignoreKey(e.Title)
		for _, c := range cands {
			if c == "" {
				continue
			}
			if strings.Contains(name, c) || strings.Contains(title, c) {
				if strings.TrimSpace(e.Title) != "" {
					return e.Title, true
				}
				return e.Name, true
			}
		}
	}
	return "", false
}

// IsProtected 判断进程是否命中保护名单（只算 enabled 的条目）。
//
// 方向：进程名或镜像路径包含条目的 Match（内置三条 rustdesk/todesk/tailscale 都成立）。
func IsProtected(entries []core.Protected, procName, image string) bool {
	name, img := ignoreKey(procName), ignoreKey(image)
	for _, p := range entries {
		if !p.Enabled {
			continue
		}
		m := ignoreKey(p.Match)
		if m == "" {
			continue
		}
		if strings.Contains(name, m) {
			return true
		}
		if img != "" && strings.Contains(img, m) {
			return true
		}
	}
	return false
}

// skipForeignProc 排除系统关键进程与本服务/桌面端自身。
//
// 为什么要排除：这些进程不可能需要「登记/忽略」，列出来只会干扰判断；
// 其中 arbiter 系列是本程序自己（服务端/桌面端），更不该把自己报成外部占用。
func skipForeignProc(p adapters.ProcInfo) bool {
	if p.PID <= 4 { // 0=System Idle、4=System
		return true
	}
	if p.PID == os.Getpid() {
		return true
	}
	n := ignoreKey(p.Name)
	if n == "" {
		return true
	}
	for _, sys := range foreignSystemNames {
		if n == sys {
			return true
		}
	}
	// 本程序家族：服务 arbiter.exe / 桌面端 arbiter(.exe) / 任何以 arbiter 命名的自身进程。
	return strings.Contains(n, "arbiter")
}

// foreignSystemNames 是永远不会被当作「外部自动化」的系统关键进程（小写、含扩展名）。
var foreignSystemNames = []string{
	"system", "system idle process", "registry", "smss.exe", "csrss.exe",
	"wininit.exe", "services.exe", "lsass.exe", "winlogon.exe", "svchost.exe",
	"fontdrvhost.exe", "dwm.exe", "spoolsv.exe", "searchindexer.exe",
	"msmpeng.exe", "memory compression", "secure system",
}

// cachedScan 在 3 秒内复用上一次的扫描结果；now 用服务时间（可测试注入）。
func cachedScan(now time.Time) ([]adapters.ProcInfo, time.Time, error) {
	foreignCacheMu.Lock()
	defer foreignCacheMu.Unlock()
	if foreignCacheAt.IsZero() || now.Sub(foreignCacheAt) >= foreignScanCacheTTL {
		procs, err := ScanProcesses()
		if err != nil {
			return nil, now, err
		}
		foreignCacheProcs, foreignCacheAt = procs, now
	}
	return foreignCacheProcs, foreignCacheAt, nil
}

// ---------- GET /api/foreign-processes ----------

func (s *Server) handleForeignProcesses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	// 先取状态快照：登记/忽略/保护/开关判定都基于它。
	s.Lock()
	st, err := s.Store.Load()
	s.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}

	now := s.CurTime()
	if !ForeignScanOn(st.Settings) {
		// 用户显式关掉检测：连进程枚举都不做，别偷偷占 CPU。
		writeJSON(w, http.StatusOK, map[string]any{
			"scannedAt":   core.TimeOf(now),
			"scanEnabled": false,
			"items":       []foreignItem{},
		})
		return
	}

	procs, scannedAt, err := cachedScan(now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("scan_failed", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scannedAt":   core.TimeOf(scannedAt),
		"scanEnabled": true,
		"items":       buildForeignItems(procs, st, now, st.Settings.ForeignScanUnknown),
	})
}

// buildForeignItems 把进程快照过一遍「识别 + 过滤 + 标记」，组装成响应行。
//
// 入选条件：命中签名类别；或（开启「同时显示高占用未知进程」时）内存 ≥ 512MB 或处于前台。
// 结果保持扫描顺序，不额外排序 —— 让用户看到的顺序与「谁先启动」无关，稳定可预期。
func buildForeignItems(procs []adapters.ProcInfo, st *core.State, now time.Time, unknown bool) []foreignItem {
	items := make([]foreignItem, 0, 16)
	for _, p := range procs {
		if skipForeignProc(p) {
			continue
		}
		cls := adapters.ClassifyProcess(p.Name, p.Image)
		category := cls.LegacyCategory
		if category == "" {
			if !unknown {
				continue
			}
			if p.WorkingSetMB < foreignUnknownMinMB && !p.Foreground {
				continue
			}
		}

		it := foreignItem{
			PID:          p.PID,
			Name:         p.Name,
			Image:        p.Image,
			WorkingSetMB: p.WorkingSetMB,
			Category:     category,
			Role:         cls.Role,
			Confidence:   cls.Confidence,
			Match:        cls.Match,
			Foreground:   p.Foreground,
		}
		if !p.StartedAt.IsZero() {
			started := core.TimeOf(p.StartedAt)
			it.StartedAt = &started
			if mins := int(now.Sub(p.StartedAt).Minutes()); mins > 0 {
				it.RunningMin = mins
			}
		}
		if name, ok := MatchRegistry(st.Registry, p.Name); ok {
			it.Registered, it.RegistryName = true, name
		}
		it.Protected = IsProtected(st.Protected, p.Name, p.Image)
		it.Ignored = IsIgnored(st.Settings.IgnoredProcesses, p.Name) || sessionIgnored(p.Name)
		// F1-S1：通知资格按当前状态逐次计算；桌面仍决定本次是否真的通知。
		it.NotifyEligible = it.Role == adapters.RoleAutomation && it.Confidence == adapters.ConfidenceHigh &&
			it.Match == adapters.MatchName && !it.Registered && !it.Protected && !it.Ignored
		items = append(items, it)
	}
	return items
}

// sessionIgnored 判断是否被「仅本次忽略」（进程内 map，重启即失效）。
func sessionIgnored(procName string) bool {
	n := ignoreKey(procName)
	if n == "" {
		return false
	}
	base := trimExeSuffix(n)
	foreignSessionMu.Lock()
	defer foreignSessionMu.Unlock()
	for k := range foreignSessionIgnored {
		if k == n || k == base || strings.Contains(n, k) {
			return true
		}
	}
	return false
}

// addSessionIgnored 记录「仅本次忽略」。
func addSessionIgnored(procName string) {
	k := ignoreKey(procName)
	if k == "" {
		return
	}
	foreignSessionMu.Lock()
	foreignSessionIgnored[k] = true
	foreignSessionMu.Unlock()
}

// ---------- POST /api/foreign-processes/register ----------

// handleForeignRegister 把一个正在跑的进程登记进任务登记表（Kind=external）。
//
// 语义：登记 ≠ 开始调度，只是让 arbiter 知道「这个自动化存在」；预批准保持 false，
// 这样以后若把它纳入调度，仍会走正常准入。重复登记同一个进程是幂等的（同名覆盖）。
func (s *Server) handleForeignRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PID int `json:"pid"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if req.PID <= 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "pid 必须是正整数"))
		return
	}
	// 登记要判断进程是否真的在跑：绕过 3 秒缓存，用实时快照，避免「刚退出还能登记」。
	procs, err := ScanProcesses()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("scan_failed", err.Error()))
		return
	}
	var hit *adapters.ProcInfo
	for i := range procs {
		if procs[i].PID == req.PID {
			hit = &procs[i]
			break
		}
	}
	if hit == nil {
		writeJSON(w, http.StatusNotFound, errBody("not_found", "进程不存在或已退出"))
		return
	}

	base := trimExeSuffix(strings.TrimSpace(hit.Name))
	if base == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "进程名为空，无法登记"))
		return
	}
	entry := core.RegistryEntry{
		Name:        base,
		Title:       hit.Name,
		Resources:   []string{"cpu"},
		DurationMin: 0,
		Priority:    "P2",
		Preapproved: false,
		Kind:        "external",
		Enabled:     true,
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.Registry {
			if st.Registry[i].Name == entry.Name {
				st.Registry[i] = entry // 同名重复登记：覆盖，不追加重复行
				return http.StatusOK, map[string]any{"ok": true, "entry": entry}
			}
		}
		st.Registry = append(st.Registry, entry)
		return http.StatusOK, map[string]any{"ok": true, "entry": entry}
	})
}

// ---------- POST /api/foreign-processes/ignore ----------

// handleForeignIgnore 忽略某个进程名。
//
//	permanent=true  → 写进设置 Settings.IgnoredProcesses（重启后仍然生效）
//	permanent=false → 只写进程内会话表（重启桌面端/服务后重新提示）
//
// 只是「不再提示」，不会对进程做任何动作。
func (s *Server) handleForeignIgnore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string `json:"name"`
		Permanent bool   `json:"permanent"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "name 必填"))
		return
	}
	if !req.Permanent {
		addSessionIgnored(name)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	key := ignoreKey(name)
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		if IsIgnored(st.Settings.IgnoredProcesses, key) {
			return http.StatusOK, map[string]any{"ok": true}
		}
		if len(st.Settings.IgnoredProcesses) >= maxIgnoredProcesses {
			return http.StatusBadRequest, errBody("invalid_param", "永久忽略名单最多 200 条，请先在设置里清理")
		}
		st.Settings.IgnoredProcesses = append(st.Settings.IgnoredProcesses, key)
		return http.StatusOK, map[string]any{"ok": true}
	})
}
