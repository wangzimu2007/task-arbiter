//go:build windows

package devices

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 本文件用 syscall + COM vtable 直接调 DXGI（无第三方依赖）：
//
//	CreateDXGIFactory(IID_IDXGIFactory) → EnumAdapters → IDXGIAdapter::GetDesc
//
// DXGI_ADAPTER_DESC 提供每张适配器的名称/厂商/专用与共享显存/LUID/软件适配器标志；
// 这些正是 T49「多卡按卡分配」需要的稳定事实，但 T48 只展示，不参与准入。
//
// 注意：COM 有线程亲和性，整个枚举过程 runtime.LockOSThread + CoInitializeEx(MTA)；
// 服务（Session 0）里 DXGI 枚举同样可用（不需要窗口/显示输出）。

var (
	modOle32              = syscall.NewLazyDLL("ole32.dll")
	modDXGI               = syscall.NewLazyDLL("dxgi.dll")
	procCoInitializeEx    = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize    = modOle32.NewProc("CoUninitialize")
	procCreateDXGIFactory = modDXGI.NewProc("CreateDXGIFactory")
)

// guid 与 Windows GUID 布局一致（16 字节）。
type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// iidIDXGIFactory = {7B7166EC-21C7-44AE-B21A-C9AE321AE369}
var iidIDXGIFactory = guid{
	Data1: 0x7B7166EC,
	Data2: 0x21C7,
	Data3: 0x44AE,
	Data4: [8]byte{0xB2, 0x1A, 0xC9, 0xAE, 0x32, 0x1A, 0xE3, 0x69},
}

// dxgiAdapterDesc 与 DXGI_ADAPTER_DESC 布局一致（x64：56 字节）。
type dxgiAdapterDesc struct {
	Description           [128]uint16
	VendorID              uint32
	DeviceID              uint32
	SubSysID              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	LuidLow               uint32
	LuidHigh              int32
	Flags                 uint32
}

const (
	// DXGI_ADAPTER_FLAG_SOFTWARE：软件适配器（如 Microsoft Basic Render Driver）。
	dxgiAdapterFlagSoftware = 0x2
	// COINIT_MULTITHREADED：COM 多线程套间。
	coinitMultithreaded = 0x0
	// IDXGIFactory::EnumAdapters 在 vtable 里的下标（IUnknown 0-2 + IDXGIObject 3-6）。
	vtblIDXGIFactoryEnumAdapters = 7
	// IDXGIAdapter::GetDesc 在 vtable 里的下标（IUnknown 0-2 + IDXGIObject 3-6 + EnumOutputs 7）。
	vtblIDXGIAdapterGetDesc = 8
	// IUnknown::Release。
	vtblUnknownRelease = 2
)

// hresultCode 取 HRESULT 的低 32 位。
//
// HRESULT 是 32 位 LONG；COM 方法经 SyscallN 返回时值在 RAX，高位不属于 HRESULT，
// 判断成败与格式化前必须先截到低 32 位（G115 审计：截断即文档语义）。
func hresultCode(hr uintptr) uint32 { return uint32(hr & 0xffffffff) }

// hresultFailed 判断 HRESULT 是否失败（最高位为 1）。
func hresultFailed(hr uintptr) bool { return hresultCode(hr)&0x80000000 != 0 }

func hresultString(hr uintptr) string { return fmt.Sprintf("0x%08X", hresultCode(hr)) }

// comCall 调用 COM 接口 vtable 的第 index 个方法。
func comCall(obj unsafe.Pointer, index uintptr, args ...uintptr) uintptr {
	vtbl := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Pointer(uintptr(vtbl) + index*unsafe.Sizeof(uintptr(0)))) //nolint:gosec // G103: COM vtable 固定布局取函数指针；obj 由调用方保活、index 为写死下标
	callArgs := make([]uintptr, 0, len(args)+1)
	callArgs = append(callArgs, uintptr(obj))
	callArgs = append(callArgs, args...)
	ret, _, _ := syscall.SyscallN(fn, callArgs...)
	return ret
}

// comRelease 调用 IUnknown::Release；nil 安全。
func comRelease(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	comCall(obj, vtblUnknownRelease)
}

// enumDXGI 枚举本机所有 DXGI 适配器（含软件/虚拟显示适配器）。
//
// 失败时返回 error（调用方会退回 nvidia-smi 列表或标记 GPUsAvailable=false）。
// 单张适配器 GetDesc 失败不会让整个枚举失败：该卡 available=false + error 说明。
func enumDXGI() ([]GPU, error) {
	// COM 按线程初始化：整个枚举固定在一个 OS 线程上。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, uintptr(coinitMultithreaded))
	// S_OK(0) / S_FALSE(1) = 本次初始化成功，需要配对 CoUninitialize；
	// RPC_E_CHANGED_MODE 表示线程已用其它套间初始化（进程里别处初始化过）：
	// 仍然可以创建/使用对象，只是不该由我们反初始化。
	if hr == 0 || hr == 1 {
		defer func() { _, _, _ = procCoUninitialize.Call() }()
	} else if hresultCode(hr) != 0x80010106 {
		return nil, fmt.Errorf("CoInitializeEx 失败（%s）", hresultString(hr))
	}

	var factory unsafe.Pointer
	hr, _, _ = procCreateDXGIFactory.Call(
		uintptr(unsafe.Pointer(&iidIDXGIFactory)), //nolint:gosec // G103: 包级 GUID 变量，进程生命周期内地址稳定
		uintptr(unsafe.Pointer(&factory)),         //nolint:gosec // G103: CreateDXGIFactory 栈上出参 &factory（COM 接口指针），调用期间有效
	)
	if hresultFailed(hr) || factory == nil {
		return nil, fmt.Errorf("CreateDXGIFactory 失败（%s）", hresultString(hr))
	}
	defer comRelease(factory)

	gpus := make([]GPU, 0, 2)
	for i := 0; i < 32; i++ { // 上限保护：不会真有 32 张卡，防异常驱动死循环
		var adapter unsafe.Pointer
		hr = comCall(factory, vtblIDXGIFactoryEnumAdapters, uintptr(i), uintptr(unsafe.Pointer(&adapter))) //nolint:gosec // G103: IDXGIFactory::EnumAdapters 栈上出参 &adapter，COM 调用期间有效
		if hresultFailed(hr) || adapter == nil {
			break
		}
		gpu := gpuFromAdapter(adapter, i)
		comRelease(adapter)
		gpus = append(gpus, gpu)
	}
	if len(gpus) == 0 {
		return nil, fmt.Errorf("DXGI 没有枚举到适配器")
	}
	return gpus, nil
}

// gpuFromAdapter 读一张适配器的 DXGI_ADAPTER_DESC 并归一成 GPU。
func gpuFromAdapter(adapter unsafe.Pointer, index int) GPU {
	var desc dxgiAdapterDesc
	hr := comCall(adapter, vtblIDXGIAdapterGetDesc, uintptr(unsafe.Pointer(&desc))) //nolint:gosec // G103: IDXGIAdapter::GetDesc 栈上出参 &desc（DXGI_ADAPTER_DESC），调用期间有效
	if hresultFailed(hr) {
		return GPU{Index: index, Available: false, Error: "GetDesc 失败（" + hresultString(hr) + "）"}
	}
	name := windows.UTF16ToString(desc.Description[:])
	vendor := VendorOf(desc.VendorID)
	software := desc.Flags&dxgiAdapterFlagSoftware != 0
	kind, integrated := gpuKind(vendor, software, uint64(desc.DedicatedVideoMemory))
	// LUID 高 32 位是 int32 的位模式：按无符号位模式格式化（不是数值转换）。G115 审计：
	// int32 与 uint32 位宽相同，这里只保留原始位、不改变 LUID 取值。
	luidHigh := uint32(int64(desc.LuidHigh) & 0xffffffff)
	return GPU{
		Index:           index,
		Name:            name,
		Vendor:          vendor,
		VendorID:        desc.VendorID,
		DeviceID:        desc.DeviceID,
		Kind:            kind,
		Integrated:      integrated,
		Software:        software,
		DedicatedVRAMGB: bytesToGB(uint64(desc.DedicatedVideoMemory)),
		SharedVRAMGB:    bytesToGB(uint64(desc.SharedSystemMemory)),
		LUID:            fmt.Sprintf("0x%08x%08x", luidHigh, desc.LuidLow),
		Available:       true,
	}
}

// nvidiaOnlyGPUs 在 DXGI 枚举失败（老系统/受限环境）时，用 nvidia-smi 的结果拼出
// 最小可用的 GPU 列表——至少让用户看到「有哪张 NVIDIA 卡」。
func nvidiaOnlyGPUs(nv []NvidiaGPU) []GPU {
	out := make([]GPU, 0, len(nv))
	for i := range nv {
		g := GPU{
			Index:     nv[i].Index,
			Name:      nv[i].Name,
			Vendor:    "nvidia",
			Kind:      "discrete",
			Available: true,
			LUID:      "",
		}
		cp := nv[i]
		g.NVIDIA = &cp
		out = append(out, g)
	}
	return out
}
