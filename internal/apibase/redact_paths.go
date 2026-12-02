package apibase

// 本机绝对路径脱敏（T58/T59 复审安全项）。
//
// 为什么需要：`GET /api/backups` 刻意不返回绝对路径（避免把主机目录结构发给局域网
// 客户端），但备份错误的文本里会带 `<数据目录>\backups\...`、`<库路径>` 这类本机绝对
// 路径；而 `/api/state.backupAuto.lastError`、`backup_failed` 通知正文、审计 detail
// 都会把错误文本带出去（LAN 只读档也能读 state）。所以在这三个出口统一脱敏。
//
// 规则：把 Windows 盘符路径（`C:\...` / `E:\...`）与 UNC 路径（`\\server\share\...`）——HARDCODE-OK：规则示例
// 替换成 `<path>`。路径段允许空格（用户名/
// 目录名常见），遇到 `: * ? " < > |` 或换行即视为路径结束 —— 例如
// `open C:\x\y.db: Access is denied` 只替换路径本身（HARDCODE-OK：规则示例），
// 保留后面的错误原因。

import (
	"regexp"
	"strings"
)

// localPathPlaceholder 是绝对路径的替换标记（与审计脱敏的 [REDACTED] 分开：
// 这里想表达的是「这里原本是一条本机路径」，不是密钥）。
const localPathPlaceholder = "<path>"

// localPathRe 匹配 Windows 盘符路径与 UNC 路径。
//
//	(?:[A-Za-z]:\\|\\\\)      盘符（C:\）或 UNC 前缀（\\）        HARDCODE-OK：规则示例
//	(?:[^\\/:*?"<>|\r\n]+\\)* 目录段（段内可含空格，每段以反斜杠结束）
//	[^\\/:*?"<>|\s\r\n]*      最后一个路径段（不允许空格，可空，如只有 "E:\"） HARDCODE-OK：规则示例
//
// 为什么最后一段不允许空格：错误消息里空格是最常见的分隔符
// （"E:\ 不可写"、"copy C:\a\b.db to D:\c\d.db failed"，HARDCODE-OK：规则示例）。
// 允许末段带空格会把后面的说明文字一起吃掉；不允许的代价是「末段文件名本身带空格」时
// 只脱敏到最后一个空格前（目录部分已全部变成 <path>，不会泄漏完整绝对路径）。
var localPathRe = regexp.MustCompile(`(?:[A-Za-z]:\\|\\\\)(?:[^\\/:*?"<>|\r\n]+\\)*[^\\/:*?"<>|\s\r\n]*`)

// redactLocalPaths 把文本里的本机绝对路径替换成 `<path>`（其余内容原样保留）。
func redactLocalPaths(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return localPathRe.ReplaceAllString(s, localPathPlaceholder)
}
