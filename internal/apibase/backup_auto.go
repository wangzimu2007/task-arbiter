package apibase

// T59：服务内自动备份调度。
//
// T32 的 internal/backup 已经提供「到点才拍 + 滚动保留」的动作与文件布局；本文件在
// 它之上补齐 T59 要求的三件事，并保持 HTTP 层（internal/api/admin）只做形状转换：
//   - **可测时钟**：backup.Manager.Now 注入 s.CurTime，单测把 s.Now 拨到未来即可
//     验证「到点触发一次」，不依赖真实时间与 ticker；
//   - **失败可观测**：每次失败写审计事件 backup_auto_failed + 走 T58 通知（critical），
//     /api/state.backupAuto 暴露上次检查时间/结果（只增字段）；
//   - **生命周期**：StartBackupAuto 在服务启动时立即检查一次，之后每小时检查一次；
//     是否真的拍由 settings.backupIntervalHours（默认 24）决定，0 = 关闭定时快照。
//
// 加密兼容（T50）：备份默认加密（settings.backupEncrypted 默认开，机器密钥
// data\backup-key.bin）；backup.Result / Info / Item / ExportInfo 与
// /api/state.backupAuto 的 encrypted 字段自 T50 起是**真值**（按文件头 magic 探测/
// 按本次实际加密方式），不再只是预留占位。

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/backup"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

// 备份调度审计事件 kind（与 docs/AUDIT-LOG.md 同步）。
const (
	// auditBackupAutoCreated 是一次成功的自动快照（手动备份仍用 backup_created）。
	auditBackupAutoCreated = "backup_auto_created"
	// auditBackupAutoFailed 是一次失败的自动备份检查（含读取设置失败）。
	auditBackupAutoFailed = "backup_auto_failed"
)

// BackupManager 返回备份管理器（懒初始化；同一实例保存「上次自动备份结果」）。
//
// 与 admin 的备份端点共用同一实例，所以手动备份与自动备份看到同一份数据目录、
// 同一份注入时钟；单测把 s.Now 设成固定时间即可让自动备份可复现。
func (s *Server) BackupManager() *backup.Manager {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	if s.backupMgr != nil {
		return s.backupMgr
	}
	m := backup.New(s.Store, s.dataDir())
	// 时钟跟随 Server 的注入点（生产是 time.Now；单测是固定时钟）。
	m.Now = s.CurTime
	s.backupMgr = m
	return m
}

// RunBackupAutoOnce 执行一次「到点才拍」的自动备份，并旁路写审计/通知。
//
// 返回本次结果，同时更新 /api/state.backupAuto 的上次结果。任何失败都不 panic、
// 不返回错误给主流程：审计与通知失败只记日志（备份是旁路，不能反过来影响业务）。
//
// 两种失败都覆盖：
//   - 快照没拍成（Created=false）：审计/通知都写；
//   - 快照拍成了但滚动清理失败（Created=true + Error）：先记成功审计，再记失败
//     审计 + 通知 —— 不能让「旧备份没清掉」被误报成「新备份没拍成」。
func (s *Server) RunBackupAutoOnce() backup.Result {
	res := s.BackupManager().RunOnce()
	if res.Created {
		s.insertBackupEvent(auditBackupAutoCreated, map[string]any{
			"name":      res.Name,
			"size":      res.Size,
			"retention": res.Retention,
			"encrypted": res.Encrypted,
		})
	}
	if !res.OK {
		// 错误文本可能含 DB/备份目录的绝对路径：审计与通知出口统一脱敏。
		errText := clipNotifyText(redactLocalPaths(res.Error), 300)
		s.insertBackupEvent(auditBackupAutoFailed, map[string]any{
			"at":    res.At.Format("2006-01-02T15:04:05"),
			"error": errText,
		})
		s.NotifyBackupFailure("自动备份", errText)
	}
	return res
}

// StartBackupAuto 启动「启动时立即检查一次 + 之后每小时检查」的后台循环。
//
// ctx 取消即退出（服务优雅停止时调用方 cancel）。检查是廉价的（读目录 + 比较时间），
// 真正拍快照只在「距上次自动快照满 interval 小时」时发生。
// T76：单轮 panic 只记日志、不终止循环（备份是旁路，不能让一次快照失败停掉自动备份）。
func (s *Server) StartBackupAuto(ctx context.Context) {
	s.startBackupAutoLoop(ctx, time.Hour)
}

// startBackupAutoLoop 是带可注入间隔的循环骨架（生产间隔固定 1 小时；单测用毫秒级
// 间隔验证「启动立即检查 + 之后按间隔检查」，不必等真实一小时）。
func (s *Server) startBackupAutoLoop(ctx context.Context, interval time.Duration) {
	if s == nil || s.Store == nil || interval <= 0 {
		return
	}
	safego.Go("backup-auto", func() {
		safego.Do("backup-check", func() { s.RunBackupAutoOnce() })
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				safego.Do("backup-check", func() { s.RunBackupAutoOnce() })
			}
		}
	})
}

// BackupAutoState 返回 /api/state.backupAuto（只增字段）。
//
// 字段语义：
//   - enabled / intervalHours / retention：当前生效策略（settings 的默认值兜底）；
//   - latestBackupAt/Name：backups 目录里最新一份自动快照（持久化事实，重启后仍可读）；
//   - lastRunAt/OK/Created/Skipped/lastError：本进程最近一次自动检查结果（重启后
//     在第一次检查前为空，界面显示「未知」即可）；
//   - encrypted：当前生效的备份加密策略（T50：settings.backupEncrypted 默认开）。
func (s *Server) BackupAutoState() map[string]any {
	if s == nil || s.Store == nil {
		return map[string]any{"enabled": false, "encrypted": false}
	}
	settings, err := s.Store.Settings()
	if err != nil {
		// 读设置失败时仍返回与正常分支相同的键集合：让 state 的 backupAuto 形状稳定，
		// 前端不需要为「设置读不出来」单独分支（额外多一个 error 说明原因）。
		return map[string]any{
			"enabled":       false,
			"intervalHours": 0,
			"retention":     0,
			"encrypted":     false,
			"error":         "读取备份设置失败",
		}
	}
	interval := settings.EffectiveBackupIntervalHours()
	keep := settings.EffectiveBackupRetention()
	out := map[string]any{
		"enabled":       interval > 0,
		"intervalHours": interval,
		"retention":     keep,
		// T50：当前生效的加密策略（默认开）。实际落盘结果另见 lastRun/latest 备份的
		// encrypted（手动用 passphrase 强制加密不影响这里的策略值）。
		"encrypted": settings.EffectiveBackupEncrypted(),
	}
	mgr := s.BackupManager()
	if list, lerr := mgr.List(); lerr == nil && len(list) > 0 {
		out["latestBackupAt"] = list[0].CreatedAt
		out["latestBackupName"] = list[0].Name
	}
	if res, ok := mgr.Last(); ok {
		out["lastRunAt"] = res.At.Format("2006-01-02T15:04:05")
		out["lastRunOK"] = res.OK
		out["lastRunCreated"] = res.Created
		out["lastRunSkipped"] = res.Skipped
		if res.Name != "" {
			out["lastBackupName"] = res.Name
		}
		if res.Error != "" {
			// 错误文本可能含本机绝对路径：state 会被 LAN 只读档读取，这里统一脱敏。
			out["lastError"] = clipNotifyText(redactLocalPaths(res.Error), 300)
		}
	}
	return out
}

// insertBackupEvent 写一条备份调度审计事件（旁路：失败只记日志）。
func (s *Server) insertBackupEvent(kind string, detail map[string]any) {
	if s.Store == nil {
		return
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		log.Printf("警告：备份调度审计事件 %s 序列化失败：%v", kind, err)
		return
	}
	if err := s.Store.InsertEvent(kind, "arbiter", string(raw), s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：写备份调度审计事件 %s 失败（备份动作已执行）：%v", kind, err)
	}
}
