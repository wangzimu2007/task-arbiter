package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 计数口径：成功 / 失败 / 渠道级跳过 / 整体跳过原因。
func TestStatsCountsDeliveriesAndSkipReasons(t *testing.T) {
	m := NewManager(t.TempDir()+"/notify-channels.json", nil, nil, nil)

	m.countDelivery(Delivery{Status: DeliverySent})
	m.countDelivery(Delivery{Status: DeliverySent})
	m.countDelivery(Delivery{Status: DeliveryFailed})
	m.countDelivery(Delivery{Status: DeliveryAuthFailed})
	m.countDelivery(Delivery{Status: DeliveryInvalidConfig})
	m.countDelivery(Delivery{Status: DeliverySkippedQuiet})
	m.countDelivery(Delivery{Status: DeliveryRateLimited})

	st := m.Stats()
	if st.Sent != 2 || st.Failed != 3 || st.Skipped != 2 {
		t.Fatalf("计数不对：%+v", st)
	}
	if st.ByReason[DeliverySkippedQuiet] != 1 || st.ByReason[DeliveryRateLimited] != 1 {
		t.Fatalf("跳过原因不对：%+v", st.ByReason)
	}

	m.countSkipReason(SkipDuplicate)
	m.countSkipReason(SkipDuplicate)
	st = m.Stats()
	if st.ByReason[SkipDuplicate] != 2 {
		t.Fatalf("整体跳过原因应累计：%+v", st.ByReason)
	}
	// 整体跳过不进 Skipped（否则会和渠道级跳过混淆）
	if st.Skipped != 2 {
		t.Fatalf("整体跳过不应计入 Skipped：%d", st.Skipped)
	}

	// 快照必须是深拷贝：改返回值不能改内部状态。
	st.ByReason[SkipDuplicate] = 999
	if got := m.Stats().ByReason[SkipDuplicate]; got != 2 {
		t.Fatalf("Stats 返回了内部 map：%d", got)
	}
}

// Dispatch 的早退路径（未开启/免打扰/去重/渠道不可用）也要计数。
func TestStatsDispatchEarlyReasons(t *testing.T) {
	m := NewManager(t.TempDir()+"/notify-channels.json", nil, nil, nil)
	msg := Message{Severity: SeverityInfo, Title: "t", Body: "b"}

	if rep := m.Dispatch(context.Background(), msg, Policy{Enabled: false}); rep.Reason != SkipNotifyDisabled {
		t.Fatalf("policy 关闭应跳过：%+v", rep)
	}
	if rep := m.Dispatch(context.Background(), msg, Policy{Enabled: true, QuietFrom: "00:00", QuietTo: "23:59"}); rep.Reason != SkipQuietHours {
		t.Fatalf("免打扰应跳过：%+v", rep)
	}
	if rep := m.Dispatch(context.Background(), msg, Policy{Enabled: true}); rep.Reason != SkipNoChannels {
		t.Fatalf("没有渠道应跳过：%+v", rep)
	}

	st := m.Stats()
	for _, reason := range []string{SkipNotifyDisabled, SkipQuietHours, SkipNoChannels} {
		if st.ByReason[reason] != 1 {
			t.Fatalf("原因 %s 计数应为 1：%+v", reason, st.ByReason)
		}
	}
}

// 渠道真实不可达（连接被拒）时：业务调用不 panic、管理层返回明确的 failed 记录，
// 计数进 failed —— 这是「通知失败不影响业务」的最小单测口径（脚本层另做端到端）。
func TestStatsUnreachableChannelCountsFailed(t *testing.T) {
	// 用 HTTPS 测试服务（webhook 渠道要求 https），建好渠道后立刻关掉：
	// 端口不再监听，Send 必然连接失败；不依赖外网，也不碰真实配置。
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	url := ts.URL + "/hook"
	client := ts.Client()
	ts.Close()

	m := NewManager(t.TempDir()+"/notify-channels.json", client, nil, nil)
	if _, err := m.CreateChannel(Channel{
		ID: "ch-dead", Type: "webhook", Name: "dead", Enabled: true, MinSeverity: SeverityInfo,
		Config: map[string]string{"url": url},
	}); err != nil {
		t.Fatalf("建渠道失败：%v", err)
	}
	rep := m.Dispatch(context.Background(), Message{Severity: SeverityInfo, Title: "t", Body: "b"}, Policy{Enabled: true})
	if rep.Failed != 1 || len(rep.Deliveries) != 1 || rep.Deliveries[0].Status != DeliveryFailed {
		t.Fatalf("不可达渠道应记 failed：%+v", rep)
	}
	if st := m.Stats(); st.Failed != 1 || st.Sent != 0 {
		t.Fatalf("计数应为 failed=1：%+v", st)
	}
	// 走到这里且没有 panic：业务调用链没有因为通知失败而崩。
}
