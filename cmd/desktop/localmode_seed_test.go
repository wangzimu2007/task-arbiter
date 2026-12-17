//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// R3-V3 C17：桌面壳显式可写本地首启（-allow-local-write）在空库上执行与 serve 相同的
// 默认容量播种——不再得到一个 0 容量空库；缺 resources 的旧档导入走同一路径也会播种。
func TestOpenLocalStoreWritableFirstRunSeedsDefaults(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "data", "arbiter.db")
	if err := os.MkdirAll(filepath.Dir(dbFile), 0o755); err != nil {
		t.Fatal(err)
	}
	db, lock, mode, err := openLocalStore(dbFile, true)
	if err != nil {
		t.Fatalf("可写首启打开失败：%v", err)
	}
	defer func() {
		_ = db.Close()
		_ = lock.Release()
	}()
	if mode != localDBWritable {
		t.Fatalf("应为可写模式：%v", mode)
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"cpu": 2, "gpu": 0, "foreground": 1, "network": 1}
	for k, v := range want {
		if got := st.Resources[k].Capacity; got != v {
			t.Fatalf("本地可写首启默认资源 %s 应为 %d，实际 %d（全部=%v）", k, v, got, st.Resources)
		}
	}
	// 只读回退仍不能新建：与可写首启的“有事可做”形成对照。
	missing := filepath.Join(t.TempDir(), "missing", "arbiter.db")
	if _, _, _, err := openLocalStore(missing, false); err == nil {
		t.Fatalf("只读回退缺库仍应报错（不建库），实际成功")
	}
}
