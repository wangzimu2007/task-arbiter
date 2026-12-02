# DEVICES · 设备事实层（T48）

> 状态：**已实现，只做「展示 + 警告」，不参与任何准入判定**。
> 代码：`internal/devices/` · API：`GET /api/devices` 与 `/api/state.devices`（同一份）·
> 前端：桌面端「设备」卡片 + `cmd/desktop/frontend/devices.test.js` · harness 场景 `t48-devices`。
>
> 本文记录字段口径、数据来源与已知限制、警告规则、为什么暂不进准入，以及 T49 的衔接计划。

---

## 1. 为什么有这一层

任务调度要回答「现在这台机器能不能跑前台/GPU 任务」。已有探针只给 VRAM / RAM / CPU / 前台进程
四个数字；但真实环境里还有：

- 多张 GPU（核显 + 独显 + 软件适配器 + Hyper-V/WSL 的重复适配器），哪张是独显、剩余显存多少；
- 磁盘快满了（数据/日志/模型放不下）、电池快没电、计量网络/VPN 在用、锁屏/远程桌面；
- Hyper-V/WSL 是否占着虚拟化、Defender 是否正在扫、Windows Update 是否在装。

T48 的目标是**先把事实摆出来并提示风险**，为 T49「多卡按卡分配」打基础；**不改变准入**。
真实数据先跑一段时间、确认可靠性之后，才讨论是否把某几项纳入门限（那是另一个任务，需要单独评审）。

**硬约束**：`Admit` / `Allocate` / `acquire` 完全不读本层数据。注入或不注入设备数据，准入结果
必须逐字节一致（`internal/api/devices_test.go::TestAdmissionUnaffectedByDevices` 断言）。

> **T49 更新（2026-12-02）**：这条硬约束在 T49 起有**明确例外**——多卡 / 只有核显的机器上，
> 同一份 `GPUs[]` 会参与「按卡准入」（`internal/gpucards`，见 `docs/GPU-CARDS.md`）。
> 单卡机器、`-probe fake`（设备层禁用）与非 Windows 仍走旧的聚合路径，准入结果不变——
> 上面的断言对这些路径继续成立。

---

## 2. 数据形状

`GET /api/devices` 返回顶层就是下面这个对象；`GET /api/state` 把它放在顶层 `devices` 字段。
两个端点同一份实现（`apibase.Server.DeviceSnapshot`），只是 `/api/devices` 便于脚本单独取。

```jsonc
{
  "ok": true,                 // 本轮至少拿到一类事实
  "platform": "windows",
  "at": "2026-12-02T13:20:00+08:00",
  "durationMs": 73,
  "gpus": [ /* GPU */ ],
  "gpusAvailable": true,
  "gpuSource": "dxgi",        // dxgi / nvidia-smi / 空
  "gpuDuplicates": 2,         // 同型号重复适配器个数（见 §3.1）
  "disks": [ /* Disk */ ],
  "disksAvailable": true,
  "power": { /* Power */ },
  "network": { /* Network */ },
  "session": { /* Session */ },
  "virtualization": { /* Virtualization */ },
  "security": { /* Security */ },
  "audio": { /* Audio */ },
  "warnings": [ /* Warning */ ],
  "errors": ["security: ..."] // 本轮失败的探测（排障用）
}
```

**所有分类都带 `available` / `known` 标记**：拿不到就是 `false` + `error` 说明，
数值字段尽量用**指针**（JSON 里 `null` = 未知）。前端据此显示「不可用」，**不会把未知画成 0**。

### 2.1 GPU

| 字段 | 说明 |
|---|---|
| `index` | DXGI 枚举序号 |
| `name` | `DXGI_ADAPTER_DESC.Description` |
| `vendor` | `nvidia` / `amd` / `intel` / `microsoft` / `other`（由 PCI VendorId 映射） |
| `vendorId` / `deviceId` | PCI 厂商/设备号 |
| `kind` | `discrete` / `integrated` / `software` / `unknown` |
| `integrated` / `software` | 同上语义的布尔便捷字段 |
| `dedicatedVramGB` / `sharedVramGB` | DXGI 报告的专用 / 共享显存（GiB，1 位小数） |
| `luid` | `0xHIGH:LOW`（DXGI LUID）—— T49 多卡按卡分配时的稳定标识 |
| `duplicate` | 同型号重复适配器（见 §3.1） |
| `available` / `error` | 单卡描述是否读成功 |
| `nvidia` | nvidia-smi 细节（可能缺省）：`tempC` / `powerW` / `powerLimitW` / `memoryTotalMB` / `memoryUsedMB` / `utilPct` / `encoderPct` / `decoderPct`。`[N/A]` 等占位值 → `null` |

### 2.2 Disk

`path`（`C:\\`）、`letter`（`C:`）、`label`、`filesystem`、`driveType`
（`fixed` / `removable` / `remote` / `cdrom` / `ramdisk` / `unknown`）、`totalBytes`、`freeBytes`、
`freePct`（1 位小数）、`lowSpace`（是否 < 5%）、`available`/`error`。

### 2.3 Power

`available`、`ac`（是否交流电）、`acKnown`、`batteryPresent`、`batteryPercent`（null=未知）、
`batteryCharging`、`batterySaver`、`batteryTimeLeftMin`（null=未知/不适用）。

### 2.4 Network

顶层：`available`、`connected`（至少一块非虚拟网卡 Up）、`meteredKnown`、
`meteredSource`（`registry-default-media-cost` / `unavailable`）、`adapters[]`。

每个适配器：`name`、`description`、`type`（`ethernet` / `wifi` / `vpn` / `virtual` / `other`）、
`up`、`linkSpeedMbps`（0=未知）、`mac`、`vpn`、`virtual`、`metered`、`meteredKnown`。

### 2.5 Session

`available`、`locked`/`lockedKnown`（活动控制台会话是否锁屏）、`remote`/`remoteKnown`
（是否 RDP 会话）、`idleSeconds`（null=取不到；服务在 Session 0 时不代表用户桌面）、
`displayOff`/`displayOffKnown`（**T48 恒不可用**，见 §3.5）、`connectState`（WTS 原始值）。

### 2.6 Virtualization

`available`、`vtFirmwareEnabled`/`VTFirmwareKnown`（固件虚拟化，等价 VT-x/AMD-V 已启用）、
`hyperVPresent`/`HyperVKnown`（vmcompute/vmms 在跑）、`hyperVInstalled`（服务/组件存在）、
`whpxAvailable`/`WHPXKnown`（`WinHvPlatform.dll` 存在）、`wslRunning`/`WSLKnown`、
`processes`（命中的进程名）。

### 2.7 Security

`available`、`defenderScanning`/`DefenderScanningKnown`、`defenderProcessCpuPct`（占单核百分比）、
`defenderRealtime`/`DefenderRealtimeKnown`、`windowsUpdateBusy`/`WindowsUpdateBusyKnown`、
`windowsUpdateCpuPct`、`pendingReboot`/`PendingRebootKnown`。

### 2.8 Audio

`available`、`outputBusy`/`outputBusyKnown`、`sessions`、`source`。
**T48 恒为 `available:false`**（原因见 §3.8）。

### 2.9 Warning

```jsonc
{
  "code": "disk_low",          // 稳定标识
  "level": "critical",         // info / warn / critical
  "message": "磁盘 D: 剩余 1.9%，低于 5% 阈值",  // 服务端中文兜底
  "i18nKey": "devices.warn.diskLow",            // 前端字典 key
  "params": { "disk": "D:", "freePct": 1.9, "freeGB": 19 } // 只含文案里出现的原始值
}
```

前端优先用 `i18nKey + params` 本地化（中英双语），缺 key 时回退 `message`。

---

## 3. 数据来源与已知限制

所有探测各自独立 goroutine + 独立超时（`SectionTimeout = 3s`）；单类失败/panic 只把该分类
`available=false`，**不影响其它分类**，也不会影响主流程。整体 `Snapshot()` 缓存 8s
（`DefaultTTL`），整轮采集上限 6s（`CollectTimeout`）。

缓存语义是 **stale-while-revalidate**：TTL 内直接命中缓存；**过期时立即返回上一轮快照，
同时在后台重采**——`/api/state` 的请求路径不会被 nvidia-smi（≤2s）这类探测阻塞。
进程启动后第一次调用没有旧数据，会同步采集一次（并发请求共享同一轮，不会重复探测）。
实测：稳态 `/api/state` 约 16ms；缓存过期那次也不再阻塞（后台刷新约 1s，发生在请求之外）。

### 3.1 GPU：DXGI（主）+ nvidia-smi（NVIDIA 细节）

- 主来源：`CreateDXGIFactory` → `IDXGIFactory::EnumAdapters` → `IDXGIAdapter::GetDesc`
  （syscall + COM vtable，无第三方依赖；COM 按线程 `CoInitializeEx(MTA)`，服务 Session 0 下也可枚举）。
- 降级：DXGI 失败 → 用 nvidia-smi 拼最小 GPU 列表（`gpuSource=nvidia-smi`）；
  两者都失败 → `gpusAvailable=false` + `gpusError`。
- NVIDIA 细节命令（2s 超时、`adapters.RunHidden` 隐藏窗口，不抢前台）：

  ```text
  nvidia-smi --query-gpu=index,name,memory.total,memory.used,utilization.gpu,temperature.gpu,
    power.draw,power.limit,utilization.encoder,utilization.decoder --format=csv,noheader,nounits
  ```

  老驱动不支持 `power.limit` 时自动退回 9 列；`[N/A]` / `[Not Supported]` → `null`；
  没有 nvidia-smi 时跳过，不影响其它卡。
- **核显/独显是启发式**：DXGI 只给显存，不给核显/独显标签。规则：软件适配器标志或
  Microsoft 厂商 → `software`；专用显存 < 1 GiB → `integrated`；否则 `discrete`。
  这是**展示标签**，不用于准入。
- **重复适配器**：Hyper-V / WSL GPU 分区或显示复用场景下，DXGI 会把同一张卡枚举成多条
  同名适配器（真机实测 RTX 5090 Laptop 出现 3 条，nvidia-smi 只有 1 张）。判定依据：
  nvidia-smi 的物理卡数量是权威事实；已匹配到 NVIDIA 细节的那条视为物理卡，同名其余条目标记
  `duplicate:true`，`gpuDuplicates` 计数，前端不重复展示。**没有 nvidia-smi 数据时不做任何
  标记**（宁可多列，也不误删真实多卡）。
- 未实现：`QueryVideoMemoryInfo`（按进程/进程组的显存预算）与 DXGI 1.6 适配器类型；
  当前用 nvidia-smi 的 `memory.total/used` 表达 NVIDIA 卡的显存。

### 3.2 磁盘

`GetLogicalDrives` → 每盘 `GetDriveType` / `GetDiskFreeSpaceEx` / `GetVolumeInformation`。
跳过无根目录与无介质的 CD-ROM；可移动/网络盘照常列出（带类型标记）。
**读写吞吐未实现**（可选字段，不在 T48 范围；`IOCTL_DISK_PERFORMANCE` 通常需要管理员权限）。

### 3.3 电源

`GetSystemPowerStatus`：`ACLineStatus` / `BatteryFlag`（充电中、无电池）/ `BatteryLifePercent`（255=未知）/
`SystemStatusFlag`（节电模式）/ `BatteryLifeTime`（0xFFFFFFFF=未知）。台式机无电池时
`batteryPresent=false`、`batteryPercent=null`。

### 3.4 网络

- 适配器：`GetAdaptersAddresses(AF_UNSPEC)` 原生枚举，跳过回环；链路速率取
  `TransmitLinkSpeed`/`ReceiveLinkSpeed`（**未知值 `0xFFFF...` 归一为 0**）。
- 类型/ VPN 判定是启发式：IfType（6 以太 / 71 Wi-Fi / 23 PPP / 131 隧道）+ 名称/描述关键词
  （Tailscale / WireGuard / TAP / Hyper-V / vEthernet / WSL …）；回环不列。
- **计量（metered）**：注册表 `NetworkList\DefaultMediaCost` 的**按媒体类型默认值**
  （1=不计费，2=计量），`meteredSource=registry-default-media-cost`；这是规范允许的兜底
  （COM 或注册表任选）。**逐网络的「设为按流量计费」开关需要 NetworkListManager COM，
  T48 不实现**：因此 `meteredKnown` 只在媒体默认值可读时为 true，Wi-Fi 具体网络被手动标
  计量时可能漏报。前端会显示计量识别来源，不假装精确。

### 3.5 会话

`WTSGetActiveConsoleSessionId` + `WTSQuerySessionInformation(WTSConnectState /
WTSClientProtocolType)`，空闲秒数用 `GetLastInputInfo` + `GetTickCount64`。

- 锁屏：活动控制台会话状态为 `WTSDisconnected`（4）视为锁屏；`Active/Connected`（0/1）为未锁屏。
- 远程：`WTSClientProtocolType == 2`（RDP）→ `remote=true`。
- **限制**：服务模式运行在 Session 0，WTS 只能给出「活动控制台会话」的事实；`idleSeconds`
  仅当本进程就在该会话里才有值（桌面壳模式）。**显示是否关闭未实现**：需要
  `RegisterPowerSettingNotification` + 窗口消息，服务进程无窗口；字段恒为
  `displayOff=false, displayOffKnown=false`，前端显示「显示开关状态不可用」。

### 3.6 虚拟化

- 固件虚拟化：`IsProcessorFeaturePresent(PF_VIRT_FIRMWARE_ENABLED=21)`；
  若 Hyper-V 正在运行则**强制判为已开启**（Hyper-V 运行时固件虚拟化必然开启；实测 Win11 +
  Hyper-V 机器 PF21 返回 false）。
- Hyper-V 安装/运行：注册表服务键 `vmcompute` / `vmms` + 进程扫描；
  WHPX：`%SystemRoot%\System32\WinHvPlatform.dll` 是否存在（`SystemRoot` 环境变量推导，不写死）；
  WSL：`wslservice.exe` / `wsl.exe` / `vmmemWSL` 进程。

### 3.7 安全 / 维护（保守实现）

- Defender 扫描：`NtQuerySystemInformation(SystemProcessInformation)` 读每进程 CPU（任务管理器
  同源，**PPL 保护的 MsMpEng 也能读**，不需要管理员），两次采样之间算增量 / 墙钟时间，
  **占单核 ≥ 25%** 判为正在扫描；首次采样会自动补 200ms 短窗口，避免第一份快照永远 Unknown；
  进程不存在 → 明确「未扫描」。`NtQuerySystemInformation` 不可用时退回 `OpenProcess +
  GetProcessTimes`（此时 PPL 进程读不到，保持 Unknown）。
- Windows Update 安装：`TrustedInstaller.exe` 同样口径，阈值 **占单核 ≥ 10%**；
  另有待重启标记：WindowsUpdate `RebootRequired` / CBS `RebootPending` /
  `PendingFileRenameOperations`。
- Defender 实时保护：`Windows Defender\Real-Time Protection\DisableRealtimeMonitoring` 与策略
  `DisableAntiSpyware`；读不到 → `known=false`，不猜。
- 未使用 `Get-MpComputerStatus` / WMI（会启动 PowerShell，慢且无法完全静默约束）。

### 3.8 音频

**T48 不做 WASAPI `IAudioSessionManager2` 会话枚举**，`audio.available=false` +
`error` 说明，前端显示「不可用」。原因：COM 会话枚举在服务进程/Session 0、无默认端点、
被占用的会话状态语义上与「会议/语音占用」并不一一对应，误报成本高；规范允许「拿不到就
unavailable」。后续需要时再补（同一套 COM helper 可复用）。

---

## 4. 警告口径（warnings）

阈值常量在 `internal/devices/types.go`，前端只负责显示。**所有警告都只提示，不参与准入**。

| code | level | 触发条件 | i18n key |
|---|---|---|---|
| `disk_low_target` | critical | 任务目标盘（数据库/日志所在盘）剩余 < 5% | `devices.warn.diskLowTarget` |
| `disk_low` | critical | 任一其它磁盘剩余 < 5% | `devices.warn.diskLow` |
| `battery_low` | warn | 电池供电且电量 < 30% | `devices.warn.batteryLow` |
| `power_saver` | info | 节电模式开启 | `devices.warn.powerSaver` |
| `metered_network` | warn | `up && metered && meteredKnown` 的接口在用 | `devices.warn.meteredNetwork` |
| `vpn_active` | info | VPN 接口 Up | `devices.warn.vpnActive` |
| `session_locked` | info | 当前控制台会话锁屏（可安全跑前台任务） | `devices.warn.sessionLocked` |
| `session_remote` | warn | 当前是远程桌面会话 | `devices.warn.sessionRemote` |
| `gpu_hot` | warn | NVIDIA 温度 ≥ 85°C | `devices.warn.gpuHot` |
| `gpu_power_high` | warn | NVIDIA 功耗 ≥ 上限 90% | `devices.warn.gpuPowerHigh` |
| `no_discrete_gpu` | info | 只有核显/软件适配器（只提示，不改准入） | `devices.warn.noDiscreteGPU` |
| `gpu_unavailable` | info | GPU 探测整体不可用 | `devices.warn.gpuUnavailable` |
| `defender_scanning` | info | Defender 正在扫描 | `devices.warn.defenderScanning` |
| `windows_update_busy` | info | Windows Update 正在安装 | `devices.warn.windowsUpdateBusy` |

- 「任务目标盘」= `store.DB.Path()` 所在盘（任务日志、备份、历史 CSV 都写这里），
  由 `apibase.Server.DeviceSnapshot` 传给 `BuildWarnings`；没有任务目标路径时只按盘符做通用告警。
- 同一块盘只会出现一条告警（目标盘优先用 `disk_low_target`）。
- 阈值与前端展示口径同源；改阈值必须同步 `internal/devices/types.go`、`docs/DEVICES.md`、
  前端 `devices.test.js` 的断言。

---

## 5. 为什么暂不进准入

1. **数据可靠性还在观察期**：核显/独显是启发式、计量网络只有媒体默认值、会话字段在服务
   Session 0 下有语义限制——这些数据「展示 + 人工判断」足够，直接当拒绝理由会误伤。
2. **兼容性约束**：v1 契约要求 `/api/state` 只增字段、准入行为逐字节一致；把设备数据接进
   `Admit` 是行为变更，必须单独设计 A/B 对照与回滚。
3. **演示/展示优先**：T48 先把事实与警告摆给用户；T49 才讨论「多卡按卡分配」这种真正需要
   设备事实的调度能力。
4. **已用测试锁定**：`TestAdmissionUnaffectedByDevices` 用「设备数据齐全 + 多条告警」与
   「无 devices 字段」两组状态做同样的建任务 + acquire，断言状态码/ok/租约资源/租约数量/
   任务字段/`tasksByPriority`/`mode` 完全一致。

---

## 6. 后续计划（T49）

- **多卡按卡分配**：用 `gpus[].luid` 作为稳定标识，把「任务要在哪张卡上跑」写进 acquire /
  placement（当前只有整体 `gpu` 槽位与 VRAM 账本）；重复适配器按 LUID 去重。
- **显存预算**：补 DXGI `QueryVideoMemoryInfo`（`IDXGIAdapter3`）拿每卡 budget/usage，
  与 nvidia-smi 的 `memory.total/used` 交叉校验。
- **物理卡识别**：区分真·多卡 vs Hyper-V/WSL 重复适配器的更可靠信号（DXGI 1.6 / 显示输出），
  再决定是否把 `duplicate` 收窄。
- **是否纳入门限**：电池/低磁盘/锁屏等是否影响准入需单独评审（例如「任务目标盘 < 2% 时拒绝
  写大文件任务」），必须走 A/B 对照与回滚方案，不在 T48 内做。

---

## 7. 排障

| 现象 | 可能原因 / 处理 |
|---|---|
| 设备卡显示「不可用」 | 非 Windows / 探针未注入（`-probe fake`）/ 首轮探测全部失败。看 `errors[]` 与 `devices.reason` |
| `gpusAvailable=false` | DXGI 枚举失败且没有 nvidia-smi；看 `gpusError`（服务 Session 0 一般也支持 DXGI 枚举） |
| GPU 重复出现多条 | 预期：Hyper-V/WSL/显示复用。`duplicate:true` + `gpuDuplicates`；前端只列非重复项 |
| nvidia-smi 字段全 null | 没有 nvidia-smi / 当前驱动不支持该列（如笔记本 `power.limit` 返回 `[N/A]`） |
| `meteredKnown=false` | 注册表 `DefaultMediaCost` 读不到（权限/精简系统）；不代表网络不计费 |
| `session.available=false` | 没有活动控制台会话（无人登录 / 无控制台）；服务模式下属正常 |
| `security.defenderScanningKnown=false` | 首次采样拿不到 CPU 增量（进程刚启动）；8s 缓存过期后的下一轮会有读数 |
| `audio.available=false` | T48 未实现 WASAPI 枚举（见 §3.8），属预期 |
| `/api/devices` 405 | 只支持 GET |
| `/api/state` 变慢 | 只有进程启动后**第一次**请求会同步采集（nvidia-smi ≤ 2s + 原生探测）；之后命中 8s 缓存，过期时先返回旧快照并后台刷新，不再阻塞请求路径 |

**手工验证**（临时实例，不碰生产库/服务）：

```powershell
go build -o $env:TEMP\arbiter-t48.exe .\cmd\arbiter
# 隔离 PROGRAMDATA/LOCALAPPDATA/数据目录，随机端口，-probe real
& $env:TEMP\arbiter-t48.exe serve -addr 127.0.0.1:18831 -db $env:TEMP\t48.db
Invoke-RestMethod http://127.0.0.1:18831/api/devices
Invoke-RestMethod http://127.0.0.1:18831/api/state | Select-Object -ExpandProperty devices
```

**真机验收记录（2026-12-02，本机）**：

- GPU：RTX 5090 Laptop（独显，23.6 GB，LUID 匹配，nvidia-smi 细节在线）+ Intel 核显；
  DXGI 另有 2 条同型号重复适配器已标记；Software 适配器 1 条。
- 磁盘：4 块 NTFS 固定盘；其中 2 块剩余 < 5%，自动产生 2 条 `disk_low` critical 警告。
- 电源：电池供电 79%（未触发低电量）；网络：7 个接口（有线 Up、WSL 虚拟、Wi-Fi 断开），
  计量识别来自注册表；会话：未锁屏、本地、空闲数秒；虚拟化：Hyper-V/WHPX/WSL 均在运行；
  安全：Defender 已知未扫描、实时保护开、存在待重启标记；音频：不可用（预期）。
- `/api/devices` 与 `/api/state.devices` 逐字节一致；`/api/state` 其它字段未受影响。
