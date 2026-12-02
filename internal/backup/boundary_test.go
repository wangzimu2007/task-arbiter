package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// T74：墙钟跳变/回拨下的备份命名与保留策略边界。
//
// 调用方（Auto / 手动备份端点）在拍完快照后必须用 RetainExcept 保护这一份：
// 文件名时间戳来自墙钟，回拨后新快照可能排在“最旧”区间，按 keep 截断会把它删掉。

// movableManager 返回 Manager + 可直接改写的时钟变量（闭包捕获同一变量）。
func movableManager(t *testing.T) (*Manager, *time.Time) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Save(stateWithTask("边界测试")); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}
	m := New(db, root)
	clock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	m.Now = func() time.Time { return clock }
	return m, &clock
}

// 同一秒多次备份：自动加 -2/-3 后缀，绝不覆盖已有文件。
func TestSnapshotNamesUniqueSameSecondAndBackward(t *testing.T) {
	m, clock := movableManager(t)
	first, err := m.Snapshot()
	if err != nil {
		t.Fatalf("第一次快照失败：%v", err)
	}
	second, err := m.Snapshot()
	if err != nil {
		t.Fatalf("第二次快照失败：%v", err)
	}
	if first.Name == second.Name {
		t.Fatalf("同一秒的两份快照不能同名：%s", first.Name)
	}
	if second.Name != "arbiter-20261202-120000-2.db" {
		t.Fatalf("同秒第二份应带 -2 后缀：%s", second.Name)
	}

	// 墙钟回拨 1h 后再拍：文件名是回拨后的时间戳，但与既有文件不冲突（不覆盖）。
	*clock = clock.Add(-time.Hour)
	third, err := m.Snapshot()
	if err != nil {
		t.Fatalf("回拨后快照失败：%v", err)
	}
	if third.Name != "arbiter-20261202-110000.db" {
		t.Fatalf("回拨后的文件名应反映墙钟：%s", third.Name)
	}
	for _, info := range []struct{ Name, Path string }{
		{first.Name, first.Path}, {second.Name, second.Path}, {third.Name, third.Path},
	} {
		if st, err := os.Stat(info.Path); err != nil || st.Size() == 0 {
			t.Fatalf("快照文件应存在且非空：%s（%v）", info.Name, err)
		}
	}
}

// RetainExcept 必须保住本轮刚创建的那份（即使因回拨排在“最旧”区间）。
// 对照组 Retain 会把它删掉 —— 这就是要防的误删。
func TestRetainExceptProtectsJustCreatedAfterBackwardJump(t *testing.T) {
	m, clock := movableManager(t)
	// 12:00 拍旧快照。
	oldSnap, err := m.Snapshot()
	if err != nil {
		t.Fatalf("旧快照失败：%v", err)
	}
	// 墙钟回拨到 11:00 再拍新快照：名字时间戳比旧的小，List 按时间倒序会排最后。
	*clock = clock.Add(-time.Hour)
	newSnap, err := m.Snapshot()
	if err != nil {
		t.Fatalf("新快照失败：%v", err)
	}
	list, err := m.List()
	if err != nil {
		t.Fatalf("列备份失败：%v", err)
	}
	if len(list) != 2 || list[0].Name != oldSnap.Name || list[1].Name != newSnap.Name {
		t.Fatalf("回拨后列表按时间戳排序，新快照应排最后：%+v", list)
	}

	// 保护新快照：本轮不删任何东西，两份都在。
	if deleted, err := m.RetainExcept(1, newSnap.Name); err != nil {
		t.Fatalf("RetainExcept 失败：%v", err)
	} else if len(deleted) != 0 {
		t.Fatalf("受保护的新快照不应被删：%v", deleted)
	}
	if _, err := os.Stat(newSnap.Path); err != nil {
		t.Fatalf("新快照被误删：%v", err)
	}

	// 对照组：不保护 → 新快照被当成“最旧”当场删掉（证明防护必要）。
	deleted, err := m.Retain(1)
	if err != nil {
		t.Fatalf("Retain 失败：%v", err)
	}
	if len(deleted) != 1 || deleted[0] != newSnap.Name {
		t.Fatalf("对照组应删掉新快照：deleted=%v", deleted)
	}
	if _, err := os.Stat(newSnap.Path); !os.IsNotExist(err) {
		t.Fatalf("对照组里新快照本应被删：%v", err)
	}
}

// Auto：回拨后「距上次备份 -2h」应跳过（负间隔视为刚备份过），不制造重复快照。
func TestAutoSkipsAfterBackwardJump(t *testing.T) {
	m, clock := movableManager(t)
	info, created, err := m.Auto(24, 7)
	if err != nil || !created {
		t.Fatalf("首次应创建快照：created=%v err=%v", created, err)
	}
	if info.Name == "" {
		t.Fatal("首次快照应有文件名")
	}
	// 回拨 2h：now - last < 0 < interval → 跳过。
	*clock = clock.Add(-2 * time.Hour)
	if _, created, err := m.Auto(24, 7); err != nil || created {
		t.Fatalf("回拨后应跳过自动备份：created=%v err=%v", created, err)
	}
	// 正常前进：从回拨后的 10:00 前进 27h → 次日 13:00，距上次 12:00 已 25h，到点。
	*clock = clock.Add(27 * time.Hour)
	if _, created, err := m.Auto(24, 7); err != nil || !created {
		t.Fatalf("前进 25h 后应拍快照：created=%v err=%v", created, err)
	}
}

// 手动备份端点的场景：RetainExcept(keep, 刚创建的名字) 不删新快照。
func TestRetainExceptManualBackupScenario(t *testing.T) {
	m, clock := movableManager(t)
	// 先造 7 份正常快照（12:00 同秒，后缀递增）。
	for i := 0; i < 7; i++ {
		if _, err := m.Snapshot(); err != nil {
			t.Fatalf("第 %d 份快照失败：%v", i, err)
		}
	}
	// 回拨 3h 再拍第 8 份（时间戳最旧，排在列表最后）。
	*clock = clock.Add(-3 * time.Hour)
	latest, err := m.Snapshot()
	if err != nil {
		t.Fatalf("第 8 份快照失败：%v", err)
	}
	deleted, err := m.RetainExcept(7, latest.Name)
	if err != nil {
		t.Fatalf("RetainExcept 失败：%v", err)
	}
	if len(deleted) != 0 {
		// 8 份保留 7 份，唯一落在删除区间的就是刚创建的 latest（受保护）→ 本轮不删。
		t.Fatalf("受保护的刚创建快照不应被删：deleted=%v", deleted)
	}
	if _, err := os.Stat(latest.Path); err != nil {
		t.Fatalf("刚创建的手动快照被误删：%v", err)
	}
	// 本轮多留 1 份（保护策略的代价），下一轮时钟一致后按 keep 清理。
	if list, err := m.List(); err != nil || len(list) != 8 {
		t.Fatalf("本轮应保留 8 份：list=%d err=%v", len(list), err)
	}
}
