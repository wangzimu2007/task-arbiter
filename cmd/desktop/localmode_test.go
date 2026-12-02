//go:build windows

package main

// T75-B 桌面壳本地库回退的测试：
//   - decideLocalDBMode / parseAllowLocalWrite：纯决策（不需要文件系统）；
//   - openLocalStore：默认只读（能读、写被拒、不建锁/不建库）与显式可写（先持锁再开库）；
//   - newLocalApp：只读回退的 App 读可用、写返回明确的 read_only 错误；-allow-local-write
//     可写；锁被**另一个进程**持有（子进程持锁）时拒绝启动；
//   - readOnlyAPI：GET/读方法透传，写方法/写端点统一 403 read_only。
//
// 子进程模式：TestLocalWriteLockHelper 不是普通用例，是被父测试重新执行测试二进制时
// 跑的分身（与本包 TestMain 的 cap 隔离不冲突：子进程会再建自己的临时目录）。

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

const (
	// localWriteLockHelperEnv =1 表示「我是被父测试拉起的子进程」。
	localWriteLockHelperEnv = "ARBITER_T87_LOCK_HELPER"
	// localWriteLockHelperDBEnv 是子进程要抢锁的库路径。
	localWriteLockHelperDBEnv = "ARBITER_T87_LOCK_HELPER_DB"
)

// TestLocalWriteLockHelper 子进程分身：抢到库写锁后打印 HELPER-LOCKED 并阻塞，
// 等父进程关闭 stdin（或强杀）。正常 `go test` 下直接跳过。
func TestLocalWriteLockHelper(t *testing.T) {
	if os.Getenv(localWriteLockHelperEnv) != "1" {
		t.Skip("不是子进程模式（仅由父测试拉起）")
	}
	dbPath := os.Getenv(localWriteLockHelperDBEnv)
	lock, err := store.AcquireLock(dbPath)
	if err != nil {
		fmt.Printf("HELPER-ERR %v\n", err)
		os.Exit(3)
	}
	fmt.Printf("HELPER-LOCKED %d\n", os.Getpid())
	_, _ = io.Copy(io.Discard, os.Stdin) // 父进程关闭 stdin 前一直持锁
	_ = lock.Release()
	os.Exit(0)
}

// newFixtureDB 建一个真实库文件（写入最小状态）后关闭句柄，返回路径。
// 后续测试用它分别做只读/可写打开。
func newFixtureDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "arbiter.db")
	db, err := store.Open(p)
	if err != nil {
		t.Fatalf("建测试库失败：%v", err)
	}
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Resources: map[string]core.Resource{
			"gpu":        {Capacity: 1},
			"cpu":        {Capacity: 2},
			"foreground": {Capacity: 1},
		},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyBusy},
	}
	if err := db.Save(st); err != nil {
		_ = db.Close()
		t.Fatalf("初始化测试库失败：%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("关闭测试库失败：%v", err)
	}
	return p
}

// ---------- 纯函数 ----------

func TestParseAllowLocalWrite(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"无参数", []string{"arbiter.exe"}, false},
		{"-allow-local-write", []string{"arbiter.exe", "-allow-local-write"}, true},
		{"--allow-local-write", []string{"arbiter.exe", "--allow-local-write"}, true},
		{"=true", []string{"arbiter.exe", "-allow-local-write=true"}, true},
		{"=1", []string{"arbiter.exe", "--allow-local-write=1"}, true},
		{"=false 视为不开", []string{"arbiter.exe", "-allow-local-write=false"}, false},
		{"无关参数忽略", []string{"arbiter.exe", "-wails-test", "-allow-local-write"}, true},
		{"只匹配完整 token（前缀不行）", []string{"arbiter.exe", "-allow-local-writex"}, false},
	}
	for _, c := range cases {
		if got := parseAllowLocalWrite(c.args); got != c.want {
			t.Fatalf("%s：parseAllowLocalWrite(%v)=%v，期望 %v", c.name, c.args, got, c.want)
		}
	}
}

func TestDecideLocalDBMode(t *testing.T) {
	// 默认（不开可写）：只读；读者不需要写锁，所以 lockHeld 取什么值都不影响。
	for _, lockHeld := range []bool{false, true} {
		mode, err := decideLocalDBMode(false, lockHeld)
		if err != nil || mode != localDBReadOnly {
			t.Fatalf("allowWrite=false,lockHeld=%v：mode=%v err=%v，期望只读且无错误", lockHeld, mode, err)
		}
	}
	// 显式可写且锁空闲：可写。
	if mode, err := decideLocalDBMode(true, false); err != nil || mode != localDBWritable {
		t.Fatalf("allowWrite=true,lockHeld=false：mode=%v err=%v，期望可写", mode, err)
	}
	// 显式可写但锁被占：拒绝，错误可判定为 errLocalWriteLockHeld，且带可行动提示。
	mode, err := decideLocalDBMode(true, true)
	if err == nil {
		t.Fatal("allowWrite=true,lockHeld=true 应拒绝")
	}
	if !errors.Is(err, errLocalWriteLockHeld) {
		t.Fatalf("错误应包装 errLocalWriteLockHeld：%v", err)
	}
	if mode != localDBWritable {
		t.Fatalf("拒绝时应返回请求的可写模式（便于日志说明），实际 %v", mode)
	}
	for _, want := range []string{"服务正在使用该库", "-allow-local-write", "拒绝以可写方式启动"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误文本缺 %q：%v", want, err)
		}
	}
}

// ---------- openLocalStore ----------

func TestOpenLocalStoreReadOnly(t *testing.T) {
	dbFile := newFixtureDB(t)
	before, err := os.Stat(dbFile)
	if err != nil {
		t.Fatalf("stat 测试库失败：%v", err)
	}

	db, lock, mode, err := openLocalStore(dbFile, false)
	if err != nil {
		t.Fatalf("默认只读回退打开失败：%v", err)
	}
	defer db.Close()
	if mode != localDBReadOnly || lock != nil {
		t.Fatalf("默认回退应是只读且不拿锁：mode=%v lock=%v", mode, lock)
	}
	if dbFile != db.Path() {
		t.Fatalf("只读连接路径应为 %s，实际 %s", dbFile, db.Path())
	}
	// 能读。
	if _, err := db.Load(); err != nil {
		t.Fatalf("只读连接应能读库：%v", err)
	}
	// 写被拒（store 层自己也会拦，readOnlyAPI 是桌面层的更早拦截）。
	if err := db.Save(&core.State{}); err == nil || !strings.Contains(err.Error(), "只读连接不允许写库") {
		t.Fatalf("只读连接写库应被明确拒绝，实际 err=%v", err)
	}
	// 只读回退不建锁文件、不改库文件（WAL 下不产生 -shm/-wal 也由 OpenReadOnly 保证）。
	if _, err := os.Stat(store.LockPath(dbFile)); !os.IsNotExist(err) {
		t.Fatalf("只读回退不应创建库写锁文件：%v", err)
	}
	after, err := os.Stat(dbFile)
	if err != nil {
		t.Fatalf("stat 测试库失败（第二次）：%v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatalf("只读回退不应修改库文件：before=%v/%d after=%v/%d",
			before.ModTime(), before.Size(), after.ModTime(), after.Size())
	}
}

func TestOpenLocalStoreReadOnlyMissingDB(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "missing.db")
	db, lock, _, err := openLocalStore(dbFile, false)
	if db != nil || lock != nil {
		t.Fatal("缺失库时不应返回连接/锁")
	}
	if err == nil {
		t.Fatal("缺失库时默认只读回退应报错")
	}
	if !strings.Contains(err.Error(), "默认只读回退无法打开本地库") ||
		!strings.Contains(err.Error(), "-allow-local-write") {
		t.Fatalf("错误应说明只读不会建库并给出可行动建议：%v", err)
	}
	if _, statErr := os.Stat(dbFile); !os.IsNotExist(statErr) {
		t.Fatalf("只读回退绝不能新建库文件：%v", statErr)
	}
}

func TestOpenLocalStoreAllowWriteHoldsLock(t *testing.T) {
	dbFile := newFixtureDB(t)
	db, lock, mode, err := openLocalStore(dbFile, true)
	if err != nil {
		t.Fatalf("-allow-local-write 应能打开：%v", err)
	}
	defer func() {
		_ = db.Close()
		_ = lock.Release()
	}()
	if mode != localDBWritable || lock == nil {
		t.Fatalf("显式可写应拿到锁：mode=%v lock=%v", mode, lock)
	}
	if lock.Path() != store.LockPath(dbFile) {
		t.Fatalf("锁路径应由库路径推导：got=%s want=%s", lock.Path(), store.LockPath(dbFile))
	}
	if _, err := os.Stat(store.LockPath(dbFile)); err != nil {
		t.Fatalf("可写模式应留下锁文件：%v", err)
	}
	// 能写。
	if err := db.Save(&core.State{SchemaVersion: store.SchemaVersion}); err != nil {
		t.Fatalf("可写连接应能写库：%v", err)
	}
	// 同进程再开一次可写：锁被自己持有，也必须拒绝（不能出现第二个写者）。
	if _, _, _, err := openLocalStore(dbFile, true); err == nil || !errors.Is(err, errLocalWriteLockHeld) {
		t.Fatalf("锁已被持有时第二次可写打开应拒绝，实际 err=%v", err)
	}
}

// TestOpenLocalStoreReadOnlyWhileWritableOpen 读者不需要写锁：可写模式（持锁）同时，
// 只读回退仍应能读 —— 对应「服务在写、桌面只读看」的真实场景。
func TestOpenLocalStoreReadOnlyWhileWritableOpen(t *testing.T) {
	dbFile := newFixtureDB(t)
	wdb, lock, _, err := openLocalStore(dbFile, true)
	if err != nil {
		t.Fatalf("可写打开失败：%v", err)
	}
	defer func() {
		_ = wdb.Close()
		_ = lock.Release()
	}()
	ro, roLock, mode, err := openLocalStore(dbFile, false)
	if err != nil {
		t.Fatalf("写者持锁时只读打开应成功：%v", err)
	}
	defer ro.Close()
	if mode != localDBReadOnly || roLock != nil {
		t.Fatalf("只读打开不应拿锁：mode=%v lock=%v", mode, roLock)
	}
	if _, err := ro.Load(); err != nil {
		t.Fatalf("写者持锁时只读连接应能读：%v", err)
	}
}

// ---------- newLocalApp / readOnlyAPI ----------

func TestNewLocalAppReadOnlyFallback(t *testing.T) {
	dbFile := newFixtureDB(t)
	t.Setenv("ARBITER_DB", dbFile)

	rt, err := newLocalApp(false)
	if err != nil {
		t.Fatalf("默认本地回退应成功：%v", err)
	}
	t.Cleanup(func() {
		_ = rt.db.Close()
		if rt.lock != nil {
			_ = rt.lock.Release()
		}
	})
	if !rt.readOnly || rt.lock != nil {
		t.Fatalf("默认回退应只读且不持锁：readOnly=%v lock=%v", rt.readOnly, rt.lock)
	}
	if _, err := os.Stat(store.LockPath(dbFile)); !os.IsNotExist(err) {
		t.Fatalf("默认回退不应创建锁文件：%v", err)
	}

	// 读：GetState 与真实 api 同一份 JSON，能读。
	raw, err := rt.app.GetState()
	if err != nil {
		t.Fatalf("只读模式 GetState 应成功：%v", err)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(raw), &st); err != nil || st["mode"] == nil {
		t.Fatalf("只读模式 GetState 返回非法 JSON：%v（%s）", err, raw)
	}

	// 写：明确拒绝（403 + read_only + 可行动 detail），不是笼统 500，也不静默成功。
	res, err := rt.app.SaveCalendar(`{"title":"只读写不进去","days":[2],"start":"11:00","end":"12:00"}`)
	if err != nil {
		t.Fatalf("只读模式的写拒绝应以 JSON 返回（不应是 5xx 的「服务端错误」）：%v", err)
	}
	var w map[string]any
	if jerr := json.Unmarshal([]byte(res), &w); jerr != nil {
		t.Fatalf("写拒绝响应不是合法 JSON：%v（%s）", jerr, res)
	}
	if w["error"] != "read_only" {
		t.Fatalf("写拒绝应返回 error=read_only：%s", res)
	}
	if detail, _ := w["detail"].(string); !strings.Contains(detail, "本地只读模式") ||
		!strings.Contains(detail, "-allow-local-write") {
		t.Fatalf("写拒绝 detail 应说明本地只读与开启可写的方法：%s", res)
	}
	for _, bind := range []struct {
		name string
		call func() (string, error)
	}{
		{"ApproveTask", func() (string, error) { return rt.app.ApproveTask("task-x") }},
		{"DeleteTask", func() (string, error) { return rt.app.DeleteTask("task-x") }},
		{"ReleaseTask", func() (string, error) { return rt.app.ReleaseTask("task-x") }},
		{"ApplySecurityPreset", func() (string, error) {
			return rt.app.ApplySecurityPreset(`{"name":"local-readonly","confirm":false}`)
		}},
	} {
		out, berr := bind.call()
		if berr != nil {
			t.Fatalf("%s 只读拒绝不应返回 Go error：%v", bind.name, berr)
		}
		var body map[string]any
		if jerr := json.Unmarshal([]byte(out), &body); jerr != nil || body["error"] != "read_only" {
			t.Fatalf("%s 应返回 read_only：%s（err=%v）", bind.name, out, jerr)
		}
	}

	// 运行信息：readOnly=true（前端横幅的数据源）。
	infoRaw, err := rt.app.GetRuntimeInfo()
	if err != nil {
		t.Fatalf("GetRuntimeInfo 失败：%v", err)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(infoRaw), &info); err != nil {
		t.Fatalf("运行信息不是合法 JSON：%v", err)
	}
	if info["readOnly"] != true || info["dataSource"] != "local" || info["pureLocal"] != true {
		t.Fatalf("只读回退的运行信息不对：%s", infoRaw)
	}

	// 只读模式下写没发生：库文件仍只有初始化状态（0 个课表块）。
	if _, err := os.Stat(store.LockPath(dbFile)); !os.IsNotExist(err) {
		t.Fatalf("写操作之后也不应产生锁文件：%v", err)
	}
}

func TestNewLocalAppAllowLocalWrite(t *testing.T) {
	dbFile := newFixtureDB(t)
	t.Setenv("ARBITER_DB", dbFile)

	rt, err := newLocalApp(true)
	if err != nil {
		t.Fatalf("-allow-local-write 打开失败：%v", err)
	}
	t.Cleanup(func() {
		_ = rt.db.Close()
		if rt.lock != nil {
			_ = rt.lock.Release()
		}
	})
	if rt.readOnly || rt.lock == nil {
		t.Fatalf("显式可写应可写且持锁：readOnly=%v lock=%v", rt.readOnly, rt.lock)
	}

	// 能写：课表保存成功并落库。
	res, err := rt.app.SaveCalendar(`{"title":"可写模式的课","days":[2],"start":"11:00","end":"12:00"}`)
	if err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("可写模式 SaveCalendar 应成功：err=%v res=%s", err, res)
	}
	raw, err := rt.app.GetState()
	if err != nil {
		t.Fatalf("可写模式 GetState 失败：%v", err)
	}
	if !strings.Contains(raw, "可写模式的课") {
		t.Fatalf("可写模式的写入应出现在 state 里：%s", raw)
	}

	// 运行信息：readOnly=false。
	infoRaw, _ := rt.app.GetRuntimeInfo()
	var info map[string]any
	_ = json.Unmarshal([]byte(infoRaw), &info)
	if info["readOnly"] != false {
		t.Fatalf("可写模式 readOnly 应为 false：%s", infoRaw)
	}
}

// TestLocalWriteRefusedWhenChildHoldsLock 真·跨进程：子进程持有库写锁时，
// 桌面壳 -allow-local-write 必须拒绝启动（不降级成无锁可写）。
func TestLocalWriteRefusedWhenChildHoldsLock(t *testing.T) {
	dbFile := newFixtureDB(t)

	cmd := exec.Command(os.Args[0], "-test.run=^TestLocalWriteLockHelper$")
	cmd.Env = append(os.Environ(),
		localWriteLockHelperEnv+"=1",
		localWriteLockHelperDBEnv+"="+dbFile,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("建子进程 stdin 失败：%v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("建子进程 stdout 失败：%v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动持锁子进程失败：%v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	lines := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	select {
	case line := <-lines:
		if !strings.Contains(line, "HELPER-LOCKED") {
			t.Fatalf("持锁子进程启动失败：%s", line)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("等待持锁子进程输出超时")
	}

	t.Setenv("ARBITER_DB", dbFile)
	rt, err := newLocalApp(true)
	if rt != nil {
		_ = rt.db.Close()
		if rt.lock != nil {
			_ = rt.lock.Release()
		}
	}
	if err == nil {
		t.Fatal("库写锁被另一个进程持有时，-allow-local-write 必须拒绝启动")
	}
	if !errors.Is(err, errLocalWriteLockHeld) {
		t.Fatalf("错误应可判定为 errLocalWriteLockHeld：%v", err)
	}
	if !strings.Contains(err.Error(), "服务正在使用该库") ||
		!strings.Contains(err.Error(), "-allow-local-write") {
		t.Fatalf("拒绝启动的错误应带「服务正在使用该库」与可行动建议：%v", err)
	}
	// 拒绝发生在打开库之前：库文件仍是可读的完整库（没有被半打开/写坏）。
	if _, statErr := os.Stat(dbFile); statErr != nil {
		t.Fatalf("拒绝启动后库文件应仍在：%v", statErr)
	}
}

// TestReadOnlyAPI 拦截所有写入口，读透传。
func TestReadOnlyAPI(t *testing.T) {
	f := &fakeAPI{state: map[string]any{"mode": "available"}}
	ro := readOnlyAPI{arbiterAPI: f}

	if _, code := ro.HandleJSON("GET", "/api/state", nil); code != 200 {
		t.Fatalf("GET 应透传，实际 %d", code)
	}
	if _, code := ro.HandleJSON("POST", "/api/settings", []byte(`{}`)); code != 403 {
		t.Fatalf("POST 应 403，实际 %d", code)
	}
	body, code := ro.HandleJSON("POST", "/api/export", nil)
	if code != 403 || body["error"] != "read_only" {
		t.Fatalf("POST 应返回 read_only：code=%d body=%v", code, body)
	}
	for name, call := range map[string]func() (map[string]any, int){
		"ApproveTask": func() (map[string]any, int) { return ro.ApproveTask("t1") },
		"DeleteTask":  func() (map[string]any, int) { return ro.DeleteTask("t1") },
		"ReleaseTask": func() (map[string]any, int) { return ro.ReleaseTask("t1") },
	} {
		b, c := call()
		if c != 403 || b["error"] != "read_only" {
			t.Fatalf("%s 应 403 read_only：code=%d body=%v", name, c, b)
		}
	}
	// 写方法透传（并真的到达底层实现）。
	if _, err := ro.StateSnapshot(); err != nil {
		t.Fatalf("StateSnapshot 应透传：%v", err)
	}
	if _, code := ro.TimetableTemplate("csv"); code != 200 {
		t.Fatalf("TimetableTemplate 是读方法，应透传，实际 %d", code)
	}
	// 写请求不应到达底层实现：calls 里只能有读调用，不能出现写绑定 / POST。
	allowed := map[string]bool{
		"GET /api/state":        true,
		"StateSnapshot":         true,
		"TimetableTemplate:csv": true,
	}
	if len(f.calls) != len(allowed) {
		t.Fatalf("只读包装不应把写请求传给底层 api：calls=%v", f.calls)
	}
	for _, c := range f.calls {
		if !allowed[c] {
			t.Fatalf("只读包装传了非读调用 %q：calls=%v", c, f.calls)
		}
	}
}
