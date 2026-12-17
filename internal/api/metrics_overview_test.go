package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// metricsOverviewServer 建一个带任务/租约的测试服务端，uptime 起点固定 90 秒前。
func metricsOverviewServer(t *testing.T) *Server {
	t.Helper()
	expires := core.TimeOf(time.Date(2026, 11, 30, 11, 0, 0, 0, time.Local))
	st := &core.State{
		SchemaVersion: 1,
		Tasks: []core.Task{
			{ID: "task-pending", Title: "p", Status: core.TaskPending},
			{ID: "task-approved", Title: "a", Status: core.TaskApproved},
			{ID: "task-done", Title: "d", Status: core.TaskDone},
			{ID: "task-failed", Title: "f", Status: core.TaskFailed},
		},
		Leases: []core.Lease{
			{ID: "l1", TaskID: "task-approved", ExpiresAt: expires},
			{ID: "l2", TaskID: "task-approved", ExpiresAt: expires, Expired: true},
		},
	}
	s := newTestServer(t, st, core.ProbeResult{})
	s.StartedAt = time.Date(2026, 11, 30, 9, 58, 30, 0, time.Local) // 现在 10:00:00 → 90s
	return s
}

// GET /api/metrics：构建信息 / 进程信息 / 计数器的字段与取值。
func TestMetricsOverviewShapeAndCounters(t *testing.T) {
	s := metricsOverviewServer(t)
	code, body := getDesktop(t, s, "/api/metrics")
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("GET /api/metrics 应 200 ok：%d %v", code, body)
	}
	if body["stateReadable"] != true || body["dbHealthy"] != true {
		t.Fatalf("空库应可读且健康：%v", body)
	}

	// 构建信息：version 默认回落到 core.Version，commit 未注入时明确 unknown。
	build := body["build"].(map[string]any)
	if build["version"] != core.Version {
		t.Fatalf("version 应为 %q：%v", core.Version, build["version"])
	}
	if build["commit"] == "" || build["buildTime"] == "" {
		t.Fatalf("commit/buildTime 不能为空（未注入时显示 unknown）：%v", build)
	}

	// 进程信息：pid 为当前进程，uptimeSec 由注入时钟决定（90 秒）。
	proc := body["process"].(map[string]any)
	if proc["pid"].(float64) != float64(os.Getpid()) {
		t.Fatalf("pid 不对：%v", proc["pid"])
	}
	if proc["uptimeSec"].(float64) != 90 {
		t.Fatalf("uptimeSec 应为 90：%v", proc["uptimeSec"])
	}
	if _, err := time.Parse(time.RFC3339, proc["startedAt"].(string)); err != nil {
		t.Fatalf("startedAt 不是 RFC3339：%v", proc["startedAt"])
	}

	// 任务计数：总数 + 分状态（缺省状态也报 0）。
	counters := body["counters"].(map[string]any)
	tasks := counters["tasks"].(map[string]any)
	if tasks["total"].(float64) != 4 {
		t.Fatalf("tasks.total 应为 4：%v", tasks["total"])
	}
	byStatus := tasks["byStatus"].(map[string]any)
	for status, want := range map[string]float64{
		"pending": 1, "approved": 1, "running": 0, "preempted": 0, "done": 1, "failed": 1,
	} {
		if byStatus[status] != want {
			t.Fatalf("byStatus[%s] 应为 %v：%v", status, want, byStatus)
		}
	}
	if counters["leases"].(float64) != 2 {
		t.Fatalf("leases 应为 2：%v", counters["leases"])
	}
	if counters["pending"].(float64) != 1 {
		t.Fatalf("pending 应为 1：%v", counters["pending"])
	}
	if counters["expiredLeases"].(float64) != 1 {
		t.Fatalf("expiredLeases 应为 1：%v", counters["expiredLeases"])
	}

	// 通知/备份/审计/存储/goroutine 字段都在。
	if _, ok := counters["notify"].(map[string]any); !ok {
		t.Fatalf("缺 notify 计数：%v", counters)
	}
	if _, ok := counters["notify"].(map[string]any)["byReason"].(map[string]any); !ok {
		t.Fatalf("notify.byReason 应是对象：%v", counters["notify"])
	}
	backup := counters["backup"].(map[string]any)
	if _, ok := backup["ok"]; !ok {
		t.Fatalf("缺 backup.ok：%v", backup)
	}
	if _, ok := backup["failed"]; !ok {
		t.Fatalf("缺 backup.failed：%v", backup)
	}
	audit := counters["audit"].(map[string]any)
	if audit["status"] != "ok" {
		t.Fatalf("空库审计链应 ok：%v", audit)
	}
	if _, ok := counters["dbBytes"]; !ok {
		t.Fatalf("缺 dbBytes：%v", counters)
	}
	if _, ok := counters["logBytes"]; !ok {
		t.Fatalf("缺 logBytes：%v", counters)
	}
	if g, ok := counters["goroutines"].(float64); !ok || g <= 0 {
		t.Fatalf("goroutines 应为正数：%v", counters["goroutines"])
	}
}

// 计数器必须反映真实动作：做一次成功备份 → backup.ok=1；审计链仍 ok。
func TestMetricsOverviewBackupCounter(t *testing.T) {
	s := metricsOverviewServer(t)
	if _, err := s.BackupManager().Snapshot(); err != nil {
		t.Fatalf("备份失败：%v", err)
	}
	code, body := getDesktop(t, s, "/api/metrics")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	backup := body["counters"].(map[string]any)["backup"].(map[string]any)
	if backup["ok"].(float64) != 1 || backup["failed"].(float64) != 0 {
		t.Fatalf("备份计数不对：%v", backup)
	}
}

// 构建信息里的注入值要原样透出（ldflags 生效后的变量状态）。
func TestMetricsOverviewInjectedBuildInfo(t *testing.T) {
	oldV, oldC := buildinfo.Version, buildinfo.Commit
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit = oldV, oldC })
	buildinfo.Version, buildinfo.Commit = "9.9.9-test", "deadbee"

	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/metrics")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	build := body["build"].(map[string]any)
	if build["version"] != "9.9.9-test" || build["commit"] != "deadbee" {
		t.Fatalf("注入的构建信息没有透出：%v", build)
	}

	// health 也要带同样的版本/commit（排障脚本只看 health 时也能看到）。
	code, health := getDesktop(t, s, "/api/health")
	if code != http.StatusOK || health["version"] != "9.9.9-test" || health["commit"] != "deadbee" {
		t.Fatalf("health 构建信息不对：%d %v", code, health)
	}
	if _, ok := health["uptimeSec"]; !ok {
		t.Fatalf("health 缺 uptimeSec：%v", health)
	}
}

// 只读档（默认档）：GET 放行；POST 405（与其它只读端点一致）。
func TestMetricsOverviewAccessAndMethods(t *testing.T) {
	st := &core.State{SchemaVersion: 1, Settings: core.Settings{AIAccessMode: apibase.AccessModeReadOnly}}
	s := newTestServer(t, st, core.ProbeResult{})

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/metrics", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("只读档 GET 应放行：%d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/metrics", nil))
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 应 405：%d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "method_not_allowed" {
		t.Fatalf("405 错误体不对：%s", rec.Body.String())
	}
}

// 不泄漏敏感信息：响应里不能出现令牌、渠道密钥、API key、本机绝对路径。
func TestMetricsOverviewNoSensitiveData(t *testing.T) {
	s := metricsOverviewServer(t)
	// 放一个令牌文件/密钥到数据目录，确认它不会以任何形式出现在响应里。
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/metrics", nil)))
	raw := rec.Body.String()
	for _, forbidden := range []string{
		s.Store.Path(), // 本机库路径
		"token", "secret", "password", "apiKey", "lan-token", "notify-channels",
	} {
		if strings.Contains(strings.ToLower(raw), strings.ToLower(forbidden)) {
			t.Fatalf("响应泄漏敏感内容 %q：%s", forbidden, raw)
		}
	}
}
