# 模拟器前台检测（ADB，可选，默认关闭）

## 是什么

MuMu / 雷电等 Android 模拟器在 Windows 里只是一个进程；`task-arbiter` 默认只按 Windows
进程名识别游戏。开启本功能后，服务会执行：

```text
adb [-s <serial>] shell dumpsys window
```

解析 `mCurrentFocus` / `mFocusedApp`，把模拟器内部当前前台包名/Activity 作为**设备事实**
暴露在：

- `GET /api/devices` 与 `GET /api/state.devices` 的 `adb` 字段；
- 桌面端「设备」页新增「模拟器前台（ADB）」块（仅启用后显示）。

**只展示，不参与租约/准入**；不改变现有前台槽位语义。

## 配置（两种方式，settings 优先）

设置（POST /api/settings）：

```json
{
  "adbForegroundEnabled": true,
  "adbPath": "C:\\Program Files\\Netease\\MuMu\\...\\adb.exe",
  "adbSerial": "127.0.0.1:16384"
}
```

- `adbPath` 空 = 用 PATH 里的 `adb`；
- `adbSerial` 空 = 自动选 `adb devices` 里第一个 `state=device` 的设备（多开时建议显式指定）；
- 修改设置后最多等一个设备快照 TTL（8s）生效，**不需要重启服务**。

环境变量兜底（适合 serve/临时实例）：

| 变量 | 含义 |
|---|---|
| `ARBITER_ADB_FOREGROUND=1` | 启用（1/true/yes/on） |
| `ARBITER_ADB_PATH` | adb 路径，默认 `adb` |
| `ARBITER_ADB_SERIAL` | 目标设备串号；空=自动 |
| `ARBITER_FOREGROUND_PATTERNS` | 覆盖默认前台进程模式（逗号/分号/空格分隔；默认 `yuanshen,genshinimpact,zenlesszonezero,starrail`） |

## 响应示例

```json
"adb": {
  "enabled": true,
  "ok": true,
  "serial": "127.0.0.1:16384",
  "package": "com.miHoYo.hkrpg",
  "activity": "com.miHoYo.hkrpg.MainActivity",
  "focus": "com.miHoYo.hkrpg/com.miHoYo.hkrpg.MainActivity"
}
```

失败时 `ok=false`，`error` 给出原因（无在线设备 / adb 报错 / 输出里没有可识别组件），
其它设备分类不受影响。

## 已知限制

- 只对 `adb` 可达的模拟器/真机有效；Windows 本机游戏仍走进程名检测。
- 多开模拟器需要显式 `adbSerial`，否则只取第一个在线设备。
- `dumpsys window` 在部分系统/模拟器上输出格式可能变化；解析失败只降级 adb 字段。
- 该字段是**模拟器内部前台应用**，不等价于 Windows 当前前台窗口；两者不要混用。
- 启用后每 8s 最多执行一次 adb（与设备快照 TTL 一致），开销可忽略；adb 卡住有 3s 超时。

## 排障：`enabled=true` 但 `ok=false`

最常见是「模拟器没开 ADB 调试」：用配置里的 adb 执行 `adb devices`，输出只有
`List of devices attached` 没有 `device` 行。处理：

1. 在 MuMu/雷电设置里开启 **ADB 调试 / 开发者选项**；
2. 确认 `adb devices` 能看到 `127.0.0.1:xxxxx device`（MuMu 常见端口 16384）；
3. 多开时在设置里填对应的 `adbSerial`。
4. 仍不行时把 `adbPath` 指到模拟器自带 adb（如 MuMu 的
   `<MuMu安装目录>\nx_device\<版本>\shell\adb.exe`），避免 PATH 里的旧 adb 版本不兼容。

服务端只读 `adb devices` 与 `dumpsys window`，不会主动 `adb connect`、也不会改动模拟器。

## T3 增强（2026-12-03）

- `adb.devices[]`：多开模拟器逐个查询（最多 4 台），每台带 serial/package/activity/game/ok/error。
- `adb.game`：包名映射原神/星铁/绝区零/崩坏3/鸣潮。
- `adb.emulator` + `adb.windowsForeground`：用 GetForegroundWindow 交叉校验；只有模拟器窗口
  真的在 Windows 前台才为 true（防止后台模拟器误判）。
- 设置页新增「模拟器前台（ADB）」卡片：启用开关、adb 路径、串号、`adbForegroundAdmission`
  与「测试一次（只读）」。
- 准入：`adbForegroundAdmission=true` 且 adb.OK + windowsForeground 时，把
  `adb:<package>` 并入 ProbeResult.Foreground；默认关闭，关闭立即恢复原行为。

## 2026-12-03 18:47 真机验证（MuMu）

- MuMu 实例：pid 30340，`is_android_started=true`，ADB 端口 16384 监听；
- `MuMuManager adb -v 0 -c connect` → already connected；`adb devices` → `127.0.0.1:16384 device`；
- 服务 `/api/devices.adb`：`ok=true`，serial=`127.0.0.1:16384`，
  package=`org.aquamarine5.brainspark.chaoxingsignfaker`（超星签到工具），activity 同上；
- 当前前台不是游戏，因此 package→game 映射路径尚未触发（代码/接口已验证，游戏映射待游戏在前台时复验）；
- 验证时 Signin-Evening 租约正在运行，未启动/关闭模拟器、未切前台/未操作游戏。
