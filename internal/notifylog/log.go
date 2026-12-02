// Package notifylog 是通知投递的持久化审计日志（P0，2026-12-03）。
//
// 背景：2026-12-03 01:22 服务收到 3 次 POST /api/notify/wechat，但无法回答
// “谁发的、发了什么、为什么 3 条”。本包提供 append-only JSONL，记录来源、调用方
// PID/进程、标题、正文哈希/长度、结果与延迟；正文默认不落明文，避免把任务内容/
// 密钥误写进日志。
//
// 设计参照 Sentry event log / Grafana support bundle 的“可追溯但最小化”原则：
//   - 文件位于 <数据目录>/logs/notify-deliveries.jsonl；
//   - 单文件超过 maxBytes 时轮转为 .1（只保留一代，避免无限增长）；
//   - 内存环形缓存最近 ringSize 条，供 /api/notify/deliveries 快速返回；
//   - 读取失败返回空列表，不阻塞通知主流程。
package notifylog

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// DefaultMaxBytes 是单文件轮转阈值（2MB，约数万条通知）。
	DefaultMaxBytes int64 = 2 << 20
	// DefaultRingSize 是内存缓存条数。
	DefaultRingSize = 500
)

// Record 是一条通知投递事实。字段刻意保持最小化：
// 正文只存 hash + 长度，不存明文；标题用于排障（不含 URL/token）。
type Record struct {
	At            string `json:"at"`
	Source        string `json:"source"`
	Title         string `json:"title,omitempty"`
	BodyHash      string `json:"bodyHash,omitempty"`
	BodyLen       int    `json:"bodyLen,omitempty"`
	Channel       string `json:"channel,omitempty"`
	Status        string `json:"status"`
	ErrorCode     string `json:"errorCode,omitempty"`
	CallerPID     int    `json:"callerPid,omitempty"`
	CallerProcess string `json:"callerProcess,omitempty"`
	TaskID        string `json:"taskId,omitempty"`
	RuleID        string `json:"ruleId,omitempty"`
	LatencyMS     int64  `json:"latencyMs,omitempty"`
}

// HashBody 返回正文的 sha256（用于去重/比对，不泄漏正文）。
func HashBody(title, body string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(title))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(body))
	return hex.EncodeToString(h.Sum(nil))
}

// Log 是追加式通知日志。
type Log struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	ring     []Record
	ringSize int
}

// New 创建日志；path 为空时返回一个不可用的空日志（Append/Recent 都安全）。
func New(path string) *Log {
	return &Log{path: path, maxBytes: DefaultMaxBytes, ringSize: DefaultRingSize}
}

// Path 返回落盘路径（测试/排障用）。
func (l *Log) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Append 写一条记录到内存与文件；失败只返回 error，调用方不应阻塞通知。
func (l *Log) Append(r Record) error {
	if l == nil || l.path == "" {
		return nil
	}
	if r.At == "" {
		r.At = time.Now().Format(time.RFC3339)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ring = append(l.ring, r)
	if len(l.ring) > l.ringSize {
		l.ring = append([]Record(nil), l.ring[len(l.ring)-l.ringSize:]...)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	if info, err := os.Stat(l.path); err == nil && info.Size() > l.maxBytes {
		_ = os.Rename(l.path, l.path+".1")
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Recent 返回最近 limit 条（新→旧）：优先读文件（重启后仍在），失败回退内存 ring。
func (l *Log) Recent(limit int) []Record {
	if l == nil {
		return nil
	}
	if limit <= 0 {
		limit = 50
	}
	rows := l.readFileRecent(limit)
	if rows != nil {
		return rows
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Record, 0, limit)
	for i := len(l.ring) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, l.ring[i])
	}
	return out
}

func (l *Log) readFileRecent(limit int) []Record {
	if l.path == "" {
		return nil
	}
	f, err := os.Open(l.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	rows := make([]Record, 0, limit)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			continue
		}
		rows = append(rows, r)
		if len(rows) > limit*2 {
			rows = rows[len(rows)-limit*2:]
		}
	}
	if len(rows) == 0 {
		return []Record{}
	}
	// 新→旧，取最后 limit 条。
	out := make([]Record, 0, limit)
	for i := len(rows) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, rows[i])
	}
	return out
}
