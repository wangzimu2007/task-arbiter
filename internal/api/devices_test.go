package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/devices"
)

// fakeDevices 是设备事实探针的测试替身（不采真实硬件）。
type fakeDevices struct{ snap devices.Snapshot }

func (f fakeDevices) Snapshot() devices.Snapshot { return f.snap }

// richDevices 是"数据齐全、且有告警"的设备快照，用来证明设备数据存在时准入不变。
func richDevices() devices.Snapshot {
	return devices.Snapshot{
		OK:            true,
		Platform:      "windows",
		At:            "2026-12-02T12:00:00+08:00",
		GPUsAvailable: true,
		GPUSource:     "dxgi",
		GPUs: []devices.GPU{
			{Index: 0, Name: "NVIDIA GeForce RTX 4090", Vendor: "nvidia", VendorID: 0x10DE, DeviceID: 1,
				Kind: "discrete", DedicatedVRAMGB: 24, SharedVRAMGB: 32, LUID: "0x0000000000000001", Available: true,
				NVIDIA: &devices.NvidiaGPU{Available: true, Index: 0, Name: "NVIDIA GeForce RTX 4090",
					TempC: intPtr(90), PowerW: floatPtr(440), PowerLimitW: floatPtr(450)}},
			{Index: 1, Name: "Intel(R) UHD Graphics", Vendor: "intel", VendorID: 0x8086, DeviceID: 2,
				Kind: "integrated", Integrated: true, DedicatedVRAMGB: 0.1, Available: true},
		},
		DisksAvailable: true,
		Disks: []devices.Disk{
			{Path: "C:\\", Letter: "C:", Label: "OS", Filesystem: "NTFS", DriveType: "fixed",
				TotalBytes: 1000, FreeBytes: 30, FreePct: 3, LowSpace: true, Available: true},
		},
		Power: devices.Power{Available: true, ACLine: false, ACKnown: true, BatteryPresent: true,
			BatteryPercent: intPtr(20), BatterySaver: true},
		Network: devices.Network{Available: true, Connected: true, MeteredKnown: true,
			MeteredSource: "registry-default-media-cost",
			Adapters:      []devices.NetAdapter{{Name: "WLAN", Type: "wifi", Up: true, Metered: true, MeteredKnown: true}}},
		Session:        devices.Session{Available: true, Locked: true, LockedKnown: true},
		Virtualization: devices.Virtualization{Available: true, VTFirmwareKnown: true, HyperVPresent: true, HyperVKnown: true},
		Security:       devices.Security{Available: true, DefenderScanningKnown: true},
		Audio:          devices.Audio{Available: false, Error: "test", Source: "unavailable"},
		Warnings:       []devices.Warning{},
	}
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }

// TestDevicesEndpoint 验证 GET /api/devices：只读、结构完整、与注入数据一致。
func TestDevicesEndpoint(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = fakeDevices{richDevices()}

	code, body := getDesktop(t, s, "/api/devices")
	if code != http.StatusOK {
		t.Fatalf("/api/devices 应 200：%d %v", code, body)
	}
	if body["ok"] != true || body["platform"] != "windows" {
		t.Fatalf("顶层字段不对：%v", body)
	}
	gpus, ok := body["gpus"].([]any)
	if !ok || len(gpus) != 2 {
		t.Fatalf("gpus 应为 2 张：%v", body["gpus"])
	}
	g0 := gpus[0].(map[string]any)
	if g0["vendor"] != "nvidia" || g0["kind"] != "discrete" || g0["dedicatedVramGB"].(float64) != 24 {
		t.Fatalf("GPU 字段不对：%v", g0)
	}
	nv := g0["nvidia"].(map[string]any)
	if nv["tempC"].(float64) != 90 {
		t.Fatalf("NVIDIA 温度不对：%v", nv)
	}
	if disks := body["disks"].([]any); len(disks) != 1 || disks[0].(map[string]any)["lowSpace"] != true {
		t.Fatalf("磁盘低空间标记不对：%v", body["disks"])
	}
	// 告警：磁盘低空间 + 电池低 + 节电 + 计量 + 锁屏 + GPU 温度/功耗（服务端按阈值算）
	warns := body["warnings"].([]any)
	if len(warns) < 5 {
		t.Fatalf("应生成多条告警，得到 %d：%v", len(warns), warns)
	}
	for _, w := range warns {
		wm := w.(map[string]any)
		for _, key := range []string{"code", "level", "message", "i18nKey"} {
			if wm[key] == nil || wm[key] == "" {
				t.Fatalf("告警缺字段 %s：%v", key, wm)
			}
		}
	}

	// POST 只读端点 → 405（用 post 带桌面端标记，否则会先被访问控制 403）
	if code, body := post(t, s, "/api/devices", nil); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/devices 应 405，得到 %d %v", code, body)
	}
}

// TestStateIncludesSameDevices 验证 /api/state.devices 与 /api/devices 是同一份。
func TestStateIncludesSameDevices(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = fakeDevices{richDevices()}

	code, st := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	dv, ok := st["devices"].(map[string]any)
	if !ok {
		t.Fatalf("/api/state 缺顶层 devices：%v", st)
	}
	code, direct := getDesktop(t, s, "/api/devices")
	if code != http.StatusOK {
		t.Fatalf("/api/devices 应 200：%d", code)
	}
	if !reflect.DeepEqual(dv, direct) {
		t.Fatalf("两个端点的 devices 不一致：state=%v direct=%v", dv, direct)
	}
}

// TestDevicesUnavailableWhenNotInjected：没注入探针时字段仍存在、结构完整、标记不可用。
func TestDevicesUnavailableWhenNotInjected(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := getDesktop(t, s, "/api/devices")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d", code)
	}
	if body["ok"] != false {
		t.Fatalf("未注入时应 ok=false：%v", body["ok"])
	}
	for _, cat := range []string{"gpusAvailable", "disksAvailable"} {
		if body[cat] != false {
			t.Fatalf("%s 应为 false：%v", cat, body[cat])
		}
	}
	for _, cat := range []string{"power", "network", "session", "virtualization", "security", "audio"} {
		m, ok := body[cat].(map[string]any)
		if !ok {
			t.Fatalf("%s 应为对象：%v", cat, body[cat])
		}
		if m["available"] != false {
			t.Fatalf("%s.available 应为 false：%v", cat, m)
		}
		if m["error"] == nil || m["error"] == "" {
			t.Fatalf("%s 应带 error 说明：%v", cat, m)
		}
	}
	// 顶层字段不能因为拿不到而消失
	for _, key := range []string{"platform", "at", "gpus", "disks", "warnings"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("缺字段 %s：%v", key, body)
		}
	}
}

// TestAdmissionUnaffectedByDevices 是 T48 的核心验收断言：
// 同一份状态、同样的 acquire，注入/不注入设备事实（含一堆告警）结果必须完全一致。
func TestAdmissionUnaffectedByDevices(t *testing.T) {
	run := func(withDevices bool) (int, map[string]any, map[string]any) {
		s := newTestServer(t, freeState(), goodProbe())
		if withDevices {
			s.Devices = fakeDevices{richDevices()}
		}
		code, body := post(t, s, "/api/tasks", map[string]any{
			"title": "出图", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
		})
		if code != http.StatusOK {
			t.Fatalf("建任务失败：%d %v", code, body)
		}
		id := body["task"].(map[string]any)["id"].(string)

		acqCode, acqBody := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
		_, st := getDesktop(t, s, "/api/state")
		return acqCode, acqBody, st
	}

	baseCode, baseAcq, baseState := run(false)
	devCode, devAcq, devState := run(true)

	if baseCode != devCode {
		t.Fatalf("准入状态码变了：无 devices=%d，有 devices=%d", baseCode, devCode)
	}
	if baseAcq["ok"] != devAcq["ok"] {
		t.Fatalf("准入 ok 变了：无 devices=%v，有 devices=%v", baseAcq["ok"], devAcq["ok"])
	}
	// 租约资源/数量是准入的直接结果，逐项比对（任务 id 每次建库随机，不比）
	baseLease := baseAcq["lease"].(map[string]any)
	devLease := devAcq["lease"].(map[string]any)
	if !reflect.DeepEqual(baseLease["resources"], devLease["resources"]) {
		t.Fatalf("租约资源变了：%v vs %v", baseLease["resources"], devLease["resources"])
	}
	if baseLease["taskId"] == nil || devLease["taskId"] == nil {
		t.Fatalf("租约 taskId 缺失：%v / %v", baseLease, devLease)
	}
	baseTask := baseState["tasks"].([]any)[0].(map[string]any)
	devTask := devState["tasks"].([]any)[0].(map[string]any)
	for _, key := range []string{"status", "kind", "durationMin", "resources"} {
		if !reflect.DeepEqual(baseTask[key], devTask[key]) {
			t.Fatalf("任务字段 %s 变了：%v vs %v", key, baseTask[key], devTask[key])
		}
	}
	if len(baseState["leases"].([]any)) != len(devState["leases"].([]any)) {
		t.Fatalf("租约数量变了")
	}
	// 该跑什么（优先级排序结果）也不能受设备事实影响。
	// 任务 id 每次建库随机，所以比「数量 + 与本次租约任务的对应关系」，不比字面 id。
	basePri := baseState["tasksByPriority"].([]any)
	devPri := devState["tasksByPriority"].([]any)
	if len(basePri) != len(devPri) || len(basePri) != 1 {
		t.Fatalf("tasksByPriority 数量变了：%v vs %v", basePri, devPri)
	}
	if basePri[0] != baseLease["taskId"] || devPri[0] != devLease["taskId"] {
		t.Fatalf("tasksByPriority 与租约任务对应关系变了：%v / %v vs %v / %v",
			basePri, baseLease["taskId"], devPri, devLease["taskId"])
	}
	if baseState["mode"] != devState["mode"] {
		t.Fatalf("mode 变了：%v vs %v", baseState["mode"], devState["mode"])
	}
	// 反向证据：有 devices 的那次确实带了设备数据与告警，不是"空快照"。
	devicesField := devState["devices"].(map[string]any)
	if devicesField["ok"] != true || len(devicesField["warnings"].([]any)) < 5 {
		t.Fatalf("测试前提不成立：devices 数据应齐全且有告警：%v", devicesField)
	}
}

// TestDevicesEndpointNoStoreMutation：只读端点不应写状态（连续两次内容一致，leases 不变）。
func TestDevicesEndpointReadOnly(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.Devices = fakeDevices{richDevices()}
	_, before := getDesktop(t, s, "/api/state")
	_, _ = getDesktop(t, s, "/api/devices")
	_, after := getDesktop(t, s, "/api/state")
	// now 固定，devices.At 固定；唯一可能变的是 leases 的 expired 等读时计算字段
	if len(before["leases"].([]any)) != len(after["leases"].([]any)) ||
		len(before["tasks"].([]any)) != len(after["tasks"].([]any)) {
		t.Fatalf("只读端点不应改变状态")
	}
	raw, _ := json.Marshal(after["devices"])
	if string(raw) == "null" {
		t.Fatalf("devices 字段不应为 null")
	}
}
