package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// 用户 manual 租约仍在时，新的 manual 任务可用 handoff 原子接管；旧任务 done，
// 同一时刻只保留一条前台租约，不双持有。
func TestForegroundHandoffReplacesManualLease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{
		OK: true, PID: 4242, Process: "zenlesszonezero.exe", Title: "绝区零",
	})
	oldID := createForegroundTask(t, s, "用户调试", true)
	code, body := post(t, s, "/api/acquire", map[string]any{
		"id": oldID, "ttlMin": 10, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != 200 {
		t.Fatalf("旧 manual 租约应建立：%d %v", code, body)
	}
	oldLease := body["lease"].(map[string]any)["id"].(string)

	newID := createForegroundTask(t, s, "模型接力", true)
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": newID, "ttlMin": 10, "foregroundIntent": "takeover",
		"targetPid": 4242, "handoffFromTaskId": oldID,
	})
	if code != 200 {
		t.Fatalf("handoff acquire 应成功：%d %v", code, body)
	}
	newLease := body["lease"].(map[string]any)
	if newLease["targetPid"] != float64(4242) || newLease["foregroundMode"] != "takeover" {
		t.Fatalf("新租约字段不对：%v", newLease)
	}
	if newLease["id"] == oldLease {
		t.Fatal("新旧租约不应相同")
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Leases) != 1 || st.Leases[0].TaskID != newID {
		t.Fatalf("handoff 后应只有新租约：%+v", st.Leases)
	}
	old := FindTaskForTest(t, s, oldID)
	if old.Status != "done" || old.LastResult != "handoff" || old.LeaseID != "" {
		t.Fatalf("旧任务收口不对：%+v", old)
	}
}

func FindTaskForTest(t *testing.T, s *Server, id string) *coreTaskView {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return &coreTaskView{Status: string(st.Tasks[i].Status), LastResult: st.Tasks[i].LastResult, LeaseID: st.Tasks[i].LeaseID}
		}
	}
	t.Fatalf("任务 %s 不存在", id)
	return nil
}

type coreTaskView struct {
	Status     string
	LastResult string
	LeaseID    string
}
