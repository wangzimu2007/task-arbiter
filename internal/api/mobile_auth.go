package api

// 手机端安全核心（A1，2026-12-05）。
//
// 目标（BRIEF/SPEC）：手机经 Tailscale Serve 打开 /m，手输电脑端签发的**一次性**
// 配对码，换一个 HttpOnly + Secure + SameSite=Strict 的最小权限会话 cookie；
// 会话只能 read/approve，可撤销、会过期，服务端只存哈希。
//
// 安全约束（每一条都在实现里标注了落点）：
//  1. 配对码：256-bit crypto/rand、TTL 5 分钟、一次性、服务端只存 SHA-256；
//     只由**桌面身份链**签发（loopback + X-Arbiter-Client + capability + 进程 pin）。
//  2. 会话：HttpOnly + Secure + SameSite=Strict，Path=/api/mobile；TTL 24h；
//     服务端内存只存 token 的 SHA-256（不存明文）；scope 只有 read/approve。
//  3. 授权：cookie 是唯一凭证。不依赖 loopback 来源、不依赖 Tailscale 身份头 ——
//     经 Serve 反代后所有来源都是 127.0.0.1，把它当授权等于没有授权。
//  4. CSRF/Host：移动层自己校验 Host（ARBITER_MOBILE_HOSTS + 本机测试 host）与
//     Origin（同源；非本机 host 必须 https）；写接口要求自定义头 X-Arbiter-Mobile。
//  5. 防枚举/限流：配对失败按「全局桶 + Host 维度 + 配对码哈希维度」计数
//     （Serve 反代下所有来源同为 loopback，不能只按 RemoteAddr 分桶）。
//  6. 审计：mobile_pairing_issued / mobile_paired / mobile_pair_failed /
//     mobile_revoked，actor 只用 desktop/mobile；任何 token/配对码明文不进审计。
//
// 状态（配对码/会话/失败计数）全部只在进程内存：服务重启即失效（SPEC 要求）。
// 状态按 *Server 登记成单例而不是往 api.Server 加字段：A1 的 write_scope 只到本文件，
// 且测试里 Handler() 会被反复调用，单例能保证多次构造路由表时状态不被重置。

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// HeaderMobileClient 是移动写接口要求携带的自定义头（CSRF 双保险）。
	// 浏览器跨站表单/简单请求无法设置自定义头；配合 SameSite=Strict + Origin 校验。
	// 契约：写接口要求 X-Arbiter-Mobile: 1，**pair 接口除外**（手机第一次请求还没有
	// 会话，它靠 JSON-only + Host/Origin 校验防 CSRF）。
	HeaderMobileClient = "X-Arbiter-Mobile"
	// MobileClientValue 是 HeaderMobileClient 的合法取值。
	MobileClientValue = "1"

	// EnvMobileHosts 是移动 lane 允许的 Host 列表（逗号分隔）。
	//
	// 生产填 Tailscale Serve 的 tailnet 主机名，例如：
	//   ARBITER_MOBILE_HOSTS=host.tailnet.ts.net
	// 允许写成裸主机名或带 scheme 的 URL；端口不参与判断（Serve 固定 443）。
	// 未设置时只允许本机回环（127.0.0.1/localhost/::1），用于本机测试。
	EnvMobileHosts = "ARBITER_MOBILE_HOSTS"

	// MobilePairingPath / MobilePairPath / MobileRevokePath 是 A1 登记的移动路由。
	// facade（state/approve/calendar）由 A2 追加，不在这里。
	MobilePairingPath  = "/api/mobile/pairing"
	MobilePairPath     = "/api/mobile/pair"
	MobileRevokePath   = "/api/mobile/revoke"
	MobileSessionsPath = "/api/mobile/sessions"

	// mobileCookieName 是移动会话 cookie 名（Path=/api/mobile，不出现在其它路径）。
	mobileCookieName = "arbiter_mobile"
	// mobileCookiePath 把 cookie 限制在移动接口上：同一浏览器的其它请求（含 /m 页面
	// 本身）都不带它，降低被无关脚本/日志顺带带出的机会。
	mobileCookiePath = "/api/mobile"

	// mobilePairingCodeBytes：256-bit 随机（SPEC 要求至少 128-bit，BRIEF 指定 256-bit）。
	mobilePairingCodeBytes = 32
	// mobileSessionTokenBytes：会话 token 也取 256-bit。
	mobileSessionTokenBytes = 32

	// mobilePairingTTL / mobileSessionTTL 是 SPEC 规定的上限：配对码 ≤5min、会话 ≤24h。
	mobilePairingTTL = 5 * time.Minute
	mobileSessionTTL = 24 * time.Hour

	// MobileScopeRead / MobileScopeApprove 是移动会话仅有的两个 scope（SPEC 3）。
	// 没有 grant/settings/force-kill/delete —— 移动 facade 的 scope 闸门见 requireMobileScope。
	MobileScopeRead    = "read"
	MobileScopeApprove = "approve"

	// 配对失败限流口径（SPEC 10）：2 分钟窗口内
	//   - 全局最多 10 次失败（挡「从任何入口猛试」）；
	//   - 同一个 Host 最多 5 次（Host 维度；Serve 下所有来源同为 loopback，
	//     只按 RemoteAddr 分桶等于没有分桶）；
	//   - 同一个配对码哈希最多 5 次（配对码维度；重试同一个错码会被更快挡住）。
	mobilePairFailureWindow    = 2 * time.Minute
	mobilePairGlobalFailureMax = 10
	mobilePairHostFailureMax   = 5
	mobilePairCodeFailureMax   = 5
	// mobileFailureMapMax 是失败计数表的软上限：超过就整表清空 —— 丢掉限流状态
	// 不扩大授权面，但能防止伪造 Host/乱码把内存撑爆。
	mobileFailureMapMax = 256

	// mobileMaxPendingCodes 是未消费配对码上限：防止桌面端被脚本刷出一堆码。
	mobileMaxPendingCodes = 8
	// mobileMaxSessions 是活跃会话上限：满时先回收过期（prune），仍满回收最旧一条。
	mobileMaxSessions = 16

	// mobileMaxBodyBytes 是移动接口请求体上限（pair/revoke 都只收很小的 JSON）。
	mobileMaxBodyBytes = 4 << 10

	// mobileTimeLayout 与项目其它审计/响应的时间格式保持一致。
	mobileTimeLayout = "2006-01-02T15:04:05"
)

// errMobileTooManyPendingCodes 表示签发侧未消费配对码过多。
var errMobileTooManyPendingCodes = errors.New("未使用的手机配对码过多")

// mobilePairingCode 是一条待消费的配对码记录。
//
// **只存哈希**：明文只在签发响应里出现一次（用户抄到手机），服务端不保留可回放的
// 明文，内存/日志/审计都拿不到它。
type mobilePairingCode struct {
	hash      string
	expiresAt time.Time
}

// mobileSessionRecord 是一条移动会话记录（token 同样只存哈希）。
type mobileSessionRecord struct {
	id         string // 非秘密标识：审计与按会话撤销用
	hash       string // SHA-256(cookie token)
	createdAt  time.Time
	expiresAt  time.Time
	scopes     []string
	device     string
	model      string
	deviceName string
	screen     string
	language   string
	timezone   string
	userAgent  string
	lastSeenAt time.Time
}

// mobileFailureEntry 是某个限流桶的失败计数（窗口内）。
type mobileFailureEntry struct {
	count   int
	resetAt time.Time
}

// mobileAuth 是手机端的全部安全状态；按 *Server 单例（见 mobileAuthFor）。
type mobileAuth struct {
	srv *Server

	// mu 保护配对码/会话表；与业务锁无关（不持有 srv 的锁）。
	mu       sync.Mutex
	codes    []*mobilePairingCode
	sessions []*mobileSessionRecord

	// failsMu 只保护失败计数表（限流与配对校验互不阻塞）。
	failsMu sync.Mutex
	fails   map[string]mobileFailureEntry
	// rateAuditMu 限制限流 429 的审计写入频率（每窗口最多一条），防未认证审计写放大。
	rateAuditMu   sync.Mutex
	lastRateAudit time.Time
}

// MobileSession 是校验通过的移动会话视图（不含 token/哈希）。
//
// A2 的移动 facade 通过 MobileSessionFromContext 拿到它，用 HasScope 判 scope；
// 绝不把 token/哈希带出校验层。
type MobileSession struct {
	ID        string
	ExpiresAt time.Time
	Scopes    []string
}

// HasScope 判断会话是否具备指定 scope。
func (m MobileSession) HasScope(scope string) bool {
	for _, s := range m.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// mobileSessionCtxKey 是会话注入请求上下文的 key（类型化，避免被其它包撞键）。
type mobileSessionCtxKey struct{}

// mobileSessionScopes 返回移动会话的固定 scope 集合（read + approve，仅此两项）。
func mobileSessionScopes() []string {
	return []string{MobileScopeRead, MobileScopeApprove}
}

// mobileAuthRegistry 按 *Server 保存移动安全状态（生产一个实例；单测每用例一个）。
//
// 为什么不用 api.Server 字段：A1 的 write_scope 只到 mobile_auth.go；而且
// Handler() 在测试里会被反复调用，用单例才能让「配对拿到的会话」在后续请求里有效。
var mobileAuthRegistry sync.Map // map[*Server]*mobileAuth

// mobileAuthFor 返回本 Server 的移动安全状态（懒创建、并发安全）。
func mobileAuthFor(s *Server) *mobileAuth {
	if v, ok := mobileAuthRegistry.Load(s); ok {
		return v.(*mobileAuth)
	}
	candidate := &mobileAuth{srv: s, fails: map[string]mobileFailureEntry{}}
	actual, _ := mobileAuthRegistry.LoadOrStore(s, candidate)
	return actual.(*mobileAuth)
}

// audit 写一条移动端审计事件。
//
// actor 只用 desktop/mobile（SPEC 8）；detail 由调用方给，**绝不能**包含配对码或
// token 明文 —— 调用点已按这个约束构造。审计写失败只记日志：安全判定本身不依赖
// 审计写入成功（失败也已经有服务端日志）。
func (ma *mobileAuth) audit(kind, actor string, detail map[string]any) {
	if ma == nil || ma.srv == nil || ma.srv.Store == nil {
		return
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		log.Printf("警告：手机端审计事件 %s 序列化失败：%v", kind, err)
		return
	}
	if err := ma.srv.Store.InsertEvent(kind, actor, string(raw), ma.srv.CurTime().Format(mobileTimeLayout)); err != nil {
		log.Printf("警告：手机端审计事件 %s 写入失败：%v", kind, err)
	}
}

// ---- 移动 lane 入口：Host/Origin 校验 + 会话闸门 ----

// lane 返回移动 lane 的包装器，由 apibase.AccessMiddleware 在**最前面**调用。
//
// 它取代桌面侧的 Host 白名单 / LAN 令牌 / AI 访问模式 / 桌面身份这几层（那些规则
// 套到 Tailscale Serve 进来的手机上会 421/403 拦死），自己完成：
//  1. Host 白名单（ARBITER_MOBILE_HOSTS + 本机回环）；
//  2. Origin 同源校验（非本机 host 必须 https）；
//  3. 路径分派：
//     - /m 静态壳与三条配对/撤销接口自己授权（下面各自的门）；
//     - 其余 /api/mobile/* 一律要求有效移动会话，并**统一**要求写接口带
//     X-Arbiter-Mobile: 1（A2 facade 不需要各自再写一遍 CSRF 判断）。
//
// 未注册的 /api/mobile/* 也会在会话闸门后 404：未认证请求无法枚举移动路径。
func (ma *mobileAuth) lane(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mobileHostAllowed(r.Host) {
			apibase.WriteJSON(w, http.StatusMisdirectedRequest, map[string]any{"error": "bad_host"})
			return
		}
		if !mobileOriginAllowed(r) {
			apibase.WriteJSON(w, http.StatusForbidden, map[string]any{"error": "bad_origin"})
			return
		}
		path := r.URL.Path
		if isMobileUIPath(path) || isMobileAuthPath(path) {
			// /m 是配对页本身（还没有会话）；三条 auth 接口在自己的 handler 里
			// 分别做桌面身份 / 一次性码 / 撤销授权。
			next.ServeHTTP(w, r)
			return
		}
		sess, ok := ma.sessionFromRequest(r)
		if !ok {
			ma.clearSessionCookie(w)
			apibase.WriteJSON(w, http.StatusUnauthorized, map[string]any{
				"error": "unauthorized",
				"hint":  "需要移动会话：请在电脑端签发配对码，再在手机上完成配对",
			})
			return
		}
		// 写接口的 CSRF 双保险：SameSite=Strict + Origin 同源之外，再要求自定义头。
		if !isMobileReadMethod(r.Method) && !mobileWriteHeaderOK(r) {
			apibase.WriteJSON(w, http.StatusForbidden, map[string]any{
				"error": "csrf_header_required",
				"hint":  "移动写接口要求请求头 " + HeaderMobileClient + ": " + MobileClientValue,
			})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mobileSessionCtxKey{}, sess)))
	})
}

// ---- 配对码签发（桌面 capability） ----

// handlePairing 处理 POST /api/mobile/pairing：桌面端签发一次性配对码。
//
// 授权：RequireDesktopIdentity（loopback + X-Arbiter-Client: desktop + capability +
// 进程镜像 pin）。为什么用完整身份链而不是只验 capability：一个配对码能换出
// 「可审批」的移动会话，等于把用户手势授权复制到另一台设备；capability 是同用户
// 可读的软秘密，只认它会让本机 AI 代理/被投毒脚本自己给自己开审批通道。
func (ma *mobileAuth) handlePairing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !ma.srv.RequireDesktopIdentity(w, r) {
		return
	}
	code, rec, err := ma.issuePairingCode()
	if errors.Is(err, errMobileTooManyPendingCodes) {
		w.Header().Set("Retry-After", "60")
		apibase.WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "too_many_pairing_codes",
			"hint":  "未使用的配对码过多：等旧码过期（≤5 分钟）后再签发",
		})
		return
	}
	if err != nil {
		// 随机源失败必须 fail-closed：配对码是安全凭证，不能退化成可预测的值。
		log.Printf("警告：手机配对码生成失败（未签发）：%v", err)
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", "随机源不可用，配对码未签发"))
		return
	}
	ttlSec := int(mobilePairingTTL / time.Second)
	// 审计只记有效窗口，不记码本身。
	ma.audit("mobile_pairing_issued", "desktop", map[string]any{
		"expiresAt":  rec.expiresAt.Format(mobileTimeLayout),
		"ttlSeconds": ttlSec,
	})
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"code":       code, // 明文只在这一个响应里出现一次，服务端只留 SHA-256
		"expiresAt":  rec.expiresAt.Format(mobileTimeLayout),
		"ttlSeconds": ttlSec,
		"scopes":     mobileSessionScopes(),
	})
}

// ---- 手机换会话 ----

// mobilePairRequest 是 POST /api/mobile/pair 的请求体。
type mobilePairRequest struct {
	Code string `json:"code"`
}

// handlePair 处理 POST /api/mobile/pair：手机手输配对码换会话 cookie。
//
// CSRF：这个接口按契约豁免 X-Arbiter-Mobile（手机第一次请求还没有会话），
// 它的防护是「JSON-only + Host/Origin 同源校验」：跨站表单只能发 urlencoded/
// multipart/text-plain，发不出 application/json；再加上 SameSite 与 Origin 检查。
func (ma *mobileAuth) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !mobileJSONContentType(r) {
		apibase.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]any{
			"error": "json_required",
			"hint":  "配对请求必须使用 Content-Type: application/json",
		})
		return
	}
	var req mobilePairRequest
	if err := decodeMobileJSON(w, r, &req); err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "请求体不是合法 JSON"))
		return
	}
	code := normalizeMobilePairingCode(req.Code)

	// 限流先判：被限流时**不区分码对不对**直接 429，避免把限流状态当成码是否存在的
	// 试探信号；429 也写一条审计（量由限流本身约束）。
	if retry, limited := ma.pairLimited(r, code); limited {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		now := ma.srv.CurTime()
		ma.rateAuditMu.Lock()
		shouldAudit := ma.lastRateAudit.IsZero() || now.Sub(ma.lastRateAudit) >= time.Minute
		if shouldAudit {
			ma.lastRateAudit = now
		}
		ma.rateAuditMu.Unlock()
		if shouldAudit {
			ma.audit("mobile_pair_failed", "mobile", map[string]any{
				"reason": "rate_limited",
				"host":   mobileAuditHost(r),
			})
		}
		apibase.WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":         "too_many_requests",
			"retryAfterSec": retry,
		})
		return
	}
	if !validMobilePairingCode(code) {
		ma.failPairing(w, r, code)
		return
	}
	sess, token, ok := ma.consumePairingCode(code)
	if !ok {
		ma.failPairing(w, r, code)
		return
	}
	// 配对成功：清掉这个 Host/码的失败计数（正常用户偶尔打错一次不应该被历史失败拖累）。
	ma.clearPairFailures(r, code)
	ma.setSessionCookie(w, token, sess.expiresAt)
	ma.audit("mobile_paired", "mobile", map[string]any{
		"sessionId": sess.id,
		"expiresAt": sess.expiresAt.Format(mobileTimeLayout),
		"scopes":    sess.scopes,
		"host":      mobileAuditHost(r),
	})
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"expiresAt": sess.expiresAt.Format(mobileTimeLayout),
		"scopes":    sess.scopes,
	})
}

// failPairing 是配对失败的统一出口：计一次失败 + 审计 + 403。
//
// 错码/过期/已使用/格式错都返回同一个 invalid_code：不给攻击者区分「码存在但过期」
// 与「码不存在」的 oracle。
func (ma *mobileAuth) failPairing(w http.ResponseWriter, r *http.Request, code string) {
	ma.recordPairFailure(r, code)
	ma.audit("mobile_pair_failed", "mobile", map[string]any{
		"reason": "invalid_code",
		"host":   mobileAuditHost(r),
	})
	apibase.WriteJSON(w, http.StatusForbidden, map[string]any{
		"error": "invalid_code",
		"hint":  "配对码无效、已过期或已被使用：请在电脑端重新签发",
	})
}

// ---- 撤销（桌面 capability） ----

// mobileRevokeRequest 是 POST /api/mobile/revoke 的可选请求体：
// 不传（或空 body）= 撤销全部移动会话；传 sessionId = 只撤那一条。
type mobileRevokeRequest struct {
	SessionID string `json:"sessionId"`
}

// handleMobileSessions 处理 GET /api/mobile/sessions：桌面查看当前移动会话（不含 token）。
func (ma *mobileAuth) handleMobileSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !ma.srv.RequireDesktopIdentity(w, r) {
		return
	}
	now := ma.srv.CurTime()
	ma.mu.Lock()
	ma.pruneLocked(now)
	items := make([]map[string]any, 0, len(ma.sessions))
	for _, s := range ma.sessions {
		items = append(items, map[string]any{
			"sessionId": s.id, "device": s.device, "model": s.model,
			"deviceName": s.deviceName, "screen": s.screen, "language": s.language, "timezone": s.timezone,
			"userAgent": s.userAgent, "scopes": s.scopes, "createdAt": s.createdAt.Format(mobileTimeLayout),
			"expiresAt":  s.expiresAt.Format(mobileTimeLayout),
			"lastSeenAt": s.lastSeenAt.Format(mobileTimeLayout),
		})
	}
	ma.mu.Unlock()
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleRevoke 处理 POST /api/mobile/revoke：桌面身份撤销移动会话。
func (ma *mobileAuth) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	// 撤销会话同样是敏感操作：必须过完整桌面身份链（与签发配对码同一档）。
	if !ma.srv.RequireDesktopIdentity(w, r) {
		return
	}
	var req mobileRevokeRequest
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mobileMaxBodyBytes))
		if err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "请求体读取失败"))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			// 有 body 就只收 JSON（与 pair 同一套 CSRF 口径；桌面端本身有 cap 头）。
			if !mobileJSONContentType(r) {
				apibase.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]any{
					"error": "json_required",
					"hint":  "撤销请求体必须使用 Content-Type: application/json",
				})
				return
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "请求体不是合法 JSON"))
				return
			}
		}
	}
	revoked, found := ma.revokeSessions(strings.TrimSpace(req.SessionID))
	if req.SessionID != "" && !found {
		apibase.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "session_not_found"})
		return
	}
	ma.audit("mobile_revoked", "desktop", map[string]any{
		"revoked":   revoked,
		"sessionId": req.SessionID,
		"all":       req.SessionID == "",
	})
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
}

// ---- 会话校验 helper（A2 facade 使用） ----

// sessionFromRequest 校验 cookie 里的移动会话。
//
// 恒定时间：逐个会话比 SHA-256 哈希（subtle.ConstantTimeCompare，不因前缀匹配提前
// 返回；会话数量有上限）。过期会话在 pruneLocked 里清掉，撤销是直接删除 —— 两者
// 都是「立即失效」，不存在宽限期。
func (ma *mobileAuth) sessionFromRequest(r *http.Request) (MobileSession, bool) {
	if r == nil {
		return MobileSession{}, false
	}
	cookie, err := r.Cookie(mobileCookieName)
	if err != nil || cookie == nil {
		return MobileSession{}, false
	}
	token := strings.TrimSpace(cookie.Value)
	// 固定长度快速拒绝（256-bit → 64 hex）；长度不对不进入哈希比较。
	if len(token) != mobileSessionTokenBytes*2 {
		return MobileSession{}, false
	}
	gotHash := mobileHash(token)
	now := ma.srv.CurTime()

	ma.mu.Lock()
	defer ma.mu.Unlock()
	ma.pruneLocked(now)
	matched := -1
	for i := range ma.sessions {
		if subtle.ConstantTimeCompare([]byte(ma.sessions[i].hash), []byte(gotHash)) == 1 {
			matched = i
		}
	}
	if matched < 0 {
		return MobileSession{}, false
	}
	rec := ma.sessions[matched]
	if !now.Before(rec.expiresAt) {
		return MobileSession{}, false
	}
	rec.lastSeenAt = now

	return MobileSession{
		ID:        rec.id,
		ExpiresAt: rec.expiresAt,
		Scopes:    append([]string(nil), rec.scopes...),
	}, true
}

// MobileSessionFromContext 取移动 lane 已校验通过的会话（A2 facade 用）。
//
// 只有经 lane 的 URL 才能拿到：直接挂到别处的 handler 拿不到会话，也就不会误把
// 「某个请求头」当授权。
func MobileSessionFromContext(r *http.Request) (MobileSession, bool) {
	if r == nil {
		return MobileSession{}, false
	}
	sess, ok := r.Context().Value(mobileSessionCtxKey{}).(MobileSession)
	return sess, ok
}

// RequireMobileScope 是移动 facade 的 scope 闸门（A2 使用）：会话必须已由 lane
// 校验通过，且带指定 scope，否则写 401/403 并返回 false。
func RequireMobileScope(w http.ResponseWriter, r *http.Request, scope string) (MobileSession, bool) {
	sess, ok := MobileSessionFromContext(r)
	if !ok {
		apibase.WriteJSON(w, http.StatusUnauthorized, map[string]any{
			"error": "unauthorized",
			"hint":  "需要移动会话",
		})
		return MobileSession{}, false
	}
	if !sess.HasScope(scope) {
		apibase.WriteJSON(w, http.StatusForbidden, map[string]any{
			"error": "mobile_scope_denied",
			"hint":  "该移动会话没有执行此操作的权限",
			"scope": scope,
		})
		return MobileSession{}, false
	}
	return sess, true
}

// ---- 配对码/会话状态维护 ----

// issuePairingCode 生成并登记一条一次性配对码（返回明文与记录）。
func (ma *mobileAuth) issuePairingCode() (string, *mobilePairingCode, error) {
	code, err := secureRandomToken(mobilePairingCodeBytes)
	if err != nil {
		return "", nil, err
	}
	now := ma.srv.CurTime()
	rec := &mobilePairingCode{hash: mobileHash(code), expiresAt: now.Add(mobilePairingTTL)}
	ma.mu.Lock()
	defer ma.mu.Unlock()
	ma.pruneLocked(now)
	if len(ma.codes) >= mobileMaxPendingCodes {
		return "", nil, errMobileTooManyPendingCodes
	}
	ma.codes = append(ma.codes, rec)
	return code, rec, nil
}

// consumePairingCode 校验并**消费**一个配对码；命中即删除（一次性，重放必失败）。
//
// 返回新会话记录与 cookie 明文 token（token 只在 Set-Cookie 里出现一次）。
// 失败时统一返回 ok=false —— 过期/错码/随机源故障对外不可区分。
func (ma *mobileAuth) consumePairingCode(code string) (*mobileSessionRecord, string, bool) {
	gotHash := mobileHash(code)
	now := ma.srv.CurTime()
	ma.mu.Lock()
	defer ma.mu.Unlock()
	ma.pruneLocked(now)
	matched := -1
	for i := range ma.codes {
		// 恒定时间比较：不因前缀相同提前退出（待消费码有上限）。
		if subtle.ConstantTimeCompare([]byte(ma.codes[i].hash), []byte(gotHash)) == 1 {
			matched = i
		}
	}
	if matched < 0 {
		return nil, "", false
	}
	// 一次性：先删码（即使后续签发 token 失败也不允许重放）。
	ma.codes = append(ma.codes[:matched], ma.codes[matched+1:]...)

	token, err := secureRandomToken(mobileSessionTokenBytes)
	if err != nil {
		log.Printf("警告：移动会话 token 生成失败（配对码已作废，请重新签发）：%v", err)
		return nil, "", false
	}
	sess := &mobileSessionRecord{
		id:        "ms-" + core.NewID(12),
		hash:      mobileHash(token),
		createdAt: now,
		expiresAt: now.Add(mobileSessionTTL),
		scopes:    mobileSessionScopes(),
	}
	// 会话上限：prune 已清过期；仍满时回收最旧的一条（重新配对即可）。
	if len(ma.sessions) >= mobileMaxSessions {
		ma.sessions = append(ma.sessions[:0], ma.sessions[1:]...)
	}
	ma.sessions = append(ma.sessions, sess)
	return sess, token, true
}

// revokeSessions 撤销会话：sessionID 为空 = 全部；返回撤销条数与是否找到目标。
func (ma *mobileAuth) revokeSessions(sessionID string) (int, bool) {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	ma.pruneLocked(ma.srv.CurTime())
	if sessionID == "" {
		n := len(ma.sessions)
		ma.sessions = nil
		return n, true
	}
	for i := range ma.sessions {
		if ma.sessions[i].id == sessionID {
			ma.sessions = append(ma.sessions[:i], ma.sessions[i+1:]...)
			return 1, true
		}
	}
	return 0, false
}

// pruneLocked 清掉过期的配对码与会话（调用方持 ma.mu）。
func (ma *mobileAuth) pruneLocked(now time.Time) {
	keptCodes := ma.codes[:0]
	for _, c := range ma.codes {
		if now.Before(c.expiresAt) {
			keptCodes = append(keptCodes, c)
		}
	}
	ma.codes = keptCodes

	keptSessions := ma.sessions[:0]
	for _, s := range ma.sessions {
		if now.Before(s.expiresAt) {
			keptSessions = append(keptSessions, s)
		}
	}
	ma.sessions = keptSessions
}

// ---- 配对失败限流 ----

// mobileFailureKey 是限流桶的描述：key 与阈值。
type mobileFailureKey struct {
	key string
	max int
}

// mobileFailureKeys 返回一次配对尝试命中的三个桶：全局 + Host 维度 + 配对码维度。
//
// 经 Tailscale Serve 反代后所有来源的 RemoteAddr 都是 127.0.0.1，按 IP 分桶没有意义；
// 这三个维度分别覆盖「从任何入口猛试」「同一入口反复试」「盯着同一个码试」。
// 码可能格式非法：非法码统一落一个固定桶（不给「乱码不计数」的口子）。
func mobileFailureKeys(r *http.Request, code string) []mobileFailureKey {
	codeKey := "code:malformed"
	if len(code) >= 16 {
		codeKey = "code:" + mobileHash(code)[:16]
	}
	return []mobileFailureKey{
		{key: "global", max: mobilePairGlobalFailureMax},
		{key: "host:" + mobileAuditHost(r), max: mobilePairHostFailureMax},
		{key: codeKey, max: mobilePairCodeFailureMax},
	}
}

// pairLimited 判断当前尝试是否已触发限流；返回建议的 Retry-After 秒数。
func (ma *mobileAuth) pairLimited(r *http.Request, code string) (int, bool) {
	now := ma.srv.CurTime()
	keys := mobileFailureKeys(r, code)
	ma.failsMu.Lock()
	defer ma.failsMu.Unlock()
	ma.pruneFailsLocked(now)
	for _, k := range keys {
		st, ok := ma.fails[k.key]
		if !ok || !now.Before(st.resetAt) {
			continue
		}
		if st.count >= k.max {
			sec := int(st.resetAt.Sub(now) / time.Second)
			if sec < 1 {
				sec = 1
			}
			return sec, true
		}
	}
	return 0, false
}

// recordPairFailure 记一次配对失败（三个桶同时加）。
func (ma *mobileAuth) recordPairFailure(r *http.Request, code string) {
	now := ma.srv.CurTime()
	keys := mobileFailureKeys(r, code)
	ma.failsMu.Lock()
	defer ma.failsMu.Unlock()
	if ma.fails == nil {
		ma.fails = map[string]mobileFailureEntry{}
	}
	ma.pruneFailsLocked(now)
	for _, k := range keys {
		st := ma.fails[k.key]
		if !now.Before(st.resetAt) {
			st = mobileFailureEntry{resetAt: now.Add(mobilePairFailureWindow)}
		}
		st.count++
		ma.fails[k.key] = st
	}
	// 软上限：伪造 Host/乱码可能撑大 map；只淘汰最旧桶，不动全局桶（避免并发刷表把限流清零）。
	if len(ma.fails) > mobileFailureMapMax {
		ma.trimFailsLocked()
	}
}

// trimFailsLocked 在超上限时淘汰最早重置的桶，保留 global（调用方持 ma.failsMu）。
func (ma *mobileAuth) trimFailsLocked() {
	type item struct {
		key string
		at  time.Time
	}
	items := make([]item, 0, len(ma.fails))
	for k, st := range ma.fails {
		if k == "global" {
			continue
		}
		items = append(items, item{key: k, at: st.resetAt})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	remove := len(ma.fails) - mobileFailureMapMax
	for i := 0; i < remove && i < len(items); i++ {
		delete(ma.fails, items[i].key)
	}
}

// clearPairFailures 清掉本次成功尝试对应的失败计数（配对成功时调用）。
func (ma *mobileAuth) clearPairFailures(r *http.Request, code string) {
	keys := mobileFailureKeys(r, code)
	ma.failsMu.Lock()
	defer ma.failsMu.Unlock()
	for _, k := range keys {
		delete(ma.fails, k.key)
	}
}

// pruneFailsLocked 清掉过窗的失败计数（调用方持 ma.failsMu）。
func (ma *mobileAuth) pruneFailsLocked(now time.Time) {
	for k, st := range ma.fails {
		if !now.Before(st.resetAt) {
			delete(ma.fails, k)
		}
	}
}

// ---- cookie ----

// setSessionCookie 下发移动会话 cookie：HttpOnly + Secure + SameSite=Strict。
func (ma *mobileAuth) setSessionCookie(w http.ResponseWriter, token string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     mobileCookieName,
		Value:    token,
		Path:     mobileCookiePath,
		Expires:  expiresAt,
		MaxAge:   int(mobileSessionTTL / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

// clearSessionCookie 清掉浏览器里失效的移动会话 cookie（401 时顺手清理）。
func (ma *mobileAuth) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     mobileCookieName,
		Value:    "",
		Path:     mobileCookiePath,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0).UTC(),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

// ---- 请求/路径判定 tooling ----

// isMobileUIPath 判断手机静态壳路径（配对页本身，不需要会话）。
func isMobileUIPath(path string) bool {
	return path == "/m" || strings.HasPrefix(path, "/m/")
}

// isMobileAuthPath 判断移动 lane 里「自己授权」的三个接口：
//   - pairing/revoke：桌面身份链（capability + 进程 pin）；
//   - pair：一次性配对码（JSON-only + 失败限流）。
func isMobileAuthPath(path string) bool {
	switch path {
	case MobilePairingPath, MobilePairPath, MobileRevokePath, MobileSessionsPath,
		MobileQRCodePath, MobileQRClaimPath, MobileQRStatusPath, MobileQRPendingPath, MobileQRConfirmPath:
		return true
	}
	return false
}

// isMobileReadMethod 判断移动写接口的 CSRF 头要求是否适用（读方法豁免）。
func isMobileReadMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// mobileWriteHeaderOK 判断请求是否带了移动写接口要求的自定义头。
func mobileWriteHeaderOK(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get(HeaderMobileClient)) == MobileClientValue
}

// mobileJSONContentType 判断请求是否声明 JSON（配对/撤销只收 JSON，挡跨站表单）。
func mobileJSONContentType(r *http.Request) bool {
	raw := strings.TrimSpace(r.Header.Get("Content-Type"))
	if raw == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "application/json")
}

// decodeMobileJSON 解码请求体：大小上限 + 拒绝未知字段 + 拒绝尾随内容。
func decodeMobileJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("请求体为空")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, mobileMaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("请求体含多余内容")
	}
	return nil
}

// ---- Host / Origin ----

// mobileHostAllowed 校验移动 lane 的 Host 头。
//
// 规则（白名单）：
//   - 本机回环（127.0.0.1 / ::1 / localhost）一律放行：桌面端本机调用配对接口、
//     本机测试都用它；
//   - 其余只接受 ARBITER_MOBILE_HOSTS 里配置的 tailnet 主机名。
//
// 端口不参与判断：Tailscale Serve 固定 443 终止 TLS 再反代到本机回环端口。
func mobileHostAllowed(hostport string) bool {
	name, _ := mobileSplitHost(hostport)
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	if name == "" {
		return false
	}
	if strings.EqualFold(name, "localhost") {
		return true
	}
	if ip := net.ParseIP(name); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, allowed := range mobileAllowedHosts() {
		if allowed == name {
			return true
		}
	}
	return false
}

// mobileAllowedHosts 解析 ARBITER_MOBILE_HOSTS（逗号分隔；容忍 URL 写法与端口）。
func mobileAllowedHosts() []string {
	raw := strings.TrimSpace(os.Getenv(EnvMobileHosts))
	if raw == "" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		entry := strings.ToLower(strings.TrimSpace(part))
		entry = strings.TrimPrefix(entry, "https://")
		entry = strings.TrimPrefix(entry, "http://")
		entry = strings.TrimSuffix(entry, "/")
		if entry == "" {
			continue
		}
		name, _ := mobileSplitHost(entry)
		name = strings.TrimSuffix(strings.TrimSpace(name), ".")
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// mobileOriginAllowed 校验 Origin：带了就必须与请求 Host 同源。
//
//   - 不带 Origin：命令行/桌面端/同源导航可以不带，放行；
//   - "null"：file:// / sandbox iframe 的 Origin，拒绝；
//   - 非本机 host（tailnet）：必须是 https 同源 —— Serve 终止 TLS，http 说明链路
//     被降级/被伪造；
//   - 本机 host：http/https 都接受（本机开发/测试跑 http）。
//
// 不读 X-Forwarded-*：那些头可以被请求方伪造（SPEC 7）。
func mobileOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) {
		return false
	}
	if mobileHostIsLoopback(r.Host) {
		return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
	}
	return strings.EqualFold(u.Scheme, "https")
}

// mobileHostIsLoopback 判断 Host 是否本机回环（用于 Origin scheme 规则）。
func mobileHostIsLoopback(hostport string) bool {
	name, _ := mobileSplitHost(hostport)
	name = strings.TrimSpace(name)
	if strings.EqualFold(name, "localhost") {
		return true
	}
	ip := net.ParseIP(name)
	return ip != nil && ip.IsLoopback()
}

// mobileSplitHost 拆 "主机:端口"（允许没有端口/IPv6 字面量）。
func mobileSplitHost(hostport string) (name, port string) {
	h := strings.TrimSpace(hostport)
	if host, p, err := net.SplitHostPort(h); err == nil {
		return strings.Trim(host, "[]"), p
	}
	return strings.Trim(h, "[]"), ""
}

// mobileAuditHost 取审计/限流分桶用的 Host 名（去端口、小写；不参与授权）。
func mobileAuditHost(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	name, _ := mobileSplitHost(r.Host)
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "unknown"
	}
	return name
}

// ---- 配对码编解码 ----

// normalizeMobilePairingCode 归一化手输配对码：去空白/短横线、转小写。
//
// 手机手输时容易带上空格或按 4 位分组输入，这里容忍这两种格式；除此之外不做
// 任何"纠错"（不能把错码纠正成有效码）。
func normalizeMobilePairingCode(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	replacer := strings.NewReplacer("-", "", " ", "", "\t", "", "\n", "", "\r", "")
	return replacer.Replace(s)
}

// validMobilePairingCode 判断归一化后的码是否可能是我们签发的（64 hex）。
func validMobilePairingCode(code string) bool {
	if len(code) != mobilePairingCodeBytes*2 {
		return false
	}
	_, err := hex.DecodeString(code)
	return err == nil
}

// ---- 随机/哈希 ----

// secureRandomToken 生成 n 字节随机凭证并返回 hex 字符串（2n 字符）。
//
// 随机源失败必须 fail-closed（返回错误）：配对码/会话都是安全凭证，不能像局域网
// 令牌那样退化成时间戳派生 —— 那等于把「随机」换成「可预测」。
func secureRandomToken(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// mobileHash 返回字符串的 SHA-256 hex（配对码/会话 token 服务端只存这个）。
func mobileHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
