//go:build windows

// 桌面外壳：托盘 + 主窗口，业务逻辑全在 internal/api。
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/logrotate"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

// 托盘图标与应用图标统一（2026-12-01 用户反馈：青绿圆点/红点看不出是哪个应用）。
// 旧 tray-free.ico / tray-busy.ico 保留在 build/ 里不删（可能有人在用），只是不再 embed。
//
//go:embed build/tray-app.ico
var iconIdle []byte

//go:embed build/tray-app-busy.ico
var iconBusy []byte

// arbiterAPI 是桌面外壳用到的最小 API 面。
// 只列 App 真正调用的方法，不把具体的 *api.Server 写进 App 的字段类型，
// 这样桌面层可以在测试里换成替身，不需要为了验证 UI 逻辑起真库/真服务。
type arbiterAPI interface {
	StateSnapshot() (map[string]any, error)
	ApproveTask(id string) (map[string]any, int)
	DeleteTask(id string) (map[string]any, int)
	ReleaseTask(id string) (map[string]any, int)
	HandleJSON(method, path string, body []byte) (map[string]any, int)
	// TimetableTemplate 取课表导入模板：模板是 CSV/XLSX 二进制，
	// HandleJSON 只解 JSON 装不下，所以单独登记一个方法（返回 JSON 字符串 + 状态码）。
	TimetableTemplate(format string) (string, int)
}

// 编译期确认真正的实现满足这个最小面：api 一旦改签名，这里先炸，不用等运行时。
var _ arbiterAPI = (*api.Server)(nil)

// App 暴露给前端的方法（wails bind）。
//
// db 在服务模式下为 nil（不打开本地库）；现有绑定方法都不碰它，
// 所以服务/本地两种数据源共用同一份 UI 逻辑。
type App struct {
	srv arbiterAPI
	db  *store.DB
	src string // 数据源标记：服务模式为「本机服务」，本地库为空；只用于托盘 tooltip

	// 运行信息（GetRuntimeInfo 用）。服务模式：baseURL/addrSource 有值、dbPath 空；
	// 本地库模式：dbPath 有值、baseURL/addrSource 空。
	baseURL    string // 服务模式的服务基址，如 http://127.0.0.1:8787
	addrSource string // 服务地址来源：env / config / addr.txt / published / probe（本地模式为空）
	dbPath     string // 本地库路径（服务模式为空）

	// readOnly 是 T75-B 的本地只读回退标记：true = 服务未连接、本地库以只读方式打开
	// （写操作被 readOnlyAPI 明确拒绝），前端据此展示「本地只读模式」横幅。
	// 服务模式与显式 -allow-local-write 的本地可写模式都是 false。
	readOnly bool
}

// GetRuntimeInfo 返回运行信息给前端向导展示（JSON 字符串，字段全部小驼峰）：
//
//	version / dataSource(service|local) / baseUrl / addrSource / pureLocal / dbPath / serviceReachable / readOnly
//
// pureLocal=true 表示本地库模式（没有连任何服务）；serviceReachable 只在服务模式为 true；
// readOnly=true 表示 T75-B 的本地只读回退（服务未连接，写操作会被拒绝）。
func (a *App) GetRuntimeInfo() (string, error) {
	info := runtimeInfo{
		Version:          buildinfo.Snapshot().Version,
		DataSource:       "service",
		BaseURL:          strings.TrimRight(a.baseURL, "/"),
		AddrSource:       a.addrSource,
		PureLocal:        false,
		DBPath:           "",
		ServiceReachable: true,
		ReadOnly:         a.readOnly,
	}
	// db 非 nil 即本地库模式（与 main 的构造方式一致：服务模式不打开本地库）
	if a.db != nil {
		info.DataSource = "local"
		info.BaseURL = ""
		info.AddrSource = ""
		info.PureLocal = true
		info.DBPath = a.dbPath
		info.ServiceReachable = false
	}
	b, err := json.Marshal(info)
	return string(b), err
}

// GetLANInfo 取局域网接入信息（GET /api/lan-info，仅本机可读）：
// 接入开关/端口、按当前设置拼出的局域网 URL、令牌是否已生成（configured）。
//
// T36 起响应**不再含令牌明文**（默认不回读）；前端「显示/复制令牌」改调
// RevealLANToken（POST /api/lan-token/reveal），桌面端设置页已接入（默认掩码，
// 点「显示令牌」才回读明文）。
// 走 HandleJSON 而不是直接调 apibase：服务模式（8787）与本地库模式自动适配，
// 前端拿到的字段完全一样。响应原样转成 JSON 字符串，字段含义见服务端注释。
func (a *App) GetLANInfo() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/lan-info", nil)
	return a.result(out, code)
}

// RevealLANToken 显式回读局域网令牌（POST /api/lan-token/reveal，仅本机）：
// 请求体 {"confirm":true} 是刻意的二次确认（把「回读密码」从默认行为变成用户动作）。
//
// 仅本机可调（服务端按 RemoteAddr 判定）；服务端不写日志、不进错误信息。
// 返回 {"ok":true,"token":"<64 hex>"}；失败时形状与其它绑定一致（error 字段）。
func (a *App) RevealLANToken() (string, error) {
	// map[string]bool 的 Marshal 不会失败，错误可以忽略；保持与其它绑定同样的返回形状。
	body, _ := json.Marshal(map[string]bool{"confirm": true})
	out, code := a.srv.HandleJSON("POST", "/api/lan-token/reveal", body)
	return a.result(out, code)
}

// GetScheduleSuggestions 取自动排期建议（GET /api/schedule/suggestions，T25）。
//
// days / hourFrom / hourTo 都是可选的字符串参数（空 = 服务端默认值）：
//   - days：覆盖天数 1..60，缺省 7；
//   - hourFrom / hourTo：每天工作时段 "HH:MM"，缺省 08:00–23:00。
//
// 端点只读：返回的是建议（时间窗 / 预计耗时 / 置信度 / 样本数），不会创建任务或
// 改动课表；参数非法时服务端 400 JSON 原样透传（由前端显示）。
func (a *App) GetScheduleSuggestions(days, hourFrom, hourTo string) (string, error) {
	q := url.Values{}
	for key, val := range map[string]string{"days": days, "hourFrom": hourFrom, "hourTo": hourTo} {
		if v := strings.TrimSpace(val); v != "" {
			q.Set(key, v)
		}
	}
	path := "/api/schedule/suggestions"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	out, code := a.srv.HandleJSON("GET", path, nil)
	return a.result(out, code)
}

// GetScheduleForecast 取两层未来排期预测（GET /api/schedule/forecast，T88）。
//
// days 是可选字符串参数（空 = 服务端默认 7；合法 1..30，非法值由服务端 400 原样透传）。
// 端点只读：返回 fixed[]（精确层）+ projected[]（推算层）+ windows/conflicts/summary，
// 不会创建任务、不改课表/保留段/租约，也不构成排期承诺（见 docs/SCHEDULE-FORECAST.md）。
//
// 为什么要有这条薄绑定：Wails 桌面壳的页面从 wails:// 资源源加载，直接 fetch
// http://127.0.0.1:<port>/api/... 是跨源请求（服务端不设 CORS），会被 WebView 拦掉；
// 桌面端必须经绑定走服务端进程内（本地库模式）或同一个 HTTP 客户端（服务模式）。
// 浏览器/自托管场景没有这条绑定时，前端会自动退回普通 HTTP GET。
func (a *App) GetScheduleForecast(days string) (string, error) {
	q := url.Values{}
	if v := strings.TrimSpace(days); v != "" {
		q.Set("days", v)
	}
	path := "/api/schedule/forecast"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	out, code := a.srv.HandleJSON("GET", path, nil)
	return a.result(out, code)
}

// ---------- 设置抽屉：令牌轮换 + 目录展示（只增，不动既有方法与结构）----------

// RotateLANToken 轮换局域网访问令牌（POST /api/lan-token/rotate，仅本机可调）。
//
// 返回 {"ok":true,"token":"..."}；旧令牌立即失效。桌面壳自己持有的令牌副本是启动时
// 从 %PROGRAMDATA% 读的，所以要等**桌面端重启**才会换成新值——前端据此提示用户。
func (a *App) RotateLANToken() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/lan-token/rotate", nil)
	return a.result(out, code)
}

// ---------- D1：手机配对（设置抽屉 → 访问与安全）----------

// IssueMobilePairing 签发一次性手机配对码（POST /api/mobile/pairing）。
//
// 语义全在服务端（internal/api/mobile_auth.go），桌面壳只做薄转发：
//   - 只接受完整桌面身份链（回环 + X-Arbiter-Client: desktop + capability + 进程 pin）；
//   - 码 256-bit crypto/rand、TTL ≤5 分钟、一次性、服务端只存 SHA-256；
//   - 响应 {"ok":true,"code":"<64 hex>","expiresAt":...,"ttlSeconds":300,
//     "scopes":["read","approve"]}，code 明文只在这一个响应里出现一次。
//
// 为什么必须是桌面壳的绑定而不是前端自己拼 HTTP：手机配对把「用户手势授权」复制到
// 另一台设备，服务端用完整桌面身份链而不是只验 capability 来挡本机脚本/AI 代理
// （见 handlePairing 注释）；桌面壳的 HandleJSON 才带得出这套身份。
//
// 桌面层不自己生成码、不缓存、不写日志：前端拿到后只在卡片里展示，用户抄到手机。
// 走 HandleJSON 与设置/强杀同一档：进程内模式自动带本进程 capability，服务模式由
// remoteAPI 从 desktop-cap.txt 读后加请求头。
func (a *App) IssueMobilePairing() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/mobile/pairing", nil)
	return a.result(out, code)
}

// IssueMobileQRCode 签发 60 秒一次性 QR 码；手机 claim 后仍需桌面 ConfirmMobilePair。
func (a *App) IssueMobileQRCode() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/mobile/qr/code", nil)
	return a.result(out, code)
}

// ListMobilePairRequests 返回等待桌面确认的手机配对请求（只含 requestId/时间/UA）。
func (a *App) ListMobilePairRequests() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/mobile/qr/pending", nil)
	return a.result(out, code)
}

// ConfirmMobilePair 由用户在桌面点确认/拒绝；这是 QR 配对的授权点。
func (a *App) ConfirmMobilePair(requestID string, approve bool) (string, error) {
	body, _ := json.Marshal(map[string]any{"requestId": requestID, "approve": approve})
	out, code := a.srv.HandleJSON("POST", "/api/mobile/qr/confirm", body)
	return a.result(out, code)
}

// ListMobileSessions 返回当前手机移动会话（桌面专属，不含 token）。
func (a *App) ListMobileSessions() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/mobile/sessions", nil)
	return a.result(out, code)
}

// RevokeMobileSession 撤销某一条手机会话（桌面专属）。
func (a *App) RevokeMobileSession(sessionID string) (string, error) {
	body, _ := json.Marshal(map[string]any{"sessionId": sessionID})
	out, code := a.srv.HandleJSON("POST", "/api/mobile/revoke", body)
	return a.result(out, code)
}

// desktopLogDir 返回日志目录（CWD 的 logs\ 可写就用它，否则 %LOCALAPPDATA%\arbiter\logs）。
// 选择顺序与 logTray 的文件落点一致，这里只给设置抽屉只读展示。
func desktopLogDir() string {
	dir := "logs"
	if !dirWritable(dir) {
		dir = filepath.Join(userDataDir(), "..", "logs")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// GetPaths 给设置抽屉「关于与更新 → 目录」只读展示数据目录/日志目录。
//
// 服务模式（连 8787）的库在服务进程那边，数据目录是 %PROGRAMDATA%\arbiter；
// 本地库模式直接用当前打开的库文件所在目录。只读展示，避免用户误删。
func (a *App) GetPaths() (string, error) {
	dataDir := ""
	dbFile := a.dbPath
	if a.db != nil {
		dataDir = filepath.Dir(a.dbPath)
	} else {
		dbFile = ""
		if pd := strings.TrimSpace(os.Getenv("PROGRAMDATA")); pd != "" {
			dataDir = filepath.Join(pd, "arbiter")
		}
	}
	logDir := desktopLogDir()
	return jsonString(map[string]any{
		"dataDir": dataDir,
		"logDir":  logDir,
		"logFile": filepath.Join(logDir, "desktop.log"),
		"dbPath":  dbFile,
	}), nil
}

// runtimeInfo 是 GetRuntimeInfo 的响应体，用结构体而不是 map，字段名/类型固定。
type runtimeInfo struct {
	Version          string `json:"version"`
	DataSource       string `json:"dataSource"`       // "service" | "local"
	BaseURL          string `json:"baseUrl"`          // local 模式为空串
	AddrSource       string `json:"addrSource"`       // "env"|"config"|"addr.txt"|"published"|"probe"|""（local 模式为空）
	PureLocal        bool   `json:"pureLocal"`        // true = 本地库模式（没连任何服务）
	DBPath           string `json:"dbPath"`           // service 模式为空；local 模式是本地库路径
	ServiceReachable bool   `json:"serviceReachable"` // 是否连上了本机服务
	ReadOnly         bool   `json:"readOnly"`         // true = 本地只读回退（T75-B，写操作被拒绝）
}

// SaveServiceURL 手动指定本机服务地址（写 %LOCALAPPDATA%\arbiter\desktop.json）。
//
// 只影响**下次启动**：本次运行已经按旧地址建好了数据源，热切换要重建 App，
// 所以成功后前端提示「重启桌面端后生效」。url 为空时请用 ClearServiceURL。
func (a *App) SaveServiceURL(url string) (string, error) {
	base, err := validateServiceURL(url)
	if err != nil {
		return "", err
	}
	if err := SaveDesktopServiceURL(base); err != nil {
		return "", fmt.Errorf("写入 %s 失败：%w", desktopConfigPath(), err)
	}
	return jsonString(map[string]any{"ok": true, "serviceUrl": base}), nil
}

// ClearServiceURL 清除手动指定的服务地址，回到自动发现（env → addr.txt → 公布 → 探测）。
func (a *App) ClearServiceURL() (string, error) {
	if err := SaveDesktopServiceURL(""); err != nil {
		return "", fmt.Errorf("删除 %s 失败：%w", desktopConfigPath(), err)
	}
	return jsonString(map[string]any{"ok": true}), nil
}

// jsonString 把 map 编成 JSON 字符串（绑定方法统一返回 string）。
func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// GetState 返回与 GET /api/state 完全相同的 JSON（前端直接复用）。
func (a *App) GetState() (string, error) {
	m, err := a.srv.StateSnapshot()
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// ---- 本地模型管理（桌面 tab）----

func (a *App) LocalModelsList() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/local-models", nil)
	return a.result(out, code)
}

func (a *App) LocalModelPreflight(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/preflight", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelAdopt(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/adopt", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelRelease(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/release", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelStart(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/start", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelStop(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/stop", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelGPUProcesses() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/local-models/gpu-processes", nil)
	return a.result(out, code)
}

func (a *App) LocalModelUpsert(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/models", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelDelete(body string) (string, error) {
	out, code := a.srv.HandleJSON("DELETE", "/api/local-models/models", []byte(body))
	return a.result(out, code)
}

func (a *App) LocalModelsReload() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/local-models/reload", nil)
	return a.result(out, code)
}

// Version 给前端显示。
func (a *App) Version() string { return buildinfo.Snapshot().Version }

func (a *App) result(body map[string]any, code int) (string, error) {
	b, _ := json.Marshal(body)
	if code >= 500 {
		return string(b), errors.New("服务端错误")
	}
	return string(b), nil
}

// ApproveTask 批准待批准任务。
func (a *App) ApproveTask(id string) (string, error) {
	body, code := a.srv.ApproveTask(id)
	return a.result(body, code)
}

// AuthorizeForegroundTakeover 由桌面上的一次用户手势授权：把带 foreground 的
// pending 任务转为 manual/approved；之后非桌面调用方可用 takeover + targetPid 正常 acquire。
func (a *App) AuthorizeForegroundTakeover(id string) (string, error) {
	path := "/api/tasks/" + url.PathEscape(strings.TrimSpace(id)) + "/foreground-grant"
	out, code := a.srv.HandleJSON("POST", path, nil)
	return a.result(out, code)
}

// ListApprovalGrants 返回当前内存中的临时授权 grant（桌面 capability）。
func (a *App) ListApprovalGrants() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/approval/grants", nil)
	return a.result(out, code)
}

// IssueApprovalGrant 由桌面用户手势签发临时授权；payload 与 POST /api/approval/grants 一致。
// IssueUserApproveToken 由桌面用户手势签发一次性补跑授权 token（5 分钟、单次）。
func (a *App) IssueUserApproveToken(reason string) (string, error) {
	body, err := json.Marshal(map[string]any{"reason": reason})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/approve/token", body)
	return a.result(out, code)
}

func (a *App) IssueApprovalGrant(payload string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/approval/grants", []byte(payload))
	return a.result(out, code)
}

// RevokeApprovalGrant 撤销一个 grant（立即失效）。
func (a *App) RevokeApprovalGrant(id string) (string, error) {
	path := "/api/approval/grants/" + url.PathEscape(strings.TrimSpace(id)) + "/revoke"
	out, code := a.srv.HandleJSON("POST", path, nil)
	return a.result(out, code)
}

// ApproveTaskWithTTL 是带有效期的人工批准（5..240 分钟）。
// 不修改 arbiterAPI 最小面：本地/远端实现可选支持，不支持时退回默认批准。
func (a *App) ApproveTaskWithTTL(id string, ttlMin int) (string, error) {
	type ttlApprover interface {
		ApproveTaskWithTTL(string, int) (map[string]any, int)
	}
	if x, ok := a.srv.(ttlApprover); ok {
		body, code := x.ApproveTaskWithTTL(id, ttlMin)
		return a.result(body, code)
	}
	body, code := a.srv.ApproveTask(id)
	return a.result(body, code)
}

// DeleteTask 删除任务（连带清租约）。
func (a *App) DeleteTask(id string) (string, error) {
	body, code := a.srv.DeleteTask(id)
	return a.result(body, code)
}

// ---------- 课表 / 保留段 / 设置（走 HTTP 层同一套校验）----------

// SaveCalendar 新增或更新课表块（同 id 覆盖）。body 与 POST /api/calendar 一致。
func (a *App) SaveCalendar(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/calendar", []byte(body))
	return a.result(out, code)
}

// DeleteCalendar 删除课表块。body: {"id":"..."}
func (a *App) DeleteCalendar(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/calendar/delete", []byte(body))
	return a.result(out, code)
}

// SaveStatusOverride 创建一次性状态覆盖（任意日期/时间，free|reserved）。
func (a *App) SaveStatusOverride(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/status-overrides", []byte(body))
	return a.result(out, code)
}

// DeleteStatusOverride 删除一次性状态覆盖。body: {"id":"ovr-..."}
func (a *App) DeleteStatusOverride(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/status-overrides/delete", []byte(body))
	return a.result(out, code)
}

// SaveReserved 新增/更新/停用保留段。body 与 POST /api/reserved 一致（enabled:false 即停用）。
func (a *App) SaveReserved(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/reserved", []byte(body))
	return a.result(out, code)
}

// DeleteReserved 删除保留段。body: {"id":"..."}
func (a *App) DeleteReserved(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/reserved/delete", []byte(body))
	return a.result(out, code)
}

// SaveSettings 改设置（学期开始 / 默认缓冲 / 历史留存）。body 与 POST /api/settings 一致。
func (a *App) SaveSettings(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/settings", []byte(body))
	return a.result(out, code)
}

// ---------- 备份与恢复（T32）：转发 /api/backup、/api/backups、/api/restore、/api/export ----------
//
// 业务规则全在服务端（快照一致性、恢复前自动备份、滚动保留、审计事件），桌面壳
// 只做转发 + 导出时的「另存为」文件对话框，本地库模式与服务模式共用同一套实现。
//
// 桌面端带 X-Arbiter-Client: desktop（DoJSON / remoteAPI 都会加），所以只读档
// （默认档）下这些写操作照旧可用 —— 它们是用户自己界面上的按钮。

// BackupNow 立即生成一份数据库一致性快照（POST /api/backup）。
// 返回 {"ok":true,"name":...,"path":...,"size":N,"createdAt":...}。
func (a *App) BackupNow() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/backup", nil)
	return a.result(out, code)
}

// ListBackups 列出备份（GET /api/backups）：{"items":[{name,size,createdAt}],...}。
func (a *App) ListBackups() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/backups", nil)
	return a.result(out, code)
}

// RestoreBackup 用指定备份覆盖当前库（POST /api/restore）。
//
// 服务端会先自动快照当前库（pre-restore-*.db）再做 ATTACH 事务恢复；
// 前端负责双重确认，这里不做额外确认（桌面壳不是唯一入口，规则放服务端）。
func (a *App) RestoreBackup(name string) (string, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/restore", body)
	return a.result(out, code)
}

// ExportData 生成全量导出 zip，再让用户选保存位置并复制过去（POST /api/export）。
//
// 服务端负责打包（DB 快照 + settings.json + calendar.json + events.json）并返回
// 临时路径；这里用 Wails 的「另存为」对话框拿目标路径，复制完返回
// {"ok":true,"path":"<用户选的位置>","size":N}；用户取消返回 {"ok":false,"canceled":true}。
func (a *App) ExportData() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/export", nil)
	raw, err := a.result(out, code)
	if err != nil {
		return raw, err
	}
	var res struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return raw, fmt.Errorf("解析导出响应失败：%w", err)
	}
	if strings.TrimSpace(res.Path) == "" {
		return jsonString(map[string]any{"ok": false, "error": "服务端没有返回导出文件路径"}), nil
	}
	if appCtx == nil {
		// 单测/极早期调用（窗口还没起来）：不能弹对话框，如实报错。
		return jsonString(map[string]any{"ok": false, "error": "窗口尚未就绪"}), errors.New("窗口尚未就绪，无法选择保存位置")
	}

	target, derr := runtime.SaveFileDialog(appCtx, runtime.SaveDialogOptions{
		Title:           "导出全量数据",
		DefaultFilename: res.Name,
		Filters: []runtime.FileFilter{
			{DisplayName: "ZIP 压缩包 (*.zip)", Pattern: "*.zip"},
		},
	})
	if derr != nil {
		return "", derr
	}
	if strings.TrimSpace(target) == "" {
		return jsonString(map[string]any{"ok": false, "canceled": true}), nil
	}
	if err := copyFile(res.Path, target); err != nil {
		return jsonString(map[string]any{"ok": false, "error": err.Error()}), fmt.Errorf("复制导出文件失败：%w", err)
	}
	size := res.Size
	if fi, statErr := os.Stat(target); statErr == nil {
		size = fi.Size()
	}
	return jsonString(map[string]any{"ok": true, "path": target, "size": size, "source": res.Path}), nil
}

// copyFile 把源文件复制到目标路径（先读后写；导出 zip 只有几 MB，不值得上流式优化）。
func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // 受控路径：src 由本机服务导出接口返回的临时文件，非外部请求输入
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst) //nolint:gosec // 受控路径：dst 为 Wails 原生「另存为」对话框的用户选择，非外部请求输入
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// ---------- 安全档位预设（T19）：直接转发 /api/security/* ----------
//
// 与 SaveSettings 同一条路：桌面壳只转发，语义/校验/审计全在服务端一份，
// 前端不重复实现「切档位要改哪几个字段」。

// GetSecurityPresets 取安全档位表 + 当前匹配档位（GET /api/security/presets 的 JSON）。
func (a *App) GetSecurityPresets() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/security/presets", nil)
	return a.result(out, code)
}

// ApplySecurityPreset 应用一个安全档位。body: {"name":"local-readonly","confirm":false}
//
// 二次确认由前端弹窗完成（confirm 字段随 body 一起提交）；服务端对 offline /
// lan-readonly / lan-write 仍会强制校验 confirm=true —— 界面不是唯一入口。
func (a *App) ApplySecurityPreset(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/security/preset", []byte(body))
	return a.result(out, code)
}

// GetHistory 返回最近实测耗时记录（GET /api/history?limit=200 的 JSON）。
// 走 HandleJSON，所以服务模式（8787）与本地库模式自动适配，前端逻辑只有一份。
func (a *App) GetHistory() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/history?limit=200", nil)
	return a.result(out, code)
}

// GetDurationStats 返回按任务聚合的耗时统计（GET /api/duration-stats 的 JSON）。
func (a *App) GetDurationStats() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/duration-stats", nil)
	return a.result(out, code)
}

// GetMetricsHistory 返回资源趋势的分桶历史（GET /api/metrics/history 的 JSON）。
//
// range = 24h | 7d | 30d（默认 24h）；bucket = 1m | 5m | 15m | 1h（空 = 按 range
// 自动：24h→5m、7d→15m、30d→1h）。参数非法时服务端 400 invalid_param 原样透传。
//
// 走 HandleJSON，所以服务模式（8787）与本地库模式自动适配，前端逻辑只有一份。
func (a *App) GetMetricsHistory(rangeArg string, bucket string) (string, error) {
	q := url.Values{}
	if v := strings.TrimSpace(rangeArg); v != "" {
		q.Set("range", v)
	}
	if v := strings.TrimSpace(bucket); v != "" {
		q.Set("bucket", v)
	}
	path := "/api/metrics/history"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	out, code := a.srv.HandleJSON("GET", path, nil)
	return a.result(out, code)
}

// GetAuditLog 查询审计日志（GET /api/audit 的 JSON）。
//
// 参数与端点一致：limit（默认 50，1..500）、offset（默认 0）、kind（精确或以 "*"
// 结尾的前缀）、actor（api / desktop）、since（RFC3339，空 = 不限）。
// 空参数不拼进 query，交给服务端默认值；参数非法时服务端 400 invalid_param 原样透传。
//
// 走 HandleJSON，所以服务模式（8787）与本地库模式自动适配，前端逻辑只有一份。
func (a *App) GetAuditLog(limit int, offset int, kind string, actor string, since string) (string, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	if k := strings.TrimSpace(kind); k != "" {
		q.Set("kind", k)
	}
	if ac := strings.TrimSpace(actor); ac != "" {
		q.Set("actor", ac)
	}
	if s := strings.TrimSpace(since); s != "" {
		q.Set("since", s)
	}
	path := "/api/audit"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	out, code := a.srv.HandleJSON("GET", path, nil)
	return a.result(out, code)
}

// ---------- 外部（未登记）自动化进程检测 ----------
//
// 三个方法都只是转发到新增的 foreign 路由；**没有**任何结束进程的入口：
// 检测到以后只能「登记」或「忽略」，由用户自己决定怎么处理。

// GetForeignProcesses 取外部占用检测列表（GET /api/foreign-processes 的 JSON）。
func (a *App) GetForeignProcesses() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/foreign-processes", nil)
	return a.result(out, code)
}

// RegisterForeignProcess 把一个正在跑的进程登记进任务登记表。body: {"pid":123}
func (a *App) RegisterForeignProcess(pid int) (string, error) {
	body, err := json.Marshal(map[string]int{"pid": pid})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/foreign-processes/register", body)
	return a.result(out, code)
}

// IgnoreForeignProcess 忽略某个进程名（permanent=true 永久；false 仅本次）。
func (a *App) IgnoreForeignProcess(name string, permanent bool) (string, error) {
	body, err := json.Marshal(map[string]any{"name": name, "permanent": permanent})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/foreign-processes/ignore", body)
	return a.result(out, code)
}

// ---------- 课表多格式导入（CSV/TSV/JSON/ICS/XLSX）----------

// ImportTimetable 导入课表文件：转发 POST /api/timetable/import。
//
// contentBase64 是文件原始字节的 base64（前端用 FileReader 读成 dataURL 后取后半段即可）。
// 返回与 HTTP 响应一致的 JSON：{"ok":true,"imported":N,"skipped":M,"errors":[...],"blocks":[...]}；
// 4xx 的业务错误体也原样返回（由前端展示），只有 5xx 才当 error。
func (a *App) ImportTimetable(filename string, contentBase64 string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"filename":      filename,
		"contentBase64": contentBase64,
	})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/timetable/import", body)
	return a.result(out, code)
}

// GetTimetableTemplate 取课表导入模板：返回 {"filename":...,"contentBase64":...} 的 JSON。
//
// format 传 "csv" 或 "xlsx"；二进制内容由服务端 base64 编码后放进 JSON，
// 前端解 base64 存成文件即可（这样本地库/服务两种模式共用同一套 UI 代码）。
func (a *App) GetTimetableTemplate(format string) (string, error) {
	out, code := a.srv.TimetableTemplate(format)
	if code >= 500 {
		return out, errors.New("服务端错误")
	}
	return out, nil
}

// KeepLease 设置/清除“保留到指定时间”（桌面专属，最长 7 天）。
func (a *App) KeepLease(id string, until string) (string, error) {
	body, err := json.Marshal(map[string]string{"taskId": id, "until": until})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/leases/keep", body)
	return a.result(out, code)
}

// ReleaseTask 释放任务租约。
func (a *App) ReleaseTask(id string) (string, error) {
	body, code := a.srv.ReleaseTask(id)
	return a.result(body, code)
}

// RenewLease 续租现有任务租约（POST /api/renew）；P-1/model 最多 12h。
func (a *App) RenewLease(id string, ttlMin int) (string, error) {
	body, err := json.Marshal(map[string]any{"id": id, "ttlMin": ttlMin})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/renew", body)
	return a.result(out, code)
}

// SetTaskPriority 钉住/清除任务优先级（转发 POST /api/tasks/priority，T20）。
//
// pinned 为空串 = 清除钉住、回到机器评分；P-1 / P0 / P1 / P2 / P3 = 钉住到该档
// （P-1 只能人工设置，所以这里是它唯一的入口）。返回更新后的任务 JSON（含
// priorityScore / priorityReasons / priorityTier / prioritySource），前端刷新用。
func (a *App) SetTaskPriority(id string, pinned string) (string, error) {
	body, err := json.Marshal(map[string]string{"id": id, "pinned": pinned})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/tasks/priority", body)
	return a.result(out, code)
}

// ResumeTask 人工恢复被让路中断（preempted）的任务：立即回到排队（T21）。
//
// 转发 POST /api/tasks/resume，与 HTTP 层同一份实现（只传 id，语义全在服务端）。
// 只有 preempted 状态能恢复，其它状态返回 400 invalid_param 供前端提示。
func (a *App) ResumeTask(id string) (string, error) {
	body, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/tasks/resume", body)
	return a.result(out, code)
}

// ResetTask 把 failed 任务重置回排队（T63）。
//
// 转发 POST /api/tasks/{id}/reset：服务端重新过批准规则（manual/签到/预批准/
// 非保留时段 → approved；保留时段 → pending），并清空失败原因/重试计数/需人工标记。
// 只有 failed 能重置（其它状态 400 invalid_param），不存在 404。写 task_reset 审计。
func (a *App) ResetTask(id string) (string, error) {
	path := "/api/tasks/" + url.PathEscape(strings.TrimSpace(id)) + "/reset"
	out, code := a.srv.HandleJSON("POST", path, nil)
	return a.result(out, code)
}

// ForceKillTask 强制执行「宽限期后强制终止」（T22 抢占阶段 2 + 加固第二轮）。
//
// 只在调用方（P-1 任务）已经显式确认时由前端调用：桌面端先弹**二次确认 + 密码**，
// 用密码换短时令牌后这里才传 confirm=true + authToken。服务端仍会独立校验：
//   - 强杀功能开关已启用（默认关，用户用密码在设置里打开）；
//   - 发起方必须是人工钉住的 P-1（其它任务一律拒绝）；
//   - 让路宽限期必须已过（宽限期内只能等持有者到安全点）；
//   - 持有者是 签到/游戏/手动/P-1 时绝不杀；进程树命中保护名单也整单拒绝；
//   - authToken 必须是 /api/preempt/auth 换来的有效短时令牌（默认 5 分钟）；
//   - 租约必须上报过进程树，否则无法确认归属、不杀。
//
// 返回原样 JSON：成功 → 200（preempted + interrupt 快照 + requeueAt），
// 部分/全部失败 → 409 force_kill_failed（needsManual=true，不假装成功）。
// authToken 只进请求体，不写日志、不回显。
func (a *App) ForceKillTask(id string, leaseId string, byTaskId string, authToken string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"taskId":    id,
		"leaseId":   leaseId,
		"byTaskId":  byTaskId,
		"confirm":   true,
		"authToken": authToken,
	})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/preempt/force-kill", body)
	return a.result(out, code)
}

// ---------- T22 加固第二轮：强制终止的开关 / 密码 / 短时令牌（桌面绑定） ----------
//
// 全部转发到 guard 端点（服务端要求本机 + 桌面标记 + capability；进程内模式由
// HandleJSON 自动带，服务模式由 remoteAPI 从 desktop-cap.txt 读后加头）。
// 密码只在参数里过一手、只进请求体：不打印、不缓存、不返回给前端。

// GetForceKillGuard 读强杀功能状态（GET /api/preempt/guard）：
// {"enabled":bool,"configured":bool,"lockedSeconds":int}。
func (a *App) GetForceKillGuard() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/preempt/guard", nil)
	return a.result(out, code)
}

// EnableForceKillGuard 启用强杀：首次调用=设置密码并启用；已配置过=验证密码后启用。
func (a *App) EnableForceKillGuard(password string) (string, error) {
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/preempt/guard/enable", body)
	return a.result(out, code)
}

// DisableForceKillGuard 关闭强杀（必须验证密码；密码文件保留，方便下次再启用）。
func (a *App) DisableForceKillGuard(password string) (string, error) {
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/preempt/guard/disable", body)
	return a.result(out, code)
}

// ChangeForceKillGuardPassword 修改强杀密码（旧密码验证；改完撤销全部已发令牌）。
func (a *App) ChangeForceKillGuardPassword(oldPassword string, newPassword string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"oldPassword": oldPassword,
		"newPassword": newPassword,
	})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/preempt/guard/password", body)
	return a.result(out, code)
}

// PreemptAuth 用密码换短时强杀令牌（POST /api/preempt/auth）：
// 成功 → {"ok":true,"token":"...","expiresAt":"..."}（默认 5 分钟）。
func (a *App) PreemptAuth(password string) (string, error) {
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/preempt/auth", body)
	return a.result(out, code)
}

// ---------- T24：规则引擎 + 任务队列 DAG ----------
//
// 与 HTTP 层同一套路由与校验：桌面端只做转发（服务模式/本地库模式共用）。
// 动作语义见 docs/API-v1.md「规则引擎」——只有建任务/通知/暂停/恢复/请求让路五种，
// 没有任何执行命令行的能力。

// ListRules 列出全部规则（GET /api/rules）：rules / count / meta。
func (a *App) ListRules() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/rules", nil)
	return a.result(out, code)
}

// SaveRule 新增（body 无 id）或更新（body 带 id）一条规则（POST /api/rules）。
// body 与 HTTP 请求体一致：name / enabled / trigger / condition(s) / action /
// cooldownSeconds / priority。
func (a *App) SaveRule(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/rules", []byte(body))
	return a.result(out, code)
}

// DeleteRule 删除规则（POST /api/rules/delete {"id":"rule-xxx"}）。
func (a *App) DeleteRule(id string) (string, error) {
	body, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/rules/delete", body)
	return a.result(out, code)
}

// ToggleRule 启停规则（POST /api/rules/toggle {"id":...,"enabled":...}）。
func (a *App) ToggleRule(id string, enabled bool) (string, error) {
	body, err := json.Marshal(map[string]any{"id": id, "enabled": enabled})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/rules/toggle", body)
	return a.result(out, code)
}

// RunRules 立即推进一轮规则引擎（POST /api/rules/run），返回 fired/changed/rules。
func (a *App) RunRules() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/rules/run", nil)
	return a.result(out, code)
}

// GetDAG 取任务队列 DAG 状态快照（GET /api/dag）：
// nodes / edges / order / running / maxConcurrent / cycles / failed。
func (a *App) GetDAG() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/dag", nil)
	return a.result(out, code)
}

// SetTaskDeps 修改任务依赖（POST /api/tasks/deps）。
//
// dependsOn 是前驱任务 id 数组；成环/未知依赖/自依赖由服务端 400 拒绝。
func (a *App) SetTaskDeps(id string, dependsOn []string) (string, error) {
	body, err := json.Marshal(map[string]any{"id": id, "dependsOn": dependsOn})
	if err != nil {
		return "", err
	}
	out, code := a.srv.HandleJSON("POST", "/api/tasks/deps", body)
	return a.result(out, code)
}

// ---------- T83：桌面入口补齐（签到 / 保护名单 / 令牌债务 / 新建任务）----------
//
// 与上面的规则/DAG 绑定同一套做法：**只做薄转发**，路径/方法/校验/状态码/错误体
// 全在 internal/api 里（服务模式与本地库模式共用同一份实现）。桌面层不复制任何业务
// 规则，也不改写错误体 —— 前端拿到的 {"error","detail"} 就是服务端原文，用于把
// 「为什么被拒」（403 read_only / 409 no_window / 400 invalid_param …）直接讲清楚。
//
// 只读档 / 无权限 / 被拒时：result() 只把 5xx 转成 Go error，4xx 业务体原样返回，
// 前端按 error 码显示明确提示（T75-B 的本地只读模式由 readOnlyAPI 在服务层拒绝）。

// SigninDone 标记签到窗口今天已完成（POST /api/signin/done）。
//
// windowId 为空 = 由服务端判定（当前窗口；窗口刚结束 30 分钟内也允许补签）。
// 没有可标记窗口时服务端回 409 no_window，前端据此显示原因而不是静默失败。
func (a *App) SigninDone(windowId string) (string, error) {
	body, _ := json.Marshal(map[string]string{"windowId": strings.TrimSpace(windowId)})
	out, code := a.srv.HandleJSON("POST", "/api/signin/done", body)
	return a.result(out, code)
}

// SigninReset 清除签到记录（POST /api/signin/reset）。
//
// body 与 HTTP 请求体一致：{"date":"YYYY-MM-DD","windowId":"..."}；两个字段都可空
// （空 date = 今天，空 windowId = 该天全部窗口）。返回 {"ok":true,"removed":n}。
func (a *App) SigninReset(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/signin/reset", []byte(body))
	return a.result(out, code)
}

// SaveProtected 新增/更新保护名单条目（POST /api/protected）。
//
// body: {id?, name, match, kind?, reason?, enabled?}；name/match 必填（服务端校验）。
// 更新已有条目时带 id 覆盖；不传 id = 新建（服务端生成 prot-xxxxxx）。
func (a *App) SaveProtected(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/protected", []byte(body))
	return a.result(out, code)
}

// DeleteProtected 删除保护名单条目（POST /api/protected/delete {"id":"..."}）。
func (a *App) DeleteProtected(id string) (string, error) {
	body, _ := json.Marshal(map[string]string{"id": strings.TrimSpace(id)})
	out, code := a.srv.HandleJSON("POST", "/api/protected/delete", body)
	return a.result(out, code)
}

// RestoreProtectedDefaults 恢复内置三项保护（RustDesk / ToDesk / Tailscale），
// POST /api/protected/defaults。已存在（同 id 或同 match）的不重复添加。
func (a *App) RestoreProtectedDefaults() (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/protected/defaults", nil)
	return a.result(out, code)
}

// GetDebts 取令牌（债务）列表（GET /api/debts）：debts[] + ledger + check{id:{repayable,hint,...}}。
//
// 响应是**对象不是数组**（v1 契约）；前端同时使用 state.debts 兜底，老服务端缺
// check 时降级为「未知是否可还」而不是把缺失当可还。
func (a *App) GetDebts() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/debts", nil)
	return a.result(out, code)
}

// DebtRepayStart 试还一个令牌（POST /api/debts/repay-start {"id":"debt-..."}）。
//
// 成功 → 返回 5 分钟「还原」租约；当前还不回去 → 409 not_repayable + detail（原因）
// + freeRealGB，前端把 detail 直接展示（这就是「界面无法解释原因」的修复点）。
func (a *App) DebtRepayStart(id string) (string, error) {
	body, _ := json.Marshal(map[string]string{"id": strings.TrimSpace(id)})
	out, code := a.srv.HandleJSON("POST", "/api/debts/repay-start", body)
	return a.result(out, code)
}

// DebtRequestRepay 只给令牌打「请求归还」标记、不建租约（POST /api/debts/request-repay）。
// 用于现在还不回去、但要留下明确意图的场景。
func (a *App) DebtRequestRepay(id string) (string, error) {
	body, _ := json.Marshal(map[string]string{"id": strings.TrimSpace(id)})
	out, code := a.srv.HandleJSON("POST", "/api/debts/request-repay", body)
	return a.result(out, code)
}

// CreateTask 新建任务（POST /api/tasks）。
//
// body 与 HTTP 请求体一致：title / resources / kind / priority / durationMin /
// manual / preapproved / vramGB / ramGB / dependsOn[] / maxAttempts / retryDelaySec。
// 返回 {"ok":true,"task":...}，task.status 为 pending（保留时段需批准）或 approved；
// 参数非法 400、P-1 非桌面 403 等业务体原样返回，前端显示原因。
func (a *App) CreateTask(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/tasks", []byte(body))
	return a.result(out, code)
}

var (
	appCtx    context.Context
	quitting  atomic.Bool
	trayReady atomic.Bool
	// pendingActivate 记录「主窗口还没创建时收到的唤醒请求」（T62 第二实例/托盘菜单），
	// OnStartup 拿到 wails 上下文后补一次显示，避免唤醒信号在启动竞态里丢掉。
	pendingActivate atomic.Bool
)

// activateDesktopWindow 把主窗口从托盘/最小化状态调出来（托盘菜单与第二实例共用）。
//
// 窗口上下文还没就绪（OnStartup 之前）时只记一个待显示标记，启动后补显示。
func activateDesktopWindow() {
	ctx := appCtx
	if ctx == nil {
		pendingActivate.Store(true)
		return
	}
	logTray("activateDesktopWindow：显示并置前主窗口")
	runtime.WindowSetAlwaysOnTop(ctx, true)
	runtime.WindowShow(ctx)
	runtime.WindowUnminimise(ctx)
	// 置顶一小段时间再恢复，确保从托盘/通知唤起时真的到前台；
	// 不在前台时 Wails 的 Show 可能只是取消隐藏，窗口仍被其它窗口挡住。
	go func() {
		time.Sleep(250 * time.Millisecond)
		runtime.WindowSetAlwaysOnTop(ctx, false)
	}()
}

// dirWritable 判断目录能否写文件（不存在就先尝试创建）。
// 装在 Program Files 下时，exe 目录对普通用户是只读的，不能只看 os.Stat。
func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".w-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// userDataDir 每用户可写目录：%LOCALAPPDATA%\arbiter\data（装到 Program Files 时兜底用）。
func userDataDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		if h, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(h, "AppData", "Local")
		} else {
			base = "."
		}
	}
	return filepath.Join(base, "arbiter", "data")
}

// dbPath 选库位置：ARBITER_DB > exe 同目录 data\（便携）> CWD data\ > %LOCALAPPDATA%\arbiter\data。
// 最后那档是给 NSIS 安装版用的——装到 Program Files 时前两档都不可写，
// 之前没有这档，装完双击直接 store.Open 失败、进程 exit 1（2026-12-01 实测）。
//
// 返回值第二项是来源标记（env/exe/cwd/user），main 用它决定要不要打「空库」启动提示；
// dbPath() 保持单值签名，既有测试不用改。
func dbPathSource() (string, string) {
	if v := os.Getenv("ARBITER_DB"); v != "" {
		return v, "env"
	}
	var cands []string
	var srcs []string
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "data", "arbiter.db"))
		srcs = append(srcs, "exe")
	}
	cands = append(cands, filepath.Join("data", "arbiter.db"))
	srcs = append(srcs, "cwd")
	for i, c := range cands {
		if dirWritable(filepath.Dir(c)) {
			return c, srcs[i]
		}
	}
	return filepath.Join(userDataDir(), "arbiter.db"), "user"
}

func dbPath() string {
	p, _ := dbPathSource()
	return p
}

// logFallbackDataDir 在数据目录回退到 %LOCALAPPDATA%\arbiter\data 时提示一次。
//
// 安装版（Program Files）必然走到这一档：库是它自己的空库，用户打开看到 0 任务/空课表，
// 会以为「数据没了」。这里不自动连生产库（服务在跑时两个进程同时写 SQLite 会锁库/写坏），
// 只把「库在哪、想看生产库该怎么设」打出来。
//
// 只写 desktop.log（不写 stderr：`wails build` 生成绑定会执行 main()，stderr 会被 PowerShell 当成错误）
// （GUI 双击启动时 stderr 没有落点，用户只能查 %LOCALAPPDATA%\arbiter\logs\desktop.log）。
func logFallbackDataDir(dbFile string) {
	msg := fmt.Sprintf(
		"数据目录回退到 %s（exe 同目录与 CWD 均不可写，这是安装版自己的空库）。"+
			"若想看 8787 生产库的数据：先设 ARBITER_DB=<生产数据目录>\\arbiter.db 再启动；"+
			"注意同一时刻别让服务和桌面壳同时写同一个库。",
		filepath.Dir(dbFile))
	// 同样只写文件：GUI 双击启动时 stderr 无落点，且不应污染 `wails build` 的 stderr。
	logTray(msg)
}

// trayTooltip 拼托盘提示：保留原文案，服务模式追加数据源后缀（别太长，Windows 会截断）。
func trayTooltip(base, src string) string {
	if src == "" {
		return base
	}
	return base + " · " + src
}

// startTray 起托盘：图标跟 mode 走（应用图标 / 应用图标 + 红点），菜单能显示窗口/退出。
//
// T76：托盘协程与两个内层循环都走 safego 兜底（托盘是桌面壳唯一常驻入口，
// 一次 panic 会带走整个窗口进程）。
func startTray(app *App) {
	safego.Go("tray-run", func() {
		// 本地 fork：左键直接调出主窗口；右键仍弹“显示窗口/退出”菜单。
		systray.SetOnClick(activateDesktopWindow)
		systray.Run(func() {
			systray.SetIcon(iconBusy)
			systray.SetTitle("任务仲裁")
			systray.SetTooltip(trayTooltip("任务仲裁 · 读取中…", app.src))
			show := systray.AddMenuItem("显示窗口", "把主窗口调出来")
			systray.AddSeparator()
			quit := systray.AddMenuItem("退出", "退出任务仲裁")
			trayReady.Store(true)
			logTray("tray ready，图标已注册；左键=显示窗口，右键=菜单")

			safego.Go("tray-menu", func() {
				for {
					select {
					case <-show.ClickedCh:
						activateDesktopWindow()
					case <-quit.ClickedCh:
						quitting.Store(true)
						systray.Quit()
						return
					}
				}
			})

			// 每 5 秒刷一次图标与提示
			safego.Go("tray-refresh", func() {
				for {
					time.Sleep(5 * time.Second)
					if appCtx == nil {
						continue
					}
					safego.Do("tray-refresh-tick", func() {
						st, err := app.srv.StateSnapshot()
						if err != nil {
							return
						}
						mode, _ := st["mode"].(string)
						if mode == "available" {
							systray.SetIcon(iconIdle)
							systray.SetTooltip(trayTooltip("任务仲裁 · 可用", app.src))
						} else {
							systray.SetIcon(iconBusy)
							systray.SetTooltip(trayTooltip("任务仲裁 · 保留（需批准）", app.src))
						}
					})
				}
			})
		}, func() {
			// systray 退出后，若用户是从菜单退的，就真的退出应用
			if quitting.Load() && appCtx != nil {
				runtime.Quit(appCtx)
			}
		})
	})
}

func main() {
	// T75-B：桌面壳连不上服务时的本地库回退默认**只读**；只有显式 -allow-local-write
	// 才允许写，且必须先拿到库写锁（见 localmode.go）。解析放在单实例/服务探测之前，
	// 命令行参数不会影响服务模式的行为。
	allowLocalWrite := parseAllowLocalWrite(os.Args)

	// T62 单实例：同一个登录会话只允许一个桌面实例（命名 Mutex，Local\ 会话命名空间）。
	// 第二个实例不建窗口、不建托盘：给第一个实例发唤醒信号后直接退出，避免两个托盘
	// 图标和两个进程同时写日志/库。锁机制不可用时 fail-open —— 宁可多开一个窗口，
	// 也不能因为单实例机制让桌面端起不来。
	instance, first, instErr := acquireDesktopInstance(singleInstanceMutexName(), singleInstanceActivateEvent())
	switch {
	case instErr != nil:
		logTray("单实例锁创建失败（按可多开继续启动）：" + instErr.Error())
	case !first:
		if err := signalDesktopInstance(singleInstanceActivateEvent()); err != nil {
			logSecondInstance("已有桌面实例，但唤醒信号发送失败：" + err.Error())
		} else {
			logSecondInstance("已有桌面实例，已请求唤醒窗口，本实例退出")
		}
		return
	case instance != nil:
		// 先起监听再继续启动：第一个实例还没画窗口时收到的唤醒请求由 pendingActivate 兜住。
		defer instance.Release()
		instance.listen(activateDesktopWindow)
	}

	// 先发现本机服务（顺序：ARBITER_REMOTE_BASE > ARBITER_URL > ARBITER_ADDR >
	// desktop.json 手动指定 > data\addr.txt > 服务公布的 service-addr.json >
	// 并行端口探测 8780..8850，见 discover.go）。
	// 可达 → 全程走 HTTP（服务模式），**不打开本地库** —— 安装版就不会再读
	// %LOCALAPPDATA% 那个 0 任务/0 课表的空库，界面与托盘颜色都是真的。
	// 不可达/没发现 → 回退本地库：T75-B 起默认只读（能看不能写），
	// 只有 -allow-local-write 且拿到库写锁时才可写；拿不到锁直接拒绝启动。
	var (
		app    *App
		db     *store.DB
		source string
	)
	base, addrSource := discoverServiceBase()
	if base != "" && probeRemote(base) {
		app = &App{srv: newRemoteAPI(base), src: "本机服务", baseURL: base, addrSource: addrSource}
		source = "数据源=本机服务 " + base
	} else {
		// 候选地址存在但探活失败（服务没起 / 端口不对）：打一行线索再回退本地库。
		if base != "" {
			logTray("发现的服务地址不可达，回退本地库：" + base)
		}
		local, err := newLocalApp(allowLocalWrite)
		if err != nil {
			// 显式可写但锁被占 = 拒绝启动（不降级）；本地库缺失/损坏在只读模式下也走这里，
			// 错误文本已经带可行动建议（启动服务 / 用 -allow-local-write 初始化）。
			log.Fatalf("本地库回退失败：%v", err)
		}
		app, db = local.app, local.db
		// 可写模式的库写锁持有到进程退出；只读模式 lock 为 nil。
		if local.lock != nil {
			defer func() { _ = local.lock.Release() }()
		}
		if local.readOnly {
			source = "数据源=本地库（只读回退，写操作被拒绝） " + local.dbPath
		} else {
			source = "数据源=本地库（已取得库写锁，可写） " + local.dbPath
		}
	}
	// 服务模式 db 为 nil：不能无条件 defer db.Close()，否则启动即 panic。
	if db != nil {
		defer db.Close()
	}
	// 只写文件日志：stderr 会在 `wails build` 生成绑定时被 PowerShell 当错误（package.ps1 会中止）。
	logTray(source)
	if addrSource != "" {
		// 单独一行记来源（env/addr.txt/probe）：真机排查「为什么连到这个端口」时有用，
		// 同时保持上面那行「数据源=本机服务 <base>」的文案不变。
		logTray("服务地址来源=" + addrSource)
	}

	startTray(app)
	app.startForegroundReporter()

	err := wails.Run(&options.App{
		Title:       "任务仲裁 · task-arbiter",
		Width:       1180,
		Height:      760,
		MinWidth:    900,
		MinHeight:   600,
		AssetServer: &assetserver.Options{Assets: assets},
		// T73：禁用 WebView 文件拖放（应用不支持拖入文件）。
		DragAndDrop:      &options.DragAndDrop{DisableWebViewDrop: true},
		BackgroundColour: &options.RGBA{R: 250, G: 247, B: 240, A: 1},
		Bind:             []any{app},
		OnStartup: func(ctx context.Context) {
			appCtx = ctx
			// 启动竞态补偿：窗口还没建好时收到的唤醒请求（T62 第二实例）现在补显示。
			if pendingActivate.Swap(false) {
				activateDesktopWindow()
			}
		},
		// 关窗口 = 收到托盘，不退出（v1 是常驻服务）
		OnBeforeClose: func(ctx context.Context) bool {
			if quitting.Load() {
				return false
			}
			runtime.WindowHide(ctx)
			return true
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			// T73：桌面看板不需要捏合缩放，关掉可减少 WebView 暴露面。
			DisablePinchZoom: true,
		},
	})
	if err != nil {
		log.Fatalf("窗口启动失败：%v", err)
	}
	if trayReady.Load() {
		systray.Quit()
	}
}

// desktopLogWriter 是 desktop.log 的轮转写入器（T61）。
//
// 用 Mutex +「失败可重试」而不是 sync.Once：首次初始化可能因为 CWD/配置目录暂时
// 不可写而失败（安装版刚启动、安全软件拦截等）；用 Once 会让本进程的日志永久失效。
// 这里每次 logTray 在还没成功时都会再试一次，成功后就只保留一个句柄。
// （若 logrotate.Writer 内部重开失败，它会自己在下一次 Write 重试，见该包注释。）
var (
	desktopLogMu     sync.Mutex
	desktopLogWriter *logrotate.Writer
)

// logTray 把托盘状态写进 logs/desktop.log，便于无人值守时取证。
//
// T61 起按大小轮转（desktop.log → .1 … .5，默认 10MiB×5 份，可用 ARBITER_LOG_MAX_MB /
// ARBITER_LOG_KEEP 覆盖），不再无限增长；写入由 logrotate.Writer 的互斥锁串行化，
// 多协程并发写不会互相截断。
func logTray(msg string) {
	w := desktopLog()
	if w == nil {
		return
	}
	_, _ = w.Write([]byte(time.Now().Format("2006-01-02 15:04:05") + " " + msg + "\n"))
}

// desktopLog 返回（必要时初始化/重试初始化）desktop.log 的轮转写入器；不可用时返回 nil。
//
// 日志目录要可写性兜底（装到 Program Files 时 CWD 只读）：CWD 的 logs\ 不可写就用
// %LOCALAPPDATA%\arbiter\logs；两处都不可写时返回 nil（本次不写，下次调用再试）。
func desktopLog() *logrotate.Writer {
	desktopLogMu.Lock()
	defer desktopLogMu.Unlock()
	if desktopLogWriter != nil {
		return desktopLogWriter
	}
	dir := "logs"
	if !dirWritable(dir) {
		dir = filepath.Join(userDataDir(), "..", "logs") // %LOCALAPPDATA%\arbiter\logs
		if !dirWritable(dir) {
			return nil
		}
	}
	w, err := logrotate.New(filepath.Join(dir, "desktop.log"), logrotate.FromEnv())
	if err != nil {
		return nil
	}
	desktopLogWriter = w
	return w
}

// logSecondInstance 给「第二个实例」留一行取证日志（T62）。
//
// 与 logTray 的区别：**不初始化轮转 Writer、不触发轮转**。第二个实例退出前只写一行，
// 而第一个实例可能正开着同一个 desktop.log 句柄；这里用「直接追加一行」避免跨进程
// 重命名竞态（轮转是单写者假设）。写失败静默 —— 第二实例的职责是唤醒+退出，不是记日志。
func logSecondInstance(msg string) {
	dir := "logs"
	if !dirWritable(dir) {
		dir = filepath.Join(userDataDir(), "..", "logs") // %LOCALAPPDATA%\arbiter\logs
		if !dirWritable(dir) {
			return
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "desktop.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(time.Now().Format("2006-01-02 15:04:05") + " " + msg + "\n")
}
