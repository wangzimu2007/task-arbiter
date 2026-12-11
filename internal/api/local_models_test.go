package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestLocalModelsListAndPreflight(t *testing.T) {
	dir := t.TempDir()
	raw := `{
		"id":"test-llm-262k","displayName":"Test LLM","backend":"basalt",
		"class":"heavy","managed":false,"exclusiveGpu":true,
		"vramPeakGB":20,"ramPeakGB":1,"fileGB":18,
		"port":0,
		"contexts":[
			{"name":"262k","maxContext":262144,"kvCacheGB":2.0,"vramPeakGB":20},
			{"name":"128k","maxContext":131072,"kvCacheGB":1.0,"vramPeakGB":19}
		],
		"allowedCoTasks":["cpu","network"],"forbiddenCoTasks":["gpu"]
	}`
	if err := os.WriteFile(filepath.Join(dir, "test.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, "GET", "/api/local-models", nil, false)
	if code != 200 || body["models"] == nil {
		t.Fatalf("list 应 200 且有 models：%d %v", code, body)
	}
	code, body = doAPI(t, s, "POST", "/api/local-models/preflight",
		map[string]any{"model": "test-llm-262k", "context": "128k"}, true)
	if code != 200 {
		t.Fatalf("preflight 应 200：%d %v", code, body)
	}
	if body["fit"] != true || body["exclusiveGpu"] != true {
		t.Fatalf("空闲状态应 fit 且 exclusive：%v", body)
	}
	code, body = doAPI(t, s, "POST", "/api/local-models/preflight",
		map[string]any{"model": "missing"}, true)
	if code != 404 {
		t.Fatalf("未知模型应 404：%d %v", code, body)
	}
}

func TestLocalModelsDirDefaults(t *testing.T) {
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", "")
	if got := localModelsDir(); got != filepath.Join("config", "local-models") {
		t.Fatalf("默认目录不对：%q", got)
	}
}

func TestExclusiveGPUAdmission(t *testing.T) {
	base := func() *core.State {
		st := freeState()
		st.Resources = map[string]core.Resource{
			"gpu": {Capacity: 1}, "cpu": {Capacity: 2},
		}
		st.Leases = []core.Lease{{
			ID: "lease-normal", TaskID: "task-normal",
			Resources: map[string]int{"gpu": 1, "cpu": 1},
		}}
		st.Tasks = []core.Task{{ID: "task-normal", Kind: "image",
			Resources: map[string]int{"gpu": 1, "cpu": 1}, Status: core.TaskRunning}}
		return st
	}
	probe := goodProbe()
	cfg := core.DefaultAdmitConfig()
	task := &core.Task{ID: "exclusive", Kind: "model", ExclusiveGPU: true,
		Resources: map[string]int{"gpu": 1}, VramGB: floatPtr(10)}
	if ok, why := core.Admit(base(), task, probe, cfg); ok {
		t.Fatalf("有普通 GPU 租约时独占任务应被拒，why=%s", why)
	}

	st := base()
	st.Leases[0].TaskID = "task-exclusive"
	st.Tasks[0] = core.Task{ID: "task-exclusive", Kind: "model", ExclusiveGPU: true,
		Resources: map[string]int{"gpu": 1}, Status: core.TaskRunning}
	normal := &core.Task{ID: "normal", Kind: "image", Resources: map[string]int{"gpu": 1},
		VramGB: floatPtr(4)}
	if ok, why := core.Admit(st, normal, probe, cfg); ok {
		t.Fatalf("独占持有者存在时普通 GPU 任务应被拒，why=%s", why)
	}
}
