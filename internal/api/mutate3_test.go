package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestProtectedCRUDAndDefaults(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/protected", map[string]any{
		"name": "RustDesk", "match": "RustDesk", "kind": "both",
	})
	if code != 200 {
		t.Fatalf("新增保护项失败：%d %v", code, body)
	}
	item := body["entry"].(map[string]any)
	if item["match"] != "RustDesk" {
		t.Fatalf("match 应保留原样（v1 不转小写）：%v", item["match"])
	}

	// 默认三项幂等：重复调用不重复添加
	for i := 0; i < 2; i++ {
		if code, body = post(t, s, "/api/protected/defaults", nil); code != 200 {
			t.Fatalf("恢复默认失败：%d %v", code, body)
		}
	}
	_, st := getDesktop(t, s, "/api/state")
	items := st["protected"].([]any)
	// RustDesk 已存在，再补 ToDesk / Tailscale = 3
	if len(items) != 3 {
		t.Fatalf("默认项应幂等，实际 %d 条", len(items))
	}

	id := item["id"].(string)
	if code, body = post(t, s, "/api/protected/delete", map[string]any{"id": id}); code != 200 {
		t.Fatalf("删除失败：%d %v", code, body)
	}
	if code, _ = post(t, s, "/api/protected/delete", map[string]any{"id": id}); code != 404 {
		t.Fatalf("重复删除应 404，got %d", code)
	}
}

func TestSigninWindowCRUD(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/signin", map[string]any{
		"title": "早签到", "days": []int{1, 2, 3, 4, 5}, "start": "07:20", "end": "07:50",
	})
	if code != 200 {
		t.Fatalf("新建签到窗口失败：%d %v", code, body)
	}
	id := body["window"].(map[string]any)["id"].(string)
	_, st := getDesktop(t, s, "/api/state")
	if len(st["signinWindows"].([]any)) != 1 {
		t.Fatalf("签到窗口没落库")
	}
	if code, body = post(t, s, "/api/signin/delete", map[string]any{"id": id}); code != 200 {
		t.Fatalf("删除失败：%d %v", code, body)
	}
	if code, _ = post(t, s, "/api/signin/delete", map[string]any{"id": id}); code != 404 {
		t.Fatalf("重复删除应 404")
	}
}

func TestSigninWindowBlocksForegroundViaAPI(t *testing.T) {
	// 建一个覆盖全天的签到窗口，前端任务应被 signin_window 拦住
	s := newTestServer(t, freeState(), goodProbe())
	if code, body := post(t, s, "/api/signin", map[string]any{
		"title": "全天窗口", "days": []int{1, 2, 3, 4, 5, 6, 7}, "start": "00:00", "end": "24:00",
	}); code != 200 {
		t.Fatalf("建窗口失败：%d %v", code, body)
	}
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "前台任务", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": id})
	if code != 409 || body["error"] != "signin_window" {
		t.Fatalf("应被签到窗口拦住：%d %v", code, body)
	}
	// 签到任务本身不受影响
	_, body = post(t, s, "/api/tasks", map[string]any{
		"title": "签到", "kind": "signin", "resources": map[string]int{"foreground": 1},
	})
	if code, body = post(t, s, "/api/acquire", map[string]any{"id": body["task"].(map[string]any)["id"]}); code != 200 {
		t.Fatalf("签到任务不该被拦：%d %v", code, body)
	}
}

func TestDebtsLifecycle(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/debts", map[string]any{
		"holder": "arbiter", "holderName": "vram-prep",
		"resource": map[string]any{"kind": "vram", "amountGB": 19.5, "backend": "chat", "model": "strata"},
	})
	if code != 200 {
		t.Fatalf("建令牌失败：%d %v", code, body)
	}
	debt := body["debt"].(map[string]any)
	if debt["state"] != "open" {
		t.Fatalf("新令牌应 open：%v", debt["state"])
	}
	// 借出未还要体现在 ledger
	_, st := getDesktop(t, s, "/api/state")
	vram := st["ledger"].(map[string]any)["vram"].(map[string]any)
	if vram["reservedGB"] != 19.5 {
		t.Fatalf("reservedGB 应为 19.5：%v", vram["reservedGB"])
	}
	// 非法金额
	if code, _ = post(t, s, "/api/debts", map[string]any{
		"resource": map[string]any{"kind": "vram", "amountGB": -1},
	}); code != 400 {
		t.Fatalf("负金额应 400")
	}
	// 还完
	id := debt["id"].(string)
	if code, body = post(t, s, "/api/debts/done", map[string]any{"id": id, "ok": true}); code != 200 {
		t.Fatalf("销账失败：%d %v", code, body)
	}
	_, st = getDesktop(t, s, "/api/state")
	if len(st["debts"].([]any)) != 0 {
		t.Fatalf("销账后不该有令牌")
	}
	if code, _ = post(t, s, "/api/debts/done", map[string]any{"id": id, "ok": true}); code != 404 {
		t.Fatalf("重复销账应 404")
	}
}

func TestFreeSlots(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/free-slots", nil)))
	if rec.Code != 200 {
		t.Fatalf("free-slots 失败：%d", rec.Code)
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	slots := body["slots"].(map[string]any)
	gpu := slots["gpu"].(map[string]any)
	if gpu["capacity"] != float64(1) || gpu["free"] != float64(1) {
		t.Fatalf("gpu 空闲槽不对：%v", gpu)
	}
	// 占一个之后应减少
	_, b := post(t, s, "/api/tasks", map[string]any{
		"title": "占位", "resources": map[string]int{"gpu": 1},
	})
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": b["task"].(map[string]any)["id"]}); code != 200 {
		t.Fatalf("申请失败")
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/free-slots", nil)))
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	slots = body["slots"].(map[string]any)
	gpu = slots["gpu"].(map[string]any)
	if gpu["used"] != float64(1) || gpu["free"] != float64(0) {
		t.Fatalf("占用后应 used=1 free=0：%v", gpu)
	}
}

var _ = core.DebtOpen
