package backup

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

// T50：明文临时文件目录（复审 P0 修复）。
//
// 背景：加密快照/导出在落盘前会有一段**明文**临时文件（VACUUM INTO 的库快照、
// 尚未加密的导出 zip、恢复时解密出的库）。这些文件**绝不能**放 `<数据目录>\exports`：
// T60 基线给 exports 的是 `Users(OI)(CI)RX`，本机任意用户都能在导出窗口内读走整库
// 明文；强杀/断电还会把明文永久留在那里。
//
// 统一放 `<数据目录>\.backup-tmp`：
//   - 目录 ACL 按秘密目录收紧：SYSTEM(F) + Administrators(F) + 当前进程用户(F)，
//     **不给 BUILTIN\Users**；目录里的新文件继承这三条（Windows 实现见
//     internal/secretfile.HardenSecretDir）；
//   - 与数据目录同一磁盘：VACUUM INTO / 流式加密都不用跨盘复制；
//   - 文件名以 "." 开头且不在 backups/exports 里，列表、滚动保留、导出契约都不会看到；
//   - 正常路径结束即删；异常断电最多残留一个**受秘密 ACL 保护**的明文文件
//     （不再是 Users 可读），见 docs/BACKUP.md §3.5.6 / §7。
const TempDirName = ".backup-tmp"

// tempDir 返回（必要时创建并收紧 ACL 的）明文临时目录。
//
// ACL 收紧失败只记日志：加密功能本身仍可用（文件仍 0600 + 数据目录基线），但会把
// 「明文临时文件可能被本机其它用户读」的风险写进服务日志，管理员可用
// scripts\harden-data-acl.ps1 补收紧（FAT32 等无 ACL 文件系统上无法保证目录级隔离）。
func (m *Manager) tempDir() (string, error) {
	dir := filepath.Join(m.dataDir(), TempDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("创建备份临时目录失败：%w", err)
	}
	if herr := secretfile.HardenSecretDir(dir); herr != nil {
		log.Printf("警告：收紧备份临时目录 ACL 失败（明文临时文件可能被本机其它用户读取）：%v", herr)
	}
	return dir, nil
}
