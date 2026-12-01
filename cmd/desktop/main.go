//go:build windows

// 桌面外壳：托盘 + 主窗口，业务逻辑全在 internal/api。
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/tray-free.ico
var iconFree []byte

//go:embed build/tray-busy.ico
var iconBusy []byte

// arbiterAPI 是桌面外壳用到的最小 API 面。
// 只列 App 真正调用的 5 个方法，不把具体的 *api.Server 写进 App 的字段类型，
// 这样桌面层可以在测试里换成替身，不需要为了验证 UI 逻辑起真库/真服务。
type arbiterAPI interface {
	StateSnapshot() (map[string]any, error)
	ApproveTask(id string) (map[string]any, int)
	DeleteTask(id string) (map[string]any, int)
	ReleaseTask(id string) (map[string]any, int)
	HandleJSON(method, path string, body []byte) (map[string]any, int)
}

// 编译期确认真正的实现满足这个最小面：api 一旦改签名，这里先炸，不用等运行时。
var _ arbiterAPI = (*api.Server)(nil)

// App 暴露给前端的方法（wails bind）。
type App struct {
	srv arbiterAPI
	db  *store.DB
}

// GetState 返回与 GET /api/state 完全相同的 JSON（前端直接复用）。
func (a *App) GetState() (string, error) {
	m, err := a.srv.StateSnapshot()
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// Version 给前端显示。
func (a *App) Version() string { return core.Version }

func (a *App) result(body map[string]any, code int) (string, error) {
	b, _ := json.Marshal(body)
	if code >= 500 {
		return string(b), errors.New("服务端错误")
	}
	return string(b), nil
}

// ApproveTask 批准待批准任务。
func (a *App) ApproveTask(id string) (string, error) {
	body, code := a.srv.ApproveTask(id)
	return a.result(body, code)
}

// DeleteTask 删除任务（连带清租约）。
func (a *App) DeleteTask(id string) (string, error) {
	body, code := a.srv.DeleteTask(id)
	return a.result(body, code)
}

// ---------- 课表 / 保留段 / 设置（走 HTTP 层同一套校验）----------

// SaveCalendar 新增或更新课表块（同 id 覆盖）。body 与 POST /api/calendar 一致。
func (a *App) SaveCalendar(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/calendar", []byte(body))
	return a.result(out, code)
}

// DeleteCalendar 删除课表块。body: {"id":"..."}
func (a *App) DeleteCalendar(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/calendar/delete", []byte(body))
	return a.result(out, code)
}

// SaveReserved 新增/更新/停用保留段。body 与 POST /api/reserved 一致（enabled:false 即停用）。
func (a *App) SaveReserved(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/reserved", []byte(body))
	return a.result(out, code)
}

// DeleteReserved 删除保留段。body: {"id":"..."}
func (a *App) DeleteReserved(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/reserved/delete", []byte(body))
	return a.result(out, code)
}

// SaveSettings 改设置（学期开始 / 默认缓冲）。body 与 POST /api/settings 一致。
func (a *App) SaveSettings(body string) (string, error) {
	out, code := a.srv.HandleJSON("POST", "/api/settings", []byte(body))
	return a.result(out, code)
}

// ReleaseTask 释放任务租约。
func (a *App) ReleaseTask(id string) (string, error) {
	body, code := a.srv.ReleaseTask(id)
	return a.result(body, code)
}

var (
	appCtx    context.Context
	quitting  atomic.Bool
	trayReady atomic.Bool
)

// dirWritable 判断目录能否写文件（不存在就先尝试创建）。
// 装在 Program Files 下时，exe 目录对普通用户是只读的，不能只看 os.Stat。
func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".w-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// userDataDir 每用户可写目录：%LOCALAPPDATA%\arbiter\data（装到 Program Files 时兜底用）。
func userDataDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		if h, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(h, "AppData", "Local")
		} else {
			base = "."
		}
	}
	return filepath.Join(base, "arbiter", "data")
}

// dbPath 选库位置：ARBITER_DB > exe 同目录 data\（便携）> CWD data\ > %LOCALAPPDATA%\arbiter\data。
// 最后那档是给 NSIS 安装版用的——装到 Program Files 时前两档都不可写，
// 之前没有这档，装完双击直接 store.Open 失败、进程 exit 1（2026-12-01 实测）。
//
// 返回值第二项是来源标记（env/exe/cwd/user），main 用它决定要不要打「空库」启动提示；
// dbPath() 保持单值签名，既有测试不用改。
func dbPathSource() (string, string) {
	if v := os.Getenv("ARBITER_DB"); v != "" {
		return v, "env"
	}
	var cands []string
	var srcs []string
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "data", "arbiter.db"))
		srcs = append(srcs, "exe")
	}
	cands = append(cands, filepath.Join("data", "arbiter.db"))
	srcs = append(srcs, "cwd")
	for i, c := range cands {
		if dirWritable(filepath.Dir(c)) {
			return c, srcs[i]
		}
	}
	return filepath.Join(userDataDir(), "arbiter.db"), "user"
}

func dbPath() string {
	p, _ := dbPathSource()
	return p
}

// logFallbackDataDir 在数据目录回退到 %LOCALAPPDATA%\arbiter\data 时提示一次。
//
// 安装版（Program Files）必然走到这一档：库是它自己的空库，用户打开看到 0 任务/空课表，
// 会以为「数据没了」。这里不自动连生产库（服务在跑时两个进程同时写 SQLite 会锁库/写坏），
// 只把「库在哪、想看生产库该怎么设」打出来。
//
// 同时写 log.Printf（带 -windowsconsole 调试构建或从控制台启动时可读）和 desktop.log
// （GUI 双击启动时 stderr 没有落点，用户只能查 %LOCALAPPDATA%\arbiter\logs\desktop.log）。
func logFallbackDataDir(dbFile string) {
	msg := fmt.Sprintf(
		"数据目录回退到 %s（exe 同目录与 CWD 均不可写，这是安装版自己的空库）。"+
			"若想看 8787 生产库的数据：先设 ARBITER_DB=E:\\task-arbiter-v2\\data\\arbiter.db 再启动；"+
			"注意同一时刻别让服务和桌面壳同时写同一个库。",
		filepath.Dir(dbFile))
	log.Print(msg)
	logTray(msg)
}

// startTray 起托盘：图标颜色跟 mode 走，菜单能显示窗口/退出。
func startTray(app *App) {
	go systray.Run(func() {
		systray.SetIcon(iconBusy)
		systray.SetTitle("任务仲裁")
		systray.SetTooltip("任务仲裁 · 读取中…")
		show := systray.AddMenuItem("显示窗口", "把主窗口调出来")
		systray.AddSeparator()
		quit := systray.AddMenuItem("退出", "退出任务仲裁")
		trayReady.Store(true)
		logTray("tray ready，图标已注册")

		go func() {
			for {
				select {
				case <-show.ClickedCh:
					if appCtx != nil {
						runtime.WindowShow(appCtx)
					}
				case <-quit.ClickedCh:
					quitting.Store(true)
					systray.Quit()
					return
				}
			}
		}()

		// 每 5 秒刷一次图标与提示
		go func() {
			for {
				time.Sleep(5 * time.Second)
				if appCtx == nil {
					continue
				}
				st, err := app.srv.StateSnapshot()
				if err != nil {
					continue
				}
				mode, _ := st["mode"].(string)
				if mode == "available" {
					systray.SetIcon(iconFree)
					systray.SetTooltip("任务仲裁 · 可用")
				} else {
					systray.SetIcon(iconBusy)
					systray.SetTooltip("任务仲裁 · 保留（需批准）")
				}
			}
		}()
	}, func() {
		// systray 退出后，若用户是从菜单退的，就真的退出应用
		if quitting.Load() && appCtx != nil {
			runtime.Quit(appCtx)
		}
	})
}

func main() {
	dbFile, dbSource := dbPathSource()
	db, err := store.Open(dbFile)
	if err != nil {
		log.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	if dbSource == "user" {
		logFallbackDataDir(dbFile)
	}

	probes := adapters.New([]string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail"})
	app := &App{srv: api.New(db, probes), db: db}

	startTray(app)

	err = wails.Run(&options.App{
		Title:            "任务仲裁 · task-arbiter",
		Width:            1180,
		Height:           760,
		MinWidth:         900,
		MinHeight:        600,
		AssetServer:      &assetserver.Options{Assets: assets},
		BackgroundColour: &options.RGBA{R: 250, G: 247, B: 240, A: 1},
		Bind:             []any{app},
		OnStartup: func(ctx context.Context) {
			appCtx = ctx
		},
		// 关窗口 = 收到托盘，不退出（v1 是常驻服务）
		OnBeforeClose: func(ctx context.Context) bool {
			if quitting.Load() {
				return false
			}
			runtime.WindowHide(ctx)
			return true
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
		},
	})
	if err != nil {
		log.Fatalf("窗口启动失败：%v", err)
	}
	if trayReady.Load() {
		systray.Quit()
	}
}

// logTray 把托盘状态写进 logs/desktop.log，便于无人值守时取证。
func logTray(msg string) {
	// 日志目录同样要可写性兜底（装到 Program Files 时 CWD 只读）
	dir := "logs"
	if !dirWritable(dir) {
		dir = filepath.Join(userDataDir(), "..", "logs") // %LOCALAPPDATA%\arbiter\logs
		if !dirWritable(dir) {
			return
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "desktop.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(time.Now().Format("2006-01-02 15:04:05") + " " + msg + "\n")
}
