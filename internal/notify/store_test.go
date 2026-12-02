package notify

// 渠道存储 / legacy 迁移测试（T42）。

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testChannel(id string) Channel {
	return Channel{
		ID:          id,
		Type:        "webhook",
		Name:        "测试 " + id,
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      map[string]string{"url": "https://example.com/hook/" + id},
	}
}

func TestChannelStoreCRUDAndAtomicWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	store := NewChannelStore(path)
	if store.HasFile() {
		t.Fatal("初始不应存在渠道文件")
	}
	created, err := store.Create(testChannel("ch-a"))
	if err != nil {
		t.Fatalf("创建渠道失败：%v", err)
	}
	if created.ID != "ch-a" {
		t.Fatalf("返回 id 不对：%q", created.ID)
	}
	if !store.HasFile() {
		t.Fatal("创建后应落盘")
	}
	if _, err := store.Create(testChannel("ch-a")); !errors.Is(err, ErrChannelExists) {
		t.Fatalf("重复 id 应返回 ErrChannelExists，实际 %v", err)
	}
	if _, err := store.Update(Channel{ID: "ch-missing", Type: "webhook", Name: "x", Config: map[string]string{"url": "https://e.com/h"}}); !errors.Is(err, ErrChannelNotFound) {
		t.Fatalf("更新不存在渠道应返回 ErrChannelNotFound，实际 %v", err)
	}
	updated := testChannel("ch-a")
	updated.Name = "改名"
	updated.Enabled = false
	if _, err := store.Update(updated); err != nil {
		t.Fatalf("更新失败：%v", err)
	}
	channels, err := store.List()
	if err != nil || len(channels) != 1 || channels[0].Name != "改名" || channels[0].Enabled {
		t.Fatalf("更新后列表不对：%v %v", err, channels)
	}
	// 文件是合法 JSON 且不含临时文件残留。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读渠道文件失败：%v", err)
	}
	var f channelsFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Version != channelsSchemaVersion {
		t.Fatalf("渠道文件结构不对：%v %s", err, raw)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".notify-") {
			t.Fatalf("残留临时文件：%s", e.Name())
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat 失败：%v", err)
		}
		// 密钥文件必须是 0600（Windows 上 Go 的 mode 语义不完整，只在类 Unix 上断言）。
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("渠道文件权限过宽：%v", info.Mode().Perm())
		}
	}
	removed, err := store.Delete("ch-a")
	if err != nil || !removed {
		t.Fatalf("删除失败：%v %v", err, removed)
	}
	removed, _ = store.Delete("ch-a")
	if removed {
		t.Fatal("重复删除应返回 false")
	}
}

func TestChannelStoreCorruptFileNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatalf("写入坏文件失败：%v", err)
	}
	store := NewChannelStore(path)
	if _, err := store.List(); err == nil {
		t.Fatal("损坏的渠道文件应报错")
	}
	if _, _, err := store.EnsureLegacyWechat("https://sctapi.ftqq.com/key.send"); err == nil {
		t.Fatal("文件损坏时迁移应失败而不是覆盖")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "{broken" {
		t.Fatalf("损坏文件被覆盖了：%q", raw)
	}
}

func TestEnsureLegacyWechatMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	store := NewChannelStore(path)
	const legacy = "https://sctapi.ftqq.com/SCT123456.send"

	ch, migrated, err := store.EnsureLegacyWechat(legacy)
	if err != nil || !migrated {
		t.Fatalf("首次迁移应成功：%v migrated=%v", err, migrated)
	}
	if ch.ID != LegacyChannelID || ch.Type != "serverchan" || ch.Name != LegacyChannelName {
		t.Fatalf("迁移出的渠道不对：%+v", ch)
	}
	if ch.Config["url"] != legacy {
		t.Fatal("迁移渠道应保留 legacy URL")
	}
	// 幂等：第二次不再迁移。
	if _, migrated, err := store.EnsureLegacyWechat(legacy); err != nil || migrated {
		t.Fatalf("迁移应幂等：%v migrated=%v", err, migrated)
	}
	// 用户清空渠道后（文件存在、空数组），重启也不能再塞回来。
	if _, err := store.Delete(LegacyChannelID); err != nil {
		t.Fatalf("清空渠道失败：%v", err)
	}
	if _, migrated, _ := store.EnsureLegacyWechat(legacy); migrated {
		t.Fatal("渠道文件已存在时不应再次迁移")
	}
	// legacy URL 为空 → 什么都不做。
	emptyStore := NewChannelStore(filepath.Join(t.TempDir(), ChannelsFileName))
	if _, migrated, err := emptyStore.EnsureLegacyWechat("  "); err != nil || migrated {
		t.Fatalf("空 legacy URL 不应迁移：%v migrated=%v", err, migrated)
	}
	if emptyStore.HasFile() {
		t.Fatal("空 legacy URL 不应创建渠道文件")
	}
}

func TestEnsureLegacyWechatRejectsInvalidURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), ChannelsFileName)
	store := NewChannelStore(path)
	if _, migrated, err := store.EnsureLegacyWechat("http://sctapi.ftqq.com/key.send"); err == nil || migrated {
		t.Fatalf("http legacy URL 应迁移失败（校验拒绝）：migrated=%v", migrated)
	}
	if store.HasFile() {
		t.Fatal("迁移失败不应留下渠道文件")
	}
}
