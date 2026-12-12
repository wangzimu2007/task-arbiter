package api

import (
	"encoding/csv"
	"errors"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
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
// 为什么放在服务端算：校准脚本原来自己解析 CSV，算法散在两处。集中到这里，
// 脚本只剩"取建议 → 写登记表"。
//
// 这是**新增**端点，v1 没有；不影响任何既有响应（A/B 49 步不包含它）。
func (s *Server) handleDurationStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}

	// 路径优先级与写入侧 RecordDuration 一致；实现已上移到基座 apibase，
	// 这里不再本地重定义（未导出方法过不了包边界，所以走导出的 DurationLogPath）。
	path := s.DurationLogPath()
	filter := strings.TrimSpace(r.URL.Query().Get("name"))

	items, rows, skipped, err := readDurationStats(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// 还没跑过任务时文件不存在，属正常
			apibase.WriteJSON(w, http.StatusOK, map[string]any{
				"ok": true, "generatedAt": time.Now().Format(time.RFC3339),
				"source": path, "items": []durationStatsItem{},
			})
			return
		}
		// 权限/IO 错误不能假装成功
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("io_error", err.Error()))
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

	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"generatedAt": time.Now().Format(time.RFC3339),
		"source":      path,
		"rows":        rows,
		"skipped":     skipped,
		"items":       items,
	})
}

// readDurationStats 解析 CSV 并聚合。坏行跳过、不中断；持久读错误立即停（否则会死循环）。
func readDurationStats(path string) (items []durationStatsItem, rows int, skipped int, err error) {
	f, err := os.Open(path) //nolint:gosec // 受控路径：调用方只传 Server.DurationLogPath()（Server.DurationLog / ARBITER_LOG_DIR / logs + 常量 durations.csv），非请求输入
	if err != nil {
		return nil, 0, 0, err
	}
	defer f.Close()

	// 大文件只读尾部，避免日志长到几百 MB 时把内存打满
	if st, serr := f.Stat(); serr == nil && st.Size() > 8<<20 {
		if _, serr := f.Seek(-8<<20, io.SeekEnd); serr == nil {
			// 丢掉被截断的首行（半个 CSV 行）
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
			var perr *csv.ParseError
			if errors.As(rerr, &perr) {
				skipped++
				continue // 行级错误，继续读下一行
			}
			// 持久错误（文件变成目录、网络盘掉线）：再读也是同一个错，必须停
			skipped++
			break
		}
		if len(rec) < 6 {
			skipped++
			continue
		}
		name := strings.TrimSpace(rec[1])
		if strings.EqualFold(name, "title") { // 表头，不算坏行
			continue
		}
		if name == "" {
			skipped++
			continue
		}
		v, perr := strconv.ParseFloat(strings.TrimSpace(rec[5]), 64)
		// ParseFloat 认 "NaN"/"Inf"；它们进聚合会让 JSON 编码失败（200 + 空响应体）
		if perr != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			skipped++
			continue
		}
		// CARD-2：有实测 durationSec 时优先用它（秒→分），否则保持 actualMin。
		if len(rec) >= 9 {
			if sec, serr := strconv.ParseFloat(strings.TrimSpace(rec[8]), 64); serr == nil && sec >= 0 && !math.IsNaN(sec) && !math.IsInf(sec, 0) {
				v = sec / 60.0
			}
		}
		rows++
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
	return items, rows, skipped, nil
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
