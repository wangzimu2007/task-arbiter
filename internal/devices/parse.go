package devices

import (
	"fmt"
	"strconv"
	"strings"
)

// 本文件是**纯解析/分类函数**（不碰 Windows API），为了能在任何平台单测：
//   - nvidia-smi CSV（含 [N/A] / 缺列 / 多卡）；
//   - DXGI 适配器 → GPU 分类（核显/独显/软件）；
//   - nvidia-smi 与 DXGI 列表的匹配（多卡按名称优先、序号兜底）；
//   - 磁盘类型/低空间、网络接口类型/计量默认值。
// Windows 采集代码在 probe_windows.go / win_*.go。

// isNA 判断 nvidia-smi 的「不支持/未知」占位值。
// 实测：笔记本 GPU 的 power.limit 返回 "[N/A]"，老卡的 encoder/decoder 返回
// "[Not Supported]"，偶发 "N/A" / "Not Supported" / "[Unknown Error]"。
func isNA(s string) bool {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "", "n/a", "[n/a]", "not supported", "[not supported]", "[unknown error]", "unknown", "err!":
		return true
	}
	return false
}

func parseOptionalInt(s string) *int {
	if isNA(s) {
		return nil
	}
	v := strings.TrimSpace(s)
	// nvidia-smi 偶尔给 "9 %" 这类带单位的值（本包统一用 nounits，仍兜一下）。
	v = strings.TrimSuffix(strings.TrimSpace(v), "%")
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		// 允许 "9.0" 这种整数浮点表示。
		f, ferr := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if ferr != nil {
			return nil
		}
		return intPtr(int(f))
	}
	return intPtr(n)
}

func parseOptionalFloat(s string) *float64 {
	if isNA(s) {
		return nil
	}
	v := strings.TrimSuffix(strings.TrimSpace(s), "%")
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return nil
	}
	return float64Ptr(f)
}

// ParseNvidiaSMI 解析**含 power.limit** 的 nvidia-smi 输出（10 列）。
//
// 对应命令：
//
//	nvidia-smi --query-gpu=index,name,memory.total,memory.used,utilization.gpu,
//	  temperature.gpu,power.draw,power.limit,utilization.encoder,utilization.decoder
//	  --format=csv,noheader,nounits
//
// 每行一张卡；空行跳过；列数不符 / index 非数字 / 整行只有占位符 → 记错误但保留
// 已解析出来的卡（调用方可以用部分结果，避免一张坏卡让整段 NVIDIA 细节消失）。
func ParseNvidiaSMI(out string) ([]NvidiaGPU, error) {
	return parseNvidiaCSV(out, true)
}

// ParseNvidiaSMIWithoutPowerLimit 解析**不含 power.limit** 的 9 列输出（老驱动兜底）。
func ParseNvidiaSMIWithoutPowerLimit(out string) ([]NvidiaGPU, error) {
	return parseNvidiaCSV(out, false)
}

func parseNvidiaCSV(out string, hasPowerLimit bool) ([]NvidiaGPU, error) {
	want := 9
	if hasPowerLimit {
		want = 10
	}
	var (
		gpus []NvidiaGPU
		errs []string
	)
	for lineNo, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" {
			continue
		}
		cols := strings.Split(line, ",")
		if len(cols) != want {
			errs = append(errs, fmt.Sprintf("第 %d 行列数 %d（期望 %d）", lineNo+1, len(cols), want))
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(cols[0]))
		if err != nil {
			errs = append(errs, fmt.Sprintf("第 %d 行 index 非法", lineNo+1))
			continue
		}
		g := NvidiaGPU{
			Available:     true,
			Index:         idx,
			MemoryTotalMB: parseOptionalFloat(cols[2]),
			MemoryUsedMB:  parseOptionalFloat(cols[3]),
			UtilPct:       parseOptionalInt(cols[4]),
			TempC:         parseOptionalInt(cols[5]),
			PowerW:        parseOptionalFloat(cols[6]),
		}
		enc, dec := 7, 8
		if hasPowerLimit {
			g.PowerLimitW = parseOptionalFloat(cols[7])
			enc, dec = 8, 9
		}
		g.EncoderPct = parseOptionalInt(cols[enc])
		g.DecoderPct = parseOptionalInt(cols[dec])
		g.Name = strings.TrimSpace(cols[1])
		gpus = append(gpus, g)
	}
	if len(errs) > 0 {
		return gpus, fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return gpus, nil
}

// NVIDIA 的厂商号；AMD 两家 / Intel / Microsoft 基础渲染适配器。
const (
	vendorNVIDIA    = 0x10DE
	vendorAMD       = 0x1002
	vendorIntel     = 0x8086
	vendorMicrosoft = 0x1414
)

// VendorOf 把 PCI 厂商号映射成可读厂商名。
func VendorOf(id uint32) string {
	switch id {
	case vendorNVIDIA:
		return "nvidia"
	case vendorAMD, 0x1022:
		return "amd"
	case vendorIntel:
		return "intel"
	case vendorMicrosoft:
		return "microsoft"
	default:
		return "other"
	}
}

// gpuKind 是「核显/独显/软件适配器」启发式分类。
//
// 为什么能这样分：DXGI 只给专用/共享显存，不直接说核显独显。经验口径：
//   - DXGI_ADAPTER_FLAG_SOFTWARE（Microsoft Basic Render Driver 等）→ software；
//   - 专用显存 < 1 GiB → integrated（Intel/AMD 核显、APU 的 UMA 帧缓冲）；
//   - 专用显存 ≥ 1 GiB → discrete（独显 / Arc 等）。
//
// 这是**展示用**标签，不用于准入；T49 多卡分配用 LUID 而不是这个标签。
func gpuKind(vendor string, software bool, dedicatedBytes uint64) (kind string, integrated bool) {
	if software || vendor == "microsoft" {
		return "software", false
	}
	const gib = uint64(1) << 30
	if dedicatedBytes < gib {
		return "integrated", true
	}
	return "discrete", false
}

// normalizeGPUName 归一化适配器名称用于匹配（大小写/多余空白/厂商前缀）。
func normalizeGPUName(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	v = strings.Join(strings.Fields(v), " ")
	return v
}

// MatchNvidiaToGPUs 把 nvidia-smi 的按卡细节挂到 DXGI 的 GPU 列表上。
//
// 匹配顺序（多卡机器上枚举顺序未必一致，名称优先）：
//  1. 名称完全一致（忽略大小写/空白）；
//  2. NVIDIA 厂商的 GPU 按 nvidia index 序号对位（剩下没匹配的）；
//  3. 只剩一张 NVIDIA 卡且只剩一张 NVIDIA GPU 时直接配上。
//
// 不修改入参；返回新切片（NVIDIA 指针只挂一次，同一张细节不会重复挂）。
func MatchNvidiaToGPUs(gpus []GPU, nv []NvidiaGPU) []GPU {
	out := make([]GPU, len(gpus))
	copy(out, gpus)
	used := make([]bool, len(nv))
	assigned := make([]bool, len(out))

	// 1) 名称精确匹配
	for i := range out {
		name := normalizeGPUName(out[i].Name)
		for j := range nv {
			if used[j] || nv[j].Name == "" {
				continue
			}
			if normalizeGPUName(nv[j].Name) == name {
				cp := nv[j]
				out[i].NVIDIA = &cp
				used[j], assigned[i] = true, true
				break
			}
		}
	}
	// 2) 按序号兜底（只配 NVIDIA 厂商、kind 为独显/未知的卡）
	for i := range out {
		if assigned[i] || (out[i].Vendor != "nvidia") {
			continue
		}
		for j := range nv {
			if used[j] {
				continue
			}
			if nv[j].Index == i {
				cp := nv[j]
				out[i].NVIDIA = &cp
				used[j], assigned[i] = true, true
				break
			}
		}
	}
	// 3) 一对一兜底
	leftNV, leftGPU := -1, -1
	for j := range nv {
		if !used[j] {
			if leftNV >= 0 {
				leftNV = -2
				break
			}
			leftNV = j
		}
	}
	for i := range out {
		if assigned[i] || out[i].Vendor != "nvidia" {
			continue
		}
		if leftGPU >= 0 {
			leftGPU = -2
			break
		}
		leftGPU = i
	}
	if leftNV >= 0 && leftGPU >= 0 {
		cp := nv[leftNV] //nolint:gosec // leftNV 只在 leftNV>=0 分支内使用，值域是 [0,len(nv)) 的循环索引或 -1/-2，越界不可达
		out[leftGPU].NVIDIA = &cp
	}
	return out
}

// diskTypeName 把 GetDriveType 的返回值映射成可读类型。
func diskTypeName(driveType uint32) string {
	switch driveType {
	case 2:
		return "removable"
	case 3:
		return "fixed"
	case 4:
		return "remote"
	case 5:
		return "cdrom"
	case 6:
		return "ramdisk"
	default:
		return "unknown"
	}
}

// diskFreePct 计算剩余百分比（保留 1 位）；total=0 时返回 0。
func diskFreePct(total, free uint64) float64 {
	if total == 0 {
		return 0
	}
	if free > total {
		free = total
	}
	return round1(float64(free) / float64(total) * 100)
}

// diskLow 判断是否低于低空间阈值。
func diskLow(total, free uint64) bool {
	if total == 0 {
		return false
	}
	return diskFreePct(total, free) < DiskLowFreePct
}

// 网络接口类型常量（MIB_IF_TYPE）：6=以太网，71=IEEE 802.11，23=PPP，24=loopback，
// 131=隧道。IPv6 时代 IfType 仍按 IANA ifType 返回这些值。
const (
	ifTypeEthernet  = 6
	ifTypePPP       = 23
	ifTypeLoopback  = 24
	ifTypeIEEE80211 = 71
	ifTypeTunnel    = 131
)

// vpnKeywords / virtualKeywords 用于描述文本启发式分类。
var (
	vpnKeywords     = []string{"vpn", "wireguard", "tailscale", "openvpn", "zerotier", "wintun", "tap-windows", "tap adapter", "tun", "pptp", "l2tp", "sstp", "ikev2", "softether", "anyconnect"}
	virtualKeywords = []string{"hyper-v", "vethernet", "virtual", "vmware", "virtualbox", "vbox", "qemu", "docker", "wsl", "npcap", "loopback", "bluetooth"}
)

// classifyNetAdapter 按 IfType + 名称/描述把适配器分成
// ethernet / wifi / vpn / virtual / other，并给出 VPN / Virtual 标记。
//
// VPN 判定优先于虚拟：Tailscale / WireGuard 等既是虚拟网卡又是 VPN，展示上按 VPN 更
// 符合用户认知。回环适配器由调用方在枚举时直接跳过。
func classifyNetAdapter(ifType uint32, name, desc string) (typ string, vpn, virtual bool) {
	text := strings.ToLower(name + " " + desc)
	for _, kw := range vpnKeywords {
		if strings.Contains(text, kw) {
			return "vpn", true, true
		}
	}
	if ifType == ifTypePPP || ifType == ifTypeTunnel {
		return "vpn", true, true
	}
	for _, kw := range virtualKeywords {
		if strings.Contains(text, kw) {
			return "virtual", false, true
		}
	}
	switch ifType {
	case ifTypeIEEE80211:
		return "wifi", false, false
	case ifTypeEthernet:
		return "ethernet", false, false
	}
	return "other", false, false
}

// mediaCostMetered 根据 NetworkList 的媒体默认成本判断是否计量。
//
// Windows 把「按媒体类型的默认计量设置」放在
// HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\DefaultMediaCost：
// 1=不计费（unrestricted），2=计量（fixed）。逐网络的「设为按流量计费」开关不在
// 这个键里（需要 NetworkListManager COM）；T48 采用注册表兜底，并在字段里明确
// meteredKnown/source，详见 docs/DEVICES.md「网络」。
func mediaCostMetered(costs map[string]uint32, adapterType string) (metered, known bool) {
	key := ""
	switch adapterType {
	case "wifi":
		key = "WiFi"
	case "ethernet":
		key = "Ethernet"
	default:
		key = "Default"
	}
	v, ok := costs[key]
	if !ok {
		return false, false
	}
	return v >= 2, true
}

// formatMAC 把 6 字节物理地址格式化成 AA-BB-CC-DD-EE-FF；长度非法返回空。
func formatMAC(b []byte) string {
	if len(b) < 6 {
		return ""
	}
	parts := make([]string, 0, 6)
	for i := 0; i < 6; i++ {
		parts = append(parts, strings.ToUpper(fmt.Sprintf("%02x", b[i]))) //nolint:gosec // 函数开头已对 len(b)<6 提前返回，i 固定循环 0..5，索引必在界内
	}
	return strings.Join(parts, "-")
}

// bytesToGB 字节转 GiB（保留 1 位）。
func bytesToGB(n uint64) float64 {
	return round1(float64(n) / (1024 * 1024 * 1024))
}
