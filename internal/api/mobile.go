package api

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

//go:embed mobileui
var mobileUIFS embed.FS

// handleMobileUI 托管手机端 PWA 静态壳（不接 Wails、不带数据权限）。
// 除 HTML 外还提供 manifest、图标与 Service Worker；真实数据仍由 /api/mobile/* 提供。
func (s *Server) handleMobileUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}

	name := "index.html"
	if r.URL.Path != "/m" && r.URL.Path != "/m/" {
		name = strings.TrimPrefix(r.URL.Path, "/m/")
	}
	name = path.Clean(name)
	if name == "." || name == "" || strings.HasPrefix(name, "../") || strings.Contains(name, "/../") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(mobileUIFS, "mobileui/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ct := mime.TypeByExtension(path.Ext(name))
	switch path.Ext(name) {
	case ".html":
		ct = "text/html; charset=utf-8"
	case ".webmanifest":
		ct = "application/manifest+json"
	case ".js":
		ct = "application/javascript; charset=utf-8"
	case ".png":
		ct = "image/png"
	case ".ico":
		ct = "image/x-icon"
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if name == "index.html" { //nolint:staticcheck // 标签 switch 改写收益低
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; media-src 'self' blob:; manifest-src 'self'; worker-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "camera=(self), microphone=()")
	} else if name == "sw.js" {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/m/")
	} else if name == "manifest.webmanifest" {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data) //nolint:gosec // data 是编译进二进制的静态 PWA 资源，非请求输入
}
