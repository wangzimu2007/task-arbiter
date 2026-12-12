package notifyrelay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTokenCreateAuthenticateRevokePersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	store, err := NewStoreWithOptions(path, Options{DisableHardening: true})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	view, plain, err := store.Create("daily-checkin", 30, 200)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(plain, TokenPrefix) || len(plain) < 20 {
		t.Fatalf("令牌明文格式异常: %q", plain)
	}
	// 文件里不能出现明文。
	raw, err := os.ReadFile(path) //nolint:gosec // 测试临时文件路径
	if err != nil {
		t.Fatalf("读令牌文件: %v", err)
	}
	if strings.Contains(string(raw), plain) {
		t.Fatal("令牌文件里出现了明文 token")
	}
	if _, ok := store.Authenticate(plain); !ok {
		t.Fatal("新建令牌应能通过校验")
	}
	if _, ok := store.Authenticate("arbn_bogus"); ok {
		t.Fatal("伪造令牌不应通过校验")
	}
	// 重新打开后仍可校验（持久化）。
	store2, err := NewStoreWithOptions(path, Options{DisableHardening: true})
	if err != nil {
		t.Fatalf("重开 NewStore: %v", err)
	}
	if _, ok := store2.Authenticate(plain); !ok {
		t.Fatal("重开后令牌应仍有效")
	}
	// 吊销后立即失效。
	ok, err := store2.Revoke(view.ID)
	if err != nil || !ok {
		t.Fatalf("Revoke: ok=%v err=%v", ok, err)
	}
	if _, ok := store2.Authenticate(plain); ok {
		t.Fatal("吊销后的令牌不应通过校验")
	}
	list := store2.List()
	if len(list) != 1 || !list[0].Revoked {
		t.Fatalf("List 应显示已吊销: %+v", list)
	}
}

func TestRelayRateLimitMinuteAndDay(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.Local)
	clock := func() time.Time { return now }
	store, err := NewStoreWithOptions(filepath.Join(t.TempDir(), "tokens.json"), Options{DisableHardening: true})
	if err != nil {
		t.Fatal(err)
	}
	_, plain, err := store.Create("rate", 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	tok, ok := store.Authenticate(plain)
	if !ok {
		t.Fatal("token invalid")
	}
	r := New(store, clock, 30, 200, time.Minute)
	if err := r.Allow(tok); err != nil {
		t.Fatalf("第 1 次应允许: %v", err)
	}
	if err := r.Allow(tok); err != nil {
		t.Fatalf("第 2 次应允许: %v", err)
	}
	if err := r.Allow(tok); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("第 3 次应限流，got %v", err)
	}
	// 分钟窗滑过后恢复（但当天总量 3 还会限制）。
	now = now.Add(61 * time.Second)
	if err := r.Allow(tok); err != nil {
		t.Fatalf("分钟窗过后应允许（当天第 3 次）: %v", err)
	}
	if err := r.Allow(tok); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("当天第 4 次应限流，got %v", err)
	}
	// 次日重置。
	now = time.Date(2026, 12, 10, 0, 0, 1, 0, time.Local)
	if err := r.Allow(tok); err != nil {
		t.Fatalf("次日应重置限流: %v", err)
	}
}

func TestRelayDedupeWindow(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.Local)
	clock := func() time.Time { return now }
	store, err := NewStoreWithOptions(filepath.Join(t.TempDir(), "tokens.json"), Options{DisableHardening: true})
	if err != nil {
		t.Fatal(err)
	}
	_, plain, _ := store.Create("dedupe", 30, 200)
	tok, _ := store.Authenticate(plain)
	r := New(store, clock, 30, 200, 5*time.Minute)

	if r.ShouldSkip(tok.ID, "evt-1") {
		t.Fatal("首次事件不应被去重")
	}
	t.Log("首次 ShouldSkip 为 false，且不能预先记账")
	if r.ShouldSkip(tok.ID, "evt-1") {
		t.Fatal("未 MarkSent 前不应被去重（失败重试场景）")
	}
	r.MarkSent(tok.ID, "evt-1")
	if !r.ShouldSkip(tok.ID, "evt-1") {
		t.Fatal("MarkSent 后窗口内同事件应被去重")
	}
	if r.ShouldSkip(tok.ID, "evt-2") {
		t.Fatal("不同 event 不应互相去重")
	}
	if r.ShouldSkip(tok.ID, "") {
		t.Fatal("空 event 不做去重")
	}
	r.MarkSent(tok.ID, "evt-2")
	now = now.Add(6 * time.Minute)
	if r.ShouldSkip(tok.ID, "evt-1") {
		t.Fatal("窗口过后同事件不应再去重")
	}
}
