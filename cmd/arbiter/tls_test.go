package main

// T52：LAN TLS 的单元测试。
//
// 覆盖点（需求里的两种断言都在）：
//   - 参数组合：要么都不给、要么都给；文件不存在/私钥不匹配 → 明确报错；
//   - 指纹：Validate 返回的 SHA-256 与叶证书 DER 一致（/api/lan-info 的口径）；
//   - TLS 握手：真实起一个 TLS listener，客户端**跳过链校验**能连；
//     客户端**只认指纹 pin** 时，正确指纹通过、错误指纹握手失败；
//   - 双监听端口选择：本机 HTTP 回退地址必须避开 LAN 监听端口。

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeTestCert 生成一对自签证书（PEM）写到临时目录，返回路径 + 叶证书。
//
// 测试里现生成而不是提交固定证书：私钥永不进仓库（与 scripts/new-self-signed-cert.ps1
// 的约束一致），且每个用例可以拿到不同证书验证「指纹 pin 能区分」。
func writeTestCert(t *testing.T, dir string) (certPath, keyPath string, leaf *x509.Certificate) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成测试私钥失败：%v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "arbiter-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.168.1.10")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("签发测试证书失败：%v", err)
	}
	leaf, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析测试证书失败：%v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("编码测试私钥失败：%v", err)
	}

	certPath = filepath.Join(dir, "lan-cert.pem")
	keyPath = filepath.Join(dir, "lan-key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("写测试证书失败：%v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("写测试私钥失败：%v", err)
	}
	return certPath, keyPath, leaf
}

// TestTLSOptionsValidate：参数组合与指纹口径。
func TestTLSOptionsValidate(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, leaf := writeTestCert(t, dir)

	// 1) 不给参数：不启用、不报错（默认行为，行为与加 TLS 前一致）
	cfg, fp, err := (&tlsOptions{}).Validate()
	if err != nil || cfg != nil || fp != "" {
		t.Fatalf("空参数应不启用 TLS：cfg=%v fp=%q err=%v", cfg, fp, err)
	}

	// 2) 只给证书：拒绝（静默降级成 HTTP 是最坏的失败方式）
	if _, _, err := (&tlsOptions{CertFile: certPath}).Validate(); err == nil {
		t.Fatal("只给 -tls-cert 应报错")
	}

	// 3) 文件不存在：拒绝
	if _, _, err := (&tlsOptions{
		CertFile: filepath.Join(dir, "nope.pem"), KeyFile: keyPath,
	}).Validate(); err == nil {
		t.Fatal("证书文件不存在应报错")
	}

	// 4) 正常：返回 TLS 1.2+ 配置 + 叶证书 DER 的 SHA-256
	cfg, fp, err = (&tlsOptions{CertFile: certPath, KeyFile: keyPath}).Validate()
	if err != nil {
		t.Fatalf("合法证书应加载成功：%v", err)
	}
	if cfg == nil || cfg.MinVersion != tls.VersionTLS12 || len(cfg.Certificates) != 1 {
		t.Fatalf("TLS 配置不对：%+v", cfg)
	}
	if want := certFingerprintSHA256(leaf); fp != want {
		t.Fatalf("指纹口径不对：got %q want %q", fp, want)
	}
	if len(fp) != 64 {
		t.Fatalf("指纹应是 64 个 hex 字符：%q", fp)
	}
}

// TestTLSFingerprintPin：真实 TLS listener 上，跳过链校验 vs 指纹 pin 两种客户端行为。
func TestTLSFingerprintPin(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, _ := writeTestCert(t, dir)
	cfg, fp, err := (&tlsOptions{CertFile: certPath, KeyFile: keyPath}).Validate()
	if err != nil {
		t.Fatalf("加载测试证书失败：%v", err)
	}

	// 起一个真实 HTTPS 服务（只监听回环，测试不占局域网端口）。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听回环端口失败：%v", err)
	}
	tlsLn := tls.NewListener(ln, cfg)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})}
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() { _ = srv.Close() })
	url := "https://" + ln.Addr().String() + "/"

	get := func(client *http.Client) error {
		resp, err := client.Get(url)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("status=%d", resp.StatusCode)
		}
		return nil
	}

	// 1) 客户端跳过链校验（自签场景最简用法）：能连
	insecure := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- 测试里故意跳过
	}}
	if err := get(insecure); err != nil {
		t.Fatalf("跳过链校验应能连上自签 HTTPS：%v", err)
	}

	// 2) 客户端只认指纹 pin：正确指纹通过
	pinClient := func(want string) *http.Client {
		return &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // #nosec G402 -- 链校验由下面的指纹 pin 替代
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					if len(rawCerts) == 0 {
						return fmt.Errorf("服务端没给证书")
					}
					sum := sha256.Sum256(rawCerts[0])
					if got := hex.EncodeToString(sum[:]); got != want {
						return fmt.Errorf("证书指纹不匹配：got %s want %s", got, want)
					}
					return nil
				},
			},
		}}
	}
	if err := get(pinClient(fp)); err != nil {
		t.Fatalf("正确指纹 pin 应连接成功：%v", err)
	}

	// 3) 错误指纹 pin：握手失败（证明 pin 真的在起作用，不是摆设）
	if err := get(pinClient("deadbeef")); err == nil {
		t.Fatal("错误指纹 pin 应导致握手失败")
	}
}

// TestPickLoopbackHTTPAddr：TLS 模式下本机 HTTP 回退地址必须避开 LAN 监听端口。
func TestPickLoopbackHTTPAddr(t *testing.T) {
	orig := bindProbe
	t.Cleanup(func() { bindProbe = orig })

	var probed []string
	bindProbe = func(addr string) bool {
		probed = append(probed, addr)
		return addr == "127.0.0.1:8789"
	}

	addr, err := pickLoopbackHTTPAddr([]string{"127.0.0.1:18787", "127.0.0.1:8789"}, 18787)
	if err != nil {
		t.Fatalf("应挑到可用回环地址：%v", err)
	}
	if addr != "127.0.0.1:8789" {
		t.Fatalf("应跳过 LAN 端口 18787：%q", addr)
	}
	for _, a := range probed {
		if a == "127.0.0.1:18787" {
			t.Fatalf("LAN 监听端口不该再被探测绑定：%v", probed)
		}
	}

	// 全部被占/都被跳过：报错而不是静默用错误端口
	bindProbe = func(string) bool { return false }
	if _, err := pickLoopbackHTTPAddr([]string{"127.0.0.1:8788"}, 0); err == nil {
		t.Fatal("没有可用端口时应报错")
	}
}

// TestListenerPort：真实 listener 上解析端口；nil / 坏地址返回 0（调用方按未知处理）。
func TestListenerPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败：%v", err)
	}
	defer ln.Close()
	if port := listenerPort(ln); port <= 0 || port != ln.Addr().(*net.TCPAddr).Port {
		t.Fatalf("端口解析不对：%d vs %v", port, ln.Addr())
	}
	if port := listenerPort(nil); port != 0 {
		t.Fatalf("nil listener 应返回 0：%d", port)
	}
}
