package api

import "testing"

// ---- T82：恢复令牌端点的 v1 兼容契约（审计 P0）----
//
// 这些断言是「字段被谁删了就立刻红」的夹具：
//
//	A1 GET /api/debts 返回 {debts, ledger, check}（是对象，不是数组）；
//	A2 GET /api/debts/due 元素**同时**有 v1 的 id/resource/snapshot/hint 与 v2 的 debt/freeRealGB；
//	A3 GET /api/state.debts[] 有 v1 的 repayable/repayHint/freeRealGB。
//
// 为什么盯着这几个字段：v1 消费方 `_debt.ps1` 读 $r.debts，`arbiter-executor.ps1`
// 读 $d.id / $d.snapshot；少一个字段不会报错，只会静默失效（显存令牌自动恢复链断）。

var (
	// v1 POST /api/debts 建出来的原始 debt 对象键集（server.py:1538-1558）。
	v1DebtKeys = []string{"id", "holder", "holderName", "chain", "resource", "snapshot",
		"state", "createdAt", "staleAfterMin", "repayRequested", "tries"}
	v1DebtResourceKeys = []string{"kind", "amountGB", "backend", "model", "port", "label"}
	// v1 GET /api/debts 的 check[id] 键集（注意是 hint，不是 repayHint）。
	v1DebtCheckKeys = []string{"repayable", "hint", "freeRealGB"}
	// v1 GET /api/debts/due 的元素键集（server.py:1077-1078）。
	v1DueKeys = []string{"id", "resource", "snapshot", "hint"}
	// v2 在 due 元素上额外保留的新字段（只增，不替换 v1 字段）。
	v2DueKeys = []string{"debt", "freeRealGB"}
	// v1 GET /api/state 的 debts[] 读时计算字段（public_state，server.py:900-906）。
	v1StateDebtKeys = []string{"repayable", "repayHint", "freeRealGB"}
)

// requireKeys 断言 map 至少包含这些键（新增字段不算破坏，删字段立刻红）。
func requireKeys(t *testing.T, what string, m map[string]any, keys []string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Fatalf("%s 缺字段 %q（v1 消费方会静默失效）：%v", what, k, m)
		}
	}
}

// exactKeys 断言 map 的键集与 v1 完全一致（多一个少一个都红；适合契约固定的 check 值）。
func exactKeys(t *testing.T, what string, m map[string]any, want []string) {
	t.Helper()
	if len(m) != len(want) {
		t.Fatalf("%s 键数应为 %d，实际 %d：%v", what, len(want), len(m), m)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Fatalf("%s 缺字段 %q：%v", what, k, m)
		}
	}
}

// createDebtWithSnapshot 模拟 v1 `_debt.ps1` 的 New-ArbiterDebt：带 snapshot 建令牌。
// snapshot 是后台执行器自动恢复显存的唯一依据，必须真的落库并能从 due 读回。
func createDebtWithSnapshot(t *testing.T, s *Server) map[string]any {
	t.Helper()
	code, body := post(t, s, "/api/debts", map[string]any{
		"holder":     "arbiter",
		"holderName": "vram-prep",
		"resource": map[string]any{
			"kind": "vram", "amountGB": 5, "backend": "chat",
			"model": "strata:iq3_s", "port": 18081, "label": "聊天",
		},
		"snapshot": map[string]any{
			"backends": []any{map[string]any{"kind": "chat", "model": "strata:iq3_s"}},
		},
	})
	if code != 200 {
		t.Fatalf("建令牌失败：%d %v", code, body)
	}
	debt, ok := body["debt"].(map[string]any)
	if !ok {
		t.Fatalf("建令牌响应缺 debt 对象：%v", body)
	}
	// POST /api/debts 也是 v1 契约：顶层 {ok,debt}，debt 是完整原始对象
	//（本次改过该响应，谁删字段立刻红）。
	exactKeys(t, "POST /api/debts 顶层", body, []string{"ok", "debt"})
	requireKeys(t, "POST /api/debts.debt", debt, v1DebtKeys)
	return debt
}

func TestDebtCreateSnapshotFalsyAndNegativeStale(t *testing.T) {
	// v1 建令牌：`snapshot = p.get('snapshot') or {}`、`staleAfterMin = int(... or 240)`。
	// 所以 falsy snapshot 落 {}、0 视为缺省 240、负数原样保留（-5 是 truthy）。
	falsy := []any{nil, false, float64(0), "", []any{}}
	for _, snap := range falsy {
		s := newTestServer(t, freeState(), goodProbe())
		code, body := post(t, s, "/api/debts", map[string]any{
			"resource": map[string]any{"kind": "vram", "amountGB": 5},
			"snapshot": snap,
		})
		if code != 200 {
			t.Fatalf("snapshot=%#v 建令牌失败：%d %v", snap, code, body)
		}
		d := body["debt"].(map[string]any)
		if snapOut, ok := d["snapshot"].(map[string]any); !ok || len(snapOut) != 0 {
			t.Fatalf("snapshot=%#v 应按 v1 语义落成 {}，实际 %#v", snap, d["snapshot"])
		}
		// 读回（GET /api/debts / due / state）也必须是 {}。
		_, list := getDesktop(t, s, "/api/debts")
		got := list["debts"].([]any)[0].(map[string]any)["snapshot"]
		if gotOut, ok := got.(map[string]any); !ok || len(gotOut) != 0 {
			t.Fatalf("GET /api/debts 的 snapshot 应是 {}，实际 %#v", got)
		}
	}

	// 0 → 240（v1 的 or 语义）；负数 → 原样保留（v1 不会把它当 falsy）。
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/debts", map[string]any{
		"resource":      map[string]any{"kind": "vram", "amountGB": 5},
		"staleAfterMin": 0,
	})
	if code != 200 {
		t.Fatalf("建令牌失败：%d", code)
	}
	if got := body["debt"].(map[string]any)["staleAfterMin"]; got != float64(240) {
		t.Fatalf("staleAfterMin=0 应视为缺省 240：%v", got)
	}
	code, body = post(t, s, "/api/debts", map[string]any{
		"resource":      map[string]any{"kind": "vram", "amountGB": 5},
		"staleAfterMin": -5,
	})
	if code != 200 {
		t.Fatalf("负数 staleAfterMin 建令牌失败：%d", code)
	}
	if got := body["debt"].(map[string]any)["staleAfterMin"]; got != float64(-5) {
		t.Fatalf("负数 staleAfterMin 应原样保留（v1 语义）：%v", got)
	}
}

func TestDebtListV1Shape(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	debt := createDebtWithSnapshot(t, s)
	id := debt["id"].(string)

	code, body := getDesktop(t, s, "/api/debts")
	if code != 200 {
		t.Fatalf("GET /api/debts 应 200，实际 %d %v", code, body)
	}
	// A1：顶层必须是 {debts, ledger, check} 三件套（不是数组）。
	exactKeys(t, "GET /api/debts 顶层", body, []string{"debts", "ledger", "check"})
	debts, ok := body["debts"].([]any)
	if !ok || len(debts) != 1 {
		t.Fatalf("debts 应是长度为 1 的数组：%v", body["debts"])
	}
	d := debts[0].(map[string]any)
	requireKeys(t, "GET /api/debts.debts[0]", d, v1DebtKeys)
	requireKeys(t, "debts[0].resource", d["resource"].(map[string]any), v1DebtResourceKeys)

	if d["id"] != id {
		t.Fatalf("debts[0].id 不匹配：%v != %v", d["id"], id)
	}
	if d["state"] != "open" {
		t.Fatalf("新令牌应 open：%v", d["state"])
	}
	if d["holderName"] != "vram-prep" {
		t.Fatalf("holderName 应回显请求值：%v", d["holderName"])
	}
	if d["staleAfterMin"] != float64(240) {
		t.Fatalf("staleAfterMin 应默认 240（v1 契约）：%v", d["staleAfterMin"])
	}
	// snapshot 必须真的存下来（v2 拆分时漏解析，导致 executor 拿不到快照）。
	snap, ok := d["snapshot"].(map[string]any)
	if !ok {
		t.Fatalf("snapshot 应是对象：%v", d["snapshot"])
	}
	backends, ok := snap["backends"].([]any)
	if !ok || len(backends) != 1 {
		t.Fatalf("snapshot.backends 丢了：%v", snap)
	}

	// check[id] 是 v1 的 {repayable,hint,freeRealGB}，提示文案与 v1 逐字一致。
	check, ok := body["check"].(map[string]any)
	if !ok {
		t.Fatalf("check 应是对象：%v", body["check"])
	}
	entry, ok := check[id].(map[string]any)
	if !ok {
		t.Fatalf("check 里没有令牌 %s：%v", id, check)
	}
	exactKeys(t, "check[id]", entry, v1DebtCheckKeys)
	if entry["repayable"] != true {
		t.Fatalf("5GB < 可用 20GB，应可还：%v", entry)
	}
	const wantHint = "装得下：可用 20.0 GB，装完剩 15.0 GB（下限 0.5）"
	if entry["hint"] != wantHint {
		t.Fatalf("hint 应与 v1 逐字一致：%q != %q", entry["hint"], wantHint)
	}
	if entry["freeRealGB"] != float64(20) {
		t.Fatalf("freeRealGB 应为 20：%v", entry["freeRealGB"])
	}

	ledger := body["ledger"].(map[string]any)
	vram := ledger["vram"].(map[string]any)
	if vram["reservedGB"] != float64(5) || ledger["openDebts"] != float64(1) {
		t.Fatalf("ledger 应体现 5GB 借出：%v", ledger)
	}
}

func TestDebtListEmptyIsObjectWithArrays(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := getDesktop(t, s, "/api/debts")
	if code != 200 {
		t.Fatalf("空令牌时也应 200：%d %v", code, body)
	}
	exactKeys(t, "空 GET /api/debts 顶层", body, []string{"debts", "ledger", "check"})
	if debts, ok := body["debts"].([]any); !ok || len(debts) != 0 {
		t.Fatalf("空列表应序列化成 []（v1 是 Python 列表）：%v", body["debts"])
	}
	if check, ok := body["check"].(map[string]any); !ok || len(check) != 0 {
		t.Fatalf("空 check 应是 {}：%v", body["check"])
	}
}

func TestDebtDueKeepsV1AndV2Fields(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	debt := createDebtWithSnapshot(t, s)
	id := debt["id"].(string)

	code, body := getDesktop(t, s, "/api/debts/due")
	if code != 200 {
		t.Fatalf("due 应 200：%d %v", code, body)
	}
	requireKeys(t, "due 顶层", body, []string{"ok", "due", "ledger"})
	due := body["due"].([]any)
	if len(due) != 1 {
		t.Fatalf("应有一条可还令牌：%v", due)
	}
	item := due[0].(map[string]any)
	// A2 / A6：v1 四字段与 v2 两字段必须同时在（删任意一个立刻红）。
	requireKeys(t, "due[0]", item, append(append([]string{}, v1DueKeys...), v2DueKeys...))

	// 后台执行器实际读的路径：$d.id 与 $d.snapshot.backends。
	if item["id"] != id {
		t.Fatalf("due[0].id 丢了/不对：%v != %v", item["id"], id)
	}
	snap, ok := item["snapshot"].(map[string]any)
	if !ok {
		t.Fatalf("due[0].snapshot 应是对象（executor 靠它判断能否自动恢复）：%v", item["snapshot"])
	}
	backends, ok := snap["backends"].([]any)
	if !ok || len(backends) != 1 {
		t.Fatalf("due[0].snapshot.backends 丢了，executor 会判「没有快照，留给人工」：%v", snap)
	}
	if b := backends[0].(map[string]any); b["kind"] != "chat" || b["model"] != "strata:iq3_s" {
		t.Fatalf("snapshot 内容不对：%v", b)
	}

	// v1 的 resource 五字段也在（老脚本可能按它反查后端）。
	res := item["resource"].(map[string]any)
	requireKeys(t, "due[0].resource", res, v1DebtResourceKeys)
	if res["kind"] != "vram" || res["amountGB"] != float64(5) || res["backend"] != "chat" ||
		res["model"] != "strata:iq3_s" || res["port"] != float64(18081) || res["label"] != "聊天" {
		t.Fatalf("due[0].resource 与 v1 不一致：%v", res)
	}
	const wantHint = "装得下：可用 20.0 GB，装完剩 15.0 GB（下限 0.5）"
	if item["hint"] != wantHint {
		t.Fatalf("due[0].hint 与 v1 不一致：%q", item["hint"])
	}

	// v2 原有字段保留（不替换）。
	inner, ok := item["debt"].(map[string]any)
	if !ok {
		t.Fatalf("due[0].debt（v2 字段）丢了：%v", item)
	}
	if inner["id"] != id || inner["state"] != "open" {
		t.Fatalf("due[0].debt 内容不对：%v", inner)
	}
	if item["freeRealGB"] != float64(20) {
		t.Fatalf("due[0].freeRealGB 应为 20：%v", item["freeRealGB"])
	}
}

func TestDebtDueSnapshotDefaultsToEmptyObject(t *testing.T) {
	// v1 建令牌时 snapshot 缺省落成 {}（不是 null、不是缺键），due 里也要是 {}。
	s := newTestServer(t, freeState(), goodProbe())
	addDebt(t, s, 5)
	_, body := getDesktop(t, s, "/api/debts/due")
	due := body["due"].([]any)
	if len(due) != 1 {
		t.Fatalf("应有一条可还令牌：%v", due)
	}
	snap, ok := due[0].(map[string]any)["snapshot"].(map[string]any)
	if !ok || len(snap) != 0 {
		t.Fatalf("无快照时 due[0].snapshot 应是 {}：%v", due[0].(map[string]any)["snapshot"])
	}
}

func TestStateDebtsCarryV1StatusFields(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	debt := createDebtWithSnapshot(t, s)
	id := debt["id"].(string)

	code, body := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("state 应 200：%d", code)
	}
	debts := body["debts"].([]any)
	if len(debts) != 1 {
		t.Fatalf("state.debts 应有 1 条：%v", debts)
	}
	d := debts[0].(map[string]any)
	// A3：v1 原始字段 + 三个读时计算字段。
	requireKeys(t, "state.debts[0]", d, append(append([]string{}, v1DebtKeys...), v1StateDebtKeys...))
	if d["id"] != id {
		t.Fatalf("state.debts[0].id 不对：%v", d["id"])
	}
	if d["repayable"] != true {
		t.Fatalf("5GB 令牌应可还：%v", d["repayable"])
	}
	const wantHint = "装得下：可用 20.0 GB，装完剩 15.0 GB（下限 0.5）"
	if d["repayHint"] != wantHint {
		t.Fatalf("repayHint 与 v1 不一致：%q", d["repayHint"])
	}
	if d["freeRealGB"] != float64(20) {
		t.Fatalf("freeRealGB 应为 20：%v", d["freeRealGB"])
	}
	// snapshot 也要带出来（v1 的 dict(d) 是全字段复制）。
	if snap, ok := d["snapshot"].(map[string]any); !ok || len(snap) == 0 {
		t.Fatalf("state.debts[0].snapshot 丢了：%v", d["snapshot"])
	}
	if d["staleAfterMin"] != float64(240) {
		t.Fatalf("staleAfterMin 应 240：%v", d["staleAfterMin"])
	}
}

func TestDebtCheckDegradedFailClosed(t *testing.T) {
	// v1：探针 degraded 时 repayable=false、freeRealGB=null（fail-closed）。
	p := goodProbe()
	p.VramOK = false
	s := newTestServer(t, freeState(), p)
	addDebt(t, s, 5)

	_, body := getDesktop(t, s, "/api/debts")
	check := body["check"].(map[string]any)
	for _, v := range check {
		entry := v.(map[string]any)
		if entry["repayable"] != false {
			t.Fatalf("degraded 时必须拒绝归还：%v", entry)
		}
		if val, ok := entry["freeRealGB"]; !ok || val != nil {
			t.Fatalf("degraded 时 freeRealGB 应为 null（v1 None）：%v", entry)
		}
	}
	_, dueBody := getDesktop(t, s, "/api/debts/due")
	if due := dueBody["due"].([]any); len(due) != 0 {
		t.Fatalf("degraded 时 due 应为空：%v", due)
	}
	_, st := getDesktop(t, s, "/api/state")
	d := st["debts"].([]any)[0].(map[string]any)
	if d["repayable"] != false || d["freeRealGB"] != nil {
		t.Fatalf("degraded 时 state.debts 也应 fail-closed：%v", d)
	}
}
