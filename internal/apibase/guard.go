package apibase

// T22 加固第一轮：强制终止的「功能开关 + 密码保护 + 短时授权令牌」。
//
// 威胁模型（详见 docs/PRIORITY.md）：
//   - 强制终止是破坏性操作（杀一整棵进程树），不能由任意本机程序自行发起；
//   - 因此它有三道闸：总开关（默认关）→ 密码换来的短时令牌 → 每次请求 confirm=true；
//   - 密码只在用户自己的桌面界面里输入，哈希存 <数据目录>\force-kill-auth.json
//     （PBKDF2-HMAC-SHA256，随机盐，ACL 收紧；明文密码与哈希都不进日志/state/响应）。
//
// 凭据文件格式：
//
//	{"version":1,"salt":"<base64 16B>","iter":200000,"hash":"<base64 32B>","createdAt":"..."}
//
// 失败限流：同一来源（RemoteAddr 的 IP）连续失败 5 次 → 锁定 60 秒（内存计数，
// 服务重启即重置；只为挡住在线爆破，不承担持久化职责）。

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// ForceKillAuthFileName 是密码哈希文件名（相对数据目录）。
	ForceKillAuthFileName = "force-kill-auth.json"

	// 密码策略：长度按 Unicode 字符数计（中文密码也能用），不强制复杂度
	// （NIST 8.1.3 不建议强制组合规则；长度是主要强度来源）。
	ForceKillPasswordMinLen = 8
	ForceKillPasswordMaxLen = 128

	// forceKillPBKDF2Iter 是 PBKDF2 迭代次数：20 万次 ≈ 几十毫秒，挡住离线爆破。
	forceKillPBKDF2Iter = 200000
	forceKillSaltBytes  = 16
	forceKillKeyBytes   = 32

	// 失败限流：连续 8 次 → 锁 90 秒。
	//
	// T22 加固第二轮复审 C：回环单来源可被任意本机程序刷错密码持续锁定用户
	// （原 5 次/60s 更容易被刷）。缓解：
	//   - 阈值放宽到 8 次、窗口 90s（刷锁成本更高、影响时间更短）；
	//   - **只有 /api/preempt/auth 计数并受锁定影响**；guard 管理端点（启用/关闭/改密码）
	//     既不查锁定也不计失败 —— 否则本机程序刷错密码就能把用户挡在「关掉强杀」外面，
	//     而管理端点本身要带 cap + 桌面身份，攻击面更小。
	GuardMaxFailures = 8
	GuardLockWindow  = 90 * time.Second
	// guardFailMapMax 是失败计数表的软上限（防止大量伪造来源把内存撑爆）。
	guardFailMapMax = 1024

	// PreemptTokenTTL 是 /api/preempt/auth 签发令牌的默认有效期。
	PreemptTokenTTL = 5 * time.Minute
	// preemptTokenNonceBytes 是令牌 nonce 随机字节数（16B → 32 hex）。
	preemptTokenNonceBytes = 16
	// preemptTokenMapMax 是内存令牌表上限：超了先清过期项，仍超就整表清空
	// （丢掉已发令牌只影响本次操作，不扩大攻击面）。
	preemptTokenMapMax = 2048

	// LeaseReportTokenBytes 是 per-lease 上报令牌的随机字节数（32B → 64 hex）。
	LeaseReportTokenBytes = 32
	// reportTokenMapMax 是上报令牌索引上限：超了先清过期项。
	reportTokenMapMax = 8192
)

// GuardError 是 guard 操作的业务错误：handler 据 Code 映射 HTTP 状态码/错误码。
//
// **绝不**把密码/哈希放进来：Detail 是给人看的说明，也不含任何秘密。
type GuardError struct {
	Code          string // not_configured / bad_password / preempt_locked / weak_password / internal_error
	Detail        string
	LockedSeconds int
}

func (e *GuardError) Error() string { return e.Detail }

// 常用 guard 错误码（与 docs/API-v1.md 一致）。
const (
	GuardCodeNotConfigured = "not_configured"
	GuardCodeBadPassword   = "bad_password"
	GuardCodeLocked        = "preempt_locked"
	GuardCodeWeakPassword  = "weak_password"
	GuardCodeInternal      = "internal_error"
)

// guardFailState 是某个来源的连续失败计数/锁定状态。
type guardFailState struct {
	count     int
	lockUntil time.Time
}

// reportTokenRecord 是「租约 id → 上报令牌 SHA-256」的内存记录。
type reportTokenRecord struct {
	hashHex string
	expires time.Time
}

// forceKillCredential 是 force-kill-auth.json 的结构。
//
// 只存盐 + 迭代次数 + 哈希：拿到文件也无法反推密码；文件本身按秘密文件收紧 ACL。
type forceKillCredential struct {
	Version   int       `json:"version"`
	Salt      string    `json:"salt"`
	Iter      int       `json:"iter"`
	Hash      string    `json:"hash"`
	CreatedAt core.Time `json:"createdAt"`
}

// ---------- 路径 ----------

// ForceKillCredentialPath 返回密码哈希文件路径（<数据目录>/force-kill-auth.json）。
func (s *Server) ForceKillCredentialPath() string {
	return filepath.Join(s.dataDir(), ForceKillAuthFileName)
}

// ForceKillConfigured 判断是否已经设置过密码（凭据文件存在且可解析）。
func (s *Server) ForceKillConfigured() bool {
	_, err := s.loadForceKillCredential()
	return err == nil
}

// ---------- 密码哈希（PBKDF2-HMAC-SHA256，标准库实现，不引第三方依赖） ----------

// pbkdf2SHA256 实现 RFC 8018 的 PBKDF2-HMAC-SHA256（单块或多块，标准实现）。
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	const hLen = sha256.Size
	if iter <= 0 || keyLen <= 0 {
		return nil
	}
	blocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, blocks*hLen)
	var idx [4]byte
	for block := 1; block <= blocks; block++ {
		binary.BigEndian.PutUint32(idx[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write(idx[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// validateForceKillPassword 校验密码策略（长度 8..128 个字符）。
func validateForceKillPassword(password string) error {
	n := utf8.RuneCountInString(password)
	if n < ForceKillPasswordMinLen || n > ForceKillPasswordMaxLen {
		return &GuardError{
			Code:   GuardCodeWeakPassword,
			Detail: fmt.Sprintf("密码长度必须在 %d..%d 个字符之间", ForceKillPasswordMinLen, ForceKillPasswordMaxLen),
		}
	}
	return nil
}

// hashForceKillPassword 用给定盐/迭代次数算哈希。
func hashForceKillPassword(password string, salt []byte, iter int) []byte {
	return pbkdf2SHA256([]byte(password), salt, iter, forceKillKeyBytes)
}

// loadForceKillCredential 读取并解析凭据文件；不存在/损坏返回 error。
func (s *Server) loadForceKillCredential() (*forceKillCredential, error) {
	path := s.ForceKillCredentialPath()
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：ForceKillCredentialPath() = 服务数据目录 + 常量 force-kill-auth.json，非请求输入
	if err != nil {
		return nil, err
	}
	var cred forceKillCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("凭据文件格式不对：%w", err)
	}
	if cred.Version != 1 {
		return nil, fmt.Errorf("凭据文件版本不支持：%d", cred.Version)
	}
	salt, err := base64.StdEncoding.DecodeString(cred.Salt)
	if err != nil || len(salt) < 8 {
		return nil, errors.New("凭据文件盐无效")
	}
	hash, err := base64.StdEncoding.DecodeString(cred.Hash)
	if err != nil || len(hash) == 0 {
		return nil, errors.New("凭据文件哈希无效")
	}
	if cred.Iter < 10000 {
		return nil, errors.New("凭据文件迭代次数过低")
	}
	return &cred, nil
}

// SetForceKillPassword 设置/重置强制终止密码（写盘 + 收紧 ACL + 撤销已发令牌）。
//
// 只做密码本身：开关状态由调用方随同写入 settings。错误返回 *GuardError。
func (s *Server) SetForceKillPassword(password string) error {
	if err := validateForceKillPassword(password); err != nil {
		return err
	}
	salt := make([]byte, forceKillSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return &GuardError{Code: GuardCodeInternal, Detail: "生成随机盐失败：" + err.Error()}
	}
	hash := hashForceKillPassword(password, salt, forceKillPBKDF2Iter)
	cred := forceKillCredential{
		Version:   1,
		Salt:      base64.StdEncoding.EncodeToString(salt),
		Iter:      forceKillPBKDF2Iter,
		Hash:      base64.StdEncoding.EncodeToString(hash),
		CreatedAt: core.TimeOf(s.CurTime()),
	}
	raw, err := json.MarshalIndent(cred, "", "  ")
	if err != nil {
		return &GuardError{Code: GuardCodeInternal, Detail: "序列化凭据失败：" + err.Error()}
	}
	path := s.ForceKillCredentialPath()
	if err := os.MkdirAll(s.dataDir(), 0o750); err != nil {
		return &GuardError{Code: GuardCodeInternal, Detail: "建数据目录失败：" + err.Error()}
	}
	if err := WriteFileAtomic(path, append(raw, '\n')); err != nil {
		return &GuardError{Code: GuardCodeInternal, Detail: "写凭据文件失败：" + err.Error()}
	}
	// 与局域网令牌同款 ACL（SYSTEM/Administrators F + Users R + 当前用户 R）：
	// 收紧失败不拦设置（密码已经可用），只记一行日志、绝不打印哈希。
	if err := hardenSecretFile(path); err != nil {
		log.Printf("警告：收紧强制终止凭据文件 ACL 失败（不影响密码功能）：%s：%v", path, err)
	}
	// 改密码后旧令牌立即作废：否则密码换了、旧会话还能继续强杀。
	s.RevokePreemptTokens()
	return nil
}

// VerifyForceKillPassword 校验密码（**auth 端点语义**：查锁定 + 失败计数）。
//
// 返回 nil = 密码正确（并清掉该来源的失败计数）；返回 *GuardError：
//   - preempt_locked：该来源已被锁定（LockedSeconds 为剩余秒数）；
//   - bad_password：密码不对（本次失败已计数）；
//   - not_configured：还没设置过密码。
//
// 只有换取强杀令牌的 /api/preempt/auth 用这个版本：锁定是为了挡住在线爆破令牌。
func (s *Server) VerifyForceKillPassword(source, password string) error {
	return s.verifyForceKillPassword(source, password, true)
}

// VerifyForceKillPasswordForManagement 校验密码（**guard 管理端点语义**：不查锁定、不计数）。
//
// 复审 C：启用/关闭/改密码这类管理操作必须始终可用 —— 不能因为 auth 端点被刷锁
// 就把用户挡在「关闭强制终止 / 修改密码」外面。管理端点本身要求桌面身份，
// 攻击者没有密码也走不到这里；这里只做纯密码校验，不碰限流状态。
func (s *Server) VerifyForceKillPasswordForManagement(source, password string) error {
	return s.verifyForceKillPassword(source, password, false)
}

// verifyForceKillPassword 是两种语义的共同实现；counted=false 时跳过锁定检查与失败计数。
func (s *Server) verifyForceKillPassword(source, password string, counted bool) error {
	now := s.CurTime()
	if counted {
		if remain := s.guardLockedRemaining(source, now); remain > 0 {
			return &GuardError{Code: GuardCodeLocked, Detail: fmt.Sprintf("密码错误次数过多，请 %d 秒后再试", remain), LockedSeconds: remain}
		}
	}
	cred, err := s.loadForceKillCredential()
	if err != nil {
		if os.IsNotExist(err) {
			return &GuardError{Code: GuardCodeNotConfigured, Detail: "还没有设置强制终止密码"}
		}
		return &GuardError{Code: GuardCodeInternal, Detail: "读取凭据文件失败：" + err.Error()}
	}
	salt, err := base64.StdEncoding.DecodeString(cred.Salt)
	if err != nil {
		return &GuardError{Code: GuardCodeInternal, Detail: "凭据文件盐无效"}
	}
	want, err := base64.StdEncoding.DecodeString(cred.Hash)
	if err != nil {
		return &GuardError{Code: GuardCodeInternal, Detail: "凭据文件哈希无效"}
	}
	got := hashForceKillPassword(password, salt, cred.Iter)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		if !counted {
			// 管理端点不计失败、不触发锁定：返回普通 bad_password 即可。
			return &GuardError{Code: GuardCodeBadPassword, Detail: "密码错误"}
		}
		// 记录失败并返回剩余锁定时间（达到阈值时立刻进入锁定）。
		remain := s.recordGuardFailure(source, now)
		detail := "密码错误"
		if remain > 0 {
			detail = fmt.Sprintf("密码错误次数过多，已锁定 %d 秒", remain)
		}
		return &GuardError{Code: GuardCodeBadPassword, Detail: detail, LockedSeconds: remain}
	}
	if counted {
		s.resetGuardFailures(source)
	}
	return nil
}

// ---------- 失败限流（内存，按来源 IP） ----------

// guardLockedRemaining 返回来源剩余锁定秒数（0 = 未锁定）；顺带清理已经过期很久的项。
func (s *Server) guardLockedRemaining(source string, now time.Time) int {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	key := guardSourceKey(source)
	st, ok := s.guardFails[key]
	if !ok {
		return 0
	}
	// lockUntil 为零 = 只有失败计数、还没触发锁定：计数必须保留到下一次失败
	// 或密码正确时清零（「连续失败 5 次」是跨多次请求累计的）。
	if st.lockUntil.IsZero() {
		return 0
	}
	if now.Before(st.lockUntil) {
		remain := int(st.lockUntil.Sub(now).Round(time.Second) / time.Second)
		if remain < 1 {
			remain = 1
		}
		return remain
	}
	// 锁定已过：再留一个窗口用于排障，之后整条清掉（计数也清零）。
	if now.Sub(st.lockUntil) > GuardLockWindow {
		delete(s.guardFails, key)
	}
	return 0
}

// recordGuardFailure 记一次失败；返回锁定剩余秒数（未达到阈值时为 0）。
func (s *Server) recordGuardFailure(source string, now time.Time) int {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.guardFails == nil {
		s.guardFails = map[string]guardFailState{}
	}
	key := guardSourceKey(source)
	st, ok := s.guardFails[key]
	if !ok {
		if len(s.guardFails) >= guardFailMapMax {
			// 表满：先清已过期项；仍满就整表清空（丢掉限流状态不扩大攻击面）。
			for k, v := range s.guardFails {
				if !v.lockUntil.IsZero() && now.After(v.lockUntil) {
					delete(s.guardFails, k)
				}
			}
			if len(s.guardFails) >= guardFailMapMax {
				s.guardFails = map[string]guardFailState{}
			}
		}
		st = guardFailState{}
	}
	st.count++
	if st.count >= GuardMaxFailures {
		st.lockUntil = now.Add(GuardLockWindow)
		st.count = 0
	}
	s.guardFails[key] = st
	if now.Before(st.lockUntil) {
		return int(st.lockUntil.Sub(now).Round(time.Second) / time.Second)
	}
	return 0
}

// resetGuardFailures 密码正确后清掉该来源的失败计数。
func (s *Server) resetGuardFailures(source string) {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.guardFails == nil {
		return
	}
	delete(s.guardFails, guardSourceKey(source))
}

// guardSourceKey 把 RemoteAddr 归一成来源标识（IP；解析不出来就用原串）。
func guardSourceKey(remoteAddr string) string {
	host := strings.TrimSpace(remoteAddr)
	if h, _ := splitHostPortLoose(host); h != "" {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return "unknown"
	}
	return strings.ToLower(host)
}

// ---------- 短时 preempt 授权令牌（HMAC + 内存 nonce 表） ----------

// preemptTokenSecretLocked 返回（必要时生成）进程级 HMAC 密钥。
func (s *Server) preemptTokenSecretLocked() []byte {
	if len(s.preemptSecret) == 0 {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			// 随机源故障：用时间/PID 派生（只求令牌不可预测性别彻底归零）。
			sum := sha256.Sum256([]byte(fmt.Sprintf("preempt-%d-%d", s.CurTime().UnixNano(), os.Getpid())))
			buf = sum[:]
		}
		s.preemptSecret = buf
	}
	return s.preemptSecret
}

// IssuePreemptToken 签发一枚短时授权令牌（默认 5 分钟）。
//
// 令牌格式：<nonce hex>.<expires unix>.<hmac hex>；HMAC-SHA256(secret, nonce|expires)。
// 服务端同时把 nonce 记进内存表：重启/改密码即全部失效。
func (s *Server) IssuePreemptToken() (string, time.Time) {
	now := s.CurTime()
	// 截断到秒：令牌里的过期时间只精确到秒，内存表必须存同一个精确度，
	// 否则校验时 time.Equal 会因亚秒差异永远不相等（真机踩过：单测假时钟是整秒，
	// 测试绿、真实时间.Now() 带纳秒 → 令牌永远无效）。
	expires := now.Add(PreemptTokenTTL).Truncate(time.Second)
	nonce := randomHex(preemptTokenNonceBytes)
	mac := hmac.New(sha256.New, s.preemptTokenSecretLocked())
	mac.Write([]byte(nonce + "|" + strconv.FormatInt(expires.Unix(), 10)))
	sig := hex.EncodeToString(mac.Sum(nil))
	token := nonce + "." + strconv.FormatInt(expires.Unix(), 10) + "." + sig

	s.guardMu.Lock()
	if s.preemptTokens == nil {
		s.preemptTokens = map[string]time.Time{}
	}
	if len(s.preemptTokens) >= preemptTokenMapMax {
		for n, exp := range s.preemptTokens {
			if now.After(exp) {
				delete(s.preemptTokens, n)
			}
		}
		if len(s.preemptTokens) >= preemptTokenMapMax {
			s.preemptTokens = map[string]time.Time{}
		}
	}
	s.preemptTokens[nonce] = expires
	s.guardMu.Unlock()
	return token, expires
}

// ValidatePreemptToken 校验令牌（签名 + 内存表 + 未过期），恒定时间比较签名。
func (s *Server) ValidatePreemptToken(token string) bool {
	token = strings.TrimSpace(token)
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	nonce, expStr, sig := parts[0], parts[1], parts[2]
	if len(nonce) != preemptTokenNonceBytes*2 {
		return false
	}
	expUnix, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return false
	}
	now := s.CurTime()
	if now.Unix() >= expUnix {
		return false
	}
	s.guardMu.Lock()
	exp, ok := s.preemptTokens[nonce]
	s.guardMu.Unlock()
	// 只比秒级时间戳（令牌里只存到秒；内存表也截断到秒）。
	if !ok || exp.Unix() != expUnix {
		return false
	}
	mac := hmac.New(sha256.New, s.preemptTokenSecretLocked())
	mac.Write([]byte(nonce + "|" + expStr))
	want := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1
}

// RevokePreemptTokens 撤销全部已签发的短时令牌（改密码/关闭开关时调用）。
func (s *Server) RevokePreemptTokens() {
	s.guardMu.Lock()
	s.preemptTokens = nil
	s.preemptSecret = nil // 顺带轮换 HMAC 密钥
	s.guardMu.Unlock()
}

// ---------- per-lease 上报令牌（服务端只存 SHA-256） ----------

// IssueLeaseReportToken 为租约生成上报令牌：返回明文（只此一次）并记下哈希。
func (s *Server) IssueLeaseReportToken(leaseID string, expires time.Time) string {
	token := randomHex(LeaseReportTokenBytes)
	sum := sha256.Sum256([]byte(token))
	s.reportTokMu.Lock()
	if s.reportTokenHashes == nil {
		s.reportTokenHashes = map[string]reportTokenRecord{}
	}
	now := s.CurTime()
	if len(s.reportTokenHashes) >= reportTokenMapMax {
		for id, rec := range s.reportTokenHashes {
			if now.After(rec.expires) {
				delete(s.reportTokenHashes, id)
			}
		}
		if len(s.reportTokenHashes) >= reportTokenMapMax {
			s.reportTokenHashes = map[string]reportTokenRecord{}
		}
	}
	s.reportTokenHashes[leaseID] = reportTokenRecord{hashHex: hex.EncodeToString(sum[:]), expires: expires}
	s.reportTokMu.Unlock()
	return token
}

// LeaseReportTokenHash 返回租约上报令牌的哈希（hex）；没有则空串。
//
// 用于把哈希挂到租约对象上（Lease.ReportTokenHash 是 json:"-"，不序列化）。
func (s *Server) LeaseReportTokenHash(leaseID string) string {
	s.reportTokMu.Lock()
	defer s.reportTokMu.Unlock()
	rec, ok := s.reportTokenHashes[leaseID]
	if !ok || s.CurTime().After(rec.expires) {
		return ""
	}
	return rec.hashHex
}

// ValidateLeaseReportToken 恒定时间比较「令牌 SHA-256」与租约上记录的哈希。
func (s *Server) ValidateLeaseReportToken(leaseID, token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	got := hex.EncodeToString(sum[:])
	want := s.LeaseReportTokenHash(leaseID)
	if want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// ForgetLeaseReportToken 删除租约的上报令牌（释放/强杀后调用）。
func (s *Server) ForgetLeaseReportToken(leaseID string) {
	s.reportTokMu.Lock()
	delete(s.reportTokenHashes, leaseID)
	s.reportTokMu.Unlock()
}

// RequestHolderPID 从请求来源反查调用方 PID；未注入反查器或反查失败返回 0。
func (s *Server) RequestHolderPID(remoteAddr string) int {
	if s.HolderPIDLookup == nil {
		return 0
	}
	pid := s.HolderPIDLookup(remoteAddr)
	if pid <= 0 {
		return 0
	}
	return pid
}

// PreemptLockedRemaining 返回某来源剩余锁定秒数（0 = 未锁定）；API 层用于 429。
func (s *Server) PreemptLockedRemaining(remoteAddr string) int {
	return s.guardLockedRemaining(guardSourceKey(remoteAddr), s.CurTime())
}

// GuardSourceForAudit 返回可写进审计的来源标识（IP；失败请求只记来源不记内容）。
func GuardSourceForAudit(remoteAddr string) string {
	return guardSourceKey(remoteAddr)
}

// randomHex 用 crypto/rand 生成 n 字节的 hex 串；随机源失败时用时间/PID 派生兜底。
func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d-%d-%d", time.Now().UnixNano(), os.Getpid(), nBytes)))
		buf = sum[:]
	}
	return hex.EncodeToString(buf)
}
