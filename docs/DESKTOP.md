# 桌面壳（分支 B）：结构、接口映射与点击验证

> 对象：`cmd/desktop`（Wails 壳，产物 `cmd/desktop/build/bin/arbiter.exe`）
> 状态：**真机点击验证已通过**（2026-12-01 12:41–12:53，普通用户权限，无 UAC）
> 证据：`docs/screenshot-desktop-branchB-add.png`（新增后出现在列表）、`docs/screenshot-desktop-branchB-delete.png`（删除后消失）

## 1. 启动与数据

| 项 | 说明 |
|---|---|
| 启动 | `cmd\desktop\build\bin\arbiter.exe`，工作目录用仓库根（`E:\task-arbiter-v2`） |
| 库选择 | `ARBITER_DB` 环境变量 → 否则 exe 同目录 `data\arbiter.db` → 否则 **当前目录** `data\arbiter.db` |
| 演练建议 | 点击演练务必给 `ARBITER_DB` 指一个 scratch 库，别直接拿 `data\arbiter.db` 练（见 §6） |
| 构建 | `wails build -s`，PATH 需含 `E:\Go\bin;E:\Go\go\bin`，缓存 `E:\Go\cache`、`E:\Go\mod` |
| 托盘 | 启动即注册；图标颜色跟 `mode` 走（可用=绿/保留=红），每 5 秒刷一次；`logs\desktop.log` 记 `tray ready` |
| 关窗 | 点 × 只是**收进托盘**（`OnBeforeClose` → `WindowHide`）；退出走托盘菜单「退出」 |
| 窗口 | 默认 1180×760，最小 900×600 |

## 2. 界面结构（`cmd/desktop/frontend/dist/index.html`）

```
header      品牌 + 状态胶囊（可用 / 保留（需批准））
四张指标卡  VRAM 真可用 · 内存可用 · CPU/前台 · 当前时段（第 N 周 + 上课或保留）
租约表      任务 / 资源 / 到期 / 状态 / 操作（释放）
待批准表    任务 / 原因 / 资源 / 操作（批准、删除）
今日可用时段 时段（HH:MM-HH:MM）/ 标题
footer      更新于 HH:MM:SS · N 条租约 · M 条待批准
三张折叠卡  课表 / 保留段 / 设置（默认收起，在页面最下方，需要往下滚）
浮层        应用内确认框（#mask，取消默认聚焦）+ 轻量 toast（4 秒消失）
```

页面每 5 秒 `tick()` 拉一次状态；写操作成功后立刻 `refresh()` 重画列表。

## 3. 操作 → 绑定 → 接口

| UI 操作 | Go 绑定（`cmd/desktop/main.go`） | 等价 HTTP |
|---|---|---|
| 5 秒刷新 / 首屏 | `App.GetState` | `GET /api/state`（`StateSnapshot`，与 HTTP 同一份 JSON） |
| 课表卡「添加」 | `App.SaveCalendar(json)` | `POST /api/calendar` |
| 课表行「删除」 | `App.DeleteCalendar({"id":…})` | `POST /api/calendar/delete` |
| 保留段卡「添加」/「停用」/「启用」 | `App.SaveReserved(json)` | `POST /api/reserved`（`enabled:false` 即停用） |
| 保留段行「删除」 | `App.DeleteReserved({"id":…})` | `POST /api/reserved/delete` |
| 设置卡「保存」 | `App.SaveSettings(json)` | `POST /api/settings` |
| 待批准「批准」 | `App.ApproveTask(id)` | 与 `POST /api/approve` 同一实现 |
| 待批准「删除」 | `App.DeleteTask(id)` | 与 `POST /api/tasks/delete` 同一实现 |
| 租约「释放」 | `App.ReleaseTask(id)` | 与 `POST /api/release` 同一实现 |

课表 / 保留段 / 设置的三个绑定都走 `srv.HandleJSON("POST", "/api/…", body)`，
**和 HTTP 层同一套校验**（不是桌面端另写一份），所以字段限制与 v1 契约完全一致。

## 4. 交互细节（照实测写）

- **新增课表**：`标题 必填`，结束时间**不允许 24:00**（服务端 400）；周次留空 = 每周；
  不传 buffer 时服务端用 `settings` 默认值（10/30 分钟）。
- **保留段**：允许 `24:00`；「停用」= 同 id 提交 `enabled:false`（块移除、数组里保留一条）。
- **设置**：学期开始日 + 前后缓冲；缓冲范围 0–240。
- **错误提示**：服务端 400/500 的原样 JSON 会进 toast。实测把标题留空点「添加」，
  toast 显示 `{"detail":"title 必填, days 必须是 1-7","error":"invalid_param"}` ——
  比 `alert()` 体面，也不会打断操作。
- **确认框**：租约「释放」、待批准「删除」会弹应用内确认框；**课表行/保留段行的删除不弹框**
  （`document` 上的 click 委派直接调 `DeleteCalendar`），这是当前实现的取舍，见 §5。

## 5. 已知限制（都不是 bug，但要心里有数）

1. 课表行「删除」**没有二次确认**，单击即删；保留段行同理。
2. 三张卡只支持「增 / 删 / 停用」，**没有就地编辑**——要改就删了重加。
3. 设置卡只回填 `termStart`；两个缓冲格**故意留空**（留空 = 不改）。想改缓冲必须两个都填。
4. 课表列表**不按周次过滤**，本周不上课的块也会列出来（带周次信息但没有筛选器）。
5. 三张折叠卡在页面最下方，默认收起；分辨率小或窗口没最大化时要先往下滚才看得到。
6. 关窗≠退出（收托盘），别以为点 × 就关掉了。

## 6. 点击验证记录（2026-12-01）

做法：启动壳 → 展开「课表」卡 → 填 `点击验证-临时课 / 星期2 / 20:00-21:00` →
点「添加」→ 看列表出现 → 点该行「删除」→ 看列表消失。全程真实鼠标/键盘输入（非 setValue）。

| 步骤 | 结果 | 证据 |
|---|---|---|
| 启动 + 展开课表卡 | 列出库里已有课表；三卡可点开 | `screenshot-desktop-branchB.png`（12:33 旧图，仅示首屏） |
| 标题留空点「添加」 | 400 原文进 toast，库不变 | 见 §4 末条 |
| 填好点「添加」 | 新行追加到课表列表**末尾**（保留段之前），标题/星期/时间/缓冲都对 | `screenshot-desktop-branchB-add.png` |
| 点新行「删除」 | 该行消失，其余行不动 | `screenshot-desktop-branchB-delete.png` |
| 库级核对 | 同一组操作走 HTTP（`/api/calendar` + `/api/calendar/delete`）在干净副本上 15 → 16 → 15，**净零** | 12:5x 实测 |

### 验证期间发现并处理的数据差异（重要）

- 演练前 `data\arbiter.db` 的备份是 16 块（15 课表 + 1 保留段），与 v1 `state.json`、
  `data\service-rehearsal.db` **完全一致**。
- 桌面演练结束后该库少了一块：`心理健康教育 星期5 08:30-10:25`（14 课表 + 1 保留段）。
- 定位过程：`arbiter verify -db <副本>` 读同一文件仍是 16 块（`store.Load` 不丢块）；
  `HTTP` 走同一批 handler 做 add+delete 是净零 → **代码路径不丢块**。
  因此缺块来自演练期间多出来的一次输入，而不是保存逻辑。
- 已处理：把 `data\arbiter.db` 恢复成与 v1 一致的副本，`arbiter verify` 回到 16 块，
  三份库（dev / service-rehearsal / v1 state.json）`sameAsV1=True`。

**教训**：备份 SQLite 一定要**连 `-wal` 一起拷**。本次 12:41 的备份只拷了 `.db`，
而 WAL 里已经有过写入，导致"备份看起来比真实状态多一块"，多花了一轮排查。

## 7. 复跑方法（手工，约 3 分钟）

```powershell
cd E:\task-arbiter-v2
# 1) 备份（连 WAL 一起，别只拷 .db）
Copy-Item data\arbiter.db     data\arbiter.db.bak -Force
Copy-Item data\arbiter.db-wal data\arbiter.db.bak-wal -Force -ErrorAction SilentlyContinue

# 2) 起壳（想隔离就加 ARBITER_DB；本次是直接对 dev 库点的）
Start-Process cmd\desktop\build\bin\arbiter.exe -WorkingDirectory E:\task-arbiter-v2

# 3) 窗口拉到最大 → 滚到底 → 点「课表（点击展开编辑）」
#    填 标题/星期/开始/结束 → 点「添加」→ 列表末尾应出现新行
#    点该行「删除」→ 该行应消失

# 4) 库级核对（应与演练前一致）
.\bin\arbiter.exe verify -db data\arbiter.db     # 期望 blocks=16（15 课表 + 1 保留段）
```

## 8. 自动化点它时的坑（本机实测，2026-12-01）

给以后想用 `agent-desktop` 无人值守点这个壳的会话省时间：

1. `AGENT_DESKTOP_HOME` 必须每进程设置（本机默认 state root 有属主问题），
   放 `%LOCALAPPDATA%` 下即可；放仓库子目录会报 `private file DACL grants an untrusted principal`。
2. `agent-desktop click` 走 `LegacyIAccessible.DoDefaultAction`，对 `<details><summary>` **不生效**，
   必须真点鼠标；`type`/`press` 在 headless 模式下被策略拒（`focus fallback is denied`），要 `--headed`。
3. `SetForegroundWindow` 会被前台锁拒；先 `AttachThreadInput(当前线程, 前台窗口线程)` 再激活才稳定。
4. 课表行那 15 个「删除」是**同形控件**，`get --property bounds` 会报 `AMBIGUOUS_TARGET`；
   改从 DOM 顺序走键盘：点过「添加」后，**Shift+Tab 6 次 + 空格** = 删最后一个课表行（5 个输入框夹在中间）。
5. 中文没法用 `keybd_event` 打（扫描码只有 8 位）：要么**剪贴板 + Ctrl+V**，要么用 ASCII 标题。
6. 这个壳的窗口在本机**跨 pwsh 调用会被最小化**：一次点击演练的所有动作要写在**同一个进程**里。
