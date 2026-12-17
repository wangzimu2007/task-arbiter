package api

// T50 备份加密 API 端到端测试。
//
// 覆盖：默认加密（机器密钥）、设置关闭→明文、口令加密（创建/恢复/错误提示）、
// 机器密钥缺失的明确错误、旧明文备份兼容、encrypted 字段真值、口令不进审计、
// /api/state 不泄漏密钥材料、加密导出物可解密。

import (
	"archive/zip"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
)

// stateSettings 从 /api/state 取 settings 子对象。
func stateSettingsT50(t *testing.T, s *Server) map[string]any {
	t.Helper()
	code, state := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("读 /api/state 失败：%d", code)
	}
	settings, ok := state["settings"].(map[string]any)
	if !ok {
		t.Fatalf("/api/state 缺 settings：%v", state)
	}
	return settings
}

// stateBackupAuto 从 /api/state 取 backupAuto 子对象。
func stateBackupAutoT50(t *testing.T, s *Server) map[string]any {
	t.Helper()
	code, state := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("读 /api/state 失败：%d", code)
	}
	ba, ok := state["backupAuto"].(map[string]any)
	if !ok {
		t.Fatalf("/api/state 缺 backupAuto：%v", state)
	}
	return ba
}

// latestBackupEventDetail 返回最近一条指定 kind 的审计 detail（没有则空串）。
func latestBackupEventDetail(t *testing.T, s *Server, kind string) string {
	t.Helper()
	events, err := s.Store.RecentEvents(200)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	for _, e := range events {
		if e.Kind == kind {
			return e.Detail
		}
	}
	return ""
}

// TestBackupEncryptedDefaultAndStateExposure：默认加密 + 设置开关 + state 暴露生效值。
func TestBackupEncryptedDefaultAndStateExposure(t *testing.T) {
	s, _ := newBackupServer(t)

	// 1) 默认：state.settings.backupEncrypted=true（生效值，不是省略）。
	if got := stateSettingsT50(t, s)["backupEncrypted"]; got != true {
		t.Fatalf("默认 settings.backupEncrypted 应为 true：%v", stateSettingsT50(t, s))
	}
	// backupAuto.encrypted 也应反映默认策略。
	if got := stateBackupAutoT50(t, s)["encrypted"]; got != true {
		t.Fatalf("默认 backupAuto.encrypted 应为 true：%v", stateBackupAutoT50(t, s))
	}

	// 2) 关闭：立即生效、不需要重启，state 回读 false。
	code, resp := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false})
	if code != http.StatusOK {
		t.Fatalf("关闭备份加密失败：%d %v", code, resp)
	}
	if resp["restartRequired"] != false {
		t.Fatalf("备份加密开关不需要重启：%v", resp)
	}
	// POST /api/settings 的响应 settings 与 /api/state 用同一脱敏/生效值逻辑。
	if saved := settingsMap(t, resp)["backupEncrypted"]; saved != false {
		t.Fatalf("设置响应应回读 backupEncrypted=false：%v", resp)
	}
	if got := stateSettingsT50(t, s)["backupEncrypted"]; got != false {
		t.Fatalf("关闭后 /api/state 应为 false：%v", stateSettingsT50(t, s))
	}
	if got := stateBackupAutoT50(t, s)["encrypted"]; got != false {
		t.Fatalf("关闭后 backupAuto.encrypted 应为 false：%v", stateBackupAutoT50(t, s))
	}

	// 3) 再打开：显式 true 也立即生效。
	if code, resp := post(t, s, "/api/settings", map[string]any{"backupEncrypted": true}); code != http.StatusOK {
		t.Fatalf("重新打开备份加密失败：%d %v", code, resp)
	}
	if got := stateSettingsT50(t, s)["backupEncrypted"]; got != true {
		t.Fatalf("重新打开后 /api/state 应为 true：%v", stateSettingsT50(t, s))
	}
}

// TestEncryptedBackupRestoreAndTruth：默认加密备份 → 恢复成功；各层 encrypted 真值；
// state 不泄漏密钥材料；审计只记 encrypted 不记密钥。
func TestEncryptedBackupRestoreAndTruth(t *testing.T) {
	s, db := newBackupServer(t)

	code, made := post(t, s, "/api/backup", nil)
	if code != http.StatusOK || made["ok"] != true {
		t.Fatalf("默认加密备份失败：%d %v", code, made)
	}
	name, _ := made["name"].(string)
	if made["encrypted"] != true {
		t.Fatalf("默认备份响应 encrypted 应为 true：%v", made)
	}
	path, _ := made["path"].(string)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读备份文件失败：%v", err)
	}
	if len(raw) < 4 || string(raw[:4]) != "ABK1" {
		t.Fatalf("默认加密备份应是 ABK1 封装：%q", raw[:minInt(4, len(raw))])
	}

	// 机器密钥文件生成在数据目录根（不在 backups 里），T67 起落盘为 DPAPI 封装文本，
	// 解封后才是 32 字节密钥；密钥材料不得出现在 /api/state。
	keyPath := filepath.Join(s.DataDir, backup.MachineKeyFileName)
	keyRaw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("机器密钥文件未生成：%v", err)
	}
	key, err := backup.LoadMachineKey(s.DataDir)
	if err != nil {
		t.Fatalf("解封机器密钥失败：%v", err)
	}
	if len(key) != backup.MachineKeyLen {
		t.Fatalf("机器密钥解封后长度应为 %d：%d", backup.MachineKeyLen, len(key))
	}
	if strings.Contains(string(keyRaw), string(key)) {
		t.Fatalf("机器密钥文件里出现了明文密钥材料")
	}
	_, stateRaw := rawLocalGet(t, s, "/api/state")
	for _, secret := range []string{hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key)} {
		if strings.Contains(stateRaw, secret) {
			t.Fatalf("/api/state 泄露了机器密钥")
		}
	}

	// 列表 encrypted 真值。
	code, list := getDesktop(t, s, "/api/backups")
	if code != http.StatusOK {
		t.Fatalf("读备份列表失败：%d", code)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有一条备份：%v", list)
	}
	if item := items[0].(map[string]any); item["encrypted"] != true {
		t.Fatalf("列表项 encrypted 应为 true：%v", item)
	}

	// 审计：backup_created 明细含 encrypted=true，且不含密钥材料。
	detail := latestBackupEventDetail(t, s, "backup_created")
	if !strings.Contains(detail, `"encrypted":true`) {
		t.Fatalf("backup_created 审计应记录 encrypted=true：%s", detail)
	}
	if strings.Contains(detail, hex.EncodeToString(keyRaw)) {
		t.Fatalf("审计泄漏机器密钥：%s", detail)
	}

	// 快照后改数据 → 恢复（机器密钥自动解密）→ 数据回到快照。
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Tasks[0].Title = "加密备份后改动"
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	code, restored := post(t, s, "/api/restore", map[string]any{"name": name})
	if code != http.StatusOK || restored["ok"] != true {
		t.Fatalf("恢复加密备份失败：%d %v", code, restored)
	}
	_, state := getDesktop(t, s, "/api/state")
	tasks, _ := state["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["title"] != "恢复前任务" {
		t.Fatalf("恢复后数据不对：%v", tasks)
	}
	// 恢复前自动备份也应是加密的（跟随当前设置）。
	preName, _ := restored["preRestoreBackup"].(string)
	preRaw, err := os.ReadFile(filepath.Join(s.DataDir, backup.BackupDirName, preName))
	if err != nil {
		t.Fatalf("读 pre-restore 失败：%v", err)
	}
	if !(len(preRaw) >= 4 && string(preRaw[:4]) == "ABK1") {
		t.Fatalf("pre-restore 自动备份也应加密：%s", preName)
	}
}

// TestBackupEncryptionOffPlaintextAndRestore：关闭加密 → 明文快照，且可恢复。
func TestBackupEncryptionOffPlaintextAndRestore(t *testing.T) {
	s, db := newBackupServer(t)
	if code, resp := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false}); code != http.StatusOK {
		t.Fatalf("关闭备份加密失败：%d %v", code, resp)
	}
	code, made := post(t, s, "/api/backup", nil)
	if code != http.StatusOK {
		t.Fatalf("明文备份失败：%d %v", code, made)
	}
	if made["encrypted"] != false {
		t.Fatalf("关闭加密后 encrypted 应为 false：%v", made)
	}
	path, _ := made["path"].(string)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "SQLite format 3\x00") {
		t.Fatalf("关闭加密后快照应是明文 SQLite：%q", raw[:16])
	}
	// 不应为「关掉的开关」生成机器密钥。
	if _, statErr := os.Stat(filepath.Join(s.DataDir, backup.MachineKeyFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("关闭加密时不应生成机器密钥：%v", statErr)
	}
	// 恢复仍可用。
	st, _ := db.Load()
	st.Tasks[0].Title = "明文备份后改动"
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	if code, restored := post(t, s, "/api/restore", map[string]any{"name": made["name"]}); code != http.StatusOK {
		t.Fatalf("恢复明文备份失败：%d %v", code, restored)
	}
	_, state := getDesktop(t, s, "/api/state")
	tasks, _ := state["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["title"] != "恢复前任务" {
		t.Fatalf("恢复明文备份后数据不对：%v", tasks)
	}
}

// TestPassphraseBackupRestoreAPI：口令加密创建/恢复、错口令与缺口令的明确错误、
// 口令绝不进审计。
func TestPassphraseBackupRestoreAPI(t *testing.T) {
	const passphrase = "跨机恢复口令-2026"
	s, db := newBackupServer(t)

	// 太短的口令直接 400（不落盘、不建备份）。
	if code, body := post(t, s, "/api/backup", map[string]any{"passphrase": "short"}); code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("短口令应 400 invalid_param：%d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.DataDir, backup.BackupDirName)); !os.IsNotExist(err) {
		// 目录可能被创建但不应有备份文件；这里只要求没有 .db 文件。
		entries, _ := os.ReadDir(filepath.Join(s.DataDir, backup.BackupDirName))
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".db") {
				t.Fatalf("短口令不应产生备份文件：%s", e.Name())
			}
		}
	}

	code, made := post(t, s, "/api/backup", map[string]any{"passphrase": passphrase})
	if code != http.StatusOK || made["encrypted"] != true {
		t.Fatalf("口令加密备份失败：%d %v", code, made)
	}
	name, _ := made["name"].(string)

	// 审计里不得出现口令原文。
	events, err := db.RecentEvents(50)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(e.Detail, passphrase) {
			t.Fatalf("审计事件泄露了口令：%s", e.Detail)
		}
	}

	// 改数据，制造「需要恢复」的场景。
	st, _ := db.Load()
	st.Tasks[0].Title = "口令备份后改动"
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}

	// 1) 不带口令 → 400 invalid_param，提示需要 passphrase；主库不变。
	code, body := post(t, s, "/api/restore", map[string]any{"name": name})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("缺口令应 400 invalid_param：%d %v", code, body)
	}
	if msg, _ := body["detail"].(string); !strings.Contains(msg, "口令") && !strings.Contains(msg, "passphrase") {
		t.Fatalf("缺口令错误应给出可操作提示：%v", body)
	}
	if got, _ := db.Load(); got.Tasks[0].Title != "口令备份后改动" {
		t.Fatalf("缺口令失败不应修改主库：%+v", got.Tasks[0].Title)
	}

	// 2) 错口令 → 400 invalid_param（不泄露口令/密钥），主库仍不变。
	const wrong = "错误口令-000000"
	code, body = post(t, s, "/api/restore", map[string]any{"name": name, "passphrase": wrong})
	if code != http.StatusBadRequest || body["error"] != "invalid_param" {
		t.Fatalf("错口令应 400 invalid_param：%d %v", code, body)
	}
	if raw, _ := bodyJSON(t, body); strings.Contains(raw, wrong) || strings.Contains(raw, passphrase) {
		t.Fatalf("错误响应泄露口令：%s", raw)
	}
	if got, _ := db.Load(); got.Tasks[0].Title != "口令备份后改动" {
		t.Fatalf("错口令失败不应修改主库：%+v", got.Tasks[0].Title)
	}

	// 3) 对的口令 → 恢复成功。
	code, restored := post(t, s, "/api/restore", map[string]any{"name": name, "passphrase": passphrase})
	if code != http.StatusOK || restored["ok"] != true {
		t.Fatalf("口令恢复失败：%d %v", code, restored)
	}
	_, state := getDesktop(t, s, "/api/state")
	tasks, _ := state["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["title"] != "恢复前任务" {
		t.Fatalf("口令恢复后数据不对：%v", tasks)
	}
}

// TestRestoreMachineKeyMissingAPI：机器密钥被删 → 500 明确错误、主库不变、无半成品。
func TestRestoreMachineKeyMissingAPI(t *testing.T) {
	s, db := newBackupServer(t)
	code, made := post(t, s, "/api/backup", nil)
	if code != http.StatusOK {
		t.Fatalf("加密备份失败：%d %v", code, made)
	}
	name, _ := made["name"].(string)
	st, _ := db.Load()
	st.Tasks[0].Title = "密钥丢失后"
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	_, before := getDesktop(t, s, "/api/backups")
	beforeItems, _ := before["items"].([]any)

	if err := os.Remove(filepath.Join(s.DataDir, backup.MachineKeyFileName)); err != nil {
		t.Fatalf("删除机器密钥失败：%v", err)
	}
	code, body := post(t, s, "/api/restore", map[string]any{"name": name})
	if code != http.StatusInternalServerError || body["error"] != "restore_failed" {
		t.Fatalf("密钥缺失应 500 restore_failed：%d %v", code, body)
	}
	if msg, _ := body["detail"].(string); !strings.Contains(msg, "密钥") {
		t.Fatalf("错误应说明密钥问题：%v", body)
	}
	// 主库没变。
	if got, _ := db.Load(); got.Tasks[0].Title != "密钥丢失后" {
		t.Fatalf("密钥缺失失败不应修改主库：%+v", got.Tasks[0].Title)
	}
	// 没生成 pre-restore（列表数量不变）。
	_, after := getDesktop(t, s, "/api/backups")
	afterItems, _ := after["items"].([]any)
	if len(afterItems) != len(beforeItems) {
		t.Fatalf("失败恢复不应新增备份：before=%d after=%d", len(beforeItems), len(afterItems))
	}
	// 恢复路径不应自动重建机器密钥。
	if _, statErr := os.Stat(filepath.Join(s.DataDir, backup.MachineKeyFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("不应自动重建机器密钥：%v", statErr)
	}
}

// TestLegacyPlaintextBackupRestoreAPI：先关加密做明文备份 → 再开加密 → 明文备份仍可恢复。
func TestLegacyPlaintextBackupRestoreAPI(t *testing.T) {
	s, db := newBackupServer(t)
	if code, resp := post(t, s, "/api/settings", map[string]any{"backupEncrypted": false}); code != http.StatusOK {
		t.Fatalf("关闭备份加密失败：%d %v", code, resp)
	}
	code, made := post(t, s, "/api/backup", nil)
	if code != http.StatusOK || made["encrypted"] != false {
		t.Fatalf("明文备份失败：%d %v", code, made)
	}
	// 再打开加密：模拟「升级到 T50 之后恢复旧明文备份」。
	if code, resp := post(t, s, "/api/settings", map[string]any{"backupEncrypted": true}); code != http.StatusOK {
		t.Fatalf("重新打开备份加密失败：%d %v", code, resp)
	}
	st, _ := db.Load()
	st.Tasks[0].Title = "升级后改动"
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	code, restored := post(t, s, "/api/restore", map[string]any{"name": made["name"]})
	if code != http.StatusOK || restored["ok"] != true {
		t.Fatalf("T50 下恢复旧明文备份失败：%d %v", code, restored)
	}
	_, state := getDesktop(t, s, "/api/state")
	tasks, _ := state["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["title"] != "恢复前任务" {
		t.Fatalf("恢复旧明文备份后数据不对：%v", tasks)
	}
	// 恢复前自动备份跟随当前设置：加密。
	preName, _ := restored["preRestoreBackup"].(string)
	preRaw, err := os.ReadFile(filepath.Join(s.DataDir, backup.BackupDirName, preName))
	if err != nil {
		t.Fatal(err)
	}
	if !(len(preRaw) >= 4 && string(preRaw[:4]) == "ABK1") {
		t.Fatalf("恢复前自动备份应加密：%s", preName)
	}
}

// TestExportEncryptedAPIRoundTrip：默认/口令导出加密，解密后都是含 4 条目的合法 zip。
func TestExportEncryptedAPIRoundTrip(t *testing.T) {
	s, _ := newBackupServer(t)
	code, body := post(t, s, "/api/export", nil)
	if code != http.StatusOK {
		t.Fatalf("默认导出失败：%d %v", code, body)
	}
	if body["encrypted"] != true {
		t.Fatalf("默认导出 encrypted 应为 true：%v", body)
	}
	exportPath, _ := body["path"].(string)
	if !isABK1File(t, exportPath) {
		t.Fatalf("默认导出物应是 ABK1：%s", exportPath)
	}
	// 用数据目录里的机器密钥解密 → 合法 zip（4 条目）。
	key, err := backup.LoadMachineKey(s.DataDir)
	if err != nil {
		t.Fatalf("读机器密钥失败：%v", err)
	}
	plainZip := filepath.Join(t.TempDir(), "export.zip")
	if _, err := backup.DecryptFile(plainZip, exportPath, key, nil); err != nil {
		t.Fatalf("解密导出物失败：%v", err)
	}
	assertZipHasFourEntries(t, plainZip)

	// 口令导出 → passphrase 模式，可用口令解密。
	const passphrase = "导出到别的机器-2026"
	code, body = post(t, s, "/api/export", map[string]any{"passphrase": passphrase})
	if code != http.StatusOK || body["encrypted"] != true {
		t.Fatalf("口令导出失败：%d %v", code, body)
	}
	passPath, _ := body["path"].(string)
	header, err := backup.ReadHeader(passPath)
	if err != nil || header.KeyMode != backup.KeyModePassphrase {
		t.Fatalf("口令导出应为 passphrase 模式：%+v err=%v", header, err)
	}
	plainPass := filepath.Join(t.TempDir(), "pass.zip")
	if _, err := backup.DecryptFile(plainPass, passPath, nil, []byte(passphrase)); err != nil {
		t.Fatalf("口令解密导出物失败：%v", err)
	}
	assertZipHasFourEntries(t, plainPass)
}

// isABK1File 判断文件开头是否 ABK1 加密头。
func isABK1File(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件失败：%v", err)
	}
	return len(raw) >= 4 && string(raw[:4]) == "ABK1"
}

// assertZipHasFourEntries 断言文件是合法 zip 且含固定 4 个条目。
func assertZipHasFourEntries(t *testing.T, path string) {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("解密后的导出物应是合法 zip：%v", err)
	}
	defer zr.Close()
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"arbiter.db", "settings.json", "calendar.json", "events.json"} {
		if !names[want] {
			t.Fatalf("zip 缺条目 %s：%v", want, names)
		}
	}
}

// bodyJSON 把响应 body 序列化成字符串（断言不泄露敏感值时用）。
func bodyJSON(t *testing.T, body map[string]any) (string, error) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("序列化响应失败：%v", err)
	}
	return string(b), nil
}

// minInt 是测试用的小工具（Go 内建 min 的显式包装，避免和包内同名符号冲突）。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
