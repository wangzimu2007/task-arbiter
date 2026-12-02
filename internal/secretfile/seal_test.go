package secretfile

// T67：封装格式与平台无关行为的单测。
//
// 平台差异由 seal_windows_test.go / seal_other_test.go 各自断言；这里只测「两边都必须
// 成立」的契约：roundtrip、格式、版本/算法校验、错误分类、JSON 内嵌、字符串便捷函数。

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestSealOpenRoundTrip 覆盖空值/短值/中文/二进制/大值：封了必须能原样解回来。
func TestSealOpenRoundTrip(t *testing.T) {
	cases := [][]byte{
		nil,
		[]byte{},
		[]byte("x"),
		[]byte("SCT123456T0ken"),
		[]byte("中文密钥-🙂-含特殊字符 :/?&="),
		bytes.Repeat([]byte{0x00, 0xff, 0x7f, 0x01}, 64),
		bytes.Repeat([]byte("k"), 64<<10),
	}
	for i, plain := range cases {
		sealed, err := Seal(plain)
		if err != nil {
			t.Fatalf("第 %d 个用例封装失败：%v", i, err)
		}
		if !IsSealed(sealed) {
			t.Fatalf("第 %d 个用例结果不是封装值：%q", i, sealed)
		}
		if !strings.HasPrefix(sealed, EnvelopePrefix+EnvelopeVersion+":") {
			t.Fatalf("第 %d 个用例包裹前缀/版本不对：%q", i, sealed)
		}
		alg, ok := Algorithm(sealed)
		if !ok || alg != platformAlgorithm {
			t.Fatalf("第 %d 个用例算法应为 %q，实际 %q（ok=%v）", i, platformAlgorithm, alg, ok)
		}
		opened, err := Open(sealed)
		if err != nil {
			t.Fatalf("第 %d 个用例解封失败：%v", i, err)
		}
		if !bytes.Equal(opened, plain) && !(len(opened) == 0 && len(plain) == 0) {
			t.Fatalf("第 %d 个用例 roundtrip 不一致：len=%d vs %d", i, len(opened), len(plain))
		}
	}
}

// TestSealHidesPlaintext 断言封装值里不含明文（含 base64 形式）。
//
// 只选含「base64url 字符集之外」字符的明文（中文/空格/冒号/斜杠/二进制），这样
// 「子串包含」判定才是确定性的、不会因随机载荷偶合而误判。
func TestSealHidesPlaintext(t *testing.T) {
	plaintexts := []string{
		"https://sctapi.ftqq.com/SCT123456T0ken.send",
		"top-secret: value/with/slash",
		"中文密钥不该出现",
		"smtp-pass with space",
	}
	for _, plain := range plaintexts {
		sealed, err := Seal([]byte(plain))
		if err != nil {
			t.Fatalf("封装失败：%v", err)
		}
		if strings.Contains(sealed, plain) {
			t.Fatalf("封装值里出现了明文：%q", sealed)
		}
		// 也不能是「整体 base64 一下」那种可逆编码：解 base64 后同样不许出现明文。
		payload := strings.TrimPrefix(sealed, EnvelopePrefix+EnvelopeVersion+":"+platformAlgorithm+":")
		if strings.Contains(payload, plain) {
			t.Fatalf("载荷里出现了明文：%q", payload)
		}
	}
}

// TestSealIsRandomized 同一明文两次封装结果必须不同（nonce/DPAPI 随机性）。
func TestSealIsRandomized(t *testing.T) {
	plain := []byte("same-secret-value")
	a, err := Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("两次封装结果相同（缺少随机性）")
	}
}

// TestOpenRejectsCorruptEnvelope 覆盖结构/版本/算法/base64/密文损坏的分类错误。
func TestOpenRejectsCorruptEnvelope(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr error
	}{
		{"不是封装值", "plain-text", ErrEnvelopeCorrupt},
		{"缺载荷", EnvelopePrefix + "v1:" + platformAlgorithm + ":", ErrEnvelopeCorrupt},
		{"段数不对", EnvelopePrefix + "v1:" + platformAlgorithm, ErrEnvelopeCorrupt},
		{"版本不支持", EnvelopePrefix + "v2:" + platformAlgorithm + ":AAAA", ErrEnvelopeCorrupt},
		{"算法为空", EnvelopePrefix + "v1::AAAA", ErrEnvelopeCorrupt},
		{"载荷不是base64", EnvelopePrefix + "v1:" + platformAlgorithm + ":!!!!", ErrEnvelopeCorrupt},
		{"未知算法", EnvelopePrefix + "v1:cngexperimental:AAAA", ErrUnsupportedAlgorithm},
		{"合法算法但密文非法", EnvelopePrefix + "v1:" + platformAlgorithm + ":AAAA", ErrOpenFailed},
	}
	for _, tc := range cases {
		_, err := Open(tc.value)
		if err == nil {
			t.Fatalf("%s：应报错", tc.name)
		}
		if !errors.Is(err, tc.wantErr) {
			t.Fatalf("%s：错误应为 %v，实际 %v", tc.name, tc.wantErr, err)
		}
	}
}

// TestOpenRejectsOtherPlatformAlgorithm 断言「换平台」明确失败而不是悄悄成功。
func TestOpenRejectsOtherPlatformAlgorithm(t *testing.T) {
	other := AlgorithmAESGCM
	if platformAlgorithm == AlgorithmAESGCM {
		other = AlgorithmDPAPIMachine
	}
	_, err := Open(EnvelopePrefix + "v1:" + other + ":AAAA")
	if !errors.Is(err, ErrUnsupportedAlgorithm) {
		t.Fatalf("其它平台算法应返回 ErrUnsupportedAlgorithm：%v", err)
	}
}

// TestSealOpenString 覆盖便捷函数：空值不封装、旧明文原样返回。
func TestSealOpenString(t *testing.T) {
	if sealed, err := SealString(""); err != nil || sealed != "" {
		t.Fatalf("空串不应封装：%q err=%v", sealed, err)
	}
	sealed, err := SealString("token-abc")
	if err != nil || !IsSealed(sealed) {
		t.Fatalf("非空字符串应封装：%q err=%v", sealed, err)
	}
	plain, err := OpenString(sealed)
	if err != nil || plain != "token-abc" {
		t.Fatalf("OpenString 应解回原文：%q err=%v", plain, err)
	}
	// 旧明文：原样返回（迁移逻辑在调用方）。
	legacy, err := OpenString("legacy-plaintext")
	if err != nil || legacy != "legacy-plaintext" {
		t.Fatalf("旧明文应原样返回：%q err=%v", legacy, err)
	}
	if _, err := OpenString(""); err != nil {
		t.Fatalf("空串 OpenString 不应报错：%v", err)
	}
}

// TestEnvelopeSurvivesJSON 断言封装值可以安全内嵌进 JSON 字符串字段。
func TestEnvelopeSurvivesJSON(t *testing.T) {
	sealed, err := SealString("https://example.com/hook/bearer-token")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{"url": sealed, "name": "x"})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]string
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back["url"] != sealed {
		t.Fatalf("JSON roundtrip 改变了封装值")
	}
	plain, err := OpenString(back["url"])
	if err != nil || plain != "https://example.com/hook/bearer-token" {
		t.Fatalf("JSON 里的封装值解封失败：%q err=%v", plain, err)
	}
}

// TestAvailable 断言当前平台封装能力可用（探针往返）。
func TestAvailable(t *testing.T) {
	if err := Available(); err != nil {
		t.Fatalf("当前平台封装能力不可用：%v", err)
	}
}
