package notify

// SMTP provider 测试（T42）：本地假 SMTP 服务验证发送与认证失败分类。

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startFakeSMTP 在 127.0.0.1 随机端口起一个极简 SMTP 服务（只实现测试需要的命令）。
func startFakeSMTP(t *testing.T, authOK bool) (host string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败：%v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleFakeSMTP(conn, authOK)
		}
	}()
	h, p, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("解析监听地址失败：%v", err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("解析端口失败：%v", err)
	}
	return h, n
}

// handleFakeSMTP 处理一条 SMTP 会话（够 smtp.Client 走完握手/认证/投递）。
func handleFakeSMTP(conn net.Conn, authOK bool) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(conn)
	write := func(s string) { _, _ = fmt.Fprint(conn, s) }
	write("220 fake ESMTP\r\n")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			write("250-fake\r\n250 AUTH PLAIN LOGIN\r\n")
		case strings.HasPrefix(cmd, "AUTH"):
			if authOK {
				write("235 ok\r\n")
			} else {
				write("535 authentication failed\r\n")
			}
		case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
			write("250 ok\r\n")
		case strings.HasPrefix(cmd, "DATA"):
			write("354 go ahead\r\n")
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(l) == "." {
					break
				}
			}
			write("250 queued\r\n")
		case strings.HasPrefix(cmd, "QUIT"):
			write("221 bye\r\n")
			return
		default:
			write("250 ok\r\n")
		}
	}
}

func smtpConfig(host string, port int) map[string]string {
	return map[string]string{
		"host": host,
		"port": strconv.Itoa(port),
		"user": "bot@example.com",
		"pass": "smtp-secret-password",
		"from": "bot@example.com",
		"to":   "me@example.com, other@example.com",
		"tls":  "none",
	}
}

func TestSMTPProviderSend(t *testing.T) {
	host, port := startFakeSMTP(t, true)
	provider, _ := ProviderFor("smtp")
	cfg := smtpConfig(host, port)
	if err := provider.Validate(cfg); err != nil {
		t.Fatalf("SMTP 配置校验失败：%v", err)
	}
	if err := provider.Send(context.Background(), cfg, testNotifyMessage()); err != nil {
		t.Fatalf("SMTP 发送失败：%v", err)
	}
}

func TestSMTPProviderAuthFailure(t *testing.T) {
	host, port := startFakeSMTP(t, false)
	provider, _ := ProviderFor("smtp")
	err := provider.Send(context.Background(), smtpConfig(host, port), testNotifyMessage())
	if err == nil {
		t.Fatal("认证失败应返回错误")
	}
	if !IsCredentialError(err) || IsRetryable(err) {
		t.Fatalf("认证失败应记凭据失败且不重试：%v", err)
	}
	if strings.Contains(err.Error(), "smtp-secret-password") {
		t.Fatalf("错误泄漏密码：%q", err.Error())
	}
}

func TestSMTPProviderConnectionFailure(t *testing.T) {
	// 1 号端口必然连不上；错误应是可重试的临时错误且不带地址细节。
	provider, _ := ProviderFor("smtp")
	cfg := map[string]string{
		"host": "127.0.0.1", "port": "1", "from": "a@example.com", "to": "b@example.com", "tls": "none",
	}
	err := provider.Send(context.Background(), cfg, testNotifyMessage())
	if err == nil {
		t.Fatal("连不上应返回错误")
	}
	if !IsRetryable(err) {
		t.Fatalf("连接失败应可重试：%v", err)
	}
	if !strings.Contains(err.Error(), "SMTP") {
		t.Fatalf("错误文案应可识别：%v", err)
	}
}

func TestSMTPProviderValidate(t *testing.T) {
	base := smtpConfig("smtp.example.com", 587)
	cases := []struct {
		name string
		mut  func(map[string]string)
	}{
		{"空 host", func(c map[string]string) { c["host"] = "" }},
		{"坏端口", func(c map[string]string) { c["port"] = "70000" }},
		{"空收件人", func(c map[string]string) { c["to"] = "  " }},
		{"非法收件人", func(c map[string]string) { c["to"] = "no-at-sign" }},
		{"有用户无密码", func(c map[string]string) { c["pass"] = "" }},
		{"坏加密方式", func(c map[string]string) { c["tls"] = "pgp" }},
		{"未知配置键", func(c map[string]string) { c["extra"] = "x" }},
	}
	provider, _ := ProviderFor("smtp")
	for _, tc := range cases {
		cfg := make(map[string]string, len(base))
		for k, v := range base {
			cfg[k] = v
		}
		tc.mut(cfg)
		if err := provider.Validate(cfg); err == nil {
			t.Fatalf("%s：应校验失败", tc.name)
		}
	}
	if err := provider.Validate(base); err != nil {
		t.Fatalf("合法 SMTP 配置被拒：%v", err)
	}
}
