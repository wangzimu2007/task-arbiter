package main

// T52：可选 LAN TLS（默认关闭，不改变 local-only 行为）。
//
// 设计边界（逐条对应审计需求）：
//   - **只有 LAN 通配监听走 HTTPS**；本机回环监听仍是 HTTP（桌面端/脚本/调度器
//     零改动，不需要信任自签证书）。开 TLS 且 LAN 开启时会起两个 listener：
//     0.0.0.0:<lanPort> 上 TLS、127.0.0.1:<另一个端口> 上明文 HTTP。
//   - 默认关：不传 -tls-cert/-tls-key 时行为与加 TLS 之前完全一致。
//   - 自签证书：用 scripts/new-self-signed-cert.ps1 生成到数据目录（ACL 收紧）；
//     手机/PWA 首次访问按「证书指纹」人工核对（/api/lan-info 只给已认证桌面端）。
//   - 证书/私钥只从文件读（PEM）；路径不写死，由调用方/脚本传入。私钥不入库、
//     不进日志（日志只打路径、指纹与有效期）。
//
// 为什么不把证书路径放进设置表：证书是**启动参数**（换证书要重启监听），放库里
// 还要处理「设置里有路径但文件不在」的半配置状态；显式命令行参数 + 失败即拒绝
// 启动，排障最直接。

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// tlsOptions 是 -tls-cert/-tls-key 两个参数。
//
// 「要么都不给、要么都给」：只给一个必然是运维配错了，静默降级成 HTTP 会让人
// 以为已加密（最坏的失败方式），所以直接拒绝启动。
type tlsOptions struct {
	CertFile string
	KeyFile  string
}

// addTLSFlags 把 TLS 参数注册到 flag set（serve / service install / service run 共用）。
func addTLSFlags(fs *flag.FlagSet) *tlsOptions {
	opts := &tlsOptions{}
	fs.StringVar(&opts.CertFile, "tls-cert", "",
		"LAN HTTPS 证书（PEM，含完整链；与 -tls-key 同时给才启用；不给=LAN 走 HTTP）")
	fs.StringVar(&opts.KeyFile, "tls-key", "",
		"LAN HTTPS 私钥（PEM，PKCS#8/RSA/EC；权限应收紧到 SYSTEM/Administrators）")
	return opts
}

// Enabled 判断是否请求启用 TLS。
func (o *tlsOptions) Enabled() bool {
	return o != nil && (strings.TrimSpace(o.CertFile) != "" || strings.TrimSpace(o.KeyFile) != "")
}

// Validate 校验参数组合并从磁盘加载证书，返回 TLS 配置 + 叶证书 SHA-256 指纹。
//
// 失败信息里只出现文件路径与解析错误，**不打印密钥内容**。
func (o *tlsOptions) Validate() (*tls.Config, string, error) {
	if o == nil || !o.Enabled() {
		return nil, "", nil
	}
	certFile := strings.TrimSpace(o.CertFile)
	keyFile := strings.TrimSpace(o.KeyFile)
	if certFile == "" || keyFile == "" {
		return nil, "", errors.New("TLS 参数不完整：-tls-cert 与 -tls-key 必须同时提供（或都不提供）")
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, "", fmt.Errorf("加载 TLS 证书/私钥失败（%s / %s）：%w", certFile, keyFile, err)
	}
	leaf, err := leafCertificate(cert)
	if err != nil {
		return nil, "", fmt.Errorf("解析 TLS 叶证书失败（%s）：%w", certFile, err)
	}
	// 证书过期不拦启动（可能是时钟漂移或刚过期的自签证书）：打警告让运维看见，
	// 但服务照常起 —— 一次证书过期不该把整套调度一起停掉。
	if !leaf.NotAfter.IsZero() && leaf.NotAfter.Before(time.Now()) {
		fmt.Fprintf(os.Stderr, "警告：TLS 证书已过期（notAfter=%s）：手机/PWA 会拒绝连接，"+
			"请用 scripts\\new-self-signed-cert.ps1 重新生成\n",
			leaf.NotAfter.Format("2006-01-02T15:04:05"))
	}

	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		// TLS 1.2 起：局域网自签场景没有理由留 TLS 1.0/1.1（浏览器也早就不发）。
		MinVersion: tls.VersionTLS12,
	}
	return cfg, certFingerprintSHA256(leaf), nil
}

// certFingerprintSHA256 返回叶证书 DER 的 SHA-256（小写 hex，无分隔符）。
//
// 与「手机上看证书 SHA-256 指纹」是同一口径：用户/客户端拿它做人工核对或 pin。
func certFingerprintSHA256(leaf *x509.Certificate) string {
	sum := sha256.Sum256(leaf.Raw)
	return hex.EncodeToString(sum[:])
}

// leafCertificate 取证书链里的叶证书：tls.Certificate.Leaf 可能为空（老 Go /
// 手工构造），此时解析 Certificate[0]。
func leafCertificate(cert tls.Certificate) (*x509.Certificate, error) {
	if cert.Leaf != nil {
		return cert.Leaf, nil
	}
	if len(cert.Certificate) == 0 {
		return nil, errors.New("证书链为空")
	}
	return x509.ParseCertificate(cert.Certificate[0])
}
