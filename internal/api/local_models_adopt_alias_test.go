package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A7 的借还入口用 /health 返回的 model 与 max_context 发 adopt；adopt 需接受
// healthModel 别名（Inkling id≠healthModel）和 max_context 数值（262144/65536）。
func TestLocalModelAdoptHealthAliasesAndMaxContext(t *testing.T) {
	healthModel := "Inkling-2-Mini-Unbound"
	healthMax := 65536
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": true, "model": healthModel, "max_context": healthMax})
	}))
	defer hs.Close()

	dir := t.TempDir()
	writeManifest := func(name, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest("inkling.json", `{
		"id":"inkling-2-mini","displayName":"Inkling 2 Mini","backend":"basalt",
		"class":"heavy","managed":true,"exclusiveGpu":true,"vramPeakGB":18.6,"ramPeakGB":0.9,
		"fileGB":18.38,"port":8095,"healthUrl":"`+hs.URL+`","healthModel":"Inkling-2-Mini-Unbound",
		"startScript":"","stopScript":"","launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":65536,"kvCacheGB":1.5,"vramPeakGB":18.6}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`)
	writeManifest("mtp.json", `{
		"id":"qwen4-abliterated-262k-mtp","displayName":"Qwen4 262K MTP","backend":"basalt",
		"class":"heavy","managed":true,"exclusiveGpu":true,"vramPeakGB":22.7,"ramPeakGB":0.9,
		"fileGB":32.02,"port":8095,"healthUrl":"`+hs.URL+`","healthModel":"qwen4-abliterated-262k-mtp",
		"startScript":"","stopScript":"","launchKind":"powershell",
		"contexts":[{"name":"262k","maxContext":262144,"kvCacheGB":3,"vramPeakGB":22.7},{"name":"262144","maxContext":262144,"kvCacheGB":3,"vramPeakGB":22.7}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`)
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)
	s := newTestServer(t, freeState(), goodProbe())

	// Inkling：health 名当 model、65536 当 context，应映射到 manifest id + default 档。
	code, body := doAPI(t, s, http.MethodPost, "/api/local-models/adopt",
		map[string]any{"model": "Inkling-2-Mini-Unbound", "context": "65536"}, true)
	if code != 200 || body["model"] != "inkling-2-mini" || body["context"] != "default" {
		t.Fatalf("Inkling health 别名/数值 context adopt 应 200 且映射：%d %v", code, body)
	}
	// release 同样接受 health 别名（A7 可能拿 health 名来释放）。
	code, body = doAPI(t, s, http.MethodPost, "/api/local-models/release",
		map[string]any{"model": "Inkling-2-Mini-Unbound"}, true)
	if code != 200 || body["removed"] != float64(1) {
		t.Fatalf("Inkling health 别名 release 应 200 removed=1：%d %v", code, body)
	}

	// 262k-mtp：A7 脚本传 health.max_context=262144；manifest 有数值别名档。
	healthModel = "qwen4-abliterated-262k-mtp"
	healthMax = 262144
	code, body = doAPI(t, s, http.MethodPost, "/api/local-models/adopt",
		map[string]any{"model": "qwen4-abliterated-262k-mtp", "context": "262144"}, true)
	if code != 200 || body["model"] != "qwen4-abliterated-262k-mtp" {
		t.Fatalf("262k-mtp 数值 context adopt 应 200：%d %v", code, body)
	}
	code, body = doAPI(t, s, http.MethodPost, "/api/local-models/release",
		map[string]any{"model": "qwen4-abliterated-262k-mtp"}, true)
	if code != 200 || body["removed"] != float64(1) {
		t.Fatalf("262k-mtp release 应 200 removed=1：%d %v", code, body)
	}
}
