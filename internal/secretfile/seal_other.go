//go:build !windows

package secretfile

// T67：非 Windows 平台的兜底实现（AES-256-GCM + 本机 keyfile）。
//
// 生产形态只有 Windows（服务/桌面端都是 Windows），这里存在的意义是：
//  1. 让本包在 Linux/macOS 上能编译、单测能跑（CI/开发机）；
//  2. 给「非 Windows 临时验证」一个明确、可解释的行为，而不是静默失败。
//
// 安全等级**低于** DPAPI，文档必须写清：
//   - 主密钥是本机一个 32 字节随机文件（默认 0600），与数据目录**分离**存放
//     （用户缓存目录），挡的是「数据目录被拷走 / 误提交进仓库」这类旁路读取；
//   - 同机同用户能读 keyfile 的进程都能解——它不是系统级身份绑定；
//   - 换机器/换用户（keyfile 不跟着走）解不开；把 keyfile 一起拷走则可以解
//     （与 DPAPI 机器作用域的「换机必然解不开」不同，这是兜底方案的已知短板）。
//
// keyfile 位置可用环境变量 ARBITER_SECRET_FALLBACK_KEY_FILE 覆盖（测试/特殊部署用）。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// platformAlgorithm 是非 Windows 平台使用的封装算法标识。
const platformAlgorithm = AlgorithmAESGCM

const (
	// fallbackKeyEnv 是兜底主密钥文件路径的环境变量名（测试/特殊部署覆盖用）。
	fallbackKeyEnv = "ARBITER_SECRET_FALLBACK_KEY_FILE"
	// fallbackKeyDirName / fallbackKeyFileName 是默认路径的目录/文件名。
	fallbackKeyDirName  = "arbiter"
	fallbackKeyFileName = "secret-fallback.key"
	// fallbackKeyLen 是 AES-256 主密钥长度。
	fallbackKeyLen = 32
	// aesGCMNonceLen 是 GCM 标准 nonce 长度（12 字节）。
	aesGCMNonceLen = 12
)

// aesGCMAdditionalData 把密文与「版本 + 算法」绑定（防跨算法误用/降级拼接）。
var aesGCMAdditionalData = []byte("arbiter-secret:aesgcm:v1")

// ErrFallbackKeyMissing 表示兜底主密钥文件不存在（数据可能来自其它机器/被删）。
var ErrFallbackKeyMissing = errors.New("非 Windows 兜底主密钥文件缺失")

// protect 用 AES-256-GCM 加密明文：输出 = nonce || ciphertext+tag。
func protect(plaintext []byte) ([]byte, error) {
	key, err := loadFallbackKey(true)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aesGCMNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("生成 AES-GCM nonce 失败：%w", err)
	}
	return gcm.Seal(nonce, nonce, plaintext, aesGCMAdditionalData), nil
}

// unprotect 解开 AES-256-GCM 密文：输入 = nonce || ciphertext+tag。
func unprotect(blob []byte) ([]byte, error) {
	key, err := loadFallbackKey(false)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(blob) < aesGCMNonceLen {
		return nil, fmt.Errorf("AES-GCM 密文过短（%d 字节）", len(blob))
	}
	nonce, ciphertext := blob[:aesGCMNonceLen], blob[aesGCMNonceLen:]
	plain, err := gcm.Open(nil, nonce, ciphertext, aesGCMAdditionalData)
	if err != nil {
		return nil, fmt.Errorf("AES-GCM 解密失败（密钥不匹配或密文被篡改）：%w", err)
	}
	return plain, nil
}

// newGCM 用主密钥构造 AES-256-GCM。
func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("构造 AES 密码器失败：%w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("构造 AES-GCM 失败：%w", err)
	}
	return gcm, nil
}

// fallbackKeyPath 返回兜底主密钥文件路径：环境变量优先，否则用户缓存目录。
func fallbackKeyPath() (string, error) {
	if p := strings.TrimSpace(os.Getenv(fallbackKeyEnv)); p != "" {
		return filepath.Clean(p), nil
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("定位用户缓存目录失败（可用 %s 显式指定 keyfile）：%w", fallbackKeyEnv, err)
	}
	return filepath.Join(cacheDir, fallbackKeyDirName, fallbackKeyFileName), nil
}

// loadFallbackKey 读取（create=true 时创建）兜底主密钥。
//
// 创建用 O_CREATE|O_EXCL + 0600 + crypto/rand：绝不覆盖已有密钥（覆盖 = 旧密文全部
// 报废）；读到长度不合法时明确报错，不重新生成。
func loadFallbackKey(create bool) ([]byte, error) {
	path, err := fallbackKeyPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if len(raw) != fallbackKeyLen {
			return nil, fmt.Errorf("非 Windows 兜底主密钥长度不合法（实际 %d 字节，应为 %d）：%s",
				len(raw), fallbackKeyLen, path)
		}
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取非 Windows 兜底主密钥失败：%w", err)
	}
	if !create {
		return nil, fmt.Errorf("%w：%s", ErrFallbackKeyMissing, path)
	}
	return createFallbackKey(path)
}

// createFallbackKey 原子创建兜底主密钥（O_EXCL，0600）。
func createFallbackKey(path string) ([]byte, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建兜底主密钥目录失败：%w", err)
		}
	}
	key := make([]byte, fallbackKeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成兜底主密钥失败：%w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			// 并发创建：读到对方刚建好的那份即可。
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil, fmt.Errorf("读取并发创建的兜底主密钥失败：%w", readErr)
			}
			if len(raw) != fallbackKeyLen {
				return nil, fmt.Errorf("并发创建的兜底主密钥长度不合法：%d", len(raw))
			}
			return raw, nil
		}
		return nil, fmt.Errorf("创建兜底主密钥文件失败：%w", err)
	}
	fail := func(format string, args ...any) ([]byte, error) {
		_ = f.Close()
		_ = os.Remove(path) // 半成品密钥文件不留下
		return nil, fmt.Errorf(format, args...)
	}
	if _, err := f.Write(key); err != nil {
		return fail("写入兜底主密钥失败：%w", err)
	}
	if err := f.Sync(); err != nil {
		return fail("落盘兜底主密钥失败：%w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("关闭兜底主密钥文件失败：%w", err)
	}
	return key, nil
}
