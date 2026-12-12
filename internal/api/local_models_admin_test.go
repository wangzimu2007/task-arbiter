package api

// 本地模型清单管理接口的单测（local_models_admin.go）。
//
// 口径：
//   - 直接调 handler，不依赖路由表（/api/local-models/models 与 /reload 由 root
//     统一注册；本文件不碰 routes.go / server.go）；
//   - 清单目录用 t.TempDir + ARBITER_LOCAL_MODELS_DIR，绝不读写仓库里的 config；
//   - 只做清单文件的新增/替换/删除与校验，**不启动/停止任何模型**；
//   - 桌面 capability 用 ARBITER_DESKTOP_CAP 固定注入，用例不往 ProgramData 写文件。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/modelcatalog"
)

const (
	lmAdminModelsPath = "/api/local-models/models"
	lmAdminReloadPath = "/api/local-models/reload"
)

// lmAdminTestEnv 把清单目录指到临时目录，并固定桌面 capability（不落盘）。
func lmAdminTestEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ARBITER_LOCAL_MODELS_DIR", dir)
	t.Setenv(apibase.EnvDesktopCap, strings.Repeat("ab", 32))
	return dir
}

// lmAdminDesktopHeaders 返回「本机桌面端 + 正确 capability」的请求头。
func lmAdminDesktopHeaders(s *Server) map[string]string {
	return map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	}
}

// lmAdminManifest 构造一个通过 modelcatalog.Model.Validate 的合法 manifest。
func lmAdminManifest(id string) map[string]any {
	return map[string]any{
		"id":           id,
		"displayName":  "测试模型 " + id,
		"backend":      "basalt",
		"class":        "small",
		"managed":      false,
		"exclusiveGpu": false,
		"vramPeakGB":   6,
		"ramPeakGB":    1,
		"fileGB":       4,
		"port":         0,
		"contexts": []map[string]any{
			{"name": "32k", "maxContext": 32768, "kvCacheGB": 1.0, "vramPeakGB": 6},
		},
	}
}

func lmAdminMustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化预置数据失败：%v", err)
	}
	return raw
}

func lmAdminWriteRaw(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("预置 %s 失败：%v", path, err)
	}
}

// lmAdminWriteManifest 直接在清单目录里放一条合法清单（模拟已有模型）。
func lmAdminWriteManifest(t *testing.T, dir, id string) {
	t.Helper()
	lmAdminWriteRaw(t, filepath.Join(dir, id+".json"), string(lmAdminMustJSON(t, lmAdminManifest(id))))
}

func lmAdminStatPerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s 失败：%v", path, err)
	}
	return info.Mode().Perm()
}

// lmAdminDoFrom 直接调用 handler（reload=true 走 ServeLocalModelsReload）。
// remoteAddr 用来模拟非本机来源。
func lmAdminDoFrom(t *testing.T, s *Server, reload bool, method, path string, body any,
	headers map[string]string, remoteAddr string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("编码请求体失败：%v", err)
		}
	}
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(method, path, &buf))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if reload {
		s.ServeLocalModelsReload(rec, req)
	} else {
		s.ServeLocalModelsAdmin(rec, req)
	}
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func lmAdminDo(t *testing.T, s *Server, reload bool, method, path string, body any,
	headers map[string]string) (int, map[string]any) {
	t.Helper()
	return lmAdminDoFrom(t, s, reload, method, path, body, headers, "127.0.0.1:1234")
}

func lmAdminPost(t *testing.T, s *Server, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	return lmAdminDo(t, s, false, http.MethodPost, lmAdminModelsPath, body, headers)
}

func lmAdminDelete(t *testing.T, s *Server, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	return lmAdminDo(t, s, false, http.MethodDelete, lmAdminModelsPath, body, headers)
}

func lmAdminReload(t *testing.T, s *Server, headers map[string]string) (int, map[string]any) {
	t.Helper()
	return lmAdminDo(t, s, true, http.MethodPost, lmAdminReloadPath, nil, headers)
}

// TestLocalModelsAdminCreateUpdateDelete 覆盖新增 / 重复 / 更新 / 更新 id 不一致 /
// 直接 manifest / 删除 / 删不存在。
func TestLocalModelsAdminCreateUpdateDelete(t *testing.T) {
	dir := lmAdminTestEnv(t)
	s := newTestServer(t, freeState(), goodProbe())
	headers := lmAdminDesktopHeaders(s)

	// 1) 新增：200 + ok/model/path/replaced=false，文件真的落盘且能被 LoadDir 加载。
	code, body := lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("m-1")}, headers)
	if code != http.StatusOK {
		t.Fatalf("新增应 200，实际 %d %v", code, body)
	}
	if body["ok"] != true || body["model"] != "m-1" || body["replaced"] != false {
		t.Fatalf("新增响应不对：%v", body)
	}
	wantPath := filepath.Join(dir, "m-1.json")
	if body["path"] != wantPath {
		t.Fatalf("path 应为 %q，实际 %v", wantPath, body["path"])
	}
	c, err := modelcatalog.LoadDir(dir)
	if err != nil {
		t.Fatalf("新增后清单应能通过 LoadDir：%v", err)
	}
	if _, ok := c.ByID("m-1"); !ok {
		t.Fatalf("LoadDir 里找不到新模型：%v", c.IDs())
	}
	raw, err := os.ReadFile(wantPath) //nolint:gosec // t.TempDir 固定测试路径
	if err != nil {
		t.Fatalf("读回新清单失败：%v", err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("清单应以换行结尾（便于 diff/编辑器）：%q", string(raw))
	}
	var stored modelcatalog.Model
	if err := json.Unmarshal(raw, &stored); err != nil || stored.ID != "m-1" {
		t.Fatalf("落盘清单 id 不对：%v %+v", err, stored)
	}

	// 2) 重复 id 且不带 overwrite → 409 model_exists，文件不变。
	code, body = lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("m-1")}, headers)
	if code != http.StatusConflict || body["error"] != "model_exists" {
		t.Fatalf("重复 id 应 409 model_exists，实际 %d %v", code, body)
	}

	// 3) overwrite=true 更新：replaced=true，内容变了，且保留原文件权限。
	permBefore := lmAdminStatPerm(t, wantPath)
	updated := lmAdminManifest("m-1")
	updated["displayName"] = "改过的名字"
	code, body = lmAdminPost(t, s, map[string]any{"model": updated, "overwrite": true}, headers)
	if code != http.StatusOK || body["replaced"] != true {
		t.Fatalf("覆盖更新应 200 且 replaced=true，实际 %d %v", code, body)
	}
	raw, err = os.ReadFile(wantPath) //nolint:gosec // t.TempDir 固定测试路径
	if err != nil {
		t.Fatalf("读回更新后的清单失败：%v", err)
	}
	var after modelcatalog.Model
	if err := json.Unmarshal(raw, &after); err != nil || after.DisplayName != "改过的名字" {
		t.Fatalf("覆盖更新没生效：%v %+v", err, after)
	}
	if got := lmAdminStatPerm(t, wantPath); got != permBefore {
		t.Fatalf("覆盖写应保留原文件权限：want %v got %v", permBefore, got)
	}

	// 4) 更新必须 id 一致：<id>.json 里声明的是别的 id → 409，且原文件不被改写。
	lmAdminWriteRaw(t, filepath.Join(dir, "mismatch.json"), `{"id":"other"}`)
	code, body = lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("mismatch"), "overwrite": true}, headers)
	if code != http.StatusConflict || body["error"] != "model_id_mismatch" {
		t.Fatalf("更新 id 不一致应 409 model_id_mismatch，实际 %d %v", code, body)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "mismatch.json")); err != nil || !strings.Contains(string(raw), `"other"`) { //nolint:gosec // t.TempDir 固定测试路径
		t.Fatalf("id 不一致的更新不应改写原文件：%v %q", err, string(raw))
	}

	// 5) 直接给 manifest（不带 {"model":...} 包装）也能新增。
	code, body = lmAdminPost(t, s, lmAdminManifest("m-direct"), headers)
	if code != http.StatusOK || body["replaced"] != false || body["model"] != "m-direct" {
		t.Fatalf("直接 manifest 应能新增，实际 %d %v", code, body)
	}

	// 6) 删除：200 + ok/model/path/replaced=false，文件消失。
	code, body = lmAdminDelete(t, s, map[string]any{"id": "m-1"}, headers)
	if code != http.StatusOK || body["ok"] != true || body["model"] != "m-1" || body["replaced"] != false {
		t.Fatalf("删除应 200，实际 %d %v", code, body)
	}
	if body["path"] != wantPath {
		t.Fatalf("删除返回的 path 应为 %q，实际 %v", wantPath, body["path"])
	}
	if _, err := os.Stat(wantPath); !os.IsNotExist(err) {
		t.Fatalf("删除后文件应不存在：%v", err)
	}

	// 7) 删不存在的 → 404 model_not_found。
	code, body = lmAdminDelete(t, s, map[string]any{"id": "m-1"}, headers)
	if code != http.StatusNotFound || body["error"] != "model_not_found" {
		t.Fatalf("删除不存在应 404 model_not_found，实际 %d %v", code, body)
	}

	// 8) DELETE 也接受 {"model":"..."} 字符串形式。
	code, body = lmAdminDelete(t, s, map[string]any{"model": "m-direct"}, headers)
	if code != http.StatusOK || body["model"] != "m-direct" {
		t.Fatalf("{\"model\":\"id\"} 删除应 200，实际 %d %v", code, body)
	}
}

// TestLocalModelsAdminRejectDuplicateID 覆盖「按 id 判断存在」：
// 另一个文件名声明了同一个 id 时，不能悄悄写出第二条重复 id 的清单。
func TestLocalModelsAdminRejectDuplicateID(t *testing.T) {
	dir := lmAdminTestEnv(t)
	s := newTestServer(t, freeState(), goodProbe())
	headers := lmAdminDesktopHeaders(s)

	// foo.json 声明 id=dup-id（文件名与 id 不一致）。
	lmAdminWriteRaw(t, filepath.Join(dir, "foo.json"), string(lmAdminMustJSON(t, lmAdminManifest("dup-id"))))

	code, body := lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("dup-id")}, headers)
	if code != http.StatusConflict || body["error"] != "duplicate_model_id" {
		t.Fatalf("重复 id 应 409 duplicate_model_id，实际 %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "dup-id.json")); !os.IsNotExist(err) {
		t.Fatalf("重复 id 时不该写出 dup-id.json：%v", err)
	}
}

// TestLocalModelsAdminDeleteRejectsActiveModel 覆盖删除前的运行中检查：
// state 里有 BatchID=local-model:<id> 的 running task 或存续租约 → 409，文件保留。
func TestLocalModelsAdminDeleteRejectsActiveModel(t *testing.T) {
	dir := lmAdminTestEnv(t)
	lmAdminWriteManifest(t, dir, "busy-model")

	st := freeState()
	st.Tasks = []core.Task{{
		ID: "task-busy", BatchID: "local-model:busy-model",
		Status:    core.TaskRunning,
		Resources: map[string]int{"gpu": 1},
	}}
	st.Leases = []core.Lease{{
		ID: "lease-busy", TaskID: "task-busy", BatchID: "local-model:busy-model",
		Resources: map[string]int{"gpu": 1},
		ExpiresAt: core.TimeOf(time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)),
	}}
	s := newTestServer(t, st, goodProbe())
	headers := lmAdminDesktopHeaders(s)
	manifestPath := filepath.Join(dir, "busy-model.json")

	code, body := lmAdminDelete(t, s, map[string]any{"id": "busy-model"}, headers)
	if code != http.StatusConflict || body["error"] != "model_in_use" {
		t.Fatalf("运行中的模型删除应 409 model_in_use，实际 %d %v", code, body)
	}
	if _, err := os.Stat(manifestPath); err != nil {
		t.Fatalf("拒绝删除时清单应保留：%v", err)
	}

	// task 已结束但仍留着租约（抢占/回收的中间态）→ 仍算占用。
	if err := s.Store.Update(func(st *core.State) error {
		st.Tasks[0].Status = core.TaskDone
		return nil
	}); err != nil {
		t.Fatalf("改任务状态失败：%v", err)
	}
	code, body = lmAdminDelete(t, s, map[string]any{"id": "busy-model"}, headers)
	if code != http.StatusConflict || body["error"] != "model_in_use" {
		t.Fatalf("仍有租约时应 409 model_in_use，实际 %d %v", code, body)
	}

	// 租约释放后允许删除。
	if err := s.Store.Update(func(st *core.State) error {
		st.Leases = nil
		return nil
	}); err != nil {
		t.Fatalf("清空租约失败：%v", err)
	}
	code, body = lmAdminDelete(t, s, map[string]any{"id": "busy-model"}, headers)
	if code != http.StatusOK {
		t.Fatalf("租约释放后应可删除，实际 %d %v", code, body)
	}
}

// TestLocalModelsAdminRequiresDesktop 覆盖访问闸门：
// 无桌面标记 / capability 错 / 非本机来源一律 403，且不产生任何写副作用。
func TestLocalModelsAdminRequiresDesktop(t *testing.T) {
	dir := lmAdminTestEnv(t)
	s := newTestServer(t, freeState(), goodProbe())
	newPath := filepath.Join(dir, "desk-1.json")

	// 无桌面标记 → 403，且不落盘。
	code, body := lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("desk-1")}, nil)
	if code != http.StatusForbidden {
		t.Fatalf("非桌面新增应 403，实际 %d %v", code, body)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatalf("被拒的新增不该落盘：%v", err)
	}

	// 带桌面标记但 capability 错 → 403。
	code, body = lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("desk-1")}, map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: strings.Repeat("00", 32),
	})
	if code != http.StatusForbidden {
		t.Fatalf("错误 capability 应 403，实际 %d %v", code, body)
	}

	// 非本机来源（即使桌面标记 + 正确 capability）→ 403。
	code, body = lmAdminDoFrom(t, s, false, http.MethodPost, lmAdminModelsPath,
		map[string]any{"model": lmAdminManifest("desk-1")}, lmAdminDesktopHeaders(s), "192.0.2.7:5000")
	if code != http.StatusForbidden {
		t.Fatalf("非本机来源应 403，实际 %d %v", code, body)
	}

	// 删除同样需要桌面端：非桌面 DELETE 不生效。
	lmAdminWriteManifest(t, dir, "desk-keep")
	keepPath := filepath.Join(dir, "desk-keep.json")
	code, body = lmAdminDelete(t, s, map[string]any{"id": "desk-keep"}, nil)
	if code != http.StatusForbidden {
		t.Fatalf("非桌面删除应 403，实际 %d %v", code, body)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("非桌面删除不该生效：%v", err)
	}
}

// TestLocalModelsAdminPathSafety 覆盖 id 路径安全：非法 id 一律 400，
// 且不会在清单目录外/内留下任何文件（防穿越）。
func TestLocalModelsAdminPathSafety(t *testing.T) {
	dir := lmAdminTestEnv(t)
	s := newTestServer(t, freeState(), goodProbe())
	headers := lmAdminDesktopHeaders(s)

	badIDs := []string{
		"", "   ", ".", "..", "../evil", `..\evil`, "a/b", `a\b`,
		"/etc/passwd", `C:\temp\evil`, "con", "NUL", "a..b", "x.",
		strings.Repeat("a", localModelAdminIDMaxLen+1),
	}
	for _, id := range badIDs {
		t.Run(fmt.Sprintf("id=%q", id), func(t *testing.T) {
			code, body := lmAdminPost(t, s, map[string]any{"model": lmAdminManifest(id)}, headers)
			if code != http.StatusBadRequest {
				t.Fatalf("非法 id 新增应 400，实际 id=%q code=%d body=%v", id, code, body)
			}
			code, body = lmAdminDelete(t, s, map[string]any{"id": id}, headers)
			if code != http.StatusBadRequest {
				t.Fatalf("非法 id 删除应 400，实际 id=%q code=%d body=%v", id, code, body)
			}
		})
	}

	// 目录外不该出现被穿越写出的文件；目录内也不该有残留。
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "evil.json")); len(matches) != 0 {
		t.Fatalf("清单目录外出现了文件（路径穿越）：%v", matches)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(matches) != 0 {
		t.Fatalf("非法 id 不该在清单目录留下文件：%v", matches)
	}

	// 合法 id 仍然能写（证明拒绝的是 id 形态，不是整个接口坏掉）。
	code, body := lmAdminPost(t, s, map[string]any{"model": lmAdminManifest("qwen4-262k")}, headers)
	if code != http.StatusOK {
		t.Fatalf("合法 id 应能新增，实际 %d %v", code, body)
	}
}

// TestLocalModelsAdminReload 覆盖 reload：只读校验目录、每次重读（无缓存）、
// 坏清单 503、非本机 403、非 POST 405。
func TestLocalModelsAdminReload(t *testing.T) {
	dir := lmAdminTestEnv(t)
	s := newTestServer(t, freeState(), goodProbe())
	headers := lmAdminDesktopHeaders(s)

	// 空目录可以正常加载。
	code, body := lmAdminReload(t, s, headers)
	if code != http.StatusOK || body["ok"] != true || body["models"] != float64(0) {
		t.Fatalf("空目录 reload 应 200 且 0 个模型，实际 %d %v", code, body)
	}
	if body["dir"] != dir {
		t.Fatalf("reload 应回报清单目录 %q，实际 %v", dir, body["dir"])
	}

	// 写完一条清单后再 reload 能看到（证明每次请求重读、无进程内缓存）。
	lmAdminWriteManifest(t, dir, "reload-model")
	code, body = lmAdminReload(t, s, headers)
	if code != http.StatusOK || body["models"] != float64(1) {
		t.Fatalf("reload 后应有 1 个模型，实际 %d %v", code, body)
	}
	ids, _ := body["ids"].([]any)
	if len(ids) != 1 || ids[0] != "reload-model" {
		t.Fatalf("reload ids 不对：%v", body["ids"])
	}

	// 坏清单 → 503 catalog_unavailable（在 reload 这里就暴露，而不是等下一条请求）。
	brokenPath := filepath.Join(dir, "broken.json")
	lmAdminWriteRaw(t, brokenPath, `{"id":"broken","displayName":"x","backend":"b","class":"huge"}`)
	code, body = lmAdminReload(t, s, headers)
	if code != http.StatusServiceUnavailable || body["error"] != "catalog_unavailable" {
		t.Fatalf("坏清单 reload 应 503 catalog_unavailable，实际 %d %v", code, body)
	}

	// 非 POST → 405。
	code, body = lmAdminDo(t, s, true, http.MethodGet, lmAdminReloadPath, nil, headers)
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("GET reload 应 405，实际 %d %v", code, body)
	}

	// 非本机来源 → 403（先删掉坏清单，确保 403 不是被 catalog 错误掩盖）。
	if err := os.Remove(brokenPath); err != nil {
		t.Fatalf("清理坏清单失败：%v", err)
	}
	code, body = lmAdminDoFrom(t, s, true, http.MethodPost, lmAdminReloadPath, nil, headers, "192.0.2.7:5000")
	if code != http.StatusForbidden {
		t.Fatalf("非本机 reload 应 403，实际 %d %v", code, body)
	}
}
