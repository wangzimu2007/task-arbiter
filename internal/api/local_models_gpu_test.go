package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withGPUProcessScript(t *testing.T, raw string, scriptErr error) {
	t.Helper()
	old := gpuProcessScriptRunner
	oldLocator := gpuProcessScriptLocator
	gpuProcessScriptLocator = func() (string, error) { return "test-gpu-process-memory.ps1", nil }
	gpuProcessScriptRunner = func(ctx context.Context, script string) ([]byte, error) {
		if scriptErr != nil {
			return nil, scriptErr
		}
		return []byte(raw), nil
	}
	t.Cleanup(func() {
		gpuProcessScriptRunner = old
		gpuProcessScriptLocator = oldLocator
	})
}

func serveGPUProcesses(t *testing.T, method string) *httptest.ResponseRecorder {
	t.Helper()
	s := &Server{}
	req := httptest.NewRequest(method, "/api/local-models/gpu-processes", nil)
	rec := httptest.NewRecorder()
	s.ServeLocalModelGPUProcesses(rec, req)
	return rec
}

func decodeGPUResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON: %v body=%s", err, rec.Body.String())
	}
	return out
}

// New payload: canonical dedicatedUsageMiB plus legacy dedicatedMiB alias;
// legacy dedicatedMiB-only input is normalized to both, never to Local.
func TestGPUProcessesNormalizeAliasesAndDegrade(t *testing.T) {
	withGPUProcessScript(t, `{
		"ok":true,"partial":true,"note":"n","source":"s",
		"adapterTotalMiB":24576,"commitWarning":"stale first-card warning",
		"dedicatedUsageTotalMiB":3200.5,
		"processes":[
			{"pid":2,"process":"legacy","dedicatedMiB":3200.5,"sharedMiB":0.27,
			 "adapters":[{"luid":"0x0:0x1","physicalNode":0,"localMiB":null,"dedicatedUsageMiB":3200.5}]},
			{"pid":1,"process":"zero","localMiB":0,"dedicatedUsageMiB":10,"dedicatedCommittedMiB":10,"sharedMiB":0}
		]}`, nil)
	out := decodeGPUResponse(t, serveGPUProcesses(t, http.MethodGet))
	if out["ok"] != true || out["adapterTotalMiB"] != nil || out["commitWarning"] != nil {
		t.Fatalf("capacity/warning must be cleared: %#v", out)
	}
	rows, ok := out["processes"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("processes: %#v", out["processes"])
	}
	legacy := rows[0].(map[string]any)
	if legacy["localMiB"] != nil || legacy["localStatus"] != nil {
		t.Fatalf("missing Local must stay null/unknown, got %#v", legacy)
	}
	if legacy["dedicatedUsageMiB"] != 3200.5 || legacy["dedicatedMiB"] != 3200.5 {
		t.Fatalf("alias must equal Dedicated reading: %#v", legacy)
	}
	if _, exists := legacy["dedicatedCommittedMiB"]; exists {
		t.Fatalf("dedicatedCommittedMiB should be normalized away: %#v", legacy)
	}
	zero := rows[1].(map[string]any)
	if zero["localMiB"] != float64(0) || zero["dedicatedMiB"] != float64(10) || zero["dedicatedUsageMiB"] != float64(10) {
		t.Fatalf("real zero/Dedicated values changed: %#v", zero)
	}
}

func TestGPUProcessesLegacyScriptCompatible(t *testing.T) {
	withGPUProcessScript(t, `{"ok":true,"processes":[{"pid":5,"process":"old","dedicatedMiB":12.3,"sharedMiB":1.2}]}`, nil)
	out := decodeGPUResponse(t, serveGPUProcesses(t, http.MethodGet))
	rows := out["processes"].([]any)
	row := rows[0].(map[string]any)
	if row["dedicatedUsageMiB"] != 12.3 || row["dedicatedMiB"] != 12.3 {
		t.Fatalf("legacy dedicatedMiB not mirrored: %#v", row)
	}
	if row["localMiB"] != nil {
		t.Fatalf("legacy response must not invent Local: %#v", row)
	}
}

func TestGPUProcessesEmptyValidIsNotFailure(t *testing.T) {
	withGPUProcessScript(t, `{"ok":true,"processes":[]}`, nil)
	out := decodeGPUResponse(t, serveGPUProcesses(t, http.MethodGet))
	if rows, ok := out["processes"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("valid empty array must remain empty: %#v", out)
	}
}

func TestGPUProcessesRejectsInvalidPayload(t *testing.T) {
	cases := []string{
		`not json`,
		`null`,
		`{"ok":false,"error":"unavailable"}`,
		`{"ok":true}`,
		`{"ok":true,"processes":null}`,
		`{"ok":true,"processes":{}}`,
		`{"ok":true,"processes":[null]}`,
		`{"ok":true,"processes":[{"pid":0}]}`,
		`{"ok":true,"processes":[{"pid":1,"localMiB":"12"}]}`,
		`{"ok":true,"processes":[{"pid":1,"localMiB":-1}]}`,
		`{"ok":true,"processes":[{"pid":1,"dedicatedMiB":1,"localMiB":0,"adapters":{}}]}`,
	}
	for i, raw := range cases {
		withGPUProcessScript(t, raw, nil)
		rec := serveGPUProcesses(t, http.MethodGet)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "gpu_counters_invalid") {
			t.Fatalf("case %d: status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
}

func TestGPUProcessesRunnerErrorAndMethod(t *testing.T) {
	withGPUProcessScript(t, "", errors.New("powershell failed"))
	rec := serveGPUProcesses(t, http.MethodGet)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "gpu_counters_unavailable") {
		t.Fatalf("runner error: %d %s", rec.Code, rec.Body.String())
	}
	rec = serveGPUProcesses(t, http.MethodPost)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d", rec.Code)
	}
}

func TestFindGPUProcessScriptRequiresExecutableDir(t *testing.T) {
	root := t.TempDir()
	exeDir := filepath.Join(root, "clean-unzip")
	cwd := filepath.Join(root, "unrelated-cwd")
	exeScript := filepath.Join(exeDir, "scripts", "gpu-process-memory.ps1")
	cwdScript := filepath.Join(cwd, "scripts", "gpu-process-memory.ps1")
	for _, p := range []string{exeScript, cwdScript} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := findGPUProcessScript(exeDir)
	if err != nil || got != exeScript {
		t.Fatalf("exe-dir script should win: got=%q err=%v want=%q", got, err, exeScript)
	}
	if err := os.Remove(exeScript); err != nil {
		t.Fatal(err)
	}
	// A scripts/ folder in the working directory must never be selected.
	if _, err := findGPUProcessScript(exeDir); err == nil {
		t.Fatalf("missing adjacent script must fail even when cwd has one: cwdScript=%q", cwdScript)
	}
	if err := os.Remove(cwdScript); err != nil {
		t.Fatal(err)
	}
	if _, err := findGPUProcessScript(exeDir); err == nil {
		t.Fatalf("missing script must fail closed")
	}
}
