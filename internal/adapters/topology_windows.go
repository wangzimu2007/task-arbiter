//go:build windows

package adapters

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
)

// CPU 拓扑探测（T46）。
//
// 事实来源：
//   - GetLogicalProcessorInformationEx(RelationProcessorCore)：每个物理核一条记录，
//     记录里的 GroupMask[] 给出该物理核的全部逻辑线程 → 推导「逻辑核↔物理核↔SMT 兄弟」；
//     记录里的 EfficiencyClass 给出大小核分类（出现差异时最高档为 P、其余为 E）；
//   - GetActiveProcessorGroupCount：处理器组数量（>64 逻辑核的机器才会 >1）；
//   - GetProcessAffinityMask：当前进程的亲和性掩码（哪些逻辑核可用/被排除）；
//   - GetProcessGroupAffinity：多处理器组时进程所在的主组（进程级掩码只对主组生效）。
//
// 退化规则：探测失败 / 关系表为空 / 非 Windows → cpuplace.Homogeneous（同质核，
// 每个逻辑核一个物理核、无 SMT/P-E），只影响建议与展示，不影响任何准入判定。
//
// 已知限制（docs/CPU-TOPOLOGY.md 有排障说明）：
//   - Windows 的 PROCESSOR_RELATIONSHIP 不提供「系统原始 CoreID」，CoreID 当前与
//     PhysID 同源；
//   - >64 逻辑核时进程级 SetProcessAffinityMask 只作用于主组，自动绑定会跳过
//     多处理器组机器（拓扑/建议仍然全量给出）。

const (
	// RelationProcessorCore：GetLogicalProcessorInformationEx 的处理器核关系类型。
	relationProcessorCore = 0
	// processorRelationshipHeader 是 PROCESSOR_RELATIONSHIP 固定头长度：
	// Flags(1) + EfficiencyClass(1) + Reserved(20) + GroupCount(2) = 24；
	// GroupMask[] 紧随其后（按 GROUP_AFFINITY 对齐，24 在 32/64 位下都对齐）。
	processorRelationshipHeader = 24
)

var (
	procGetLogicalProcessorInformationEx = kernel32.NewProc("GetLogicalProcessorInformationEx")
	procGetActiveProcessorGroupCount     = kernel32.NewProc("GetActiveProcessorGroupCount")
	procGetProcessAffinityMask           = kernel32.NewProc("GetProcessAffinityMask")
	procSetProcessAffinityMask           = kernel32.NewProc("SetProcessAffinityMask")
	procGetProcessGroupAffinity          = kernel32.NewProc("GetProcessGroupAffinity")
)

// maskWidth 是指针宽度（KAFFINITY 宽度）对应的字节数：64 位 8 / 32 位 4。
var maskWidth = int(unsafe.Sizeof(uintptr(0)))

// groupAffinitySize 是 GROUP_AFFINITY 的字节宽度：
// KAFFINITY Mask + WORD Group + WORD Reserved[3]，按指针宽度对齐（64 位 16 / 32 位 12）。
func groupAffinitySize() int { return maskWidth + 8 }

// DetectTopology 探测本机 CPU 拓扑（Windows 实现）。
//
// 纯只读：不设置亲和性、不影响任何进程；探测失败自动退化为同质核。
func DetectTopology() cpuplace.Topology {
	rels, groupCount, err := queryCoreRelations()
	if err != nil || len(rels) == 0 {
		reason := "runtime-fallback（Windows 拓扑探测失败）"
		if err != nil {
			reason = "runtime-fallback（Windows 拓扑探测失败：" + err.Error() + "）"
		}
		return cpuplace.Homogeneous(runtime.NumCPU(), reason)
	}

	group := 0
	if groupCount > 1 {
		// 多处理器组：进程级亲和性掩码只对主组生效，这里取主组用于标记可用核。
		group = processPrimaryGroup()
	}
	allowed, affOK := processAffinityMask(group)
	usable := make([]bool, len(rels))
	for i, r := range rels {
		if !affOK {
			usable[i] = true
			continue
		}
		usable[i] = allowed[r.Index]
	}
	any := false
	for _, u := range usable {
		if u {
			any = true
			break
		}
	}
	if !any {
		// 关系表与亲和性掩码完全不相交（探测异常）：按全部可用处理，
		// 宁可建议得保守一点，也不要让整个建议器因为探测异常而永远给空。
		for i := range usable {
			usable[i] = true
		}
	}

	source := "GetLogicalProcessorInformationEx(RelationProcessorCore)+GetProcessAffinityMask"
	if !affOK {
		source = "GetLogicalProcessorInformationEx(RelationProcessorCore)（亲和性探测失败，按全部可用处理）"
	}
	if groupCount > 1 {
		source += "+GetActiveProcessorGroupCount+GetProcessGroupAffinity"
	}
	return cpuplace.Build(cpuplace.BuildInput{Relations: rels, Usable: usable, Source: source})
}

// CPUTopology 返回 CPU 拓扑事实：首次调用探测，之后进程内缓存。
//
// 拓扑（逻辑核/物理核/P-E/处理器组）在进程生命周期内基本不变，不需要反复探测；
// 每核利用率是另一个滚动窗口（见 cpu_util_window_windows.go）。
func (p *Probes) CPUTopology() cpuplace.Topology {
	p.topoOnce.Do(func() { p.topo = DetectTopology() })
	return p.topo
}

// SetProcessAffinity 给指定进程设置 CPU 亲和性掩码（Windows 实现）。
//
// 只支持单处理器组的 64 位掩码；调用方（自动绑定）在调用前已经检查了
// 「目标核可用、非用户预留、单处理器组、mask 非空」等安全闸门。
// 失败只返回 error：自动绑定失败由调用方记日志，绝不阻断任务。
func SetProcessAffinity(pid int, mask uint64) error {
	if pid <= 0 || pid > math.MaxUint32 {
		// Windows PID 是 DWORD（32 位）：超界值不可能对应真实进程，直接拒绝，
		// 避免 uint32(pid) 截断后去操作另一个合法 PID。
		return fmt.Errorf("holderPID 无效：%d", pid)
	}
	if mask == 0 {
		return fmt.Errorf("亲和性掩码不能为空")
	}
	h, err := windows.OpenProcess(
		windows.PROCESS_SET_INFORMATION|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("打开进程 %d 失败：%w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	ret, _, callErr := procSetProcessAffinityMask.Call(uintptr(h), uintptr(mask))
	if ret == 0 {
		return fmt.Errorf("SetProcessAffinityMask(pid=%d, mask=0x%x) 失败：%w", pid, mask, callErr)
	}
	return nil
}

// queryCoreRelations 枚举 RelationProcessorCore 关系，返回逻辑核↔物理核关系与处理器组数。
func queryCoreRelations() ([]cpuplace.CoreRelation, int, error) {
	// 第一次调用只取所需缓冲区大小（返回 0 + ERROR_INSUFFICIENT_BUFFER 是预期行为）。
	var size uint32
	_, _, _ = procGetLogicalProcessorInformationEx.Call(
		relationProcessorCore, 0, uintptr(unsafe.Pointer(&size))) //nolint:gosec // Windows CPU 拓扑 API 固定签名，调用经过封装
	if size == 0 {
		size = 64 * 1024 // 兜底：正常 Win10+ 至少会回一个正数
	}
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]byte, size)
		// ReturnedLength 是 [in, out]：入参必须告诉 API「我给的这个缓冲区有多大」，
		// 只传 0 会永远得到 ERROR_INSUFFICIENT_BUFFER（2026-12-02 真机踩坑：
		// 第一次调用拿到 1152 字节需求后，第二次仍失败，因为入参长度一直是 0）。
		got := uint32(size)
		ret, _, errno := procGetLogicalProcessorInformationEx.Call(
			relationProcessorCore,
			uintptr(unsafe.Pointer(&buf[0])), //nolint:gosec // Windows CPU 拓扑 API 固定签名，调用经过封装
			uintptr(unsafe.Pointer(&got)),    //nolint:gosec // Windows CPU 拓扑 API 固定签名，调用经过封装
		)
		if ret != 0 {
			if int(got) > len(buf) || got == 0 {
				// buf 由 size 分配（len(buf) == int(size)）；回退直接用 size，
				// 与 uint32(len(buf)) 等价，且不需要窄化转换。
				got = size
			}
			rels, err := parseCoreRelations(buf[:got])
			if err != nil {
				return nil, 0, err
			}
			return rels, queryGroupCount(), nil
		}
		if !errors.Is(errno, windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, 0, fmt.Errorf("GetLogicalProcessorInformationEx 调用失败：%w", errno)
		}
		if int(got) <= int(size) {
			// 没有给出更大的所需长度，再放大一档重试，避免原地打转。
			got = size
		}
		size = got + 4096
	}
	return nil, 0, fmt.Errorf("GetLogicalProcessorInformationEx 重试 3 次仍失败")
}

// parseCoreRelations 解析 SYSTEM_LOGICAL_PROCESSOR_INFORMATION_EX 数组。
//
// 每个 RelationProcessorCore 条目对应一个物理核；GroupCount 个 GROUP_AFFINITY
// 给出它的全部逻辑线程（多处理器组时可能分布在多个组）。
func parseCoreRelations(buf []byte) ([]cpuplace.CoreRelation, error) {
	rels := make([]cpuplace.CoreRelation, 0, 64)
	phys := 0
	stride := groupAffinitySize()
	for off := 0; off+8 <= len(buf); {
		relationship := binary.LittleEndian.Uint32(buf[off:])
		size := int(binary.LittleEndian.Uint32(buf[off+4:]))
		if size < 8 || off+size > len(buf) {
			break
		}
		if relationship == relationProcessorCore && size >= 8+processorRelationshipHeader {
			data := buf[off+8 : off+size]
			eff := int(data[1])
			groupCount := int(binary.LittleEndian.Uint16(data[22:])) //nolint:gosec // len(data)=size-8，进入本分支前已校验 size>=8+processorRelationshipHeader(24)，故 data[22:] 至少 2 字节，Uint16 读取在界内
			for gi := 0; gi < groupCount; gi++ {
				base := processorRelationshipHeader + gi*stride
				if base+stride > len(data) {
					break
				}
				var mask uint64
				if maskWidth == 8 {
					mask = binary.LittleEndian.Uint64(data[base:])
				} else {
					mask = uint64(binary.LittleEndian.Uint32(data[base:]))
				}
				group := int(binary.LittleEndian.Uint16(data[base+maskWidth:]))
				for bit := 0; bit < maskWidth*8; bit++ {
					if mask&(1<<uint(bit)) != 0 {
						rels = append(rels, cpuplace.CoreRelation{
							// 全局序号 = 组号*64 + 组内位序：与 Windows 处理器编号、
							// 每核采样下标、亲和性掩码位一致。
							Index:           group*64 + bit,
							Group:           group,
							PhysID:          phys,
							EfficiencyClass: eff,
						})
					}
				}
			}
			phys++
		}
		off += size
	}
	if len(rels) == 0 {
		return nil, fmt.Errorf("关系表里没有逻辑核（RelationProcessorCore 为空）")
	}
	sort.Slice(rels, func(i, j int) bool { return rels[i].Index < rels[j].Index })
	return rels, nil
}

// queryGroupCount 返回活跃处理器组数（失败按 1 组处理）。
func queryGroupCount() int {
	r, _, _ := procGetActiveProcessorGroupCount.Call()
	if r == 0 {
		return 1
	}
	return int(r)
}

// processPrimaryGroup 返回当前进程所在的主处理器组（单组机器返回 0）。
func processPrimaryGroup() int {
	var groups [64]uint16
	count := uint16(len(groups))
	ret, _, _ := procGetProcessGroupAffinity.Call(
		uintptr(windows.CurrentProcess()),
		uintptr(unsafe.Pointer(&count)),     //nolint:gosec // Windows CPU 拓扑 API 固定签名，调用经过封装
		uintptr(unsafe.Pointer(&groups[0])), //nolint:gosec // Windows CPU 拓扑 API 固定签名，调用经过封装
	)
	if ret == 0 || count == 0 {
		return 0
	}
	return int(groups[0])
}

// processAffinityMask 返回当前进程在指定处理器组里允许的逻辑核集合。
//
// Windows 的 GetProcessAffinityMask 在 >64 逻辑核机器上返回的是进程主组的掩码，
// 所以这里只看 group 一组；affOK=false 表示探测失败（调用方按全部可用处理）。
func processAffinityMask(group int) (map[int]bool, bool) {
	var procMask, sysMask uintptr
	ret, _, _ := procGetProcessAffinityMask.Call(
		uintptr(windows.CurrentProcess()),
		uintptr(unsafe.Pointer(&procMask)), //nolint:gosec // GetProcessAffinityMask 掩码出参：&procMask 为栈上变量，调用期间存活
		uintptr(unsafe.Pointer(&sysMask)),  //nolint:gosec // GetProcessAffinityMask 掩码出参：&sysMask 为栈上变量，调用期间存活
	)
	if ret == 0 {
		return nil, false
	}
	out := make(map[int]bool, maskWidth*8)
	for bit := 0; bit < maskWidth*8; bit++ {
		if uint64(procMask)&(1<<uint(bit)) != 0 {
			out[group*64+bit] = true
		}
	}
	return out, true
}
