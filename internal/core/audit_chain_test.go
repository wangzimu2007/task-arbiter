package core

// T51 审计哈希链的算法层测试：canonical JSON 的**固定形状**与哈希黄金值。
//
// 为什么要有黄金值：字段顺序/编码规则就是「链的格式版本」。任何一次无心改动
// （重排字段、换成带空格 JSON、改用别的转义）都会让所有历史事件验不过；这里用
// 固定输入钉住输出，改算法必须显式改测试并在 docs/AUDIT-LOG.md 记录升版本。

import (
	"strings"
	"testing"
)

// canonical JSON 必须是固定字段序 + 紧凑输出；detail 本身作为字符串被转义。
func TestAuditCanonicalPayloadFixedShape(t *testing.T) {
	got := string(AuditCanonicalPayload(
		7, "2026-12-02T10:00:00", "task_approved", "desktop", `{"id":"t1"}`, "abc"))
	want := `{"id":7,"at":"2026-12-02T10:00:00","kind":"task_approved",` +
		`"actor":"desktop","detail":"{\"id\":\"t1\"}","prevHash":"abc"}`
	if got != want {
		t.Fatalf("canonical JSON 形状变了（等于换链）：\n got=%s\nwant=%s", got, want)
	}
}

// 黄金值：固定输入的 SHA-256（小写 hex）。改字段/顺序/编码都会变。
func TestAuditEventHashGolden(t *testing.T) {
	got := AuditEventHash(1, "2026-12-02T10:00:00", "backup_created", "desktop", `{"name":"a.db"}`, "")
	const want = "6e450c55a625f7c42eb818e61a9846f8cc506fd0b589bf6a7c21b2b4d400fd80"
	if got != want {
		t.Fatalf("哈希算法/编码变了（等于换链）：got %s want %s", got, want)
	}
	if len(got) != 64 || strings.ToLower(got) != got {
		t.Fatalf("哈希应是小写 hex 64 字符：%q", got)
	}
}

// prevHash 参与哈希：同一条事件接在不同的前驱后必须得到不同哈希（防链分叉伪造）。
func TestAuditEventHashDependsOnPrev(t *testing.T) {
	a := AuditEventHash(2, "2026-12-02T10:00:00", "k", "api", "d", "")
	b := AuditEventHash(2, "2026-12-02T10:00:00", "k", "api", "d", "deadbeef")
	if a == b {
		t.Fatal("prevHash 必须参与哈希")
	}
}

// JSON 标准转义是确定性的：<、>、& 统一转成 \u003c/\u003e/\u0026（不依赖调用方）。
func TestAuditCanonicalPayloadHTMLEscaping(t *testing.T) {
	got := string(AuditCanonicalPayload(2, "2026-12-02T10:00:01", "x", "api", "<tag>&", ""))
	if !strings.Contains(got, `\u003ctag\u003e\u0026`) {
		t.Fatalf("<、>、& 应按 encoding/json 默认转义：%s", got)
	}
}

// 创世 prevHash 用空串（不是 64 个 0）。
func TestAuditGenesisPrevHashIsEmpty(t *testing.T) {
	if AuditGenesisPrevHash != "" {
		t.Fatalf("创世 prevHash 必须是空串，实际 %q", AuditGenesisPrevHash)
	}
}
