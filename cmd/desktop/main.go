//go:build windows

// 桌面外壳：托盘 + 主窗口，业务逻辑全在 internal/api。
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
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

// App 暴露给前端的方法（wails bind）。
type App struct {
	srv *api.Server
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

func dbPath() string {
	if v := os.Getenv("ARBITER_DB"); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, cand := range []string{
			filepath.Join(dir, "data", "arbiter.db"),
			filepath.Join("data", "arbiter.db"),
		} {
			if _, err := os.Stat(filepath.Dir(cand)); err == nil {
				return cand
			}
		}
	}
	return filepath.Join("data", "arbiter.db")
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
	db, err := store.Open(dbPath())
	if err != nil {
		log.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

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
	_ = os.MkdirAll("logs", 0o755)
	f, err := os.OpenFile(filepath.Join("logs", "desktop.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(time.Now().Format("2006-01-02 15:04:05") + " " + msg + "\n")
}
