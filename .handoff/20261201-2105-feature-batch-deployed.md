# 交接卡 · 2026-12-01 21:0x · 功能大版本已部署，端口发现升级中

## 一句话
历史页/首开向导/多格式导入/局域网+访问分级 **已合并并部署**（服务 20:50 重装为 `-addr auto`，桌面端已替换）；当前还有一个 worker 在做「端口发现加宽 + 服务公布地址」，合并后需再部署一次。

## 已合并（main）
| 任务 | commit 链 | 内容 |
|---|---|---|
| history-page | 23c07a2 → ff95790 | `GET /api/history`、`PruneDurations`（启动/保存即裁）、桌面历史区、留存设置 |
| onboarding-core | 20d1ebc | 留存 0..3650、端口发现（env→addr.txt→探测）、`GetRuntimeInfo` |
| timetable-import | 2e86b02 → 37c42d7 | CSV/TSV/JSON/ICS/XLSX 导入 + 模板 + `importTimetable` 绑定（excelize v2.11.1） |
| lan-access | 895236f → a23dece | 令牌 + `0.0.0.0` 绑定 + `aiAccessMode`(readwrite/readonly/off) + `/api/lan-info` + `scripts/lan-firewall.ps1` |
| onboarding-ui | 86b8fe8 | 首开向导 + 设置卡 + 历史区「永久/自定义」 |
| 集成修复 | 6f1ffa8 | timetable 模板测试的 httptest 请求要标本机 RemoteAddr（LAN 中间件会拦） |
| docs | 037c0f8 | DESKTOP §13 + PROGRESS 20:50 部署记录（含截图） |

## 部署与门禁（20:49–20:51）
- 服务：`bin\arbiter.exe` 重建 24,089,088 B → 卸载重装 `-addr auto` → Running（当次 pid 68016，后因 LAN 验证重启为 21820）
- 桌面端：安装目录 exe 替换为 19,281,408 B（20:49:46），备份 `…bak-20261201205005`
- 门禁：190 个 Go 测试函数全绿、`ab_compare` 46/0、`onboarding.test.js` 115/115、`calmath` 68/68、check-bom OK
- 安装包：9,695,581 B（asInvoker，按用户安装）；便携包 7,915,639 B

## 局域网验证结果（已验，已恢复关闭）
从本机 LAN IP `192.168.1.44` 访问（等同外部）：
- 无令牌 403 / 错令牌 403 / **对令牌 200**；`/api/lan-info` 对外 403；无令牌 POST 403；对令牌 POST 放行到业务层
- readonly 模式：外部 GET 200、`approve` 403 `read_only`、`acquire` 放行、桌面端豁免
- 关闭后：监听回到 `127.0.0.1:8787`，LAN/Tailscale IP 均不可达

## 安全加固（已做）
1. **删除两条危险防火墙规则**：曾为 worker 的 `%TEMP%\lan\arbiter.exe` 放行 **TCP/UDP 任意端口 + Any 来源 + Private/Public**；现 arbiter 入站规则 0 条
2. **令牌 ACL 收紧**：`data\lan-token.txt` → 仅 `wangzimu:(R)` + Administrators/SYSTEM（服务以 LocalSystem 运行）
3. 当前设置：`lanAccess=false`、`aiAccessMode=readwrite`、`historyRetentionDays` 默认（0=永久）

## 进行中 / 待办
- **port-discovery worker**（worktree `onboarding`? 实为 `D:\AI\overnight-dev\.overnight\worktrees\port-discovery`）：
  服务公布地址到 `%LOCALAPPDATA%\arbiter\service-addr.json`；桌面发现顺序 env→config→addr.txt→published→并行探测 8780..8850；服务绑定候选加宽；UI 手动指定服务地址。
  回来要：审计 → `go test`/`ab_compare` → 合并 → **再部署一次**（重建 bin + 重启服务 + 替换桌面 + 重打包）。
- 用户已问「端口能不能所有端口都能用」——答案：不做全端口扫描，用「服务公布地址」解决。
- 待用户决定：是否要「本机程序也必须带令牌」的严格模式（会要求改 `wrap-task.ps1` 等调用方）。

## 关键路径/命令
```
服务：E:\task-arbiter-v2\bin\arbiter.exe（-addr auto，SCM 参数）
数据：E:\task-arbiter-v2\data\arbiter.db（生产，勿写）
令牌：E:\task-arbiter-v2\data\lan-token.txt（64 hex）
桌面：C:\Program Files\wangzimu2007\arbiter\arbiter.exe
提权脚本（%TEMP%）：arbiter-svc-restart.ps1 / arbiter-deploy-elevated.ps1 / arbiter-desktop-replace.ps1
```