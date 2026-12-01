package api

import (
	"encoding/csv"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// durationStatsItem 是单个任务的耗时聚合结果。
type durationStatsItem struct {
	Name         string  `json:"name"`
	Samples      int     `json:"samples"`
	MedianMin    float64 `json:"medianMin"`
	MaxMin       float64 `json:"maxMin"`
	SuggestedMin int     `json:"suggestedMin"`
	LastMin      float64 `json:"lastMin"`
	LastAt       string  `json:"lastAt"`
}

// handleDurationStats 聚合 logs/durations.csv（由 POST /api/release 追加）。
//
// 为什么放在服务端算：校准脚本原来自己解析 CSV，算法散在两处（Go 里 ceil(max*1.2)、
// PowerShell 里又抄一遍）。集中到这里，脚本只剩"取建议 → 写登记表"。
//
// 这是**新增**端点，v1 没有；不影响任何既有响应（A/B 46 步不包含它）。
func (s *Server) handleDurationStats(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(logDirForAPI(), "durations.csv")
	filter := strings.TrimSpace(r.URL.Query().Get("name"))

	items, total, skipped, err := readDurationStats(path)
	if err != nil {
		// 文件不存在是正常状态（还没跑过任务），返回空列表而不是 500
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "generatedAt": time.Now().Format(time.RFC3339),
			"source": path, "items": []durationStatsItem{},
		})
		return
	}

	if filter != "" {
		kept := make([]durationStatsItem, 0, 1)
		for _, it := range items {
			if strings.EqualFold(it.Name, filter) {
				kept = append(kept, it)
			}
		}
		items = kept
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"generatedAt": time.Now().Format(time.RFC3339),
		"source":      path,
		"rows":        total,
		"skipped":     skipped,
		"items":       items,
	})
}

// logDirForAPI 与写入侧保持同一套目录解析（ARBITER_LOG_DIR 优先）。
func logDirForAPI() string {
	if v := os.Getenv("ARBITER_LOG_DIR"); v != "" {
		return v
	}
	return "logs"
}

// readDurationStats 解析 CSV 并聚合。坏行跳过、不中断。
func readDurationStats(path string) (items []durationStatsItem, total int, skipped int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, err
	}
	defer f.Close()

	// 大文件只读尾部，避免日志长到几百 MB 时把内存打满
	if st, serr := f.Stat(); serr == nil && st.Size() > 8<<20 {
		if _, serr := f.Seek(-8<<20, io.SeekEnd); serr == nil {
			// 丢掉被截断的首行
			buf := make([]byte, 1)
			for {
				if _, rerr := f.Read(buf); rerr != nil || buf[0] == '\n' {
					break
				}
			}
		}
	}

	type acc struct {
		vals   []float64
		last   float64
		lastAt string
	}
	byName := map[string]*acc{}

	rdr := csv.NewReader(f)
	rdr.FieldsPerRecord = -1
	rdr.LazyQuotes = true
	for {
		rec, rerr := rdr.Read()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			skipped++
			continue
		}
		if len(rec) < 6 {
			skipped++
			continue
		}
		name := strings.TrimSpace(rec[1])
		if name == "" || strings.EqualFold(name, "title") { // 表头
			continue
		}
		v, perr := strconv.ParseFloat(strings.TrimSpace(rec[5]), 64)
		if perr != nil || v < 0 {
			skipped++
			continue
		}
		total++
		a := byName[name]
		if a == nil {
			a = &acc{}
			byName[name] = a
		}
		a.vals = append(a.vals, v)
		a.last = v
		a.lastAt = strings.TrimSpace(rec[0])
	}

	items = make([]durationStatsItem, 0, len(byName))
	for name, a := range byName {
		sort.Float64s(a.vals)
		maxV := a.vals[len(a.vals)-1]
		items = append(items, durationStatsItem{
			Name:         name,
			Samples:      len(a.vals),
			MedianMin:    round2(median(a.vals)),
			MaxMin:       round2(maxV),
			SuggestedMin: suggestMinutes(maxV),
			LastMin:      round2(a.last),
			LastAt:       a.lastAt,
		})
	}
	// 样本多的排前面；同样多时按名字，保证输出稳定
	sort.Slice(items, func(i, j int) bool {
		if items[i].Samples != items[j].Samples {
			return items[i].Samples > items[j].Samples
		}
		return items[i].Name < items[j].Name
	})
	return items, total, skipped, nil
}

func median(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// suggestMinutes 与 PowerShell 校准脚本同一算法：max(1, ceil(max × 1.2))。
func suggestMinutes(maxMin float64) int {
	v := int(math.Ceil(maxMin * 1.2))
	if v < 1 {
		v = 1
	}
	return v
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
