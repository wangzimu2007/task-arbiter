package store

// T75-A 库写锁的回归测试（复审 REJECT 后按「内核排他」重写的版本）。
//
// 核心要防的回归：**任何时刻、任何起跑顺序，同一把库锁只能有一个持有者**。
//   - 32 个 goroutine × 200 轮：每轮恰好 1 个成功，其余拿到 *LockHeldError；
//   - 8 个**真实进程** × 200 轮：每轮恰好 1 个成功（子进程持锁到所有兄弟都尝试完
//     才释放，确保尝试是重叠的）；
//   - 真子进程持锁 → TerminateProcess 强杀 → 下一进程**立即**成功（OS 自动释放，
//     不需要判死、宽限或人工删锁）；
//   - 崩溃留下的锁文件（旧元数据/损坏/空）没有锁效应，下一次启动立即成功。
//
// 所有测试都在 t.TempDir() 里跑，不碰生产库。

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// 子进程测试模式的环境变量（见 TestLockHelperProcess）。
const (
	lockHelperEnv   = "ARBITER_LOCK_HELPER"      // =1 表示「我是被父测试拉起的子进程」
	lockHelperDBEnv = "ARBITER_LOCK_HELPER_DB"   // 要抢的库路径
	lockHelperMode  = "ARBITER_LOCK_HELPER_MODE" // hold=持锁等强杀；worker=持久化竞态工人
)

// TestLockHelperProcess 不是普通用例：它是父测试重新执行本测试二进制时跑的分身。
//
//	hold  模式：抢到锁后打印 HELPER-LOCKED 并阻塞，等父测试强杀它（验证「OS 自动
//	          释放」）；
//	worker 模式：持久化工人，按父测试的 TRY/UNLOCK/QUIT 协议参与多进程并发抢锁。
func TestLockHelperProcess(t *testing.T) {
	if os.Getenv(lockHelperEnv) != "1" {
		return // 正常 go test 下什么都不做
	}
	dbPath := os.Getenv(lockHelperDBEnv)
	switch os.Getenv(lockHelperMode) {
	case "hold":
		lk, err := AcquireLock(dbPath)
		if err != nil {
			fmt.Printf("HELPER-ERR %v\n", err)
			os.Exit(3)
		}
		fmt.Printf("HELPER-LOCKED %d %s\n", os.Getpid(), lk.Path())
		_, _ = io.Copy(io.Discard, os.Stdin) // 父进程强杀前一直持锁
		_ = lk.Release()
		os.Exit(0)
	case "worker":
		lockHelperWorker(dbPath)
	default:
		fmt.Printf("HELPER-ERR 未知模式 %q\n", os.Getenv(lockHelperMode))
		os.Exit(3)
	}
}

// lockHelperWorker 是持久化子进程：每轮等父进程发 "TRY <round>" 抢一次锁；
// 抢到就打印 OK 并**持锁等 UNLOCK**（保证同轮其它工人只能失败），释放后打印
// RELEASED；收到 QUIT 退出。
func lockHelperWorker(dbPath string) {
	in := bufio.NewScanner(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	flush := func(format string, args ...any) {
		_, _ = fmt.Fprintf(out, format, args...)
		_ = out.Flush()
	}
	for in.Scan() {
		cmd := strings.TrimSpace(in.Text())
		switch {
		case cmd == "QUIT":
			os.Exit(0)
		case strings.HasPrefix(cmd, "TRY "):
			round := strings.TrimSpace(strings.TrimPrefix(cmd, "TRY "))
			lk, err := AcquireLock(dbPath)
			if err != nil {
				var held *LockHeldError
				if errors.As(err, &held) {
					flush("HELD %s %d\n", round, os.Getpid())
					continue
				}
				flush("ERR %s %v\n", round, err)
				continue
			}
			flush("OK %s %d\n", round, os.Getpid())
			for in.Scan() {
				next := strings.TrimSpace(in.Text())
				if next == "UNLOCK" {
					break
				}
				if next == "QUIT" {
					_ = lk.Release()
					os.Exit(0)
				}
			}
			_ = lk.Release()
			flush("RELEASED %s\n", round)
		}
	}
	os.Exit(0)
}

// TestLockPathDerivesFromDBPath：锁路径必须由库路径推导，紧跟库文件（不写死目录）。
func TestLockPathDerivesFromDBPath(t *testing.T) {
	cases := map[string]string{
		filepath.Join("data", "arbiter.db"):     filepath.Join("data", "arbiter.db") + ".lock",
		filepath.Join("/tmp", "x", "shadow.db"): filepath.Join("/tmp", "x", "shadow.db") + ".lock",
		filepath.Join("E:", "arbiter", "t.db"):  filepath.Join("E:", "arbiter", "t.db") + ".lock",
	}
	for db, want := range cases {
		if got := LockPath(db); got != want {
			t.Errorf("LockPath(%q) = %q，期望 %q", db, got, want)
		}
	}
}

// TestAcquireAndRelease：正常获取 → 元数据是当前进程 → 同进程第二次获取被拒 →
// 释放幂等 → 锁文件保留（文件保留策略）→ 可以再次获取。
func TestAcquireAndRelease(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data", "arbiter.db")

	lk, err := AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("获取库锁失败：%v", err)
	}
	if lk.Path() != LockPath(dbPath) {
		t.Fatalf("Lock.Path()=%q，期望 %q", lk.Path(), LockPath(dbPath))
	}
	info := readLockFile(t, lk.Path())
	if info.PID != os.Getpid() {
		t.Errorf("锁文件 pid=%d，期望本进程 %d", info.PID, os.Getpid())
	}
	if info.Version == "" {
		t.Error("锁文件没记录 version（排障用）")
	}
	if runtime.GOOS == "windows" {
		if _, err := time.Parse(time.RFC3339Nano, info.StartedAt); err != nil {
			t.Errorf("Windows 上元数据应带可解析的启动时间，实际 %q（%v）", info.StartedAt, err)
		}
	}

	// 同一个进程再次获取也必须失败（句柄独占是内核语义，不区分进程/goroutine）。
	if _, err := AcquireLock(dbPath); err == nil {
		t.Fatal("锁已被本进程持有时第二次获取却成功了")
	} else {
		var held *LockHeldError
		if !errors.As(err, &held) {
			t.Fatalf("期望 *LockHeldError，实际：%T %v", err, err)
		}
		if held.Holder.PID != os.Getpid() {
			t.Errorf("报错里的持有者 pid=%d，期望本进程 %d", held.Holder.PID, os.Getpid())
		}
	}

	if err := lk.Release(); err != nil {
		t.Fatalf("释放库锁失败：%v", err)
	}
	if err := lk.Release(); err != nil {
		t.Fatalf("重复释放应幂等，实际报错：%v", err)
	}
	// 文件保留策略：Release 只关闭句柄、不删文件；残留内容只是上次的诊断元数据。
	if _, err := os.Stat(lk.Path()); err != nil {
		t.Fatalf("Release 后锁文件应保留（不删除，避免删锁竞态）：%v", err)
	}

	// 释放后同一个库可以再次获取。
	lk2, err := AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("释放后再次获取失败：%v", err)
	}
	defer lk2.Release()
	if info := readLockFile(t, lk2.Path()); info.PID != os.Getpid() {
		t.Errorf("二次获取后元数据 pid=%d，期望本进程 %d", info.PID, os.Getpid())
	}
}

// TestCrashResidueFileDoesNotBlock：崩溃/断电留下的锁文件（旧元数据、损坏、空）
// 没有锁效应——下一次启动必须立即成功（OS 在进程退出时已释放句柄），
// 并覆盖其中的诊断元数据。
func TestCrashResidueFileDoesNotBlock(t *testing.T) {
	cases := map[string]string{
		"残留旧元数据": `{"pid":999999,"startedAt":"2020-01-01T00:00:00Z","version":"old"}`,
		"损坏内容":   "not-json",
		"空文件":    "",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "arbiter.db")
			lockPath := LockPath(dbPath)
			if err := os.WriteFile(lockPath, []byte(content), 0o644); err != nil {
				t.Fatalf("写残留锁文件失败：%v", err)
			}
			start := time.Now()
			lk, err := AcquireLock(dbPath)
			if err != nil {
				t.Fatalf("崩溃残留文件不应阻塞获取：%v", err)
			}
			defer lk.Release()
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("获取耗时 %s：不应该需要等待宽限期/重试", elapsed)
			}
			if info := readLockFile(t, lockPath); info.PID != os.Getpid() {
				t.Fatalf("获取后应覆盖元数据，实际 pid=%d", info.PID)
			}
		})
	}
}

// TestLockFileCannotBeDeletedWhileHeld：Windows 的独占句柄（共享模式不含
// FILE_SHARE_DELETE）使「持锁期间删锁文件」直接失败——排障时不会出现
// 「删了别人的活锁 → 两个写者」这种操作。Unix 的 flock 是协作锁，跳过。
func TestLockFileCannotBeDeletedWhileHeld(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows 共享模式才阻止删除；Unix flock 是协作锁")
	}
	dbPath := filepath.Join(t.TempDir(), "arbiter.db")
	lk, err := AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("获取库锁失败：%v", err)
	}
	defer lk.Release()
	if err := os.Remove(lk.Path()); err == nil {
		t.Fatal("锁被持有时删除锁文件竟然成功了（共享模式应含 FILE_SHARE_READ、不含 DELETE）")
	}
}

// TestConcurrentGoroutinesExactlyOneWinner：32 个 goroutine 同时抢同一把锁，
// 200 轮，每轮必须**恰好 1 个**成功，其余全部是 *LockHeldError。
//
// 这是复审 P0 的防复发核心：旧实现「判死→删锁→重建」在这类并发下出现过
// 「两个都拿到」；新实现由一次内核打开保证原子性。
func TestConcurrentGoroutinesExactlyOneWinner(t *testing.T) {
	runGoroutineRace(t, filepath.Join(t.TempDir(), "arbiter.db"), 32, 200, nil)
}

// TestStaleResidueConcurrentTakeover：复审 P0 的**原始起点**——已有残留锁文件
// 时并发启动。旧实现走「读旧锁 → 判持有者已死 → 删锁 → 重建」，两个并发进程能
// 在删/建之间互相踩，出现「两个都拿到」；新实现只做一次内核打开，残留文件没有
// 锁效应，200 轮 × 32 并发必须每轮恰好 1 个成功。
func TestStaleResidueConcurrentTakeover(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "arbiter.db")
	runGoroutineRace(t, dbPath, 32, 200, func(round int) {
		// 每轮都伪造「上次崩溃留下的旧锁文件」，复现复审的起点。
		if err := os.WriteFile(LockPath(dbPath),
			[]byte(`{"pid":999999,"startedAt":"2020-01-01T00:00:00Z","version":"stale"}`), 0o644); err != nil {
			t.Fatalf("第 %d 轮写残留锁文件失败：%v", round, err)
		}
	})
}

// runGoroutineRace 跑 rounds 轮并发抢锁：每轮 concurrency 个 goroutine 同时起跑，
// 赢家持有锁不释放（保证其它人都在它持锁期间尝试），断言每轮恰好 1 个成功。
func runGoroutineRace(t *testing.T, dbPath string, concurrency, rounds int, beforeRound func(round int)) {
	t.Helper()
	for round := 0; round < rounds; round++ {
		if beforeRound != nil {
			beforeRound(round)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		wins := make(chan *Lock, concurrency)
		errs := make(chan error, concurrency)
		for i := 0; i < concurrency; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				lk, err := AcquireLock(dbPath)
				if err != nil {
					errs <- err
					return
				}
				wins <- lk // 拿到锁的 goroutine 不释放，保证其它 goroutine 都在它持锁期间尝试
			}()
		}
		close(start)
		wg.Wait()
		close(wins)
		close(errs)

		var got []*Lock
		for lk := range wins {
			got = append(got, lk)
		}
		var failures int
		for err := range errs {
			var held *LockHeldError
			if !errors.As(err, &held) {
				t.Fatalf("第 %d 轮出现非 *LockHeldError 的失败：%v", round, err)
			}
			failures++
		}
		if len(got) != 1 {
			for _, lk := range got {
				_ = lk.Release()
			}
			t.Fatalf("第 %d 轮：%d 个 goroutine 同时拿到锁（必须恰好 1 个）", round, len(got))
		}
		if failures != concurrency-1 {
			t.Fatalf("第 %d 轮：失败数 %d，期望 %d", round, failures, concurrency-1)
		}
		if err := got[0].Release(); err != nil {
			t.Fatalf("第 %d 轮释放失败：%v", round, err)
		}
	}
}

// TestConcurrentProcessesExactlyOneWinner：8 个**真实进程** × 200 轮同时抢同一把锁。
//
// 每个子进程是持久化工人（只启动一次，靠 stdin 命令跨轮复用）：父进程给 8 个工人
// 同时发 TRY，赢家持锁直到父进程确认 8 个工人都已尝试（都回报 OK/HELD）后才 UNLOCK。
// 这样每轮的尝试一定是重叠的，出现两个 OK 就是排他失效——200 轮必须 0 次。
func TestConcurrentProcessesExactlyOneWinner(t *testing.T) {
	if testing.Short() {
		t.Skip("短模式跳过真实多进程用例")
	}
	const (
		workers = 8
		rounds  = 200
	)
	dbPath := filepath.Join(t.TempDir(), "arbiter.db")

	type worker struct {
		cmd *exec.Cmd
		in  io.WriteCloser
	}
	type wline struct {
		idx  int
		text string
	}
	lines := make(chan wline, workers*4)
	ws := make([]*worker, 0, workers)

	startWorkers := func() {
		for i := 0; i < workers; i++ {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
			cmd.Env = append(os.Environ(),
				lockHelperEnv+"=1",
				lockHelperDBEnv+"="+dbPath,
				lockHelperMode+"=worker",
			)
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatalf("建子进程 stdin 失败：%v", err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatalf("建子进程 stdout 失败：%v", err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatalf("启动竞态子进程失败：%v", err)
			}
			idx := i
			go func() {
				sc := bufio.NewScanner(out)
				for sc.Scan() {
					lines <- wline{idx: idx, text: sc.Text()}
				}
			}()
			ws = append(ws, &worker{cmd: cmd, in: in})
		}
	}
	startWorkers()
	t.Cleanup(func() {
		for _, w := range ws {
			_ = w.in.Close()
			_ = w.cmd.Process.Kill()
		}
	})

	readLine := func() wline {
		select {
		case l := <-lines:
			return l
		case <-time.After(60 * time.Second):
			t.Fatal("等待竞态子进程输出超时（可能卡死）")
			return wline{}
		}
	}

	for round := 0; round < rounds; round++ {
		for _, w := range ws {
			if _, err := fmt.Fprintf(w.in, "TRY %d\n", round); err != nil {
				t.Fatalf("第 %d 轮给子进程发 TRY 失败：%v", round, err)
			}
		}
		winner := -1
		okCount, heldCount := 0, 0
		for i := 0; i < workers; i++ {
			l := readLine()
			switch {
			case strings.HasPrefix(l.text, "OK "):
				okCount++
				winner = l.idx
			case strings.HasPrefix(l.text, "HELD "):
				heldCount++
			default:
				t.Fatalf("第 %d 轮子进程返回异常：%q（worker %d）", round, l.text, l.idx)
			}
		}
		if okCount != 1 || heldCount != workers-1 {
			t.Fatalf("第 %d 轮：OK=%d HELD=%d（必须恰好 1 个成功、%d 个失败）", round, okCount, heldCount, workers-1)
		}
		// 赢家此时仍持锁；确认全部尝试已完成后才让它释放。
		if _, err := fmt.Fprintf(ws[winner].in, "UNLOCK\n"); err != nil {
			t.Fatalf("第 %d 轮给赢家发 UNLOCK 失败：%v", round, err)
		}
		l := readLine()
		if l.idx != winner || !strings.HasPrefix(l.text, "RELEASED ") {
			t.Fatalf("第 %d 轮等待赢家释放时收到异常：%q（worker %d）", round, l.text, l.idx)
		}
	}

	// 正常收尾：让所有工人退出并回收。
	for _, w := range ws {
		_, _ = fmt.Fprintln(w.in, "QUIT")
		_ = w.in.Close()
	}
	for _, w := range ws {
		_ = w.cmd.Wait()
	}
	ws = nil // 已回收，cleanup 不再处理
}

// TestKillHolderImmediateTakeover：真子进程持锁 → 活着时拒绝并报出持有者 →
// TerminateProcess 强杀 → 下一进程**立即**成功（OS 自动释放句柄，不需要判死/
// 宽限期/删除锁文件），且元数据被新持有者覆盖。
func TestKillHolderImmediateTakeover(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "arbiter.db")

	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(),
		lockHelperEnv+"=1",
		lockHelperDBEnv+"="+dbPath,
		lockHelperMode+"=hold",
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
	childAlive := true
	t.Cleanup(func() {
		if childAlive {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		_ = stdin.Close()
	})

	lineCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			lineCh <- sc.Text()
			return
		}
		lineCh <- "EOF"
	}()
	var line string
	select {
	case line = <-lineCh:
	case <-time.After(60 * time.Second):
		t.Fatal("子进程 60s 内没有输出持锁结果")
	}
	if !strings.HasPrefix(line, "HELPER-LOCKED ") {
		t.Fatalf("持锁子进程异常：%q", line)
	}
	childPID := cmd.Process.Pid

	// 1) 持有者活着 → 拒绝，并且元数据能在「对方独占写句柄」期间被只读读出。
	_, err = AcquireLock(dbPath)
	var held *LockHeldError
	if !errors.As(err, &held) {
		t.Fatalf("持有者活着时应返回 *LockHeldError，实际：%T %v", err, err)
	}
	if held.Holder.PID != childPID {
		t.Fatalf("元数据 pid=%d，子进程 pid=%d（元数据应能在持锁期间只读读出）", held.Holder.PID, childPID)
	}
	if !strings.Contains(held.Error(), "另一个进程持有") {
		t.Errorf("报错文案应说明锁被持有，实际：%v", held.Error())
	}

	// 2) 强杀持有者（模拟崩溃/任务管理器结束）→ OS 立即释放句柄 → 下一次获取
	//    必须立刻成功，不允许有「等 2 秒宽限期再判死」这类等待。
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill 持锁子进程失败：%v", err)
	}
	_ = cmd.Wait()
	childAlive = false

	begin := time.Now()
	lk, err := AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("持有者被强杀后应立即能拿到锁（OS 自动释放），实际：%v", err)
	}
	defer lk.Release()
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("获取耗时 %s：OS 释放句柄后不应该需要任何判死/重试", elapsed)
	}
	if info := readLockFile(t, lk.Path()); info.PID != os.Getpid() {
		t.Errorf("接管后元数据 pid=%d，期望本进程 %d", info.PID, os.Getpid())
	}
}

// ---------- 测试小工具 ----------

func readLockFile(t *testing.T, path string) LockInfo {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读锁文件失败：%v", err)
	}
	var info LockInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("解析锁文件失败：%v（内容 %q）", err, raw)
	}
	return info
}
