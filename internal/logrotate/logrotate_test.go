package logrotate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// readAllSegments 读出主文件与 .1..maxFiles 的全部内容（缺失的份数跳过），
// 返回按「最新 → 最旧」顺序的文本片段。
func readAllSegments(t *testing.T, path string, maxFiles int) []string {
	t.Helper()
	segs := make([]string, 0, maxFiles+1)
	read := func(p string) string {
		t.Helper()
		raw, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				return ""
			}
			t.Fatalf("读日志文件失败 %s：%v", p, err)
		}
		return string(raw)
	}
	segs = append(segs, read(path))
	for i := 1; i <= maxFiles; i++ {
		segs = append(segs, read(path+"."+itoa(i)))
	}
	return segs
}

// countLines 统计非空行数。
func countLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func itoa(i int) string { return fmt.Sprintf("%d", i) }

// TestWriteRotatesAtThreshold：写满阈值后主文件变成 .1，新主文件继续写。
func TestWriteRotatesAtThreshold(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	// 每行 15 字节：写第 3 行时 30+15 > 32，触发第一次轮转。
	w, err := New(path, Config{MaxSize: 32, MaxFiles: 3})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()

	lines := []string{"第一行-aaaa\n", "第二行-bbbb\n", "第三行-cccc\n", "第四行-dddd\n"}
	for _, line := range lines {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatalf("Write：%v", err)
		}
	}

	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("应生成 %s.1：%v", path, err)
	}
	all := strings.Join(readAllSegments(t, path, 3), "")
	for _, line := range lines {
		if !strings.Contains(all, line) {
			t.Fatalf("轮转后不应丢日志，缺少 %q（实际 %q）", line, all)
		}
	}
	if got := w.Size(); got > 32 {
		t.Fatalf("轮转后主文件大小应 ≤ 阈值 32，实际 %d", got)
	}
}

// TestMaxFilesPruned：最多保留 MaxFiles 份旧文件，更旧的被删除。
func TestMaxFilesPruned(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "desktop.log")
	w, err := New(path, Config{MaxSize: 40, MaxFiles: 2})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()

	for i := 0; i < 40; i++ {
		if _, err := w.Write([]byte(fmt.Sprintf("line-%03d-xxxxxxxx\n", i))); err != nil {
			t.Fatalf("Write：%v", err)
		}
	}
	for _, suffix := range []string{".1", ".2"} {
		if _, err := os.Stat(path + suffix); err != nil {
			t.Fatalf("应保留 %s%s：%v", path, suffix, err)
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatalf("超过 MaxFiles 的 .3 应被删除，实际 err=%v", err)
	}
	// 当前文件 + 两份旧文件都只能有完整行（不允许出现半行）。
	for i, seg := range readAllSegments(t, path, 2) {
		if seg != "" && !strings.HasSuffix(seg, "\n") {
			t.Fatalf("第 %d 个日志片段不以换行结尾（出现半行）：%q", i, seg)
		}
	}
}

// TestConcurrentWritesNoLostLines：多 goroutine 并发写，不丢行、不出现交错半行。
func TestConcurrentWritesNoLostLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	// 每行约 20 字节，8×100 行 ≈ 16 KiB；容量 = 4 KiB × (1+20) 份 = 84 KiB，足够全保留。
	w, err := New(path, Config{MaxSize: 4096, MaxFiles: 20})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()

	const writers, perWriter = 8, 100
	var wg sync.WaitGroup
	for g := 0; g < writers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				line := fmt.Sprintf("g%02d-行%03d-abcdefgh\n", g, i)
				if _, err := w.Write([]byte(line)); err != nil {
					t.Errorf("Write：%v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	segs := readAllSegments(t, path, 20)
	total := 0
	for _, seg := range segs {
		total += countLines(seg)
	}
	if want := writers * perWriter; total != want {
		t.Fatalf("并发轮转丢行：期望 %d 行，实际 %d 行", want, total)
	}
	// 每一行都必须完整（并发写被写坏的典型表现是行被截断/交错）。
	for _, seg := range segs {
		for _, line := range strings.Split(seg, "\n") {
			if line == "" {
				continue
			}
			if !strings.HasPrefix(line, "g") || !strings.HasSuffix(line, "abcdefgh") {
				t.Fatalf("出现不完整/交错的行：%q", line)
			}
		}
	}
}

// TestDisableRotation：MaxSize/MaxFiles 为 0 时不轮转，全部追加到主文件。
func TestDisableRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	w, err := New(path, Config{MaxSize: 0, MaxFiles: 0})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()
	for i := 0; i < 100; i++ {
		if _, err := w.Write([]byte("0123456789\n")); err != nil {
			t.Fatalf("Write：%v", err)
		}
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatalf("关闭轮转时不应生成 .1，实际 err=%v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读主文件：%v", err)
	}
	if got := countLines(string(raw)); got != 100 {
		t.Fatalf("应保留 100 行，实际 %d", got)
	}
}

// TestLargeSingleLineOnEmptyFileDoesNotRotate：主文件为空时，单条超大日志也不轮转。
func TestLargeSingleLineOnEmptyFileDoesNotRotate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	w, err := New(path, Config{MaxSize: 10, MaxFiles: 2})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()
	if _, err := w.Write([]byte("这一行比上限长得多\n")); err != nil {
		t.Fatalf("Write：%v", err)
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatalf("空文件首写不应轮转，实际 err=%v", err)
	}
	if w.Size() == 0 {
		t.Fatal("首次写入后大小应 > 0")
	}
}

// TestNewCountsExistingSize：启动时已有大文件，第一次写入就轮转（旧内容进 .1）。
func TestNewCountsExistingSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	old := strings.Repeat("old-line-0123456789\n", 10)
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatalf("预置日志失败：%v", err)
	}
	w, err := New(path, Config{MaxSize: 64, MaxFiles: 2})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()
	if _, err := w.Write([]byte("new-line\n")); err != nil {
		t.Fatalf("Write：%v", err)
	}
	rotated, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("应生成 .1：%v", err)
	}
	if string(rotated) != old {
		t.Fatalf(".1 应保留轮转前的全部旧内容")
	}
	cur, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读主文件：%v", err)
	}
	if string(cur) != "new-line\n" {
		t.Fatalf("轮转后主文件应只含新日志，实际 %q", string(cur))
	}
}

// TestCloseIsIdempotentAndWriteAfterClose：Close 可重复调用，关闭后写入返回错误而不 panic。
func TestCloseIsIdempotentAndWriteAfterClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	w, err := New(path, DefaultConfig())
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("首次 Close：%v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("重复 Close 应无错误：%v", err)
	}
	if _, err := w.Write([]byte("x\n")); err == nil {
		t.Fatal("关闭后 Write 应返回错误")
	}
}

// TestFromEnv：环境变量解析与回落规则。
func TestFromEnv(t *testing.T) {
	t.Setenv(EnvMaxSizeMB, "")
	t.Setenv(EnvMaxFiles, "")
	if got := FromEnv(); got != DefaultConfig() {
		t.Fatalf("默认值不符：%+v", got)
	}

	t.Setenv(EnvMaxSizeMB, "1")
	t.Setenv(EnvMaxFiles, "2")
	if got := FromEnv(); got != (Config{MaxSize: 1 << 20, MaxFiles: 2}) {
		t.Fatalf("1MiB×2 解析不符：%+v", got)
	}

	t.Setenv(EnvMaxSizeMB, "0")
	t.Setenv(EnvMaxFiles, "0")
	if got := FromEnv(); got.MaxSize != 0 || got.MaxFiles != 0 {
		t.Fatalf("显式 0 应关闭轮转：%+v", got)
	}

	for _, bad := range []string{"abc", "-3", "1.5", " "} {
		t.Setenv(EnvMaxSizeMB, bad)
		t.Setenv(EnvMaxFiles, bad)
		if got := FromEnv(); got != DefaultConfig() {
			t.Fatalf("非法值 %q 应回落默认，实际 %+v", bad, got)
		}
	}
}

// TestConfigString：启动日志里的可读描述。
func TestConfigString(t *testing.T) {
	if got := DefaultConfig().String(); got != "10MiB×5份" {
		t.Fatalf("默认描述不符：%q", got)
	}
	if got := (Config{MaxSize: 2 << 20, MaxFiles: 3}).String(); got != "2MiB×3份" {
		t.Fatalf("自定义描述不符：%q", got)
	}
	if got := (Config{MaxSize: 0, MaxFiles: 5}).String(); got != "关闭" {
		t.Fatalf("关闭描述不符：%q", got)
	}
}

// TestNewCreatesMissingDir：日志目录不存在时自动创建（旧实现同样语义）。
func TestNewCreatesMissingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	path := filepath.Join(dir, "service.log")
	w, err := New(path, DefaultConfig())
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("日志目录应被创建：%v", err)
	}
}

// TestReopenFailureRecovers：轮转后重开失败不能让 Writer 永久失效。
//
// 场景（复审阻塞项）：旧内容已轮转到 .1，但新主文件打不开（权限瞬间变化/杀软占用）。
// 预期的「尽力不丢」语义：
//   - 本次及重开仍失败期间的 Write 返回错误（当前行丢了，但不静默）；
//   - 条件恢复后，下一次 Write 自动重开并正常落盘（无需重启进程/摘锁）。
func TestReopenFailureRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	w, err := New(path, Config{MaxSize: 20, MaxFiles: 2})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()

	// 首次写：size=0 不轮转；写完后 ≥ 阈值，下一次写会触发轮转。
	const first = "first-line-0123456789\n"
	if _, err := w.Write([]byte(first)); err != nil {
		t.Fatalf("预置写入失败：%v", err)
	}
	if w.Size() < 20 {
		t.Fatalf("预置内容应 ≥ 阈值，实际 %d", w.Size())
	}

	// 注入「重开必失败」：模拟轮转后新主文件打不开。
	realOpen := w.openFile
	w.openFile = func(string) (*os.File, error) {
		return nil, errors.New("simulated reopen deny")
	}
	if _, err := w.Write([]byte("lost-line\n")); err == nil {
		t.Fatal("重开失败时 Write 应返回错误（当前行写不进去）")
	}
	// 仍失败期间的第二次写必须继续报错（不能静默丢弃）。
	if _, err := w.Write([]byte("lost-line-2\n")); err == nil {
		t.Fatal("重开仍失败时 Write 应持续返回错误")
	}

	// 旧内容已轮转到 .1；主文件因重开失败不存在。
	rotated, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("第一次轮转应已把旧内容移到 .1：%v", err)
	}
	if string(rotated) != first {
		t.Fatalf(".1 内容不符：%q", string(rotated))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("重开失败期间主文件应不存在，实际 err=%v", err)
	}

	// 恢复条件：下一次 Write 必须自动重开并落盘。
	w.openFile = realOpen
	if _, err := w.Write([]byte("recovered-line\n")); err != nil {
		t.Fatalf("条件恢复后 Write 应成功（Writer 不能永久失效）：%v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("恢复后主文件应存在：%v", err)
	}
	if !strings.Contains(string(raw), "recovered-line") {
		t.Fatalf("恢复后的日志应写入主文件，实际 %q", string(raw))
	}
	if w.Size() == 0 {
		t.Fatal("重开后 Size 应同步为主文件大小")
	}
}

// TestCloseErrorDuringRotateRecovers：rename 成功但旧句柄关闭报错时，下一次写仍要能恢复。
//
// 注入的 close 会真的关闭句柄（避免泄漏影响 rename），只额外返回错误；状态机必须
// 照样把 w.f 置空、renamed 后重建主文件，并继续写当前行（不丢本条）。
func TestCloseErrorDuringRotateRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	w, err := New(path, Config{MaxSize: 20, MaxFiles: 2})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()

	const first = "first-line-0123456789\n"
	if _, err := w.Write([]byte(first)); err != nil {
		t.Fatalf("预置写入失败：%v", err)
	}

	realClose := w.closeFile
	w.closeFile = func(f *os.File) error {
		_ = realClose(f) // 真的关掉，避免句柄泄漏影响后续 rename/reopen
		return errors.New("simulated close failure")
	}
	n, err := w.Write([]byte("after-close-error\n"))
	// 设计：关闭报错但主文件已重建 → 本条写入成功（Write 返回写结果，不返回轮转错误）。
	if err != nil || n == 0 {
		t.Fatalf("关闭旧句柄报错不应让本次日志丢失：n=%d err=%v", n, err)
	}
	w.closeFile = realClose

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("重开后主文件应存在：%v", err)
	}
	if !strings.Contains(string(raw), "after-close-error") {
		t.Fatalf("本条日志应在主文件里，实际 %q", string(raw))
	}
	rotated, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("旧内容应轮转到 .1：%v", err)
	}
	if string(rotated) != first {
		t.Fatalf(".1 内容不符：%q", string(rotated))
	}
}

// TestExplicitCloseDoesNotReopen：显式 Close 之后 Write 不得自动重开（区别于轮转失败）。
func TestExplicitCloseDoesNotReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	w, err := New(path, DefaultConfig())
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	if _, err := w.Write([]byte("before-close\n")); err != nil {
		t.Fatalf("Write：%v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close：%v", err)
	}
	sizeBefore := w.Size()
	if _, err := w.Write([]byte("after-close\n")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close 后 Write 应返回 os.ErrClosed，实际 %v", err)
	}
	// 再写一次也不能重开。
	if _, err := w.Write([]byte("after-close-2\n")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close 后重复 Write 应保持 os.ErrClosed，实际 %v", err)
	}
	if w.Size() != sizeBefore {
		t.Fatalf("Close 后不应继续累加大小：%d -> %d", sizeBefore, w.Size())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Close 后主文件应仍在：%v", err)
	}
	if strings.Contains(string(raw), "after-close") {
		t.Fatalf("Close 后不应再写入任何内容：%q", string(raw))
	}
}

// TestSegmentsAreOrderedByNewest：确认 .1 是最新旧文件（内容时间序自新到旧）。
func TestSegmentsAreOrderedByNewest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	w, err := New(path, Config{MaxSize: 20, MaxFiles: 5})
	if err != nil {
		t.Fatalf("New：%v", err)
	}
	defer w.Close()
	// 每条 20 字节，写 6 条 → 至少 5 次轮转；最旧的内容会被保留在 .1..5（容量足够）。
	for i := 0; i < 6; i++ {
		if _, err := w.Write([]byte(fmt.Sprintf("seg-%d-abcdefghijkl\n", i))); err != nil {
			t.Fatalf("Write：%v", err)
		}
	}
	segs := readAllSegments(t, path, 5)
	seen := make(map[int]bool)
	for _, seg := range segs {
		for _, line := range strings.Split(seg, "\n") {
			if !strings.HasPrefix(line, "seg-") {
				continue
			}
			var idx int
			if _, err := fmt.Sscanf(line, "seg-%d-", &idx); err != nil {
				t.Fatalf("解析行号失败：%q", line)
			}
			if seen[idx] {
				t.Fatalf("同一行出现在多个片段：seg-%d", idx)
			}
			seen[idx] = true
		}
	}
	if len(seen) < 6 {
		idx := make([]int, 0, len(seen))
		for i := range seen {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		t.Fatalf("轮转后丢了行：见到 %v", idx)
	}
}
