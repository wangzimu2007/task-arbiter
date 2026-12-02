package main

// `arbiter status` 的单测（T71）：
//   - 服务可达：退出码语义、JSON 字段、DB 可读性、单写者锁探测；
//   - 服务不可达：仍输出完整报告（build 信息用于确认「跑的是哪个二进制」）；
//   - 人类可读输出的关键行；
//   - -addr 归一化（host:port ↔ http://）。
//
// 全部用 httptest 假服务 + 临时库，不连真实服务、不碰 data/ 与生产库。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// fakeStatusHandler 模拟服务的 /api/health 与 /api/metrics。
func fakeStatusHandler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSONTest(w, map[string]any{
			"ok": true, "pid": 4242, "stateReadable": true,
			"version": "1.2.3", "commit": "deadbee", "uptimeSec": 120,
		})
	})
	mux.HandleFunc("/api/metrics", func(w http.ResponseWriter, r *http.Request) {
		writeJSONTest(w, map[string]any{
			"ok":    true,
			"build": map[string]any{"version": "1.2.3", "commit": "deadbee", "buildTime": "2026-12-02T21:00:00Z"},
			"counters": map[string]any{
				"tasks":         map[string]any{"total": 3, "byStatus": map[string]any{"pending": 1}},
				"leases":        2,
				"pending":       1,
				"expiredLeases": 0,
				"notify":        map[string]any{"sent": 5, "failed": 1, "skipped": 2, "byReason": map[string]any{}},
				"backup":        map[string]any{"ok": 4, "failed": 0},
				"audit":         map[string]any{"status": "ok", "total": 9},
				"dbBytes":       4096,
				"logBytes":      128,
				"goroutines":    17,
			},
		})
	})
	return mux
}

func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// newStatusTestDB 建一个可读的临时库。
func newStatusTestDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "arbiter.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("建测试库失败：%v", err)
	}
	if err := db.Save(&core.State{SchemaVersion: 1}); err != nil {
		t.Fatalf("写测试库失败：%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭测试库失败：%v", err)
	}
	return path
}

// 服务可达：OK=true、JSON 字段齐全、DB 可读、锁空闲（没人持有）。
func TestRunStatusReachableJSON(t *testing.T) {
	srv := httptest.NewServer(fakeStatusHandler(t))
	defer srv.Close()
	dbPath := newStatusTestDB(t)

	rep := runStatus(statusOptions{BaseURL: srv.URL, DBPath: dbPath, Timeout: 2 * time.Second})
	if !rep.OK || !rep.Reachable {
		t.Fatalf("应可达且 OK：%+v", rep)
	}
	if rep.Health["ok"] != true || rep.Metrics == nil {
		t.Fatalf("health/metrics 没读到：%+v", rep)
	}
	if !rep.DB.Exists || !rep.DB.Readable || rep.DB.SizeBytes <= 0 {
		t.Fatalf("DB 探测不对：%+v", rep.DB)
	}
	if rep.WriterLock.Held {
		t.Fatalf("没人持锁时 held 应为 false：%+v", rep.WriterLock)
	}
	if rep.Build.Version != buildinfo.Snapshot().Version {
		t.Fatalf("build.version 不对：%+v", rep.Build)
	}

	var buf bytes.Buffer
	if err := writeStatusJSON(&buf, rep); err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("JSON 不合法：%v（%s）", err, buf.String())
	}
	for _, key := range []string{"ok", "at", "endpoint", "reachable", "build", "db", "writerLock", "health", "metrics"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("JSON 缺字段 %s：%s", key, buf.String())
		}
	}
}

// 服务不可达：退出码语义（OK=false），报告仍带 build 信息与错误原因。
func TestRunStatusUnreachable(t *testing.T) {
	// 先起一个服务拿到端口，再关掉 —— 保证端口没人监听且不会碰真实服务。
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	rep := runStatus(statusOptions{BaseURL: url, DBPath: filepath.Join(t.TempDir(), "nope.db"), Timeout: 500 * time.Millisecond})
	if rep.OK || rep.Reachable {
		t.Fatalf("关掉的服务不应可达：%+v", rep)
	}
	if rep.Error == "" {
		t.Fatalf("不可达时应有 Error：%+v", rep)
	}
	if rep.Build.Version == "" || rep.Build.Commit == "" {
		t.Fatalf("不可达也要给出本地构建信息：%+v", rep.Build)
	}
	// 库不存在：exists/readable 都 false，且不创建任何文件。
	if rep.DB.Exists || rep.DB.Readable {
		t.Fatalf("不存在的库不应报可读：%+v", rep.DB)
	}
	if _, err := os.Stat(rep.DB.Path); !os.IsNotExist(err) {
		t.Fatalf("status 不应创建库文件：%v", err)
	}
}

// 单写者锁被另一个「活着的持有者」占住时：held=true + holder 信息。
// 同进程再抢一次锁会失败（Windows 共享模式/Unix flock），正好用来模拟。
func TestRunStatusWriterLockHeld(t *testing.T) {
	srv := httptest.NewServer(fakeStatusHandler(t))
	defer srv.Close()
	dbPath := newStatusTestDB(t)

	lock, err := store.AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("测试应先拿到锁：%v", err)
	}
	defer func() { _ = lock.Release() }()

	rep := runStatus(statusOptions{BaseURL: srv.URL, DBPath: dbPath, Timeout: 2 * time.Second})
	if !rep.WriterLock.Held {
		t.Fatalf("锁被持有时应报 held=true：%+v", rep.WriterLock)
	}
	if rep.WriterLock.HolderPID != os.Getpid() {
		t.Fatalf("holder pid 应为当前进程：%+v", rep.WriterLock)
	}
}

// 人类可读输出：关键行存在，且计数器被压成一行。
func TestWriteStatusText(t *testing.T) {
	srv := httptest.NewServer(fakeStatusHandler(t))
	defer srv.Close()
	rep := runStatus(statusOptions{BaseURL: srv.URL, DBPath: newStatusTestDB(t), Timeout: 2 * time.Second})

	var buf bytes.Buffer
	writeStatusText(&buf, rep)
	out := buf.String()
	for _, want := range []string{"task-arbiter", "服务：", "健康：", "数据库：", "单写者锁：", "计数器：", "tasks=3", "通知(sent=5"} {
		if !strings.Contains(out, want) {
			t.Fatalf("人类可读输出缺 %q：\n%s", want, out)
		}
	}
}

// -addr 归一化：裸 host:port 补 http://，带 scheme 原样（去尾斜杠）。
func TestNormalizeBaseURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8790":       "http://127.0.0.1:8790",
		"http://127.0.0.1:87":  "http://127.0.0.1:87",
		"http://host:1/":       "http://host:1",
		"https://host/path/":   "https://host/path",
		"  localhost:8787  ":   "http://localhost:8787",
		"":                     "",
		"HTTP://LOCALHOST:88/": "HTTP://LOCALHOST:88",
	}
	for in, want := range cases {
		if got := normalizeBaseURL(in); got != want {
			t.Fatalf("normalizeBaseURL(%q)=%q，期望 %q", in, got, want)
		}
	}
}
