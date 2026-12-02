package apibase

// T22 加固第一轮：强制终止密码/PBKDF2/限流/短时令牌/capability 的单元测试。
//
// 重点钉住：
//   - PBKDF2-HMAC-SHA256 与标准测试向量一致（标准库手写实现不能算错）；
//   - 凭据文件里只有盐+哈希，没有明文密码；改密码后旧令牌全部失效；
//   - 连续 8 次密码错误锁 90 秒（只对 auth 计数），解锁后正确密码可用；
//   - capability 一个进程内稳定、重启轮换、文件内容与内存一致、恒定时间比较；
//   - per-lease 上报令牌只存哈希、释放后立即失效。

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestPBKDF2SHA256Vectors 用公开测试向量验证 PBKDF2-HMAC-SHA256 实现正确。
//
// 向量来源：RFC 7914 附录 / 常见 PBKDF2-HMAC-SHA256 测试集
// （password / salt / c=1 与 c=4096 两档，keyLen=32）。
func TestPBKDF2SHA256Vectors(t *testing.T) {
	cases := []struct {
		password, salt string
		iter           int
		want           string
	}{
		{"password", "salt", 1, "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b"},
		{"password", "salt", 4096, "c5e478d59288c841aa530db6845c4c8d962893a001ce4e11a4963873aa98134a"},
		{"passwordPASSWORDpassword", "saltSALTsaltSALTsaltSALTsaltSALTsalt", 4096,
			"348c89dbcbd32b2f32d814b8116e84cf2b17347ebc1800181c4e2a1fb8dd53e1"},
	}
	for _, c := range cases {
		got := hex.EncodeToString(pbkdf2SHA256([]byte(c.password), []byte(c.salt), c.iter, 32))
		if got != c.want {
			t.Fatalf("PBKDF2(%q,%q,%d) = %s，期望 %s", c.password, c.salt, c.iter, got, c.want)
		}
	}
}

// TestForceKillPasswordCredentialFile：设置密码后文件只含盐+哈希，没有明文；
// 正确密码能验证通过，错误密码不能。
func TestForceKillPasswordCredentialFile(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	const password = "correct horse battery"
	if s.ForceKillConfigured() {
		t.Fatalf("新数据目录不应已配置密码")
	}
	if err := s.SetForceKillPassword(password); err != nil {
		t.Fatalf("设置密码失败：%v", err)
	}
	if !s.ForceKillConfigured() {
		t.Fatalf("设置后应视为已配置")
	}
	raw, err := os.ReadFile(s.ForceKillCredentialPath())
	if err != nil {
		t.Fatalf("读凭据文件失败：%v", err)
	}
	if strings.Contains(string(raw), password) {
		t.Fatalf("凭据文件绝不能出现明文密码：%s", raw)
	}
	var cred forceKillCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		t.Fatalf("凭据文件不是合法 JSON：%v", err)
	}
	if cred.Version != 1 || cred.Iter < 100000 || cred.Salt == "" || cred.Hash == "" || cred.CreatedAt.Std().IsZero() {
		t.Fatalf("凭据文件字段不完整：%+v", cred)
	}
	if err := s.VerifyForceKillPassword("127.0.0.1:1", password); err != nil {
		t.Fatalf("正确密码应通过：%v", err)
	}
	if err := s.VerifyForceKillPassword("127.0.0.1:1", "wrong-password"); err == nil {
		t.Fatalf("错误密码必须失败")
	}
}

// TestForceKillPasswordPolicy：密码长度 8..128 个字符。
func TestForceKillPasswordPolicy(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	for _, weak := range []string{"", "1234567", strings.Repeat("a", 129)} {
		err := s.SetForceKillPassword(weak)
		var ge *GuardError
		if !asGuardError(err, &ge) || ge.Code != GuardCodeWeakPassword {
			t.Fatalf("密码 %q 应被策略拒绝（weak_password），got %v", weak, err)
		}
	}
	if err := s.SetForceKillPassword(strings.Repeat("a", 8)); err != nil {
		t.Fatalf("8 字符密码应合法：%v", err)
	}
	if err := s.SetForceKillPassword(strings.Repeat("a", 128)); err != nil {
		t.Fatalf("128 字符密码应合法：%v", err)
	}
}

// asGuardError 是 errors.As 的小包装（避免测试里每处写类型断言）。
func asGuardError(err error, target **GuardError) bool {
	if err == nil {
		return false
	}
	ge, ok := err.(*GuardError)
	if ok {
		*target = ge
	}
	return ok
}

// TestForceKillPasswordRateLimit：连续 8 次错误 → 锁 90 秒（429 口径，只对 auth 计数）；
// 解锁后正确密码可用；成功一次清空失败计数。
func TestForceKillPasswordRateLimit(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	clock := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return clock }
	const password = "correct horse battery"
	if err := s.SetForceKillPassword(password); err != nil {
		t.Fatalf("设置密码失败：%v", err)
	}
	const source = "127.0.0.1:40001"
	for i := 0; i < GuardMaxFailures; i++ {
		err := s.VerifyForceKillPassword(source, "nope")
		var ge *GuardError
		if !asGuardError(err, &ge) || ge.Code != GuardCodeBadPassword {
			t.Fatalf("第 %d 次错误密码应为 bad_password，got %v", i+1, err)
		}
		if i == GuardMaxFailures-1 && ge.LockedSeconds <= 0 {
			t.Fatalf("第 %d 次失败后应立刻进入锁定：%+v", i+1, ge)
		}
	}
	// 锁定期间：即使密码正确也返回 preempt_locked（挡住在线爆破）。
	err := s.VerifyForceKillPassword(source, password)
	var ge *GuardError
	if !asGuardError(err, &ge) || ge.Code != GuardCodeLocked {
		t.Fatalf("锁定期间应返回 preempt_locked，got %v", err)
	}
	if ge.LockedSeconds <= 0 || ge.LockedSeconds > int(GuardLockWindow/time.Second) {
		t.Fatalf("锁定剩余秒数应在 (0,%d]，got %d", int(GuardLockWindow/time.Second), ge.LockedSeconds)
	}
	if remain := s.PreemptLockedRemaining(source); remain <= 0 {
		t.Fatalf("PreemptLockedRemaining 应报告锁定中，got %d", remain)
	}
	// 别的来源（不同 IP）不受影响：限流按来源 IP 计，不按端口。
	if err := s.VerifyForceKillPassword("10.9.8.7:40002", password); err != nil {
		t.Fatalf("其他来源不该被连坐：%v", err)
	}
	// 90 秒后解锁：正确密码通过，计数清零。
	clock = clock.Add(GuardLockWindow + time.Second)
	if err := s.VerifyForceKillPassword(source, password); err != nil {
		t.Fatalf("解锁后正确密码应通过：%v", err)
	}
	if remain := s.PreemptLockedRemaining(source); remain != 0 {
		t.Fatalf("成功后应清零锁定状态，got %d", remain)
	}
}

// TestPreemptTokenLifecycle：令牌签发→校验→过期→撤销；篡改签名无效。
func TestPreemptTokenLifecycle(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	clock := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return clock }
	tok, expires := s.IssuePreemptToken()
	if tok == "" || !expires.After(clock) {
		t.Fatalf("签发令牌失败：%q %v", tok, expires)
	}
	if !s.ValidatePreemptToken(tok) {
		t.Fatalf("刚签发的令牌应有效")
	}

	// 回归：真实 time.Now() 带纳秒时，过期时间必须只按秒比较 ——
	// 令牌里只存 Unix 秒，内存表若保留亚秒会让校验永远失败（真机踩过的 bug）。
	s.Now = time.Now
	tokReal, _ := s.IssuePreemptToken()
	if !s.ValidatePreemptToken(tokReal) {
		t.Fatalf("亚秒时钟下刚签发的令牌也必须有效")
	}
	s.Now = func() time.Time { return clock }

	if s.ValidatePreemptToken("") || s.ValidatePreemptToken("a.b.c") || s.ValidatePreemptToken(tok+"x") {
		t.Fatalf("空/畸形/篡改令牌必须无效")
	}
	// 篡改任意一段都无效。
	parts := strings.Split(tok, ".")
	if s.ValidatePreemptToken(parts[0] + "." + parts[1] + "." + strings.Repeat("0", 64)) {
		t.Fatalf("签名被篡改的令牌必须无效")
	}
	// 过期：默认 5 分钟，推进 6 分钟。
	clock = clock.Add(6 * time.Minute)
	if s.ValidatePreemptToken(tok) {
		t.Fatalf("过期令牌必须无效")
	}
	// 撤销：新令牌在 Revoke 后立即失效。
	tok2, _ := s.IssuePreemptToken()
	if !s.ValidatePreemptToken(tok2) {
		t.Fatalf("新令牌应有效")
	}
	s.RevokePreemptTokens()
	if s.ValidatePreemptToken(tok2) {
		t.Fatalf("撤销后旧令牌必须无效")
	}
}

// TestLeaseReportToken：per-lease 上报令牌只存哈希、lease 间互不通用、释放即失效。
func TestLeaseReportToken(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	expires := time.Now().Add(time.Hour)
	tokA := s.IssueLeaseReportToken("lease-a", expires)
	tokB := s.IssueLeaseReportToken("lease-b", expires)
	if tokA == "" || tokB == "" || tokA == tokB {
		t.Fatalf("租约令牌应各自随机：%q %q", tokA, tokB)
	}
	if !s.ValidateLeaseReportToken("lease-a", tokA) {
		t.Fatalf("lease-a 自己的令牌应通过")
	}
	if s.ValidateLeaseReportToken("lease-a", tokB) {
		t.Fatalf("别的租约令牌绝不能通过")
	}
	if s.ValidateLeaseReportToken("lease-a", "") || s.ValidateLeaseReportToken("lease-a", "deadbeef") {
		t.Fatalf("空/错误令牌必须无效")
	}
	hash := s.LeaseReportTokenHash("lease-a")
	if hash == "" || len(hash) != 64 {
		t.Fatalf("租约哈希应是 64 个 hex：%q", hash)
	}
	if hash == tokA {
		t.Fatalf("服务端不能存明文令牌")
	}
	// 不同哈希：令牌本身没有出现在任何可序列化状态里（Lease 字段是 json:"-"）。
	lease := core.Lease{ID: "lease-a", ReportTokenHash: hash}
	raw, _ := json.Marshal(lease)
	if strings.Contains(string(raw), hash) || strings.Contains(string(raw), tokA) {
		t.Fatalf("租约序列化绝不能带令牌/哈希：%s", raw)
	}
	// 释放即失效。
	s.ForgetLeaseReportToken("lease-a")
	if s.ValidateLeaseReportToken("lease-a", tokA) {
		t.Fatalf("释放后令牌必须失效")
	}
}

// TestDesktopCapability：cap 在进程内稳定、落盘内容一致、长度/hex 合法、轮换后旧值失效。
func TestDesktopCapability(t *testing.T) {
	// 强制回落到数据目录，避免多个 Server 在共享 LOCALAPPDATA 里互相覆盖文件。
	t.Setenv("PROGRAMDATA", "")
	t.Setenv("LOCALAPPDATA", "")
	s := newAccessServer(t, core.Settings{})
	cap1 := s.DesktopCapability()
	if len(cap1) != desktopCapBytes*2 {
		t.Fatalf("capability 应是 %d 个 hex：%q", desktopCapBytes*2, cap1)
	}
	if _, err := hex.DecodeString(cap1); err != nil {
		t.Fatalf("capability 不是合法 hex：%v", err)
	}
	if cap1 != s.DesktopCapability() {
		t.Fatalf("同一进程内 capability 必须稳定")
	}
	if !s.DesktopCapabilityMatches(cap1) || !s.DesktopCapabilityMatches(" "+cap1+" ") {
		t.Fatalf("正确的 capability 应匹配（容忍首尾空白）")
	}
	if s.DesktopCapabilityMatches("") || s.DesktopCapabilityMatches(strings.Repeat("0", len(cap1))) ||
		s.DesktopCapabilityMatches(cap1[:len(cap1)-1]) {
		t.Fatalf("空/错值/长度不对都不能匹配")
	}
	raw, err := os.ReadFile(s.DesktopCapabilityPath())
	if err != nil {
		t.Fatalf("capability 文件未落盘：%v", err)
	}
	if strings.TrimSpace(string(raw)) != cap1 {
		t.Fatalf("落盘内容应等于内存 capability")
	}

	// 模拟服务重启：新 Server 生成新值、覆盖文件，旧值失效。
	s2 := newAccessServer(t, core.Settings{})
	cap2 := s2.DesktopCapability()
	if cap2 == cap1 {
		t.Fatalf("服务重启应轮换 capability")
	}
	if s2.DesktopCapabilityMatches(cap1) {
		t.Fatalf("新服务不能接受旧 capability")
	}
	raw2, err := os.ReadFile(s2.DesktopCapabilityPath())
	if err != nil {
		t.Fatalf("新 capability 文件未落盘：%v", err)
	}
	if strings.TrimSpace(string(raw2)) != cap2 {
		t.Fatalf("轮换后文件应等于新 capability")
	}
}

// TestManagementVerifyNotCountedAndNotLocked（复审 C）：
// guard 管理端点的密码校验既不查锁定、也不计失败 —— 本机程序刷错密码不能把用户
// 关在「关闭强制终止 / 修改密码」外面；同时 auth 端的锁定仍然有效。
func TestManagementVerifyNotCountedAndNotLocked(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	const password = "correct horse battery"
	if err := s.SetForceKillPassword(password); err != nil {
		t.Fatalf("设置密码失败：%v", err)
	}
	const source = "127.0.0.1:40002"

	// 管理端点连刷 2 倍阈值：不锁定、不计数。
	for i := 0; i < GuardMaxFailures*2; i++ {
		err := s.VerifyForceKillPasswordForManagement(source, "nope")
		if _, ok := err.(*GuardError); !ok {
			t.Fatalf("管理端点错密码也应返回 GuardError：%v", err)
		}
	}
	if remain := s.PreemptLockedRemaining(source); remain != 0 {
		t.Fatalf("管理端点错误不应触发锁定，剩余锁定 %d 秒", remain)
	}
	// auth 语义仍然可用（没被管理端点的失败带偏）。
	if err := s.VerifyForceKillPassword(source, password); err != nil {
		t.Fatalf("管理端点刷错后 auth 正确密码应通过：%v", err)
	}

	// 反过来：auth 锁定后，管理端点用正确密码仍然可用（用户能自救改密码/关闭）。
	for i := 0; i < GuardMaxFailures; i++ {
		_ = s.VerifyForceKillPassword(source, "bad")
	}
	if remain := s.PreemptLockedRemaining(source); remain <= 0 {
		t.Fatalf("auth 连续错 %d 次应进入锁定", GuardMaxFailures)
	}
	if err := s.VerifyForceKillPasswordForManagement(source, password); err != nil {
		t.Fatalf("auth 锁定不应挡住管理端点（正确密码）：%v", err)
	}
	if err := s.VerifyForceKillPasswordForManagement(source, "wrong"); err == nil {
		t.Fatalf("管理端点错密码仍应返回错误")
	}
}
