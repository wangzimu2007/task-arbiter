package api

// R3-V8 / C1 R3-V7 复审 §2.1–2.2：
//   - 反向核对债务 RestoreLeaseID：能找到目标时必须属于本债务（TaskID=债务 ID 且无同 ID 任务）；
//     错指普通任务租约、两债务错指同租约拒绝；目标已过期/消失（历史债务）仍允许。
//   - 归还租约复用（repay-start）与释放（done）前核对实际归属，错绑不误复用/误删。
//   - 归还进行中/未到期租约存在时人工清除（debts/delete）拒绝，避免只删债务留下孤儿租约；
//     旧行为（只删债务留租约）留下的孤儿仍由共享 VerifyBusinessRelations 拒绝。
// 仅临时 DB/httptest；不碰生产。

import (
	"errors"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func TestR3V8_C32_ReverseLeaseOwnershipTable(t *testing.T) {
	task := core.Task{ID: "task-1", Status: core.TaskPending}
	normal := core.Lease{ID: "lease-normal", TaskID: "task-1"}
	legal := core.Lease{ID: "lease-repay", TaskID: "debt-1"}
	taskDebtID := core.Task{ID: "debt-1", Status: core.TaskPending}
	cases := []struct {
		name   string
		tasks  []core.Task
		leases []core.Lease
		debts  []core.Debt
		wantOK bool
	}{
		{"normal task lease only", []core.Task{task}, []core.Lease{normal}, nil, true},
		{"correct repayment backref", []core.Task{task}, []core.Lease{legal}, []core.Debt{{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-repay"}}, true},
		{"debt points to normal task lease", []core.Task{task}, []core.Lease{normal}, []core.Debt{{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-normal"}}, false},
		{"two debts point to same lease", []core.Task{task}, []core.Lease{legal}, []core.Debt{
			{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-repay"},
			{ID: "debt-2", State: core.DebtRepaying, RestoreLeaseID: "lease-repay"},
		}, false},
		{"target missing allowed for history", []core.Task{task}, []core.Lease{normal}, []core.Debt{{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-gone"}}, true},
		{"owned expired repayment lease allowed", []core.Task{task}, []core.Lease{{ID: "lease-expired", TaskID: "debt-9", Expired: true}}, []core.Debt{{ID: "debt-9", State: core.DebtRepaying, RestoreLeaseID: "lease-expired"}}, true},
		{"debt points to expired normal task lease rejected", []core.Task{task}, []core.Lease{{ID: "lease-expired-normal", TaskID: "task-1", Expired: true}}, []core.Debt{{ID: "debt-8", State: core.DebtRepaying, RestoreLeaseID: "lease-expired-normal"}}, false},
		{"same-ID task makes target a normal lease", []core.Task{task, taskDebtID}, []core.Lease{{ID: "lease-x", TaskID: "debt-1"}}, []core.Debt{{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-x"}}, false},
		{"open debt points to own repayment-ish lease", []core.Task{task}, []core.Lease{legal}, []core.Debt{{ID: "debt-1", State: "open", RestoreLeaseID: "lease-repay"}}, false},
		{"two correct repayment leases", []core.Task{task}, []core.Lease{legal, {ID: "lease-repay2", TaskID: "debt-2"}}, []core.Debt{
			{ID: "debt-1", State: core.DebtRepaying, RestoreLeaseID: "lease-repay"},
			{ID: "debt-2", State: core.DebtRepaying, RestoreLeaseID: "lease-repay2"},
		}, true},
	}
	for _, c := range cases {
		st := &core.State{Tasks: c.tasks, Leases: c.leases, Debts: c.debts, Resources: map[string]core.Resource{}}
		err := store.VerifyBusinessRelations(st)
		if c.wantOK && err != nil {
			t.Errorf("%s: expected OK, got %v", c.name, err)
		}
		if !c.wantOK && err == nil {
			t.Errorf("%s: expected rejection, got nil", c.name)
		}
	}
}

func TestR3V8_DebtRepayReuseAndDoneRejectMismatchedLease(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	debtID := addDebt(t, s, 5)
	// 合成“普通任务 task-owner 持有 lease-owner，而债务 debtID 的 RestoreLeaseID 错指它”的损坏副本。
	if err := s.Store.Update(func(st *core.State) error {
		st.Tasks = append(st.Tasks, core.Task{ID: "task-owner", Status: core.TaskPending})
		st.Leases = append(st.Leases, core.Lease{ID: "lease-owner", TaskID: "task-owner", Title: "owner", Resources: map[string]int{"cpu": 1}})
		for i := range st.Debts {
			if st.Debts[i].ID == debtID {
				st.Debts[i].State = core.DebtRepaying
				st.Debts[i].RestoreLeaseID = "lease-owner"
				return nil
			}
		}
		return errors.New("debt not found")
	}); err != nil {
		t.Fatal(err)
	}

	code, body := post(t, s, "/api/debts/repay-start", map[string]any{"id": debtID})
	if code != 409 || body["error"] != "debt_lease_mismatch" {
		t.Fatalf("repay-start must reject mismatched lease, got %d %v", code, body)
	}
	code, body = post(t, s, "/api/debts/done", map[string]any{"id": debtID, "ok": true})
	if code != 409 || body["error"] != "debt_lease_mismatch" {
		t.Fatalf("debts/done must reject mismatched lease, got %d %v", code, body)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	foundTaskLease := false
	for i := range st.Leases {
		if st.Leases[i].ID == "lease-owner" && st.Leases[i].TaskID == "task-owner" {
			foundTaskLease = true
		}
	}
	if !foundTaskLease {
		t.Fatalf("normal task lease must not be reused/removed by mismatched debt: %+v", st.Leases)
	}
	foundDebt := false
	for i := range st.Debts {
		if st.Debts[i].ID == debtID && st.Debts[i].RestoreLeaseID == "lease-owner" {
			foundDebt = true
		}
	}
	if !foundDebt {
		t.Fatalf("mismatched debt must not be silently completed/deleted: %+v", st.Debts)
	}
}

func TestR3V8_DebtDeleteDuringRepayRejected(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	debtID, leaseID := r3v7StartRepay(t, s)

	// 归还中人工清除：拒绝，不留下孤儿。
	code, body := post(t, s, "/api/debts/delete", map[string]any{"id": debtID})
	if code != 409 || body["error"] != "debt_repaying" {
		t.Fatalf("delete during repayment must be rejected, got %d %v", code, body)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Debts) != 1 || st.Debts[0].ID != debtID || st.Debts[0].State != core.DebtRepaying || st.Debts[0].RestoreLeaseID != leaseID {
		t.Fatalf("rejected delete must keep debt/repayment state: %+v", st.Debts)
	}
	if err := store.VerifyBusinessRelations(st); err != nil {
		t.Fatalf("state after rejected delete must stay valid: %v", err)
	}
	// 再备份可用（状态仍一致）；不在这里执行恢复。
	if _, path := r3v6PlainBackup(t, s); path == "" {
		t.Fatalf("backup after rejected delete failed")
	}

	// 合成“旧清除行为”（只删债务、留下归还租约）：共享校验必须拒绝该孤儿。
	if err := s.Store.Update(func(st *core.State) error {
		for i := range st.Debts {
			if st.Debts[i].ID == debtID {
				st.Debts = append(st.Debts[:i], st.Debts[i+1:]...)
				return nil
			}
		}
		return errors.New("debt not found")
	}); err != nil {
		t.Fatal(err)
	}
	st, err = s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyBusinessRelations(st); err == nil {
		t.Fatalf("old clear (delete debt only) must leave an orphan lease rejected by shared verification")
	}

	// 非归还中的普通债务仍可人工清除（保留原行为）。
	s2 := newTestServer(t, reservedState(), goodProbe())
	plainID := addDebt(t, s2, 5)
	if code, body := post(t, s2, "/api/debts/delete", map[string]any{"id": plainID}); code != 200 {
		t.Fatalf("ordinary debt delete must still work: %d %v", code, body)
	}
	st2, err := s2.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st2.Debts) != 0 || len(st2.Leases) != 0 {
		t.Fatalf("ordinary delete should remove debt and leave no lease: debts=%d leases=%d", len(st2.Debts), len(st2.Leases))
	}
}
