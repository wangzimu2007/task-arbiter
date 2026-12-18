package admin

// 备份与恢复（T32）：POST /api/backup、GET /api/backups、POST /api/restore、
// POST /api/export。业务实现在 internal/backup（文件布局 + 保留策略 + zip 导出），
// 本文件只做 HTTP 形状、参数校验、审计事件与错误语义。
//
// 访问控制：这四条都挂在全局 AccessMiddleware 后面，**不加入 readonlyPostPaths**。
// 只读档（默认档）下本机 AI 代理/脚本调 backup/restore/export 会被 403 read_only；
// 桌面端带 X-Arbiter-Client: desktop 豁免（用户自己的界面照常可用）。
// 理由：恢复会覆盖整库、导出会把全量数据写到磁盘 —— 属于典型危险操作，
// 不该让"只读"模式下的代理顺手做掉。
//
// T52 复审修复：备份/恢复/导出再加一层 handler 级「仅本机」闸（RequireLoopback）。
// 它们写的是**主机磁盘**、覆盖的是**本机整库**，局域网设备（含 lan-write 档拿到
// 令牌的设备）没有合法用途；此前 lan-write 下 backup/export 直接 200、restore
// 能进到 handler，与 docs/LAN-ACCESS.md §2.1「lan-write 拿不到主机控制权」不符。
// 本机桌面端/脚本（回环）行为完全不变。

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// backupManager 返回共享的备份管理器（T59：与自动备份调度共用同一实例，
// 这样手动备份/自动备份看到同一份数据目录、注入时钟与「上次结果」）。
func (s *Server) backupManager() *backup.Manager {
	return s.BackupManager()
}

// backupActor 标记事件是谁触发的：桌面端 / 本机 HTTP 客户端。
// 判定统一在 actorOfRequest（与设置 / 审计查询同一套语义）。
func backupActor(r *http.Request) string { return actorOfRequest(r) }

// 口令加密（T50）的长度约束：太短容易被暴力破解（PBKDF2 200k 也救不了弱口令）。
// 上限防止超长请求体拖慢 KDF；按字节算（UTF-8 中文口令同样可用）。
const (
	minBackupPassphraseRunes = 8
	maxBackupPassphraseBytes = 1024
)

// resolveBackupPassphrase 校验请求里的可选口令（加密备份用）。
//
// 返回 (passphrase, ok)；ok=false 表示已经写过 400 响应，调用方直接 return。
// 口令只用于本次加密/解密，绝不写日志/审计/state，也不回显。
func resolveBackupPassphrase(w http.ResponseWriter, passphrase string) (string, bool) {
	if strings.TrimSpace(passphrase) == "" {
		return "", true // 没给口令 = 按设置（默认机器密钥加密）
	}
	if utf8.RuneCountInString(passphrase) < minBackupPassphraseRunes {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			"passphrase 至少 8 个字符（建议 12 位以上，含中文也可）"))
		return "", false
	}
	if len(passphrase) > maxBackupPassphraseBytes {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			"passphrase 过长（最多 1024 字节）"))
		return "", false
	}
	return passphrase, true
}

// recordBackupEvent 写一条审计事件；失败只记日志（备份本身已经成功，不能因为审计
// 写不进去就把 200 变成 500）。
func (s *Server) recordBackupEvent(kind, actor string, detail map[string]any, req ...*http.Request) {
	if len(req) > 0 && req[0] != nil {
		pid, proc := s.CallerInfo(req[0])
		detail = cloneDetail(detail)
		detail["callerPid"] = pid
		detail["callerProcess"] = proc
	}
	raw := "{}"
	if b, err := json.Marshal(detail); err == nil {
		raw = string(b)
	}
	if err := s.Store.AppendEvent(kind, actor, raw, s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：写备份审计事件 %s 失败：%v", kind, err)
	}
}

func cloneDetail(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	return out
}

// handleBackupCreate 处理 POST /api/backup：立即生成一份一致性快照。
//
// 成功：{"ok":true,"name":...,"path":...,"size":N,"createdAt":"YYYY-MM-DDTHH:MM:SS"}
// 失败：500 {"error":"backup_failed","detail":...}
func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	if !s.RequireLoopback(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	// T50：可选 {"passphrase":"..."} —— 非空时强制口令加密（不受 backupEncrypted
	// 设置影响）；不传则按设置（默认机器密钥加密）。请求体为空也合法。
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	passphrase, ok := resolveBackupPassphrase(w, req.Passphrase)
	if !ok {
		return
	}
	m := s.backupManager()
	info, err := m.SnapshotWith(backup.EncryptOptions{Passphrase: passphrase})
	if err != nil {
		// T58：备份失败走通知（critical），主流程仍按原样返回 500 错误体。
		s.NotifyBackupFailure("手动备份", err.Error())
		writeJSON(w, http.StatusInternalServerError, errBody("backup_failed", err.Error()))
		return
	}
	// 手动备份也享受滚动保留：否则用户点几次「立即备份」就把磁盘塞满了。
	// 保留份数读取当前设置，失败时按默认 7 份处理。
	keep := 0
	if st, serr := s.Store.Settings(); serr == nil {
		keep = st.EffectiveBackupRetention()
	} else {
		keep = 7
	}
	if _, rerr := m.RetainExcept(keep, info.Name); rerr != nil {
		log.Printf("警告：手动备份后的滚动清理失败：%v", rerr)
	}
	s.recordBackupEvent("backup_created", backupActor(r), map[string]any{
		"name":      info.Name,
		"size":      info.Size,
		"encrypted": info.Encrypted,
	}, r)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"name":      info.Name,
		"path":      info.Path,
		"size":      info.Size,
		"createdAt": info.CreatedAt,
		// T50：encrypted 是实际落盘结果的真值（默认机器密钥加密 → true）。
		"encrypted": info.Encrypted,
	})
}

// handleBackupList 处理 GET /api/backups：列出备份（新的在前）+ 当前保留策略。
//
// 成功：{"items":[{"name","size","createdAt"}...],"totalBytes":N,
//
//	"retentionDays":N,"intervalHours":N}
//
// 命名说明：字段名 retentionDays 是 T32 任务书里的契约名，值其实是**保留份数**
// （0=不自动删除）；intervalHours 是自动快照间隔（0=关闭定时）。两者都取生效值
// （设置没写过时是默认 7 / 24）。
func (s *Server) handleBackupList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	m := s.backupManager()
	list, err := m.List()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("io_error", err.Error()))
		return
	}
	items := backup.Items(list)
	var totalBytes int64
	for _, it := range items {
		totalBytes += it.Size
	}

	retention := 7
	interval := 24
	if st, serr := s.Store.Settings(); serr == nil {
		retention = st.EffectiveBackupRetention()
		interval = st.EffectiveBackupIntervalHours()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":         items,
		"totalBytes":    totalBytes,
		"retentionDays": retention,
		"intervalHours": interval,
	})
}

// handleRestore 处理 POST /api/restore {"name":"arbiter-....db"}：一键恢复。
//
// 语义（见 internal/backup.Restore）：
//  1. 校验名字（本功能命名 + 无路径穿越）；
//  2. 恢复前先自动快照当前库（pre-restore-*.db，失败则**不做任何修改**）；
//  3. store.RestoreFrom 用 ATTACH + 事务覆盖业务表，失败整体回滚；
//  4. 写 backup_restored 审计事件。
//
// 成功：{"ok":true,"restoredFrom":...,"preRestoreBackup":...}
// 错误：400 invalid_param（名字不合法）/ 404 not_found（备份不存在）/
//
//	500 restore_failed（恢复失败，已回滚）。
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	if !s.RequireLoopback(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req struct {
		Name string `json:"name"`
		// T50：口令加密备份必需；明文/机器密钥备份忽略。
		Passphrase string `json:"passphrase"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "缺少 name（要恢复的备份文件名）"))
		return
	}
	if !backup.ValidName(name) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "name 必须是 backups 目录里的备份文件名（如 arbiter-20261202-010203.db）"))
		return
	}
	// R3-V4 C10：写已冻结（恢复双失败后停写保全副本）时不再接受恢复/任何状态写；
	// 人工恢复说明已暂停（C1 R3-V4 复审）：不得直接按文件名替换主库/删除哨兵/解冻。
	if frozen, reason := s.Store.WriteFreezeInfo(); frozen {
		body := errBody("write_frozen", "写已冻结（恢复双失败后停写保全副本）；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替库/删哨兵/解冻）；请保留现场与冻结，等待经复核的恢复方案（docs/R3-V4-CLOSURE.md）")
		body["writesFrozen"] = true
		body["writeFreezeReason"] = reason
		writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}

	m := s.backupManager()
	// R3-V3 C10 / R2-08：整个恢复（预备份→替换→迁移→失败回滚）在「服务锁 + store 维护期
	// 写屏障」内完成。以前在迁移失败后先释放服务锁、再重新取锁回滚；两锁之间排队的写
	// （含 approve.go 直接 Store.Update、绕过服务锁的入口）可能已成功提交，随后被回滚
	// 覆盖。维护期写屏障覆盖所有状态写入口，回滚完成前不会有成功写入被吞掉。
	var (
		pre         string
		err         error
		mrep        *store.MigrationReport
		merr        error
		rolledBack  bool
		rollbackErr string
	)
	s.Lock()
	werr := s.Store.WithMaintenance(func() error {
		pre, err = m.RestoreWith(name, req.Passphrase)
		if err != nil {
			return nil
		}
		// 2026-12-03：恢复旧 schema 备份后自动迁移，避免依赖人工重启服务。
		mrep, merr = s.Store.MigrateTo(store.SchemaVersion)
		if merr != nil && pre != "" {
			// 回滚仍在同一维护窗内：仍用 RestoreWith 走预检/解密/预备份/替换；若回滚本身
			// 失败（如空间不足），保留 preRestoreBackup 名供后续经复核的恢复评估（不得直接替库），并如实返回 rollbackError。
			if _, rerr := m.RestoreWith(pre, ""); rerr != nil {
				rollbackErr = rerr.Error()
			} else {
				rolledBack = true
			}
		}
		return nil
	})
	s.Unlock()
	if werr != nil {
		s.NotifyBackupFailure("恢复", werr.Error())
		if errors.Is(werr, store.ErrWritesFrozen) {
			body := errBody("write_frozen", "写已冻结（恢复双失败后停写保全副本），需人工恢复；请查看 /api/health 或 docs/R3-V4-CLOSURE.md")
			body["writesFrozen"] = true
			writeJSON(w, http.StatusServiceUnavailable, body)
			return
		}
		writeJSON(w, http.StatusInternalServerError, errBody("restore_failed", "恢复维护期异常："+werr.Error()))
		return
	}

	if err != nil {
		// T58：恢复失败同样通知（critical）。恢复前已自动备份/失败回滚，主库安全。
		s.NotifyBackupFailure("恢复", err.Error())
		switch {
		case errors.Is(err, backup.ErrNotFound):
			writeJSON(w, http.StatusNotFound, errBody("not_found", err.Error()))
		case errors.Is(err, backup.ErrInvalidName):
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
		case errors.Is(err, backup.ErrPassphraseRequired), errors.Is(err, backup.ErrWrongPassphrase):
			// T50：口令类问题属于调用方输入错误 → 400，给出可操作提示（不含口令）。
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
		case errors.Is(err, backup.ErrUnsupportedVersion):
			// R2-08 / R3-V1 C2：备份版本高于当前程序支持 → 替换前拒绝，主库一字节未改。
			body := errBody("unsupported_backup_version", err.Error())
			var uve *backup.UnsupportedVersionError
			if errors.As(err, &uve) {
				body["backupSchema"] = uve.Backup
				body["currentSchema"] = uve.Current
			}
			body["restored"] = false
			writeJSON(w, http.StatusBadRequest, body)
		default:
			// 密钥文件缺失/损坏、密文被篡改、结构截断等：恢复没开始（主库未改）→ 500。
			writeJSON(w, http.StatusInternalServerError, errBody("restore_failed", err.Error()))
		}
		return
	}

	if merr != nil {
		// R2-08 / R3-V1 C2 / R3-V3 C10：替换已提交但后续迁移失败 → 在同一维护窗内自动回滚
		// 到 pre-restore；响应带 preRestoreBackup / rolledBack，失败带 rollbackError 与人工入口。
		detail := "备份已恢复，但 schema 自动迁移失败：" + merr.Error()
		switch {
		case rolledBack:
			detail += "；已自动回滚到恢复前备份 " + pre + "（主库恢复为原数据）"
		case rollbackErr != "":
			detail += "；自动回滚失败：" + rollbackErr + "；原数据仍在恢复前备份 " + pre + "，请手工恢复"
		case pre != "":
			detail += "；请用恢复前备份 " + pre + " 手工恢复"
		}
		frozeNow := !rolledBack
		if frozeNow {
			detail += "；已停止写入以保全现场（write_frozen）；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替换主库/删除哨兵/解除冻结）；请保留现场与恢复前备份名 " + pre + "，等待经复核的恢复方案（docs/R3-V4-CLOSURE.md）"
		}
		rec := map[string]any{
			"name": name, "preRestoreBackup": pre, "error": merr.Error(),
			"rolledBack": rolledBack, "writesFrozen": frozeNow,
		}
		if rollbackErr != "" {
			rec["rollbackError"] = rollbackErr
		}
		// 先写失败审计（此刻尚未冻结），再冻结写；随后所有写（含 AppendEvent）被拒绝，
		// 避免停写后审计缺失，也避免双失败现场继续被写破坏。
		s.recordBackupEvent("backup_restore_migration_failed", backupActor(r), rec, r)
		if frozeNow {
			reason := "恢复迁移失败且自动回滚未成功"
			if rollbackErr != "" {
				reason += "：" + rollbackErr
			} else if pre == "" {
				reason += "：无恢复前备份"
			}
			if ferr := s.Store.FreezeWrites(reason); ferr != nil {
				s.NotifyBackupFailure("停写冻结", ferr.Error())
			}
		}
		body := errBody("restore_migration_failed", detail)
		body["preRestoreBackup"] = pre
		body["rolledBack"] = rolledBack
		body["writesFrozen"] = frozeNow
		if rollbackErr != "" {
			body["rollbackError"] = rollbackErr
		}
		writeJSON(w, http.StatusInternalServerError, body)
		return
	}
	s.recordBackupEvent("backup_restored", backupActor(r), map[string]any{
		"name":             name,
		"preRestoreBackup": pre,
		"schemaFrom":       mrep.From,
		"schemaTo":         mrep.To,
		"schemaSteps":      len(mrep.Steps),
	}, r)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"restoredFrom":     name,
		"preRestoreBackup": pre,
		"schemaFrom":       mrep.From,
		"schemaTo":         mrep.To,
		"schemaSteps":      len(mrep.Steps),
	})
}

// handleExport 处理 POST /api/export：生成全量导出 zip（DB 快照 + 3 份 JSON）。
//
// 成功：{"ok":true,"name":...,"path":...,"size":N,"createdAt":...}
// 失败：500 {"error":"export_failed","detail":...}
//
// 只读操作：导出不改主库；文件落在 <数据目录>\exports\。
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	if !s.RequireLoopback(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	// T50：可选 {"passphrase":"..."} —— 非空时强制口令加密（跨机恢复用）。
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	passphrase, ok := resolveBackupPassphrase(w, req.Passphrase)
	if !ok {
		return
	}
	info, err := s.backupManager().ExportWith(backup.EncryptOptions{Passphrase: passphrase})
	if err != nil {
		// T58：导出失败通知（critical）。
		s.NotifyBackupFailure("导出", err.Error())
		writeJSON(w, http.StatusInternalServerError, errBody("export_failed", err.Error()))
		return
	}
	s.recordBackupEvent("export_created", backupActor(r), map[string]any{
		"name":      info.Name,
		"size":      info.Size,
		"encrypted": info.Encrypted,
	}, r)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"name":      info.Name,
		"path":      info.Path,
		"size":      info.Size,
		"createdAt": info.CreatedAt,
		// T50：encrypted 是实际落盘结果的真值；加密导出物需先解密再解压。
		"encrypted": info.Encrypted,
	})
}
