package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 在 /api/tasks 采样 GPU、尚未进入写事务时暂停 B，使两个 start 都通过入口预检。
type delayedModelProbe struct {
	first           atomic.Bool
	entered, resume chan struct{}
}

func (p *delayedModelProbe) Snapshot() core.ProbeResult {
	if p.first.CompareAndSwap(false, true) {
		close(p.entered)
		<-p.resume
	}
	return goodProbe()
}

// 只在 acquire 成功后、执行脚本前的 WithTimeout 暂停 A。放行时上下文已取消。
type modelLaunchPause struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (p *modelLaunchPause) Deadline() (time.Time, bool) {
	p.once.Do(func() { close(p.entered); <-p.Done() })
	return p.Context.Deadline()
}

func TestR1_10_ConcurrentModelStart(t *testing.T) {
	for _, phase := range []string{"approved", "running"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)
			t.Setenv("PATH", dir) // 无启动程序，不运行真实脚本。
			for _, id := range []string{"fake-model", "other"} {
				m := lmAdminManifest(id)
				m["managed"], m["exclusiveGpu"] = true, true
				m["startScript"], m["launchKind"] = filepath.Join(dir, "missing.ps1"), "powershell"
				lmAdminWriteRaw(t, filepath.Join(dir, id+".json"), string(lmAdminMustJSON(t, m)))
			}
			s := newTestServer(t, freeState(), goodProbe())
			s.DurationLog, s.NotifyEventsSync = os.DevNull, true
			request := func(model string) []byte {
				t.Helper()
				code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
					"scope": "batch", "batchId": "local-model:" + model, "maxUses": 1, "ttlMin": 5,
				}, desktopGrantHeaders(s))
				if code != 200 {
					t.Fatalf("grant HTTP %d", code)
				}
				return lmAdminMustJSON(t, map[string]any{
					"model": model, "context": "32k", "grantId": body["grant"].(map[string]any)["id"],
				})
			}
			a, b, other := request("fake-model"), request("fake-model"), request("other")
			var workers sync.WaitGroup
			defer workers.Wait()
			start := func(ctx context.Context, body []byte) <-chan *httptest.ResponseRecorder {
				done := make(chan *httptest.ResponseRecorder, 1)
				req := httptest.NewRequest(http.MethodPost, "/api/local-models/start", bytes.NewReader(body))
				workers.Go(func() {
					w := httptest.NewRecorder()
					s.ServeLocalModelStart(w, req.WithContext(ctx))
					done <- w
				})
				return done
			}
			await := func(ch <-chan *httptest.ResponseRecorder, code int, want string) {
				t.Helper()
				select {
				case w := <-ch:
					var got struct{ Error string }
					if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if w.Code != code || got.Error != want {
						t.Errorf("start = %d %s, want %d %s", w.Code, got.Error, code, want)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("start 未返回")
				}
			}
			load := func() *core.State {
				t.Helper()
				st, err := s.Store.Load()
				if err != nil {
					t.Fatal(err)
				}
				return st
			}

			probe := &delayedModelProbe{entered: make(chan struct{}), resume: make(chan struct{})}
			s.Probes = probe
			resume := sync.OnceFunc(func() { close(probe.resume) })
			defer resume()
			doneB := start(t.Context(), b)
			select {
			case <-probe.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("B 未到达创建事务前")
			}
			// B 还未申请资源，另一模型应能独立走到启动脚本，失败后自行清理。
			await(start(t.Context(), other), 502, "start_failed")
			if s.isLocalModelStarting("other") || !s.isLocalModelStarting("fake-model") {
				t.Fatal("模型间启动保护相互影响")
			}

			if phase == "approved" {
				// 另一请求刚创建任务，尚未 acquire。B 同样不能代它申请租约或删除它。
				code, body := doAPI(t, s, http.MethodPost, "/api/tasks", map[string]any{
					"title": "owner", "kind": "model", "batchId": "local-model:fake-model",
					"resources": []string{"gpu", "cpu"}, "preapproved": true,
				}, true)
				if code != 200 {
					t.Fatalf("create HTTP %d", code)
				}
				id := body["task"].(map[string]any)["id"]
				if st := load(); len(st.Tasks) != 1 || st.Tasks[0].ID != id || st.Tasks[0].Status != core.TaskApproved || len(st.Leases) != 0 {
					t.Fatal("预置任务应已批准且尚未取得租约")
				}
				resume()
				await(doneB, 409, "model_already_running")
				st := load()
				if len(st.Tasks) != 1 || st.Tasks[0].ID != id || st.Tasks[0].Status != core.TaskApproved || len(st.Leases) != 0 || s.isLocalModelStarting("fake-model") {
					t.Fatal("B 改变了其他请求的待启动任务或残留启动标记")
				}
				return
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pause := &modelLaunchPause{Context: ctx, entered: make(chan struct{})}
			doneA := start(pause, a)
			select {
			case <-pause.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("A 未到达脚本执行前")
			}
			before := load()
			if len(before.Tasks) != 1 || len(before.Leases) != 1 || before.Tasks[0].BatchID != "local-model:fake-model" ||
				before.Tasks[0].ID == "" || before.Leases[0].ID == "" {
				t.Fatal("A 未独占租约")
			}
			checkOwner := func(when string) {
				t.Helper()
				st := load()
				if len(st.Tasks) != 1 || len(st.Leases) != 1 || st.Tasks[0].Status != core.TaskRunning || st.Tasks[0].ID != before.Tasks[0].ID ||
					st.Leases[0].ID != before.Leases[0].ID || st.Leases[0].TaskID != st.Tasks[0].ID || st.Tasks[0].LeaseID != st.Leases[0].ID {
					t.Errorf("%s：A 的运行任务和租约未保持关联", when)
				}
			}
			checkOwner("B 返回前")
			resume()
			await(doneB, 409, "model_already_running")
			checkOwner("B 返回后")
			for _, stop := range []bool{true, false} {
				code, body := doAPI(t, s, http.MethodPost, "/api/local-models/stop", map[string]any{"model": "fake-model", "stopProcess": stop}, true)
				if code != 409 || body["error"] != "model_starting" {
					t.Errorf("stopProcess=%v: %d %v, want 409 model_starting", stop, code, body["error"])
				}
			}
			checkOwner("stop 返回后")
			cancel()
			await(doneA, 502, "start_failed")
			if st := load(); len(st.Tasks) != 0 || len(st.Leases) != 0 || s.isLocalModelStarting("fake-model") {
				t.Error("A 启动失败后残留任务、租约或启动标记")
			}
			// A 失败应清理自己的登记，B 原来的一次性授权仍可重试到启动阶段。
			await(start(t.Context(), b), 502, "start_failed")
			if st := load(); len(st.Tasks) != 0 || len(st.Leases) != 0 || s.isLocalModelStarting("fake-model") {
				t.Error("失败重试后残留任务、租约或启动标记")
			}
		})
	}
}
