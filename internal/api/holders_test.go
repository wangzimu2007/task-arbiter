package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func holderPayload(holderKind, engine string, vram float64) map[string]any {
	return map[string]any{
		"holderKind": holderKind, "engine": engine, "ownerDomain": "user/manual",
		"port": 18188, "pid": 12345, "resources": []string{"gpu", "cpu"},
		"vramGB": vram, "ramGB": 8, "ttlMin": 30,
	}
}

func TestGenericHolderRegisterListRelease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/holders", holderPayload("manual-engine", "comfyui", 21), true)
	if code != 200 || body["ok"] != true {
		t.Fatalf("登记应 200：%d %v", code, body)
	}
	holderID, _ := body["holderId"].(string)
	if holderID == "" || body["leaseId"] == nil || body["expiresAt"] == nil {
		t.Fatalf("登记响应缺字段：%v", body)
	}

	code, body = doAPI(t, s, http.MethodGet, "/api/holders", nil, false)
	if code != 200 {
		t.Fatalf("列表应 200：%d %v", code, body)
	}
	holders, _ := body["holders"].([]any)
	if len(holders) != 1 {
		t.Fatalf("应列出 1 个 holder：%v", holders)
	}
	h, _ := holders[0].(map[string]any)
	if h["holderKind"] != "manual-engine" || h["engine"] != "comfyui" || h["preemptible"] != false {
		t.Fatalf("holder 视图字段不对：%v", h)
	}

	code, body = doAPI(t, s, http.MethodPost, "/api/holders/"+holderID+"/release", nil, true)
	if code != 200 || body["released"] != true {
		t.Fatalf("首次释放应成功：%d %v", code, body)
	}
	code, body = doAPI(t, s, http.MethodPost, "/api/holders/"+holderID+"/release", nil, true)
	if code != 200 || body["released"] != false {
		t.Fatalf("重复释放应幂等：%d %v", code, body)
	}
}

func TestManualEngineTaskHasLeaseID(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/holders", holderPayload("manual-engine", "comfyui", 21), true)
	if code != 200 || body["ok"] != true {
		t.Fatalf("登记应 200：%d %v", code, body)
	}
	id, _ := body["holderId"].(string)
	leaseID, _ := body["leaseId"].(string)
	if id == "" || leaseID == "" {
		t.Fatalf("登记响应缺 holderId/leaseId：%v", body)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	var task *core.Task
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			task = &st.Tasks[i]
			break
		}
	}
	if task == nil {
		t.Fatalf("找不到 holder 任务 %s", id)
	}
	if task.Kind != "manual-engine" || task.LeaseID != leaseID {
		t.Fatalf("新登记任务应关联 LeaseID=%s：%+v", leaseID, task)
	}
}

func TestGenericHolderQueueActive(t *testing.T) {
	st := freeState()
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-queue", Title: "Runtime-Batch-Manual", Kind: "image",
		BatchID: "runtime-batch:q1", Status: core.TaskRunning,
		Resources: map[string]int{"gpu": 1},
	})
	st.Leases = append(st.Leases, core.Lease{
		ID: "lease-queue", TaskID: "task-queue", Resources: map[string]int{"gpu": 1},
	})
	s := newTestServer(t, st, goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/holders", holderPayload("manual-engine", "comfyui", 21), true)
	if code != http.StatusConflict || body["error"] != "queue_active" {
		t.Fatalf("queue 活跃时 manual holder 应 409 queue_active：%d %v", code, body)
	}
}

func TestGenericHolderBlocksQueueAcquire(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/holders", holderPayload("manual-engine", "comfyui", 21), true)
	if code != 200 {
		t.Fatalf("先登记 holder 失败：%d %v", code, body)
	}
	code, body = doAPI(t, s, http.MethodPost, "/api/tasks", map[string]any{
		"title": "Runtime-Batch-Manual", "kind": "image",
		"resources": []string{"gpu"}, "durationMin": 5,
	}, true)
	if code != 200 {
		t.Fatalf("建 queue task 失败：%d %v", code, body)
	}
	task, _ := body["task"].(map[string]any)
	taskID, _ := task["id"].(string)
	code, body = doAPI(t, s, http.MethodPost, "/api/acquire", map[string]any{"id": taskID}, true)
	if code != http.StatusConflict || body["error"] != "engine_owned_by_manual" {
		t.Fatalf("manual holder 存在时 queue acquire 应 409 engine_owned_by_manual：%d %v", code, body)
	}
}

func TestGenericHolderLocalModelBlocksQueue(t *testing.T) {
	st := freeState()
	v := 20.0
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-local", Title: "本地模型：测试", Kind: "model",
		BatchID: "local-model:test", ExclusiveGPU: true,
		VramGB: &v, Status: core.TaskRunning, Resources: map[string]int{"gpu": 1},
	})
	st.Leases = append(st.Leases, core.Lease{
		ID: "lease-local", TaskID: "task-local", Resources: map[string]int{"gpu": 1},
	})
	s := newTestServer(t, st, goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/tasks", map[string]any{
		"title": "Runtime-Batch-Manual", "kind": "image",
		"resources": []string{"gpu"}, "durationMin": 5,
	}, true)
	if code != 200 {
		t.Fatalf("建 queue task 失败：%d %v", code, body)
	}
	task, _ := body["task"].(map[string]any)
	code, body = doAPI(t, s, http.MethodPost, "/api/acquire", map[string]any{"id": task["id"]}, true)
	if code != http.StatusConflict || body["error"] != "external_model_holder" {
		t.Fatalf("local holder 存在时 queue acquire 应 409 external_model_holder：%d %v", code, body)
	}
}

func TestGenericHolderTTLReclaimsOnly(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodPost, "/api/holders", holderPayload("manual-engine", "comfyui", 21), true)
	if code != 200 {
		t.Fatalf("登记失败：%d %v", code, body)
	}
	holderID := body["holderId"].(string)
	now := time.Now()
	if err := s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			if st.Leases[i].TaskID == holderID {
				st.Leases[i].ExpiresAt = core.TimeOf(now.Add(-time.Minute))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := s.MaintainGenericHolders(now); n != 1 {
		t.Fatalf("TTL 应回收 1 个 holder，实际 %d", n)
	}
	st, _ := s.Store.Load()
	if len(st.Leases) != 0 || len(st.Tasks) != 0 {
		t.Fatalf("TTL 回收后账本应为空：tasks=%d leases=%d", len(st.Tasks), len(st.Leases))
	}
}

func TestLocalModelPreemptibleFieldsReadOnly(t *testing.T) {
	dir := t.TempDir()
	raw := `{
		"id":"pre-1","displayName":"Pre","backend":"ollama","class":"small",
		"managed":false,"exclusiveGpu":false,"vramPeakGB":4,"ramPeakGB":1,
		"ownerDomain":"llm","preemptible":true,
		"contexts":[{"name":"default","maxContext":4096,"kvCacheGB":1,"vramPeakGB":4}]
	}`
	if err := os.WriteFile(filepath.Join(dir, "pre.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)
	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodGet, "/api/local-models", nil, false)
	if code != 200 {
		t.Fatalf("local-models 应 200：%d %v", code, body)
	}
	models, _ := body["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("应返回 1 个模型：%v", models)
	}
	m := models[0].(map[string]any)
	if m["ownerDomain"] != "llm" || m["preemptible"] != true {
		t.Fatalf("preemptible/ownerDomain 只读字段未返回：%v", m)
	}
}
