# 无感 GUI 测试（headless Edge + CDP + stub Wails 桥）

> 桌面 UI 的所有自动化回归走这一套。**不弹真实窗口、不抢前台、不移动真实鼠标、不发真实按键。**
> 目标是替代「各 worker 临时写一份 headless 脚本」的做法：脚本、场景、入口、报告都在一个地方。

## 1. 怎么跑

```powershell
# 全部场景（推荐，约 5 秒）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1

# 只列场景名，不启动浏览器
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1 -List

# 只跑一个场景（名称前缀匹配）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1 -Scenario t31

# 每个场景都留一张截图（默认只截失败场景）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1 -KeepScreenshots -OutDir .\docs

# CMD 薄包装（同一个入口）
scripts\ui-headless-test.cmd -List
```

也可以绕过 PowerShell 直接跑 Node：

```powershell
node cmd\desktop\frontend\tools\run-scenarios.mjs
node cmd\desktop\frontend\tools\run-scenarios.mjs --list
node cmd\desktop\frontend\tools\run-scenarios.mjs --scenario calendar
node cmd\desktop\frontend\tools\run-scenarios.mjs --keep-screenshots --out-dir docs
```

前提：`cmd\desktop\frontend\dist\index.html` 存在（`wails build` 的产物）。页面是直开
`file://` 的成品，不启动 Wails、不连任何服务。

### 参数

| ps1 参数 | Node 参数 | 含义 |
|---|---|---|
| `-List` | `--list` | 只列场景名与标题 |
| `-Scenario <名>` | `--scenario <名>` | 只跑一个场景（名称前缀匹配） |
| `-KeepScreenshots` | `--keep-screenshots` | 每个场景都截图（默认只截失败场景） |
| `-OutDir <目录>` | `--out-dir <目录>` | 报告/截图目录，默认仓库 `docs\` |

退出码：`0` = 全部 PASS；`1` = 有失败 / 缺 node / 缺页面 / 环境起不来。

### 产物

| 文件 | 说明 |
|---|---|
| `docs\harness-report.json` | 本次运行摘要：每条场景的 PASS/FAIL、断言数、失败明细、耗时、清理结果。**不含本机绝对路径** |
| `docs\harness-fail-<场景>.png` | 失败场景的整页截图（只在该场景失败时生成） |
| `docs\harness-shot-<场景>.png` | 加 `-KeepScreenshots` 时每个场景都留一张 |

报告里的 `cleanup` 记录每次启动的 headless 进程 pid、临时 user-data 目录是否删掉、
调试端口是否释放；`tempDirRemoved` / `portReleased` 任一为 false 都算本次运行失败。

## 2. 场景列表

| 场景 | 覆盖 |
|---|---|
| `boot` | 启动无异常、页面标题/品牌工具条、状态卡片、首次 GetState、底部统计、0 console error |
| `badge` | 徽标「保留（需批准） · 19:00–22:00」/「可用 · 高等代数 08:00–09:40」、点徽标展开保留段卡 |
| `settings` | 设置抽屉 7 组导航 id、分组切换、Esc 关闭、保存调用 `SaveSettings` 且含 termStart/缓冲/留存/AI 档位/访问布尔 |
| `calendar` | 周/日/议程三视图切换、今天/上一周/下一周、跨周导航、搜索过滤（hit/dim）、快捷键 `T`/`←`/`→` |
| `t28-popover` | 点保留段块 → 块旁弹层（字段齐全、scrollY 不变）、保存 `SaveReserved` 参数、删除二次确认（取消不删/确认才删）、Esc 关闭 |
| `t28-folds` | 租约/待批准/今日可用时段三栏目折叠、标题数量、内容区 `scrollHeight > clientHeight`、折叠/展开 |
| `t31-agenda` | 议程勾选 2 项（Ctrl 点选）→ 浮动条「已选 2 项」→ 批量删除（`DeleteCalendar` 参数）→ 取消选择；行内 `+` 打开新建并预填日期/单周；周次网格「1–8」→ `SaveCalendar.weeks` |
| `empty` | 空状态：无保留段入口、无租约/无待批准/今天没有日程、议程「未来 14 天没有日程」 |
| `narrow` | 窄屏 600×800：日历 7 列可横滚、议程勾选框走「选择」模式、浮动条不溢出视口 |
| `t18-theme` | T18 主题：7 套预设与默认选中、切深色后 CSS 变量/卡片/抽屉实际背景变化、正文/表格/抽屉/弹层/议程/折叠的对比度 ≥ 4.5、自定义强调色（setProperty + removeProperty 跟随主题）、背景三模式（纹理切换、不透明度/模糊、导入/清除）、`SaveUIPrefs` 持久化 |
| `t18-update` | T18 更新：启动检查出顶部横幅（版本号/说明/外链新窗口）、手动检查结果、未配置源提示、只提示不自动跳转/安装 |
| `t19-presets` | T19 安全档位：6 张卡片（5 档 + 自定义显示态）、当前档位高亮、风险说明表（只读不防看/off 才防看）、二次确认分级（高风险标「高风险档位」并写清后果，普通档位一般确认、取消不发请求）、`ApplySecurityPreset` 参数（name+confirm）、应用后高亮切换、手动改单项 → 「自定义（原为 X）」 |

场景数据全部由 `scenarios.mjs` 的 `baseState()` / `emptyState()` 构造（24 租约、14 待批准、
14 今日可用时段、5 门课），日期按运行当天推算并保证周次断言确定（当前周 = 第 15 周）。
T18 场景用 `state.deskPrefs` 预置本机 UI 偏好、用 `handlers.CheckUpdate` 模拟更新接口；
T19 场景用 `handlers.GetSecurityPresets` / `handlers.ApplySecurityPreset` 模拟后端
（handler 里改 `window.__stubState.settings`，页面 `GetState` 刷新后就是新设置）。

场景内可以调 `await shot('theme-dark')` 留一张定点截图（写到 `out-dir/screenshot-<name>.png`），
用于文档配图；它与失败截图（`harness-fail-*`，只做取证）是两条路径。

## 3. 原理

```
msedge --headless=new --remote-debugging-port=<随机空闲端口> --user-data-dir=<临时目录>
        │
        ├─ CDP /json/version 就绪（轮询 ≤15s）
        ├─ WebSocket 连 page 目标 → Page.enable / Runtime.enable
        ├─ Page.addScriptToEvaluateOnNewDocument   ← 注入 stub Wails 桥（下次导航前生效）
        ├─ Page.navigate file:///.../dist/index.html
        └─ Runtime.evaluate 驱动 DOM（click / input / keydown / 断言）
```

三层：

1. **CDP**（`Page` / `Runtime` / `Emulation`）：只用来导航、注入脚本、执行 JS、截图、设视口。
   **不用 `Input.dispatchMouseEvent` / `Input.dispatchKeyEvent`** —— 那是真实输入，会动真鼠标键盘。
2. **stub Wails 桥**：页面脚本调用 `window.go.main.App.<方法>()`。headless 下没有 Go 后端，
   所以在页面脚本执行前注入 `window.go = { main: { App: Proxy } }`，按构造好的 state 返回 JSON。
   页面会像跑在真桌面壳里一样渲染；`SaveCalendar/SaveReserved/DeleteXxx/SaveSettings` 等写操作
   会真的改 stub state，所以「保存 → refresh → 界面刷新」是完整闭环，而不是只看调用次数。
   所有调用记录在 `window.__stubCalls`（`{method, args}`），场景据此断言参数。
3. **DOM 合成事件**：`el.click()`、`new Event('input', {bubbles:true})`、
   `new KeyboardEvent('keydown', {key, bubbles:true})`、`new PointerEvent('pointerdown')`。
   和真实用户点击的差别只在「没有内核级输入」，页面的事件处理器照常执行。

页面在 `file://` 下没有 Wails 运行时，所以 stub 还会写 `localStorage['arbiter.onboarded.v2']`；
万一写不进去导致首次使用向导弹出，测试脚本会点「稍后」关掉（等价用户操作，不改产品代码）。

## 4. 红线

- **禁止真实鼠标/前台**：harness 只允许 headless Edge；不得为了「顺手补测」改用真实鼠标或
  把窗口拉到前台。需要真前台时先告知用户并征得同意（长任务谷时例外见 AGENTS §6）。
- **headless 只代表 DOM 行为**：字体渲染、DPI/缩放、剪贴板（`navigator.clipboard` /
  `window.runtime.ClipboardSetText`）、真实窗口拖拽、系统托盘/弹窗、Wails 事件（`window.runtime`）
  都不在覆盖范围，**仍需人眼确认**。
- 场景只断言页面自己渲染出来的 DOM，不读产品内部变量（日历脚本是 IIFE，本来也读不到）。
- 不写死本机路径：Edge 位置用候选目录 + `ARBITER_EDGE`；node 路径由入口脚本探测
  （`ARBITER_NODE` → DSH 内置运行时 → PATH）。
- 跑完不留残留：`taskkill /T /F` 整个 headless 进程树、删临时 user-data 目录、
  核对调试端口释放；进程退出 / Ctrl+C 也有兜底清理。

## 5. 加一个场景

在 `cmd/desktop/frontend/tools/scenarios.mjs` 的 `scenarios` 数组里追加：

```js
{
  name: 'my-feature',
  title: '一句话说明覆盖什么',
  // state: emptyState,                                  // 需要特殊数据时给 state 工厂
  // viewport: { width: 600, height: 800, scale: 1 },    // 需要窄屏时给视口
  run: async (page, { check, state, meta }) => {
    await page.click('#settingsOpen');
    check('抽屉打开', await page.evaluate(() => !document.getElementById('settingsMask').hidden));
    const calls = await page.stubCalls('SaveSettings');
    check('保存调用参数正确', (JSON.parse(calls[0].args[0]) || {}).termStart === meta.termStart);
  },
},
```

约定：

- `check(标题, 条件, detail)` 记断言；`detail` 只在失败时打印/写报告。
- 每个场景开始时页面会重新导航一次（stub state 复位），不需要手动注销状态。
- `page` 支持：`evaluate(fn, ...args)`、`click`、`pointerDown`、`type`、`setValue`、`press`、
  `waitFor(selector|fn, timeoutMs)`、`text/attr/prop/exists/count`、`screenshot`、
  `setViewport`、`stubCalls(method)`、`stubState()`。
- 场景结束后 harness 自动断言 `page.errors`（console error / 未捕获异常）为 0。

## 6. 故障排查

| 现象 | 原因 / 处理 |
|---|---|
| `找不到 Microsoft Edge（msedge.exe）` | 没装 Edge 或装在非常规位置。装 Edge，或设 `ARBITER_EDGE=<msedge.exe 路径>`。工具不会自动下载浏览器 |
| `找不到 Node.js` | 装 Node 18+，或设 `ARBITER_NODE=<node.exe 路径>`；入口脚本会先找 DSH 内置运行时再找 PATH |
| `CDP 未就绪` / `启动 headless Edge 失败` | ① 杀毒/策略拦了 `%TEMP%` 下写 user-data；② 端口被占（每次用随机空闲端口，极少见）；③ Edge 版本太老不支持 `--headless=new`（约 109+ 才有）。重试一次；仍失败看报错里的端口与临时目录是否释放 |
| `CDP 调用超时` | 页面卡死或渲染进程崩了。单独跑该场景复现；必要时加 `--keep-screenshots` 看失败截图 |
| `等待超时（5000ms）：...` | 断言目标没出现。先看失败截图和 `harness-report.json` 的 `failures[].detail`；900px 以下视口注意首屏外元素仍可 `el.click()`（合成事件不受遮挡影响） |
| 报告里 `cleanup.tempDirRemoved=false` | Edge 进程还占着临时目录（多半是 taskkill 没杀干净）。`Get-Process msedge` 找无主 headless 进程手动清；确认没有其它正常 Edge 窗口再动 |
| `portReleased=false` | 同上，调试端口还在监听；`netstat -ano | findstr <端口>` 找 pid 处理 |
| 控制台中文乱码 | PS5.1 输出编码问题；入口脚本已设 `[Console]::OutputEncoding = UTF8`。直接 `node` 跑时在 UTF-8 终端执行 |
| 报告/合同检查报「写死路径」 | `harness-report.json` 会脱敏成 `<abs-path>`；若手改过报告，重跑一次即可 |

## 7. 与其它门禁的关系

这套 harness 是 UI 行为层；提交前仍要跑：

```powershell
go build ./... ; go vet ./... ; go test -p 1 -count=1 ./cmd/desktop/...
node cmd\desktop\frontend\calmath.test.js      # 以及 ui/popover/onboarding/agenda 等纯函数测试
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-bom.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-hardcodes.ps1
```

纯函数测试（`*.test.js`）覆盖算术/文案；本 harness 覆盖 DOM 行为与 Wails 绑定参数；
真机外观（字体/DPI/剪贴板）仍需人眼。
