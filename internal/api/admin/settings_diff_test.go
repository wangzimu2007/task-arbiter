package admin

// T36：settingsDiff 对敏感字段只记 {field,secret,changed}，不写 from/to
// （events 会进 /api/audit 与导出 zip，原值等于把 Server酱 key 泄漏到审计里）。

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	secretOld = "https://sctapi.ftqq.com/OLD-T36-SECRET.send"
	secretNew = "https://sctapi.ftqq.com/NEW-T36-SECRET.send"
)

// TestSettingsDiffSensitiveFieldNoValues：敏感字段变更只报「变了」，不带旧值/新值。
func TestSettingsDiffSensitiveFieldNoValues(t *testing.T) {
	changes := settingsDiff(
		core.Settings{NotifyWechatURL: secretOld},
		core.Settings{NotifyWechatURL: secretNew},
	)
	if len(changes) != 1 {
		t.Fatalf("应只有 1 处变更：%v", changes)
	}
	ch := changes[0]
	if ch["field"] != "notifyWechatURL" {
		t.Fatalf("字段名不对：%v", ch)
	}
	for _, k := range []string{"from", "to"} {
		if _, has := ch[k]; has {
			t.Fatalf("敏感字段不该写 %s：%v", k, ch)
		}
	}
	if ch["secret"] != true || ch["changed"] != true {
		t.Fatalf("敏感字段应为 {secret:true,changed:true}：%v", ch)
	}
	// 序列化后也不得出现原值（审计 detail 就是序列化结果）
	if raw := strings.Join([]string{chString(ch)}, ""); strings.Contains(raw, "T36-SECRET") {
		t.Fatalf("审计变更项不得含原值：%s", raw)
	}
}

// TestSettingsDiffNonSensitiveKeepsValues：普通字段的 from/to 保留（审计可读性不变）。
func TestSettingsDiffNonSensitiveKeepsValues(t *testing.T) {
	changes := settingsDiff(
		core.Settings{NotifyToast: false},
		core.Settings{NotifyToast: true},
	)
	if len(changes) != 1 {
		t.Fatalf("应只有 1 处变更：%v", changes)
	}
	if changes[0]["field"] != "notifyToast" || changes[0]["from"] != false || changes[0]["to"] != true {
		t.Fatalf("普通字段 from/to 应保留：%v", changes[0])
	}
	if _, has := changes[0]["secret"]; has {
		t.Fatalf("普通字段不该有 secret 标记：%v", changes[0])
	}
}

// TestSettingsDiffUnchangedFieldAbsent：值没变就不产生变更项（不误报）。
func TestSettingsDiffUnchangedFieldAbsent(t *testing.T) {
	s := core.Settings{NotifyWechatURL: secretOld, NotifyToast: true}
	if changes := settingsDiff(s, s); len(changes) != 0 {
		t.Fatalf("没有变化时不该产生变更项：%v", changes)
	}
}

// chString 把变更项转成便于检查的字面量（避免直接依赖 encoding/json 的字段顺序）。
func chString(ch map[string]any) string {
	var b strings.Builder
	for _, k := range []string{"field", "from", "to", "secret", "changed"} {
		if v, has := ch[k]; has {
			b.WriteString(k + "=" + toStr(v) + ";")
		}
	}
	return b.String()
}

func toStr(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool:
		if val {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}
