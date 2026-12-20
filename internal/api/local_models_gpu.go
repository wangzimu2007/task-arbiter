package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// gpuProcessScriptRunner is replaceable in handler tests so no real counter or
// PowerShell process is needed. Production always runs the bundled script.
var gpuProcessScriptRunner = func(ctx context.Context, script string) ([]byte, error) {
	//nolint:gosec // script 是仓库内固定脚本路径，参数不含用户输入
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script)
	return cmd.Output()
}

var gpuProcessScriptLocator = resolveGPUProcessScriptPath

// findGPUProcessScript prefers the script bundled next to the executable
// (portable zip / controlled install). cwd fallback keeps the existing repo
// service (bin\arbiter.exe launched from repo root) working until packaging is
// fully rolled out. Each candidate is checked as a regular file.
func findGPUProcessScript(exeDir, cwd string) (string, error) {
	candidates := make([]string, 0, 2)
	if exeDir != "" {
		candidates = append(candidates, filepath.Join(exeDir, "scripts", "gpu-process-memory.ps1"))
	}
	if cwd != "" {
		candidates = append(candidates, filepath.Join(cwd, "scripts", "gpu-process-memory.ps1"))
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			abs, absErr := filepath.Abs(candidate)
			if absErr != nil {
				return "", absErr
			}
			return abs, nil
		}
	}
	return "", errors.New("gpu-process-memory.ps1 not found next to executable or under scripts/")
}

func resolveGPUProcessScriptPath() (string, error) {
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	cwd, _ := os.Getwd()
	return findGPUProcessScript(exeDir, cwd)
}

func gpuMiBValue(v any) (float64, bool) {
	n, ok := v.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return 0, false
	}
	return n, true
}

func gpuOptionalMiB(row map[string]any, key string) error {
	v, ok := row[key]
	if !ok || v == nil {
		return nil
	}
	if _, ok := gpuMiBValue(v); !ok {
		return fmt.Errorf("%s must be a finite non-negative number or null", key)
	}
	return nil
}

// normalizeGPUProcessPayload validates the script's JSON before it reaches the
// browser and keeps both the canonical dedicatedUsageMiB and the legacy
// dedicatedMiB alias equal to the Dedicated Usage reading (never Local).
func normalizeGPUProcessPayload(raw []byte) (map[string]any, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, errors.New("null payload")
	}
	ok, okBool := root["ok"].(bool)
	if !okBool || !ok {
		return nil, errors.New("script reported failure")
	}
	rawProcs, exists := root["processes"]
	if !exists {
		return nil, errors.New("missing processes")
	}
	procs, okArray := rawProcs.([]any)
	if !okArray {
		return nil, errors.New("processes must be an array")
	}
	outProcs := make([]any, 0, len(procs))
	for i, rawProc := range procs {
		row, okRow := rawProc.(map[string]any)
		if !okRow || row == nil {
			return nil, fmt.Errorf("process %d must be an object", i)
		}
		pid, okPid := gpuMiBValue(row["pid"])
		if !okPid || pid <= 0 || math.Trunc(pid) != pid {
			return nil, fmt.Errorf("process %d has invalid pid", i)
		}
		if proc, exists := row["process"]; exists && proc != nil {
			if _, okString := proc.(string); !okString {
				return nil, fmt.Errorf("process %d has invalid process name", i)
			}
		}
		for _, key := range []string{"localMiB", "dedicatedUsageMiB", "dedicatedCommittedMiB", "dedicatedMiB", "sharedMiB"} {
			if err := gpuOptionalMiB(row, key); err != nil {
				return nil, fmt.Errorf("process %d: %w", i, err)
			}
		}
		var dedicated any
		for _, key := range []string{"dedicatedUsageMiB", "dedicatedCommittedMiB", "dedicatedMiB"} {
			if v, exists := row[key]; exists && v != nil {
				dedicated = v
				break
			}
		}
		if _, exists := row["localMiB"]; !exists {
			row["localMiB"] = nil
		}
		row["dedicatedUsageMiB"] = dedicated
		row["dedicatedMiB"] = dedicated // migration alias; same Dedicated reading, never Local
		delete(row, "dedicatedCommittedMiB")
		if adapters, exists := row["adapters"]; exists && adapters != nil {
			arr, okAdapters := adapters.([]any)
			if !okAdapters {
				return nil, fmt.Errorf("process %d adapters must be an array", i)
			}
			for j, rawAdapter := range arr {
				adapter, okAdapter := rawAdapter.(map[string]any)
				if !okAdapter || adapter == nil {
					return nil, fmt.Errorf("process %d adapter %d must be an object", i, j)
				}
				for _, key := range []string{"localMiB", "dedicatedUsageMiB", "dedicatedCommittedMiB", "dedicatedMiB", "sharedMiB"} {
					if err := gpuOptionalMiB(adapter, key); err != nil {
						return nil, fmt.Errorf("process %d adapter %d: %w", i, j, err)
					}
				}
			}
		}
		outProcs = append(outProcs, row)
	}
	out := map[string]any{"ok": true, "processes": outProcs}
	for _, key := range []string{"source", "note", "partial", "counters", "dedicatedUsageTotalMiB"} {
		if v, exists := root[key]; exists {
			out[key] = v
		}
	}
	if v, exists := out["dedicatedUsageTotalMiB"]; exists && v != nil {
		if _, ok := gpuMiBValue(v); !ok {
			return nil, errors.New("dedicatedUsageTotalMiB must be a finite non-negative number or null")
		}
	}
	// Capacity is not aligned with per-adapter samples in this revision. Never
	// forward a first-GPU capacity comparison or warning from an older payload.
	out["adapterTotalMiB"] = nil
	out["commitWarning"] = nil
	return out, nil
}

// ServeLocalModelGPUProcesses 返回 Windows GPU Process Memory 的 per-process
// local（Local Usage 本地段进程计数，优先参考）/ dedicatedUsageMiB（Dedicated
// Usage 原计数，可能偏高；不是实测 commit）/ shared 用量，并保留 dedicatedMiB
// 旧字段迁移别名。它只是观测/告警辅助，不是准入闸门；容量与合计不做猜测。
func (s *Server) ServeLocalModelGPUProcesses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	script, err := gpuProcessScriptLocator()
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("gpu_script_unavailable", err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	raw, err := gpuProcessScriptRunner(ctx, script)
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("gpu_counters_unavailable", err.Error()))
		return
	}
	out, err := normalizeGPUProcessPayload(raw)
	if err != nil {
		apibase.WriteJSON(w, http.StatusServiceUnavailable, apibase.ErrBody("gpu_counters_invalid", err.Error()))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, out)
}
