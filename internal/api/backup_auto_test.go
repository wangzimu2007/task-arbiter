package api

// T59：自动备份调度测试。
//
// 覆盖验收要求：
//   - 注入时钟触发一次备份（不依赖真实 ticker/时间）；
//   - 间隔内不重复拍、跨间隔才拍、保留策略一致（只留 N 份）；
//   - 失败写审计 + T58 通知（backup_failed），且 /api/state.backupAuto 暴露上次结果；
//   - 定时关闭（backupIntervalHours=0）时只跳过、不报错。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// backupAutoState 从 /api/state 取 backupAuto 子对象并断言存在。
func backupAutoState(t *testing.T, s *Server) map[string]any {
	t.Helper()
	code, state := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("读 state 失败：%d %v", code, state)
	}
	raw, ok := state["backupAuto"].(map[string]any)
	if !ok {
		t.Fatalf("state 缺 backupAuto 字段：%v", state)
	}
	return raw
}

// hasAuditKind 判断 events 表里是否有指定 kind。
func hasAuditKind(t *testing.T, s *Server, kind string) bool {
	t.Helper()
	evs, err := s.Store.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	for _, e := range evs {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

// listBackups 通过 API 读备份列表（只取 name 便于断言数量）。
func listBackups(t *testing.T, s *Server) []map[string]any {
	t.Helper()
	code, out := doAPI(t, s, http.MethodGet, "/api/backups", nil, true)
	if code != 200 {
		t.Fatalf("读备份列表失败：%d %v", code, out)
	}
	raw, _ := out["items"].([]any)
	list := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		if m, ok := it.(map[string]any); ok {
			list = append(list, m)
		}
	}
	return list
}

// TestBackupAutoInjectedClockAndRetention：注入时钟驱动，保留策略一致，state 暴露事实。
func TestBackupAutoInjectedClockAndRetention(t *testing.T) {
	s, _, clock := newNotifyEventServer(t, freeState(), goodProbe())
	keep := 1
	if err := s.Store.UpdateAlways(func(st *core.State) {
		st.Settings.BackupRetention = &keep
	}); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}

	// 1) 首次检查：到点（目录里没有快照）→ 立即拍一份。
	res := s.RunBackupAutoOnce()
	if !res.OK || !res.Created || res.Name == "" {
		t.Fatalf("首次自动备份应成功创建：%+v", res)
	}
	if !res.Encrypted {
		t.Fatalf("T50 起默认备份应加密：%+v", res)
	}
	// state 暴露：策略 + 上次结果 + 最新快照。
	ba := backupAutoState(t, s)
	if ba["enabled"] != true || ba["intervalHours"] != float64(24) || ba["retention"] != float64(1) {
		t.Fatalf("backupAuto 策略字段不对：%v", ba)
	}
	if ba["lastRunOK"] != true || ba["lastRunCreated"] != true || ba["lastRunAt"] == nil {
		t.Fatalf("backupAuto 应暴露上次运行结果：%v", ba)
	}
	if name, _ := ba["latestBackupName"].(string); name != res.Name || ba["latestBackupAt"] == nil {
		t.Fatalf("backupAuto 应暴露最新快照：%v（期望 %s）", ba, res.Name)
	}
	if ba["encrypted"] != true {
		t.Fatalf("backupAuto.encrypted 应反映默认加密策略 true：%v", ba)
	}

	// 2) 同一时钟再检查：未到间隔 → 跳过（OK=true, Skipped=true），不产生第二份。
	before := len(listBackups(t, s))
	res = s.RunBackupAutoOnce()
	if !res.OK || !res.Skipped || res.Created {
		t.Fatalf("未到间隔应跳过：%+v", res)
	}
	if after := len(listBackups(t, s)); after != before {
		t.Fatalf("间隔内不应新增备份：before=%d after=%d", before, after)
	}

	// 3) 拨快 24h 再检查 → 新增一份；保留 1 份 → 旧的被滚掉。
	clock.Advance(24 * time.Hour)
	res = s.RunBackupAutoOnce()
	if !res.OK || !res.Created {
		t.Fatalf("跨间隔应再次拍快照：%+v", res)
	}
	clock.Advance(24 * time.Hour)
	res = s.RunBackupAutoOnce()
	if !res.OK || !res.Created {
		t.Fatalf("第二个间隔后应再拍一份：%+v", res)
	}
	if got := listBackups(t, s); len(got) != 1 {
		t.Fatalf("保留策略 1 份应只剩 1 份，got %d（%v）", len(got), got)
	}
	if !hasAuditKind(t, s, "backup_auto_created") {
		t.Fatalf("成功的自动备份应写审计 backup_auto_created")
	}

	// 4) 备份目录不可用 → 失败可观测：Result.OK=false + 审计 + T58 critical 通知。
	dir := filepath.Dir(s.Store.Path())
	if err := os.RemoveAll(filepath.Join(dir, "backups")); err != nil {
		t.Fatalf("清理备份目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backups"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("构造失败场景失败：%v", err)
	}
	fail := s.RunBackupAutoOnce()
	if fail.OK || fail.Error == "" {
		t.Fatalf("备份目录不可用应失败并可观测：%+v", fail)
	}
	if !hasAuditKind(t, s, "backup_auto_failed") {
		t.Fatalf("自动备份失败应写审计 backup_auto_failed")
	}
	assertDelivery(t, s, "backup_failed", "critical", "sent")
	ba = backupAutoState(t, s)
	if ba["lastRunOK"] != false || ba["lastError"] == nil {
		t.Fatalf("失败后 state 应暴露 lastRunOK=false + lastError：%v", ba)
	}
}

// TestBackupAutoDisabledInterval：backupIntervalHours=0 → 关闭定时快照，只跳过不报错。
func TestBackupAutoDisabledInterval(t *testing.T) {
	s, _, _ := newNotifyEventServer(t, freeState(), goodProbe())
	zero := 0
	if err := s.Store.UpdateAlways(func(st *core.State) {
		st.Settings.BackupIntervalHours = &zero
	}); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}
	res := s.RunBackupAutoOnce()
	if !res.OK || !res.Skipped || res.Created {
		t.Fatalf("关闭定时快照时应只跳过：%+v", res)
	}
	ba := backupAutoState(t, s)
	if ba["enabled"] != false {
		t.Fatalf("关闭后 backupAuto.enabled 应为 false：%v", ba)
	}
}

// TestBackupAutoFailureRedactsLocalPaths 钉住复审安全项：
// 备份错误文本里的本机绝对路径在 state / 通知正文 / 审计 detail 三处出口都必须
// 被替换成 <path>，不能把主机目录结构泄露给 LAN 只读档或通知接收方。
func TestBackupAutoFailureRedactsLocalPaths(t *testing.T) {
	s, ep, _ := newNotifyEventServer(t, freeState(), goodProbe())
	dir := filepath.Dir(s.Store.Path())
	// 让 backups 变成普通文件，触发一条必然带绝对路径的 IO 错误。
	if err := os.WriteFile(filepath.Join(dir, "backups"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("构造失败场景失败：%v", err)
	}
	fail := s.RunBackupAutoOnce()
	if fail.OK || fail.Error == "" {
		t.Fatalf("备份应失败并可观测：%+v", fail)
	}
	if !strings.Contains(fail.Error, dir) {
		t.Fatalf("前置条件不成立：原始错误里应含数据目录绝对路径 %q，got %q", dir, fail.Error)
	}

	// 1) /api/state.backupAuto.lastError
	ba := backupAutoState(t, s)
	lastErr, _ := ba["lastError"].(string)
	if lastErr == "" || strings.Contains(lastErr, dir) || !strings.Contains(lastErr, "<path>") {
		t.Fatalf("state.lastError 应脱敏成 <path> 且不含本机路径：%q（本机路径 %q）", lastErr, dir)
	}

	// 2) 通知正文（webhook 假服务收到的 JSON body）
	notifyBody := decodeNotifyBody(t, ep)
	if strings.Contains(notifyBody, dir) || !strings.Contains(notifyBody, "<path>") {
		t.Fatalf("通知正文应脱敏成 <path> 且不含本机路径：%q（本机路径 %q）", notifyBody, dir)
	}

	// 3) 审计 detail
	evs, err := s.Store.RecentEvents(50)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	found := false
	for _, e := range evs {
		if e.Kind != "backup_auto_failed" {
			continue
		}
		found = true
		var detail map[string]any
		if err := json.Unmarshal([]byte(e.Detail), &detail); err != nil {
			t.Fatalf("审计 detail 不是合法 JSON：%v（%s）", err, e.Detail)
		}
		errText, _ := detail["error"].(string)
		if strings.Contains(errText, dir) || !strings.Contains(errText, "<path>") {
			t.Fatalf("审计 detail.error 应脱敏成 <path> 且不含本机路径：%q（本机路径 %q）", errText, dir)
		}
	}
	if !found {
		t.Fatalf("应写入 backup_auto_failed 审计事件")
	}
}

// decodeNotifyBody 从假 webhook 收到的 JSON 请求体里取出 body 字段（解码后的明文）。
func decodeNotifyBody(t *testing.T, ep *fakeNotifyEndpoint) string {
	t.Helper()
	ep.mu.Lock()
	raw := append([]byte(nil), ep.body...)
	ep.mu.Unlock()
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return string(raw)
	}
	if body, ok := payload["body"].(string); ok {
		return body
	}
	return string(raw)
}

// TestBackupAPIsExposeEncryptedTruth：手动备份/列表/导出接口的 encrypted 是**真值**
// （T50：默认加密 → true；设置关闭 → false）。
func TestBackupAPIsExposeEncryptedTruth(t *testing.T) {
	s, _, _ := newNotifyEventServer(t, freeState(), goodProbe())
	code, out := doAPI(t, s, http.MethodPost, "/api/backup", nil, true)
	if code != 200 {
		t.Fatalf("手动备份失败：%d %v", code, out)
	}
	if out["encrypted"] != true {
		t.Fatalf("T50 起默认手动备份应 encrypted=true：%v", out)
	}
	code, list := doAPI(t, s, http.MethodGet, "/api/backups", nil, true)
	if code != 200 {
		t.Fatalf("备份列表失败：%d %v", code, list)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有一条备份：%v", list)
	}
	if item := items[0].(map[string]any); item["encrypted"] != true {
		t.Fatalf("列表项应带 encrypted=true：%v", item)
	}

	// 关闭加密后再备份 → 响应与列表都应是明文 false。
	code, resp := doAPI(t, s, http.MethodPost, "/api/settings", map[string]any{"backupEncrypted": false}, true)
	if code != 200 {
		t.Fatalf("关闭备份加密失败：%d %v", code, resp)
	}
	code, out = doAPI(t, s, http.MethodPost, "/api/backup", nil, true)
	if code != 200 {
		t.Fatalf("关闭加密后手动备份失败：%d %v", code, out)
	}
	if out["encrypted"] != false {
		t.Fatalf("设置关闭后手动备份应 encrypted=false：%v", out)
	}
	code, list = doAPI(t, s, http.MethodGet, "/api/backups", nil, true)
	if code != 200 {
		t.Fatalf("备份列表失败：%d %v", code, list)
	}
	items, _ = list["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("应有两份备份：%v", list)
	}
	// 同秒备份的文件名排序（`-2` 后缀 vs `.db`）是既有行为，不依赖顺序：
	// 只断言 listing 里真值混合正确（一份加密、一份明文）。
	encryptedCount := 0
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["encrypted"] == true {
			encryptedCount++
		} else if item["encrypted"] != false {
			t.Fatalf("列表项 encrypted 应是布尔真值：%v", item)
		}
	}
	if encryptedCount != 1 {
		t.Fatalf("关闭加密后应恰好一份加密列表项，实际 %d：%v", encryptedCount, items)
	}
}
