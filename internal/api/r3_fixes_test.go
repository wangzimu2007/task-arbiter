package api

// R3-V2 修复回归（对应 R3-V1 FAIL：B1/B3/B5/B2/A4）。
// 仅测试正式仓库当前实现；隔离测试用 httptest/临时 DB/假时钟/假探针，不碰生产。

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func r3fixApprove(t *testing.T, s *Server, id string, ttlMin int) {
	t.Helper()
	req := map[string]any{"id": id}
	if ttlMin > 0 {
		req["ttlMin"] = ttlMin
	}
	code, body := post(t, s, "/api/approve", req)
	if code != 200 {
		t.Fatalf("approve %s: %d %v", id, code, body)
	}
}

// ---- B1：真实前台未知（从未上报/过期）且游戏列表为空 → 保守拒绝；锁屏/空闲/已知在场按设计 ----

func TestR3Fix_B1_UnknownForegroundFailsClosed(t *testing.T) {
	// 从未上报 + 游戏列表为空 + 已批准前台任务 → 409 foreground_probe_unavailable
	s := newTestServer(t, reservedState(), goodProbe())
	id := createForegroundTask(t, s, "未知前台-无报告", false)
	r3fixApprove(t, s, id, 5)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 409 || body["code"] != "foreground_probe_unavailable" {
		t.Fatalf("未知前台且游戏列表为空应 409 foreground_probe_unavailable，实际 %d %v", code, body)
	}

	// 正常办公前台 → 仍是 foreground_user_other（不被 B1 修复放宽）
	s2 := newTestServer(t, reservedState(), goodProbe())
	s2.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx"})
	id2 := createForegroundTask(t, s2, "已知办公前台", false)
	r3fixApprove(t, s2, id2, 5)
	if code, body := post(t, s2, "/api/acquire", map[string]any{"id": id2, "ttlMin": 5}); code != 409 || body["code"] != "foreground_user_other" {
		t.Fatalf("已知办公前台应 409 foreground_user_other，实际 %d %v", code, body)
	}

	// 未知 + 游戏列表非空 → 既有 fail-closed 保持
	p := goodProbe()
	p.Foreground = []string{"starrail.exe"}
	s3 := newTestServer(t, reservedState(), p)
	id3 := createForegroundTask(t, s3, "未知前台-游戏列表", true)
	if code, body := post(t, s3, "/api/acquire", map[string]any{"id": id3, "ttlMin": 5}); code != 409 || body["code"] != "foreground_probe_unavailable" {
		t.Fatalf("未知+游戏列表应 409 foreground_probe_unavailable，实际 %d %v", code, body)
	}
}

func TestR3Fix_B1_ExpiredForegroundFailsClosed(t *testing.T) {
	// 报告过期（5s TTL）+ 游戏列表为空 + 办公软件在前台：不能放行。
	s := newTestServer(t, reservedState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx"})
	id := createForegroundTask(t, s, "过期前台", false)
	r3fixApprove(t, s, id, 5)
	time.Sleep(5300 * time.Millisecond)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 409 || body["code"] != "foreground_probe_unavailable" {
		t.Fatalf("报告过期且游戏列表为空应 409 foreground_probe_unavailable，实际 %d %v", code, body)
	}
}

// ---- B3：宽 free + 窄 busy 重叠，busy 胜出时不得把落败 free 当 userAway ----

func TestR3Fix_B3_BusyWinsOverWideFree(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	mk := func(freeFirst bool, freePriority int) *core.State {
		wide := core.Block{ID: "wide-free", Label: "宽空闲", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "08:00", End: "12:00", Policy: core.PolicyFree, Priority: freePriority}
		narrow := core.Block{ID: "narrow-busy", Label: "窄保留", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:30", End: "11:00", Policy: core.PolicyBusy}
		blocks := []core.Block{wide, narrow}
		if !freeFirst {
			blocks = []core.Block{narrow, wide}
		}
		return &core.State{
			Resources: map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}, "foreground": {Capacity: 1}},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree, Blocks: blocks},
		}
	}
	for _, tc := range []struct {
		name      string
		freeFirst bool
		wantCode  string
	}{
		{"free_first_busy_wins", true, "foreground_user_other"},
		{"busy_first_busy_wins", false, "foreground_user_other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t, mk(tc.freeFirst, 0), goodProbe())
			s.Now = func() time.Time { return now }
			// 用户刚输入（idle=5）且办公软件在真实前台；任务已批准。
			s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx", IdleSec: int64Ptr(5)})
			id := createForegroundTask(t, s, "重叠-"+tc.name, false)
			r3fixApprove(t, s, id, 5)
			code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
			if code != 409 || body["code"] != tc.wantCode {
				t.Fatalf("busy 胜出且用户在场应 409 %s，实际 %d %v", tc.wantCode, code, body)
			}
			fg, _ := body["foreground"].(map[string]any)
			if fg == nil || fg["away"] != false {
				t.Fatalf("busy 胜出时 foreground.away 应为 false，实际 %v", body["foreground"])
			}
		})
	}

	// 宽 free 优先级更高（2>0）→ free 胜出：显式离开块生效，允许前台任务
	t.Run("free_priority_higher_allows", func(t *testing.T) {
		s := newTestServer(t, mk(true, 2), goodProbe())
		s.Now = func() time.Time { return now }
		s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx", IdleSec: int64Ptr(5)})
		id := createForegroundTask(t, s, "重叠-free优先级", false)
		// free 胜出时创建即为 approved；不再调用 approve（对普通已批准任务 409 是既有语义）
		code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
		if code != 200 {
			t.Fatalf("free 优先级更高时应放行(200)，实际 %d %v", code, body)
		}
	})
}

func int64Ptr(n int64) *int64 { return &n }

// r3fixAway 给测试注入“锁屏离开”对照：B1 修复后未知前台默认拒绝；只验证其他语义的
// 既有用例用锁屏离开（userAway=true）通过前台闸门，不改变它们原本要测的东西。
func r3fixAway(s *Server) {
	idle := int64(3600)
	s.SetForegroundReport(apibase.ForegroundReport{OK: false, Locked: true, IdleSec: &idle})
}

// ---- B5：负年龄/未来 ApprovedAt/过期后回拨不得复活 ----

func TestR3Fix_B5_ApprovalClockRollback(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	newTask := func(t *testing.T) (*Server, string) {
		t.Helper()
		s := newTestServer(t, reservedState(), goodProbe())
		s.Now = func() time.Time { return base }
		// B5 只验证批准语义：用锁屏离开对照（userAway=true）通过前台闸门，
		// 否则 B1 的“未知前台保守拒绝”会先于批准判定返回 409。
		s.SetForegroundReport(apibase.ForegroundReport{OK: false, Locked: true, IdleSec: int64Ptr(3600)})
		id := createForegroundTask(t, s, "回拨-"+t.Name(), false)
		r3fixApprove(t, s, id, 5)
		return s, id
	}
	at := func(s *Server, ts time.Time) { s.Now = func() time.Time { return ts } }
	acq := func(t *testing.T, s *Server, id string) (int, map[string]any) {
		t.Helper()
		return post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	}
	// 过期后回拨前先触发一次 acquire：批准失效被持久化
	expireThen := func(t *testing.T, s *Server, id string, rollback time.Time) {
		t.Helper()
		at(s, base.Add(6*time.Minute))
		if code, body := acq(t, s, id); code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("过期应 409 pending_reserved，实际 %d %v", code, body)
		}
		at(s, rollback)
		if code, body := acq(t, s, id); code != 409 {
			t.Fatalf("过期后回拨到 %s 不得重新放行，实际 %d %v", rollback.Format("15:04"), code, body)
		}
	}

	t.Run("zero_age", func(t *testing.T) {
		s, id := newTask(t)
		at(s, base)
		if code, body := acq(t, s, id); code != 200 {
			t.Fatalf("零年龄应放行，实际 %d %v", code, body)
		}
	})
	t.Run("ttl_boundary_5m", func(t *testing.T) {
		s, id := newTask(t)
		at(s, base.Add(5*time.Minute))
		if code, body := acq(t, s, id); code != 200 {
			t.Fatalf("5m 边界应放行，实际 %d %v", code, body)
		}
	})
	t.Run("expired_6m", func(t *testing.T) {
		s, id := newTask(t)
		at(s, base.Add(6*time.Minute))
		if code, body := acq(t, s, id); code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("6m 过期应 409 pending_reserved，实际 %d %v", code, body)
		}
	})
	t.Run("negative_age", func(t *testing.T) {
		s, id := newTask(t)
		at(s, base.Add(-24*time.Minute))
		if code, body := acq(t, s, id); code != 409 {
			t.Fatalf("负年龄不得放行，实际 %d %v", code, body)
		}
	})
	t.Run("future_approved_at", func(t *testing.T) {
		s, id := newTask(t)
		if err := s.Store.Update(func(st *core.State) error {
			for i := range st.Tasks {
				if st.Tasks[i].ID == id {
					f := core.TimeOf(base.Add(10 * time.Minute))
					st.Tasks[i].ApprovedAt = &f
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		at(s, base)
		if code, body := acq(t, s, id); code != 409 {
			t.Fatalf("未来 ApprovedAt 不得放行，实际 %d %v", code, body)
		}
	})
	t.Run("expired_then_rollback_before", func(t *testing.T) {
		s, id := newTask(t)
		expireThen(t, s, id, base.Add(-24*time.Minute))
	})
	t.Run("expired_then_rollback_positive_window", func(t *testing.T) {
		s, id := newTask(t)
		expireThen(t, s, id, base.Add(3*time.Minute))
	})
	t.Run("reapprove_after_invalidation", func(t *testing.T) {
		s, id := newTask(t)
		at(s, base.Add(6*time.Minute))
		if code, body := acq(t, s, id); code != 409 {
			t.Fatalf("过期应 409，实际 %d %v", code, body)
		}
		// 批准已失效但状态仍 approved：允许重新 /api/approve，并立即恢复有效
		r3fixApprove(t, s, id, 5)
		if code, body := acq(t, s, id); code != 200 {
			t.Fatalf("重新批准后应放行，实际 %d %v", code, body)
		}
	})
}

// ---- B2：服务端对巨大 idle（旧 provider/回绕产物）保守钳制，不再误判离开 ----

func TestR3Fix_B2_LargeIdleClamped(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	// 办公软件在前台，但 provider 上报旧回绕产物 4,294,968 秒
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx", IdleSec: int64Ptr(4294968)})
	id := createForegroundTask(t, s, "巨大idle", false)
	r3fixApprove(t, s, id, 5)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 409 || body["code"] != "foreground_user_other" {
		t.Fatalf("巨大 idle 应被钳制为在场（409 foreground_user_other），实际 %d %v", code, body)
	}
	// 正常 300 秒边界仍按设计放行
	s2 := newTestServer(t, reservedState(), goodProbe())
	s2.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx", IdleSec: int64Ptr(300)})
	id2 := createForegroundTask(t, s2, "正常空闲300", false)
	r3fixApprove(t, s2, id2, 5)
	if code, body := post(t, s2, "/api/acquire", map[string]any{"id": id2, "ttlMin": 5}); code != 200 {
		t.Fatalf("idle=300 应放行，实际 %d %v", code, body)
	}
}

// ---- B4：标题不再默认授权签到；显式 kind=signin；个人兼容显式/可审计 ----

func TestR3Fix_B4_SigninTitleCompat(t *testing.T) {
	create := func(t *testing.T, s *Server, title, kind string, res map[string]int) (string, string, []any) {
		t.Helper()
		req := map[string]any{"title": title, "resources": res, "durationMin": 30}
		if kind != "" {
			req["kind"] = kind
		}
		code, body := post(t, s, "/api/tasks", req)
		if code != 200 {
			t.Fatalf("create %q: %d %v", title, code, body)
		}
		task := body["task"].(map[string]any)
		w, _ := task["warnings"].([]any)
		return task["id"].(string), task["status"].(string), w
	}

	// 通用默认：标题含“签到”不再改变批准/资源检查；只有显式 kind=signin 才豁免。
	t.Run("default_title_no_longer_grants", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		id, status, _ := create(t, s, "签到记录备份", "file", map[string]int{"cpu": 1})
		if status != "pending" {
			t.Fatalf("标题含签到的普通任务默认应为 pending，实际 %s", status)
		}
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "not approved" {
			t.Fatalf("默认不应因标题放行：%d %v", code, body)
		}
		// 同义外语标题同样不改变
		_, status2, _ := create(t, s, "check-in backup", "file", map[string]int{"cpu": 1})
		if status2 != "pending" {
			t.Fatalf("外语同义标题应为 pending，实际 %s", status2)
		}
		// 显式 kind=signin 仍按签到类：approved + 可领取
		id3, status3, _ := create(t, s, "普通标题任务", "signin", map[string]int{"cpu": 1})
		if status3 != "approved" {
			t.Fatalf("显式 kind=signin 应 approved，实际 %s", status3)
		}
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id3, "ttlMin": 5}); code != 200 {
			t.Fatalf("显式签到应可领取：%d %v", code, body)
		}
	})

	// 个人兼容开关：显式开启后标题含“签到”才按签到类处理，并写 warnings 可追溯。
	t.Run("compat_opt_in", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		if code, body := post(t, s, "/api/settings", map[string]any{"signinTitleCompat": true}); code != 200 {
			t.Fatalf("开启 signinTitleCompat 失败：%d %v", code, body)
		}
		id, status, warns := create(t, s, "签到记录备份", "file", map[string]int{"cpu": 1})
		if status != "approved" {
			t.Fatalf("兼容开启后标题签到应 approved，实际 %s", status)
		}
		found := false
		for _, w := range warns {
			if ws, ok := w.(string); ok && strings.Contains(ws, "signin 标题兼容") {
				found = true
			}
		}
		if !found {
			t.Fatalf("兼容开启时任务 warnings 应含 signin 标题兼容标记，实际 %v", warns)
		}
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
			t.Fatalf("兼容开启后领取出错：%d %v", code, body)
		}
		// 外语标题即使兼容开启也不识别
		_, status2, _ := create(t, s, "check-in backup", "file", map[string]int{"cpu": 1})
		if status2 != "pending" {
			t.Fatalf("外语标题不应被兼容识别，实际 %s", status2)
		}
	})

	// 合成改名（无 rename API）：占着 GPU 的已批准普通任务把标题改成“签到”后——
	// 默认仍被 GPU 持有者拦住；开启兼容才会 signin overcommit。
	t.Run("rename_does_not_grant_without_compat", func(t *testing.T) {
		mkState := func() *core.State {
			return &core.State{
				Resources: map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}, "foreground": {Capacity: 1}},
				Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
			}
		}
		rename := func(t *testing.T, s *Server, id string) {
			t.Helper()
			if err := s.Store.Update(func(st *core.State) error {
				for i := range st.Tasks {
					if st.Tasks[i].ID == id {
						st.Tasks[i].Title = "签到记录备份"
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		// 默认：改名后仍按普通任务 → 被 GPU 持有者拦住（409）
		s := newTestServer(t, mkState(), goodProbe())
		code, hb := post(t, s, "/api/tasks", map[string]any{"title": "占GPU-P1", "resources": map[string]int{"gpu": 1}, "priority": "P1", "manual": true})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		hid := hb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": hid, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire: %d %v", code, body)
		}
		code, tb := post(t, s, "/api/tasks", map[string]any{"title": "待归档材料", "resources": map[string]int{"gpu": 1}, "durationMin": 30, "priority": "P3"})
		if code != 200 {
			t.Fatalf("target create: %d %v", code, tb)
		}
		tid := tb["task"].(map[string]any)["id"].(string)
		rename(t, s, tid)
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": tid, "ttlMin": 5}); code == 200 {
			t.Fatalf("默认不应因改名获得 signin 特权（应被 GPU 持有者拦住），实际 200 %v", body)
		}

		// 开启兼容后同一改名任务 → signin overcommit（200；已有显式兼容审计/标记）
		s2 := newTestServer(t, mkState(), goodProbe())
		code, hb = post(t, s2, "/api/tasks", map[string]any{"title": "占GPU-P1", "resources": map[string]int{"gpu": 1}, "priority": "P1", "manual": true})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		hid2 := hb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s2, "/api/acquire", map[string]any{"id": hid2, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire: %d %v", code, body)
		}
		code, tb = post(t, s2, "/api/tasks", map[string]any{"title": "待归档材料", "resources": map[string]int{"gpu": 1}, "durationMin": 30, "priority": "P3"})
		if code != 200 {
			t.Fatalf("target create: %d %v", code, tb)
		}
		tid2 := tb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s2, "/api/settings", map[string]any{"signinTitleCompat": true}); code != 200 {
			t.Fatalf("enable compat: %d %v", code, body)
		}
		rename(t, s2, tid2)
		if code, body := post(t, s2, "/api/acquire", map[string]any{"id": tid2, "ttlMin": 5}); code != 200 {
			t.Fatalf("兼容开启后改名应可 signin overcommit：%d %v", code, body)
		}
	})
}

// ---- A2/A3：空库默认基础容量 + /api/resources 显式配置；显式零不被回填 ----

func TestR3Fix_A2A3_DefaultResourcesAndConfig(t *testing.T) {
	// 空机：EnsureDefaultResources 播种基础容量 → 30 分钟 CPU1 非豁免首租成功。
	s := newTestServer(t, nil, goodProbe())
	seeded, err := s.Store.EnsureDefaultResources(core.DefaultEmptyMachineResources())
	if err != nil || !seeded {
		t.Fatalf("空库应播种默认资源：seeded=%v err=%v", seeded, err)
	}
	_, st := getDesktop(t, s, "/api/resources")
	res := st["resources"].(map[string]any)
	for key, want := range map[string]float64{"cpu": 2, "gpu": 0, "foreground": 1, "network": 1} {
		r, ok := res[key].(map[string]any)
		if !ok || r["capacity"] != want {
			t.Fatalf("默认资源 %s 应为 %v，实际 %v", key, want, res[key])
		}
	}
	// 再调用不应重复播种（幂等；已有初始化标记）
	if seeded2, err := s.Store.EnsureDefaultResources(core.DefaultEmptyMachineResources()); err != nil || seeded2 {
		t.Fatalf("二次 Ensure 不应再播种：seeded=%v err=%v", seeded2, err)
	}

	mk := func(title string, res map[string]int, dur int) (string, string) {
		t.Helper()
		code, body := post(t, s, "/api/tasks", map[string]any{"title": title, "resources": res, "durationMin": dur})
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		task := body["task"].(map[string]any)
		return task["id"].(string), task["status"].(string)
	}
	// 30 分钟 CPU1：非豁免首租成功
	id30, status := mk("A3-30min", map[string]int{"cpu": 1}, 30)
	if status != "approved" {
		t.Fatalf("空机自由时段 30min 应 approved：%s", status)
	}
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id30, "ttlMin": 20})
	if code != 200 {
		t.Fatalf("空机默认容量下 30min CPU1 应可 acquire：%d %v", code, body)
	}
	lease := body["lease"].(map[string]any)
	if lease["cpuSlotExempt"] == true {
		t.Fatalf("30min 不应豁免 CPU 槽位：%v", lease)
	}
	_, _ = post(t, s, "/api/release", map[string]any{"taskId": id30, "leaseId": lease["id"], "result": "ok"})

	// 15 分钟短任务：免 CPU 槽位（不占槽）
	id15, _ := mk("A3-15min", map[string]int{"cpu": 1}, 15)
	code15, b15 := post(t, s, "/api/acquire", map[string]any{"id": id15, "ttlMin": 20})
	if code15 != 200 || b15["lease"].(map[string]any)["cpuSlotExempt"] != true {
		t.Fatalf("15min 应免 CPU 槽：%d %v", code15, b15)
	}
	// R3-V3 C19：必须释放 15min 自己的租约（旧测试误用了外层 30min 的 lease ID），并核对
	// 实际释放对象/剩余租约。
	lease15 := b15["lease"].(map[string]any)
	relCode, relBody := post(t, s, "/api/release", map[string]any{"taskId": id15, "leaseId": lease15["id"], "result": "ok"})
	if relCode != 200 || relBody["released"] != id15 {
		t.Fatalf("15min 释放应 200 且 released=%s：%d %v", id15, relCode, relBody)
	}
	_, after15 := getDesktop(t, s, "/api/state")
	for _, x := range after15["leases"].([]any) {
		if m := x.(map[string]any); m["taskId"] == id15 || m["id"] == lease15["id"] {
			t.Fatalf("15min 租约应已释放：%v", m)
		}
	}

	// 16 分钟：正常计槽（不豁免）
	id16, _ := mk("A3-16min", map[string]int{"cpu": 1}, 16)
	code, body = post(t, s, "/api/acquire", map[string]any{"id": id16, "ttlMin": 20})
	if code != 200 || body["lease"].(map[string]any)["cpuSlotExempt"] == true {
		t.Fatalf("16min 应正常计槽（不豁免）：%d %v", code, body)
	}
	_, _ = post(t, s, "/api/release", map[string]any{"taskId": id16, "leaseId": body["lease"].(map[string]any)["id"], "result": "ok"})

	// 超容量：CPU3 > 默认 2 → 直接拒绝（overCapacity），不发无效让路
	id3, _ := mk("A3-超容量", map[string]int{"cpu": 3}, 30)
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id3, "ttlMin": 20}); code != 409 || body["overCapacity"] != true {
		t.Fatalf("CPU3 超默认容量应 409 overCapacity：%d %v", code, body)
	}

	// /api/resources 显式配置为 CPU 零容量：不再自动回填；30min CPU1 被 0/0 拒绝
	code, body = post(t, s, "/api/resources", map[string]any{"resources": map[string]any{
		"cpu": map[string]any{"capacity": 0}, "gpu": map[string]any{"capacity": 1}, "foreground": map[string]any{"capacity": 1},
	}})
	if code != 200 {
		t.Fatalf("配置 resources 失败：%d %v", code, body)
	}
	if seeded3, err := s.Store.EnsureDefaultResources(core.DefaultEmptyMachineResources()); err != nil || seeded3 {
		t.Fatalf("显式配置后不应再播种：seeded=%v err=%v", seeded3, err)
	}
	idZero, _ := mk("A3-显式零容量", map[string]int{"cpu": 1}, 30)
	// CPU 容量显式为 0、请求 1 份：属于“需求 > 总容量”，直接 overCapacity 拒绝（不再发让路）。
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": idZero, "ttlMin": 20}); code != 409 || body["overCapacity"] != true || !strings.Contains(body["detail"].(string), "总容量 0") {
		t.Fatalf("显式零 CPU 应 409 overCapacity 拒绝：%d %v", code, body)
	}

	// 配置校验：未知/非法键、负容量、缺 resources → 400
	for _, bad := range []map[string]any{
		{},                                                           // 缺 resources
		{"resources": map[string]any{"BAD KEY": map[string]any{"capacity": 1}}},
		{"resources": map[string]any{"cpu": map[string]any{"capacity": -1}}},
		{"resources": map[string]any{"cpu": map[string]any{"capacity": 1025}}},
	} {
		if code, _ := post(t, s, "/api/resources", bad); code != 400 {
			t.Fatalf("非法 resources 配置应 400：body=%v got=%d", bad, code)
		}
	}
}

// ---- C2：高版本备份替换前拒绝；替换后迁移失败自动回滚并返回 pre-restore ----

func TestR3Fix_C2_RestoreVersionAndRollback(t *testing.T) {
	// 生成一份明文快照并返回其路径/名称；备份目录跟随临时 DB 所在目录。
	mkPlainBackup := func(t *testing.T, s *Server) string {
		t.Helper()
		if code, body := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false}); code != 200 {
			t.Fatalf("关闭备份加密失败：%d %v", code, body)
		}
		code, body := post(t, s, "/api/backup", map[string]any{})
		if code != 200 {
			t.Fatalf("创建明文快照失败：%d %v", code, body)
		}
		p, _ := body["path"].(string)
		if p == "" {
			t.Fatalf("备份响应缺 path：%v", body)
		}
		return p
	}
	setVersion := func(t *testing.T, path string, v int) {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatalf("open backup db: %v", err)
		}
		defer db.Close()
		if _, err := db.Exec(`UPDATE meta SET value=? WHERE key='schemaVersion'`, v); err != nil {
			t.Fatalf("set schemaVersion=%d: %v", v, err)
		}
	}
	copyToName := func(t *testing.T, src, name string) string {
		t.Helper()
		dst := filepath.Join(filepath.Dir(src), name)
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return dst
	}
	stateVersion := func(t *testing.T, s *Server) int {
		t.Helper()
		v, err := store.SchemaVersionAt(s.Store.Path())
		if err != nil {
			t.Fatalf("read main schema: %v", err)
		}
		return v
	}

	// 1) 高版本（schema 999）：替换前拒绝；主库内容/版本不变；不产生 pre-restore。
	t.Run("high_version_rejected_before_replace", func(t *testing.T) {
		s := newTestServer(t, freeState(), goodProbe())
		id := createForegroundTask(t, s, "C2-原始任务", false)
		_ = id
		r3fixAway(s)
		src := mkPlainBackup(t, s)
		setVersion(t, src, 999)
		hv := copyToName(t, src, "arbiter-20261130-100001.db")
		beforeTasks := len(mustStateTasks(t, s))
		_, beforeBackups := getDesktop(t, s, "/api/backups")
		beforeN := len(beforeBackups["items"].([]any))

		code, body := post(t, s, "/api/restore", map[string]any{"name": filepath.Base(hv)})
		if code != 400 || body["error"] != "unsupported_backup_version" {
			t.Fatalf("高版本应 400 unsupported_backup_version，实际 %d %v", code, body)
		}
		if body["backupSchema"] != float64(999) || body["currentSchema"] != float64(2) {
			t.Fatalf("应返回 backupSchema/currentSchema：%v", body)
		}
		if got := stateVersion(t, s); got != 2 {
			t.Fatalf("主库 schema 应仍为 2，实际 %d", got)
		}
		if afterTasks := len(mustStateTasks(t, s)); afterTasks != beforeTasks {
			t.Fatalf("主库任务数不应变化：before=%d after=%d", beforeTasks, afterTasks)
		}
		_, afterBackups := getDesktop(t, s, "/api/backups")
		if afterN := len(afterBackups["items"].([]any)); afterN != beforeN {
			t.Fatalf("替换前拒绝不应产生新 pre-restore：before=%d after=%d", beforeN, afterN)
		}
	})

	// 2) 低版本（schema 1）替换成功、迁移失败（测试钩子）→ 自动回滚到 pre-restore；
	//    响应 500 带 preRestoreBackup/rolledBack=true；主库内容/版本回到恢复前。
	t.Run("migration_failure_rolls_back", func(t *testing.T) {
		s := newTestServer(t, freeState(), goodProbe())
		r3fixAway(s)
		// 两个标记任务，确保快照有内容
		for _, title := range []string{"C2-任务A", "C2-任务B"} {
			code, body := post(t, s, "/api/tasks", map[string]any{"title": title, "resources": map[string]int{"cpu": 1}, "durationMin": 30})
			if code != 200 {
				t.Fatalf("create %s: %d %v", title, code, body)
			}
		}
		src := mkPlainBackup(t, s)
		setVersion(t, src, 1)
		old := copyToName(t, src, "arbiter-20261130-100002.db")
		before := mustStateTasks(t, s)
		store.SetMigrationFailHookForTest(func(v int, dir string) error {
			if v == 2 && dir == "up" {
				return errors.New("注入：v2 迁移失败")
			}
			return nil
		})
		defer store.SetMigrationFailHookForTest(nil)

		code, body := post(t, s, "/api/restore", map[string]any{"name": filepath.Base(old)})
		if code != 500 || body["error"] != "restore_migration_failed" {
			t.Fatalf("迁移失败应 500 restore_migration_failed，实际 %d %v", code, body)
		}
		if body["rolledBack"] != true {
			t.Fatalf("应自动回滚并返回 rolledBack=true：%v", body)
		}
		pre, _ := body["preRestoreBackup"].(string)
		if pre == "" {
			t.Fatalf("失败响应应返回 preRestoreBackup：%v", body)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(src), pre)); err != nil {
			t.Fatalf("pre-restore 文件应存在：%s: %v", pre, err)
		}
		if got := stateVersion(t, s); got != 2 {
			t.Fatalf("回滚后主库 schema 应回到 2，实际 %d", got)
		}
		after := mustStateTasks(t, s)
		if len(after) != len(before) {
			t.Fatalf("回滚后任务数应恢复：before=%d after=%d", len(before), len(after))
		}
		for i := range before {
			if before[i] != after[i] {
				t.Fatalf("回滚后任务不一致：before=%v after=%v", before, after)
			}
		}
	})
}

func mustStateTasks(t *testing.T, s *Server) []string {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(st.Tasks))
	for i := range st.Tasks {
		out = append(out, st.Tasks[i].ID+"|"+st.Tasks[i].Title+"|"+string(st.Tasks[i].Status))
	}
	return out
}

// ---- C3：对外状态/409 最小披露；受信桌面保留必要展示 ----

func TestR3Fix_C3_ExternalMinimalDisclosure(t *testing.T) {
	st := freeState()
	st.Timetable.Blocks = []core.Block{{ID: "cal1", Label: "R3-CAL-TITLE", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "08:00", End: "09:00", Policy: core.PolicyFree}}
	s := newTestServer(t, st, goodProbe())
	// 合成敏感标记：路径/参数放在标题、设备标记放在 batchId
	title := "R3-MARKER-PATH-C:/Users/R3-SYNTH/secret.txt --token R3-MARKER-ARG"
	code, tb := post(t, s, "/api/tasks", map[string]any{"title": title, "resources": map[string]int{"cpu": 1}, "durationMin": 30, "batchId": "R3-MARKER-DEVICE-9c1e"})
	if code != 200 {
		t.Fatalf("create marker task: %d %v", code, tb)
	}

	// 外部（非桌面）state：标题/标签脱敏、硬件/设备事实不回传；batchId 作为协议键保留。
	code, ext := get(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("external state: %d", code)
	}
	extTasks := ext["tasks"].([]any)
	tm := extTasks[0].(map[string]any)
	if tm["title"] != "[redacted]" {
		t.Fatalf("外部 state 任务标题应脱敏，实际 %v", tm["title"])
	}
	if tm["batchId"] != "R3-MARKER-DEVICE-9c1e" {
		t.Fatalf("batchId 作为协议幂等键应保留，实际 %v", tm["batchId"])
	}
	cal := ext["calendar"].([]any)
	if cm, ok := cal[0].(map[string]any); !ok || cm["title"] != "[redacted]" {
		t.Fatalf("外部 state 日历标题应脱敏，实际 %v", cal)
	}
	if dev, ok := ext["devices"].(map[string]any); !ok || dev["redacted"] != true {
		t.Fatalf("外部 state 设备事实应脱敏，实际 %v", ext["devices"])
	}
	// R3-V3 C16：外部 gpuCards 改为 {redacted:true}（不是空数组），便于 MCP 区分“未披露”与“无卡”。
	if cards, ok := ext["gpuCards"].(map[string]any); !ok || cards["redacted"] != true {
		t.Fatalf("外部 state gpuCards 应为 {redacted:true}，实际 %v", ext["gpuCards"])
	}
	if topo, ok := ext["cpuTopology"].(map[string]any); !ok || topo["redacted"] != true {
		t.Fatalf("外部 state CPU 拓扑应脱敏，实际 %v", ext["cpuTopology"])
	}
	// 受信桌面：完整标题/设备仍可见（受信桌面必要展示另判）。
	code, desk := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("desktop state: %d", code)
	}
	if dt := desk["tasks"].([]any)[0].(map[string]any); dt["title"] != title {
		t.Fatalf("受信桌面应保留完整任务标题，实际 %v", dt["title"])
	}
	if dev, ok := desk["devices"].(map[string]any); ok && dev["redacted"] == true {
		t.Fatalf("受信桌面不应看到脱敏 devices：%v", desk["devices"])
	}

	// 409 拒绝响应：外部（postAgent）不含原始窗口标题；受信桌面（post）保留必要展示。
	mkFg := func() string {
		code, body := post(t, s, "/api/tasks", map[string]any{"title": "前台拒绝-C3", "resources": map[string]int{"foreground": 1, "cpu": 1}, "durationMin": 10})
		if code != 200 {
			t.Fatalf("create fg: %d %v", code, body)
		}
		id := body["task"].(map[string]any)["id"].(string)
		// freeState：前台任务创建即 approved，无需 approve
		return id
	}
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "winword.exe", Title: "年度报告.docx"})
	fgID := mkFg()
	code, ab := postAgent(t, s, "/api/acquire", map[string]any{"id": fgID, "ttlMin": 5})
	if code != 409 || ab["code"] != "foreground_user_other" {
		t.Fatalf("外部 acquire 应 409 foreground_user_other：%d %v", code, ab)
	}
	fg := ab["foreground"].(map[string]any)
	if fg["title"] != "[redacted]" {
		t.Fatalf("外部 409 不应含原始窗口标题，实际 %v", fg["title"])
	}
	// 桌面请求仍能拿到窗口标题（保留必要展示）
	fgID2 := mkFg()
	code, db := post(t, s, "/api/acquire", map[string]any{"id": fgID2, "ttlMin": 5})
	if code != 409 || db["code"] != "foreground_user_other" {
		t.Fatalf("桌面 acquire 应 409 foreground_user_other：%d %v", code, db)
	}
	if dfg := db["foreground"].(map[string]any); dfg["title"] != "年度报告.docx" {
		t.Fatalf("受信桌面 409 应保留窗口标题，实际 %v", dfg["title"])
	}
}

// ---- A4：只向实际短缺资源的持有者让路；超总量直接拒绝 ----

func TestR3Fix_A4_BlockersAndYieldTargets(t *testing.T) {
	mkState := func() *core.State {
		return &core.State{
			Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
		}
	}
	mk := func(t *testing.T, s *Server, title string, res map[string]int, prio string, manual bool) (string, int, map[string]any) {
		t.Helper()
		code, body := post(t, s, "/api/tasks", map[string]any{"title": title, "resources": res, "durationMin": 30, "priority": prio, "manual": manual})
		if code != 200 {
			t.Fatalf("create %q: %d %v", title, code, body)
		}
		id := body["task"].(map[string]any)["id"].(string)
		ac, ab := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 20})
		return id, ac, ab
	}
	yielded := func(t *testing.T, s *Server) map[string]bool {
		t.Helper()
		_, st := getDesktop(t, s, "/api/state")
		out := map[string]bool{}
		for _, x := range st["leases"].([]any) {
			m := x.(map[string]any)
			if m["yieldRequested"] != nil {
				out[m["taskId"].(string)] = true
			}
		}
		return out
	}
	holders := func(body map[string]any) []map[string]any {
		out := []map[string]any{}
		if hs, ok := body["holders"].([]any); ok {
			for _, h := range hs {
				out = append(out, h.(map[string]any))
			}
		}
		return out
	}

	// 场景1：CPU 2 已用1（持有者 A：manual/P1，不可让路）；GPU 1 已用1（B：P2 可让路）；请求者 P0 要 cpu1+gpu1
	// 期望：CPU 尚余 1 → A 不是 blocker；只向 B 发让路（yield_requested），不得 blocked_by_non_yieldable。
	t.Run("spare_cpu_holder_not_a_blocker", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		aID, ac, ab := mk(t, s, "CPU持有者-手工", map[string]int{"cpu": 1}, "P1", true)
		if ac != 200 {
			t.Fatalf("A acquire: %d %v", ac, ab)
		}
		bID, bc, bb := mk(t, s, "GPU持有者-P2", map[string]int{"gpu": 1}, "P2", false)
		if bc != 200 {
			t.Fatalf("B acquire: %d %v", bc, bb)
		}
		_, rc, rb := mk(t, s, "请求者-cpu1+gpu1", map[string]int{"cpu": 1, "gpu": 1}, "P0", false)
		if rc != 409 || rb["error"] != "yield_requested" {
			t.Fatalf("应 409 yield_requested（只让 GPU 持有者），实际 %d %v", rc, rb)
		}
		hs := holders(rb)
		if len(hs) != 1 || hs[0]["taskId"] != bID {
			t.Fatalf("holders 应只含 GPU 持有者 B，实际 %v", hs)
		}
		y := yielded(t, s)
		if !y[bID] || y[aID] {
			t.Fatalf("应只向 B 写 yieldRequested；实际 %v", y)
		}
	})

	// 场景2：A=P2 cpu1、B=P3 gpu1、请求者 P0 要 cpu1+gpu1 → 只向 B 发让路
	t.Run("both_yieldable_only_shortage", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		aID, ac, ab := mk(t, s, "CPU持有者-P2", map[string]int{"cpu": 1}, "P2", false)
		if ac != 200 {
			t.Fatalf("A acquire: %d %v", ac, ab)
		}
		bID, bc, bb := mk(t, s, "GPU持有者-P3", map[string]int{"gpu": 1}, "P3", false)
		if bc != 200 {
			t.Fatalf("B acquire: %d %v", bc, bb)
		}
		_, rc, rb := mk(t, s, "请求者-cpu1+gpu1", map[string]int{"cpu": 1, "gpu": 1}, "P0", false)
		if rc != 409 || rb["error"] != "yield_requested" {
			t.Fatalf("应 409 yield_requested，实际 %d %v", rc, rb)
		}
		hs := holders(rb)
		if len(hs) != 1 || hs[0]["taskId"] != bID {
			t.Fatalf("holders 应只含 GPU 持有者 B，实际 %v", hs)
		}
		y := yielded(t, s)
		if y[aID] {
			t.Fatalf("CPU 持有者 A 不应被要求让路；实际 %v", y)
		}
		if !y[bID] {
			t.Fatalf("GPU 持有者 B 应收到让路；实际 %v", y)
		}
	})

	// 场景3：A=P2 占 cpu1；请求者 P0 要 cpu3 > 总容量 2 → 直接拒绝，不向 A 发无效让路
	t.Run("need_over_total_rejects_without_yield", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		_, ac, ab := mk(t, s, "CPU持有者-P2", map[string]int{"cpu": 1}, "P2", false)
		if ac != 200 {
			t.Fatalf("A acquire: %d %v", ac, ab)
		}
		_, rc, rb := mk(t, s, "超额请求-cpu3", map[string]int{"cpu": 3}, "P0", false)
		if rc != 409 || rb["error"] != "resource_busy" {
			t.Fatalf("超总量应 409 resource_busy，实际 %d %v", rc, rb)
		}
		if rb["overCapacity"] != true {
			t.Fatalf("应带 overCapacity=true，实际 %v", rb)
		}
		if hs := holders(rb); len(hs) != 0 {
			t.Fatalf("超总量不应有 holders，实际 %v", hs)
		}
		if y := yielded(t, s); len(y) != 0 {
			t.Fatalf("超总量不应写 yieldRequested，实际 %v", y)
		}
	})
}
