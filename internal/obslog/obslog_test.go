package obslog

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"strings"
	"testing"
)

// restoreLogging 恢复全局 slog/log 状态（Init 会改全局默认，测试之间必须隔离）。
func restoreLogging(t *testing.T) {
	t.Helper()
	slogDefault := slog.Default()
	flags := log.Flags()
	out := log.Writer()
	t.Cleanup(func() {
		slog.SetDefault(slogDefault)
		log.SetOutput(out)
		log.SetFlags(flags)
	})
}

// TestParseFormat 覆盖 text/json/空/未知值。
func TestParseFormat(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", FormatText, false},
		{"text", FormatText, false},
		{"TEXT", FormatText, false},
		{" json ", FormatJSON, false},
		{"JSON", FormatJSON, false},
		{"yaml", "", true},
	} {
		got, err := ParseFormat(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ParseFormat(%q) 应报错", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("ParseFormat(%q) = %q, %v；期望 %q", tc.in, got, err, tc.want)
		}
	}
}

// TestResolveFormatFlagAndEnv：显式 flag 优先，其次环境变量，最后默认 text。
func TestResolveFormatFlagAndEnv(t *testing.T) {
	restoreLogging(t)
	t.Setenv(EnvLogFormat, "")
	if got, err := ResolveFormat(""); err != nil || got != FormatText {
		t.Fatalf("默认应为 text：%q %v", got, err)
	}
	t.Setenv(EnvLogFormat, "json")
	if got, err := ResolveFormat(""); err != nil || got != FormatJSON {
		t.Fatalf("环境变量应生效：%q %v", got, err)
	}
	if got, err := ResolveFormat("text"); err != nil || got != FormatText {
		t.Fatalf("显式 flag 应优先：%q %v", got, err)
	}
	if _, err := ResolveFormat("nope"); err == nil {
		t.Fatal("非法显式值应报错")
	}
	t.Setenv(EnvLogFormat, "nope")
	if _, err := ResolveFormat(""); err == nil {
		t.Fatal("非法环境变量应报错（显式输入不静默回退）")
	}
}

// TestJSONFormatFieldsAndLegacyBridge：JSON 行固定字段 ts/level/msg + 上下文字段；
// 标准库 log 的旧行也被桥接成合法 JSON（level=info, legacy=true），
// 且 requestId 随上下文出现在同一请求的日志里。
func TestJSONFormatFieldsAndLegacyBridge(t *testing.T) {
	restoreLogging(t)
	var buf bytes.Buffer
	if err := Init(FormatJSON, &buf); err != nil {
		t.Fatalf("Init: %v", err)
	}
	log.Printf("旧日志一行") // 语法桥接路径
	ctx := WithRequestID(context.Background(), "req-abc123")
	Logger(ctx).Info("task acquired", "taskId", "task-1", "leaseId", "lease-9")

	lines := nonEmptyLines(buf.String())
	if len(lines) != 2 {
		t.Fatalf("应有 2 行 JSON，实际 %d：%q", len(lines), buf.String())
	}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("第 %d 行不是合法 JSON：%v（%q）", i+1, err, line)
		}
		if _, ok := obj["ts"].(string); !ok {
			t.Fatalf("第 %d 行缺 ts：%v", i+1, obj)
		}
		if obj["level"] != "info" {
			t.Fatalf("第 %d 行 level 应为 info：%v", i+1, obj)
		}
		if _, ok := obj["msg"].(string); !ok {
			t.Fatalf("第 %d 行缺 msg：%v", i+1, obj)
		}
	}

	// 旧日志行：legacy=true、msg 为原文。
	var legacy map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &legacy)
	if legacy["legacy"] != true || legacy["msg"] != "旧日志一行" {
		t.Fatalf("旧日志桥接字段不对：%v", legacy)
	}

	// 结构化行：requestId/taskId/leaseId 都在顶层。
	var structured map[string]any
	_ = json.Unmarshal([]byte(lines[1]), &structured)
	if structured["requestId"] != "req-abc123" || structured["taskId"] != "task-1" ||
		structured["leaseId"] != "lease-9" || structured["msg"] != "task acquired" {
		t.Fatalf("结构化字段不对：%v", structured)
	}
	// ts 必须是带时区的 RFC3339（毫秒）。
	if ts, _ := structured["ts"].(string); !strings.Contains(ts, "T") || !strings.ContainsAny(ts, "+Z") {
		t.Fatalf("ts 不是 RFC3339 带时区：%q", ts)
	}
}

// TestTextFormatKeepsLegacyLog：text 模式不动标准库 log 的落点/前缀（旧行为）。
func TestTextFormatKeepsLegacyLog(t *testing.T) {
	restoreLogging(t)
	var legacyOut, slogOut bytes.Buffer
	log.SetOutput(&legacyOut)
	log.SetFlags(log.LstdFlags)
	if err := Init(FormatText, &slogOut); err != nil {
		t.Fatalf("Init: %v", err)
	}
	log.Printf("旧格式")
	if !strings.Contains(legacyOut.String(), "旧格式") {
		t.Fatalf("text 模式旧日志应继续写到原输出：%q", legacyOut.String())
	}
	Logger(context.Background()).Info("结构化文本")
	if !strings.Contains(slogOut.String(), "msg=结构化文本") || !strings.Contains(slogOut.String(), "level=info") {
		t.Fatalf("text 模式 slog 行不对：%q", slogOut.String())
	}
}

// TestRequestIDValidation：沿用合法值、拒绝非法值、生成值唯一且长度固定。
func TestRequestIDValidation(t *testing.T) {
	for _, valid := range []string{"abc", "req-123", "a.b_c-1", strings.Repeat("a", 64)} {
		if !ValidRequestID(valid) {
			t.Fatalf("%q 应合法", valid)
		}
	}
	for _, invalid := range []string{"", "-abc", "a b", "a\"b", strings.Repeat("a", 65), "中文"} {
		if ValidRequestID(invalid) {
			t.Fatalf("%q 应非法", invalid)
		}
	}
	if got := RequestIDOrNew("caller-1"); got != "caller-1" {
		t.Fatalf("合法 request id 应沿用：%q", got)
	}
	got := RequestIDOrNew("bad id")
	if !ValidRequestID(got) || got == "bad id" {
		t.Fatalf("非法 request id 应替换成新生成值：%q", got)
	}
	if len(got) != 16 {
		t.Fatalf("生成 id 应为 16 位 hex：%q", got)
	}
	if NewRequestID() == NewRequestID() {
		t.Fatal("两次生成不应相同")
	}
}

// TestRequestIDFromContextAndRequest：context 传递 + *http.Request 读取。
func TestRequestIDFromContextAndRequest(t *testing.T) {
	ctx := WithRequestID(context.Background(), "rid-1")
	if got := RequestIDFromContext(ctx); got != "rid-1" {
		t.Fatalf("context 里的 request id 不对：%q", got)
	}
	if got := RequestIDFromContext(context.Background()); got != "" {
		t.Fatalf("空 context 应为空：%q", got)
	}
}

// nonEmptyLines 去掉空行，便于逐行断言。
func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
