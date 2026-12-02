//go:build windows

package main

// T22 加固第二轮复审 P0-1：桌面测试不得写本机真实的 capability 文件。
//
// 背景（review 实测）：走 api.Server.HandleJSON 的测试会触发
// s.DesktopCapability() → 把本进程 capability 落盘。`cmd/desktop` 原先没有
// TestMain，于是 `go test ./cmd/desktop` 会改写：
//
//	%LOCALAPPDATA%\arbiter\desktop-cap.txt
//	管理员/服务身份下还会改写 %PROGRAMDATA%\arbiter\desktop-cap.txt
//	    —— 那是 LocalSystem 服务的真实 cap 位置。
//
// 后果：运行中服务的**内存 cap** 与磁盘文件不一致；桌面端读文件后带旧值 →
// 敏感操作持续 403，直到服务重启轮换 cap。
//
// 本 TestMain 的隔离方式与 internal/api、internal/apibase 一致：
//   - 清空 %PROGRAMDATA%：capability 路径函数直接跳过 ProgramData 档；
//   - %LOCALAPPDATA% 指向本次测试专属临时目录：capability 与其它运行时副本
//     都落在临时目录里，不碰用户真实目录。
//
// 另外记录**测试开始前**两个真实 cap 文件的内容哈希（绝对路径在改环境变量前算好），
// 测试跑完逐个复核：任何一个被改写就把整个包判失败。真实文件只读、不写。

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// realDesktopCapFiles 是测试开始前算出的「真实 cap 文件」绝对路径（只读快照用）。
var realDesktopCapFiles []string

// capFileSnapshot 是文件内容指纹：不存在记 "<missing>"，存在记 sha256 hex。
type capFileSnapshot struct {
	path  string
	hash  string
	mtime string
}

// TestMain 隔离 cmd/desktop 的所有测试，并做「真实 cap 文件未被改写」的收尾断言。
func TestMain(m *testing.M) {
	// 1) 先按**原始环境变量**算真实路径并快照（必须在覆盖环境变量之前）。
	snapshots := snapshotRealCapFiles()

	// 2) 隔离：PROGRAMDATA 清空（跳过真实 C:\ProgramData），LOCALAPPDATA 指临时根。
	root, err := os.MkdirTemp("", "arbiter-desktop-test-*")
	if err == nil {
		_ = os.Setenv("PROGRAMDATA", "")
		_ = os.Setenv("LOCALAPPDATA", filepath.Join(root, "LocalAppData"))
	} else {
		// 临时目录都建不出来时不跑测试（宁可失败也不污染真实 cap 文件）。
		fmt.Fprintf(os.Stderr, "cmd/desktop TestMain：建临时目录失败，拒绝运行测试：%v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	// 3) 清理临时目录（capability 文件带「秘密文件」ACL，但父目录归当前用户所有，
	//    删除子项走父目录的 FILE_DELETE_CHILD，普通身份也能删干净）。
	_ = os.RemoveAll(root)

	// 4) 收尾断言：真实 cap 文件必须一字未改（含「原本不存在仍然不存在」）。
	if changed := realCapFilesChanged(snapshots); len(changed) > 0 {
		fmt.Fprintf(os.Stderr, "cmd/desktop 测试改写了本机真实 capability 文件（必须隔离，P0-1）：\n")
		for _, s := range changed {
			fmt.Fprintf(os.Stderr, "  %s\n", s)
		}
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// snapshotRealCapFiles 按**当前**环境变量记录真实 cap / 桌面端身份 pin 文件的路径与内容指纹。
//
// 调用点必须在 TestMain 覆盖 PROGRAMDATA/LOCALAPPDATA 之前；之后所有比较都用快照
// 里的绝对路径（不再依赖环境变量）。pin（desktop-exe.json）是 P1 身份层的部署产物，
// 测试同样绝不能改写它。
func snapshotRealCapFiles() []capFileSnapshot {
	var paths []string
	appendFor := func(base string) {
		if base == "" {
			return
		}
		dir := filepath.Join(base, "arbiter")
		paths = append(paths,
			filepath.Join(dir, "desktop-cap.txt"),
			filepath.Join(dir, "desktop-exe.json"),
		)
	}
	appendFor(strings.TrimSpace(os.Getenv("PROGRAMDATA")))
	appendFor(strings.TrimSpace(os.Getenv("LOCALAPPDATA")))
	realDesktopCapFiles = append([]string(nil), paths...)
	out := make([]capFileSnapshot, 0, len(paths))
	for _, p := range paths {
		out = append(out, snapshotCapFile(p))
	}
	return out
}

// snapshotCapFile 读一个 cap 文件的指纹（不存在/读不到都记成 missing，不视为错误）。
func snapshotCapFile(path string) capFileSnapshot {
	raw, err := os.ReadFile(path)
	if err != nil {
		return capFileSnapshot{path: path, hash: "<missing>", mtime: ""}
	}
	sum := sha256.Sum256(raw)
	st, statErr := os.Stat(path)
	mtime := ""
	if statErr == nil {
		mtime = st.ModTime().UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return capFileSnapshot{path: path, hash: hex.EncodeToString(sum[:]), mtime: mtime}
}

// realCapFilesChanged 复查测试开始前的快照，返回变化说明（空 = 全部未变）。
func realCapFilesChanged(before []capFileSnapshot) []string {
	var changed []string
	for _, old := range before {
		now := snapshotCapFile(old.path)
		if now.hash != old.hash {
			changed = append(changed, fmt.Sprintf("%s：测试前 %s（%s）→ 测试后 %s（%s）",
				old.path, describeCapHash(old.hash), old.mtime, describeCapHash(now.hash), now.mtime))
		}
	}
	return changed
}

// describeCapHash 把指纹转成人能读的短描述（不打印真实 hash 全文，避免把秘密写进日志）。
func describeCapHash(h string) string {
	if h == "" || h == "<missing>" {
		return "不存在"
	}
	if len(h) <= 12 {
		return "hash:" + h
	}
	return "hash:" + h[:12] + "…"
}

// TestCapabilityFileWrittenUnderTestTempRoot 钉住隔离后的落点：
// 测试触发 capability 落盘时，路径必须在本次测试的临时根下（不是真实用户目录），
// 且真实文件是否被改由 TestMain 收尾断言兜底。
func TestCapabilityFileWrittenUnderTestTempRoot(t *testing.T) {
	_, srv, _, _ := newForceKillApp(t)
	if cap := srv.DesktopCapability(); cap == "" {
		t.Fatalf("capability 应能在临时目录生成（内存值非空）")
	}
	path := srv.DesktopCapabilityPath()
	if path == "" {
		t.Fatalf("临时目录下 capability 应能落盘；路径为空说明隔离环境不对")
	}
	tempRoot := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if tempRoot == "" {
		t.Fatalf("TestMain 必须把 LOCALAPPDATA 指向临时根")
	}
	path = strings.ToLower(filepath.Clean(path))
	tempRoot = strings.ToLower(filepath.Clean(tempRoot) + string(os.PathSeparator))
	if !strings.HasPrefix(path, tempRoot) {
		t.Fatalf("capability 落点必须在测试临时根下：%s（临时根 %s）", path, tempRoot)
	}
	// 快照里登记的真实位置不能是刚写出来的新文件（不存在也 OK；存在则哈希必须仍是原值，
	// 这一步给失败信息更精确的定位，TestMain 的收尾断言仍是最终判据）。
	for _, real := range realDesktopCapFiles {
		if strings.HasPrefix(strings.ToLower(filepath.Clean(path)), strings.ToLower(filepath.Clean(real))) {
			t.Fatalf("capability 落点撞上了真实文件：%s", real)
		}
	}
}
