# 交接卡 · 2026-12-01 18:37 · 通宵批次汇总（切换后首夜）

> 用途：换会话/新模型接手时的**状态快照**。项目入口先读根 `HANDOFF.md`；
> 本文只写状态、路径、命令、坑；详细证据在 `PROGRESS.md`「2026-12-01 夜间（18:00–）」节。

## 一句话状态

v2 自 15:18 正式切换后在 8787 稳定运行（`0.0.1-dev`）；今晚（18:00–）完成 T1 基线、T2 便携包、
T3 取色器真机验证、T4 指针异常修复、T5/T6 模块化批次 1/3、T11 NSIS 验收、T7 文档同步；
**代码/文档改动均已合并到 `846e1c2`（本工作树基线）**，T2 的 zip 产物在 `E:\task-arbiter-v2\dist\`（构建产物，不入库）；
剩 T8（中午窗口）/T9 终验/T10（被 T9 挡）与 PENDING-FIXES。

## 今晚做了什么（可核对）

| 任务 | 结果 / 证据 |
|---|---|
| T1 基线 | HEAD `9e574f5`；`go vet`=0、`go test -p 1 ./...` 6 包 ok、`ab_compare` 46/0、calmath 60/0 |
| T2 便携包 | `E:\task-arbiter-v2\dist\arbiter-0.0.1-dev-703591d-win64.zip` **6,850,580 B**（18:01:09）；解压冒烟通过 |
| T3 取色器 | WebView2 in-window Chromium 弹窗（350×377、失焦即关、只有 RGB 无 hex）；周一 `高等代数 color='#123456'` 落库；截图 `docs/screenshot-desktop-colorpicker.png` |
| T4 指针异常 | 真机复现 ALT+TAB 粘住（块跟手、不落库）→ 修 `blur` 仅 `drag` 非空 + 700ms + `hasFocus`，`pointermove` 里 `buttons===0` 收尾；正常拖拽 3 次落库、572ms 抢前台仍存活；calmath 60→68；合并 `233824d` |
| T5 模块化 1 | `cmd/desktop` 依赖 `arbiterAPI` 五方法、`internal/` 零改动；合并 `59ec288` |
| T6 模块化 3 | `scripts/ArbiterTools.psm1/.psd1`，两个脚本保留兼容 shim、8 调用方零改动；`rollback`/`cutover` 干跑 exit 0；合并 `846e1c2` |
| T11 NSIS | `cmd\desktop\build\bin\arbiter-amd64-installer.exe` 8,628,151 B、FileVersion 0.0.1、未签名；用户实装 `C:\Program Files\wangzimu2007\arbiter` 验收通过 |
| T7 文档 | `PROGRESS.md` 夜间节 + `docs/V2-COMPLETE-REPORT.md` §1.2/§4 + `docs/PENDING-FIXES.md` 核销与新增 + `HANDOFF.md` + 本卡 |

## 明早要看什么（按优先级）

1. `docs/PENDING-FIXES.md` **2026-12-01 18:35 段**：首条 P1 = 桌面壳每 5s 拉 `nvidia-smi`/`tasklist`
   弹控制台抢前台 477–582ms（`internal/adapters/probes_windows.go:122/:180`，修法 `HideWindow`），
   它是拖拽被打断的根因，也影响所有 GUI 自动化。
2. **T9 终验**：合并后尚未统一重跑全量闸门 → `go build ./...` / `go vet ./...` / `go test -p 1 -count=1 ./...` /
   `python scripts\ab_compare.py`（46/0）/ `node cmd\desktop\frontend\calmath.test.js`（68）。
3. `/api/health` → `0.0.1-dev`、`/api/state` 看 `mode`/`leases`（数字会变：15:18 是 44 任务/0 租约，
   18:3x 是 46/1，别拿旧数当基线）；`/api/health` 应稳定、`TaskArbiterV2` 应 Running。
4. 下一块大活 = 模块化**批次 2**（`internal/api` 拆子包，风险最高、必须独占总线），计划见
   `docs/PLAN-MODULARIZATION.md`；CI 入库仍缺 token `workflow` scope。
5. 未验证清单：`PROGRESS.md` 夜间节 V1–V4（统一闸门 / 远端抢鼠标 / repeat-wrap 需 8788 / 取色器无 hex）。

## 回滚命令

```powershell
cd E:\task-arbiter-v2
.\scripts\rollback-to-v1.ps1 -Confirm   # 卸服务 → 拉起 Python v1 → 校验 /api/state，<60s
```

- 快照：`D:\AI\task-arbiter\data\state.json.bak-20261201-151841`（31,834 B）
- v1 `state.json` 全程只读，回滚不涉及数据恢复。

## 坑（别重走）

- `E:\task-arbiter-v2\data\arbiter.db` 是**生产库**：只读/副本使用，测试 `ARBITER_DB` 指 scratch；
  备份 SQLite 必须带 `-wal/-shm`（或先 checkpoint），只拷 `.db` 会得到"多一块"的假备份。
- `bin\arbiter.exe` 被服务占用 → **不能重建**；验证用 `go build ./...`，桌面壳产物可重建。
- 前端 `index.html` 改完必须**真机回归一次拖拽**（§9.8 监听器互相打架；§9.10 是 ALT+TAB 异常路径）。
- 壳每 5 秒自抢前台 ~0.5s：GUI 自动化时别误判成自己的问题；这也解释了为什么 T4 用 700ms 延迟而非立即 abort。
- 8788 演练实例当前没起 → `rehearse-wrap.ps1` 干跑 exit 1 属环境问题（改前同样），不是回归。
- `check-bom.ps1` 只扫 `.ps1`，今晚新增 `.psm1/.psd1` 不在其覆盖内（两者实际带 BOM）。
