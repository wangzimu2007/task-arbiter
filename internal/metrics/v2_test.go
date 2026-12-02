package metrics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fp(v float64) *float64 { return &v }

// v2 往返：多 GPU / 卷 / 磁盘 / 网络 / 提交内存都能写进去再读回来。
func TestCSVv2RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	s := Sample{
		At:            at(8),
		CPUPct:        fp(21.5),
		RAMUsedMB:     fp(8000),
		RAMTotalMB:    fp(16000),
		VRAMUsedMB:    fp(3000),
		VRAMTotalMB:   fp(24000),
		GPUUtilPct:    fp(55),
		DiskReadKBps:  fp(12345.6),
		DiskWriteKBps: fp(2345.6),
		NetRxKBps:     fp(321.4),
		NetTxKBps:     fp(123.4),
		CommitUsedMB:  fp(12000),
		CommitLimitMB: fp(40000),
		PagefilePct:   fp(7.5),
		GPUs: []GPUSample{
			{Name: "GPU A", UtilPct: fp(55), VRAMUsedMB: fp(1000), VRAMTotalMB: fp(12000), TempC: fp(50), PowerW: fp(36), ClockMHz: fp(1900)},
			{Name: "GPU B", UtilPct: fp(10), VRAMUsedMB: fp(2000), VRAMTotalMB: fp(12000), TempC: fp(41), PowerW: fp(20), ClockMHz: fp(1500)},
		},
		Volumes: []VolumeSample{
			{Name: "C:", FreeGB: fp(100), TotalGB: fp(500), FreePct: fp(20)},
			{Name: "D:", FreeGB: fp(2000), TotalGB: fp(4000), FreePct: fp(50)},
		},
	}
	if err := Append(path, s); err != nil {
		t.Fatalf("append: %v", err)
	}
	got, err := Read(path)
	if err != nil || len(got) != 1 {
		t.Fatalf("read: %v %v", err, got)
	}
	g := got[0]
	if g.CPUPct == nil || *g.CPUPct != 21.5 || g.DiskReadKBps == nil || *g.DiskReadKBps != 12345.6 ||
		g.NetRxKBps == nil || *g.NetRxKBps != 321.4 || g.CommitUsedMB == nil || *g.CommitUsedMB != 12000 ||
		g.PagefilePct == nil || *g.PagefilePct != 7.5 {
		t.Fatalf("标量字段往返不对：%+v", g)
	}
	if len(g.GPUs) != 2 || g.GPUs[0].Name != "GPU A" || g.GPUs[1].Name != "GPU B" ||
		g.GPUs[0].TempC == nil || *g.GPUs[0].TempC != 50 || g.GPUs[1].ClockMHz == nil || *g.GPUs[1].ClockMHz != 1500 {
		t.Fatalf("多 GPU 往返不对：%+v", g.GPUs)
	}
	if len(g.Volumes) != 2 || g.Volumes[0].Name != "C:" || g.Volumes[1].FreeGB == nil || *g.Volumes[1].FreeGB != 2000 {
		t.Fatalf("卷往返不对：%+v", g.Volumes)
	}
}

// 旧 v1 文件在 Append 时轮转；ReadAll 把 v1 历史与 v2 新数据合并并排序。
func TestLegacyRotationAndMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	raw := strings.Join([]string{
		CSVHeader,
		"2026-12-01T08:00:00+08:00,10,1000,4000,500,8000,20",
		"2026-12-02T08:00:00+08:00,30,2000,4000,600,8000,40",
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append(path, Sample{At: at(9), CPUPct: fp(50)}); err != nil {
		t.Fatalf("append triggers rotation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), LegacyFileName)); err != nil {
		t.Fatalf("旧文件应轮转为 %s: %v", LegacyFileName, err)
	}
	all, err := ReadAll(path)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("应合并 3 条（2 v1 + 1 v2），got %d", len(all))
	}
	if !all[0].At.Before(all[1].At) || !all[1].At.Before(all[2].At) {
		t.Fatalf("合并后应按时间升序：%+v", all)
	}
	if all[0].CPUPct == nil || *all[0].CPUPct != 10 {
		t.Fatalf("v1 历史字段没读回来：%+v", all[0])
	}
	if all[2].CPUPct == nil || *all[2].CPUPct != 50 {
		t.Fatalf("v2 新行没读回来：%+v", all[2])
	}
}

// 聚合：多 GPU / 卷 / 磁盘网络按桶求平均。
func TestAggregateExtras(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	q := Query{Range: Range24h, Bucket: Bucket5m, Duration: 24 * time.Hour, BucketDuration: 5 * time.Minute}
	samples := []Sample{
		{
			At: now.Add(-10 * time.Minute), CPUPct: fp(10), DiskReadKBps: fp(100), DiskWriteKBps: fp(10),
			NetRxKBps: fp(20), NetTxKBps: fp(5),
			GPUs:    []GPUSample{{Name: "GPU A", UtilPct: fp(20), VRAMUsedMB: fp(1000), VRAMTotalMB: fp(10000), TempC: fp(50), PowerW: fp(30), ClockMHz: fp(1800)}},
			Volumes: []VolumeSample{{Name: "C:", FreeGB: fp(100), TotalGB: fp(500)}},
		},
		{
			At: now.Add(-6 * time.Minute), CPUPct: fp(30), DiskReadKBps: fp(300), DiskWriteKBps: fp(30),
			NetRxKBps: fp(40), NetTxKBps: fp(15),
			GPUs:    []GPUSample{{Name: "GPU A", UtilPct: fp(60), VRAMUsedMB: fp(3000), VRAMTotalMB: fp(10000), TempC: fp(60), PowerW: fp(50), ClockMHz: fp(2000)}},
			Volumes: []VolumeSample{{Name: "C:", FreeGB: fp(60), TotalGB: fp(500)}},
		},
	}
	pts := Aggregate(samples, q, now)
	if len(pts) != 1 {
		t.Fatalf("应聚合 1 桶，got %d", len(pts))
	}
	p := pts[0]
	if p.DiskReadKBps == nil || *p.DiskReadKBps != 200 {
		t.Fatalf("磁盘读平均不对：%+v", p.DiskReadKBps)
	}
	if p.NetTxKBps == nil || *p.NetTxKBps != 10 {
		t.Fatalf("网络发平均不对：%+v", p.NetTxKBps)
	}
	if len(p.GPUs) != 1 || p.GPUs[0].Name != "GPU A" || p.GPUs[0].UtilPct == nil || *p.GPUs[0].UtilPct != 40 ||
		p.GPUs[0].VramPct == nil || *p.GPUs[0].VramPct != 20 {
		t.Fatalf("GPU 聚合不对：%+v", p.GPUs)
	}
	if len(p.Volumes) != 1 || p.Volumes[0].FreePct == nil || *p.Volumes[0].FreePct != 16 {
		t.Fatalf("卷聚合不对（平均空闲 80/500=16%%）：%+v", p.Volumes)
	}
}
