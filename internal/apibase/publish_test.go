package apibase

// 服务地址公布文件的测试：全部写临时目录里的 %LOCALAPPDATA%，不碰这台机器上真实文件。
//
// 覆盖点：
//   - 写入 → 读取往返：base/addr/pid/version/startedAt 字段与格式；
//   - 原子性：写临时文件 + rename，目录里不留 .tmp 残渣、覆盖写不产生半截文件；
//   - 清理：只删自己 pid 写的那份、文件不存在不报错；
//   - LOCALAPPDATA 缺失时退回 <数据目录>\service-addr.json（ARBITER_DATA_DIR）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// withAppData 把 %LOCALAPPDATA% 指到临时目录，返回该目录（= 测试用的 appdata 根）。
func withAppData(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", base)
	return base
}

// TestPublishServiceAddrRoundTrip 写入后读取，字段与路径都要对。
func TestPublishServiceAddrRoundTrip(t *testing.T) {
	base := withAppData(t)
	const pid = 4242

	if err := PublishServiceAddr("http://127.0.0.1:8787", pid); err != nil {
		t.Fatalf("公布失败：%v", err)
	}

	// 路径契约：%LOCALAPPDATA%\arbiter\service-addr.json
	wantPath := filepath.Join(base, "arbiter", ServiceAddrFileName)
	if got := ServiceAddrPath(); got != wantPath {
		t.Fatalf("公布路径不对：got %q want %q", got, wantPath)
	}

	rec, err := LoadServiceAddr()
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if rec.Base != "http://127.0.0.1:8787" {
		t.Fatalf("base 不对：%q", rec.Base)
	}
	if rec.Addr != "127.0.0.1:8787" {
		t.Fatalf("addr 不对：%q", rec.Addr)
	}
	if rec.PID != pid {
		t.Fatalf("pid 不对：%d", rec.PID)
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

// TestPublishServiceAddrAtomicOverwrite 覆盖写：内容换成新的，目录里不留临时文件。
func TestPublishServiceAddrAtomicOverwrite(t *testing.T) {
	withAppData(t)
	dir := filepath.Dir(ServiceAddrPath())

	if err := PublishServiceAddr("http://127.0.0.1:8787", 1); err != nil {
		t.Fatalf("第一次公布失败：%v", err)
	}
	if err := PublishServiceAddr("127.0.0.1:8850", 2); err != nil { // 不带 scheme 也要能规整
		t.Fatalf("第二次公布失败：%v", err)
	}

	rec, err := LoadServiceAddr()
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if rec.Base != "http://127.0.0.1:8850" || rec.Addr != "127.0.0.1:8850" || rec.PID != 2 {
		t.Fatalf("覆盖写后内容不对：%+v", rec)
	}

	entries, err := os.ReadDir(dir)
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
	withAppData(t)
	for _, base := range []string{"", "   "} {
		if err := PublishServiceAddr(base, 1); err == nil {
			t.Fatalf("基址 %q 应被拒绝", base)
		}
	}
	if _, err := os.Stat(ServiceAddrPath()); !os.IsNotExist(err) {
		t.Fatalf("非法输入不该留下文件：%v", err)
	}
}

// TestUnpublishServiceAddrOnlyOwnPID 清理只认自己的 pid：
// 临时 serve 实例退出时不能把服务发布的记录删掉。
func TestUnpublishServiceAddrOnlyOwnPID(t *testing.T) {
	withAppData(t)
	if err := PublishServiceAddr("http://127.0.0.1:8787", 111); err != nil {
		t.Fatalf("公布失败：%v", err)
	}

	// 别人的 pid：不删
	if err := UnpublishServiceAddrPID(222); err != nil {
		t.Fatalf("别人的 pid 清理应静默成功：%v", err)
	}
	if _, err := os.Stat(ServiceAddrPath()); err != nil {
		t.Fatalf("别人的 pid 不该删掉文件：%v", err)
	}

	// 自己的 pid：删
	if err := UnpublishServiceAddrPID(111); err != nil {
		t.Fatalf("自己的 pid 清理失败：%v", err)
	}
	if _, err := os.Stat(ServiceAddrPath()); !os.IsNotExist(err) {
		t.Fatalf("自己的 pid 应删掉文件：%v", err)
	}

	// 文件已不存在：不算错误
	if err := UnpublishServiceAddrPID(111); err != nil {
		t.Fatalf("文件不存在时清理应静默成功：%v", err)
	}
	if err := UnpublishServiceAddr(); err != nil {
		t.Fatalf("无条件清理应静默成功：%v", err)
	}
}

// TestServiceAddrPathFallsBackToDataDir LOCALAPPDATA 为空时退回 <数据目录>\service-addr.json。
func TestServiceAddrPathFallsBackToDataDir(t *testing.T) {
	t.Setenv("LOCALAPPDATA", "")
	dataDir := t.TempDir()
	t.Setenv("ARBITER_DATA_DIR", dataDir)

	if got, want := ServiceAddrPath(), filepath.Join(dataDir, ServiceAddrFileName); got != want {
		t.Fatalf("兜底路径不对：got %q want %q", got, want)
	}
	if err := PublishServiceAddr("http://127.0.0.1:8790", 7); err != nil {
		t.Fatalf("兜底路径公布失败：%v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, ServiceAddrFileName))
	if err != nil {
		t.Fatalf("兜底路径没有写文件：%v", err)
	}
	if !strings.Contains(string(raw), `"base":"http://127.0.0.1:8790"`) {
		t.Fatalf("兜底路径内容不对：%s", raw)
	}
}
