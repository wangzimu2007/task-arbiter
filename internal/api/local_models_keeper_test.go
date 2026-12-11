package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestLocalModelKeeperRenewsAndReleases(t *testing.T) {
	loaded := true
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": loaded, "model": "keeper-model"})
	}))
	defer hs.Close()

	dir := t.TempDir()
	raw := `{
		"id":"keeper-model","displayName":"Keeper Model","backend":"fake",
		"class":"heavy","managed":false,"exclusiveGpu":true,
		"vramPeakGB":10,"ramPeakGB":1,"fileGB":1,"port":0,
		"healthUrl":"` + hs.URL + `","healthModel":"keeper-model",
		"startScript":"","stopScript":"","launchKind":"",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":1,"vramPeakGB":10}]
	}`
	if err := os.WriteFile(filepath.Join(dir, "keeper.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	s := newTestServer(t, freeState(), goodProbe())
	now := time.Now()
	vram := 10.0
	ram := 1.0
	taskID := "task-local-keeper"
	leaseID := "lease-local-keeper"
	if err := s.Store.Update(func(st *core.State) error {
		st.Tasks = append(st.Tasks, core.Task{
			ID: taskID, Title: "本地模型：Keeper Model", Kind: "model",
			BatchID: "local-model:keeper-model", ExclusiveGPU: true,
			Resources: map[string]int{"gpu": 1}, VramGB: &vram, RamGB: &ram,
			Status: core.TaskRunning, CreatedAt: core.TimeOf(now),
		})
		st.Leases = append(st.Leases, core.Lease{
			ID: leaseID, TaskID: taskID, Resources: map[string]int{"gpu": 1},
			StartedAt: core.TimeOf(now), ExpiresAt: core.TimeOf(now.Add(30 * time.Minute)),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	renewed, released := s.MaintainLocalModelHolders(context.Background(), now)
	if renewed != 1 || released != 0 {
		t.Fatalf("应续期 1 条：renewed=%d released=%d", renewed, released)
	}
	st, _ := s.Store.Load()
	if len(st.Leases) != 1 || !st.Leases[0].ExpiresAt.Std().After(now.Add(3*time.Hour)) {
		t.Fatalf("租约未续期：%+v", st.Leases)
	}

	// 后端失联且租约过期 → 回收 holder，不杀进程。
	loaded = false
	if err := s.Store.Update(func(st *core.State) error {
		st.Leases[0].ExpiresAt = core.TimeOf(now.Add(-time.Minute))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	renewed, released = s.MaintainLocalModelHolders(context.Background(), now)
	if renewed != 0 || released != 1 {
		t.Fatalf("应回收 1 条：renewed=%d released=%d", renewed, released)
	}
	st, _ = s.Store.Load()
	if len(st.Leases) != 0 {
		t.Fatalf("回收后不应有 lease：%+v", st.Leases)
	}
	for _, task := range st.Tasks {
		if task.ID == taskID && task.Status != core.TaskDone {
			t.Fatalf("回收后 task 应 done，实际 %s", task.Status)
		}
	}
}
