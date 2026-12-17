package api

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestCurrentAwayAndReserved(t *testing.T) {
	st := freeState()
	st.Timetable = core.Timetable{
		TermStart:     "2026-08-24",
		DefaultPolicy: core.PolicyFree,
		Blocks: []core.Block{
			{ID: "c1", Days: []int{1}, Start: "08:00", End: "12:00",
				Policy: core.PolicyFree, Label: "高数"},
			{ID: "r1", Days: []int{1}, Start: "09:00", End: "24:00",
				Policy: core.PolicyBusy, Label: "晚上保留"},
		},
	}
	s := newTestServer(t, st, goodProbe())
	_, body := getDesktop(t, s, "/api/state")

	// 10:00 周一：课表 08-12（240 分钟）比保留段 09-24（900 分钟）窄 → 课表胜
	away := body["currentAway"].(map[string]any)
	if away["title"] != "高数" {
		t.Fatalf("currentAway 应是课表：%v", away)
	}
	if body["mode"] != "available" {
		t.Fatalf("课表块更窄，mode 应 available：%v", body["mode"])
	}

	// 13:00 时课表结束，保留段生效
	s.Now = func() time.Time { return time.Date(2026, 11, 30, 13, 0, 0, 0, time.Local) }
	_, body = getDesktop(t, s, "/api/state")
	if body["currentAway"] != nil {
		t.Fatalf("13:00 不该有 currentAway：%v", body["currentAway"])
	}
	resv := body["currentReserved"].(map[string]any)
	if resv["title"] != "晚上保留" {
		t.Fatalf("currentReserved 应是保留段：%v", resv)
	}
	if body["mode"] != "reserved" {
		t.Fatalf("mode 应 reserved：%v", body["mode"])
	}
}

func TestCurrentReservedNilWhenFree(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := getDesktop(t, s, "/api/state")
	if body["currentReserved"] != nil || body["currentAway"] != nil {
		t.Fatalf("空时间表不该有当前块：%v %v", body["currentAway"], body["currentReserved"])
	}
}

func TestAwayWindowsPendingExpired(t *testing.T) {
	st := freeState()
	st.Timetable = core.Timetable{
		DefaultPolicy: core.PolicyFree,
		Blocks: []core.Block{{ID: "c1", Days: []int{1}, Start: "08:00", End: "09:00",
			Policy: core.PolicyFree, Label: "课"}},
	}
	st.Tasks = []core.Task{{ID: "task-p", Title: "待批准", Status: core.TaskPending}}
	st.Leases = []core.Lease{{ID: "lease-e", TaskID: "task-old", Resources: map[string]int{"gpu": 1},
		Expired: true}}
	s := newTestServer(t, st, goodProbe())
	_, body := getDesktop(t, s, "/api/state")

	away := body["awayWindows"].([]any)
	// 窗口覆盖 8 天，周一会出现两次（今天 + 下周），v1 也是这样
	if len(away) != 2 {
		t.Fatalf("awayWindows 应有 2 条（8 天窗口里周一出现两次），实际 %d", len(away))
	}
	if away[0].(map[string]any)["title"] != "课" {
		t.Fatalf("awayWindows 内容不对：%v", away[0])
	}
	if len(body["pending"].([]any)) != 1 {
		t.Fatalf("pending 应有 1 条")
	}
	if len(body["expiredLeases"].([]any)) != 1 {
		t.Fatalf("expiredLeases 应有 1 条")
	}
}
