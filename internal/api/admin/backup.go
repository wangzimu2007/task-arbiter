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
	"path/filepath"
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
	// R3-V5 C20/C22：冻结（恢复流程或双失败）时不再接受恢复/任何状态写；人工恢复说明
	// 已暂停（C1 R3-V4 复审）：不得直接按文件名替换主库/删除哨兵/解冻。
	if frozen, reason := s.Store.WriteFreezeInfo(); frozen {
		body := errBody("write_frozen", "写已冻结（恢复流程中或恢复双失败后停写保全副本）；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替库/删哨兵/解冻）；请保留现场与冻结，等待经复核的恢复方案（docs/R3-V5-RECOVERY.md）")
		body["writesFrozen"] = true
		body["restartProtected"] = s.Store.RestartProtected()
		body["writeFreezeReason"] = reason
		if pe := s.Store.FreezePersistenceError(); pe != "" {
			body["writeFreezePersistError"] = pe
		}
		writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}

	m := s.backupManager()
	// R3-V5 C20/C22：整个恢复在「服务锁 + store 维护期」内完成，且**替换前**先在维护锁内
	// 建立持久冻结（BeginMaintenanceFreeze）。排队写/直接 AppendEvent 在 writeGate/auditGate
	// 等待：成功恢复/回滚后锁内解除冻结（EndMaintenanceFreeze），等待者各生效一次；双失败
	// 保持冻结与哨兵，等待者醒来全部被拒——不存在解锁后才冻结的窗口。失败审计用维护内
	// AppendEventUnderMaintenance（不等待 auditGate）+ 独立故障记录；失败不阻止停写。
	var (
		pre             string
		err             error
		mrep            *store.MigrationReport
		merr            error
		rolledBack      bool
		rollbackErr     string
		frozeNow        bool
		markerErr       error
		endFreezeErr    string
		failureAuditErr string
		faultRecord     string
		verifyErr       string
		verifyPhase     string
	)
	s.Lock()
	werr := s.Store.WithMaintenance(func() error {
		// 隔离验收同步点：维护锁已持有、尚未冻结/替换；测试在此排队审批/取租/直接审计/第二次维护。
		store.RunRestorePreFreezeSyncHook()
		// C22：破坏性替换前先确认持久停写哨兵可建立；失败则不替换（内存冻结仍生效，重启保护未确认）。
		if berr := s.Store.BeginMaintenanceFreeze("恢复流程中（持维护锁停写；R3-V6）"); berr != nil {
			markerErr = berr
			return nil
		}
		// C26：记录核验失败（维护锁内失败审计 + 独立故障记录；不等待 auditGate）。
		recordVerifyFailure := func(phase string, verr error) {
			verifyPhase = phase
			verifyErr = errText(verr)
			detail := map[string]any{
				"name": name, "preRestoreBackup": pre, "phase": phase,
				"error": errText(verr), "rolledBack": rolledBack,
				"writesFrozen": s.Store.WritesFrozen(), "expectedFinalWritesFrozen": frozeNow,
				"restartProtected": s.Store.RestartProtected(),
			}
			if err != nil {
				detail["restoreError"] = err.Error()
			}
			if merr != nil {
				detail["migrationError"] = merr.Error()
			}
			if rollbackErr != "" {
				detail["rollbackError"] = rollbackErr
			}
			if aerr := s.appendBackupEventUnderMaintenance("backup_restore_verification_failed", backupActor(r), detail, r); aerr != nil {
				failureAuditErr = aerr.Error()
			}
			if fp, ferr := s.Store.WriteFaultRecord("restore_verification_failed", detail); ferr != nil {
				if failureAuditErr == "" {
					failureAuditErr = "fault record: " + ferr.Error()
				}
			} else {
				faultRecord = filepath.Base(fp)
			}
		}
		pre, err = m.RestoreWith(name, req.Passphrase)
		if err != nil {
			// 恢复自身失败：主库未被替换（或 RestoreFrom 已事务回滚）；解冻前仍核验状态。
			if verr := s.Store.VerifyRestoredState(); verr != nil {
				frozeNow = true
				recordVerifyFailure("restore_failed_state", verr)
				_ = s.Store.FreezeWrites("恢复失败后核验异常（保持冻结）")
				return nil
			}
			if eerr := s.Store.EndMaintenanceFreeze(); eerr != nil {
				endFreezeErr = eerr.Error()
			}
			return nil
		}
		// 2026-12-03：恢复旧 schema 备份后自动迁移，避免依赖人工重启服务。
		mrep, merr = s.Store.MigrateTo(store.SchemaVersion)
		if merr == nil {
			// P2-1：旧版（pre-T51）备份的 events 无哈希列且无闸门；恢复路径不经 Open，
			// 需在核验前做幂等审计链补列/补链（与 Open 一致；已有链的篡改仍被 VerifyAuditChain 拒）。
			if aerr := s.Store.MigrateAuditChainForRestore(); aerr != nil {
				merr = aerr
			}
		}
		if merr != nil && pre != "" {
			if _, rerr := m.RestoreWith(pre, ""); rerr != nil {
				rollbackErr = rerr.Error()
			} else {
				rolledBack = true
			}
		}
		if merr != nil && !rolledBack {
			frozeNow = true
			if !s.Store.RestartProtected() {
				if ferr := s.Store.FreezeWrites("恢复双失败：补写停写哨兵"); ferr != nil {
					// persist error retained by store; response reports restartProtected/persist error
				}
			}
			detail := map[string]any{
				"name": name, "preRestoreBackup": pre, "error": merr.Error(),
				"rolledBack": false, "writesFrozen": true,
			}
			if rollbackErr != "" {
				detail["rollbackError"] = rollbackErr
			} else if pre == "" {
				detail["noPreRestoreBackup"] = true
			}
			if aerr := s.appendBackupEventUnderMaintenance("backup_restore_migration_failed", backupActor(r), detail, r); aerr != nil {
				failureAuditErr = aerr.Error()
			}
			if fp, ferr := s.Store.WriteFaultRecord("restore_migration_failed", detail); ferr != nil {
				if failureAuditErr == "" {
					failureAuditErr = "fault record: " + ferr.Error()
				}
			} else {
				faultRecord = filepath.Base(fp)
			}
			return nil
		}
		// C26：迁移成功（merr==nil）或迁移失败后回滚成功（rolledBack）之后、解冻之前，
		// 持锁做只读核验：实际结构版本/完整性、业务状态可解码、审计链、必要不变量。
		// 新内容坏 → 受控回滚到 pre 并核验回滚目标；不确定/回滚目标坏 → 留冻；仅核验成功才解冻。
		if verr := s.Store.VerifyRestoredState(); verr != nil {
			if merr == nil {
				rolledBack = false
				rollbackErr = ""
				if pre == "" {
					frozeNow = true
					recordVerifyFailure("new_content", verr)
					return nil
				}
				if _, rerr := m.RestoreWith(pre, ""); rerr != nil {
					rollbackErr = rerr.Error()
					frozeNow = true
					recordVerifyFailure("new_content_rollback_failed", verr)
					return nil
				}
				rolledBack = true
				if rverr := s.Store.VerifyRestoredState(); rverr != nil {
					frozeNow = true
					recordVerifyFailure("rollback_target", rverr)
					_ = s.Store.FreezeWrites("回滚目标核验失败（保持冻结）")
					return nil
				}
				// 回滚目标核验通过：解除冻结，但仍以核验失败响应返回（数据已回到 pre）。
				recordVerifyFailure("new_content", verr)
				if eerr := s.Store.EndMaintenanceFreeze(); eerr != nil {
					endFreezeErr = eerr.Error()
				}
				return nil
			}
			frozeNow = true
			recordVerifyFailure("rollback_target", verr)
			_ = s.Store.FreezeWrites("回滚目标核验失败（保持冻结）")
			return nil
		}
		// 核验通过：在锁内解除冻结；解除失败保持冻结。
		if eerr := s.Store.EndMaintenanceFreeze(); eerr != nil {
			endFreezeErr = eerr.Error()
		}
		return nil
	})
	s.Unlock()
	if werr != nil {
		s.NotifyBackupFailure("恢复", werr.Error())
		if errors.Is(werr, store.ErrWritesFrozen) {
			body := errBody("write_frozen", "写已冻结（恢复流程中或恢复双失败后停写保全副本），需人工恢复；请查看 /api/health 或 docs/R3-V5-RECOVERY.md")
			body["writesFrozen"] = true
			body["restartProtected"] = s.Store.RestartProtected()
			writeJSON(w, http.StatusServiceUnavailable, body)
			return
		}
		writeJSON(w, http.StatusInternalServerError, errBody("restore_failed", "恢复维护期异常："+werr.Error()))
		return
	}
	if markerErr != nil {
		// 持久哨兵建立失败：未进行替换；内存冻结仍生效；重启保护未确认。
		s.NotifyBackupFailure("恢复", markerErr.Error())
		body := errBody("restore_failed", "无法建立持久停写标志，未进行任何替换；当前进程已停写，重启保护未确认："+markerErr.Error())
		body["writesFrozen"] = s.Store.WritesFrozen()
		body["restartProtected"] = s.Store.RestartProtected()
		if pe := s.Store.FreezePersistenceError(); pe != "" {
			body["writeFreezePersistError"] = pe
		}
		writeJSON(w, http.StatusInternalServerError, body)
		return
	}
	if endFreezeErr != "" {
		// 恢复/回滚已完成但解除冻结失败：保持冻结，不得恢复写入；写独立故障记录。
		detail := "恢复/回滚已完成但解除停写失败，保持冻结，不得继续写入：" + endFreezeErr
		rec := map[string]any{
			"name": name, "preRestoreBackup": pre, "error": detail,
			"phase":      "unfreeze_failed",
			"rolledBack": rolledBack, "writesFrozen": true, "endFreezeError": endFreezeErr,
			"restoreError": errText(err), "migrationError": errText(merr),
		}
		// R3-V7 C34：若此前核验失败，最后一份记录合并最初核验失败与最终解除失败（不覆盖丢失）。
		if verifyErr != "" {
			first := map[string]any{"phase": verifyPhase, "error": verifyErr, "rolledBack": rolledBack}
			if merr != nil {
				first["migrationError"] = merr.Error()
			}
			if rollbackErr != "" {
				first["rollbackError"] = rollbackErr
			}
			rec["firstFailure"] = first
		}
		body := errBody("restore_failed", detail)
		if fp, ferr := s.Store.WriteFaultRecord("restore_unfreeze_failed", rec); ferr == nil {
			body["faultRecord"] = filepath.Base(fp)
		}
		s.NotifyBackupFailure("恢复", detail)
		body["writesFrozen"] = true
		body["restartProtected"] = s.Store.RestartProtected()
		if pe := s.Store.FreezePersistenceError(); pe != "" {
			body["writeFreezePersistError"] = pe
		}
		body["preRestoreBackup"] = pre
		body["rolledBack"] = rolledBack
		if verifyErr != "" {
			body["verifyPhase"] = verifyPhase
		}
		writeJSON(w, http.StatusInternalServerError, body)
		return
	}

	if verifyErr != "" {
		// C26：核验失败（新内容/回滚目标/恢复失败后的状态）；显示失败阶段；仅在回滚目标已核验
		// 通过时才已解除冻结，否则保持冻结。
		detail := "恢复/回滚后核验失败（阶段：" + verifyPhase + "）：" + verifyErr
		body := errBody("restore_verification_failed", detail)
		body["preRestoreBackup"] = pre
		body["rolledBack"] = rolledBack
		body["writesFrozen"] = frozeNow
		body["verifyPhase"] = verifyPhase
		body["restartProtected"] = s.Store.RestartProtected()
		if rollbackErr != "" {
			body["rollbackError"] = rollbackErr
		}
		if merr != nil {
			body["migrationError"] = merr.Error()
		}
		if err != nil {
			body["restoreError"] = err.Error()
		}
		if failureAuditErr != "" {
			body["failureAuditError"] = failureAuditErr
		}
		if faultRecord != "" {
			body["faultRecord"] = faultRecord
		}
		if pe := s.Store.FreezePersistenceError(); pe != "" {
			body["writeFreezePersistError"] = pe
		}
		s.NotifyBackupFailure("恢复", detail)
		writeJSON(w, http.StatusInternalServerError, body)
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
		// R2-08 / R3-V1 C2 / R3-V3 C10 / R3-V5 C20：替换已提交但后续迁移失败 → 同一维护窗内
		// 自动回滚；成功回滚后已解除冻结，双失败保持冻结。响应带 preRestoreBackup/rolledBack/
		// writesFrozen/restartProtected；失败带 rollbackError、faultRecord、failureAuditError。
		detail := "备份已恢复，但 schema 自动迁移失败：" + merr.Error()
		switch {
		case rolledBack:
			detail += "；已自动回滚到恢复前备份 " + pre + "（主库恢复为原数据）"
		case rollbackErr != "":
			detail += "；自动回滚失败：" + rollbackErr + "；原数据仍在恢复前备份 " + pre
		case pre != "":
			detail += "；无自动回滚；恢复前备份 " + pre
		}
		if !rolledBack {
			detail += "；已停止写入以保全现场（write_frozen）；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替换主库/删除哨兵/解除冻结）；请保留现场与恢复前备份名 " + pre + "，等待经复核的恢复方案（docs/R3-V5-RECOVERY.md）"
		}
		if rolledBack {
			// 成功回滚的失败事件在维护窗外记录（失败审计已由维护内路径覆盖双失败）。
			rec := map[string]any{
				"name": name, "preRestoreBackup": pre, "error": merr.Error(),
				"rolledBack": true, "writesFrozen": false,
			}
			s.recordBackupEvent("backup_restore_migration_failed", backupActor(r), rec, r)
		}
		body := errBody("restore_migration_failed", detail)
		body["preRestoreBackup"] = pre
		body["rolledBack"] = rolledBack
		body["writesFrozen"] = frozeNow
		body["restartProtected"] = s.Store.RestartProtected()
		if rollbackErr != "" {
			body["rollbackError"] = rollbackErr
		}
		if frozeNow {
			if failureAuditErr != "" {
				body["failureAuditError"] = failureAuditErr
			}
			if faultRecord != "" {
				body["faultRecord"] = faultRecord
			}
			if pe := s.Store.FreezePersistenceError(); pe != "" {
				body["writeFreezePersistError"] = pe
			}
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

// appendBackupEventUnderMaintenance 在恢复维护期（writeGate+auditGate 已持写锁）内写失败
// 审计：不能用 AppendEvent（会自等 auditGate）；走 AppendEventUnderMaintenance（auditMu）。
func (s *Server) appendBackupEventUnderMaintenance(kind, actor string, detail map[string]any, req *http.Request) error {
	if req != nil {
		pid, proc := s.CallerInfo(req)
		detail = cloneDetail(detail)
		detail["callerPid"] = pid
		detail["callerProcess"] = proc
	}
	raw := "{}"
	if b, err := json.Marshal(detail); err == nil {
		raw = string(b)
	}
	return s.Store.AppendEventUnderMaintenance(kind, actor, raw, s.CurTime().Format("2006-01-02T15:04:05"))
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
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
