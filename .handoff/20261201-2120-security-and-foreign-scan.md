# 交接卡 · 2026-12-01 21:2x · 安全升级 + 外部占用识别（两单并行中）

## 当前部署态（可回退点）
- main = `650c6f7`（已含 端口发现/可调端口/令牌ACL/历史页/向导/导入/局域网）
- 服务：`E:\task-arbiter-v2\bin\arbiter.exe service run -addr auto`，LocalSystem，监听 `127.0.0.1:8787`，`lanAccess=false`、`aiAccessMode=readwrite`
- 桌面：`C:\Program Files\wangzimu2007\arbiter\arbiter.exe`（20:49 构建），服务模式（发布地址/探测）
- 令牌：`data\lan-token.txt` ACL= SYSTEM/Admin(F)+wangzimu(R)
- 防火墙：arbiter 相关入站规则 **0 条**（测试二进制规则已清两次：21:11 / 21:14）

## 进行中的两个 worker（worktree 在 D:\AI\overnight-dev\.overnight\worktrees\）
1. **sec-core**（`overnight/sec-core`，based 650c6f7）：
   - ProgramData 公布 service-addr.json + lan-token.txt（修 LocalSystem 的 LOCALAPPDATA 问题）
   - ACL 改 4 条（SYSTEM F / Administrators F / **Users R** / 当前用户 R），同步 fix-token-acl.ps1
   - Host/Origin 校验（421 bad_host / 403 bad_origin）
   - `localAuthRequired` 严格模式（默认 false；health 豁免）
   - `POST /api/lan-token/rotate`
   - readonly 放行 7 条调度路径 + 默认值改 **readonly**
   - 测试弹窗根因：bindProbe 可注入，测试不再真 bind 通配地址
2. **foreign-scan**（`overnight/foreign-scan`，based 650c6f7）：
   - `internal/adapters/scan_windows.go` 枚举进程（PID/名称/路径/启动时间/内存/前台）
   - 签名库（bettergi/m7a/emulator/game/script）
   - `GET /api/foreign-processes` + `POST .../register` + `POST .../ignore`
   - settings 加 foreignScanEnabled/foreignScanUnknown/IgnoredProcesses
   - 桌面 3 绑定 + 「外部占用检测」卡片 + 设置项；foreign.test.js
   - **绝不自动杀进程**

## 合并与部署步骤（回来后照做）
1. 分别审计 → `gofmt/build/vet/go test/ab_compare(46,0)/wails` → commit → `git merge --no-ff`
   （注意：两单都基于 650c6f7，且都可能改 `core/types.go`、`admin/admin.go`、`cmd/desktop/main.go` → 手工解冲突，保留两边功能）
2. 合并后：全量门禁 + `ab_compare`（用新构建 exe）+ `onboarding.test.js`/`calmath.test.js`/`foreign.test.js`
3. 部署（一次提权脚本，参考 `%TEMP%\arbiter-deploy-elevated.ps1`）：
   停服务 → `go build -o bin\arbiter.exe ./cmd/arbiter` → 按 `-addr auto` 重装 → 起服务 → 替换安装版桌面 exe（备份）；
4. 重打包 `scripts\package.ps1 -Nsis`；验证 `/api/foreign-processes`、`/api/lan-token/rotate`、Host/Origin 拒绝、本地令牌 ACL 4 条、ProgramData 文件存在
5. 再派 **Tier3 调用方改造**：`wrap-task.ps1`/`arbiter.ps1` 等带令牌（共享 `%PROGRAMDATA%\arbiter\lan-token.txt` 或 data\lan-token.txt）+ 桌面自动带令牌（严格模式开时）
6. Tier3 进程审计/白名单若还没做（sec-core 未包含）：补「调用方 PID→镜像路径写 access.log + 可选白名单」

## 用户已确认的方向
- 严格模式 **A（全量覆盖，改调用方带令牌）**
- 三档都做：Host/Origin+轮换 / 严格模式 / 进程审计或命名管道
- 服务端口默认 = auto 但 **8787 优先**（被占回退候选），设置里可固定
- AI 档位默认 **readonly**（只放行调度 7 条写路径）
- 外来自动化识别要做