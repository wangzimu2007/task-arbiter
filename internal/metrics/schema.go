package metrics

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// T90：趋势 CSV v2（向后兼容 v1）。
//
// v1 固定 7 列（at,cpu_pct,ram_used_mb,ram_total_mb,vram_used_mb,vram_total_mb,gpu_util_pct）。
// v2 在保留这 7 列原位置/原语义的前提下追加：
//   - 多 GPU 明细（固定 4 个槽位，未来加卡不用改表头）；
//   - 磁盘读写、网络收发（KB/s）；
//   - 提交内存 / 页面文件；
//   - 固定磁盘卷容量（固定 4 个槽位）。
//
// 固定槽位而不是动态列：表头必须稳定，否则文件轮转/读取/裁剪会随硬件变化而漂移。
// 卷/卡超过 4 个时按顺序取前 4 个（显卡通常不会超过；超过也只是趋势少几条线）。

const (
	// MaxGPUSlots 是 CSV 里预留的 GPU 槽位数。
	MaxGPUSlots = 4
	// MaxVolumeSlots 是 CSV 里预留的磁盘卷槽位数。
	MaxVolumeSlots = 4
	// LegacyFileName 是 v1 文件轮转后的名字（读取时与当前文件合并聚合）。
	LegacyFileName = "metrics-v1.csv"
)

// CSVHeaderV2 是当前写入的表头（由固定槽位拼出来，写入/解析/裁剪共用）。
var CSVHeaderV2 = buildCSVHeaderV2()

func buildCSVHeaderV2() string {
	cols := []string{
		"at", "cpu_pct", "ram_used_mb", "ram_total_mb", "vram_used_mb", "vram_total_mb", "gpu_util_pct",
		"gpu_count",
	}
	for i := 0; i < MaxGPUSlots; i++ {
		p := fmt.Sprintf("gpu%d_", i)
		cols = append(cols, p+"name", p+"util_pct", p+"vram_used_mb", p+"vram_total_mb",
			p+"temp_c", p+"power_w", p+"clock_mhz")
	}
	cols = append(cols, "disk_read_kbps", "disk_write_kbps", "net_rx_kbps", "net_tx_kbps",
		"commit_used_mb", "commit_limit_mb", "pagefile_pct")
	for i := 0; i < MaxVolumeSlots; i++ {
		p := fmt.Sprintf("vol%d_", i)
		cols = append(cols, p+"name", p+"free_pct", p+"free_gb", p+"total_gb")
	}
	return strings.Join(cols, ",")
}

// rowV2 把 Sample 拼成 v2 CSV 行（Name 列里的逗号/换行替换成空格，避免 CSV 引号歧义）。
func rowV2(s Sample) string {
	at := s.At
	if at.IsZero() {
		at = time.Now()
	}
	vals := []string{
		at.Format(TimeLayout),
		formatOpt(s.CPUPct), formatOpt(s.RAMUsedMB), formatOpt(s.RAMTotalMB),
		formatOpt(s.VRAMUsedMB), formatOpt(s.VRAMTotalMB), formatOpt(s.GPUUtilPct),
		strconv.Itoa(len(s.GPUs)),
	}
	for i := 0; i < MaxGPUSlots; i++ {
		if i < len(s.GPUs) {
			g := s.GPUs[i]
			vals = append(vals, sanitizeName(g.Name), formatOpt(g.UtilPct),
				formatOpt(g.VRAMUsedMB), formatOpt(g.VRAMTotalMB),
				formatOpt(g.TempC), formatOpt(g.PowerW), formatOpt(g.ClockMHz))
		} else {
			vals = append(vals, "", "", "", "", "", "", "")
		}
	}
	vals = append(vals,
		formatOpt(s.DiskReadKBps), formatOpt(s.DiskWriteKBps),
		formatOpt(s.NetRxKBps), formatOpt(s.NetTxKBps),
		formatOpt(s.CommitUsedMB), formatOpt(s.CommitLimitMB), formatOpt(s.PagefilePct))
	for i := 0; i < MaxVolumeSlots; i++ {
		if i < len(s.Volumes) {
			v := s.Volumes[i]
			vals = append(vals, sanitizeName(v.Name), formatOpt(v.FreePct), formatOpt(v.FreeGB), formatOpt(v.TotalGB))
		} else {
			vals = append(vals, "", "", "", "")
		}
	}
	return strings.Join(vals, ",")
}

func sanitizeName(s string) string {
	s = strings.ReplaceAll(s, ",", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

// headerIndex 把表头映射成 列名→下标。
func headerIndex(header []string) map[string]int {
	idx := make(map[string]int, len(header))
	for i, h := range header {
		idx[strings.TrimSpace(h)] = i
	}
	return idx
}

// parseRowV2 按表头下标解析一行 v2 数据；字段缺失/坏值按空处理。
func parseRowV2(rec []string, idx map[string]int) (Sample, bool) {
	get := func(name string) string {
		i, ok := idx[name]
		if !ok || i < 0 || i >= len(rec) {
			return ""
		}
		return rec[i]
	}
	atText := strings.TrimSpace(get("at"))
	if atText == "" || strings.EqualFold(atText, "at") {
		return Sample{}, false
	}
	at, err := time.Parse(TimeLayout, atText)
	if err != nil {
		return Sample{}, false
	}
	s := Sample{
		At:            at,
		CPUPct:        parseOpt(get("cpu_pct")),
		RAMUsedMB:     parseOpt(get("ram_used_mb")),
		RAMTotalMB:    parseOpt(get("ram_total_mb")),
		VRAMUsedMB:    parseOpt(get("vram_used_mb")),
		VRAMTotalMB:   parseOpt(get("vram_total_mb")),
		GPUUtilPct:    parseOpt(get("gpu_util_pct")),
		DiskReadKBps:  parseOpt(get("disk_read_kbps")),
		DiskWriteKBps: parseOpt(get("disk_write_kbps")),
		NetRxKBps:     parseOpt(get("net_rx_kbps")),
		NetTxKBps:     parseOpt(get("net_tx_kbps")),
		CommitUsedMB:  parseOpt(get("commit_used_mb")),
		CommitLimitMB: parseOpt(get("commit_limit_mb")),
		PagefilePct:   parseOpt(get("pagefile_pct")),
	}
	gpuCount := 0
	if n, err := strconv.Atoi(strings.TrimSpace(get("gpu_count"))); err == nil && n > 0 && n <= MaxGPUSlots {
		gpuCount = n
	}
	for i := 0; i < MaxGPUSlots && (gpuCount == 0 || i < gpuCount); i++ {
		p := fmt.Sprintf("gpu%d_", i)
		name := strings.TrimSpace(get(p + "name"))
		if name == "" {
			continue
		}
		s.GPUs = append(s.GPUs, GPUSample{
			Name:        name,
			UtilPct:     parseOpt(get(p + "util_pct")),
			VRAMUsedMB:  parseOpt(get(p + "vram_used_mb")),
			VRAMTotalMB: parseOpt(get(p + "vram_total_mb")),
			TempC:       parseOpt(get(p + "temp_c")),
			PowerW:      parseOpt(get(p + "power_w")),
			ClockMHz:    parseOpt(get(p + "clock_mhz")),
		})
	}
	for i := 0; i < MaxVolumeSlots; i++ {
		p := fmt.Sprintf("vol%d_", i)
		name := strings.TrimSpace(get(p + "name"))
		if name == "" {
			continue
		}
		s.Volumes = append(s.Volumes, VolumeSample{
			Name:    name,
			FreePct: parseOpt(get(p + "free_pct")),
			FreeGB:  parseOpt(get(p + "free_gb")),
			TotalGB: parseOpt(get(p + "total_gb")),
		})
	}
	return s, true
}

// legacyPath 返回 v1 轮转文件路径；已存在时加时间戳，避免覆盖旧数据。
func legacyPath(path string) string {
	dir := filepath.Dir(path)
	base := filepath.Join(dir, LegacyFileName)
	if _, err := os.Stat(base); os.IsNotExist(err) {
		return base
	}
	return filepath.Join(dir, fmt.Sprintf("metrics-v1-%d.csv", time.Now().Unix()))
}

// firstLine 读取文件第一行（判定表头版本用）；文件不存在/空返回 ""。
func firstLine(path string) string {
	f, err := os.Open(path) //nolint:gosec // 受控路径：包内 helper，path 来自 Append 的受控 metrics.csv 路径（数据目录固定），非请求输入
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	if n <= 0 {
		return ""
	}
	line := string(buf[:n])
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	return strings.TrimSpace(line)
}

// legacyFiles 返回目录下需要一起读取的 v1 文件（含轮转出来的时间戳版本）。
func legacyFiles(path string) []string {
	dir := filepath.Dir(path)
	matches, _ := filepath.Glob(filepath.Join(dir, "metrics-v1*.csv"))
	return matches
}
