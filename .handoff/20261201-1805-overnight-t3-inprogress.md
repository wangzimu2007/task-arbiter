# 交接卡 · 2026-12-01 18:0x · 通宵 T3 进行中（防压缩丢失）

> 用途：上下文压缩后只保留摘要，这张卡是**唯一的精确恢复点**。压缩后先读本卡 + `D:\AI\overnight-dev\STATUS.md`。

## 一句话

今晚开发已接入 `D:\AI\overnight-dev\plan.json`（11 任务）；**T1 已完成**、**T3 进行中**（原生取色器真机验证，卡在坐标问题）、T4 未开始。用户要求在 **19:30 前**把 T3+T4 做完。

## 计划状态（`planctl status`，2026-12-01 18:0x）

```
counts = {"done":1, "todo":9, "doing":1}
T1  done   owner=lead（基线：HEAD=9e574f5, vet=0, 6 包 ok, AB 46/0, JS 60/60, 8787=v2 0.0.1-dev pid=61728）
T3  doing  owner=lead  lease_until=18:57:34
其余 todo
```

计划文件：`D:\AI\overnight-dev\plan.json`（`plan_hash` 最近一次 init 后的值；改动后要 `tools\planctl.cmd validate/init/render`）
**注意**：planctl 一律用 `tools\planctl.cmd`（系统 `python` 是商店占位符）。

## T3 卡在哪（关键，别重走弯路）

目标：编辑面板里点原生 `<input type=color>`（a11y 名字「任意颜色」），选一个非色板颜色 → 保存 → 库里 `color` 等于所选值。

现场：
- 桌面壳 pid **38416**，窗口 `w-54725222`，`ARBITER_DB=E:\task-arbiter-v2\.tmp-gui\scratch.db`（副本库，**绝不能碰 data\arbiter.db 生产库**）
- 课表卡已展开，编辑面板已打开（有「保存」「取消」）
- 取色器 a11y 引用名是「任意颜色」，`get --property bounds` 返回 **`x=798 y=2273 w=39 h=34`**
- **y=2273 超出屏幕高度 2160 → 它在折叠线以下，我的点击落空，没有弹对话框**（所以 `list-windows` 里只有 arbiter/DSH/ToDesk，没有取色器窗口）

下一步（改法）：
1. 先把编辑面板滚进视野：鼠标移到底部空白处滚轮向下（`mouse_event 0x0800, delta=-120 的 uint 形式 4294967176`），或用键盘 `End`/`PageDown`（先点一下页面空白聚焦）。
2. 重新 `find --name 任意颜色` + `get bounds`，确认 `y < 2100` 再点。
3. 点开后在 `list-windows` 里找新出现的对话框（Chromium 的取色器可能是 in-window popup，不一定新窗口），截图判断形态（screenshot --screen 0）。
4. 选一个不在 16 色板里的颜色（色板：`#2f9e44 #1971c2 #e8590c #7048e8 #c2255c #0b7285 #a61e4d #5f3dc4 #2b8a3e #d9480f #0c8599 #862e9c #b35c00 #1864ab #087f5b #a61b1b`），保存，然后用 python 读副本库该块 `color` 是否等于所选值（小写 #rrggbb），并确认面板/网格预览同步。
5. 若取色器是原生 Windows 对话框：键盘 `Tab` 到 Hex 字段输入，或放弃精确选色、如实记「弹窗能打开但选色需人工」并 block/finish 带说明（**不要假装通过**）。

## T4 怎么接（T3 之后）

`planctl claim --task T4 --owner lead`；内容：拖拽中 ALT+TAB 切走再回来，确认块停住、`drag` 复位、松手不落库；
必要时补「仅 `drag` 非空才生效的 blur」+ 加断言。**任何监听器改动必须真机回归一次正常拖拽**（历史坑：`lostpointercapture`/`blur` 曾误杀拖拽，见 `docs/DESKTOP.md` §9.8）。

## 资源与收尾

- 租约：`lease-0838d859`（task `task-e919aa72`，到 19:27）→ **做完 T3/T4 立刻 `POST /api/release {id:task-e919aa72, result:ok}`**
- 副本库与临时脚本在 `E:\task-arbiter-v2\.tmp-gui\`（`ui.ps1` 真鼠标/真键盘助手）→ 收尾删除
- 完成 T3/T4 后：`planctl finish --task T3/T4 --owner lead --evidence ...`，再更新 `PROGRESS.md` / `docs/DESKTOP.md`（T3/T4 结论）、`D:\AI\overnight-dev\STATUS.md`
- 之后按 plan 继续 T2/T5/T6/T7/T9（都是后台活，不需要前台）；T8 中午；T10 有硬闸不会自动跑

## 今晚不变的事实

- 8787 = **Go v2**（pid 61728），v1 Python 已停；计划任务全走 `wrap-task.ps1`（默认 8787）
- `bin\arbiter.exe` 被服务锁 → **不能重建**；桌面壳 `cmd\desktop\build\bin\arbiter.exe` 可以重建
- `data\arbiter.db` 是生产库 → 测试一律副本
- 安装包：新版装在 `C:\Program Files\wangzimu2007\arbiter`（0.0.1），旧的已清干净
- 定时：谷时开工/切换提醒/非谷时轻检查三条已暂停；课表两条（2027）保留；通宵 tick 投递到已有会话

---

## 更新 · 18:14（T3 已完成，T5 已合并，T4 进行中）

```text
planctl counts = {"done":5, "doing":1, "todo":5}
done  = T1(基线) / T2(便携包) / T3(取色器) / T5(desktop 接口化) / T11(NSIS)
doing = T4（worker-t4，worktree D:\AI\overnight-dev\.overnight\worktrees\T4-w4）
todo  = T6(脚本 psd1) / T7(文档) / T8(noon) / T9(终验) / T10(条件,被 T9 挡)

T3 结论（已独立复核，不是 worker 自述）：
  周一高等代数 cal-8905af47 days=[1] 10:40-12:15 color='#123456'；周四同名块 color=None；
  全库仅此 1 块有色；截图 docs/screenshot-desktop-colorpicker.png（已提交 5ab1752）。
  取色器 = WebView2 in-window Chromium 弹窗（独立顶层窗、失焦即关、只有 RGB 无 hex）。
T5 已合并：main = 59ec288（arbiterAPI 五方法；internal/ 零改动；Lead 复跑 build/vet/6包/AB 全绿）。
读库注意：**别拷 .db 就开**（会撞撕裂副本/JSON 错）；要么开读写连接先 PRAGMA wal_checkpoint(TRUNCATE)，
要么 db+wal+shm 一起拷且源进程已退出。逐行 try/except 解码可定位坏行。

T4 在做什么：真机测「拖到一半 ALT+TAB / 失焦」是否让 drag 粘住；若粘，加**仅 drag 非空才生效**的
blur 兜底，并必须真机回归一次正常拖拽（上次无条件 blur 把拖拽弄坏过，§9.8）。它还要把取色器限制补进 DESKTOP §5。

恢复后第一件事：`cd D:\AI\overnight-dev; .\tools\planctl.cmd status`，看 T4 是 doing/done；
若 doing 且 worker 已死：`planctl recover --task T4` 再重新派单。
```
