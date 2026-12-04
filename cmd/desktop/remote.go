//go:build windows

// 服务模式数据源：桌面壳连本机已在跑的 8787 服务，而不是自己再开一个空库。
//
// 命名说明：文件名与 remoteAPI 里的 "remote" 指「跨进程」（相对进程内直连 SQLite），
// 不是外网远控——地址恒为 127.0.0.1。
//
// 背景（2026-12-01 实测）：NSIS 安装版把 exe 装到 Program Files，exe 同目录与 CWD
// 都不可写，dbPathSource() 只能回退到 %LOCALAPPDATA%\arbiter\data\arbiter.db ——
// 那是它自己的空库（0 blocks / 0 tasks），界面与托盘颜色全是假的。
// 生产调度器在 http://127.0.0.1:8787（v2），所以启动时先探活：可达就用 HTTP 当数据源。
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// remoteAPI 用 HTTP 实现 arbiterAPI：与本地 api.Server 同一套路由/响应体，
// 所以 App 的 GetState / ApproveTask 等方法一行都不用改。
type remoteAPI struct {
	base string // 例如 http://127.0.0.1:8787，不带末尾斜杠
	hc   *http.Client
	// token 是严格模式（settings.localAuthRequired=true）下本机请求也要带的令牌。
	// 启动时从 %PROGRAMDATA%\arbiter\lan-token.txt（服务写的机器级副本）读一次；
	// 默认模式不需要令牌，读不到就是空串。服务轮换令牌后壳要重启才能拿到新值。
	token string
	// cap 是服务下发的桌面 capability（X-Arbiter-Desktop-Cap）。敏感操作必须带上；
	// 服务重启即轮换，收到 403 desktop_capability_required 时重读文件重试一次。
	cap desktopCapability
}

// newRemoteAPI 建一个服务模式数据源；超时 8 秒，避免服务端卡住时把 UI 一起拖死。
func newRemoteAPI(base string) *remoteAPI {
	return &remoteAPI{
		base: strings.TrimRight(base, "/"),
		// T36：微信推送由服务端代发（服务端超时 8s），桌面转发留 12s 余量，
		// 避免「服务端其实已经发出、桌面端先报超时」的假失败。
		hc:    &http.Client{Timeout: 12 * time.Second},
		token: apibase.LoadSharedLANToken(),
	}
}

// desktopCapRequiredPaths 是「服务端无条件要求桌面 capability」的路径（T22 加固）。
//
// 与服务端 internal/apibase.desktopSensitivePostPaths + guard 的 RequireDesktopCapability
// 保持同一口径；这里只用于**读不到 capability 文件**时提前给出可读错误，不承担鉴权。
// 注意 P-1 相关（/api/tasks、/api/tasks/priority）是条件性的：普通优先级修改不需要
// capability，所以不列进来（列进来会让「读不到能力文件」时连普通操作都误报）。
var desktopCapRequiredPaths = map[string]bool{
	"/api/settings":               true,
	"/api/processes":              true,
	"/api/preempt/force-kill":     true,
	"/api/preempt/guard":          true,
	"/api/preempt/guard/enable":   true,
	"/api/preempt/guard/disable":  true,
	"/api/preempt/guard/password": true,
	"/api/preempt/auth":           true,
}

// desktopCapRequiredPrefixes 是「整棵子树都要求 capability」的路径前缀（T42 通知渠道）。
// 渠道管理端点全部是敏感操作（配置含 token / SMTP 密码），读列表也包括在内。
var desktopCapRequiredPrefixes = []string{
	"/api/notify/channels",
	"/api/notify/deliveries",
	"/api/notify/send",
}

// desktopCapRequiredPath 判断该路径是否无条件要求桌面 capability。
func desktopCapRequiredPath(path string) bool {
	if desktopCapRequiredPaths[path] {
		return true
	}
	for _, prefix := range desktopCapRequiredPrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// desktopCapUnavailableBody 是「桌面端读不到 capability」的可读错误体。
//
// 这是客户端侧错误（请求都没发出去）：敏感操作在服务端必然 403，提前说清楚原因比
// 让用户看到一个裸 403 好。detail 只含原因，不含 capability 值本身。
func desktopCapUnavailableBody(err error) map[string]any {
	detail := "未读到桌面 capability 文件：服务可能没运行，或需要重启桌面端以读取新值"
	if err != nil {
		detail += "（" + err.Error() + "）"
	}
	return map[string]any{
		"error":  "desktop_capability_unavailable",
		"detail": detail,
		"hint":   "只有桌面端能执行该操作；请确认服务在运行，然后重启桌面端",
	}
}

// isDesktopCapFailure 判断响应是不是「声称桌面端但 capability 缺失/不对」的 403。
func isDesktopCapFailure(out map[string]any) bool {
	if out == nil {
		return false
	}
	s, _ := out["error"].(string)
	return strings.EqualFold(s, "desktop_capability_required")
}

// do 发请求并解析 JSON 响应。
//
// 语义与本地实现保持一致：**非 2xx 不是 error**，业务错误（400/404/409）把 body 与
// code 一起交给上层，由 App.result() 决定怎么展示；只有网络/编解码失败才返回 error。
//
// T22 加固：桌面端所有服务模式请求都带 `X-Arbiter-Client: desktop`（服务端对**任何**
// 桌面标记请求都要求正确 capability + 桌面身份），因此：
//   - 敏感路径读不到 capability 时直接返回可读错误（不发必被拒的请求）；
//   - 收到 403 `desktop_capability_required` → 重读 capability 文件 → **只重试一次**
//     （重试覆盖所有请求：cap 文件出现/服务重启轮换后，普通读也能自愈）；
//   - 普通读不带 desktop 标记的**非桌面**客户端才不受这条规则影响；桌面壳在 cap 不可读
//     期间整体不可用（本地库模式进程内不受影响）。
func (r *remoteAPI) do(method, path string, body []byte) (map[string]any, int, error) {
	needsCap := desktopCapRequiredPath(path)
	if needsCap && r.cap.Get() == "" {
		return desktopCapUnavailableBody(r.cap.Err()), http.StatusForbidden, nil
	}
	out, code, err := r.doOnce(method, path, body)
	if err != nil {
		return out, code, err
	}
	// 任何桌面请求都可能因 cap 轮换/缺失收到 403：重读一次再试（只重试一次，
	// 连续 403 说明不是「值过期」，重试再多次也没用）。
	if code == http.StatusForbidden && isDesktopCapFailure(out) {
		if cap := r.cap.Reload(); cap != "" {
			return r.doOnce(method, path, body)
		}
	}
	return out, code, nil
}

// doOnce 是 do 的单次实现（从缓存取 capability，不做重试）。
func (r *remoteAPI) doOnce(method, path string, body []byte) (map[string]any, int, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, r.base+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// 标记"这是我自己的桌面界面"：服务的 AI 访问模式（readonly/off）只限制本机
	// 代理/脚本，不能把用户自己的桌面壳一起锁掉。服务端 AccessMiddleware 认这个头。
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	// T22 加固：敏感操作还要证明自己是桌面端（服务端比较 capability）。
	if cap := r.cap.Get(); cap != "" {
		req.Header.Set(apibase.HeaderDesktopCap, cap)
	}
	// 严格模式（localAuthRequired）：本机请求也要令牌。默认模式服务端不校验，
	// 带上无害；读不到副本（没开过 LAN/权限不够）就是空串，不阻塞默认用法。
	if r.token != "" {
		req.Header.Set(apibase.HeaderLANToken, r.token)
	}
	resp, err := r.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	// 限制读取上限，防止对端异常时把内存打爆
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}

	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			// 非 JSON：照样把状态码交回去，body 用原文包一层，别让上层拿到 nil
			return map[string]any{"error": string(raw)}, resp.StatusCode, nil
		}
	}
	return out, resp.StatusCode, nil
}

// StateSnapshot 对应 GET /api/state。
func (r *remoteAPI) StateSnapshot() (map[string]any, error) {
	out, code, err := r.do(http.MethodGet, "/api/state", nil)
	if err != nil {
		return nil, err
	}
	if code >= 500 {
		return nil, fmt.Errorf("本机服务 /api/state 返回 %d: %v", code, out["error"])
	}
	return out, nil
}

// postID 是 approve / delete / release 三个动作的共同形状：body 只有 {"id":"..."}。
func (r *remoteAPI) postID(path, id string) (map[string]any, int) {
	body, _ := json.Marshal(map[string]string{"id": id})
	out, code, err := r.do(http.MethodPost, path, body)
	if err != nil {
		// 网络错误：用 503 交给上层，App.result 会当服务端错误处理
		return map[string]any{"error": err.Error()}, http.StatusServiceUnavailable
	}
	return out, code
}

// ApproveTask 对应 POST /api/approve。
func (r *remoteAPI) ApproveTask(id string) (map[string]any, int) {
	return r.postID("/api/approve", id)
}

// ApproveTaskWithTTL 携带可调批准有效期。
func (r *remoteAPI) ApproveTaskWithTTL(id string, ttlMin int) (map[string]any, int) {
	body, _ := json.Marshal(map[string]any{"id": id, "ttlMin": ttlMin})
	out, code, err := r.do(http.MethodPost, "/api/approve", body)
	if err != nil {
		return map[string]any{"error": err.Error()}, http.StatusServiceUnavailable
	}
	return out, code
}

// DeleteTask 对应 POST /api/tasks/delete。
func (r *remoteAPI) DeleteTask(id string) (map[string]any, int) {
	return r.postID("/api/tasks/delete", id)
}

// ReleaseTask 对应 POST /api/release。
func (r *remoteAPI) ReleaseTask(id string) (map[string]any, int) {
	return r.postID("/api/release", id)
}

// HandleJSON 通用代理：GET 走 GET，DELETE 走 DELETE，其余（POST/PUT）原方法透传。
//
// 与本地 api.Server.HandleJSON 的入参/返回一致，所以课表/保留段/设置/通知渠道那些
// 绑定方法换数据源后行为不变。T42 的渠道更新/删除用到 PUT/DELETE，必须原样转发
// （以前把非 GET 一律当 POST 会把 PUT/DELETE 变成 404）。
func (r *remoteAPI) HandleJSON(method, path string, body []byte) (map[string]any, int) {
	upper := strings.ToUpper(strings.TrimSpace(method))
	if upper == "" {
		upper = http.MethodPost
	}
	var out map[string]any
	var code int
	var err error
	if upper == http.MethodGet || upper == http.MethodDelete {
		// DELETE 不带请求体（渠道 id 在路径里）；GET 也一样。
		out, code, err = r.do(upper, path, nil)
	} else {
		out, code, err = r.do(upper, path, body)
	}
	if err != nil {
		return map[string]any{"error": err.Error()}, http.StatusServiceUnavailable
	}
	return out, code
}

// TimetableTemplate 对应 GET /api/timetable/template（模板是二进制，取回后包成 JSON）。
//
// 返回形状与本地 api.Server.TimetableTemplate 完全一致：
// {"filename":"...","contentBase64":"..."}；4xx 的业务体原样交回上层。
func (r *remoteAPI) TimetableTemplate(format string) (string, int) {
	path := "/api/timetable/template?" + url.Values{"format": {format}}.Encode()
	req, err := http.NewRequest(http.MethodGet, r.base+path, nil)
	if err != nil {
		return remoteErrBody(err), http.StatusServiceUnavailable
	}
	// 与 do() 保持同一套桌面端标记（模板是只读端点、不需要 capability 也能用；
	// 带上头只是为了「每个服务模式请求都能被服务端认出是桌面壳」这一条口径一致）。
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	if cap := r.cap.Get(); cap != "" {
		req.Header.Set(apibase.HeaderDesktopCap, cap)
	}
	resp, err := r.hc.Do(req)
	if err != nil {
		return remoteErrBody(err), http.StatusServiceUnavailable
	}
	defer resp.Body.Close()

	// 模板只有几十 KB，8MB 上限是防对端异常时把内存打爆
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return remoteErrBody(err), http.StatusServiceUnavailable
	}
	if resp.StatusCode >= 400 {
		return string(raw), resp.StatusCode
	}

	name := apibase.FilenameFromDisposition(resp.Header.Get("Content-Disposition"))
	if name == "" {
		name = "timetable-template." + strings.ToLower(strings.TrimSpace(format))
	}
	out, err := json.Marshal(map[string]string{
		"filename":      name,
		"contentBase64": base64.StdEncoding.EncodeToString(raw),
	})
	if err != nil {
		return remoteErrBody(err), http.StatusServiceUnavailable
	}
	return string(out), resp.StatusCode
}

// remoteErrBody 把网络/编解码错误包成 {"error":...} 业务体，与本地路径的失败形状一致。
func remoteErrBody(err error) string {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	return string(b)
}

// 编译期确认服务模式实现满足桌面层的最小接口。
var _ arbiterAPI = (*remoteAPI)(nil)

// probeRemote 判断本机服务是否可达：GET /api/health，超时 800ms，ok==true 才算。
//
// 超时压得很短是故意的：启动路径上不能因为服务没起就卡好几秒。
// 注意不能用 newRemoteAPI 的 8s 客户端——那会把「服务没起」也拖成 8 秒。
func probeRemote(base string) bool {
	return probeHealth(base, 800*time.Millisecond)
}

// probeHealth 探一次 /api/health：HTTP 200 且 body 里 ok==true 才算可达。
//
// 抽成带 timeout 的公共实现，供 discover.go 的候选端口探测复用（那边用更短的 500ms）。
func probeHealth(base string, timeout time.Duration) bool {
	hc := &http.Client{Timeout: timeout}
	resp, err := hc.Get(strings.TrimRight(base, "/") + "/api/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return false
	}
	return out.OK
}

// defaultRemoteBase 是「什么都没发现」时的兜底地址（生产调度器的历史端口）。
//
// 正常启动不再直接用它：main 走 discoverServiceBase() 依次看环境变量、addr.txt、
// 候选端口。保留它只为 remoteBase() 的既有单测/演练脚本，以及日志里的默认值说明。
const defaultRemoteBase = "http://127.0.0.1:8787"

// remoteBase 返回本机服务地址，允许用 ARBITER_REMOTE_BASE 覆盖。
//
// 这里是**旧入口**：正式启动已改成 discoverServiceBase()（它会先尊重 ARBITER_REMOTE_BASE，
// 再依次看 ARBITER_URL / ARBITER_ADDR / data\addr.txt / 候选端口）。
// 保留单值签名是为了不拆既有单测与演练脚本。
func remoteBase() string {
	if v := strings.TrimSpace(os.Getenv("ARBITER_REMOTE_BASE")); v != "" {
		return v
	}
	return defaultRemoteBase
}
