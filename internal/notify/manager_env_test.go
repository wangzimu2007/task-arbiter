package notify

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestDispatchDisabledByEnv 保证测试/A-B 对拍实例即使配置了真实渠道也不会对外发送。
func TestDispatchDisabledByEnv(t *testing.T) {
	t.Setenv("ARBITER_NOTIFY_DISABLED", "1")
	m := NewManager(filepath.Join(t.TempDir(), "notify-channels.json"), nil, time.Now, nil)
	rep := m.Dispatch(context.Background(), Message{Title: "t", Body: "b", Severity: SeverityWarn}, Policy{Enabled: true})
	if rep.Reason != SkipNotifyDisabled {
		t.Fatalf("reason=%q want %q", rep.Reason, SkipNotifyDisabled)
	}
	if len(rep.Deliveries) != 0 {
		t.Fatalf("deliveries=%d want 0", len(rep.Deliveries))
	}
}

// TestDispatchEnvUnsetDoesNotSkip 确认未设置环境变量时不误判禁用。
func TestDispatchEnvUnsetDoesNotSkip(t *testing.T) {
	t.Setenv("ARBITER_NOTIFY_DISABLED", "")
	m := NewManager(filepath.Join(t.TempDir(), "notify-channels.json"), nil, time.Now, nil)
	rep := m.Dispatch(context.Background(), Message{Title: "t", Body: "b", Severity: SeverityWarn}, Policy{Enabled: true})
	if rep.Reason == SkipNotifyDisabled {
		t.Fatalf("env unset should not be reported as disabled")
	}
}
