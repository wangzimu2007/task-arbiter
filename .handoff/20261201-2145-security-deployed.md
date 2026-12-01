# 交接卡 · 2026-12-01 21:45 · 安全大版本已部署

## 当前状态
- main = `358687a`；244 个 Go 测试全绿、A/B 46/0、三套 JS 测试 OK、hardcodes 0、BOM OK
- 服务：pid 29312，`bin\arbiter.exe` @21:44，监听 127.0.0.1:8787
- 桌面：19,385,856 B @21:42:31（备份 …bak-20261201214243），pid 57096，来源 published
- 设置：`aiAccessMode=readwrite`（生产显式）、`lanAccess=false`、`localAuthRequired=false`、historyRetention 默认
- ProgramData：service-addr.json + lan-token.txt（ACL 3 条：SYSTEM F / Admin F / Users R，断继承）
- 防火墙：arbiter 相关规则 0 条

## 待办（用户已确认，按序）
1. **UI 大批**（先给用户看截图再部署）：
   - 课表→日程表（14 处文案，API 不动）
   - 右上角徽标显示保留段时间、点击可直接改保留段
   - 总设置抽屉（7 组：常规/日程表/资源与准入/访问与安全/通知/数据与历史/关于与更新）
   - 日历六项：周/日/议程视图、导航（今天/上下周/第 N 周）、搜索、拖选新建、导出 ICS、快捷键
   - 更新推送（A GitHub Release + B 自定义 manifest，双源；只提示不自动装）
   - 主题预设（纸白/深色/莫兰迪/靛蓝/森绿/暖橙/极简黑白）+ 自定义强调色 + 背景导入（透明度/模糊）
2. **优先级模型 + 抢占**：
   - P-1..P3 档；机器打分（签到/手动/时间窗/依赖/aging/资源/失败/时段/外部占用）+ 人工钉住；`priorityScore/priorityReasons`
   - 阶段1：排序 + 让路扩展（宽限期）+ preempted 状态 + 自动重排队
   - 阶段2：wrap-task 上报进程树 + 宽限后强杀 + 快照恢复 + 二次确认弹窗
3. **P0 四项**：通知提醒、备份恢复、审计日志（events 表目前 0 行）、仪表盘趋势
4. 规则引擎 + 任务队列 DAG、PWA/ICS 订阅、自动排期（durations 数据已备）

## 关键事实
- v1 脚本已被 hardcode-audit 改成 `$PSScriptRoot` 推导并备份 `.hardcode-bak-20261201-213602`；`wrap-task.ps1` 的 BaseUrl 顺序 = env → ProgramData 公布地址 → LOCALAPPDATA → 8787
- 严格模式开启后桌面/脚本从 `%PROGRAMDATA%\arbiter\lan-token.txt` 读令牌
- 令牌轮换 `POST /api/lan-token/rotate`（仅本机）
- 测试不再 bind 通配（`bindProbe` 注入），go test 不弹防火墙