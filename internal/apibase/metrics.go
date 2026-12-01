package apibase

import (
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/metrics"
)

// MetricsLogPath 返回资源趋势 CSV 的实际路径。
//
// 写入侧（metrics.Sampler）与读取侧（GET /api/metrics/history）必须用同一个
// 约定，否则界面永远画不出历史：都走这里。
//
// 优先级：
//  1. Server.MetricsLog（测试 / 特殊部署显式指定）；
//  2. <数据目录>/logs/metrics.csv —— 数据目录优先 DataDir（cmd/arbiter 设为
//     ARBITER_DATA_DIR，桌面本地库模式设为库文件所在目录），否则跟随数据库
//     路径的父目录，都没有时是当前目录（单测/裸跑场景）。
func (s *Server) MetricsLogPath() string {
	if p := strings.TrimSpace(s.MetricsLog); p != "" {
		return p
	}
	return metrics.Path(filepath.Clean(s.dataDir()))
}
