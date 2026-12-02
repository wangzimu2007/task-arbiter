package notifylog

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHashBodyStableAndTitleAware(t *testing.T) {
	a := HashBody("标题", "正文")
	if a != HashBody("标题", "正文") {
		t.Fatal("同内容 hash 应稳定")
	}
	if a == HashBody("标题", "正文2") || a == HashBody("标题2", "正文") {
		t.Fatal("标题或正文不同 hash 应不同")
	}
	if len(a) != 64 {
		t.Fatalf("sha256 hex 长度应为 64，实际 %d", len(a))
	}
}

func TestAppendRecentPersistsAndOrders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")
	l := New(path)
	if err := l.Append(Record{Source: "wechat_compat", Title: "one", Status: "sent"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := l.Append(Record{Source: "notify_send", Title: "two", Status: "failed", ErrorCode: "x"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	rows := l.Recent(10)
	if len(rows) != 2 || rows[0].Title != "two" || rows[1].Title != "one" {
		t.Fatalf("Recent 应新→旧：%+v", rows)
	}
	if rows[0].At == "" {
		t.Fatal("Append 应补 At")
	}
	// 新实例（模拟服务重启）仍能读回文件内容。
	l2 := New(path)
	rows2 := l2.Recent(10)
	if len(rows2) != 2 || rows2[0].Title != "two" {
		t.Fatalf("重启后应从文件读回：%+v", rows2)
	}
}

func TestRecentEmptyAndNilSafe(t *testing.T) {
	if rows := New("").Recent(5); len(rows) != 0 {
		t.Fatalf("空日志应返回空：%+v", rows)
	}
	var l *Log
	if rows := l.Recent(5); len(rows) != 0 {
		t.Fatalf("nil Log 应安全返回空：%+v", rows)
	}
}

func TestAppendRotationKeepsFileBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "n.jsonl")
	l := New(path)
	l.maxBytes = 64
	for i := 0; i < 5; i++ {
		if err := l.Append(Record{Source: "s", Title: "a", Status: "sent"}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("应轮转出 .1：%v", err)
	}
}
