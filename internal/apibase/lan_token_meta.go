package apibase

// T52：局域网令牌的「轮换时间 / 过期时间」元数据。
//
// 令牌本身仍在 lan-token.txt（64 hex；老脚本、桌面端、ProgramData 副本照旧读它），
// 这里只存两个时间戳，单独落 lan-token-meta.json：
//   - 默认（文件不存在 / 没有 expiresAt）= **永不过期**，与加 TTL 之前完全一致；
//   - 只有显式 POST /api/lan-token/rotate {"ttl":"24h"} 才给新令牌设有效期。
//
// 失败语义是刻意分开的：
//   - 元数据读不出来/损坏 → 当成「没有过期时间」，令牌照常可用（只记一行日志）。
//     一个旁路文件坏了不该把局域网访问整体弄坏，更不能因此重新生成令牌。
//   - 写元数据失败 → 轮换整体失败、令牌不切换：否则会出现「界面说 24h 过期、
//     实际永不过期」的错位，比直接报错更难排查。
//
// 文件本身按秘密文件收紧 ACL（hardenSecretFile：SYSTEM/Administrators + 当前进程
// 用户只读，不含 BUILTIN\Users）：过期时间是主机安全信息，普通交互用户不需要读。

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// lanTokenMeta 是 lan-token-meta.json 的结构（**不含令牌值**）。
type lanTokenMeta struct {
	// RotatedAt 是本次令牌的生成时间（本地时间，格式 lanTokenTimeLayout）。
	RotatedAt string `json:"rotatedAt,omitempty"`
	// ExpiresAt 是令牌过期时间；空 = 永不过期（默认）。
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// LANTokenMetaPath 返回元数据文件路径（与 lan-token.txt 同目录）。
func (s *Server) LANTokenMetaPath() string {
	return filepath.Join(s.dataDir(), lanTokenMetaFileName)
}

// parseLANTokenTime 解析元数据里的时间串；空串返回零值（= 不设该时间）。
//
// 用本地时间：与审计事件（events.at）、桌面端展示口径一致；局域网令牌是本机
// 概念，不需要跨时区语义。
func parseLANTokenTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, nil
	}
	return time.ParseInLocation(lanTokenTimeLayout, v, time.Local)
}

// lanTokenMetaString 把时间格式化成元数据/响应里的字符串；零值返回空串。
func lanTokenMetaString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(lanTokenTimeLayout)
}

// loadLANTokenMetaLocked 读一次元数据并更新内存（调用方已持 tokenMu）。
//
// 读不到/损坏都不返回错误：默认「不过期 + 轮换时间未知」，只记日志。
func (s *Server) loadLANTokenMetaLocked() {
	s.lanTokenMetaLoaded = true
	s.lanTokenRotatedAt = time.Time{}
	s.lanTokenExpiresAt = time.Time{}

	raw, err := os.ReadFile(s.LANTokenMetaPath())
	if err != nil {
		return
	}
	var meta lanTokenMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		log.Printf("警告：局域网令牌元数据不是合法 JSON（按永不过期处理）：%s：%v", s.LANTokenMetaPath(), err)
		return
	}
	if t, err := parseLANTokenTime(meta.RotatedAt); err != nil {
		log.Printf("警告：局域网令牌元数据 rotatedAt 不合法（忽略）：%q：%v", meta.RotatedAt, err)
	} else {
		s.lanTokenRotatedAt = t
	}
	if t, err := parseLANTokenTime(meta.ExpiresAt); err != nil {
		log.Printf("警告：局域网令牌元数据 expiresAt 不合法（忽略，按永不过期）：%q：%v", meta.ExpiresAt, err)
	} else {
		s.lanTokenExpiresAt = t
	}
}

// writeLANTokenMetaLocked 原子写元数据并按秘密文件收紧 ACL（调用方已持 tokenMu）。
//
// 返回 error 时调用方必须放弃本次轮换（不回滚令牌文件也无所谓：轮换先写元数据、
// 后写令牌，见 RotateLANTokenWithTTL 的顺序说明）。
func (s *Server) writeLANTokenMetaLocked(rotatedAt, expiresAt time.Time) error {
	meta := lanTokenMeta{
		RotatedAt: lanTokenMetaString(rotatedAt),
		ExpiresAt: lanTokenMetaString(expiresAt),
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("序列化令牌元数据失败：%w", err)
	}
	if err := os.MkdirAll(s.dataDir(), 0o755); err != nil {
		return fmt.Errorf("建数据目录失败：%w", err)
	}
	path := s.LANTokenMetaPath()
	if err := WriteFileAtomic(path, append(raw, '\n')); err != nil {
		return fmt.Errorf("写令牌元数据失败：%w", err)
	}
	// 收紧失败不拦轮换：元数据已落盘且不是秘密值，只是 ACL 还是旧状态。
	if err := hardenSecretFile(path); err != nil {
		log.Printf("警告：收紧令牌元数据 ACL 失败（不影响令牌功能）：%s：%v", path, err)
	}
	return nil
}

// tokenExpiredLocked 判断当前令牌是否已过期（调用方已持 tokenMu）。
//
// 没有 expiresAt（零值）= 永不过期，与加 TTL 之前一致。
func (s *Server) tokenExpiredLocked() bool {
	if s.lanTokenExpiresAt.IsZero() {
		return false
	}
	return !s.CurTime().Before(s.lanTokenExpiresAt)
}

// LANTokenStatus 返回令牌状态（是否已生成 / 轮换时间 / 过期时间 / 是否过期）。
//
// **不会触发生成**（与 HasLANToken 同一语义）：只读查询不能顺手把令牌生成出来。
// 供 /api/lan-info 的桌面端专属字段使用。
func (s *Server) LANTokenStatus() (configured, expired bool, rotatedAt, expiresAt time.Time) {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	configured = s.lanToken != ""
	if !configured {
		if b, err := os.ReadFile(s.LANTokenPath()); err == nil {
			configured = isLANToken(strings.TrimSpace(string(b)))
		}
	}
	if configured && !s.lanTokenMetaLoaded {
		s.loadLANTokenMetaLocked()
	}
	expired = s.tokenExpiredLocked()
	return configured, expired, s.lanTokenRotatedAt, s.lanTokenExpiresAt
}
