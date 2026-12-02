package api

import (
	"net/http"
	"path/filepath"
	"testing"
)

// TestNotifySendMutedSourceAndManualBypass：来源静音只拦自动来源；手动发送不受影响。
func TestNotifySendMutedSourceAndManualBypass(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")

	code, body := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyMutedSources": []string{"rule"},
	})
	if code != http.StatusOK {
		t.Fatalf("保存来源静音设置应 200：%d %v", code, body)
	}

	// source=rule 被静音：不发、返回 skipped，记录 skipped_muted。
	code, out := postAsDesktop(t, s, "/api/notify/send", map[string]any{
		"severity": "info", "title": "规则通知", "body": "b", "source": "rule",
	})
	if code != http.StatusOK || out["skipped"] != true {
		t.Fatalf("静音来源应 200 skipped：%d %v", code, out)
	}
	recs := s.NotifyRecords(10)
	if len(recs) == 0 || recs[0].Source != "rule" || recs[0].Status != "skipped" || recs[0].ErrorCode != "muted_source" {
		t.Fatalf("静音记录不对：%+v", recs)
	}

	// 手动 notify_send 不被静音（没有渠道时是 skipped_no_channel，而不是 muted_source）。
	code, out = postAsDesktop(t, s, "/api/notify/send", map[string]any{
		"severity": "info", "title": "手动通知", "body": "b", "source": "notify_send",
	})
	if code != http.StatusOK {
		t.Fatalf("手动发送应 200：%d %v", code, out)
	}
	if reason, _ := out["reason"].(string); reason == "来源已静音：notify_send" {
		t.Fatalf("手动来源不应被静音：%v", out)
	}
}

// TestNotifySendRecordsCorrelation：taskId/ruleId 写入持久化记录，便于排障跳转。
func TestNotifySendRecordsCorrelation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")
	code, out := postAsDesktop(t, s, "/api/notify/send", map[string]any{
		"severity": "warn", "title": "关联通知", "body": "b",
		"taskId": "task-abc", "ruleId": "rule-xyz",
	})
	if code != http.StatusOK {
		t.Fatalf("发送应 200：%d %v", code, out)
	}
	recs := s.NotifyRecords(10)
	if len(recs) == 0 || recs[0].TaskID != "task-abc" || recs[0].RuleID != "rule-xyz" {
		t.Fatalf("关联字段没写入：%+v", recs)
	}
}

// TestNotifySendRejectsOversizeMutedSource：设置非法来源被 400，保证不会写入脏数据。
func TestNotifySendRejectsOversizeMutedSources(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	tooMany := make([]string, 21)
	for i := range tooMany {
		tooMany[i] = "src" + string(rune('a'+i%26))
	}
	code, _ := postAsDesktop(t, s, "/api/settings", map[string]any{"notifyMutedSources": tooMany})
	if code != http.StatusBadRequest {
		t.Fatalf("超过 20 个来源应 400，实际 %d", code)
	}
	code, _ = postAsDesktop(t, s, "/api/settings", map[string]any{"notifyMutedSources": []string{"a\nb"}})
	if code != http.StatusBadRequest {
		t.Fatalf("含换行来源应 400，实际 %d", code)
	}
}
