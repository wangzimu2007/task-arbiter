//go:build !windows

package secretfile

// T67：非 Windows 兜底实现（AES-256-GCM + 本机 keyfile）的专项断言。
//
// 这些用例只在 Linux/macOS 上编译运行；CI 的 Go 质量门在 windows-latest，所以这里
// 的价值是：给非 Windows 开发/验证一个可执行的行为契约，而不是「只有注释」。
//
// 覆盖：算法标识、keyfile 创建与 0600、换 keyfile（模拟换机）后解不开、密钥文件
// 缺失时 fail-closed（明确 ErrFallbackKeyMissing，不是静默返回乱码）。

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withFallbackKey 把兜底 keyfile 指到临时目录（t.Setenv 会在用例结束后恢复）。
func withFallbackKey(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fallback.key")
	t.Setenv(fallbackKeyEnv, path)
	return path
}

func TestNonWindowsEnvelopeUsesAESGCM(t *testing.T) {
	withFallbackKey(t)
	sealed, err := Seal([]byte("secret"))
	if err != nil {
		t.Fatalf("AES-GCM 封装失败：%v", err)
	}
	alg, ok := Algorithm(sealed)
	if !ok || alg != AlgorithmAESGCM {
		t.Fatalf("非 Windows 应使用 %q，实际 %q（ok=%v）", AlgorithmAESGCM, alg, ok)
	}
}

func TestNonWindowsFallbackKeyFileCreated(t *testing.T) {
	keyPath := withFallbackKey(t)
	if _, err := Seal([]byte("x")); err != nil {
		t.Fatalf("封装失败：%v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("兜底主密钥文件未创建：%v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("兜底主密钥文件权限过宽：%v", info.Mode().Perm())
	}
	if info.Size() != fallbackKeyLen {
		t.Fatalf("兜底主密钥长度应为 %d：%d", fallbackKeyLen, info.Size())
	}
}

func TestNonWindowsMissingKeyFailsClosed(t *testing.T) {
	keyPath := withFallbackKey(t)
	sealed, err := Seal([]byte("cross-machine"))
	if err != nil {
		t.Fatal(err)
	}
	// 模拟换机：keyfile 不跟着走。
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(sealed); !errors.Is(err, ErrFallbackKeyMissing) && !errors.Is(err, ErrOpenFailed) {
		t.Fatalf("密钥文件缺失必须明确失败：%v", err)
	}
}

func TestNonWindowsWrongKeyFileFails(t *testing.T) {
	keyPath := withFallbackKey(t)
	sealed, err := Seal([]byte("binding"))
	if err != nil {
		t.Fatal(err)
	}
	// 换一份不匹配的密钥（32B 随机）→ GCM 校验必须失败。
	wrong := make([]byte, fallbackKeyLen)
	for i := range wrong {
		wrong[i] = byte(i + 1)
	}
	if err := os.WriteFile(keyPath, wrong, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Open(sealed)
	if !errors.Is(err, ErrOpenFailed) {
		t.Fatalf("错误密钥应返回 ErrOpenFailed：%v", err)
	}
	if strings.Contains(err.Error(), "binding") {
		t.Fatalf("错误文本不得包含明文：%v", err)
	}
}
