//go:build windows

// 桌面外壳：只做展示与交互，业务逻辑全在 internal/api。
package main

import (
	"embed"
	"encoding/json"
	"log"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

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

func dbPath() string {
	if v := os.Getenv("ARBITER_DB"); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		// 开发时在仓库根跑，打包后在 exe 同级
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

func main() {
	db, err := store.Open(dbPath())
	if err != nil {
		log.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	probes := adapters.New([]string{"yuanshen", "genshinimpact", "zenlesszonezero", "starrail"})
	app := &App{srv: api.New(db, probes), db: db}

	err = wails.Run(&options.App{
		Title:            "任务仲裁 · task-arbiter",
		Width:            1180,
		Height:           760,
		MinWidth:         900,
		MinHeight:        600,
		AssetServer:      &assetserver.Options{Assets: assets},
		BackgroundColour: &options.RGBA{R: 250, G: 247, B: 240, A: 1},
		Bind:             []any{app},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
		},
	})
	if err != nil {
		log.Fatalf("窗口启动失败：%v", err)
	}
}
