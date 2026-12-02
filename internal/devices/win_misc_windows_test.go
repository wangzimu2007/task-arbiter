//go:build windows

package devices

import (
	"testing"
	"unicode/utf16"
	"unsafe"
)

// writeProcEntry 在 buf[off:] 写一条 SYSTEM_PROCESS_INFORMATION 夹具（x64 布局），
// 返回条目占用长度。name 写到 nameOff 处并让 ImageName.Buffer 指向它。
func writeProcEntry(buf []byte, off int, next int, name string, nameOff int, userSec, kernelSec float64) {
	*(*uint32)(unsafe.Pointer(&buf[off])) = uint32(next)
	*(*int64)(unsafe.Pointer(&buf[off+0x28])) = int64(userSec * 1e7)
	*(*int64)(unsafe.Pointer(&buf[off+0x30])) = int64(kernelSec * 1e7)
	u := utf16.Encode([]rune(name))
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[nameOff])), len(u))
	copy(dst, u)
	*(*uint16)(unsafe.Pointer(&buf[off+0x38])) = uint16(len(u) * 2)
	*(*uintptr)(unsafe.Pointer(&buf[off+0x40])) = uintptr(unsafe.Pointer(&buf[nameOff]))
}

func TestParseSystemProcessCPU(t *testing.T) {
	buf := make([]byte, 512)
	// NextEntryOffset 是「相对当前条目」的偏移：条目在 0/256，所以 next 是 256。
	writeProcEntry(buf, 0, 256, "Idle", 128, 1.0, 2.0)         // 3 秒
	writeProcEntry(buf, 256, 0, "MsMpEng.exe", 384, 0.5, 0.25) // 0.75 秒
	got := parseSystemProcessCPU(buf)
	if len(got) != 2 {
		t.Fatalf("应解析 2 个进程，得到 %v", got)
	}
	if cpu := got["idle"]; cpu != 3.0 {
		t.Fatalf("idle CPU=%.3f，期望 3.0", cpu)
	}
	if cpu := got["msmpeng.exe"]; cpu != 0.75 {
		t.Fatalf("msmpeng CPU=%.3f，期望 0.75", cpu)
	}
}

func TestParseSystemProcessCPUAccumulatesSameName(t *testing.T) {
	buf := make([]byte, 768)
	writeProcEntry(buf, 0, 256, "chrome.exe", 620, 1.0, 0)
	writeProcEntry(buf, 256, 256, "chrome.exe", 660, 2.0, 0)
	writeProcEntry(buf, 512, 0, "svchost.exe", 700, 0.5, 0.5)
	got := parseSystemProcessCPU(buf)
	if cpu := got["chrome.exe"]; cpu != 3.0 {
		t.Fatalf("同名进程应累加：chrome=%.3f（全部=%v）", cpu, got)
	}
	if cpu := got["svchost.exe"]; cpu != 1.0 {
		t.Fatalf("svchost=%.3f，期望 1.0（全部=%v）", cpu, got)
	}
}

func TestParseSystemProcessCPUMalformedDoesNotPanic(t *testing.T) {
	if got := parseSystemProcessCPU(nil); len(got) != 0 {
		t.Fatalf("空缓冲应返回空 map")
	}
	if got := parseSystemProcessCPU(make([]byte, 8)); len(got) != 0 {
		t.Fatalf("过短缓冲应返回空 map")
	}
	buf := make([]byte, 128)
	*(*uint32)(unsafe.Pointer(&buf[0])) = 0xFFFFFF // 损坏的 NextEntryOffset
	if got := parseSystemProcessCPU(buf); len(got) != 0 {
		t.Fatalf("损坏链表应安全停止，得到 %v", got)
	}
}
