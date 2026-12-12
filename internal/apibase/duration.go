package apibase

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// durationLogHeader 是实测耗时 CSV 的固定表头（写入/读取/裁剪三处共用，别再手打一份）。
const durationLogHeader = "at,title,taskId,startedAt,endedAt,actualMin,result,exitCode,durationSec,runStatusPath,foregroundSeen,foregroundProcess"

// durationTimeLayout 是 CSV 里 at/startedAt/endedAt 的时间格式（本地时间，无时区）。
const durationTimeLayout = "2006-01-02 15:04:05"

// durationLogPath 与写入侧、读取侧用同一套优先级：
// 显式配置的 Server.DurationLog 优先，其次 ARBITER_LOG_DIR，最后 logs/。
func (s *Server) durationLogPath() string {
	if s.DurationLog != "" {
		return s.DurationLog
	}
	if v := os.Getenv("ARBITER_LOG_DIR"); v != "" {
		return filepath.Join(v, "durations.csv")
	}
	return filepath.Join("logs", "durations.csv")
}

// DurationLogPath 暴露只读的耗时日志路径，供兄弟包使用。
//
// 为什么需要它：Go 的方法提升不把未导出方法带出包，internal/api 的
// GET /api/duration-stats 要把日志路径回给调用方（source 字段），
// 又不能自己再抄一份路径优先级（抄了就会和写入侧漂移）。
func (s *Server) DurationLogPath() string { return s.durationLogPath() }

// RecordDuration 把一次"实测耗时"追加到 CSV，供校准脚本统计中位数。
// 失败只记录不报错：统计是旁路，不能影响释放租约这条主路径。
//
// 路径优先级与 durationStats / ReadDurations 读取侧一致：Server.DurationLog → ARBITER_LOG_DIR → logs/。
// RunResultFields 是 release 上报的真实执行结果（CARD-2，全部可选）。
// 只做记录，不参与结果语义；exitCode 范围 0..255，durationSec >=0。
type RunResultFields struct {
	ExitCode      *int
	DurationSec   *float64
	RunStatusPath string
	// P1 actual attribution：lease 期间是否有属于该租约的真实前台。
	ForegroundSeen    *bool
	ForegroundProcess string
}

func (s *Server) RecordDuration(title, taskID string, started, ended time.Time, actualMin float64, result string, extra ...RunResultFields) {
	path := s.durationLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return
	}
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // 受控路径：durationLogPath() = Server.DurationLog（部署配置）/ ARBITER_LOG_DIR / 默认 logs 目录 + 常量 durations.csv，非请求输入
	if err != nil {
		return
	}
	defer f.Close()
	if statErr != nil {
		fmt.Fprintln(f, durationLogHeader)
	}
	var rf RunResultFields
	if len(extra) > 0 {
		rf = extra[0]
	}
	exitText, durText, pathText := "", "", strings.TrimSpace(rf.RunStatusPath)
	fgText, fgProc := "", strings.TrimSpace(rf.ForegroundProcess)
	if rf.ForegroundSeen != nil {
		if *rf.ForegroundSeen {
			fgText = "true"
		} else {
			fgText = "false"
		}
	}
	if rf.ExitCode != nil {
		exitText = strconv.Itoa(*rf.ExitCode)
	}
	if rf.DurationSec != nil {
		durText = strconv.FormatFloat(*rf.DurationSec, 'f', 1, 64)
	}
	// 用 csv.Writer 处理 title/path 中的逗号、引号，避免破坏既有 CSV 行。
	w := csv.NewWriter(f)
	_ = w.Write([]string{
		ended.Format(durationTimeLayout), title, taskID,
		started.Format(durationTimeLayout), ended.Format(durationTimeLayout),
		strconv.FormatFloat(actualMin, 'f', 2, 64), result,
		exitText, durText, pathText, fgText, fgProc,
	})
	w.Flush()
}

// DurationRecord 是一条「实测耗时」历史记录（GET /api/history 的 items 元素）。
// JSON 字段用小驼峰，与前端/既有 API 风格一致。
type DurationRecord struct {
	At        string  `json:"at"`
	Title     string  `json:"title"`
	TaskID    string  `json:"taskId"`
	StartedAt string  `json:"startedAt"`
	EndedAt   string  `json:"endedAt"`
	ActualMin float64 `json:"actualMin"`
	Result    string  `json:"result"`
	// CARD-2：真实执行结果。老 CSV 行/老调用方缺省为 null。
	ExitCode      *int     `json:"exitCode"`
	DurationSec   *float64 `json:"durationSec"`
	RunStatusPath *string  `json:"runStatusPath"`
	// P1 actual attribution；老 CSV 行缺这两列为 null/空。
	ForegroundSeen    *bool   `json:"foregroundSeen,omitempty"`
	ForegroundProcess *string `json:"foregroundProcess,omitempty"`
}

// parseDurationLine 解析 CSV 的一行数据。
//
// ok=false 表示坏行：空行、表头、字段不够、时间/数值不合法（NaN/Inf 也拒绝，
// 否则它们进了聚合会让 JSON 编码失败）。调用方据此跳过、不 panic。
func parseDurationLine(line string) (rec DurationRecord, at time.Time, ok bool) {
	line = strings.TrimRight(line, "\r")
	if strings.TrimSpace(line) == "" {
		return DurationRecord{}, time.Time{}, false
	}
	rdr := csv.NewReader(strings.NewReader(line))
	rdr.FieldsPerRecord = -1
	rdr.LazyQuotes = true
	fields, err := rdr.Read()
	if err != nil || len(fields) < 6 {
		return DurationRecord{}, time.Time{}, false
	}
	atText := strings.TrimSpace(fields[0])
	// 表头不算坏行（写数据时也一定从表头开始），这里直接当无效行跳过。
	if atText == "" || strings.EqualFold(atText, "at") {
		return DurationRecord{}, time.Time{}, false
	}
	at, err = time.ParseInLocation(durationTimeLayout, atText, time.Local)
	if err != nil {
		return DurationRecord{}, time.Time{}, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(fields[5]), 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return DurationRecord{}, time.Time{}, false
	}
	rec = DurationRecord{
		At:        atText,
		Title:     strings.TrimSpace(fields[1]),
		TaskID:    strings.TrimSpace(fields[2]),
		StartedAt: strings.TrimSpace(fields[3]),
		EndedAt:   strings.TrimSpace(fields[4]),
		ActualMin: v,
	}
	if len(fields) >= 7 {
		rec.Result = strings.TrimSpace(fields[6])
	}
	// CARD-2 可选列：兼容老 CSV（只有前 7 列）。
	if len(fields) >= 8 {
		if s := strings.TrimSpace(fields[7]); s != "" {
			if n, err := strconv.Atoi(s); err == nil && n >= 0 && n <= 255 {
				rec.ExitCode = &n
			}
		}
	}
	if len(fields) >= 9 {
		if s := strings.TrimSpace(fields[8]); s != "" {
			if v, err := strconv.ParseFloat(s, 64); err == nil && v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				rec.DurationSec = &v
			}
		}
	}
	if len(fields) >= 10 {
		if s := strings.TrimSpace(fields[9]); s != "" {
			rec.RunStatusPath = &s
		}
	}
	if len(fields) >= 11 {
		if s := strings.TrimSpace(fields[10]); s == "true" || s == "false" {
			v := s == "true"
			rec.ForegroundSeen = &v
		}
	}
	if len(fields) >= 12 {
		if s := strings.TrimSpace(fields[11]); s != "" {
			rec.ForegroundProcess = &s
		}
	}
	return rec, at, true
}

// ReadDurations 读取最近 limit 条实测耗时记录（按 at 倒序），同时返回有效记录总数。
//
// limit<=0 默认 200，>1000 夹到 1000（前端最多展示 200 行；上限防止一次拉爆内存）。
// 坏行跳过、不中断；文件不存在返回空列表（还没跑过任务属正常）。
func (s *Server) ReadDurations(limit int) ([]DurationRecord, int, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}

	raw, err := os.ReadFile(s.durationLogPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []DurationRecord{}, 0, nil
		}
		return nil, 0, err
	}

	type item struct {
		rec DurationRecord
		at  time.Time
		seq int
	}
	all := make([]item, 0, 64)
	for _, line := range strings.Split(string(raw), "\n") {
		rec, at, ok := parseDurationLine(line)
		if !ok {
			continue
		}
		all = append(all, item{rec: rec, at: at, seq: len(all)})
	}

	// 倒序：最近的排最前；同一秒按写入顺序逆序（后写的更新），
	// 用 seq 做 tie-break，避免 stable sort 在同时间下保留旧行导致 limit=1 取错。
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].at.Equal(all[j].at) {
			return all[i].seq > all[j].seq
		}
		return all[i].at.After(all[j].at)
	})

	total := len(all)
	if len(all) > limit {
		all = all[:limit]
	}
	out := make([]DurationRecord, 0, len(all))
	for _, it := range all {
		out = append(out, it.rec)
	}
	return out, total, nil
}

// PruneDurations 按留存天数裁剪历史：删掉 at 早于 now-retentionDays*24h 的行。
//
// retentionDays<=0 表示一直留存，直接返回 (0,nil)；文件不存在返回 (0,nil)。
// 保留表头；用「写临时文件 + os.Rename」原子替换，避免裁到一半被读到半截文件。
// 解析不了的行（坏行）一律保留 —— 无法证明它们过期，就别删用户数据。
func (s *Server) PruneDurations(retentionDays int, now time.Time) (int, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	path := s.durationLogPath()

	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：ARBITER_LOG_DIR 或默认 logs 目录 + 常量 durations.csv，非请求输入
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	kept := make([]string, 0, 64)
	deleted := 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue // 丢弃空行（包括文件末尾的换行）
		}
		_, at, ok := parseDurationLine(line)
		if !ok {
			// 表头/坏行都原样保留（表头下面会统一重写一次，见下）
			if strings.EqualFold(strings.TrimSpace(strings.SplitN(line, ",", 2)[0]), "at") {
				continue
			}
			kept = append(kept, line)
			continue
		}
		if at.Before(cutoff) {
			deleted++
			continue
		}
		kept = append(kept, line)
	}
	if deleted == 0 {
		return 0, nil // 没有要删的：不碰文件（mtime 不变，避免无意义写盘）
	}

	var sb strings.Builder
	sb.WriteString(durationLogHeader)
	sb.WriteByte('\n')
	for _, line := range kept {
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	if err := atomicWriteFile(path, []byte(sb.String())); err != nil {
		return 0, err
	}
	return deleted, nil
}

// atomicWriteFile 同目录写临时文件再 Rename：替换是原子的，读侧不会看到半个文件。
func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".durations-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // Rename 成功后这里是 no-op
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
