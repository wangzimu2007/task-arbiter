package modelcatalog

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDirValidAndContextLookup(t *testing.T) {
	dir := t.TempDir()
	raw := `{
		"id":"qwen4-262k","displayName":"Qwen4 262K","backend":"basalt",
		"class":"heavy","managed":true,"exclusiveGpu":true,
		"vramPeakGB":22.7,"ramPeakGB":0.9,"fileGB":18.7,
		"port":8095,"healthUrl":"http://127.0.0.1:8095/health",
		"healthModel":"qwen4-abliterated-262k",
		"startScript":"D:/qwen/start.ps1","stopScript":"D:/qwen/stop.ps1",
		"launchKind":"powershell",
		"contexts":[
			{"name":"262k","maxContext":262144,"kvCacheGB":3.0,"vramPeakGB":22.7},
			{"name":"128k","maxContext":131072,"kvCacheGB":1.5,"vramPeakGB":21.0}
		],
		"allowedCoTasks":["cpu","network","cloud-game"],
		"forbiddenCoTasks":["gpu"]
	}`
	if err := os.WriteFile(filepath.Join(dir, "qwen.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	m, ok := c.ByID("qwen4-262k")
	if !ok {
		t.Fatal("应能按 id 查到模型")
	}
	ctx, ok := m.ContextByName("128k")
	if !ok || ctx.MaxContext != 131072 || ctx.VramPeakGB != 21.0 {
		t.Fatalf("上下文查找错误：%+v ok=%v", ctx, ok)
	}
	if def, ok := m.ContextByName(""); !ok || def.Name != "262k" {
		t.Fatalf("空上下文应回第一档：%+v ok=%v", def, ok)
	}
	if ids := c.IDs(); len(ids) != 1 || ids[0] != "qwen4-262k" {
		t.Fatalf("IDs=%v", ids)
	}
}

func TestLoadDirRejectsInvalid(t *testing.T) {
	cases := []string{
		`{"id":"x","displayName":"X","backend":"b","class":"huge","vramPeakGB":1,"ramPeakGB":1,"contexts":[{"name":"a","maxContext":1,"vramPeakGB":1}]}`,
		`{"id":"x","displayName":"X","backend":"b","class":"small","vramPeakGB":1,"ramPeakGB":1,"contexts":[]}`,
		`{"id":"x","displayName":"X","backend":"b","class":"small","vramPeakGB":1,"ramPeakGB":1,"contexts":[{"name":"a","maxContext":1,"vramPeakGB":2}]}`,
	}
	for i, raw := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadDir(dir); err == nil {
			t.Fatalf("case %d 应拒绝：%s", i, raw)
		}
	}
}
