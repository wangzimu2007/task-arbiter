package apibase

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// RecordDuration 把一次"实测耗时"追加到 CSV，供校准脚本统计中位数。
// 失败只记录不报错：统计是旁路，不能影响释放租约这条主路径。
//
// 路径优先级与 durationStats 读取侧一致：Server.DurationLog → ARBITER_LOG_DIR → logs/。
func (s *Server) RecordDuration(title, taskID string, started, ended time.Time, actualMin float64, result string) {
	path := s.DurationLog
	if path == "" {
		base := os.Getenv("ARBITER_LOG_DIR")
		if base == "" {
			base = "logs"
		}
		path = filepath.Join(base, "durations.csv")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if statErr != nil {
		fmt.Fprintln(f, "at,title,taskId,startedAt,endedAt,actualMin,result")
	}
	fmt.Fprintf(f, "%s,%q,%s,%s,%s,%.2f,%s\n",
		ended.Format("2006-01-02 15:04:05"), title, taskID,
		started.Format("2006-01-02 15:04:05"), ended.Format("2006-01-02 15:04:05"),
		actualMin, result)
}
