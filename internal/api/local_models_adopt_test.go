package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalModelAdoptAndRelease(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": true, "model": "test-llm"})
	}))
	defer hs.Close()

	dir := t.TempDir()
	raw := fmt.Sprintf(`{
		"id":"test-llm","displayName":"Test LLM","backend":"basalt",
		"class":"heavy","managed":true,"exclusiveGpu":true,
		"vramPeakGB":20,"ramPeakGB":1,"fileGB":18,
		"port":8095,"healthUrl":%q,"healthModel":"test-llm",
		"startScript":"","stopScript":"","launchKind":"powershell",
		"contexts":[{"name":"262k","maxContext":262144,"kvCacheGB":2,"vramPeakGB":20}],
		"allowedCoTasks":["cpu","network"],"forbiddenCoTasks":["gpu"]
	}`, hs.URL)
	if err := os.WriteFile(filepath.Join(dir, "test.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/local-models/adopt",
		map[string]any{"model": "test-llm", "context": "262k"}, true)
	if code != 200 || body["ok"] != true {
		t.Fatalf("adopt 应成功：%d %v", code, body)
	}
	taskID, _ := body["taskId"].(string)
	if taskID == "" {
		t.Fatal("adopt 应返回 taskId")
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	foundTask, foundLease := false, false
	for _, task := range st.Tasks {
		if task.ID == taskID {
			foundTask = task.ExclusiveGPU && task.BatchID == "local-model:test-llm"
		}
	}
	for _, lease := range st.Leases {
		if lease.TaskID == taskID && lease.Resources["gpu"] == 1 {
			foundLease = true
		}
	}
	if !foundTask || !foundLease {
		t.Fatalf("应写入独占 task+lease：task=%v lease=%v", foundTask, foundLease)
	}
	code, body = doAPI(t, s, http.MethodPost, "/api/local-models/release",
		map[string]any{"model": "test-llm"}, true)
	if code != 200 || body["removed"] != float64(1) {
		t.Fatalf("release 应移除 holder：%d %v", code, body)
	}
}
