// Package devices 采集 Windows 设备事实（GPU / 磁盘 / 电源 / 网络 / 会话 /
// 虚拟化 / 安全 / 音频），供 /api/state 与 /api/devices 展示、并生成警告文案。
//
// 设计边界：
//
//   - **只展示 + 警告，不参与准入**。Admit / Allocate / acquire 的判定完全不读本包；
//     T48 的验收断言之一就是「有/无 devices 数据时准入结果一致」。
//   - 每类探测互相隔离：单个探测失败/超时/panic 只把该类的 available 置 false，
//     其余类别照常返回（见 collect）。
//   - **拿不到不伪造 0**：数值字段用指针或 ok/available 标记，前端据此显示「不可用」。
//   - 整体 Snapshot() 有缓存（默认 8s，见 DefaultTTL）；nvidia-smi 单独 2s 超时并走
//     隐藏窗口方式（adapters.RunHidden），不会抢前台。
//   - 非 Windows 返回空结构（各分类 available=false），不 panic。
//
// 字段口径、来源与已知限制见 docs/DEVICES.md。
package devices
