package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// A7 2026-12-26：历史 done 的 local-model:* task 不应再被当成端口占用（adopt）
// 或“该模型已有 holder”（start）；但 running/pending 或持租约的仍必须挡。
func TestLocalModelPortHolderIgnoresDoneTask(t *testing.T) {
	dir := t.TempDir()
	write := func(name, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.json", `{"id":"qwen4-abliterated-262k","displayName":"262K","backend":"basalt","class":"heavy","managed":true,"exclusiveGpu":true,"vramPeakGB":22.7,"ramPeakGB":0.9,"port":8095,"healthUrl":"http://127.0.0.1:8095/health","healthModel":"qwen4-abliterated-262k","startScript":"","stopScript":"","launchKind":"powershell","contexts":[{"name":"262k","maxContext":262144,"kvCacheGB":3,"vramPeakGB":22.7}],"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]}`)
	write("b.json", `{"id":"qwen4-abliterated-262k-mtp","displayName":"262K MTP","backend":"basalt","class":"heavy","managed":true,"exclusiveGpu":true,"vramPeakGB":22.7,"ramPeakGB":0.9,"port":8095,"healthUrl":"http://127.0.0.1:8095/health","healthModel":"qwen4-abliterated-262k-mtp","startScript":"","stopScript":"","launchKind":"powershell","contexts":[{"name":"262k","maxContext":262144,"kvCacheGB":3,"vramPeakGB":22.7}],"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]}`)
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	st := freeState()
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-stale-done", Title: "老 262k", Kind: "model", BatchID: "local-model:qwen4-abliterated-262k",
		Status: core.TaskDone, Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
	s := newTestServer(t, st, goodProbe())
	if got := s.localModelPortHolder(8095, "qwen4-abliterated-262k-mtp"); got != "" {
		t.Fatalf("done task 不应算端口占用，got %q", got)
	}
	if got := s.findLocalModelTask("qwen4-abliterated-262k"); got != nil {
		t.Fatalf("done task 不应算该模型 holder：%+v", got)
	}

	// 同端口、但 running 的任务仍必须挡住其他模型。
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-running", Title: "在跑 262k", Kind: "model", BatchID: "local-model:qwen4-abliterated-262k",
		Status: core.TaskRunning, Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
	s2 := newTestServer(t, st, goodProbe())
	if got := s2.localModelPortHolder(8095, "qwen4-abliterated-262k-mtp"); got != "qwen4-abliterated-262k" {
		t.Fatalf("running 任务应挡住同端口，got %q", got)
	}
	if got := s2.findLocalModelTask("qwen4-abliterated-262k"); got == nil {
		t.Fatal("running task 应被 findLocalModelTask 找到")
	}

	// 即使任务状态是 done，只要还持有租约，也必须算活跃。
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-leased-done", Title: "仍持租约", Kind: "model", BatchID: "local-model:qwen4-abliterated-262k",
		Status: core.TaskDone, Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
	st.Leases = append(st.Leases, core.Lease{ID: "lease-x", TaskID: "task-leased-done", Resources: map[string]int{"gpu": 1, "cpu": 1}})
	s3 := newTestServer(t, st, goodProbe())
	if got := s3.localModelPortHolder(8095, "qwen4-abliterated-262k-mtp"); got == "" {
		t.Fatal("持租约任务仍应算端口占用")
	}
}

// 集成：state 里有同端口 done task 时，adopt 新模型应成功（不再 port_in_use_by_model）。
func TestLocalModelAdoptIgnoresDonePortHolder(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": true, "model": "qwen4-abliterated-262k-mtp"})
	}))
	defer hs.Close()
	dir := t.TempDir()
	write := func(name, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("old.json", `{"id":"qwen4-abliterated-262k","displayName":"262K","backend":"basalt","class":"heavy","managed":true,"exclusiveGpu":true,"vramPeakGB":22.7,"ramPeakGB":0.9,"port":8095,"healthUrl":"`+hs.URL+`","healthModel":"qwen4-abliterated-262k","startScript":"","stopScript":"","launchKind":"powershell","contexts":[{"name":"262k","maxContext":262144,"kvCacheGB":3,"vramPeakGB":22.7}],"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]}`)
	write("new.json", `{"id":"qwen4-abliterated-262k-mtp","displayName":"262K MTP","backend":"basalt","class":"heavy","managed":true,"exclusiveGpu":true,"vramPeakGB":22.7,"ramPeakGB":0.9,"port":8095,"healthUrl":"`+hs.URL+`","healthModel":"qwen4-abliterated-262k-mtp","startScript":"","stopScript":"","launchKind":"powershell","contexts":[{"name":"262k","maxContext":262144,"kvCacheGB":3,"vramPeakGB":22.7}],"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]}`)
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)
	st := freeState()
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-ebc57a70", Title: "历史 262k", Kind: "model", BatchID: "local-model:qwen4-abliterated-262k",
		Status: core.TaskDone, Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
	s := newTestServer(t, st, goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/local-models/adopt",
		map[string]any{"model": "qwen4-abliterated-262k-mtp", "context": "262144"}, true)
	if code != 200 || body["ok"] != true {
		t.Fatalf("done task 不应挡 adopt：%d %v", code, body)
	}
	code, body = doAPI(t, s, http.MethodPost, "/api/local-models/release",
		map[string]any{"model": "qwen4-abliterated-262k-mtp"}, true)
	if code != 200 || body["removed"] != float64(1) {
		t.Fatalf("release 应成功：%d %v", code, body)
	}
}
