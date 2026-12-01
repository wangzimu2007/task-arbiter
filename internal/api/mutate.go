package api

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// 本文件原先放着任务（tasks/approve/acquire/release/renew/yield）领域的 7 个处理器、
// 请求体与专用辅助函数，已整体迁到 internal/api/tasks（见该包 Register）。
// 这里只留下 api 包内其它领域文件共用的薄别名。

// ---------- 包内薄别名 ----------

// errBody 是基座 apibase.ErrBody 的包内薄别名（调用点 75 处，全部改名只会放大 diff）。
func errBody(code string, detail string) map[string]any { return apibase.ErrBody(code, detail) }

// errSkipSave 必须与基座里那个 error 是**同一个值**，否则 errors.Is(err, errSkipSave) 失效
// （各 handler 用 `return errSkipSave` 表示"这次不写库"）。
var errSkipSave = apibase.ErrSkipSave

// writeJSON 是基座 apibase.WriteJSON 的包内薄别名（调用点 51 处）。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }
