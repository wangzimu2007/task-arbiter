# 生产部署运行手册（task-arbiter v2）

> 用途：把 main 的新版本安全部署到本机生产（Windows 服务 `TaskArbiterV2` + 桌面端）。
> 原则：先备份 → 先 ACL 基线 → 再重建服务 → 再替换桌面 → 验证 → 保留回滚。
> 时间窗：谷时（00:00 后）执行；`scripts\deploy.ps1` 自带空闲闸（键鼠空闲 ≥45s 且无活跃租约才继续）。

## 0. 前置检查（只读）

```powershell
cd E:\task-arbiter-v2
git log --oneline -1                 # 确认要部署的 commit
git status --short                   # 工作树必须干净
$env:PATH='E:\Go\bin;E:\Go\go\bin;'+$env:PATH
go build ./... ; go vet ./... ; go test -p 1 -count=1 ./...
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-bom.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-hardcodes.ps1
# CI 最近 run 必须 success（quality/security/secret-scan）
```

## 1. 备份（数据 + 二进制 + pin）

```powershell
$stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$prep = "E:\task-arbiter-v2\deploy-artifacts\deploy-$stamp"
New-Item -ItemType Directory -Force $prep | Out-Null
# 服务/桌面/pin 现状
Copy-Item 'E:\task-arbiter-v2\bin\arbiter.exe' (Join-Path $prep 'old-service.exe') -Force
Copy-Item 'C:\Program Files\arbiter\arbiter.exe' (Join-Path $prep 'old-desktop.exe') -Force
Copy-Item 'C:\ProgramData\arbiter\desktop-exe.json' (Join-Path $prep 'old-desktop-pin.json') -Force
# 数据：db + wal + shm 必须一起拷（保证一致）
$db = 'E:\task-arbiter-v2\data'
New-Item -ItemType Directory -Force (Join-Path $prep 'data') | Out-Null
foreach ($f in @('arbiter.db','arbiter.db-wal','arbiter.db-shm','notify-channels.json','lan-token.txt','backup-key.bin')) {
  if (Test-Path (Join-Path $db $f)) { Copy-Item (Join-Path $db $f) (Join-Path $prep "data\$f") -Force }
}
Copy-Item (Join-Path $db 'backups') (Join-Path $prep 'data\backups') -Recurse -Force -ErrorAction SilentlyContinue
# 安全基线快照
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\security-baseline-check.ps1 *> (Join-Path $prep 'security-baseline.txt')
```

回滚数据时：停服务 → 把 `data\*` 拷回 `E:\task-arbiter-v2\data\` → 起服务 → `arbiter verify`。

## 2. 收紧 data ACL（T60，必须；否则 deploy 会告警禁止上线）

管理员执行（本机 UAC 静默）：

```powershell
# 只收紧 data（不要加 -IncludeRepoRoot：它会把仓库根/scripts 也变成 Users 只读，
# 之后普通权限无法写 deploy-request.json / git index，部署链会自相矛盾）。
Start-Process powershell -Verb RunAs -Wait -ArgumentList @(
  '-NoProfile','-ExecutionPolicy','Bypass','-File','E:\task-arbiter-v2\scripts\harden-data-acl.ps1',
  '-Log',"$env:TEMP\arbiter-acl-deploy.log")
# 复检必须提权（普通用户读不到敏感文件 ACL）
Start-Process powershell -Verb RunAs -Wait -ArgumentList @(
  '-NoProfile','-ExecutionPolicy','Bypass','-Command',
  "& 'E:\task-arbiter-v2\scripts\check-data-acl.ps1'; exit `$LASTEXITCODE")
# 期望 exit 0
```

影响：普通用户不再能直接读 `data\arbiter.db`、`notify-channels.json`、`data\backups`、`data\.backup-tmp`；排查请提权或 `ARBITER_DATA_DIR` 指到用户目录；桌面/MCP 走 API 不受影响。

## 3. 重建并重启服务 + 替换桌面

```powershell
# 服务重建 + 桌面替换（deploy.ps1 自写 request、自动 UAC 或计划任务、带空闲闸）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\deploy.ps1
# 结果看 scripts\deploy-result.json 与 logs\deploy-elevated.log
```

`deploy-elevated.ps1` 会：停服务 → `go build -o bin\arbiter.exe` → 启动并等 `/api/health` → 安装桌面到 `C:\Program Files\arbiter`（先备份到 `C:\ProgramData\arbiter\backup\desktop-*`）→ 收紧安装 ACL → 写身份 pin → `service-reload-pin` → 启动桌面。

## 4. 部署后验证（全部只读）

```powershell
# 服务
Invoke-RestMethod http://127.0.0.1:8787/api/health   # ok=true
Invoke-RestMethod http://127.0.0.1:8787/api/ready    # 200（DB/锁/目录就绪）
(Invoke-WebRequest http://127.0.0.1:8787/metrics).Content.Substring(0,200)   # Prometheus 文本
Invoke-RestMethod 'http://127.0.0.1:8787/api/schedule/forecast?days=1' -TimeoutSec 10   # T88 端点
Invoke-RestMethod http://127.0.0.1:8787/api/audit/verify   # ok=true
# 版本/构建信息
& 'E:\task-arbiter-v2\bin\arbiter.exe' version -json
& 'E:\task-arbiter-v2\bin\arbiter.exe' status -json
# ACL 基线
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-data-acl.ps1   # exit 0
# 数据库迁移/完整性
& 'E:\task-arbiter-v2\bin\arbiter.exe' verify -db 'E:\task-arbiter-v2\data\arbiter.db'
# 桌面身份：启动已安装桌面，观察 service.log 无 image_hash_mismatch / 403；桌面能读 /api/state
# 计划任务/自动化：等待下一次真实任务，观测 /api/processes 200（T57 硬验收）
```

## 5. 回滚（一条路径）

```powershell
# 1) 停服务
sc.exe stop TaskArbiterV2
# 2) 还原服务二进制（旧版）
Copy-Item '<prep>\old-service.exe' 'E:\task-arbiter-v2\bin\arbiter.exe' -Force
# 3) 还原桌面 + pin
Copy-Item '<prep>\old-desktop.exe' 'C:\Program Files\arbiter\arbiter.exe' -Force
Copy-Item '<prep>\old-desktop-pin.json' 'C:\ProgramData\arbiter\desktop-exe.json' -Force
# 4) 起服务并验证
sc.exe start TaskArbiterV2
Invoke-RestMethod http://127.0.0.1:8787/api/health
# 5) 数据回滚（仅当迁移/写坏时）：停服务 → 还原 data\* → 起服务 → verify
```

## 6. 已知风险/边界

- DB 迁移 v1→v2 是**加索引**（幂等、单步事务、变更前 `VACUUM INTO` 备份）；失败会回滚，`verify` 可查。
- 首次部署后 `%LOCALAPPDATA%\arbiter\desktop-cap.txt` 可能是旧临时实例残留（ACL 只读，普通用户删不掉）；**ProgramData 优先**，服务重启会以 SYSTEM 重写 ProgramData 副本；不影响桌面身份。
- T60 收紧后普通用户无法直接读 `data`（这是目标），相关排查脚本需提权。
- 日志默认 text（兼容旧 grep）；要 JSON 用机器级 `ARBITER_LOG_FORMAT=json`。
- 部署后跑 `scripts\soak.ps1` 观察 ≥8h（T54）；`/api/ready` 可用于外部 watchdog。
