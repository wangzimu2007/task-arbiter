package adapters

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ParseNvidiaSMI 解析：
//
//	nvidia-smi --query-gpu=memory.total,memory.used,utilization.gpu --format=csv,noheader,nounits
//
// 输出形如 "24564, 1024, 7"（MiB, MiB, %）。多卡时取第一行。
func ParseNvidiaSMI(out string) (totalGB, usedGB float64, utilPct int, err error) {
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			line = strings.TrimSpace(l)
			break
		}
	}
	if line == "" {
		return 0, 0, 0, fmt.Errorf("nvidia-smi 没有输出")
	}
	parts := strings.Split(line, ",")
	if len(parts) < 3 {
		return 0, 0, 0, fmt.Errorf("nvidia-smi 输出格式异常：%q", line)
	}
	totalMiB, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	usedMiB, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	util, err3 := strconv.Atoi(strings.TrimSpace(parts[2]))
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, fmt.Errorf("nvidia-smi 数值解析失败：%q", line)
	}
	return totalMiB / 1024, usedMiB / 1024, util, nil
}

// ParseNvidiaSMIMulti 解析多卡查询：
//
//	nvidia-smi --query-gpu=index,name,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw,clocks.sm --format=csv,noheader,nounits
//
// 每行一张卡；温度/功耗/频率可能是 "[N/A]"，按 0 处理（字段仍保留字符串名字）。
func ParseNvidiaSMIMulti(out string) []core.GPUStat {
	var stats []core.GPUStat
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 8 {
			continue
		}
		name := strings.TrimSpace(parts[1])
		if name == "" {
			continue
		}
		totalMiB, err1 := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
		usedMiB, err2 := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
		util, err3 := strconv.Atoi(strings.TrimSpace(parts[4]))
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		stats = append(stats, core.GPUStat{
			Name:        name,
			VRAMTotalGB: totalMiB / 1024,
			VRAMUsedGB:  usedMiB / 1024,
			UtilPct:     util,
			TempC:       parseFloatOrZero(parts[5]),
			PowerW:      parseFloatOrZero(parts[6]),
			ClockMHz:    parseFloatOrZero(parts[7]),
		})
	}
	return stats
}

// parseFloatOrZero 解析可缺省数值（"[N/A]" / 空 → 0）。
func parseFloatOrZero(v string) float64 {
	s := strings.TrimSpace(v)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// ParseTasklistNames 解析 `tasklist /fo csv /nh` 的输出，返回小写进程名。
// 每行形如 `"chrome.exe","1234","Console","1","100,000 K"`。
func ParseTasklistNames(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, `"`) {
			continue
		}
		// 第一个引号对就是进程名
		end := strings.Index(line[1:], `"`)
		if end < 0 {
			continue
		}
		name := strings.ToLower(line[1 : 1+end])
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// MatchForeground 在进程名里找出命中名单的（包含匹配、不区分大小写）。
func MatchForeground(names []string, patterns []string) []string {
	seen := map[string]bool{}
	var hit []string
	for _, n := range names {
		ln := strings.ToLower(n)
		for _, p := range patterns {
			lp := strings.ToLower(strings.TrimSpace(p))
			if lp != "" && strings.Contains(ln, lp) && !seen[n] {
				seen[n] = true
				hit = append(hit, n)
			}
		}
	}
	return hit
}
