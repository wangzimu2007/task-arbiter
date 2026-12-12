// Package notifyrelay 实现「通知 relay」的独立令牌存储与发送闸门。
//
// 设计边界（2026-12-09）：
//   - 令牌只授予「调用 /api/notify/relay 发一条通知」的权限；
//   - 服务端只保存 SHA-256 哈希，明文只在创建时返回一次；
//   - 每个令牌可单独吊销，并可配置每分钟/每天上限；
//   - 令牌文件落在 %PROGRAMDATA%\arbiter 下，按秘密文件收紧 ACL；
//   - 本包不接触渠道配置/AppToken/UID，也不返回发送历史。
package notifyrelay

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/secretfile"
)

const (
	// FileName 是令牌文件名。
	FileName = "notify-relay-tokens.json"
	// EnvTokensPath 是令牌文件路径的测试/运维覆盖入口。
	EnvTokensPath = "ARBITER_NOTIFY_RELAY_TOKENS" //nolint:gosec // 令牌前缀常量，不是密钥

	// TokenPrefix 是令牌明文前缀，便于识别（不参与校验）。
	TokenPrefix = "arbn_"
	// tokenBytes 是令牌随机字节数（32 字节 → 43 个 base64url 字符）。
	tokenBytes = 32

	// DefaultPerMinute / DefaultPerDay 是每个令牌默认限流。
	DefaultPerMinute = 30
	DefaultPerDay    = 200

	fileVersion = 1
)

// Token 是一个 relay 调用令牌（不含明文）。
type Token struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Hash       string `json:"hash"`
	CreatedAt  string `json:"createdAt"`
	RevokedAt  string `json:"revokedAt,omitempty"`
	PerMinute  int    `json:"perMinute,omitempty"`
	PerDay     int    `json:"perDay,omitempty"`
	LastUsedAt string `json:"lastUsedAt,omitempty"`
}

// View 是给列表/日志用的脱敏视图（不含 hash）。
type View struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  string `json:"createdAt,omitempty"`
	Revoked    bool   `json:"revoked"`
	RevokedAt  string `json:"revokedAt,omitempty"`
	PerMinute  int    `json:"perMinute"`
	PerDay     int    `json:"perDay"`
	LastUsedAt string `json:"lastUsedAt,omitempty"`
}

// Store 是令牌文件的读写门面；并发安全。
type Store struct {
	path    string
	mu      sync.Mutex
	doc     fileDoc
	harden  bool
	modTime time.Time
	size    int64
}

// Options 控制 Store 的测试/运维行为；生产调用 NewStore（默认强制收紧 ACL）。
type Options struct {
	// DisableHardening 只应在单测里用：临时目录里的文件不需要 Windows ACL，
	// 且收紧后连测试进程自己都无法再写。生产路径绝不要传 true。
	DisableHardening bool
}

type fileDoc struct {
	Version int     `json:"version"`
	Tokens  []Token `json:"tokens"`
}

// Path 返回令牌文件路径：
//   - ARBITER_NOTIFY_RELAY_TOKENS 优先（测试/临时实例）；
//   - %PROGRAMDATA%\arbiter 下（生产；服务以 LocalSystem 跑，交互用户受限）；
//   - 两者都不可用时退回相对 data 目录（仅开发场景）。
func Path() string {
	if p := strings.TrimSpace(os.Getenv(EnvTokensPath)); p != "" {
		return p
	}
	if pd := strings.TrimSpace(os.Getenv("PROGRAMDATA")); pd != "" {
		return filepath.Join(pd, "arbiter", FileName)
	}
	return filepath.Join("data", FileName)
}

// NewStore 打开（不存在则视为空）令牌文件。
func NewStore(path string) (*Store, error) {
	return NewStoreWithOptions(path, Options{})
}

// NewStoreWithOptions 同 NewStore，但可关闭 ACL 收紧（仅测试用）。
func NewStoreWithOptions(path string, opts Options) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = Path()
	}
	s := &Store{path: path, harden: !opts.DisableHardening}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

// loadLocked 读文件并更新内存副本与 mtime/size（调用方持锁或初始化阶段）。
func (s *Store) loadLocked() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.doc = fileDoc{Version: fileVersion}
			s.modTime = time.Time{}
			s.size = 0
			return nil
		}
		return fmt.Errorf("读取 relay 令牌文件失败: %w", err)
	}
	var doc fileDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("relay 令牌文件格式错误: %w", err)
	}
	if doc.Version == 0 {
		doc.Version = fileVersion
	}
	for i := range doc.Tokens {
		t := &doc.Tokens[i]
		if t.PerMinute <= 0 {
			t.PerMinute = DefaultPerMinute
		}
		if t.PerDay <= 0 {
			t.PerDay = DefaultPerDay
		}
	}
	s.doc = doc
	if fi, err := os.Stat(s.path); err == nil {
		s.modTime = fi.ModTime()
		s.size = fi.Size()
	}
	return nil
}

// refreshLocked 在文件被 CLI 新建/吊销后自动重载（服务与 CLI 是两个进程，
// 不能只在服务启动/首次请求时读一次）。调用方持锁。
func (s *Store) refreshLocked() {
	fi, err := os.Stat(s.path)
	if err != nil {
		// 文件被删除：退回空表（已吊销/无令牌），比继续信任缓存安全。
		if errors.Is(err, os.ErrNotExist) {
			s.doc = fileDoc{Version: fileVersion}
			s.modTime = time.Time{}
			s.size = 0
		}
		return
	}
	if fi.ModTime().Equal(s.modTime) && fi.Size() == s.size {
		return
	}
	_ = s.loadLocked()
}

// saveLocked 写回文件并收紧 ACL（调用方持锁）。
func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return fmt.Errorf("创建 relay 令牌目录失败: %w", err)
	}
	raw, err := json.MarshalIndent(s.doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path, raw, 0o600); err != nil {
		return fmt.Errorf("写入 relay 令牌文件失败: %w", err)
	}
	// Windows 下收紧为 SYSTEM/Administrators 全权 + 当前用户只读；其它平台是空操作。
	// 测试可用 Options.DisableHardening 跳过（临时文件无需 ACL，且收紧后测试进程自己写不了）。
	if s.harden {
		if err := secretfile.HardenSecretFile(s.path); err != nil {
			return fmt.Errorf("收紧 relay 令牌文件 ACL 失败: %w", err)
		}
	}
	return nil
}

// Create 生成新令牌并返回明文（只此一次）与令牌视图。
func (s *Store) Create(name string, perMinute, perDay int) (View, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return View{}, "", errors.New("令牌名不能为空")
	}
	if len(name) > 64 {
		return View{}, "", errors.New("令牌名过长（上限 64）")
	}
	if perMinute <= 0 {
		perMinute = DefaultPerMinute
	}
	if perDay <= 0 {
		perDay = DefaultPerDay
	}
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return View{}, "", fmt.Errorf("生成随机令牌失败: %w", err)
	}
	plain := TokenPrefix + base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.newIDLocked()
	if err != nil {
		return View{}, "", err
	}
	t := Token{
		ID:        id,
		Name:      name,
		Hash:      hashToken(plain),
		CreatedAt: time.Now().Format(time.RFC3339),
		PerMinute: perMinute,
		PerDay:    perDay,
	}
	s.doc.Version = fileVersion
	s.doc.Tokens = append(s.doc.Tokens, t)
	if err := s.saveLocked(); err != nil {
		// 回滚内存，避免“看起来创建成功但未落盘”。
		s.doc.Tokens = s.doc.Tokens[:len(s.doc.Tokens)-1]
		return View{}, "", err
	}
	return viewOf(t), plain, nil
}

func (s *Store) newIDLocked() (string, error) {
	for i := 0; i < 32; i++ {
		buf := make([]byte, 8)
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		id := "nr-" + base64.RawURLEncoding.EncodeToString(buf)
		if s.findIndexLocked(id) < 0 {
			return id, nil
		}
	}
	return "", errors.New("生成令牌 id 失败")
}

func (s *Store) findIndexLocked(id string) int {
	for i := range s.doc.Tokens {
		if s.doc.Tokens[i].ID == id {
			return i
		}
	}
	return -1
}

// Authenticate 校验明文令牌；返回令牌副本与是否有效。
func (s *Store) Authenticate(plain string) (Token, bool) {
	plain = strings.TrimSpace(plain)
	if !strings.HasPrefix(plain, TokenPrefix) {
		return Token{}, false
	}
	sum := hashToken(plain)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	var matched *Token
	for i := range s.doc.Tokens {
		t := &s.doc.Tokens[i]
		if t.RevokedAt != "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(t.Hash), []byte(sum)) == 1 {
			matched = t
			break
		}
	}
	if matched == nil {
		return Token{}, false
	}
	out := *matched
	out.LastUsedAt = time.Now().Format(time.RFC3339)
	matched.LastUsedAt = out.LastUsedAt
	return out, true
}

// Revoke 吊销指定 id；返回是否存在且从有效变为吊销。
func (s *Store) Revoke(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	idx := s.findIndexLocked(strings.TrimSpace(id))
	if idx < 0 {
		return false, nil
	}
	if s.doc.Tokens[idx].RevokedAt != "" {
		return false, nil
	}
	s.doc.Tokens[idx].RevokedAt = time.Now().Format(time.RFC3339)
	if err := s.saveLocked(); err != nil {
		s.doc.Tokens[idx].RevokedAt = ""
		return false, err
	}
	return true, nil
}

// List 返回脱敏令牌列表（含已吊销，按创建时间排序）。
func (s *Store) List() []View {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshLocked()
	out := make([]View, 0, len(s.doc.Tokens))
	for _, t := range s.doc.Tokens {
		out = append(out, viewOf(t))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

func viewOf(t Token) View {
	return View{
		ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt,
		Revoked: t.RevokedAt != "", RevokedAt: t.RevokedAt,
		PerMinute: t.PerMinute, PerDay: t.PerDay, LastUsedAt: t.LastUsedAt,
	}
}

func hashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}
