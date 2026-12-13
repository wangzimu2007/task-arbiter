package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func createForegroundTask(t *testing.T, s *Server, title string, manual bool) string {
	t.Helper()
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": title, "resources": map[string]int{"foreground": 1, "cpu": 1},
		"durationMin": 10, "manual": manual,
	})
	if code != 200 {
		t.Fatalf("建前台任务失败：%d %v", code, body)
	}
	return body["task"].(map[string]any)["id"].(string)
}

// 游戏进程存在但真实前台由 provider 上报为游戏：默认拒绝，manual takeover 放行。
func TestForegroundTakeoverManual(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{
		OK: true, PID: 4242, Process: "zenlesszonezero.exe", Title: "绝区零",
	})
	id := createForegroundTask(t, s, "前台接力", true)

	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 409 {
		t.Fatalf("无 takeover 应 409：%d %v", code, body)
	}
	if body["code"] != "foreground_user_playing" {
		t.Fatalf("错误码不对：%v", body)
	}
	if fg, ok := body["foreground"].(map[string]any); !ok || fg["pid"] != float64(4242) {
		t.Fatalf("错误体缺真实前台事实：%v", body)
	}

	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": id, "ttlMin": 5, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != 200 {
		t.Fatalf("manual takeover 应放行：%d %v", code, body)
	}
	lease := body["lease"].(map[string]any)
	if lease["targetPid"] != float64(4242) || lease["foregroundMode"] != "takeover" {
		t.Fatalf("租约未记录接管事实：%v", lease)
	}
}

// 非 manual 任务不能自批 takeover。
func TestForegroundTakeoverRequiresManual(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "zenlesszonezero.exe"})
	id := createForegroundTask(t, s, "自动任务", false)
	code, body := post(t, s, "/api/acquire", map[string]any{
		"id": id, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != 409 || body["code"] != "takeover_approval_required" {
		t.Fatalf("非 manual takeover 应拒绝：%d %v", code, body)
	}
}

func TestDesktopForegroundGrantUnblocksTakeover(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "zenlesszonezero.exe"})
	id := createForegroundTask(t, s, "桌面授权前台", false)
	// 非桌面任务默认 manual=false；桌面用户手势授权后才转 manual/approved。
	code, body := postAsDesktop(t, s, "/api/tasks/"+id+"/foreground-grant", nil)
	if code != 200 {
		t.Fatalf("桌面授权应 200：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["manual"] != true || task["status"] != "approved" {
		t.Fatalf("授权后应 manual/approved：%v", task)
	}
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": id, "ttlMin": 5, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != 200 {
		t.Fatalf("授权后 takeover 应 200：%d %v", code, body)
	}
}

func TestForegroundIdleBypass(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	idle := int64(600)
	s.SetForegroundReport(apibase.ForegroundReport{
		OK: true, PID: 4242, Process: "arbiter.exe", Title: "任务仲裁", IdleSec: &idle,
	})
	id := createForegroundTask(t, s, "计划任务空闲放行", false)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 200 {
		t.Fatalf("用户空闲 10 分钟应放行：%d %v", code, body)
	}
}

func TestForegroundLockedBypass(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{
		OK: true, PID: 4242, Process: "arbiter.exe", Title: "任务仲裁", Locked: true,
	})
	id := createForegroundTask(t, s, "锁屏放行", false)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 200 {
		t.Fatalf("锁屏应放行：%d %v", code, body)
	}
}

func TestForegroundCurrentAwayBypass(t *testing.T) {
	st := freeState()
	st.Timetable.Blocks = []core.Block{{
		ID: "away-now", Policy: core.PolicyFree, Days: []int{1, 2, 3, 4, 5, 6, 7},
		Start: "00:00", End: "23:59",
	}}
	s := newTestServer(t, st, goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "arbiter.exe"})
	id := createForegroundTask(t, s, "currentAway 放行", false)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 200 {
		t.Fatalf("currentAway 命中应放行：%d %v", code, body)
	}
}

// provider 缺失但游戏进程存在：确定性 fail-closed，不是静默放行。
func TestForegroundProbeUnavailableFailClosed(t *testing.T) {
	p := goodProbe()
	p.Foreground = []string{"zenlesszonezero.exe"}
	s := newTestServer(t, freeState(), p)
	id := createForegroundTask(t, s, "未知前台", true)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id})
	if code != 409 || body["code"] != "foreground_probe_unavailable" {
		t.Fatalf("provider 缺失应 fail-closed：%d %v", code, body)
	}
}

// 锁屏 + 无可见前台窗口（provider OK=false）+ 游戏进程存在：
// 必须保留 Locked 事实并走 userAway 放行，而不是被进程列表兜底拒绝。
func TestForegroundLockedBypassWhenProbeUnavailable(t *testing.T) {
	p := goodProbe()
	p.Foreground = []string{"starrail.exe"} // 非空才触发 foreground_probe_unavailable 分支
	s := newTestServer(t, freeState(), p)
	idle := int64(3600)
	s.SetForegroundReport(apibase.ForegroundReport{OK: false, Locked: true, IdleSec: &idle})

	id := createForegroundTask(t, s, "锁屏未知前台", false)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 200 {
		t.Fatalf("锁屏应放行：%d %v", code, body)
	}
}

// 反例：有报告但未锁屏，仍须 fail-closed。
func TestForegroundUnavailableUnlockedStillFailsClosed(t *testing.T) {
	p := goodProbe()
	p.Foreground = []string{"starrail.exe"}
	s := newTestServer(t, freeState(), p)
	s.SetForegroundReport(apibase.ForegroundReport{OK: false, Locked: false})

	id := createForegroundTask(t, s, "未知前台未锁屏", true)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id})
	if code != 409 || body["code"] != "foreground_probe_unavailable" {
		t.Fatalf("未锁屏应 fail-closed：%d %v", code, body)
	}
}
