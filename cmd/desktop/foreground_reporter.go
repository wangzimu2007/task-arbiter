//go:build windows

package main

import (
	"encoding/json"
	"log"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
)

// startForegroundReporter 在用户会话内持续采集真实前台窗口并上报服务。
//
// 这是 Session 0 服务拿不到用户前台事实的补位：桌面端窗口隐藏/最小化时也要继续，
// 所以用后台 goroutine，不依赖 UI 轮询；进程退出即事实源消失，服务端按 TTL 降级 unknown。
func (a *App) startForegroundReporter() {
	if a == nil || a.srv == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		lastErr := ""
		providerToken := ""
		for range ticker.C {
			if providerToken == "" {
				if out, code := a.srv.HandleJSON("POST", "/api/foreground/provider-token", nil); code == 200 {
					providerToken, _ = out["token"].(string)
				}
				if providerToken == "" {
					continue
				}
			}
			info := adapters.ForegroundWindowNow()
			body, err := json.Marshal(map[string]any{
				"ok": info.OK, "pid": info.PID, "process": info.Process,
				"title": info.Title, "path": info.Path, "sessionId": info.SessionID,
				"source": "desktop", "sampledAt": info.At,
				"idleSec": info.IdleSec, "locked": info.Locked,
				"providerToken": providerToken,
			})
			if err != nil {
				continue
			}
			_, code := a.srv.HandleJSON("POST", "/api/foreground/report", body)
			if code == 403 {
				providerToken = ""
			}
			if code != 200 && lastErr != "status" {
				log.Printf("前台事实上报失败：HTTP %d", code)
				lastErr = "status"
			} else if code == 200 {
				lastErr = ""
			}
		}
	}()
}
