//go:build windows

package secretfile

// T67：Windows 平台的 DPAPI 实现（机器作用域）。
//
// 用 CryptProtectData / CryptUnprotectData（crypt32.dll，x/sys/windows 已导出绑定，
// 不需要 cgo、不引第三方依赖），并固定两个关键标志：
//
//	CRYPTPROTECT_LOCAL_MACHINE —— 机器作用域：主密钥由系统生成/保管，**同机任何身份**
//	                              都能解（SYSTEM 服务写、交互用户读这类部署形态必需）。
//	                              代价是换机器/重装系统解不开（文档写明「本机恢复」）。
//	CRYPTPROTECT_UI_FORBIDDEN  —— 禁止弹任何 UI 提示：服务/无人值守进程里弹窗会卡死。
//
// 另外附加**应用熵**（optionalEntropy）：同一台机器上的其它程序即使知道 DPAPI 用法，
// 也得知道这串熵才能解封，避免「同机任意进程顺手一解」。（熵不是密钥，写在源码里是
// 密码学上可接受的：DPAPI 的安全性来自系统主密钥，熵只用于区分应用/用途。）

import (
	"fmt"
	"math"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// platformAlgorithm 是 Windows 平台使用的封装算法标识。
const platformAlgorithm = AlgorithmDPAPIMachine

// dpapiEntropy 是应用/用途熵：让密文只能被「同一台机器 + 同一个应用」解开。
//
// 不要修改它：改了之后旧密文（用旧熵封装的）会解不开。要引入新用途请新增常量并
// 在包裹格式里用不同算法标识区分。
var dpapiEntropy = []byte("task-arbiter/secretfile/v1")

// protect 用 DPAPI 机器作用域加密明文。
func protect(plaintext []byte) ([]byte, error) {
	return dpapiProtect(plaintext)
}

// unprotect 用 DPAPI 机器作用域解密密文。
func unprotect(blob []byte) ([]byte, error) {
	return dpapiUnprotect(blob)
}

// dpapiProtect 调 CryptProtectData（LOCAL_MACHINE + UI_FORBIDDEN + 应用熵）。
func dpapiProtect(plaintext []byte) ([]byte, error) {
	in := dataBlobOf(plaintext)
	entropy := dataBlobOf(dpapiEntropy)
	var out windows.DataBlob
	err := windows.CryptProtectData(
		&in,
		nil, // description（*uint16）：不写，避免落任何明文线索
		&entropy,
		0,   // reserved
		nil, // promptStruct：UI_FORBIDDEN 下必须为 nil
		windows.CRYPTPROTECT_LOCAL_MACHINE|windows.CRYPTPROTECT_UI_FORBIDDEN,
		&out,
	)
	// in.Data/entropy.Data 指向 Go 内存：系统调用返回前必须保活，否则 GC 可能提前回收。
	runtime.KeepAlive(plaintext)
	runtime.KeepAlive(dpapiEntropy)
	if err != nil {
		return nil, fmt.Errorf("CryptProtectData 失败：%w", err)
	}
	// CryptProtectData 用 LocalAlloc 分配 out.Data，必须 LocalFree，否则每加密一个
	// 字段泄漏一块内存（notify 每次保存都会重封全部字段，泄漏会累积）。
	defer func() {
		if out.Data != nil {
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) //nolint:gosec // G103: out.Data 由 CryptProtectData 经 LocalAlloc 分配，转 Handle 交给 LocalFree
		}
	}()
	return copyDataBlob(&out), nil
}

// dpapiUnprotect 调 CryptUnprotectData（机器作用域 + 应用熵）。
func dpapiUnprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, fmt.Errorf("密文为空")
	}
	in := dataBlobOf(blob)
	entropy := dataBlobOf(dpapiEntropy)
	var out windows.DataBlob
	// name 传 nil：我们不依赖 DPAPI 返回的描述串（它可能含平台信息，且需 LocalFree）。
	err := windows.CryptUnprotectData(
		&in,
		nil,
		&entropy,
		0,
		nil,
		windows.CRYPTPROTECT_UI_FORBIDDEN,
		&out,
	)
	runtime.KeepAlive(blob)
	runtime.KeepAlive(dpapiEntropy)
	if err != nil {
		// 典型原因：换了机器/换了系统用户配置/密文被篡改。错误文本只描述原因类别，
		// 不带密文内容（密文本身虽不可读，也没必要进日志）。
		return nil, fmt.Errorf("CryptUnprotectData 失败（密文可能来自其它机器/用户，或已损坏）：%w", err)
	}
	defer func() {
		if out.Data != nil {
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) //nolint:gosec // G103: out.Data 由 CryptUnprotectData 经 LocalAlloc 分配，转 Handle 交给 LocalFree
		}
	}()
	return copyDataBlob(&out), nil
}

// dataBlobOf 把 Go 字节切片包成 DPAPI 的 DATA_BLOB（不拷贝，调用期间必须保活）。
func dataBlobOf(b []byte) windows.DataBlob {
	if len(b) == 0 {
		return windows.DataBlob{}
	}
	n := len(b)
	if n > math.MaxUint32 {
		// DATA_BLOB.Size 是 ULONG（32 位）：超过 4 GiB 的输入无法表达。
		// 不把截断后的长度交给系统（会按错误长度读内存），返回空 blob 让 DPAPI
		// 以参数错误失败，错误由调用方包装后返回。
		return windows.DataBlob{}
	}
	return windows.DataBlob{Size: uint32(n), Data: &b[0]}
}

// copyDataBlob 把系统分配的 DATA_BLOB 拷回 Go 字节切片（调用方随后负责 LocalFree）。
func copyDataBlob(blob *windows.DataBlob) []byte {
	if blob == nil || blob.Size == 0 || blob.Data == nil {
		return nil
	}
	out := make([]byte, int(blob.Size))
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(blob.Data)), int(blob.Size))) //nolint:gosec // G103: blob.Data 由 DPAPI 经 LocalAlloc 分配，拷贝在调用方 LocalFree 前完成
	return out
}
