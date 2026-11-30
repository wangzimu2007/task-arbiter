package store

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 这是 v2 的"丢更新"回归测试：
// 20 个 goroutine 同时做「读-改-写」，没有锁的话最终计数会小于 20。
func TestConcurrentUpdatesNoLostWrites(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Save(&core.State{SchemaVersion: SchemaVersion, Resources: map[string]core.Resource{}}); err != nil {
		t.Fatal(err)
	}

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := db.Update(func(st *core.State) error {
				st.Settings.DefaultBufferBefore++
				return nil
			})
			if err != nil {
				t.Errorf("Update 失败：%v", err)
			}
		}()
	}
	wg.Wait()

	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Settings.DefaultBufferBefore != n {
		t.Fatalf("丢更新了：期望 %d，实际 %d", n, st.Settings.DefaultBufferBefore)
	}
}

func TestUpdateSkipsSaveOnError(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_ = db.Save(&core.State{SchemaVersion: SchemaVersion, Resources: map[string]core.Resource{}})

	wantErr := true
	_ = db.Update(func(st *core.State) error {
		st.Settings.DefaultBufferAfter = 99
		if wantErr {
			return errTest
		}
		return nil
	})
	st, _ := db.Load()
	if st.Settings.DefaultBufferAfter != 0 {
		t.Fatalf("fn 报错时不该保存，got %d", st.Settings.DefaultBufferAfter)
	}

	wantErr = false
	_ = db.Update(func(st *core.State) error {
		st.Settings.DefaultBufferAfter = 7
		return nil
	})
	st, _ = db.Load()
	if st.Settings.DefaultBufferAfter != 7 {
		t.Fatalf("成功时应保存，got %d", st.Settings.DefaultBufferAfter)
	}
}

func TestUpdateIfOnlyWhenChanged(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_ = db.Save(&core.State{SchemaVersion: SchemaVersion, Resources: map[string]core.Resource{}})

	calls := 0
	_ = db.UpdateIf(func(st *core.State) bool {
		calls++
		st.Settings.DefaultBufferBefore = 3
		return false
	})
	st, _ := db.Load()
	if calls != 1 || st.Settings.DefaultBufferBefore != 0 {
		t.Fatalf("返回 false 时不该保存：calls=%d value=%d", calls, st.Settings.DefaultBufferBefore)
	}

	_ = db.UpdateIf(func(st *core.State) bool {
		st.Settings.DefaultBufferBefore = 5
		return true
	})
	st, _ = db.Load()
	if st.Settings.DefaultBufferBefore != 5 {
		t.Fatalf("返回 true 时应保存，got %d", st.Settings.DefaultBufferBefore)
	}
}

var errTest = &testError{}

type testError struct{}

func (*testError) Error() string { return "test error" }
