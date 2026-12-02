# 服务化说明（Windows Service）

> v2 现在能以 Windows 服务常驻：开机自启、崩溃自动重启、日志落盘。
> 命令实现在 `cmd/arbiter/service.go`，一键脚本在 `scripts/install-service.ps1`。

## 为什么需要

v2 之前只能手动 `arbiter.exe serve`。机器重启、进程被杀、用户注销，都会让 13 个计划任务
（走 `wrap-task.ps1` → `127.0.0.1:8787`）全部连不上调度器。装成服务后由 SCM 托管这些事。

## 安装 / 卸载

```powershell
# 装（默认 -addr auto，自动挑空闲端口；会弹一次 UAC）
.\scripts\install-service.ps1 -addr 127.0.0.1:8787 -db data\arbiter.db -Start

# 查状态（只读，不需要管理员）
.\scripts\install-service.ps1 -Status
arbiter service status

# 卸载（弹 UAC）
.\scripts\install-service.ps1 -Uninstall
```

**状态查询的权限语义（T85）**：`install-service.ps1 -Status` 与 `arbiter service status`
都只用**只读权限**（`SERVICE_QUERY_STATUS` / `SERVICE_QUERY_CONFIG`；`sc.exe query/qc`
是同一组权限），Windows 默认授予普通用户，所以**非管理员也能看到服务在不在、跑没跑**。
只有启动类型/显示名/命令行这类详细配置在权限被收紧的机器上读不到时，才提示
「需管理员查看」；查询结果只有「未安装」这种信息性结论时退出码仍是 0，只有 SCM
真的查询出错才返回非 0。安装/卸载/启动服务本身仍然要管理员（那是写 SCM）。

也可以直接用 exe 子命令（安装/卸载要管理员；`status` 不要）：

```powershell
arbiter service install -addr 127.0.0.1:8787 -db data\arbiter.db -workdir E:\task-arbiter-v2 -start
arbiter service uninstall
arbiter service run      # 由 SCM 调用，人别手工跑
```

## 端口：默认不写死

| 场景 | 候选顺序 | 说明 |
|---|---|---|
| `service install/run -addr auto` | 8787 → 8788 → 8790–8799 → 系统临时端口 | 服务是"对外"的，优先抢 v1 的老端口 |
| `serve -addr auto`（临时/观测） | 8788 → 8790–8799 | **绝不碰 8787**，避免占掉生产端口 |

选中后写 `data\addr.txt`（**只有服务会写**，观测实例不写），脚本用 `arbiter addr` 查：

```powershell
$base = 'http://' + (& .\bin\arbiter.exe addr)
```

脚本侧统一用 `scripts/resolve-endpoint.ps1` 的 `Resolve-ArbiterUrl -Prefer v1|v2`，
它会按 `ARBITER_URL` → `data\addr.txt` → 端口探测 的顺序找可用地址。

## 路径：为什么必须显式 `-workdir`

服务以 **LocalSystem** 运行，进程工作目录是 `C:\Windows\System32`。
如果 `-db data\arbiter.db` 是相对路径，库会被建到 `C:\Windows\System32\data\` 里——踩过。

所以安装时强制传绝对 `-workdir`，`service run` 启动第一件事就是 `os.Chdir(workdir)`。

## 崩溃与重启

安装时写入 SCM 恢复策略：

```
RESTART 延迟 60 秒
RESTART 延迟 120 秒
RESTART 延迟 60 秒（之后每次同此）
RESET_PERIOD 86400 秒
```

实测（2026-12-01）：`taskkill /F` 杀掉服务进程后，约 60 秒由 SCM 拉起，日志出现新一段
`---- service 进程启动 pid=... ----`。

## 日志

| 文件 | 内容 |
|---|---|
| `logs\service.log` | 进程启停、监听地址、启动失败原因（服务模式没有控制台，只能看这个） |
| `logs\shadow-writes.log` | 影子模式记录的写请求（阶段 2 演练用） |
| 事件查看器 → Windows 日志 → 系统 | SCM 层面的启停/失败事件 |

## 换一台机器的注意点

1. 用 `-addr auto` 或不冲突的固定端口；客户端用 `arbiter addr` 取地址
2. `-workdir` 指向仓库绝对路径；`ARBITER_DATA_DIR` / `ARBITER_LOG_DIR` 可覆盖数据/日志目录
3. 首次安装要管理员权限（UAC）；之后开机自启、崩溃重启都**不再需要**
4. 若端口被别的程序占着，`install` 会直接拒绝并提示查 PID 的命令（`netstat -ano | findstr :<port>`），
   加 `-force` 才硬装

## 常见故障

| 现象 | 原因 | 处理 |
|---|---|---|
| 非管理员 `service status` 报 `Access is denied` | 旧版本用 `SERVICE_ALL_ACCESS` 打开服务（写权限） | 升级到含 T85 的版本（改为只读权限查询）；临时可 `sc.exe query TaskArbiterV2` 只看在不在/跑没跑 |
| 服务 Running 但 `/api/state` 不通 | 旧版本没做 fail-fast 才会出现；现版本绑定失败即退出并写日志 | 看 `logs\service.log` 的「监听失败」 |
| 服务反复重启 | 端口被占 / db 路径不可写 | 同上；改 `-addr` 或 `-workdir` |
| 安装报「连接服务管理器失败」 | 没有管理员权限 | 用 `scripts\install-service.ps1`（自动提权） |
| 卸载报「删除服务失败」 | 服务还在停止中 | 脚本会等 Stopped 最多 15 秒；仍失败就 `sc stop TaskArbiterV2` 再卸 |
