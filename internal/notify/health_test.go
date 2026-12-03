package notify

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestChannelHealthAlerts：3 次连续失败 → 1 条 failing；冷却内不再报；恢复发 recovered。
func TestChannelHealthAlerts(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	h := newDispatchHarness(t, nil)
	h.handler = func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	h.mgr.failureAlertThreshold = 3
	h.mgr.alertCooldownSet = 30 * time.Minute
	h.addWebhook("ch-a", nil)

	dispatch := func(i int) DispatchReport {
		msg := h.message()
		msg.Title = fmt.Sprintf("t-%d", i)
		msg.DedupeKey = fmt.Sprintf("k-%d", i)
		return h.mgr.Dispatch(context.Background(), msg, h.policy())
	}

	var alerts []HealthAlert
	for i := 0; i < 3; i++ {
		alerts = append(alerts, dispatch(i).HealthAlerts...)
	}
	if len(alerts) != 1 || alerts[0].Kind != HealthAlertFailing || alerts[0].ChannelID != "ch-a" || alerts[0].Streak != 3 {
		t.Fatalf("3 次失败应恰好 1 条 failing 告警：%+v", alerts)
	}

	// 冷却窗口内的第 4 次失败不再告警。
	if got := dispatch(3).HealthAlerts; len(got) != 0 {
		t.Fatalf("冷却期内不应重复告警：%+v", got)
	}

	// 冷却过后仍失败 → 再次告警。
	h.now = h.now.Add(31 * time.Minute)
	got := dispatch(4).HealthAlerts
	if len(got) != 1 || got[0].Kind != HealthAlertFailing {
		t.Fatalf("冷却过后应再次告警：%+v", got)
	}

	// 恢复成功 → 一条 recovered，并清空 streak。
	failing.Store(false)
	got = dispatch(5).HealthAlerts
	if len(got) != 1 || got[0].Kind != HealthAlertRecovered {
		t.Fatalf("恢复应发 recovered：%+v", got)
	}
	// 恢复后的第一次失败从 streak=1 重新计，不立即告警。
	failing.Store(true)
	if got := dispatch(6).HealthAlerts; len(got) != 0 {
		t.Fatalf("恢复后单次失败不应告警：%+v", got)
	}
}
