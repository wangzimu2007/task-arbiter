package apibase

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func wutheringTestServer() *Server {
	return &Server{ForegroundPatterns: []string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail", "wuthering", "wuthering waves", "鸣潮", "client-win64-shipping"}}
}

// 鸣潮 4.0 实际前台：exe 名是 Unreal 通用 Client-Win64-Shipping，需靠安装路径/标题识别。
func TestApplyForegroundReportRecognizesWutheringWaves4(t *testing.T) {
	s := wutheringTestServer()
	s.SetForegroundReport(ForegroundReport{
		OK: true, PID: 68016, Process: "Client-Win64-Shipping.exe", Title: "鸣潮",
		Path: `C:\Program Files\Wuthering Waves\Wuthering Waves Game\Client\Binaries\Win64\Client-Win64-Shipping.exe`,
	})
	p := core.ProbeResult{}
	s.ApplyForegroundReport(&p)
	if !p.ForegroundKnown || !p.ForegroundIsGame {
		t.Fatalf("Wuthering Waves 4.0 前台应识别为 game：known=%v isGame=%v process=%q title=%q path=%q", p.ForegroundKnown, p.ForegroundIsGame, p.ForegroundProcess, p.ForegroundTitle, p.ForegroundPath)
	}
	if p.ForegroundPath == "" {
		t.Fatal("ForegroundPath 应保留，供匹配/排障")
	}
}

// 未来版本即使 exe 改名，只要安装路径或标题仍带 Wuthering Waves / 鸣潮也能识别。
func TestApplyForegroundReportRecognizesWutheringFutureExe(t *testing.T) {
	for _, tc := range []struct {
		name, path, title string
		want              bool
	}{
		{"future renamed exe by path", `D:\Games\Wuthering Waves\Wuthering Waves Game\Client\Binaries\Win64\WW-4.1-Client.exe`, "鸣潮", true},
		{"future renamed exe by title", `D:\Games\UnknownDir\WW-4.1-Client.exe`, "Wuthering Waves", true},
		{"notepad is not a game", `C:\Windows\System32\notepad.exe`, "无标题 - 记事本", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := wutheringTestServer()
			s.SetForegroundReport(ForegroundReport{OK: true, PID: 4242, Process: "some-process.exe", Title: tc.title, Path: tc.path})
			p := core.ProbeResult{}
			s.ApplyForegroundReport(&p)
			if p.ForegroundIsGame != tc.want {
				t.Fatalf("isGame=%v want %v (path=%q title=%q)", p.ForegroundIsGame, tc.want, tc.path, tc.title)
			}
		})
	}
}

// 原四个游戏按进程名的既有识别不回退（避免把"改识别"变成"只剩路径匹配"）。
func TestApplyForegroundReportLegacyByNameStillMatches(t *testing.T) {
	s := wutheringTestServer()
	s.SetForegroundReport(ForegroundReport{OK: true, PID: 1, Process: "YuanShen.exe", Title: "原神"})
	p := core.ProbeResult{}
	s.ApplyForegroundReport(&p)
	if !p.ForegroundIsGame {
		t.Fatal("原神按进程名应仍识别为 game")
	}
}
