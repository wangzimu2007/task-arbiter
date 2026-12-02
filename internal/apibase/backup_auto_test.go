package apibase

// T59 复审补测：自动备份「启动立即检查 + 循环」本身、以及 BackupAutoState 的
// 失败分支键集合稳定性。

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// newBackupAutoTestServer 建一个只够跑自动备份的 apibase.Server（固定/可拨时钟）。
func newBackupAutoTestServer(t *testing.T) (*Server, *store.DB, *atomic.Int64) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// 用 atomic 存纳秒：循环协程与测试主协程会并发读写时钟，不能裸指针。
	clock := &atomic.Int64{}
	clock.Store(time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local).UnixNano())
	s := &Server{Store: db, DataDir: dir}
	s.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	return s, db, clock
}

// waitBackupCount 轮询等待 backups 目录里出现至少 n 份快照。
func waitBackupCount(t *testing.T, s *Server, n int, timeout time.Duration) []backup.Info {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []backup.Info
	var lastErr error
	for time.Now().Before(deadline) {
		last, lastErr = s.BackupManager().List()
		if lastErr == nil && len(last) >= n {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 %d 份备份超时：现有 %d 份（err=%v）", n, len(last), lastErr)
	return nil
}

// TestStartBackupAutoLoopImmediateAndTicker 验证循环骨架本身：
//   - 启动后**立即**检查一次（不等第一个 tick）；
//   - 之后每个间隔检查一次（间隔可注入，生产是 1 小时、单测 20ms）；
//   - 是否真的拍由「距上次满 24h」决定，所以拨快时钟后下一 tick 才拍第二份。
func TestStartBackupAutoLoopImmediateAndTicker(t *testing.T) {
	s, _, clock := newBackupAutoTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.startBackupAutoLoop(ctx, 20*time.Millisecond)

	// 启动立即检查：不依赖 ticker，1s 内应出现第一份。
	first := waitBackupCount(t, s, 1, time.Second)
	if len(first) != 1 {
		t.Fatalf("启动立即检查应只拍 1 份，got %d", len(first))
	}
	// 未到 24h：再等几个 tick 也不应新增（RunOnce 会按间隔跳过）。
	time.Sleep(80 * time.Millisecond)
	if list, _ := s.BackupManager().List(); len(list) != 1 {
		t.Fatalf("未满 24h 不应新增备份，got %d", len(list))
	}
	// 拨快 24h → 下一个 tick 会真的再拍一份。
	clock.Store(time.Unix(0, clock.Load()).Add(24 * time.Hour).UnixNano())
	waitBackupCount(t, s, 2, 2*time.Second)
}

// TestBackupAutoStateKeySetStableOnSettingsError：读设置失败时 backupAuto 的键集合
// 仍与正常分支一致（enabled/intervalHours/retention/encrypted 都在，额外带 error），
// 前端不用为「设置读不出来」单独分支。
func TestBackupAutoStateKeySetStableOnSettingsError(t *testing.T) {
	s, db, _ := newBackupAutoTestServer(t)
	normal := s.BackupAutoState()
	for _, k := range []string{"enabled", "intervalHours", "retention", "encrypted"} {
		if _, ok := normal[k]; !ok {
			t.Fatalf("正常分支缺键 %s：%v", k, normal)
		}
	}

	// 关掉库 → Store.Settings() 失败，走错误分支。
	if err := db.Close(); err != nil {
		t.Fatalf("关闭库失败：%v", err)
	}
	broken := s.BackupAutoState()
	for _, k := range []string{"enabled", "intervalHours", "retention", "encrypted"} {
		if _, ok := broken[k]; !ok {
			t.Fatalf("读设置失败分支缺键 %s（键集合应与正常分支一致）：%v", k, broken)
		}
	}
	if _, ok := broken["error"]; !ok {
		t.Fatalf("失败分支应额外带 error 说明：%v", broken)
	}
	if broken["enabled"] != false || broken["encrypted"] != false {
		t.Fatalf("失败分支默认值不对：%v", broken)
	}
}
