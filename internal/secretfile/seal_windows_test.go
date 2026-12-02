//go:build windows

package secretfile

// T67：Windows DPAPI 机器作用域的专项断言。
//
// 这里只做「本机一定成立」的检查：算法标识、密文形态、roundtrip、以及**密文离开
// 当前机器/身份后不可解**这类负向行为不在这里测（换机无法在单测里模拟，写进文档）。

import (
	"encoding/base64"
	"strings"
	"testing"
)

// TestWindowsEnvelopeUsesDPAPIMachine 断言 Windows 上封装算法是 dpapim。
func TestWindowsEnvelopeUsesDPAPIMachine(t *testing.T) {
	sealed, err := Seal([]byte("secret"))
	if err != nil {
		t.Fatalf("DPAPI 封装失败：%v", err)
	}
	alg, ok := Algorithm(sealed)
	if !ok || alg != AlgorithmDPAPIMachine {
		t.Fatalf("Windows 应使用 %q，实际 %q（ok=%v）", AlgorithmDPAPIMachine, alg, ok)
	}
}

// TestWindowsDPAPIBlobShape 断言载荷是 DPAPI 二进制（DATA_BLOB），不是可逆明文编码。
func TestWindowsDPAPIBlobShape(t *testing.T) {
	plain := []byte("SCT123456T0ken")
	sealed, err := Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	prefix := EnvelopePrefix + EnvelopeVersion + ":" + AlgorithmDPAPIMachine + ":"
	if !strings.HasPrefix(sealed, prefix) {
		t.Fatalf("封装前缀不对：%q", sealed)
	}
	blob, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(sealed, prefix))
	if err != nil {
		t.Fatalf("载荷不是合法 base64url：%v", err)
	}
	// DPAPI 输出远大于明文（带描述/校验结构），且不含明文子串。
	if len(blob) <= len(plain) {
		t.Fatalf("DPAPI 密文长度异常：%d（明文 %d）", len(blob), len(plain))
	}
	if strings.Contains(string(blob), string(plain)) {
		t.Fatalf("DPAPI 密文里出现了明文")
	}
}

// TestWindowsDPAPIRoundTripLarge 覆盖较大值的 DPAPI 往返（32KB）。
func TestWindowsDPAPIRoundTripLarge(t *testing.T) {
	plain := make([]byte, 32<<10)
	for i := range plain {
		plain[i] = byte(i * 31)
	}
	sealed, err := Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := Open(sealed)
	if err != nil {
		t.Fatalf("DPAPI 解封失败：%v", err)
	}
	if string(opened) != string(plain) {
		t.Fatalf("DPAPI 大值 roundtrip 不一致")
	}
}
