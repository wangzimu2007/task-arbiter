package api

// T52：LAN 读写分离矩阵（T52 复审修复后）。
//
// 背景（审计残留）：档位只分了 lan-readonly / lan-write 两档，但需要**逐端点**
// 证明只读档下所有「主机敏感 / 破坏性 / 凭据」端点都被 403，而不是只靠档位文案。
// 本文件把矩阵固化成测试：同一组请求分别在 lan-readonly 与 lan-write 下发一遍。
//
// 约定：请求模拟「同一局域网里的设备」——RemoteAddr 非回环、Host 伪装成回环
// （局域网客户端可以伪造 Host），带正确的 X-Arbiter-Token。中间件第 1 步令牌放行后，
// 才是 AI 访问模式 / handler 级回环判定生效的地方。
//
// T52 复审修复（本文件新增的第二类断言）：
//  1. 主机专属端点（备份/恢复/导出/进程树上报）以前在 lan-write 下能进 handler：
//     /api/processes 返 400、/api/backup 与 /api/export 直接 200、/api/restore 到
//     handler —— 与 docs/LAN-ACCESS.md §2.1「lan-write 拿不到主机控制权」不符。
//     现在它们走 handler 级 RequireLoopback：非回环 403 unauthorized。
//  2. 每个「被拦」断言除了状态码，还要断言**库未变**（设置/任务/租约/债务/保护名单/
//     登记表/课表/规则的数据级指纹），防止「先写一半再 403」。
//  3. 补齐矩阵漏掉的写端点（debts / notify / timetable import / rules / protected /
//     foreign-processes / preempt guard），按 allowlist 语义分别断言放行或拦截。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// lanReq 发一个「来自局域网」的请求；headers 里一般带正确令牌。
func lanReq(t *testing.T, s *Server, method, path, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "192.168.1.50:5000" // 非回环：局域网客户端
	req.Host = "127.0.0.1:8787"          // 伪造 Host，验证 handler 自己再判回环
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// lanModeSettings 返回两档的完整三元组（与 security 包档位表一致）。
func lanModeSettings(write bool) core.Settings {
	mode := "readonly"
	if write {
		mode = "readwrite"
	}
	return core.Settings{AIAccessMode: mode, LocalAuthRequired: true, LANAccess: true}
}

// lanFingerprint 是「库未变」断言用的数据级快照。
//
// 不用数据库文件字节：SQLite 是 WAL 模式，即使只读也可能触发 checkpoint 让文件
// 字节变化，但业务数据不变。这里取访问控制设置 + 全部业务数据（经 Store.Load()
// 归一后的结构），任何一次落库都会改变指纹。
func lanFingerprint(t *testing.T, s *Server) string {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	snapshot := struct {
		Settings  core.Settings
		Tasks     []core.Task
		Leases    []core.Lease
		Debts     []core.Debt
		Protected []core.Protected
		Registry  []core.RegistryEntry
		Reserved  []core.Window
		Calendar  []core.Block
		Timetable core.Timetable
		Rules     []core.Rule
	}{
		Settings:  st.Settings,
		Tasks:     st.Tasks,
		Leases:    st.Leases,
		Debts:     st.Debts,
		Protected: st.Protected,
		Registry:  st.Registry,
		Reserved:  st.Reserved,
		Calendar:  st.Calendar,
		Timetable: st.Timetable,
		Rules:     st.Rules,
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("序列化库快照失败：%v", err)
	}
	return string(raw)
}

// lanBlockedRow 是「局域网必须被拦」的一行矩阵。
type lanBlockedRow struct {
	name   string
	method string
	path   string
	body   string
}

// assertLANBlockedNoWrite 断言：请求 403，且库（设置 + 业务数据）没有任何变化。
func assertLANBlockedNoWrite(t *testing.T, s *Server, c lanBlockedRow, auth map[string]string) {
	t.Helper()
	before := lanFingerprint(t, s)
	code, body := lanReq(t, s, c.method, c.path, c.body, auth)
	if code != http.StatusForbidden {
		t.Fatalf("%s：%s 下应 403，实际 %d %v", c.name, "LAN", code, body)
	}
	if after := lanFingerprint(t, s); after != before {
		t.Fatalf("%s：被拦请求不该写库\nbefore=%s\nafter =%s", c.name, before, after)
	}
}

// TestLANReadOnlyMatrix：lan-readonly 档下，局域网设备**只能读**；
// 所有主机敏感 / 破坏性 / 凭据端点一律 403（且响应不含敏感内容、库不变）。
func TestLANReadOnlyMatrix(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	seedSettings(t, s, lanModeSettings(false))
	token := s.LANToken()
	auth := map[string]string{apibase.HeaderLANToken: token}

	// 1) 读业务数据：放行（只读档的本意）。/api/tasks 只有 POST（建任务），
	// 读任务状态走 /api/state。
	for _, path := range []string{"/api/state", "/api/rules"} {
		if code, body := lanReq(t, s, http.MethodGet, path, "", auth); code != http.StatusOK {
			t.Fatalf("lan-readonly 下 GET %s 应 200：%d %v", path, code, body)
		}
	}

	// 2) 敏感 / 业务写端点矩阵：全部 403 且不写库。
	blocked := []lanBlockedRow{
		// 主机信息 / 凭据 / 档位：只允许本机桌面端
		{"LAN 接入信息（本机专属）", http.MethodGet, "/api/lan-info", ""},
		{"安全档位切换", http.MethodPost, apibase.SecurityPresetPath, `{"name":"lan-write","confirm":true}`},
		{"令牌轮换", http.MethodPost, "/api/lan-token/rotate", ``},
		{"令牌回读", http.MethodPost, "/api/lan-token/reveal", `{"confirm":true}`},
		// 主机破坏性 / 进程类：只允许本机桌面端
		{"强制终止", http.MethodPost, "/api/preempt/force-kill", `{"taskId":"x","confirm":true}`},
		{"进程树上报", http.MethodPost, "/api/processes", `{"rootPid":1}`},
		{"强杀守护状态", http.MethodGet, "/api/preempt/guard", ""},
		{"强杀守护启用", http.MethodPost, "/api/preempt/guard/enable", `{"password":"x"}`},
		{"强杀密码换令牌", http.MethodPost, "/api/preempt/auth", `{"password":"x"}`},
		// 主机文件类：备份/恢复/导出只在本机有意义（T52 复审补）
		{"备份", http.MethodPost, "/api/backup", ``},
		{"恢复", http.MethodPost, "/api/restore", `{"name":"x"}`},
		{"导出", http.MethodPost, "/api/export", ``},
		// 业务写 / 设置写：只读档一律 read_only
		{"设置写", http.MethodPost, "/api/settings", `{"lanPort":18787}`},
		{"审批", http.MethodPost, "/api/approve", `{"id":"x"}`},
		{"课表写", http.MethodPost, "/api/calendar", `{}`},
		{"课表导入", http.MethodPost, "/api/timetable/import", `{}`},
		{"登记表写", http.MethodPost, "/api/registry", `{}`},
		{"债务写", http.MethodPost, "/api/debts", `{}`},
		{"规则写", http.MethodPost, "/api/rules", `{}`},
		{"保护名单写", http.MethodPost, "/api/protected", `{}`},
		{"外部进程登记", http.MethodPost, "/api/foreign-processes/register", `{"pid":1}`},
		{"外部进程忽略", http.MethodPost, "/api/foreign-processes/ignore", `{"names":["x"]}`},
		// 通知（webhook 凭据）与投递记录：桌面端专属，读也拦
		{"通知渠道写", http.MethodPost, "/api/notify/channels", `{}`},
		{"通知发送", http.MethodPost, "/api/notify/send", `{}`},
		{"通知投递记录", http.MethodGet, "/api/notify/deliveries", ""},
	}
	for _, c := range blocked {
		assertLANBlockedNoWrite(t, s, c, auth)
		// 泄露检查：令牌与数据库内容不得出现在响应里
		_, body := lanReq(t, s, c.method, c.path, c.body, auth)
		raw := mustJSON(t, body)
		if bytes.Contains(raw, []byte(token)) {
			t.Fatalf("%s：响应不得包含局域网令牌：%s", c.name, raw)
		}
	}

	// 3) 调度白名单（wrap-task 那几条）：lan-readonly 下仍放行——它们不算数据写。
	before := lanFingerprint(t, s)
	code, body := lanReq(t, s, http.MethodPost, "/api/tasks",
		`{"title":"t","durationMin":5,"resources":{"cpu":1}}`, auth)
	if code == http.StatusForbidden {
		t.Fatalf("lan-readonly 下调度白名单 POST /api/tasks 不该被拦：%d %v", code, body)
	}
	if after := lanFingerprint(t, s); after == before {
		t.Fatalf("调度白名单 POST /api/tasks 应真的建任务（库指纹未变）")
	}
}

// TestLANWriteMatrix：lan-write 档下局域网设备可以写**业务数据**，但
// 「主机控制权」类端点（主机凭据 / 进程终止 / 进程树 / 备份恢复导出 / 安全档位 /
// 令牌 / 通知渠道）仍然一律 403 且不写库 —— 读写分离不等于把主机控制权交给局域网。
func TestLANWriteMatrix(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	seedSettings(t, s, lanModeSettings(true))
	auth := map[string]string{apibase.HeaderLANToken: s.LANToken()}

	// 1) 业务写：放行（lan-write 的本意；空 body 的业务校验错不算权限问题）。
	allowed := []lanBlockedRow{
		{"建任务", http.MethodPost, "/api/tasks", `{"title":"t","durationMin":5,"resources":{"cpu":1}}`},
		{"课表写", http.MethodPost, "/api/calendar", `{}`},
		{"登记表写", http.MethodPost, "/api/registry", `{}`},
		{"债务写", http.MethodPost, "/api/debts", `{}`},
		{"课表导入", http.MethodPost, "/api/timetable/import", `{}`},
		{"规则写", http.MethodPost, "/api/rules", `{}`},
		{"保护名单写", http.MethodPost, "/api/protected", `{}`},
		{"外部进程登记", http.MethodPost, "/api/foreign-processes/register", `{"pid":1}`},
		{"外部进程忽略", http.MethodPost, "/api/foreign-processes/ignore", `{"names":["x"]}`},
		{"非放宽方向设置写", http.MethodPost, "/api/settings", `{"historyRetentionDays":30}`},
		{"审批", http.MethodPost, "/api/approve", `{"id":"x"}`},
	}
	for _, c := range allowed {
		if code, body := lanReq(t, s, c.method, c.path, c.body, auth); code == http.StatusForbidden {
			t.Fatalf("lan-write 下 %s 不该被权限拦：%d %v", c.name, code, body)
		}
	}

	// 2) 主机 / 凭据 / 破坏性端点：即使 lan-write 也必须 403 且不写库。
	blocked := []lanBlockedRow{
		{"LAN 接入信息", http.MethodGet, "/api/lan-info", ""},
		{"安全档位切换", http.MethodPost, apibase.SecurityPresetPath, `{"name":"lan-write","confirm":true}`},
		{"关严格模式（放宽方向设置写）", http.MethodPost, "/api/settings", `{"localAuthRequired":false}`},
		{"进程树上报（主机进程）", http.MethodPost, "/api/processes", `{"rootPid":1}`},
		{"备份（写主机磁盘）", http.MethodPost, "/api/backup", ``},
		{"恢复（覆盖本机整库）", http.MethodPost, "/api/restore", `{"name":"x"}`},
		{"导出（全量数据出主机）", http.MethodPost, "/api/export", ``},
		{"强制终止", http.MethodPost, "/api/preempt/force-kill", `{"taskId":"x","confirm":true}`},
		{"强杀守护状态", http.MethodGet, "/api/preempt/guard", ""},
		{"强杀守护启用", http.MethodPost, "/api/preempt/guard/enable", `{"password":"x"}`},
		{"强杀密码换令牌", http.MethodPost, "/api/preempt/auth", `{"password":"x"}`},
		{"令牌轮换", http.MethodPost, "/api/lan-token/rotate", ``},
		{"令牌回读", http.MethodPost, "/api/lan-token/reveal", `{"confirm":true}`},
		{"通知渠道读（含凭据状态）", http.MethodGet, "/api/notify/channels", ""},
		{"通知渠道写", http.MethodPost, "/api/notify/channels", `{}`},
		{"通知发送", http.MethodPost, "/api/notify/send", `{}`},
		{"通知投递记录", http.MethodGet, "/api/notify/deliveries", ""},
	}
	for _, c := range blocked {
		assertLANBlockedNoWrite(t, s, c, auth)
	}

	// 3) 放宽方向被拦后，设置必须还是 lan-write 三元组（防止「先关严格模式再 403」）。
	stored, err := s.Store.Settings()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if !stored.LANAccess || !stored.LocalAuthRequired || normMode(stored.AIAccessMode) != "readwrite" {
		t.Fatalf("被拦的放宽请求改动了设置：%+v", stored)
	}
}

// mustJSON 把响应体重新编码成字节（泄露检查用）。
func mustJSON(t *testing.T, v map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化响应失败：%v", err)
	}
	return raw
}
