package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func seedLocalModelHolder(st *core.State) {
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-model-fake", Title: "本地模型：Fake", Kind: "model",
		BatchID: "local-model:fake-model", Status: core.TaskRunning,
		Resources: map[string]int{"gpu": 1, "cpu": 1}, ExclusiveGPU: true,
	})
	st.Leases = append(st.Leases, core.Lease{
		ID: "lease-model-fake", TaskID: "task-model-fake", Title: "本地模型：Fake",
		Resources: map[string]int{"gpu": 1, "cpu": 1},
	})
}

func countHolderTasks(st *core.State) (tasks, leases int) {
	for i := range st.Tasks {
		if st.Tasks[i].BatchID == "local-model:fake-model" {
			tasks++
		}
	}
	for i := range st.Leases {
		if st.Leases[i].TaskID == "task-model-fake" {
			leases++
		}
	}
	return
}

// R1-11：stopProcess=true 必须先确认停止再释放；stop 失败或仍 loaded 时租约/登记保留。
func TestR1_11_StopKeepsLeaseUntilConfirmed(t *testing.T) {
	var loaded atomic.Bool
	loaded.Store(true)
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": loaded.Load(), "model": "fake-model"})
	}))
	defer health.Close()

	dir := t.TempDir()
	stopScript := filepath.Join(dir, "fake-stop.ps1")
	if err := os.WriteFile(stopScript, []byte("exit 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"id":"fake-model","displayName":"Fake Model","backend":"fake",
		"class":"small","managed":true,"exclusiveGpu":true,
		"vramPeakGB":1,"ramPeakGB":0.1,"fileGB":0.1,
		"port":0,"healthUrl":%q,"healthModel":"fake-model",
		"startScript":"","stopScript":%q,"launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":0.1,"vramPeakGB":1}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`, health.URL, stopScript)
	if err := os.WriteFile(filepath.Join(dir, "fake.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	st := freeState()
	seedLocalModelHolder(st)
	s := newTestServer(t, st, goodProbe())

	// 1) 停止脚本失败：返回 stop_failed，租约/任务保留。
	code, out := doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": true}, true)
	if code != http.StatusBadGateway || out["error"] != "stop_failed" {
		t.Fatalf("停止脚本失败应 502 stop_failed：%d %v", code, out)
	}
	cur, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 1 || leases != 1 {
		t.Fatalf("停止失败后租约/任务应保留：tasks=%d leases=%d", tasks, leases)
	}

	// 2) 脚本成功但 health 仍 loaded：仍视为未停止，保留租约/任务。
	if err := os.WriteFile(stopScript, []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out = doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": true}, true)
	if code != http.StatusBadGateway || out["error"] != "stop_failed" {
		t.Fatalf("仍 loaded 应 502 stop_failed：%d %v", code, out)
	}
	cur, err = s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 1 || leases != 1 {
		t.Fatalf("仍 loaded 时租约/任务应保留：tasks=%d leases=%d", tasks, leases)
	}

	// 3) health 不再 loaded：确认停止后才 release/delete。
	loaded.Store(false)
	code, out = doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": true}, true)
	if code != http.StatusOK || out["ok"] != true || out["stopped"] != true {
		t.Fatalf("确认停止后应 200 stopped=true：%d %v", code, out)
	}
	cur, err = s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 0 || leases != 0 {
		t.Fatalf("确认停止后应释放并删除登记：tasks=%d leases=%d", tasks, leases)
	}
}

// 真实 Basalt 停止脚本会关闭服务：脚本成功 + health 连接拒绝（且非启动中）应视为已停、释放。
func TestR1_11_StopHealthRefusedAfterScript(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": true, "model": "fake-model"})
	}))
	healthURL := health.URL
	health.Close()
	dir := t.TempDir()
	stopScript := filepath.Join(dir, "fake-stop.ps1")
	if err := os.WriteFile(stopScript, []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"id":"fake-model","displayName":"Fake Model","backend":"fake",
		"class":"small","managed":true,"exclusiveGpu":true,
		"vramPeakGB":1,"ramPeakGB":0.1,"fileGB":0.1,
		"port":0,"healthUrl":%q,"healthModel":"fake-model",
		"startScript":"","stopScript":%q,"launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":0.1,"vramPeakGB":1}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`, healthURL, stopScript)
	if err := os.WriteFile(filepath.Join(dir, "fake.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	st := freeState()
	seedLocalModelHolder(st)
	s := newTestServer(t, st, goodProbe())
	code, out := doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": true}, true)
	if code != http.StatusOK || out["ok"] != true || out["stopped"] != true {
		t.Fatalf("health 连接拒绝（脚本成功/非启动中）应视为已停：%d %v", code, out)
	}
	cur, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 0 || leases != 0 {
		t.Fatalf("健康服务已关后应释放/删除：tasks=%d leases=%d", tasks, leases)
	}
}

// 启动中 stop 应 409 model_starting，不能释放仍在拉起的模型。
func TestR1_11_StopDuringStartIsRejected(t *testing.T) {
	dir := t.TempDir()
	stopScript := filepath.Join(dir, "fake-stop.ps1")
	if err := os.WriteFile(stopScript, []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"id":"fake-model","displayName":"Fake Model","backend":"fake",
		"class":"small","managed":true,"exclusiveGpu":true,
		"vramPeakGB":1,"ramPeakGB":0.1,"fileGB":0.1,
		"port":0,"healthUrl":"http://127.0.0.1:1/unused","healthModel":"fake-model",
		"startScript":"","stopScript":%q,"launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":0.1,"vramPeakGB":1}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`, stopScript)
	if err := os.WriteFile(filepath.Join(dir, "fake.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	st := freeState()
	seedLocalModelHolder(st)
	s := newTestServer(t, st, goodProbe())
	s.markLocalModelStarting("fake-model", true)
	defer s.markLocalModelStarting("fake-model", false)
	code, out := doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": true}, true)
	if code != http.StatusConflict || out["error"] != "model_starting" {
		t.Fatalf("启动中应 409 model_starting：%d %v", code, out)
	}
	cur, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 1 || leases != 1 {
		t.Fatalf("启动中不应释放/删除：tasks=%d leases=%d", tasks, leases)
	}
}

// 仅解除登记（stopProcess=false）：不运行 stopScript，直接释放/删除，stopped=false。
func TestR1_11_ReleaseOnlyDoesNotRunStopScript(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "stop-ran.txt")
	stopScript := filepath.Join(dir, "fake-stop.ps1")
	if err := os.WriteFile(stopScript, []byte("Set-Content -Path '"+marker+"' -Value ran\nexit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"id":"fake-model","displayName":"Fake Model","backend":"fake",
		"class":"small","managed":true,"exclusiveGpu":true,
		"vramPeakGB":1,"ramPeakGB":0.1,"fileGB":0.1,
		"port":0,"healthUrl":"http://127.0.0.1:1/unused","healthModel":"fake-model",
		"startScript":"","stopScript":%q,"launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":0.1,"vramPeakGB":1}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`, stopScript)
	if err := os.WriteFile(filepath.Join(dir, "fake.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	st := freeState()
	seedLocalModelHolder(st)
	s := newTestServer(t, st, goodProbe())

	code, out := doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": false}, true)
	if code != http.StatusOK || out["ok"] != true || out["stopped"] != false {
		t.Fatalf("仅解除登记应 200 stopped=false：%d %v", code, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("stopProcess=false 不应运行 stopScript")
	}
	cur, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 0 || leases != 0 {
		t.Fatalf("仅解除登记应释放/删除：tasks=%d leases=%d", tasks, leases)
	}
	// 幂等：holder 已不存在时重复 stop 返回 200 alreadyGone=true，不 404/502。
	code, out = doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": false}, true)
	if code != http.StatusOK || out["ok"] != true || out["alreadyGone"] != true {
		t.Fatalf("重复 stop 应幂等 200 alreadyGone=true：%d %v", code, out)
	}
}

// health 返回 500（无法确认）时不得释放租约/登记；返回 502 stop_failed。
func TestR1_11_StopUncertainHealthKeepsLease(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer health.Close()
	dir := t.TempDir()
	stopScript := filepath.Join(dir, "fake-stop.ps1")
	if err := os.WriteFile(stopScript, []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"id":"fake-model","displayName":"Fake Model","backend":"fake",
		"class":"small","managed":true,"exclusiveGpu":true,
		"vramPeakGB":1,"ramPeakGB":0.1,"fileGB":0.1,
		"port":0,"healthUrl":%q,"healthModel":"fake-model",
		"startScript":"","stopScript":%q,"launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":0.1,"vramPeakGB":1}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`, health.URL, stopScript)
	if err := os.WriteFile(filepath.Join(dir, "fake.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	st := freeState()
	seedLocalModelHolder(st)
	s := newTestServer(t, st, goodProbe())
	code, out := doAPI(t, s, http.MethodPost, "/api/local-models/stop",
		map[string]any{"model": "fake-model", "stopProcess": true}, true)
	if code != http.StatusBadGateway || out["error"] != "stop_failed" {
		t.Fatalf("health 无法确认应 502 stop_failed：%d %v", code, out)
	}
	cur, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tasks, leases := countHolderTasks(cur); tasks != 1 || leases != 1 {
		t.Fatalf("无法确认停止时租约/任务应保留：tasks=%d leases=%d", tasks, leases)
	}
}
