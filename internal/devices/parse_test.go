package devices

import (
	"encoding/json"
	"strings"
	"testing"
)

// ---------- nvidia-smi 解析 ----------

func TestParseNvidiaSMIMultiGPUAndNA(t *testing.T) {
	out := "0, NVIDIA GeForce RTX 5090 Laptop GPU, 24463, 3598, 9, 50.97, 51.73, [N/A], 0, 0\n" +
		"1, NVIDIA GeForce RTX 4090, 24564, 1024, 77, 61, 120.5, 450.0, [Not Supported], 35\n"
	gpus, err := ParseNvidiaSMI(out)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if len(gpus) != 2 {
		t.Fatalf("应解析 2 张卡，得到 %d", len(gpus))
	}
	g0 := gpus[0]
	if !g0.Available || g0.Index != 0 || !strings.Contains(g0.Name, "5090") {
		t.Fatalf("第 1 张卡字段不对：%+v", g0)
	}
	if g0.MemoryTotalMB == nil || *g0.MemoryTotalMB != 24463 {
		t.Fatalf("memory.total 解析错误：%v", g0.MemoryTotalMB)
	}
	if g0.UtilPct == nil || *g0.UtilPct != 9 {
		t.Fatalf("util 解析错误：%v", g0.UtilPct)
	}
	if g0.PowerLimitW != nil {
		t.Fatalf("power.limit 为 [N/A] 时应为 nil，得到 %v", *g0.PowerLimitW)
	}
	if g0.EncoderPct == nil || *g0.EncoderPct != 0 {
		t.Fatalf("encoder 0 应保留为 0（不是 nil）：%v", g0.EncoderPct)
	}
	g1 := gpus[1]
	if g1.PowerLimitW == nil || *g1.PowerLimitW != 450 {
		t.Fatalf("power.limit 解析错误：%v", g1.PowerLimitW)
	}
	if g1.DecoderPct == nil || *g1.DecoderPct != 35 {
		t.Fatalf("decoder 解析错误：%v", g1.DecoderPct)
	}
}

func TestParseNvidiaSMIWithoutPowerLimit(t *testing.T) {
	out := "0, NVIDIA GeForce RTX 3090, 24576, 8192, 42, 65, 180, 12, 3"
	gpus, err := ParseNvidiaSMIWithoutPowerLimit(out)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if len(gpus) != 1 {
		t.Fatalf("应解析 1 张卡，得到 %d", len(gpus))
	}
	g := gpus[0]
	if g.PowerLimitW != nil {
		t.Fatalf("9 列输出不应有功耗上限")
	}
	if g.EncoderPct == nil || *g.EncoderPct != 12 || g.DecoderPct == nil || *g.DecoderPct != 3 {
		t.Fatalf("encoder/decoder 解析错误：%v/%v", g.EncoderPct, g.DecoderPct)
	}
}

func TestParseNvidiaSMIPartialAndMalformed(t *testing.T) {
	// 第一行正常、第二行列数不对：保留第一行并报错。
	out := "0, GPU A, 1024, 0, 1, 2, 3, 4, 5, 6\n1, GPU B, 1024"
	gpus, err := ParseNvidiaSMI(out)
	if err == nil {
		t.Fatalf("列数不符应报错")
	}
	if len(gpus) != 1 || gpus[0].Name != "GPU A" {
		t.Fatalf("应保留已解析的卡：%+v", gpus)
	}
	if !strings.Contains(err.Error(), "列数") {
		t.Fatalf("错误信息应说明列数：%v", err)
	}
}

func TestParseNvidiaSMIEmpty(t *testing.T) {
	gpus, err := ParseNvidiaSMI("")
	if err != nil || len(gpus) != 0 {
		t.Fatalf("空输出应为 (nil,nil)，得到 (%v,%v)", gpus, err)
	}
}

// ---------- GPU 分类 / 匹配 ----------

func TestGPUKindHeuristic(t *testing.T) {
	const gib = uint64(1) << 30
	cases := []struct {
		vendor    string
		software  bool
		dedicated uint64
		wantKind  string
		wantInt   bool
	}{
		{"nvidia", false, 24 * gib, "discrete", false},
		{"amd", false, 8 * gib, "discrete", false},
		{"intel", false, 128 << 20, "integrated", true},
		{"intel", false, 2 * gib, "discrete", false}, // Intel Arc 独显
		{"nvidia", true, 0, "software", false},
		{"microsoft", false, 0, "software", false},
		{"other", false, 0, "integrated", true},
		{"other", false, gib, "discrete", false},
	}
	for _, c := range cases {
		kind, intg := gpuKind(c.vendor, c.software, c.dedicated)
		if kind != c.wantKind || intg != c.wantInt {
			t.Errorf("gpuKind(%q, software=%v, %d) = (%s,%v)，期望 (%s,%v)",
				c.vendor, c.software, c.dedicated, kind, intg, c.wantKind, c.wantInt)
		}
	}
}

func TestVendorOf(t *testing.T) {
	if VendorOf(0x10DE) != "nvidia" || VendorOf(0x1002) != "amd" ||
		VendorOf(0x8086) != "intel" || VendorOf(0x1414) != "microsoft" || VendorOf(0x1234) != "other" {
		t.Fatalf("VendorOf 映射错误")
	}
}

func TestMatchNvidiaToGPUsByName(t *testing.T) {
	gpus := []GPU{
		{Index: 0, Name: "Intel(R) UHD Graphics", Vendor: "intel", Kind: "integrated", Available: true},
		{Index: 1, Name: "NVIDIA GeForce RTX 4090", Vendor: "nvidia", Kind: "discrete", Available: true},
	}
	nv := []NvidiaGPU{
		{Available: true, Index: 0, Name: "NVIDIA GeForce RTX 4090", TempC: intPtr(60)},
	}
	got := MatchNvidiaToGPUs(gpus, nv)
	if got[1].NVIDIA == nil || *got[1].NVIDIA.TempC != 60 {
		t.Fatalf("名称匹配失败：%+v", got[1])
	}
	if got[0].NVIDIA != nil {
		t.Fatalf("核显不应挂 NVIDIA 细节")
	}
	if gpus[1].NVIDIA != nil {
		t.Fatalf("MatchNvidiaToGPUs 不应修改入参")
	}
}

func TestMatchNvidiaToGPUsByIndexFallback(t *testing.T) {
	// 名称对不上（驱动改名），按 NVIDIA 卡序号兜底。
	gpus := []GPU{
		{Index: 0, Name: "NVIDIA A", Vendor: "nvidia", Kind: "discrete", Available: true},
		{Index: 1, Name: "NVIDIA B", Vendor: "nvidia", Kind: "discrete", Available: true},
	}
	nv := []NvidiaGPU{
		{Available: true, Index: 0, Name: "NVIDIA A (renamed)", TempC: intPtr(50)},
		{Available: true, Index: 1, Name: "NVIDIA B (renamed)", TempC: intPtr(70)},
	}
	got := MatchNvidiaToGPUs(gpus, nv)
	if got[0].NVIDIA == nil || *got[0].NVIDIA.TempC != 50 || got[1].NVIDIA == nil || *got[1].NVIDIA.TempC != 70 {
		t.Fatalf("按序号兜底失败：%+v", got)
	}
}

func TestMatchNvidiaToGPUsSingleFallback(t *testing.T) {
	gpus := []GPU{{Index: 0, Name: "NVIDIA weird name", Vendor: "nvidia", Kind: "discrete", Available: true}}
	nv := []NvidiaGPU{{Available: true, Index: 7, Name: "totally different"}}
	got := MatchNvidiaToGPUs(gpus, nv)
	if got[0].NVIDIA == nil {
		t.Fatalf("单卡一对一兜底失败")
	}
	// 两张 NVIDIA 卡 + 一条细节时只能挂一张，不能重复挂。
	gpus2 := []GPU{
		{Index: 0, Vendor: "nvidia", Kind: "discrete", Available: true},
		{Index: 1, Vendor: "nvidia", Kind: "discrete", Available: true},
	}
	nv2 := []NvidiaGPU{{Available: true, Index: 99, Name: "x"}}
	got2 := MatchNvidiaToGPUs(gpus2, nv2)
	count := 0
	for _, g := range got2 {
		if g.NVIDIA != nil {
			count++
		}
	}
	if count != 0 {
		t.Fatalf("多卡时不应瞎配，得到 %d 张挂上", count)
	}
}

// ---------- 磁盘 / 网络分类 ----------

func TestDiskFreeAndLow(t *testing.T) {
	if got := diskFreePct(1000, 50); got != 5 {
		t.Fatalf("diskFreePct(1000,50)=%v，期望 5", got)
	}
	if diskLow(1000, 50) {
		t.Fatalf("正好 5%% 不应算低（阈值是 < 5%%）")
	}
	if !diskLow(1000, 49) {
		t.Fatalf("4.9%% 应算低")
	}
	if diskLow(0, 0) {
		t.Fatalf("total=0 不应算低（未知不是 0%%）")
	}
	if got := diskFreePct(100, 200); got != 100 {
		t.Fatalf("free>total 时应收敛到 100，得到 %v", got)
	}
}

func TestDiskTypeName(t *testing.T) {
	want := map[uint32]string{2: "removable", 3: "fixed", 4: "remote", 5: "cdrom", 6: "ramdisk", 1: "unknown", 0: "unknown"}
	for in, exp := range want {
		if got := diskTypeName(in); got != exp {
			t.Fatalf("diskTypeName(%d)=%s，期望 %s", in, got, exp)
		}
	}
}

func TestClassifyNetAdapter(t *testing.T) {
	cases := []struct {
		ifType   uint32
		name     string
		desc     string
		wantType string
		wantVPN  bool
		wantVirt bool
	}{
		{6, "以太网", "Realtek PCIe 2.5GbE Family Controller", "ethernet", false, false},
		{71, "WLAN", "Intel(R) Wi-Fi 7 BE200", "wifi", false, false},
		{6, "Tailscale", "Tailscale Tunnel", "vpn", true, true},
		{6, "vEthernet (WSL)", "Hyper-V Virtual Ethernet Adapter", "virtual", false, true},
		{23, "宽带连接", "PPPoE", "vpn", true, true},
		{131, "tunnel", "some tunnel", "vpn", true, true},
		{243, "Thunderbolt", "USB4", "other", false, false},
	}
	for _, c := range cases {
		typ, vpn, virt := classifyNetAdapter(c.ifType, c.name, c.desc)
		if typ != c.wantType || vpn != c.wantVPN || virt != c.wantVirt {
			t.Errorf("classifyNetAdapter(%d,%q,%q)=(%s,%v,%v)，期望 (%s,%v,%v)",
				c.ifType, c.name, c.desc, typ, vpn, virt, c.wantType, c.wantVPN, c.wantVirt)
		}
	}
}

func TestMediaCostMetered(t *testing.T) {
	costs := map[string]uint32{"Default": 1, "Ethernet": 1, "WiFi": 2}
	if m, known := mediaCostMetered(costs, "wifi"); !m || !known {
		t.Fatalf("WiFi=2 应判为计量")
	}
	if m, known := mediaCostMetered(costs, "ethernet"); m || !known {
		t.Fatalf("Ethernet=1 应判为不计费")
	}
	if m, known := mediaCostMetered(costs, "vpn"); m || !known {
		t.Fatalf("vpn 用 Default=1 应不计费")
	}
	if _, known := mediaCostMetered(map[string]uint32{}, "wifi"); known {
		t.Fatalf("缺少媒体项时应 known=false")
	}
}

func TestFormatMACAndBytes(t *testing.T) {
	if got := formatMAC([]byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}); got != "AA-BB-CC-DD-EE-FF" {
		t.Fatalf("formatMAC=%s", got)
	}
	if got := formatMAC([]byte{1, 2}); got != "" {
		t.Fatalf("长度不足应返回空，得到 %q", got)
	}
	if got := bytesToGB(24 * 1024 * 1024 * 1024); got != 24 {
		t.Fatalf("bytesToGB=%v", got)
	}
}

// ---------- 结构基线 ----------

func TestUnavailableSnapshotShape(t *testing.T) {
	s := Unavailable("测试")
	if s.OK {
		t.Fatalf("Unavailable 的 OK 应为 false")
	}
	if s.GPUs == nil || s.Disks == nil || s.Warnings == nil {
		t.Fatalf("切片应为空数组而不是 nil（JSON 里是 []，前端不用兜 null）")
	}
	if s.Power.Available || s.Network.Available || s.Session.Available ||
		s.Virtualization.Available || s.Security.Available || s.Audio.Available {
		t.Fatalf("Unavailable 时所有分类 available 都应为 false")
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	js := string(b)
	for _, key := range []string{`"gpus":[]`, `"disks":[]`, `"warnings":[]`, `"power":{`, `"network":{`, `"session":{`} {
		if !strings.Contains(js, key) {
			t.Errorf("JSON 缺少 %s：%s", key, js[:200])
		}
	}
}

func TestAnyCategoryAvailable(t *testing.T) {
	if anyCategoryAvailable(Snapshot{}) {
		t.Fatalf("空快照不应 available")
	}
	if !anyCategoryAvailable(Snapshot{DisksAvailable: true}) {
		t.Fatalf("有一类可用时 OK 应为 true")
	}
}
