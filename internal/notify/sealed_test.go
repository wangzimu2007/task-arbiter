package notify

// T67：通知渠道密钥静态加密的专项测试。
//
// 覆盖验收要求：
//   - 秘密字段落盘后文件里读不到明文（含「文件字节不含原始密钥」的硬断言）；
//   - 读回内存时自动解封，provider 发送用的是解封后的明文（假 TLS 服务断言请求路径）；
//   - 旧明文文件一次性迁移、幂等（二次启动文件字节不变）；
//   - 轮换（更新密钥）重新封装、旧值不再出现在文件里；
//   - 环境变量注入仍优先于文件（env > 封装文件），且环境变量值不落盘；
//   - 非秘密字段保持可读（排障/Diff 友好），摘要不泄漏密钥。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

// readChannelFile 读渠道文件原始字节（失败即终止用例）。
func readChannelFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读渠道文件失败：%v", err)
	}
	return raw
}

// TestSecretConfigKeyClassification 钉住「哪些配置键算秘密」的边界。
func TestSecretConfigKeyClassification(t *testing.T) {
	secrets := []string{"url", "token", "bottoken", "PASS", "key", "appsecret", "devicetoken", "apptoken", "uids", "headers", "topic", " URL "}
	for _, k := range secrets {
		if !IsSecretConfigKey(k) {
			t.Fatalf("配置键 %q 应算秘密（必须封装）", k)
		}
	}
	notSecrets := []string{"host", "port", "user", "from", "to", "chatid", "server", "appid", "method", "tls", "preset", "body", "id", "name"}
	for _, k := range notSecrets {
		if IsSecretConfigKey(k) {
			t.Fatalf("配置键 %q 不该算秘密（保持可读）", k)
		}
	}
}

// TestChannelStoreSealsSecretsOnDisk：写盘后文件里只有封装值，内存里仍是明文。
func TestChannelStoreSealsSecretsOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	store := NewChannelStore(path)
	const (
		botToken = "123456:AAG-top-secret-token"
		chatID   = "987654321"
	)
	created, err := store.Create(Channel{
		ID:          "ch-tg",
		Type:        "telegram",
		Name:        "Telegram 测试",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      map[string]string{"bottoken": botToken, "chatid": chatID},
	})
	if err != nil {
		t.Fatalf("创建渠道失败：%v", err)
	}
	if created.Config["bottoken"] != botToken {
		t.Fatalf("返回值应是明文配置：%q", created.Config["bottoken"])
	}

	raw := string(readChannelFile(t, path))
	if strings.Contains(raw, botToken) {
		t.Fatalf("渠道文件里出现了明文 bot token：%s", raw)
	}
	if !strings.Contains(raw, secretfile.EnvelopePrefix) {
		t.Fatalf("渠道文件里应有封装值：%s", raw)
	}
	// 非秘密字段保持可读（否则排障/Diff 全瞎）。
	if !strings.Contains(raw, chatID) {
		t.Fatalf("非秘密字段 chatid 应保持明文可读：%s", raw)
	}
	// JSON 结构仍然合法，且封装的键就是 bottoken。
	var f channelsFile
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatalf("渠道文件仍是合法 JSON：%v", err)
	}
	if !strings.HasPrefix(f.Channels[0].Config["bottoken"], secretfile.EnvelopePrefix) {
		t.Fatalf("bottoken 落盘应为封装值：%q", f.Channels[0].Config["bottoken"])
	}

	// 内存视图是明文（provider 发送/校验直接用）。
	list, err := store.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("读回列表失败：%v %v", err, list)
	}
	if list[0].Config["bottoken"] != botToken {
		t.Fatalf("读回应自动解封：%q", list[0].Config["bottoken"])
	}

	// 换一个 store 实例（模拟进程重启）再读，结果一致。
	store2 := NewChannelStore(path)
	list2, err := store2.List()
	if err != nil || len(list2) != 1 || list2[0].Config["bottoken"] != botToken {
		t.Fatalf("重启后读回失败：%v %v", err, list2)
	}
	// 只读路径不应改写文件（已封装 = 不需要迁移）。
	if got := string(readChannelFile(t, path)); got != raw {
		t.Fatalf("只读加载不应改写已封装的渠道文件")
	}
}

// TestChannelStoreMigratesLegacyPlaintextOnce：旧明文一次性迁移 + 幂等。
func TestChannelStoreMigratesLegacyPlaintextOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	const legacyURL = "https://sctapi.ftqq.com/SCT-legacy-secret.send"
	legacy := `{
  "version": 1,
  "channels": [
    {
      "id": "ch-legacy",
      "type": "serverchan",
      "name": "旧渠道",
      "enabled": true,
      "minSeverity": "info",
      "quietHours": {},
      "config": {"url": "` + legacyURL + `"}
    }
  ]
}
`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("写入旧明文文件失败：%v", err)
	}

	store := NewChannelStore(path)
	list, err := store.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("读旧明文文件失败：%v %v", err, list)
	}
	if list[0].Config["url"] != legacyURL {
		t.Fatalf("读回应保持原值：%q", list[0].Config["url"])
	}

	raw1 := readChannelFile(t, path)
	if strings.Contains(string(raw1), legacyURL) {
		t.Fatalf("迁移后文件仍含明文 URL：%s", raw1)
	}
	if !strings.Contains(string(raw1), secretfile.EnvelopePrefix) {
		t.Fatalf("迁移后文件应含封装值：%s", raw1)
	}
	// 其余结构不变（版本/渠道 id）。
	var f channelsFile
	if err := json.Unmarshal(raw1, &f); err != nil || f.Version != channelsSchemaVersion || len(f.Channels) != 1 || f.Channels[0].ID != "ch-legacy" {
		t.Fatalf("迁移不应破坏文件结构：%v %s", err, raw1)
	}

	// 二次启动（新 store 再读）：一切正常且**文件字节不变**（幂等，不重复迁移/重封）。
	store2 := NewChannelStore(path)
	list2, err := store2.List()
	if err != nil || len(list2) != 1 || list2[0].Config["url"] != legacyURL {
		t.Fatalf("二次启动读回失败：%v %v", err, list2)
	}
	if raw2 := readChannelFile(t, path); string(raw2) != string(raw1) {
		t.Fatalf("二次启动不应重复迁移（文件被改写）")
	}
}

// TestChannelRotationRewrapsSecret：更新密钥后重新封装，旧/新明文都不在文件里。
func TestChannelRotationRewrapsSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	store := NewChannelStore(path)
	const oldURL = "https://sctapi.ftqq.com/SCT-old-key.send"
	ch, err := store.Create(Channel{
		ID: "ch-rot", Type: "serverchan", Name: "轮换", Enabled: true,
		MinSeverity: SeverityInfo, Config: map[string]string{"url": oldURL},
	})
	if err != nil {
		t.Fatalf("创建失败：%v", err)
	}
	const newURL = "https://sctapi.ftqq.com/SCT-new-key-20261202.send"
	ch.Config["url"] = newURL
	if _, err := store.Update(ch); err != nil {
		t.Fatalf("轮换更新失败：%v", err)
	}
	raw := string(readChannelFile(t, path))
	if strings.Contains(raw, newURL) || strings.Contains(raw, oldURL) {
		t.Fatalf("轮换后文件里仍含明文密钥：%s", raw)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].Config["url"] != newURL {
		t.Fatalf("轮换后读回应是新密钥：%v %v", err, list)
	}
}

// TestSealedChannelSendsWithUnsealedSecret：假 TLS 服务断言「发送用的是解封后的密钥」。
func TestSealedChannelSendsWithUnsealedSecret(t *testing.T) {
	const secretPath = "/hook/SCT-secret-for-send"
	gotPath := make(chan string, 1)
	ts, tsCtx := tlsTestContext(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case gotPath <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"code":0}`)
	})
	_ = tsCtx

	path := filepath.Join(t.TempDir(), ChannelsFileName)
	m := NewManager(path, ts.Client(), nil, nil)
	if _, err := m.CreateChannel(Channel{
		ID: "ch-send", Type: "webhook", Name: "发送验证", Enabled: true,
		MinSeverity: SeverityInfo,
		Config:      map[string]string{"url": ts.URL + secretPath},
	}); err != nil {
		t.Fatalf("创建渠道失败：%v", err)
	}
	// 落盘已封装（前提断言）。
	if raw := string(readChannelFile(t, path)); strings.Contains(raw, "SCT-secret-for-send") {
		t.Fatalf("发送前文件里不应有明文密钥")
	}
	delivery, err := m.TestChannel(context.Background(), "ch-send")
	if err != nil || delivery.Status != DeliverySent {
		t.Fatalf("测试发送失败：%v（delivery=%+v）", err, delivery)
	}
	select {
	case got := <-gotPath:
		if got != secretPath {
			t.Fatalf("假服务收到的路径应是解封后的密钥路径：%q", got)
		}
	default:
		t.Fatalf("假服务没有收到请求")
	}
}

// TestEnvSecretOverridesSealedFile：env > 封装文件，且 env 值不写回文件。
func TestEnvSecretOverridesSealedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	m := NewManager(path, nil, nil, nil)
	fileURL := "https://file.example.com/hook/FILE-KEY"
	if _, err := m.CreateChannel(Channel{
		ID: "ch-env", Type: "webhook", Name: "env 覆盖", Enabled: true,
		MinSeverity: SeverityInfo, Config: map[string]string{"url": fileURL},
	}); err != nil {
		t.Fatalf("创建渠道失败：%v", err)
	}
	envURL := "https://env.example.com/hook/ENV-KEY"
	t.Setenv(envSecretPrefixForChannel("ch-env")+"URL", envURL)

	channels, err := m.Channels()
	if err != nil || len(channels) != 1 {
		t.Fatalf("读渠道失败：%v %v", err, channels)
	}
	if channels[0].Config["url"] != envURL {
		t.Fatalf("环境变量应优先于文件：%q", channels[0].Config["url"])
	}
	raw := string(readChannelFile(t, path))
	if strings.Contains(raw, "ENV-KEY") {
		t.Fatalf("环境变量值绝不能写进渠道文件：%s", raw)
	}
	// 摘要里也不能出现任何密钥明文。
	summaries, err := json.Marshal(m.Summaries())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"ENV-KEY", "FILE-KEY", "file.example.com"} {
		if strings.Contains(string(summaries), secret) {
			t.Fatalf("摘要泄漏了密钥/地址：%s", summaries)
		}
	}
}

// TestChannelStoreRejectsCorruptSecretEnvelope：换机器/损坏时明确报错，不当成空配置。
func TestChannelStoreRejectsCorruptSecretEnvelope(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	// 合法结构 + 一个"看起来像封装值但解不开"的算法（模拟来自其它平台）。
	other := secretfile.AlgorithmAESGCM
	if alg, _ := secretfile.Algorithm(mustSeal(t, "x")); alg == other {
		other = secretfile.AlgorithmDPAPIMachine
	}
	legacy := `{"version":1,"channels":[{"id":"ch-bad","type":"webhook","name":"坏渠道","enabled":true,` +
		`"minSeverity":"info","quietHours":{},"config":{"url":"arbiter-secret:v1:` + other + `:AAAA"}}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewChannelStore(path)
	if _, err := store.List(); err == nil {
		t.Fatalf("无法解封的密钥应明确报错，而不是当成未配置")
	}
	// 报错不得包含任何密钥材料。
	if _, err := store.List(); strings.Contains(err.Error(), "AAAA") {
		t.Fatalf("错误文本不应回显密文载荷：%v", err)
	}
}

// mustSeal 封装一个测试值（失败即终止用例）。
func mustSeal(t *testing.T, plain string) string {
	t.Helper()
	sealed, err := secretfile.SealString(plain)
	if err != nil {
		t.Fatalf("封装测试值失败：%v", err)
	}
	return sealed
}
