package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func addDebt(t *testing.T, s *Server, amount float64) string {
	t.Helper()
	code, body := post(t, s, "/api/debts", map[string]any{
		"resource": map[string]any{"kind": "vram", "amountGB": amount, "label": "strata"},
	})
	if code != 200 {
		t.Fatalf("建令牌失败：%d %v", code, body)
	}
	return body["debt"].(map[string]any)["id"].(string)
}

func TestRepayStartCreatesLease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id := addDebt(t, s, 5)

	code, body := post(t, s, "/api/debts/repay-start", map[string]any{"id": id})
	if code != 200 {
		t.Fatalf("试还失败：%d %v", code, body)
	}
	lease := body["lease"].(map[string]any)
	if lease["taskId"] != id {
		t.Fatalf("还原租约的 taskId 应该是令牌 id：%v", lease["taskId"])
	}
	if lease["resources"].(map[string]any)["gpu"] != float64(1) {
		t.Fatalf("还原租约应占 gpu：%v", lease["resources"])
	}

	// 幂等：第二次复用同一个租约
	code, body2 := post(t, s, "/api/debts/repay-start", map[string]any{"id": id})
	if code != 200 || body2["reused"] != true {
		t.Fatalf("应复用租约：%d %v", code, body2)
	}
	if body2["lease"].(map[string]any)["id"] != lease["id"] {
		t.Fatalf("复用的租约 id 应一致")
	}

	// 令牌状态变 repaying
	_, st := getDesktop(t, s, "/api/state")
	debt := st["debts"].([]any)[0].(map[string]any)
	if debt["state"] != "repaying" {
		t.Fatalf("令牌状态应 repaying：%v", debt["state"])
	}
}

func TestRepayNotEnoughVram(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id := addDebt(t, s, 40) // 总共 24GB，装不下
	code, body := post(t, s, "/api/debts/repay-start", map[string]any{"id": id})
	if code != 409 || body["error"] != "not_repayable" {
		t.Fatalf("应 not_repayable：%d %v", code, body)
	}
	if body["repayRequested"] != true {
		t.Fatalf("失败应打上 repayRequested")
	}
	// 没建租约
	_, st := getDesktop(t, s, "/api/state")
	if len(st["leases"].([]any)) != 0 {
		t.Fatalf("失败不该建租约")
	}
}

func TestDebtDueAndTake(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	small := addDebt(t, s, 5)

	code, body := getDesktop(t, s, "/api/debts/due")
	if code != 200 {
		t.Fatalf("due 失败：%d", code)
	}
	due := body["due"].([]any)
	if len(due) != 1 {
		t.Fatalf("5GB 那条能还，实际 %d 条", len(due))
	}
	if due[0].(map[string]any)["debt"].(map[string]any)["id"] != small {
		t.Fatalf("due 里应是能还的那条")
	}

	// 再加一条 40GB：两条加起来装不下，due 应该变空（归还也要看"别的令牌占着多少"）
	addDebt(t, s, 40)
	_, body = getDesktop(t, s, "/api/debts/due")
	if len(body["due"].([]any)) != 0 {
		t.Fatalf("两条都装不下时 due 应为空，实际 %d", len(body["due"].([]any)))
	}

	// take：arbiter 代持 → 任务
	code, body = post(t, s, "/api/debts/take", map[string]any{"taskId": "task-abc", "taskName": "训练"})
	if code != 200 {
		t.Fatalf("take 失败：%d %v", code, body)
	}
	taken := body["taken"].([]any)
	if len(taken) != 2 {
		t.Fatalf("两条都该被接手，实际 %d", len(taken))
	}
	_, st := getDesktop(t, s, "/api/state")
	for _, d := range st["debts"].([]any) {
		m := d.(map[string]any)
		if m["holder"] != "task-abc" {
			t.Fatalf("holder 应变成 task-abc：%v", m["holder"])
		}
	}
}

func TestRequestRepayOnlyFlags(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id := addDebt(t, s, 5)
	code, body := post(t, s, "/api/debts/request-repay", map[string]any{"id": id})
	if code != 200 {
		t.Fatalf("打标记失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	debt := st["debts"].([]any)[0].(map[string]any)
	if debt["repayRequested"] != true {
		t.Fatalf("应打上标记")
	}
	if len(st["leases"].([]any)) != 0 {
		t.Fatalf("只打标记，不该建租约")
	}
}

var _ = core.DebtRepaying

func TestDebtDoneReleasesRestoreLease(t *testing.T) {
	// 回归：令牌还完后必须把 5 分钟还原租约一起释放，否则白占 gpu 槽
	s := newTestServer(t, freeState(), goodProbe())
	id := addDebt(t, s, 5)
	if code, body := post(t, s, "/api/debts/repay-start", map[string]any{"id": id}); code != 200 {
		t.Fatalf("试还失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	if len(st["leases"].([]any)) != 1 {
		t.Fatalf("试还后应有 1 条还原租约")
	}
	if code, body := post(t, s, "/api/debts/done", map[string]any{"id": id, "ok": true}); code != 200 {
		t.Fatalf("销账失败：%d %v", code, body)
	}
	_, st = getDesktop(t, s, "/api/state")
	if len(st["leases"].([]any)) != 0 {
		t.Fatalf("销账后应释放还原租约，实际还剩 %d 条", len(st["leases"].([]any)))
	}
	if len(st["debts"].([]any)) != 0 {
		t.Fatalf("令牌应删除")
	}
}
