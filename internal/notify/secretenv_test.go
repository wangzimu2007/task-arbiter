package notify

// T53：通知渠道密钥的环境变量注入。
//
// 约定：ARBITER_NOTIFY_SECRET_<CHANNEL_ID>_<CONFIG_KEY>（id 非字母数字换 '_'）。
// 优先级：环境变量 > notify-channels.json；环境变量值不写回文件、不进摘要明文。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestEnvSecretPrefixForChannel 钉住命名约定（含 '-' / '.' 归一化成 '_'）。
func TestEnvSecretPrefixForChannel(t *testing.T) {
	cases := map[string]string{
		"ch-ab12cd34":  "ARBITER_NOTIFY_SECRET_CH_AB12CD34_",
		"a.b_c-d":      "ARBITER_NOTIFY_SECRET_A_B_C_D_",
		"ServerChan07": "ARBITER_NOTIFY_SECRET_SERVERCHAN07_",
	}
	for id, want := range cases {
		if got := envSecretPrefixForChannel(id); got != want {
			t.Fatalf("id=%q prefix=%q want %q", id, got, want)
		}
	}
}

// TestApplyEnvSecrets 覆盖/不改入参/空值忽略。
func TestApplyEnvSecrets(t *testing.T) {
	base := Channel{
		ID:   "ch-ab12cd34",
		Type: "pushplus",
		Config: map[string]string{
			"server": "https://example.com/send",
		},
	}
	t.Setenv("ARBITER_NOTIFY_SECRET_CH_AB12CD34_TOKEN", "tok-from-env")
	t.Setenv("ARBITER_NOTIFY_SECRET_CH_AB12CD34_EMPTY", "") // 空值必须忽略

	got := ApplyEnvSecrets(base)
	if got.Config["token"] != "tok-from-env" {
		t.Fatalf("环境变量密钥应注入 token：%v", got.Config)
	}
	if got.Config["server"] != "https://example.com/send" {
		t.Fatalf("非环境变量字段应保持文件值：%v", got.Config)
	}
	if _, ok := got.Config["empty"]; ok {
		t.Fatalf("空环境变量不该注入：%v", got.Config)
	}
	if _, ok := base.Config["token"]; ok {
		t.Fatalf("ApplyEnvSecrets 不该改入参：%v", base.Config)
	}
}

// TestApplyEnvSecretsNoEnv 未设置环境变量时原样返回（内容相同）。
func TestApplyEnvSecretsNoEnv(t *testing.T) {
	base := Channel{ID: "ch-ab12cd34", Type: "pushplus", Config: map[string]string{"token": "file-tok"}}
	got := ApplyEnvSecrets(base)
	if got.Config["token"] != "file-tok" {
		t.Fatalf("没有环境变量时应保留文件值：%v", got.Config)
	}
}

// TestSummariesReflectEnvSecrets：摘要的 configured 反映环境变量注入，且文件不被改写。
func TestSummariesReflectEnvSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	// 渠道文件里没有 token（模拟「密钥只走环境变量，不落盘」）。
	raw := `{"version":1,"channels":[{"id":"ch-ab12cd34","type":"pushplus","name":"推送",` +
		`"enabled":true,"minSeverity":"info","config":{"server":"https://example.com/send"}}]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("写渠道文件失败：%v", err)
	}
	mgr := NewManager(path, nil, time.Now, nil)

	before := mgr.Summaries()
	if len(before) != 1 || before[0].Configured {
		t.Fatalf("没有 token 时应显示未配置：%+v", before)
	}

	t.Setenv("ARBITER_NOTIFY_SECRET_CH_AB12CD34_TOKEN", "tok-from-env")
	after := mgr.Summaries()
	if len(after) != 1 || !after[0].Configured {
		t.Fatalf("环境变量注入 token 后应显示已配置：%+v", after)
	}
	if after[0].Hint != "" && strings.Contains(after[0].Hint, "tok-from-env") {
		t.Fatalf("摘要不该泄漏完整密钥：%q", after[0].Hint)
	}

	// 文件一个字节都不该变（环境变量只读注入，绝不落盘）。
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读渠道文件失败：%v", err)
	}
	if string(onDisk) != raw {
		t.Fatalf("环境变量注入后文件被改写：%s", onDisk)
	}
}
