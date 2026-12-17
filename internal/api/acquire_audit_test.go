package api

import (
	"testing"
)

// acquire 409 必须写一条 acquire_rejected，含 code/decision/canRun；正常 200 不写。
func TestAcquireRejectedAudit(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	id := createForegroundTask(t, s, "审计 409", false)

	code, body := post(t, s, "/api/acquire", map[string]any{"id": id})
	if code != 409 {
		t.Fatalf("保留段内 pending acquire 应 409：%d %v", code, body)
	}
	events := recentEventsByKind(t, s, "acquire_rejected")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 acquire_rejected，实际 %d：%+v", len(events), events)
	}
	f := events[0].Fields
	if f["taskId"] != id {
		t.Fatalf("taskId 不符：%v", f)
	}
	if f["code"] == "" || f["code"] == nil {
		t.Fatalf("审计缺少 code：%v", f)
	}
	if f["canRun"] != false {
		t.Fatalf("canRun 应为 false：%v", f)
	}
	if f["decision"] == nil {
		t.Fatalf("审计缺少 decision：%v", f)
	}
}

func TestAcquireSuccessNoRejectedAudit(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	r3fixAway(s)
	id := createForegroundTask(t, s, "正常 acquire", false)

	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
		t.Fatalf("正常 acquire 应 200：%d %v", code, body)
	}
	if events := recentEventsByKind(t, s, "acquire_rejected"); len(events) != 0 {
		t.Fatalf("200 路径不应写 acquire_rejected：%+v", events)
	}
}
