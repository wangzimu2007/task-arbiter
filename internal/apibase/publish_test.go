package apibase

// 服务地址公布文件的测试：全部写临时目录里的 %PROGRAMDATA% / %LOCALAPPDATA%，
// 绝不碰这台机器上真实的 C:\ProgramData\arbiter 与用户目录。
//
// 覆盖点：
//   - 落点优先级：PROGRAMDATA 优先 → 写不进去退 LOCALAPPDATA → 再退数据目录；
//   - 写入 → 读取往返：base/addr/pid/version/startedAt 字段与格式；
//   - 原子性：写临时文件 + rename，目录里不留 .tmp 残渣、覆盖写不产生半截文件；
//   - 清理：只删自己 pid 写的那份（所有候选位置都查）、文件不存在不报错；
//   - LOCALAPPDATA/PROGRAMDATA 都缺失时退回 <数据目录>\service-addr.json。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// withIsolatedDataDirs 把 %PROGRAMDATA% / %LOCALAPPDATA% 都指到临时目录，返回两个根。
//
// 这是本文件所有用例的前置：默认落点是 ProgramData，指到临时目录才安全。
func withIsolatedDataDirs(t *testing.T) (programData, localAppData string) {
	t.Helper()
	programData, localAppData = t.TempDir(), t.TempDir()
	t.Setenv("PROGRAMDATA", programData)
	t.Setenv("LOCALAPPDATA", localAppData)
	// ProgramData 下的公布文件会被收紧 ACL（Users 只有 R/X），普通用户测试进程
	// 删不掉；注册清理钩子把测试目录权限放宽，否则 t.TempDir 回收会失败。
	t.Cleanup(func() { relaxTestDirACL(t, filepath.Join(programData, "arbiter")) })
	return programData, localAppData
}

// withAppDataOnly 只留 %LOCALAPPDATA%（清空 PROGRAMDATA）：用于"公布文件落
// LOCALAPPDATA"的用例 —— ProgramData 那一档会被收紧 ACL，普通用户测试进程后续覆盖/删除会失败。
func withAppDataOnly(t *testing.T) string {
	t.Helper()
	localAppData := t.TempDir()
	t.Setenv("PROGRAMDATA", "")
	t.Setenv("LOCALAPPDATA", localAppData)
	return localAppData
}

// TestServiceAddrPathsOrder 钉住候选顺序：ProgramData → LOCALAPPDATA → 数据目录。
func TestServiceAddrPathsOrder(t *testing.T) {
	programData, localAppData := withIsolatedDataDirs(t)
	dataDir := t.TempDir()
	t.Setenv("ARBITER_DATA_DIR", dataDir)

	paths := ServiceAddrPaths()
	switch {
	case len(paths) != 3:
		t.Fatalf("候选应有 3 档（ProgramData/LOCALAPPDATA/数据目录），实际 %v", paths)
	case paths[0] != filepath.Join(programData, "arbiter", ServiceAddrFileName):
		t.Fatalf("第一档应是 ProgramData：%q", paths[0])
	case paths[1] != filepath.Join(localAppData, "arbiter", ServiceAddrFileName):
		t.Fatalf("第二档应是 LOCALAPPDATA：%q", paths[1])
	case paths[2] != filepath.Join(dataDir, ServiceAddrFileName):
		t.Fatalf("第三档应是数据目录：%q", paths[2])
	}
	if got := ServiceAddrPath(); got != paths[0] {
		t.Fatalf("ServiceAddrPath 应返回首选（ProgramData）：%q", got)
	}
}

// TestPublishPrefersProgramData 有 PROGRAMDATA 时公布文件写那里（服务以 LocalSystem
// 跑时唯一能被交互用户读到的位置），字段与内容都是对外契约。
func TestPublishPrefersProgramData(t *testing.T) {
	programData := useProgramData(t)
	localAppData := t.TempDir()
	t.Setenv("LOCALAPPDATA", localAppData)
	const pid = 4242

	path, err := PublishServiceAddr("http://127.0.0.1:8787", pid)
	if err != nil {
		t.Fatalf("公布失败：%v", err)
	}
	wantPath := filepath.Join(programData, "arbiter", ServiceAddrFileName)
	if path != wantPath {
		t.Fatalf("应公布到 ProgramData：got %q want %q", path, wantPath)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("ProgramData 里没有公布文件：%v", err)
	}
	if _, err := os.Stat(filepath.Join(localAppData, "arbiter", ServiceAddrFileName)); !os.IsNotExist(err) {
		t.Fatalf("既然写进了 ProgramData，就不该再写 LOCALAPPDATA：%v", err)
	}

	rec, err := LoadServiceAddr()
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if rec.Base != "http://127.0.0.1:8787" || rec.Addr != "127.0.0.1:8787" || rec.PID != pid {
		t.Fatalf("记录内容不对：%+v", rec)
	}
	if rec.Version != core.Version {
		t.Fatalf("version 不对：%q（期望 %q）", rec.Version, core.Version)
	}
	started, err := time.Parse(time.RFC3339, rec.StartedAt)
	if err != nil {
		t.Fatalf("startedAt 必须是 RFC3339：%q（%v）", rec.StartedAt, err)
	}
	if d := time.Since(started); d < 0 || d > time.Minute {
		t.Fatalf("startedAt 应是刚刚：%v（相差 %v）", started, d)
	}

	// 落盘内容就是对外契约：字段名必须和 JSON 里看到的一致（桌面端/排障脚本按名读）
	raw, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("读原始文件失败：%v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("落盘不是合法 JSON：%v\n%s", err, raw)
	}
	for _, k := range []string{"base", "addr", "pid", "version", "startedAt"} {
		if _, ok := fields[k]; !ok {
			t.Fatalf("缺少字段 %q：%s", k, raw)
		}
	}
}

// TestPublishFallsBackToAppData ProgramData 写不进去（把它指到一个文件下面）时
// 退回 %LOCALAPPDATA%\arbiter\ —— 普通用户跑 serve、或机器策略限制 ProgramData 的场景。
func TestPublishFallsBackToAppData(t *testing.T) {
	localAppData := t.TempDir()
	t.Setenv("LOCALAPPDATA", localAppData)
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatalf("造「不可写」路径失败：%v", err)
	}
	t.Setenv("PROGRAMDATA", blocked) // PROGRAMDATA\arbiter 无法创建

	path, err := PublishServiceAddr("http://127.0.0.1:8788", 7)
	if err != nil {
		t.Fatalf("应回落到 LOCALAPPDATA 而不是报错：%v", err)
	}
	if want := filepath.Join(localAppData, "arbiter", ServiceAddrFileName); path != want {
		t.Fatalf("应回落到 LOCALAPPDATA：got %q want %q", path, want)
	}
	rec, err := LoadServiceAddr()
	if err != nil || rec.Base != "http://127.0.0.1:8788" {
		t.Fatalf("回落后仍应能读回：%+v err=%v", rec, err)
	}
}

// TestPublishServiceAddrAtomicOverwrite 覆盖写：内容换成新的，目录里不留临时文件。
func TestPublishServiceAddrAtomicOverwrite(t *testing.T) {
	withAppDataOnly(t)
	path, err := PublishServiceAddr("http://127.0.0.1:8787", 1)
	if err != nil {
		t.Fatalf("第一次公布失败：%v", err)
	}
	if _, err := PublishServiceAddr("127.0.0.1:8850", 2); err != nil { // 不带 scheme 也要能规整
		t.Fatalf("第二次公布失败：%v", err)
	}

	rec, err := LoadServiceAddr()
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if rec.Base != "http://127.0.0.1:8850" || rec.Addr != "127.0.0.1:8850" || rec.PID != 2 {
		t.Fatalf("覆盖写后内容不对：%+v", rec)
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("读目录失败：%v", err)
	}
	for _, e := range entries {
		if e.Name() != ServiceAddrFileName {
			t.Fatalf("目录里不该有临时文件残留：%v", e.Name())
		}
	}
}

// TestPublishServiceAddrRejectsBadBase 空/非法基址必须报错，不能写出一份坏文件。
func TestPublishServiceAddrRejectsBadBase(t *testing.T) {
	withIsolatedDataDirs(t)
	for _, base := range []string{"", "   "} {
		if path, err := PublishServiceAddr(base, 1); err == nil {
			t.Fatalf("基址 %q 应被拒绝，实际写到 %q", base, path)
		}
	}
	for _, path := range ServiceAddrPaths() {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("非法输入不该留下文件：%s（%v）", path, err)
		}
	}
}

// TestUnpublishServiceAddrOnlyOwnPID 清理只认自己的 pid：
// 临时 serve 实例退出时不能把服务发布的记录删掉。
func TestUnpublishServiceAddrOnlyOwnPID(t *testing.T) {
	withAppDataOnly(t)
	if _, err := PublishServiceAddr("http://127.0.0.1:8787", 111); err != nil {
		t.Fatalf("公布失败：%v", err)
	}

	// 别人的 pid：不删
	if err := UnpublishServiceAddrPID(222); err != nil {
		t.Fatalf("别人的 pid 清理应静默成功：%v", err)
	}
	if _, err := LoadServiceAddr(); err != nil {
		t.Fatalf("别人的 pid 不该删掉文件：%v", err)
	}

	// 自己的 pid：删
	if err := UnpublishServiceAddrPID(111); err != nil {
		t.Fatalf("自己的 pid 清理失败：%v", err)
	}
	if _, err := LoadServiceAddr(); !os.IsNotExist(err) {
		t.Fatalf("自己的 pid 应删掉文件，实际 err=%v", err)
	}

	// 文件已不存在：不算错误
	if err := UnpublishServiceAddrPID(111); err != nil {
		t.Fatalf("文件不存在时清理应静默成功：%v", err)
	}
	if err := UnpublishServiceAddr(); err != nil {
		t.Fatalf("无条件清理应静默成功：%v", err)
	}
}

// TestUnpublishRemovesAllCandidates 两个候选位置都有文件时，自己的 pid 那份都要删掉。
func TestUnpublishRemovesAllCandidates(t *testing.T) {
	withIsolatedDataDirs(t)
	data := []byte(`{"base":"http://127.0.0.1:8787","addr":"127.0.0.1:8787","pid":555}`)
	for _, path := range ServiceAddrPaths()[:2] {
		if err := WriteFileAtomic(path, data); err != nil {
			t.Fatalf("预置 %s 失败：%v", path, err)
		}
	}
	if err := UnpublishServiceAddrPID(555); err != nil {
		t.Fatalf("清理失败：%v", err)
	}
	for _, path := range ServiceAddrPaths() {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("候选 %s 应被删掉：%v", path, err)
		}
	}
}

// TestServiceAddrPathFallsBackToDataDir PROGRAMDATA 与 LOCALAPPDATA 都为空时
// 退回 <数据目录>\service-addr.json。
func TestServiceAddrPathFallsBackToDataDir(t *testing.T) {
	t.Setenv("PROGRAMDATA", "")
	t.Setenv("LOCALAPPDATA", "")
	dataDir := t.TempDir()
	t.Setenv("ARBITER_DATA_DIR", dataDir)

	if got, want := ServiceAddrPath(), filepath.Join(dataDir, ServiceAddrFileName); got != want {
		t.Fatalf("兜底路径不对：got %q want %q", got, want)
	}
	path, err := PublishServiceAddr("http://127.0.0.1:8790", 7)
	if err != nil {
		t.Fatalf("兜底路径公布失败：%v", err)
	}
	if path != filepath.Join(dataDir, ServiceAddrFileName) {
		t.Fatalf("应写到数据目录：%q", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("兜底路径没有写文件：%v", err)
	}
	if !strings.Contains(string(raw), `"base":"http://127.0.0.1:8790"`) {
		t.Fatalf("兜底路径内容不对：%s", raw)
	}
}
