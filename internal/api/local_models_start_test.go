package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

func TestLocalModelStartConsumesDesktopGrant(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"loaded": true, "model": "fake-model"})
	}))
	defer health.Close()

	dir := t.TempDir()
	startScript := filepath.Join(dir, "fake-start.ps1")
	if err := os.WriteFile(startScript, []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"id":"fake-model","displayName":"Fake Model","backend":"fake",
		"class":"small","managed":true,"exclusiveGpu":true,
		"vramPeakGB":1,"ramPeakGB":0.1,"fileGB":0.1,
		"port":0,"healthUrl":%q,"healthModel":"fake-model",
		"startScript":%q,"stopScript":"","launchKind":"powershell",
		"contexts":[{"name":"default","maxContext":1024,"kvCacheGB":0.1,"vramPeakGB":1}],
		"allowedCoTasks":["cpu"],"forbiddenCoTasks":["gpu"]
	}`, health.URL, startScript)
	if err := os.WriteFile(filepath.Join(dir, "fake.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)

	s := newTestServer(t, freeState(), goodProbe())
	headers := desktopGrantHeaders(s)
	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "local-model:fake-model", "maxUses": 1, "ttlMin": 5,
	}, headers)
	if code != 200 {
		t.Fatalf("签发 grant 失败：%d %v", code, body)
	}
	grantID := body["grant"].(map[string]any)["id"].(string)

	code, out := doAPI(t, s, http.MethodPost, "/api/local-models/start",
		map[string]any{"model": "fake-model", "context": "default", "grantId": grantID}, true)
	if code != 200 || out["ok"] != true {
		t.Fatalf("带 grant 启动应成功：%d %v", code, out)
	}
	if out["taskId"] == "" || out["leaseId"] == "" {
		t.Fatalf("启动应返回 task/lease：%v", out)
	}

	// 无 grant 必须拒绝。
	code, out = doAPI(t, s, http.MethodPost, "/api/local-models/start",
		map[string]any{"model": "fake-model", "context": "default"}, true)
	if code != http.StatusForbidden || out["error"] != "desktop_grant_required" {
		t.Fatalf("无 grant 应 403：%d %v", code, out)
	}
}

// 保证 desktopGrantHeaders 的 header 名与本测试引用一致。
var _ = apibase.HeaderDesktopCap
