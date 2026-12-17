package api

// T53：通知渠道密钥环境变量注入的 API 级回归。
//
// 关键红线：环境变量密钥只能在**发送/摘要**时只读注入；管理 API 的「读旧值→合并→写回」
// 绝不能把环境变量值写进 notify-channels.json（否则「不落盘」承诺失效）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
)

// TestNotifyChannelUpdateDoesNotPersistEnvSecret：
// 渠道文件里没有 token、token 只来自环境变量；走一次 PUT/POST 更新后，
// 文件里仍不能出现该密钥，且摘要仍显示「已配置」。
func TestNotifyChannelUpdateDoesNotPersistEnvSecret(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	dir := filepath.Dir(s.Store.Path())
	path := filepath.Join(dir, notify.ChannelsFileName)
	raw := `{"version":1,"channels":[{"id":"ch-ab12cd34","type":"pushplus","name":"推送",` +
		`"enabled":true,"minSeverity":"info","config":{"server":"https://example.com/send"}}]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("写渠道文件失败：%v", err)
	}
	const secret = "env-only-secret-token"
	t.Setenv("ARBITER_NOTIFY_SECRET_CH_AB12CD34_TOKEN", secret)

	// 改一下服务器地址（config 出现 → 走「读旧值 → 按键合并 → 写回」分支）。
	code, out := post(t, s, "/api/notify/channels/ch-ab12cd34", map[string]any{
		"config": map[string]string{"server": "https://example.com/other"},
	})
	if code != 200 {
		t.Fatalf("更新渠道应 200：%d %v", code, out)
	}

	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读渠道文件失败：%v", err)
	}
	if strings.Contains(string(onDisk), secret) {
		t.Fatalf("环境变量密钥被写进了渠道文件：%s", onDisk)
	}
	if !strings.Contains(string(onDisk), "https://example.com/other") {
		t.Fatalf("普通字段应正常写回：%s", onDisk)
	}

	// 摘要（/api/state.notifyChannels）仍按 env 注入显示「已配置」。
	_, state := getDesktop(t, s, "/api/state")
	channels, _ := state["notifyChannels"].([]any)
	if len(channels) != 1 {
		t.Fatalf("应有一个渠道摘要：%v", state["notifyChannels"])
	}
	if configured, _ := channels[0].(map[string]any)["configured"].(bool); !configured {
		t.Fatalf("env 注入 token 后摘要应显示已配置：%v", channels[0])
	}
}
