# 批准 UI 与总览布局调整（实现回执）

> 2026-12-04 21:45；task-arbiter v2

## 已完成

- `/api/approve` 支持 `ttlMin`（5–240 分钟，默认 60）；任务保存 `approvalTtlMin`，fresh 判断按任务 TTL。
- 桌面 Wails 新增 `ApproveTaskWithTTL(id, ttlMin)`；remote API 支持。
- 总览「待批准」每行新增时长下拉：5 / 15 / 30 / 60 分钟，默认 30；点批准走新绑定。
- 总览布局改为：**租约 → 待批准 → 资源趋势**；进入总览先看到进行中/待批准。
- 资源趋势的「显示指标」面板移到图表下方，不再压在图上方。
- i18n 增加 `approve.ttl` / `approve.minutes`（zh/en）。
- 前端测试修正：metrics 顺序断言、i18n 技术缩写白名单、设备渲染块注释。

## 验证

```text
node cmd/desktop/frontend/i18n.test.js    → 84 passed
node cmd/desktop/frontend/metrics.test.js → 105 passed
node cmd/desktop/frontend/devices.test.js → 121 passed
node cmd/desktop/frontend/ui.test.js      → 279 passed
go build ./cmd/... ./internal/...          → 通过
go test -p 1 ./cmd/... ./internal/...      → 通过
```

## 说明

- 这是**单任务批准 TTL**；跨任务/跨 batch 的短时 grant 仍属 U 线 U1–U5，尚未实现。
- 批准 TTL 只影响 `ApprovalTTLMin`；时间表 revision 变化仍会使旧批准失效。
- 桌面端需重建安装后 UI 才可见。


## 部署状态（2026-12-04 21:55）

- Wails 构建成功：`cmd\desktop\build\bin\arbiter.exe`，sha256 `0900d9ef7d40c920fe18b09ceeedee164039c97d5e244b0cca4864a68f59a947e`。
- `deploy.ps1 -SkipServiceRebuild` 卡在 UAC 提权，安装位仍是旧版本 `996c898c...`；已结束挂起的 deploy.ps1，服务未重启。
- 需要用户点 UAC 或手动以管理员运行部署命令后，桌面端才可见新 UI。


## 部署完成（2026-12-04 22:31）

- `ArbiterDeploy` 计划任务创建成功；本次 Last Result=0。
- 安装位 SHA256 = `0900d9ef7d40c920fe18b09ceeedee164039c97d5e244b0cca4864a68f59a947e`，与构建一致。
- 服务重启加载新 pin：oldPid=34760 → newPid=35504；桌面端已重新拉起。
- 原 pending 的 LLM GPU 任务已批准并完成（当前 pending=0、leases=0）；新 UI 已生效。
- 以后部署可用 `schtasks /run /tn ArbiterDeploy`（无需 UAC）；该任务指向用户可写脚本，保留意味着接受常驻提权入口风险。


## GPU 负载卡（2026-12-04 22:35）

- 顶部状态卡由 4 张改为 5 张：新增 **GPU 负载**。
- 数据口径：`ledger.vram.utilPct`（nvidia-smi 整卡利用率）；缺失时回退到 `gpuCards[*].utilPct` 的最大值。
- 不采用 Windows Task Manager 的 3D/Copy/Video Encode/Video Decode 四个引擎，避免把 Windows 图形负载误当 CUDA/AI 负载。
- 本次构建/安装 SHA256：`AD65E5DC1D04115AFA74F50EF43F2EE0079131FA16A5D0434D9C592D4D86A9F1`。
- 前端测试：i18n 84、ui 279、metrics 105、devices 121 全过；Go build 通过。
- 桌面端已重新拉起，服务加载新 pin。


## 顶部卡排序与周数兜底（2026-12-04 22:37）

- 顺序调整为：**VRAM 真可用 → GPU 负载 → CPU / 前台 → 内存可用 → 当前周**。
- `currentWeek` 后端算法 `core.WeekOf(termStart, now)`：以 `termStart` 所在周的周一为第 1 周，每 7 天 +1；`termStart` 空返回 0，开学前返回 0。
- 前端兜底：`termStart` 未设置显示「未设置学期」；已设置但未开学显示「未开学」；有 termStart 时仍按周计算。
- 本次安装 SHA256：`22C8A5C5A94735159D93580083190E1EBE47352D4E2B7EB8948A23B89F9D7251`。
- 前端测试 84/279/105/121 全过；Go build 通过；`ArbiterDeploy` Last Result=0。
