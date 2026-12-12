package apibase

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 访问控制：Host/Origin 校验 + 局域网令牌 + AI 访问模式 + 严格模式。
//
// 四层闸门是分开的，别混在一起：
//  0. Host / Origin：挡浏览器与 DNS rebinding（恶意页面把域名解析到 127.0.0.1）。
//     - Host 必须是回环字面量；lanAccess=true 时额外允许本机私有 IPv4；
//     - 带 Origin 的请求必须与 http://<Host> 完全同源。
//     /api/health 也走这一层（一致性），但**不要求令牌**。
//  1. 令牌：只有**非本机**请求才要；开了严格模式（settings.localAuthRequired）后
//     本机请求也要。令牌落在 <数据目录>/lan-token.txt，并同步一份到
//     %PROGRAMDATA%\arbiter\lan-token.txt（服务以 LocalSystem 跑时交互用户才读得到）。
//     等同密码，不进日志、不写进任何响应以外的文件。
//  2. AI 访问模式：限制**本机 AI 代理/脚本**能写什么（桌面端带 X-Arbiter-Client: desktop
//     豁免）。三种模式：readwrite / readonly（默认）/ off。
//  3. 业务路由。
//
// 默认设置（LANAccess=false、AIAccessMode=""）下：本机请求全部放行、无需令牌，
// 但默认是 readonly —— 调度脚本用的那几条接口照旧，其余写操作要显式切 readwrite
// 或用桌面端（见 readonlyPostPaths）。

const (
	// AccessModeReadWrite 不限制本机代理/脚本。
	AccessModeReadWrite = "readwrite"
	// AccessModeReadOnly 只放行读请求与调度脚本必需的写接口（租约/建删任务）。
	AccessModeReadOnly = "readonly"
	// AccessModeOff 除 /api/health 外全部拒绝（桌面端仍可用）。
	AccessModeOff = "off"

	// HeaderLANToken 是局域网请求必须携带的令牌头。
	HeaderLANToken = "X-Arbiter-Token" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
	// HeaderUserApproveToken 是桌面端签发的一次性用户授权 token（/api/approve 用）。
	HeaderUserApproveToken = "X-Arbiter-User-Approve" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
	// HeaderClient 标记请求来源；桌面端不受 AI 访问模式限制。
	HeaderClient = "X-Arbiter-Client"
	// ClientDesktop 是 HeaderClient 表示"桌面端"的取值。
	ClientDesktop = "desktop"

	// healthPath 是永远豁免令牌的探活接口（桌面端发现端口/脚本判活要用）。
	healthPath = "/api/health"

	// SecurityPresetPath 是「安全档位预设」的写接口（POST {name,confirm}）。
	//
	// **必须豁免 AI 访问模式**：用户把模式切成 readonly/off 之后，如果连这个接口也
	// 被拦，本机脚本/MCP 就再也切不回来（桌面端虽然豁免，但逃生口不能只留一条路）。
	// 只读/off 的本意是「限制代理写业务数据」，而切档位本身就是安全设置的一部分。
	// 本机限制仍在 handler 内做（非回环 403），严格模式的令牌闸门也照旧生效。
	SecurityPresetPath = "/api/security/preset"

	// SecurityPresetsPath 是「安全档位预设」的读接口（GET 预设表 + 当前匹配档位）。
	//
	// 与写接口一起豁免 AI 访问模式：off 模式下如果连「有哪些档位、现在在哪一档」
	// 都读不到，用户/MCP 就没法知道该切哪个名字回来。只返回档位表与当前三元组，
	// 不含任何业务数据，读它不扩大暴露面（严格模式的令牌闸门照旧）。
	SecurityPresetsPath = "/api/security/presets"

	// LANTokenRotatePath 是令牌轮换端点（T52）。
	//
	// 单独提成常量是因为中间件要为它开一个很小的例外：**严格模式下过期令牌的
	// 恢复入口只能是它**，而桌面端手里那份副本此时恰好是过期的 —— 若照旧先过令牌
	// 闸门，用户会被彻底锁在门外。例外只给「本机 + 桌面标记」的请求，且随后仍要过
	// 完整桌面身份链（cap + 进程镜像 pin），非桌面/非本机请求照旧先过令牌闸门。
	LANTokenRotatePath = "/api/lan-token/rotate" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据

	// lanTokenFileName 是令牌文件名（相对数据目录）。
	lanTokenFileName = "lan-token.txt" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
	// lanTokenBytes 是令牌随机字节数：32 字节 → 64 个 hex 字符。
	lanTokenBytes = 32

	// lanTokenMetaFileName 是令牌元数据文件名（轮换时间/过期时间，**不含令牌值**）。
	//
	// 为什么单独一个文件：老版本读 lan-token.txt 只认「64 个 hex」，往里混写 JSON
	// 会被判「内容不合法」而**重新生成令牌**（升级即把所有局域网客户端踢下线）。
	// 元数据不是秘密，但同样按秘密文件收紧 ACL（轮换/过期时间是主机安全信息）。
	lanTokenMetaFileName = "lan-token-meta.json" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
	// lanTokenTimeLayout 是元数据与响应里的时间格式（本地时间，与审计事件一致）。
	lanTokenTimeLayout = "2006-01-02T15:04:05"
	// maxLANTokenTTL 是轮换时允许的最长有效期（10 年）。
	//
	// 再长就等于「永不过期」，语义上应显式传 0（不过期）而不是塞一个天文数字；
	// 设上限也能挡住手滑把 1 天写成 100000 天的请求。
	maxLANTokenTTL = 10 * 365 * 24 * time.Hour

	// EnvLANToken 是局域网令牌的环境变量注入通道（T53）。
	//
	// 优先级：环境变量 > <数据目录>/lan-token.txt > 自动生成。
	// 用途：CI/无人值守/临时实例不想把令牌落进文件；或运维用 secret 注入避免明文文件。
	// 安全影响（文档 docs/OPERATIONS.md 写清）：
	//   - 环境变量优先且**不落盘、不同步 ProgramData**，服务重启后仍以环境变量为准；
	//   - 环境变量对所有能读服务进程环境的身份可见（管理员/同会话进程），并非比文件更安全
	//     的隔离，只是换了一条注入通道；真正保护靠文件 ACL（T37/T60）与最小权限账号（T66）；
	//   - 环境变量存在时 `/api/lan-token/rotate` 会明确拒绝（409 env_managed），
	//     避免「轮换成功但重启又被环境变量盖回去」的错位。
	EnvLANToken = "ARBITER_LAN_TOKEN" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据

	// desktopCapabilityRequiredError 是「声称桌面端但没带对 capability」的错误码。
	desktopCapabilityRequiredError = "desktop_capability_required"

	// DesktopCapabilityRequiredError 是上面错误码的导出别名：领域包/测试要断言
	// 「这个 403 是缺 capability，不是没权限」，不该各自手抄字符串。
	DesktopCapabilityRequiredError = desktopCapabilityRequiredError
	// ICSPath 是只读日历订阅端点（GET /api/ics）。
	//
	// 为什么单独标出来：日历客户端（Google 日历 / Apple 日历 / Thunderbird）不能加
	// 自定义请求头，令牌只能放查询参数 ?token=。所以这一个路径允许用 query 令牌，
	// 其余路径仍然只认 X-Arbiter-Token 请求头（不放宽任何既有行为）。
	ICSPath = "/api/ics"

	// icsFailureWindow / icsMaxFailures 是 ICS 令牌失败的限流口径：
	// 同一来源 IP 在窗口内连续错 10 次后，后续请求直接 429（Retry-After: 60）。
	// 限流既防暴力枚举 64 位 hex 令牌，也避免失败请求把日志/CPU 打满。
	icsFailureWindow = time.Minute
	icsMaxFailures   = 10
	// icsFailureMapMax 是失败计数表的软上限：地图占满时先清过期项，仍超就整表清空
	// （丢掉限流状态不扩大攻击面，但能防止大量伪造来源把内存撑爆）。
	icsFailureMapMax = 1024
)

// icsVerdict 是 ICS 令牌校验的三种结果。
type icsVerdict int

const (
	icsAllowed icsVerdict = iota
	icsForbidden
	icsRateLimited
)

// icsFailureState 是某个来源主机的失败计数（窗口内）。
type icsFailureState struct {
	count   int
	resetAt time.Time
}

// 403 结构化提示：给 AI 代理 / MCP 插件一个「可执行的下一步」，而不只是一个错误码。
//
// 为什么需要：只回 {"error":"read_only"} 时，调用方（MCP 客户端、DSH）只能把错误原样
// 丢给用户，既不知道「是权限不是故障」，也不知道「切哪一档能解决」。加上 hint /
// suggested_preset / can_switch 后，上层可以据此弹一次审批，用户同意后调
// POST /api/security/preset 切档并重试原操作（闭环见 docs/MCP-SERVER.md）。
//
// 约束（v1 兼容）：**只增字段**，error 字段的取值与状态码一律不变，老客户端读到多余
// 字段会忽略。这几个字段只在「权限闸门」的 403 上出现，业务错误体（ErrBody）不动。

// readOnlyForbiddenBody 是 readonly 档拦截写操作的响应体。
//
// suggested_preset 指向 local-write：这是「本机 AI 可写」的最小放宽档；不指向 lan-*
// 是故意的 —— 切档建议不应该顺手把局域网打开。
func readOnlyForbiddenBody() map[string]any {
	return map[string]any{
		"error":            "read_only",
		"hint":             "当前为只读档，写操作被拦截",
		"suggested_preset": "local-write",
		"can_switch":       true,
	}
}

// accessOffForbiddenBody 是 off 档（AI 访问完全关闭）的响应体。
//
// suggested_preset 指向 local-readonly：先把「读」放开一档，写仍然是用户下一步的选择。
func accessOffForbiddenBody() map[string]any {
	return map[string]any{
		"error":            "access_off",
		"hint":             "AI 访问已关闭",
		"suggested_preset": "local-readonly",
		"can_switch":       true,
	}
}

// tokenRequiredBody 是令牌闸门的响应体（局域网请求没带令牌，或严格模式下本机没带）。
//
// needs_token=true 告诉调用方「去读令牌文件再重试」，而不是「去切档位」——
// 所以这里没有 suggested_preset/can_switch：令牌缺失切档也解决不了。
//
// 注意：本函数只给中间件的令牌闸门用。handler 里「非本机调用 → 403 unauthorized」
// 是另一层语义（本机专属接口），不能加 needs_token，保持原样 `{"error":"unauthorized"}`。
func tokenRequiredBody() map[string]any {
	return map[string]any{
		"error":       "unauthorized",
		"hint":        "需要令牌（严格模式或局域网）",
		"needs_token": true,
	}
}

// desktopCapabilityRequiredBody 是「声称桌面端但 capability 缺失/不对」的响应体（T22 加固）。
//
// 为什么要有这一层：X-Arbiter-Client: desktop 只是约定头，任何本机程序都能加；
// 以前它等于「绕过只读档的通行证」，伪造后就能调 /api/processes、/api/settings 等
// 敏感接口。现在敏感操作额外要求服务启动时随机生成、桌面端从 ProgramData 读到的
// capability（服务重启即轮换），伪造头不再有用。
func desktopCapabilityRequiredBody() map[string]any {
	return map[string]any{
		"error": desktopCapabilityRequiredError,
		"hint":  "敏感操作需要桌面 capability（X-Arbiter-Desktop-Cap）；桌面端重启后请重读 %PROGRAMDATA%\\arbiter\\desktop-cap.txt",
	}
}

// desktopIdentityMismatchBody 是「capability 对但调用方进程身份不可信」的响应体。
//
// 不回显 pin 路径、哈希、反查到的 PID：这些都属于身份层内部细节，泄露只会方便攻击者
// 校准伪造目标。原因码只写服务端日志。
func desktopIdentityMismatchBody() map[string]any {
	return map[string]any{
		"error": DesktopIdentityMismatchError,
		"hint":  "桌面端进程身份未通过校验：请使用安装的桌面端访问；若刚升级桌面端，运行部署脚本生成 desktop-exe pin",
	}
}

// desktopImageUntrustedBody 是「pin 目标 exe 可被非管理员改写（部署 ACL 未收紧）」的响应体。
//
// 这是部署失败态，不是客户端问题：不引导用户重试，而是提示用提权部署收紧 ACL 并重写 pin。
func desktopImageUntrustedBody() map[string]any {
	return map[string]any{
		"error": DesktopImageUntrustedError,
		"hint":  "桌面端安装目录未被正确收紧（pin 目标可被非管理员改写）：请用提权部署（scripts\\deploy.ps1）重装/重写 pin",
	}
}

// IsDesktopRequest 判断请求是否携带桌面端标记（X-Arbiter-Client: desktop）。
func IsDesktopRequest(r *http.Request) bool {
	return r != nil && strings.EqualFold(strings.TrimSpace(r.Header.Get(HeaderClient)), ClientDesktop)
}

// RequireDesktopCapability 是 handler 级的桌面 capability 强制闸门（T22 加固）。
//
// 与中间件里的检查不同，这里**无条件**要求：本机 + X-Arbiter-Client: desktop +
// 正确 capability。用于 guard 管理、force-kill、P-1 相关这些「只允许用户自己的桌面
// 界面触发」的操作 —— 即使 AI 访问模式是 readwrite，也不能由普通本机脚本调用。
//
// 返回 true = 放行；false = 已写 4xx 响应，调用方直接 return。
func (s *Server) RequireDesktopCapability(w http.ResponseWriter, r *http.Request) bool {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return false
	}
	if !IsDesktopRequest(r) {
		WriteJSON(w, http.StatusForbidden, map[string]any{
			"error": desktopCapabilityRequiredError,
			"hint":  "该操作只允许桌面端（X-Arbiter-Client: desktop + X-Arbiter-Desktop-Cap）",
		})
		return false
	}
	if !s.DesktopCapabilityMatches(r.Header.Get(HeaderDesktopCap)) {
		WriteJSON(w, http.StatusForbidden, desktopCapabilityRequiredBody())
		return false
	}
	return true
}

// RequireLoopback 是 handler 级的「仅本机」强制闸门（T52 复审修复）。
//
// 用于「主机专属」端点：备份/恢复/导出、进程树上报这类操作只在本机有意义
// （备份写主机磁盘、恢复覆盖本机整库、进程树上报的 PID 是本机进程号），
// 局域网设备（含 lan-write 档）拿到令牌也不该能调。
//
// 与 RequireDesktopIdentity 的区别：这里**不要求桌面身份**，只要求回环来源。
// 进程树上报是调度脚本（wrap-task / report-process-tree.ps1）以普通进程身份
// 调用的，加桌面身份会直接打断自动化；但它没有理由来自局域网。
//
// 返回 true = 放行；false = 已写 403 响应，调用方直接 return。
// 响应体与其它「本机专属」handler 保持一致：{"error":"unauthorized"}
// （不加 needs_token：令牌闸门已在中间件层，这里是「哪来的」不是「凭证对不对」）。
func (s *Server) RequireLoopback(w http.ResponseWriter, r *http.Request) bool {
	if IsLoopback(r.RemoteAddr) {
		return true
	}
	WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
	return false
}

// RequireDesktopIdentity 是 handler 级的「完整桌面身份」强制闸门（T52 加固）。
//
// 与 RequireDesktopCapability 的区别：那个只验 capability（软秘密，同用户可读），
// 本闸门在 cap 之外再走 VerifyDesktopIdentity（进程镜像路径 + 哈希 pin，见
// desktop_identity.go）。用于「LAN 开关 / 安全档位 / 令牌轮换 / lan* 设置写」这类
// **会改变整机暴露面**的操作：只读档下本机普通进程（被投毒的脚本/依赖、AI 代理）
// 即便知道 capability 文件也切不动，必须是用户自己的桌面端。
//
// 返回 true = 放行；false = 已写 4xx 响应，调用方直接 return。
func (s *Server) RequireDesktopIdentity(w http.ResponseWriter, r *http.Request) bool {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return false
	}
	if !s.RequireDesktopCapability(w, r) {
		return false
	}
	if trusted, reason := s.VerifyDesktopIdentity(r); !trusted {
		log.Printf("桌面身份校验失败（敏感操作）：来源 %s，原因 %s", GuardSourceForAudit(r.RemoteAddr), reason) //nolint:gosec // 来源为 net/http RemoteAddr（TCP 对端地址，经 GuardSourceForAudit 归一为 IP/unknown），reason 是 VerifyDesktopIdentity 的固定原因码，均非用户可控文本
		switch reason {
		case "image_writable", "image_acl_unavailable":
			WriteJSON(w, http.StatusForbidden, desktopImageUntrustedBody())
		default:
			WriteJSON(w, http.StatusForbidden, desktopIdentityMismatchBody())
		}
		return false
	}
	return true
}

// ---------- 移动 lane（A1，2026-12-05）----------
//
// 手机端（/m 与 /api/mobile/*）的访问语义与桌面/局域网请求**不同**，不能套用下面
// 四层闸门：
//   - Host 是 Tailscale Serve 的 tailnet 主机名（不是回环字面量，hostAllowed 会 421）；
//   - 来源经 Serve 反代后是 127.0.0.1（loopback 不能当授权，必须有移动会话 cookie）；
//   - 浏览器导航/fetch 会带 Origin（桌面脚本一般不带，originAllowed 只认同源 http）；
//   - LAN 令牌 / AI 访问模式 / 桌面 capability 都不该被手机继承。
//
// 所以 AccessMiddleware 对这些路径**整段让开**：Host/Origin 由移动层按
// ARBITER_MOBILE_HOSTS 自己校验，会话由移动 cookie 自己授权
// （实现见 internal/api/mobile_auth.go）。这里只负责「把请求交给移动层」。
//
// 接线方式：internal/api 构造路由表时用 SetMobileLane 注入**包装器**（而不是最终
// handler）—— 只有 AccessMiddleware 手里有 next，移动层需要它把校验通过的请求交回
// 同一张路由表。用按 *Server 登记的包级注册表而不是给 apibase.Server 加字段，
// 是为了把 A1 的改动面限制在本文件、不动共享的 server.go 结构体；生产进程只有
// 一个 Server，单测里每个用例一个（Handler() 可能被多次调用，注入是幂等的）。
var (
	mobileLaneMu sync.Mutex
	mobileLanes  = map[*Server]func(http.Handler) http.Handler{}
)

// SetMobileLane 注入本 Server 的移动 lane 包装器（nil = 注销）。
//
// 由 internal/api.Server.Handler 在每次构造路由表时调用；重复调用以最后一次为准
// （路由表本身是幂等的，移动安全状态按 Server 单例保存，不受影响）。
func (s *Server) SetMobileLane(wrap func(http.Handler) http.Handler) {
	mobileLaneMu.Lock()
	defer mobileLaneMu.Unlock()
	if wrap == nil {
		delete(mobileLanes, s)
		return
	}
	mobileLanes[s] = wrap
}

// MobileLaneWrapper 返回本 Server 的移动 lane 包装器；nil = 未启用移动 lane。
func (s *Server) MobileLaneWrapper() func(http.Handler) http.Handler {
	mobileLaneMu.Lock()
	defer mobileLaneMu.Unlock()
	return mobileLanes[s]
}

// IsMobileLanePath 判断路径是否属于移动 lane。
//
// 只有 /m（手机静态壳）与 /api/mobile/*（配对/会话 + 后续只读/审批 facade）走移动
// lane；其它路径（/api/state、/api/approve、/api/settings ...）保持桌面/局域网原有
// 语义 —— 手机经 Tailscale Serve 访问它们时仍会被桌面 Host 校验挡掉，这是刻意的
// 安全边界：移动端只能从 /api/mobile/* 这个最小入口进来。
func IsMobileLanePath(path string) bool {
	if path == "/m" || strings.HasPrefix(path, "/m/") {
		return true
	}
	return path == "/api/mobile" || strings.HasPrefix(path, "/api/mobile/")
}

// readonlyPostPaths 是 readonly 模式下仍放行的 POST 接口。
//
// 为什么放行：调度脚本（wrap-task.ps1）只靠这几条 + GET /api/state
// 干活（建任务 → 拿租约 → 续租 → 让路 → 释放 → 删任务），锁死它们等于把日常调度停掉。
// 审批、改设置、课表、登记表、保护名单、令牌（债务）等写操作仍然 403 read_only ——
// 那些要么由人决定，要么得显式切 readwrite 或用桌面端。
var readonlyPostPaths = map[string]bool{
	"/api/tasks":          true, // 调度脚本建任务
	"/api/tasks/delete":   true, // 调度脚本删任务
	"/api/tasks/priority": true, // 任务优先级钉住/清除：调度脚本要能按天改档，不算业务数据写
	"/api/yield":          true, // 让路（GET 也可；POST 变体一并放行）
	"/api/acquire":        true, // 租约三条：租约本身不算业务数据写
	"/api/release":        true,
	"/api/renew":          true,
	// T22：进程树上报**不在**白名单里（review P1-2）。该端点的安全前提是「服务端
	// 自己枚举进程树」，一旦允许 readonly 的本机代理/脚本调用，就等于允许它指定
	// rootPid 让服务端去枚举任意进程树；强制终止随后可能据此误杀无关进程。
	// 强制终止（/api/preempt/force-kill）同样不在白名单：那是 P-1 的人工破坏性操作，
	// 只允许桌面端（或显式切 readwrite）调用，调度脚本不能自己杀进程。
}

// ValidAccessMode 校验 AI 访问模式取值（空串 = 默认 readonly）。
func ValidAccessMode(mode string) bool {
	switch strings.TrimSpace(mode) {
	case "", AccessModeReadWrite, AccessModeReadOnly, AccessModeOff:
		return true
	}
	return false
}

// AccessModeOrDefault 把空值/未知值归一化成 **readonly**。
//
// 为什么默认值从 readwrite 改成 readonly（2026-12-01 安全加固）：服务只绑本机时
// 任何本机进程（含浏览器里被诱导的脚本、被投毒的依赖）都能直接改任务/课表/设置。
// 默认只读 + 调度脚本白名单让日常自动化照常，同时把"非调度写操作"变成显式选择。
//
// 未知值不在这里报错：校验在 POST /api/settings 做，运行时只负责别把服务卡死。
func AccessModeOrDefault(mode string) string {
	switch strings.TrimSpace(mode) {
	case AccessModeReadWrite:
		return AccessModeReadWrite
	case AccessModeOff:
		return AccessModeOff
	default:
		return AccessModeReadOnly
	}
}

// AccessModeRank 给三种 AI 访问模式排「宽 → 严」：readwrite(2) > readonly(1) > off(0)。
//
// T52 用它判断「档位切换是不是在放宽暴露面」：只有放宽才要求桌面身份，收紧/不变
// 仍允许本机代理调用（否则只读档/全禁档下连降档都要求桌面端，运维会卡死）。
// 未知值按 readonly（与 AccessModeOrDefault 一致）。
func AccessModeRank(mode string) int {
	switch AccessModeOrDefault(mode) {
	case AccessModeReadWrite:
		return 2
	case AccessModeOff:
		return 0
	default:
		return 1
	}
}

// IsLoopback 判断 RemoteAddr（"IP:port"）是不是本机回环。
//
// 覆盖 127.0.0.1、127.0.0.0/8 与 ::1（IPv6 在 RemoteAddr 里是 "[::1]:port"）；
// 顺带认 "localhost" 这个字面量（正常 net/http 不会这么给，但 httptest 手工构造可能）。
func IsLoopback(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// dataDir 返回运行时文件落点：优先 DataDir，否则跟随数据库目录。
func (s *Server) dataDir() string {
	if strings.TrimSpace(s.DataDir) != "" {
		return s.DataDir
	}
	if s.Store != nil {
		if p := strings.TrimSpace(s.Store.Path()); p != "" {
			return filepath.Dir(p)
		}
	}
	return "."
}

// LANTokenPath 返回令牌文件的完整路径（给启动日志/排障用，不含令牌本身）。
func (s *Server) LANTokenPath() string {
	return filepath.Join(s.dataDir(), lanTokenFileName)
}

// LANToken 返回局域网令牌（32 字节 hex，共 64 个字符）。
//
// 首次调用时读 <数据目录>/lan-token.txt；没有或内容不合法就生成一份并持久化（0600）。
// 生成后缓存在内存里：同一进程内不会因为文件被删而换令牌。
// 读到/生成后各做两件事：收紧数据目录那份的 ACL（T60 基线：无继承 +
// SYSTEM/Administrators/当前进程用户，不给 BUILTIN\Users 读），再同步一份到
// %PROGRAMDATA%\arbiter\lan-token.txt（3 条 ACE，交互用户可读）。
func (s *Server) LANToken() string {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	return s.lanTokenLocked()
}

// lanTokenLocked 是 LANToken 的实现（调用方已持 tokenMu）。
func (s *Server) lanTokenLocked() string {
	if s.lanToken != "" {
		return s.lanToken
	}

	// T53：环境变量优先于文件（避免必须落明文文件）。值必须是 64 个 hex 字符；
	// 不合法时忽略并落回文件路径（不拦服务，但留一行警告便于排障）。
	// 注意：环境变量令牌**不同步** ProgramData 副本，也不写数据目录——见 EnvLANToken 注释。
	if tok := strings.TrimSpace(os.Getenv(EnvLANToken)); tok != "" {
		if isLANToken(tok) {
			s.lanToken = tok
			log.Printf("局域网令牌来自环境变量 %s（优先于 %s，不落盘/不同步 ProgramData）", EnvLANToken, s.LANTokenPath())
			return tok
		}
		log.Printf("警告：环境变量 %s 不是 %d 位 hex，已忽略（改按令牌文件处理）", EnvLANToken, lanTokenBytes*2)
	}

	path := s.LANTokenPath()
	if b, err := os.ReadFile(path); err == nil { //nolint:gosec // 受控路径：服务数据目录（--data-dir/数据库目录派生）+ 常量 lan-token.txt，非请求输入
		if tok := strings.TrimSpace(string(b)); isLANToken(tok) {
			s.lanToken = tok
			// T52：连同 TTL 元数据一起加载（没有元数据 = 永不过期，见 lan_token_meta.go）。
			s.loadLANTokenMetaLocked()
			// 读到已有令牌也顺手收紧一次 ACL：升级前的老文件可能还是按用户名手工设的，
			// 换机器/换账号后要么失效要么多授权；这里每次加载都按当前运行身份重新派生。
			if err := hardenSecretFile(path); err != nil {
				log.Printf("警告：收紧局域网令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
			}
			s.syncSharedLANToken(tok)
			return tok
		}
		log.Printf("警告：局域网令牌文件内容不合法，重新生成：%s", path)
	}

	tok := newLANToken()
	if err := os.MkdirAll(s.dataDir(), 0o750); err != nil {
		log.Printf("警告：建数据目录 %s 失败（令牌仅本次运行有效）：%v", s.dataDir(), err)
	} else if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		// 写不进去不拦服务：本次运行内令牌仍然可用，只是重启后会换。
		log.Printf("警告：写局域网令牌 %s 失败（令牌仅本次运行有效）：%v", path, err)
	} else if err := hardenSecretFile(path); err != nil {
		// ACL 收紧失败同样不拦服务：令牌已经可用，日志里留一行（不打印令牌内容）。
		log.Printf("警告：收紧局域网令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
	}
	// 生成即写一份元数据（默认永不过期）：让 /api/lan-info 能显示「轮换时间」，
	// 也让后续 rotate 的 TTL 语义从一开始就有个基线。写失败只记日志。
	now := s.CurTime()
	if err := s.writeLANTokenMetaLocked(now, time.Time{}); err != nil {
		log.Printf("警告：写局域网令牌元数据失败（不影响令牌功能）：%v", err)
	}
	s.lanTokenMetaLoaded = true
	s.lanTokenRotatedAt = now
	s.lanTokenExpiresAt = time.Time{}
	s.lanToken = tok
	s.syncSharedLANToken(tok)
	return tok
}

// syncSharedLANToken 把令牌副本写到 %PROGRAMDATA%\arbiter\lan-token.txt。
//
// 为什么需要这份副本：服务以 LocalSystem 运行时 %LOCALAPPDATA% 是系统 profile，
// 交互用户（桌面端、脚本）根本读不到数据目录里的令牌；ProgramData 是机器级共享
// 位置，权限按 SYSTEM(F) / Administrators(F) / Users(R) 动态派生，只读不写。
// 写不进去只记日志：令牌功能本身不依赖这份副本。
func (s *Server) syncSharedLANToken(tok string) {
	path := ProgramDataLANTokenPath()
	if path == "" {
		return
	}
	if err := writeSharedTokenFile(path, tok); err != nil {
		log.Printf("警告：写 ProgramData 令牌副本失败（不影响令牌功能）：%s：%v", path, err)
	}
}

// writeSharedTokenFile 写一份机器级共享的令牌副本（文件 3 条 ACE、目录 3 条 ACE）。
//
// 顺序很重要：先建目录→写文件→最后收紧目录/文件 ACL。反过来的话，目录一旦收紧成
// 只读，非管理员进程就没法在里面建临时文件，原子写直接失败。
func writeSharedTokenFile(path, tok string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := WriteFileAtomic(path, []byte(tok+"\n")); err != nil {
		return err
	}
	if err := hardenSharedDir(dir); err != nil {
		return err
	}
	return hardenSharedFile(path)
}

// isLANToken 判断字符串是不是 64 个 hex 字符。
func isLANToken(s string) bool {
	if len(s) != lanTokenBytes*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// newLANToken 用 crypto/rand 生成令牌；随机源失败时退化成时间戳+pid 的 sha256。
//
// 退化路径只求"服务能起、令牌别是空串"，不属于安全等级保证；crypto/rand 失败在
// Windows 上基本只意味着系统级故障。
func newLANToken() string {
	buf := make([]byte, lanTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		log.Printf("警告：局域网令牌随机源失败，退回时间戳派生：%v", err)
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())))
		buf = sum[:]
	}
	return hex.EncodeToString(buf)
}

// lanTokenEnv 返回环境变量里合法的局域网令牌；ok=false 表示未设置或不合法。
func lanTokenEnv() (string, bool) {
	tok := strings.TrimSpace(os.Getenv(EnvLANToken))
	if tok != "" && isLANToken(tok) {
		return tok, true
	}
	return "", false
}

// LANTokenEnvManaged 报告局域网令牌是否由环境变量 ARBITER_LAN_TOKEN 管理。
//
// 给轮换端点和文档用：环境变量优先时轮换文件没有意义（重启后环境变量又赢），
// 所以明确拒绝而不是假装轮换成功。
func (s *Server) LANTokenEnvManaged() bool {
	_, ok := lanTokenEnv()
	return ok
}

// RotateLANToken 生成新令牌、覆盖落盘副本、并立即切换内存中的令牌（无 TTL，永不过期）。
//
// 内部走 RotateLANTokenWithTTL(0)，保留这个无参入口给既有调用方/测试。
// T53：令牌由环境变量注入时拒绝轮换（见 RotateLANTokenWithTTL 顶部）。
func (s *Server) RotateLANToken() (string, error) {
	_, _, err := s.RotateLANTokenWithTTL(0)
	if err != nil {
		return "", err
	}
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	return s.lanToken, nil
}

// RotateLANTokenWithTTL 轮换令牌并可选择设置有效期（T52）。
//
// 顺序是刻意设计的（任何一步失败都不能出现「内存/文件/元数据三者错位」）：
//  1. 先写元数据（rotatedAt/expiresAt）——失败就直接返回，令牌与内存都不动；
//  2. 再原子写令牌文件并收紧 ACL；
//  3. 最后才改内存（tokenMatches 每次都取当前内存值，旧令牌在函数返回后立即失效）。
//
// ttl<=0 表示永不过期（默认，与加 TTL 之前一致）；ttl>maxLANTokenTTL 由调用方
// 校验（HTTP 层返回 400），这里再挡一次防御性错误。
func (s *Server) RotateLANTokenWithTTL(ttl time.Duration) (rotatedAt, expiresAt time.Time, err error) {
	if ttl < 0 {
		return time.Time{}, time.Time{}, fmt.Errorf("ttl 不能为负数")
	}
	if ttl > maxLANTokenTTL {
		return time.Time{}, time.Time{}, fmt.Errorf("ttl 超过上限（最长 %s）", maxLANTokenTTL)
	}

	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()

	// T53：环境变量注入的令牌不归文件管 —— 明确拒绝，避免「轮换成功但重启又变回去」。
	if _, managed := lanTokenEnv(); managed {
		return time.Time{}, time.Time{}, fmt.Errorf("局域网令牌由环境变量 %s 管理：请更新环境变量并重启服务（服务不会轮换环境变量令牌）", EnvLANToken)
	}
	// 1 步令牌先拦过了；这里再兜一次本机判定。
	// 注意：严格模式下**本机桌面端**即使在中间件跳过了令牌闸门（见 LANTokenRotatePath
	// 的例外说明），也必须在这里通过完整桌面身份链，不会因为跳过令牌就放行普通进程。
	now := s.CurTime()
	if ttl > 0 {
		expiresAt = now.Add(ttl)
	}
	// 记住旧元数据：令牌文件写入失败时尝试回滚元数据，避免「元数据说新轮换、
	// 令牌文件还是旧的」错位（进程重启后会被当成旧令牌 + 新过期时间）。
	oldRotated, oldExpires := s.lanTokenRotatedAt, s.lanTokenExpiresAt
	// 1) 元数据先行：写不进去就放弃本次轮换（令牌还没换，旧令牌继续有效）。
	if err := s.writeLANTokenMetaLocked(now, expiresAt); err != nil {
		return time.Time{}, time.Time{}, err
	}

	tok := newLANToken()
	path := s.LANTokenPath()
	if err := os.MkdirAll(s.dataDir(), 0o750); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("建数据目录失败：%w", err)
	}
	if err := WriteFileAtomic(path, []byte(tok+"\n")); err != nil {
		// 回滚元数据（best effort）：失败只记日志，不影响「本次轮换失败」这个结论。
		if rbErr := s.writeLANTokenMetaLocked(oldRotated, oldExpires); rbErr != nil {
			log.Printf("警告：令牌轮换失败后回滚元数据也失败（下次启动可能按新时间判断过期）：%v", rbErr)
		}
		return time.Time{}, time.Time{}, fmt.Errorf("写令牌文件失败：%w", err)
	}
	// 收紧失败不拦轮换：令牌已经落盘可用，只是 ACL 还是旧状态，日志里留一行。
	if err := hardenSecretFile(path); err != nil {
		log.Printf("警告：收紧新令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
	}
	s.lanToken = tok
	s.lanTokenMetaLoaded = true
	s.lanTokenRotatedAt = now
	s.lanTokenExpiresAt = expiresAt
	s.syncSharedLANToken(tok)
	return now, expiresAt, nil
}

// rotateLANTokenRequest 是 POST /api/lan-token/rotate 的可选请求体（T52）。
//
// 兼容三种写法：不传 body / {"ttl":"24h"} / {"ttlSeconds":86400}；
// 都不给 = 永不过期（默认，与旧行为一致）。
type rotateLANTokenRequest struct {
	TTL        string `json:"ttl,omitempty"`
	TTLSeconds *int64 `json:"ttlSeconds,omitempty"`
}

// parseRotateTTL 解析请求里的有效期；返回 0 = 永不过期。
//
// T52 复审修复：ttlSeconds 先按「秒」校验上限再转 time.Duration —— 直接
// time.Duration(秒) * time.Second 在接近 MaxInt64 时会溢出成负数，随后在
// RotateLANTokenWithTTL 里被当成非法 TTL 报 500。现在超上限直接 400。
func parseRotateTTL(req rotateLANTokenRequest) (time.Duration, error) {
	ttl := time.Duration(0)
	if v := strings.TrimSpace(req.TTL); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return 0, fmt.Errorf(`ttl 必须是合法时长（如 "24h"/"720h"），0 或不传 = 永不过期`)
		}
		ttl = d
	}
	if req.TTLSeconds != nil {
		if *req.TTLSeconds < 0 {
			return 0, fmt.Errorf("ttlSeconds 不能为负数")
		}
		if *req.TTLSeconds > 0 {
			// 先按秒比较，避免 int64 秒 → Duration 的乘法溢出成负数。
			if *req.TTLSeconds > int64(maxLANTokenTTL/time.Second) {
				return 0, fmt.Errorf("ttlSeconds 超过上限（最长 %s）", maxLANTokenTTL)
			}
			ttl = time.Duration(*req.TTLSeconds) * time.Second
		} else {
			ttl = 0 // 显式 0 = 永不过期，优先级高于 ttl 字符串
		}
	}
	if ttl > maxLANTokenTTL {
		return 0, fmt.Errorf("ttl 超过上限（最长 %s）", maxLANTokenTTL)
	}
	return ttl, nil
}

// ServeLANTokenRotate 处理 POST /api/lan-token/rotate：本机 + **完整桌面身份**才可调。
//
// T52 起从「仅本机」收紧到「桌面端身份链」：轮换等于重置局域网密码，只读档下的
// 本机普通进程（被投毒的脚本/AI 代理）不应能把别的设备踢下线、也不应能反复刷新
// 过期时间。body 可带 TTL（见 rotateLANTokenRequest）。
//
// 响应只回 {ok, rotatedAt, expiresAt}，**绝不回令牌值**（要值走 reveal）。
// 审计写一条 lan_token_rotated（只记 TTL/时间，不记令牌）。
func (s *Server) ServeLANTokenRotate(w http.ResponseWriter, r *http.Request) {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	// 桌面身份闸：loopback + 桌面标记 + capability + 进程镜像 pin，四者缺一不可。
	if !s.RequireDesktopIdentity(w, r) {
		return
	}

	// body 全可选：空 body/空 JSON 都按「永不过期」处理；只有非法 TTL 才 400。
	var req rotateLANTokenRequest
	if r.Body != nil {
		raw, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", "请求体不是合法 JSON"))
				return
			}
		}
	}
	ttl, err := parseRotateTTL(req)
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrBody("invalid_param", err.Error()))
		return
	}

	// T53：环境变量注入的令牌不归文件管——明确 409，避免「轮换成功但重启后又变回去」。
	if s.LANTokenEnvManaged() {
		WriteJSON(w, http.StatusConflict, map[string]any{
			"error":       "env_managed",
			"hint":        "局域网令牌由环境变量 " + EnvLANToken + " 管理：请更新环境变量并重启服务",
			"envPriority": true,
		})
		return
	}
	rotatedAt, expiresAt, err := s.RotateLANTokenWithTTL(ttl)
	if err != nil {
		log.Printf("警告：轮换局域网令牌失败：%v", err)
		WriteJSON(w, http.StatusInternalServerError, ErrBody("internal_error", err.Error()))
		return
	}

	// 审计：令牌轮换是安全事件，记录谁在什么时候换的、有效期多久（不记令牌值）。
	actor := "desktop" // 走到这里一定是桌面端（RequireDesktopIdentity 已验）
	detail, merr := json.Marshal(map[string]any{
		"rotatedAt": lanTokenMetaString(rotatedAt),
		"expiresAt": lanTokenMetaString(expiresAt),
		"ttl":       ttl.String(),
		"source":    actor,
	})
	if merr != nil {
		log.Printf("警告：令牌轮换审计事件序列化失败：%v", merr)
	} else if err := s.Store.AppendEvent("lan_token_rotated", actor, string(detail),
		s.CurTime().Format(lanTokenTimeLayout)); err != nil {
		log.Printf("警告：令牌轮换审计事件写入失败（轮换已生效）：%v", err)
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"rotatedAt": lanTokenMetaString(rotatedAt),
		"expiresAt": lanTokenMetaString(expiresAt),
	})
}

// settingsSnapshot 每个请求读一次当前设置（改 AI 访问模式/严格模式立即生效，不用重启）。
//
// 读失败时返回 ok=false：调用方按"默认无限制"处理 —— 业务 handler 自己会返回 500，
// 别让"库坏了"伪装成"你没权限"。
func (s *Server) settingsSnapshot() (core.Settings, bool) {
	if s.Store == nil {
		return core.Settings{}, false
	}
	settings, err := s.Store.Settings()
	if err != nil {
		log.Printf("警告：读取访问控制设置失败，按默认放行：%v", err)
		return core.Settings{}, false
	}
	return settings, true
}

// AccessMiddleware 是所有 API 请求的统一闸门。
//
// 顺序很重要（安全层叠，前一层失败不进入下一层）：
//  0. 移动 lane（A1）：/m 与 /api/mobile/* **整段**交给移动层 —— 它们有独立的
//     Host 白名单（ARBITER_MOBILE_HOSTS + 本机回环）、Origin 规则与会话授权，
//     下面桌面侧的 Host/令牌/AI 访问模式/桌面身份都不适用（见 SetMobileLane）。
//     其余路径照旧：
//  1. Host 校验 → 421 bad_host；Origin 校验 → 403 bad_origin（/api/health 也走）。
//  2. 令牌：非本机请求必须带 X-Arbiter-Token（常量时间比较）；严格模式下本机也要。
//     /api/health 永远豁免令牌。不通过 → 403 unauthorized。
//     2.5 只读日历订阅 /api/ics：允许用 ?token= 代替请求头（日历客户端没法带头），
//     失败按来源限流（429）；通过后**跳过** AI 访问模式（只读 + 令牌门禁）。
//  3. 桌面端（X-Arbiter-Client: desktop）直接放行：readonly/off 是限制本机
//     AI 代理/脚本的，不能把用户自己的桌面壳一起锁掉。
//     3.5 安全档位端点（SecurityPresetPath 写 / SecurityPresetsPath 读）不受访问模式
//     限制：它们是读/切档位的逃生口，否则 readonly/off 下本机脚本再也切不回其它档位。
//     T52 起「放宽」类切档（开 LAN / 提权 / 关严格模式）在 handler 里还要求**桌面
//     身份链**，收紧照旧放行；本层豁免只解决「读档位表/降档不能被访问模式拦死」。
//  4. 其余请求按当前 AI 访问模式判定，403 时错误码分别是 read_only / access_off，
//     并附结构化提示字段（hint / suggested_preset / can_switch，见 readOnlyForbiddenBody）；
//     令牌闸门的 403 unauthorized 附 hint / needs_token（见 tokenRequiredBody）。
func (s *Server) AccessMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 0.0) 移动 lane（A1）：/m 与 /api/mobile/* 整段交给移动层。
		//      Host/Origin/会话都由移动层自己校验（见 mobile_lane 的注释），这里**不**
		//      套用下面的 Host 白名单 / LAN 令牌 / AI 访问模式 / 桌面身份 —— 那些规则
		//      会把 Tailscale Serve 进来的真实手机请求拦死（421/403）。
		//      未注入移动层时明确 403：宁可拒绝，也不让移动路径落回桌面语义被"顺带放行"。
		if IsMobileLanePath(r.URL.Path) {
			wrap := s.MobileLaneWrapper()
			if wrap == nil {
				WriteJSON(w, http.StatusForbidden, map[string]any{
					"error": "mobile_lane_disabled",
					"hint":  "移动端入口未启用：请使用带 /m 路由的完整 Handler()",
				})
				return
			}
			wrap(next).ServeHTTP(w, r)
			return
		}

		// 每请求读一次设置：lanAccess（Host 白名单）、localAuthRequired（严格模式）、
		// aiAccessMode（读写限制）都靠它，改完立即生效。
		settings, settingsOK := s.settingsSnapshot()

		// 0) Host / Origin：挡浏览器与 DNS rebinding。health 也要过（一致性）。
		if !s.hostAllowed(r, settings) {
			WriteJSON(w, http.StatusMisdirectedRequest, map[string]any{"error": "bad_host"})
			return
		}
		if !s.originAllowed(r) {
			WriteJSON(w, http.StatusForbidden, map[string]any{"error": "bad_origin"})
			return
		}

		// 1.5) 只读日历订阅 /api/ics：日历客户端不能带自定义请求头，令牌允许放
		//      ?token=。校验失败统一 403 unauthorized（不区分"没带"和"带错"，防
		//      枚举），同一来源连续失败超过阈值转 429。
		//      通过后不再走 AI 访问模式：readonly/off 限制的是本机 AI 代理写业务
		//      数据，而订阅是用户主动配置的只读出口（令牌仍是硬门禁）；off 档下
		//      把手机日历一起断掉没有安全收益，反而让"关 AI 访问"变成不可预期。
		if r.URL.Path == ICSPath {
			needToken := !IsLoopback(r.RemoteAddr) || settings.LocalAuthRequired
			switch s.checkICSToken(r, needToken) {
			case icsAllowed:
				next.ServeHTTP(w, r)
			case icsRateLimited:
				// 明确告诉客户端多久后重试；不要在这里回令牌相关内容。
				w.Header().Set("Retry-After", "60")
				WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too_many_requests"})
			default:
				WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
			}
			return
		}

		// 1) 令牌闸门：非本机必带；严格模式本机也带；health 豁免。
		if r.URL.Path != healthPath {
			needToken := !IsLoopback(r.RemoteAddr) || settings.LocalAuthRequired
			// T52：令牌轮换是「令牌过期/丢失」的唯一恢复入口。严格模式下桌面端手里
			// 那份副本可能刚好过期，若照旧先过令牌闸门就再也换不了令牌（自锁死）。
			// 例外只给「本机 + 桌面标记」：它们随后必须过完整桌面身份链，非桌面请求
			// 照旧要令牌 —— 所以不扩大攻击面。
			if needToken && r.URL.Path == LANTokenRotatePath && IsLoopback(r.RemoteAddr) && IsDesktopRequest(r) {
				needToken = false
			}
			if needToken && !s.tokenMatches(r.Header.Get(HeaderLANToken)) {
				WriteJSON(w, http.StatusForbidden, tokenRequiredBody())
				return
			}
		}
		// 2) 桌面端豁免访问模式 —— 但**凡声称桌面端的请求都必须同时通过两道闸**：
		//    a) 正确 capability（服务启动生成、文件下发、重启轮换的软秘密）；
		//    b) 可信的调用方进程身份（P1 身份层：按连接反查 PID → 镜像路径 + 哈希
		//       必须等于部署脚本写的 desktop-exe pin）。
		//    X-Arbiter-Client 只是约定头，任何本机程序都能伪造；cap 同用户可读，
		//    只靠它挡不住「知道文件的本机程序」，所以再加进程身份。
		if IsDesktopRequest(r) {
			if !s.DesktopCapabilityMatches(r.Header.Get(HeaderDesktopCap)) {
				WriteJSON(w, http.StatusForbidden, desktopCapabilityRequiredBody())
				return
			}
			if trusted, reason := s.VerifyDesktopIdentity(r); !trusted {
				// 日志只记原因码（不含路径/哈希/PID），既能排障又不泄露身份细节。
				log.Printf("桌面身份校验失败：来源 %s，原因 %s", GuardSourceForAudit(r.RemoteAddr), reason) //nolint:gosec // 来源为 net/http RemoteAddr（TCP 对端地址，经 GuardSourceForAudit 归一为 IP/unknown），reason 是 VerifyDesktopIdentity 的固定原因码，均非用户可控文本
				switch reason {
				case "image_writable", "image_acl_unavailable":
					// 部署 ACL 没收紧 / 无法确认：属于部署失败态，返回专属错误码。
					WriteJSON(w, http.StatusForbidden, desktopImageUntrustedBody())
				default:
					WriteJSON(w, http.StatusForbidden, desktopIdentityMismatchBody())
				}
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		// 2.5) 安全档位端点是「逃生口」：不受 AI 访问模式限制。
		//      readonly/off 下本机脚本仍能读档位表、切回其它档位（否则只读/全禁档
		//      永远出不去，MCP 也不知道该切哪个名字）。非本机请求在步骤 1 已被令牌
		//      拦掉，写接口在 handler 里还会再判一次回环；读接口只返回档位元数据。
		if (r.Method == http.MethodGet && r.URL.Path == SecurityPresetsPath) ||
			(r.Method == http.MethodPost && r.URL.Path == SecurityPresetPath) {
			next.ServeHTTP(w, r)
			return
		}

		// 3) AI 访问模式（读设置失败时按 readwrite 放行，避免库坏了伪装成没权限）。
		mode := AccessModeReadWrite
		if settingsOK {
			mode = AccessModeOrDefault(settings.AIAccessMode)
		}
		switch mode {
		case AccessModeOff:
			if !allowedWhenOff(r) {
				WriteJSON(w, http.StatusForbidden, accessOffForbiddenBody())
				return
			}
		case AccessModeReadOnly:
			if !allowedWhenReadOnly(r) {
				WriteJSON(w, http.StatusForbidden, readOnlyForbiddenBody())
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hostAllowed 校验 Host 头（防 DNS rebinding / 浏览器跨站直连本机服务）。
//
// 规则（白名单，不在名单里就是 421）：
//   - 127.0.0.1、[::1]：总是放行；
//   - localhost：仅当端口等于服务端口（服务端口未知时不校验端口）；
//   - 仅当 lanAccess=true：本机任一非回环私有 IPv4（局域网客户端按 IP 访问）；
//   - 其余一律拒绝（含 0.0.0.0、公网 IP、任意域名）。
//
// 为什么需要：浏览器里打开的恶意页面可以 fetch 到 127.0.0.1；CORS 挡不住
// no-cors 简单请求，DNS rebinding 还能让攻击者的域名解析到 127.0.0.1。
// Host 白名单是最省事、副作用最小的一层。
func (s *Server) hostAllowed(r *http.Request, settings core.Settings) bool {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return false
	}
	name, port := splitHostPortLoose(host)
	switch strings.ToLower(name) {
	case "127.0.0.1":
		return true
	case "::1":
		return true
	case "localhost":
		want := s.servicePort(settings)
		if want == 0 || port == "" {
			return true
		}
		return port == strconv.Itoa(want)
	}
	if settings.LANAccess && isLocalPrivateIPv4(name) {
		return true
	}
	return false
}

// splitHostPortLoose 拆 Host 头的 "主机:端口"：没有端口时也返回主机名。
//
// net.SplitHostPort 对 "localhost" / "[::1]" 这类没端口的写法会报错，而 Host 头
// 允许省略端口（默认端口场景），所以这里做一层宽松处理。
func splitHostPortLoose(host string) (name, port string) {
	if h, p, err := net.SplitHostPort(host); err == nil {
		return h, p
	}
	return strings.Trim(host, "[]"), ""
}

// servicePort 返回服务实际监听端口（用于 localhost 的端口一致性校验）。
//
// 优先用启动时记录的真实监听地址（-addr auto 挑出来的端口），其次看设置里的
// 首选端口；两者都没有（嵌入式/单测）时返回 0 = 不校验端口。
func (s *Server) servicePort(settings core.Settings) int {
	if addr := strings.TrimSpace(s.ListenAddr); addr != "" {
		if _, portStr, err := net.SplitHostPort(addr); err == nil {
			if p, err := strconv.Atoi(portStr); err == nil && p > 0 {
				return p
			}
		}
	}
	return settings.ServicePort
}

// localPrivateIPv4Addrs 返回本机非回环私有 IPv4 集合；写成 var 便于单测注入。
//
// 只认私网地址（10/8、172.16/12、192.168/16）：Tailscale 的 100.64/10 与公网地址
// 不算"局域网地址"，和 primaryPrivateIPv4 / /api/lan-info 的口径保持一致。
var localPrivateIPv4Addrs = func() map[string]bool {
	out := map[string]bool{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, addr := range addrs {
		ipnet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipnet.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || !ip4.IsPrivate() {
			continue
		}
		out[ip4.String()] = true
	}
	return out
}

// isLocalPrivateIPv4 判断 host 是不是本机的一个非回环私有 IPv4。
func isLocalPrivateIPv4(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil || ip4.IsLoopback() {
		return false
	}
	return localPrivateIPv4Addrs()[ip4.String()]
}

// originAllowed 校验 Origin 头：带了就必须与 <scheme>://<Host> 完全同源，否则 403。
//
// 放行不带 Origin 的请求：命令行/脚本/桌面端本来就没有 Origin，同源导航（浏览器
// 直接打开页面）也可能不带；带了 Origin 就一定是跨源 fetch，必须严格同源。
//
// scheme：默认只认 http（服务只跑 http）；T52 开了 LAN TLS 后局域网页面是 https，
// 同源 fetch 的 Origin 也是 https，所以 TLSEnabled=true 时额外接受 https。
// loopback 监听始终是 HTTP（见 cmd/arbiter 的双监听），两种 scheme 同时接受。
func (s *Server) originAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false // file:// / sandbox iframe 的 Origin 是 "null"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	schemeOK := strings.EqualFold(u.Scheme, "http")
	if !schemeOK && s.TLSEnabled && strings.EqualFold(u.Scheme, "https") {
		schemeOK = true
	}
	if !schemeOK {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// tokenMatches 常量时间比较令牌（避免按比较耗时猜令牌前缀），并检查 TTL 过期。
//
// T52 起在比较之外多一步过期判定：过期令牌与「错令牌」对外表现一致（403
// unauthorized），不泄露「令牌存在但过期了」这种可用于试探的信息。
func (s *Server) tokenMatches(got string) bool {
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	want := s.lanTokenLocked()
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return false
	}
	return !s.tokenExpiredLocked()
}

// checkICSToken 判定 /api/ics 的令牌是否放行。
//
// 令牌来源优先级：X-Arbiter-Token 请求头 → ?token= 查询参数（日历客户端只能用后者）。
// 只要提供了任何一个非空令牌，就必须匹配（本机带错令牌也拒绝，避免"配错了却以为
// 生效"）；一个都没提供时，只有"本机 + 非严格模式"才放行，其余按失败计数。
func (s *Server) checkICSToken(r *http.Request, needToken bool) icsVerdict {
	provided := false
	for _, tok := range []string{
		strings.TrimSpace(r.Header.Get(HeaderLANToken)),
		strings.TrimSpace(r.URL.Query().Get("token")),
	} {
		if tok == "" {
			continue
		}
		provided = true
		if s.tokenMatches(tok) {
			// 成功一次就清掉该来源的失败计数：正常订阅（每小时一次）不该被历史失败拖累。
			s.clearICSFailures(icsRequestHost(r))
			return icsAllowed
		}
	}
	if !provided && !needToken {
		return icsAllowed
	}
	return s.recordICSFailure(icsRequestHost(r))
}

// recordICSFailure 记一次失败；窗口内超过 icsMaxFailures 次返回限流。
func (s *Server) recordICSFailure(host string) icsVerdict {
	now := s.CurTime()
	s.icsMu.Lock()
	defer s.icsMu.Unlock()
	if s.icsFails == nil {
		s.icsFails = map[string]icsFailureState{}
	}
	st, ok := s.icsFails[host]
	if !ok || !now.Before(st.resetAt) {
		// 新窗口（或第一次失败）：计数从 0 开始，窗口从 now 起算。
		st = icsFailureState{resetAt: now.Add(icsFailureWindow)}
	}
	st.count++
	s.icsFails[host] = st
	s.pruneICSFailuresLocked(now, host)
	if st.count > icsMaxFailures {
		return icsRateLimited
	}
	return icsForbidden
}

// clearICSFailures 清掉某来源的失败计数（校验成功时调用）。
func (s *Server) clearICSFailures(host string) {
	s.icsMu.Lock()
	defer s.icsMu.Unlock()
	if s.icsFails != nil {
		delete(s.icsFails, host)
	}
}

// pruneICSFailuresLocked 在地图变大时清过期项；仍超上限就整表清空（丢弃限流状态
// 不扩大攻击面，但能防止大量伪造来源把内存撑爆）。
func (s *Server) pruneICSFailuresLocked(now time.Time, keep string) {
	if len(s.icsFails) <= icsFailureMapMax {
		return
	}
	for host, st := range s.icsFails {
		if host == keep {
			continue
		}
		if !now.Before(st.resetAt) {
			delete(s.icsFails, host)
		}
	}
	if len(s.icsFails) > icsFailureMapMax {
		s.icsFails = map[string]icsFailureState{}
	}
}

// icsRequestHost 取来源主机（去掉端口），作为限流键；解析不了就用原串。
func icsRequestHost(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	if addr == "" {
		return "unknown"
	}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(addr, "[]")
}

// isReadRequest 把 GET/HEAD/OPTIONS 当读处理（HEAD 就是不带 body 的 GET）。
func isReadRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// allowedWhenReadOnly 判定 readonly 模式下是否放行：读请求 + 调度脚本白名单。
func allowedWhenReadOnly(r *http.Request) bool {
	if isReadRequest(r) {
		return true
	}
	return r.Method == http.MethodPost && (readonlyPostPaths[r.URL.Path] || (r.URL.Path == "/api/approve" && strings.TrimSpace(r.Header.Get(HeaderUserApproveToken)) != ""))
}

// allowedWhenOff 判定 off 模式下是否放行：只留 /api/health（探活/桌面端发现端口要用）。
func allowedWhenOff(r *http.Request) bool {
	return r.URL.Path == healthPath && isReadRequest(r)
}

// lanInfoTLS 是 GET /api/lan-info 的 TLS 块（**只给已认证桌面端**，T52）。
//
// 为什么只给桌面端：证书指纹是「首次信任时人工核对」的依据，不是秘密但没必要
// 广播给局域网；桌面端拿到后展示在设置抽屉里，用户拿手机连之前先核对一眼。
type lanInfoTLS struct {
	Enabled bool `json:"enabled"`
	// FingerprintSHA256 是叶证书 DER 的 SHA-256（小写 hex，无分隔符）。
	// 手机/PWA 首次打开 https://<ip>:<port> 时，用系统的「查看证书」看到的
	// SHA-256 应与此一致；不一致说明连到了别的设备/中间人。
	FingerprintSHA256 string `json:"fingerprintSha256,omitempty"`
}

// lanTokenStatusBody 是 GET /api/lan-info 的令牌状态块（只给已认证桌面端，T52）。
//
// 不含令牌值；ExpiresAt 为空 = 永不过期（默认）。
type lanTokenStatusBody struct {
	Configured bool   `json:"configured"`
	RotatedAt  string `json:"rotatedAt,omitempty"`
	ExpiresAt  string `json:"expiresAt,omitempty"`
	Expired    bool   `json:"expired,omitempty"`
}

// lanInfoResponse 是 GET /api/lan-info 的响应体。
//
// T36 起**不再返回令牌明文**：默认响应只有接入状态与 URL（令牌值走
// POST /api/lan-token/reveal 显式获取）。configured 告诉界面「令牌是否已生成」。
// T52：tls / lanTokenStatus 两块只在已认证桌面端请求时出现（omitempty）。
type lanInfoResponse struct {
	LANAccess  bool                `json:"lanAccess"`
	LANPort    int                 `json:"lanPort"`
	Configured bool                `json:"configured"`
	URLs       []string            `json:"urls"`
	TLS        *lanInfoTLS         `json:"tls,omitempty"`
	LANToken   *lanTokenStatusBody `json:"lanTokenStatus,omitempty"`
}

// desktopAuthenticated 判断本请求在 handler 层能否按「桌面端」信任。
//
// 判据只有桌面标记 + 正确 capability：进程身份链（cap + 镜像 pin）已由
// AccessMiddleware 在更外层验过；handler 被直接调用（单测）时用
// AllowUnverifiedDesktop 跳过身份层。真实的「普通本机进程」带不出正确 cap
// （文件可读但它是软边界，且中间件对外部 HTTP 会先验身份链）。
func (s *Server) desktopAuthenticated(r *http.Request) bool {
	return r != nil && IsDesktopRequest(r) &&
		s.DesktopCapabilityMatches(r.Header.Get(HeaderDesktopCap))
}

// ServeLANInfo 处理 GET /api/lan-info：返回局域网接入信息（**不含令牌明文**）。
//
// 只允许本机调用：URL 里的地址/端口算主机信息，不往局域网里再广播一份。
// lanAccess=false 时 urls 为空数组，但照样返回 configured —— 让用户能先看到
// 「令牌已就绪」再把开关打开。需要令牌值时调 POST /api/lan-token/reveal。
//
// T52：已认证桌面端额外拿到 tls（启用状态 + 证书指纹）与 lanTokenStatus
// （轮换时间/过期时间/是否过期）；未认证本机请求保持旧响应形状不变。
func (s *Server) ServeLANInfo(w http.ResponseWriter, r *http.Request) {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodGet {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	settings := core.Settings{}
	if s.Store != nil {
		if st, err := s.Store.Settings(); err == nil {
			settings = st
		} else {
			log.Printf("警告：读设置失败，/api/lan-info 按默认值返回：%v", err)
		}
	}

	configured, expired, rotatedAt, expiresAt := s.LANTokenStatus()
	resp := lanInfoResponse{
		LANAccess:  settings.LANAccess,
		LANPort:    settings.LANPort,
		Configured: configured,
		URLs:       []string{},
	}
	// 已认证桌面端才带的两块附加信息（顺序无关；非桌面端保持旧形状）。
	if s.desktopAuthenticated(r) {
		resp.TLS = &lanInfoTLS{
			Enabled:           s.TLSEnabled,
			FingerprintSHA256: s.TLSCertFingerprint,
		}
		resp.LANToken = &lanTokenStatusBody{
			Configured: configured,
			RotatedAt:  lanTokenMetaString(rotatedAt),
			ExpiresAt:  lanTokenMetaString(expiresAt),
			Expired:    expired,
		}
	}
	if settings.LANAccess {
		port := settings.LANPort
		if port == 0 {
			// LANPort=0 表示跟随服务端口：请求自己就是打在这个端口上的，取 Host 里的端口。
			port = requestPort(r, 8787)
		}
		if ip := primaryPrivateIPv4(); ip != "" {
			// T52：开了 TLS 时局域网 URL 必须是 https（手机/PWA 直接打开就能用）。
			scheme := "http"
			if s.TLSEnabled {
				scheme = "https"
			}
			resp.URLs = append(resp.URLs, fmt.Sprintf("%s://%s:%d", scheme, ip, port))
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

// lanTokenRevealRequest 是 POST /api/lan-token/reveal 的请求体。
//
// 必须显式 confirm=true：把「回读密码」从默认行为变成一个刻意动作（前端点按钮 /
// 脚本显式调用），避免顺手 GET 一下就把令牌带进日志或模型上下文。
type lanTokenRevealRequest struct {
	Confirm bool `json:"confirm"`
}

// ServeLANTokenReveal 处理 POST /api/lan-token/reveal：仅本机可调，返回令牌明文。
//
// 这是**软边界**而不是强认证：本机任意程序都能加 confirm 调用（伪造
// X-Arbiter-Client: desktop 也拦不住）。真正的防泄露靠「默认不回读」+ 后续
// capability/DPAPI 加固（T38）；本轮只把「无意识的顺手读取」堵掉。
//
// 令牌不写日志、不进错误信息；需要令牌值的调用方（桌面端/用户）显式来要。
func (s *Server) ServeLANTokenReveal(w http.ResponseWriter, r *http.Request) {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req lanTokenRevealRequest
	// 限制 body 上限：这条接口只该收到 `{"confirm":true}`。
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || !req.Confirm {
		WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "confirm_required",
			"hint":  `回读令牌需要显式确认：POST {"confirm":true}`,
		})
		return
	}
	tok := s.LANToken() // 首次调用会生成并落盘（0600 + 收紧 ACL）
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "token": tok})
}

// HasLANToken 判断令牌是否已经存在（读内存缓存或磁盘文件），**不会触发生成**。
//
// 给 /api/lan-info 的 configured 字段用：不能让一次只读查询顺手把令牌生成出来
// （惰性生成语义保持：只有真正需要令牌时（严格模式/局域网请求/reveal）才落盘）。
func (s *Server) HasLANToken() bool {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	if s.lanToken != "" {
		return true
	}
	b, err := os.ReadFile(s.LANTokenPath())
	if err != nil {
		return false
	}
	return isLANToken(strings.TrimSpace(string(b)))
}

// requestPort 从 Host 头里取端口，取不到用 fallback。
func requestPort(r *http.Request, fallback int) int {
	_, portStr, err := net.SplitHostPort(r.Host)
	if err != nil {
		return fallback
	}
	if port, err := strconv.Atoi(portStr); err == nil && port > 0 && port <= 65535 {
		return port
	}
	return fallback
}

// primaryPrivateIPv4 返回本机"对局域网出口"的 IPv4 地址。
//
// 先用 UDP dial 让系统按默认路由选一次源地址（只建 socket，不发包）：这台机器上
// 同时有 WSL 的 172.29.x、VirtualBox 的 192.168.56.x 和真实网卡的 192.168.1.x，
// 遍历网卡很容易挑到前两个虚拟地址，拼出来的 URL 手机根本连不上。
// 没有默认路由（断网/CI）时再退回遍历网卡取第一个私网 IPv4。
//
// 只认私网地址（10/8、172.16/12、192.168/16）：Tailscale 的 100.64/10 与公网
// 地址不算"局域网地址"。都没有就返回空串。
func primaryPrivateIPv4() string {
	if conn, err := net.Dial("udp4", "8.8.8.8:80"); err == nil {
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			if ip4 := ua.IP.To4(); ip4 != nil && ip4.IsPrivate() {
				_ = conn.Close()
				return ip4.String()
			}
		}
		_ = conn.Close()
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || !ip4.IsPrivate() {
				continue
			}
			return ip4.String()
		}
	}
	return ""
}
