package apibase

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	HeaderLANToken = "X-Arbiter-Token"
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

	// lanTokenFileName 是令牌文件名（相对数据目录）。
	lanTokenFileName = "lan-token.txt"
	// lanTokenBytes 是令牌随机字节数：32 字节 → 64 个 hex 字符。
	lanTokenBytes = 32

	// desktopCapabilityRequiredError 是「声称桌面端但没带对 capability」的错误码。
	desktopCapabilityRequiredError = "desktop_capability_required"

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

	path := s.LANTokenPath()
	if b, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(b)); isLANToken(tok) {
			s.lanToken = tok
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
	if err := os.MkdirAll(s.dataDir(), 0o755); err != nil {
		log.Printf("警告：建数据目录 %s 失败（令牌仅本次运行有效）：%v", s.dataDir(), err)
	} else if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		// 写不进去不拦服务：本次运行内令牌仍然可用，只是重启后会换。
		log.Printf("警告：写局域网令牌 %s 失败（令牌仅本次运行有效）：%v", path, err)
	} else if err := hardenSecretFile(path); err != nil {
		// ACL 收紧失败同样不拦服务：令牌已经可用，日志里留一行（不打印令牌内容）。
		log.Printf("警告：收紧局域网令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
	}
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
	if err := os.MkdirAll(dir, 0o755); err != nil {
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

// RotateLANToken 生成新令牌、覆盖落盘副本、并立即切换内存中的令牌。
//
// 顺序：先写文件（失败就不切换，旧令牌继续有效）→ 收紧 ACL → 同步 ProgramData →
// 最后才改内存。这样不会出现"内存里是新令牌、文件里还是旧令牌"的错位。
// 旧令牌在函数返回后立刻失效（tokenMatches 每次都取当前内存值）。
func (s *Server) RotateLANToken() (string, error) {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()

	tok := newLANToken()
	path := s.LANTokenPath()
	if err := os.MkdirAll(s.dataDir(), 0o755); err != nil {
		return "", fmt.Errorf("建数据目录失败：%w", err)
	}
	if err := WriteFileAtomic(path, []byte(tok+"\n")); err != nil {
		return "", fmt.Errorf("写令牌文件失败：%w", err)
	}
	// 收紧失败不拦轮换：令牌已经落盘可用，只是 ACL 还是旧状态，日志里留一行。
	if err := hardenSecretFile(path); err != nil {
		log.Printf("警告：收紧新令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
	}
	s.lanToken = tok
	s.syncSharedLANToken(tok)
	return tok, nil
}

// ServeLANTokenRotate 处理 POST /api/lan-token/rotate：仅本机可调（非本机一律 403）。
//
// 为什么只给本机：这个接口等于"重置局域网密码"，暴露给局域网等于把控制权交出去。
// T36 起**不再回传新令牌**：只返回 {ok, rotatedAt}；需要令牌值的调用方显式走
// POST /api/lan-token/reveal。理由同 /api/lan-info：轮换结果不该顺手落进
// 客户端日志/模型上下文。
func (s *Server) ServeLANTokenRotate(w http.ResponseWriter, r *http.Request) {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if _, err := s.RotateLANToken(); err != nil {
		log.Printf("警告：轮换局域网令牌失败：%v", err)
		WriteJSON(w, http.StatusInternalServerError, ErrBody("internal_error", err.Error()))
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"rotatedAt": s.CurTime().Format("2006-01-02T15:04:05"),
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
//  0. Host 校验 → 421 bad_host；Origin 校验 → 403 bad_origin（/api/health 也走）。
//  1. 令牌：非本机请求必须带 X-Arbiter-Token（常量时间比较）；严格模式下本机也要。
//     /api/health 永远豁免令牌。不通过 → 403 unauthorized。
//     1.5 只读日历订阅 /api/ics：允许用 ?token= 代替请求头（日历客户端没法带头），
//     失败按来源限流（429）；通过后**跳过** AI 访问模式（只读 + 令牌门禁）。
//  2. 桌面端（X-Arbiter-Client: desktop）直接放行：readonly/off 是限制本机
//     AI 代理/脚本的，不能把用户自己的桌面壳一起锁掉。
//     2.5 安全档位端点（SecurityPresetPath 写 / SecurityPresetsPath 读）不受访问模式
//     限制：它们是读/切档位的逃生口，否则 readonly/off 下本机脚本再也切不回其它档位。
//  3. 其余请求按当前 AI 访问模式判定，403 时错误码分别是 read_only / access_off，
//     并附结构化提示字段（hint / suggested_preset / can_switch，见 readOnlyForbiddenBody）；
//     令牌闸门的 403 unauthorized 附 hint / needs_token（见 tokenRequiredBody）。
func (s *Server) AccessMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 每请求读一次设置：lanAccess（Host 白名单）、localAuthRequired（严格模式）、
		// aiAccessMode（读写限制）都靠它，改完立即生效。
		settings, settingsOK := s.settingsSnapshot()

		// 0) Host / Origin：挡浏览器与 DNS rebinding。health 也要过（一致性）。
		if !s.hostAllowed(r, settings) {
			WriteJSON(w, http.StatusMisdirectedRequest, map[string]any{"error": "bad_host"})
			return
		}
		if !originAllowed(r) {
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
				log.Printf("桌面身份校验失败：来源 %s，原因 %s", GuardSourceForAudit(r.RemoteAddr), reason)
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

// originAllowed 校验 Origin 头：带了就必须与 http://<Host> 完全同源，否则 403。
//
// 放行不带 Origin 的请求：命令行/脚本/桌面端本来就没有 Origin，同源导航（浏览器
// 直接打开页面）也可能不带；带了 Origin 就一定是跨源 fetch，必须严格同源。
func originAllowed(r *http.Request) bool {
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
	// 服务只跑 http（没有 TLS 监听）；Origin 的 scheme 也必须是 http。
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// tokenMatches 常量时间比较令牌（避免按比较耗时猜令牌前缀）。
func (s *Server) tokenMatches(got string) bool {
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.LANToken())) == 1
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
	return r.Method == http.MethodPost && readonlyPostPaths[r.URL.Path]
}

// allowedWhenOff 判定 off 模式下是否放行：只留 /api/health（探活/桌面端发现端口要用）。
func allowedWhenOff(r *http.Request) bool {
	return r.URL.Path == healthPath && isReadRequest(r)
}

// lanInfoResponse 是 GET /api/lan-info 的响应体。
//
// T36 起**不再返回令牌明文**：默认响应只有接入状态与 URL（令牌值走
// POST /api/lan-token/reveal 显式获取）。configured 告诉界面「令牌是否已生成」。
type lanInfoResponse struct {
	LANAccess  bool     `json:"lanAccess"`
	LANPort    int      `json:"lanPort"`
	Configured bool     `json:"configured"`
	URLs       []string `json:"urls"`
}

// ServeLANInfo 处理 GET /api/lan-info：返回局域网接入信息（**不含令牌明文**）。
//
// 只允许本机调用：URL 里的地址/端口算主机信息，不往局域网里再广播一份。
// lanAccess=false 时 urls 为空数组，但照样返回 configured —— 让用户能先看到
// 「令牌已就绪」再把开关打开。需要令牌值时调 POST /api/lan-token/reveal。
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

	resp := lanInfoResponse{
		LANAccess:  settings.LANAccess,
		LANPort:    settings.LANPort,
		Configured: s.HasLANToken(),
		URLs:       []string{},
	}
	if settings.LANAccess {
		port := settings.LANPort
		if port == 0 {
			// LANPort=0 表示跟随服务端口：请求自己就是打在这个端口上的，取 Host 里的端口。
			port = requestPort(r, 8787)
		}
		if ip := primaryPrivateIPv4(); ip != "" {
			resp.URLs = append(resp.URLs, fmt.Sprintf("http://%s:%d", ip, port))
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
