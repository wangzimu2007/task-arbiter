package core

import (
	"crypto/rand"
	"encoding/hex"
)

// NewID 生成 n 个十六进制字符的随机 id（与 v1 的 8 位 id 风格一致）。
func NewID(n int) string {
	if n <= 0 || n > 32 {
		n = 8
	}
	buf := make([]byte, (n+1)/2)
	if _, err := rand.Read(buf); err != nil {
		return "00000000"[:n]
	}
	s := hex.EncodeToString(buf)
	if len(s) > n {
		s = s[:n]
	}
	return s
}
