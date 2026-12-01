package apibase

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 访问控制：局域网令牌 + AI 访问模式。
//
// 两层闸门是分开的，别混在一起：
//  1. 令牌：只有**非本机**请求才要（服务默认只绑 127.0.0.1，开了局域网才可能有人连进来）。
//     令牌落在 <数据目录>/lan-token.txt，等同密码，不进日志、不写进任何响应以外的文件。
//  2. AI 访问模式：限制**本机 AI 代理/脚本**能写什么（桌面端带 X-Arbiter-Client: desktop
//     豁免）。三种模式：readwrite（默认，不限制）/ readonly / off。
//
// 默认设置（LANAccess=false、AIAccessMode=""）下：本机请求全部放行、无需令牌，
// 对外行为与加这层中间件之前完全一致。

const (
	// AccessModeReadWrite 是默认模式：不限制本机代理/脚本。
	AccessModeReadWrite = "readwrite"
	// AccessModeReadOnly 只放行读请求与租约接口（租约本身不算数据写）。
	AccessModeReadOnly = "readonly"
	// AccessModeOff 除 /api/health 外全部拒绝（桌面端仍可用）。
	AccessModeOff = "off"

	// HeaderLANToken 是局域网请求必须携带的令牌头。
	HeaderLANToken = "X-Arbiter-Token"
	// HeaderClient 标记请求来源；桌面端不受 AI 访问模式限制。
	HeaderClient = "X-Arbiter-Client"
	// ClientDesktop 是 HeaderClient 表示"桌面端"的取值。
	ClientDesktop = "desktop"

	// lanTokenFileName 是令牌文件名（相对数据目录）。
	lanTokenFileName = "lan-token.txt"
	// lanTokenBytes 是令牌随机字节数：32 字节 → 64 个 hex 字符。
	lanTokenBytes = 32
)

// leasePaths 是"租约本身不算数据写"的三个接口：readonly 模式下也放行。
//
// 为什么放行：AI 代理要能申请/续期/释放自己占的资源，否则 readonly 模式会把
// 一个纯调度流程卡死；而这三条只改 leases，不碰任务/课表/设置等业务数据。
var leasePaths = map[string]bool{
	"/api/acquire": true,
	"/api/release": true,
	"/api/renew":   true,
}

// ValidAccessMode 校验 AI 访问模式取值（空串 = 默认 readwrite）。
func ValidAccessMode(mode string) bool {
	switch strings.TrimSpace(mode) {
	case "", AccessModeReadWrite, AccessModeReadOnly, AccessModeOff:
		return true
	}
	return false
}

// AccessModeOrDefault 把空值/未知值归一化成 readwrite。
//
// 未知值不在这里报错：校验在 POST /api/settings 做，运行时只负责别把服务卡死；
// 万一手工改了库，按默认无限制处理比让整个 API 403 更可诊断。
func AccessModeOrDefault(mode string) string {
	switch strings.TrimSpace(mode) {
	case AccessModeReadOnly:
		return AccessModeReadOnly
	case AccessModeOff:
		return AccessModeOff
	default:
		return AccessModeReadWrite
	}
}

// IsLoopback 判断 RemoteAddr（"IP:port"）是不是本机回环。
//
// 覆盖 127.0.0.1、127.0.0.0/8 与 ::1（IPv6 在 RemoteAddr 里是 "[::1]:port"）；
// 顺带认 "localhost" 这个字面量（正常 net/http 不会这么给，但 httptest 手工构造可能）。
func IsLoopback(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// dataDir 返回运行时文件落点：优先 DataDir，否则跟随数据库目录。
func (s *Server) dataDir() string {
	if strings.TrimSpace(s.DataDir) != "" {
		return s.DataDir
	}
	if s.Store != nil {
		if p := strings.TrimSpace(s.Store.Path()); p != "" {
			return filepath.Dir(p)
		}
	}
	return "."
}

// LANTokenPath 返回令牌文件的完整路径（给启动日志/排障用，不含令牌本身）。
func (s *Server) LANTokenPath() string {
	return filepath.Join(s.dataDir(), lanTokenFileName)
}

// LANToken 返回局域网令牌（32 字节 hex，共 64 个字符）。
//
// 首次调用时读 <数据目录>/lan-token.txt；没有或内容不合法就生成一份并持久化（0600）。
// 生成后缓存在内存里：同一进程内不会因为文件被删而换令牌。
func (s *Server) LANToken() string {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	if s.lanToken != "" {
		return s.lanToken
	}

	path := s.LANTokenPath()
	if b, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(b)); isLANToken(tok) {
			s.lanToken = tok
			// 读到已有令牌也顺手收紧一次 ACL：升级前的老文件可能还是按用户名手工设的，
			// 换机器/换账号后要么失效要么多授权；这里每次加载都按当前运行身份重新派生。
			if err := hardenSecretFile(path); err != nil {
				log.Printf("警告：收紧局域网令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
			}
			return tok
		}
		log.Printf("警告：局域网令牌文件内容不合法，重新生成：%s", path)
	}

	tok := newLANToken()
	if err := os.MkdirAll(s.dataDir(), 0o755); err != nil {
		log.Printf("警告：建数据目录 %s 失败（令牌仅本次运行有效）：%v", s.dataDir(), err)
	} else if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		// 写不进去不拦服务：本次运行内令牌仍然可用，只是重启后会换。
		log.Printf("警告：写局域网令牌 %s 失败（令牌仅本次运行有效）：%v", path, err)
	} else if err := hardenSecretFile(path); err != nil {
		// ACL 收紧失败同样不拦服务：令牌已经可用，日志里留一行（不打印令牌内容）。
		log.Printf("警告：收紧局域网令牌文件 ACL 失败（不影响令牌功能）：%s：%v", path, err)
	}
	s.lanToken = tok
	return tok
}

// isLANToken 判断字符串是不是 64 个 hex 字符。
func isLANToken(s string) bool {
	if len(s) != lanTokenBytes*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// newLANToken 用 crypto/rand 生成令牌；随机源失败时退化成时间戳+pid 的 sha256。
//
// 退化路径只求"服务能起、令牌别是空串"，不属于安全等级保证；crypto/rand 失败在
// Windows 上基本只意味着系统级故障。
func newLANToken() string {
	buf := make([]byte, lanTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		log.Printf("警告：局域网令牌随机源失败，退回时间戳派生：%v", err)
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())))
		buf = sum[:]
	}
	return hex.EncodeToString(buf)
}

// AccessMiddleware 是所有 API 请求的统一闸门。
//
// 顺序很重要：
//  1. 非本机请求必须带 X-Arbiter-Token（常量时间比较），否则 403 unauthorized ——
//     不管 AI 访问模式是什么，局域网入口先过令牌。
//  2. 桌面端（X-Arbiter-Client: desktop）直接放行：readonly/off 是限制本机
//     AI 代理/脚本的，不能把用户自己的桌面壳一起锁掉。
//  3. 其余请求按当前 AI 访问模式判定，403 时错误码分别是 read_only / access_off。
//
// 默认设置下这里等价于直通（本机 + readwrite），保证"不改默认行为"。
func (s *Server) AccessMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !IsLoopback(r.RemoteAddr) && !s.tokenMatches(r.Header.Get(HeaderLANToken)) {
			WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
			return
		}

		if strings.EqualFold(r.Header.Get(HeaderClient), ClientDesktop) {
			next.ServeHTTP(w, r)
			return
		}

		switch s.currentAccessMode() {
		case AccessModeOff:
			if !allowedWhenOff(r) {
				WriteJSON(w, http.StatusForbidden, map[string]any{"error": "access_off"})
				return
			}
		case AccessModeReadOnly:
			if !allowedWhenReadOnly(r) {
				WriteJSON(w, http.StatusForbidden, map[string]any{"error": "read_only"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// tokenMatches 常量时间比较令牌（避免按比较耗时猜令牌前缀）。
func (s *Server) tokenMatches(got string) bool {
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.LANToken())) == 1
}

// currentAccessMode 每个请求都读一次当前设置：改 AI 访问模式立即生效，不用重启。
func (s *Server) currentAccessMode() string {
	if s.Store == nil {
		return AccessModeReadWrite
	}
	settings, err := s.Store.Settings()
	if err != nil {
		// 读设置失败不拦请求：业务 handler 自己会返回 500，
		// 别让"库坏了"伪装成"你没权限"。
		log.Printf("警告：读取 AI 访问模式失败，按默认 readwrite 放行：%v", err)
		return AccessModeReadWrite
	}
	return AccessModeOrDefault(settings.AIAccessMode)
}

// isReadRequest 把 GET/HEAD/OPTIONS 当读处理（HEAD 就是不带 body 的 GET）。
func isReadRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// allowedWhenReadOnly 判定 readonly 模式下是否放行。
func allowedWhenReadOnly(r *http.Request) bool {
	if isReadRequest(r) {
		return true
	}
	return r.Method == http.MethodPost && leasePaths[r.URL.Path]
}

// allowedWhenOff 判定 off 模式下是否放行：只留 /api/health（探活/桌面端发现端口要用）。
func allowedWhenOff(r *http.Request) bool {
	return r.URL.Path == "/api/health" && isReadRequest(r)
}

// lanInfoResponse 是 GET /api/lan-info 的响应体。
type lanInfoResponse struct {
	LANAccess bool     `json:"lanAccess"`
	LANPort   int      `json:"lanPort"`
	Token     string   `json:"token"`
	URLs      []string `json:"urls"`
}

// ServeLANInfo 处理 GET /api/lan-info：返回局域网接入信息（含令牌明文）。
//
// 只允许本机调用：响应里的令牌等同密码，局域网里任何人都能取就失去意义了。
// lanAccess=false 时 urls 为空数组，但照样返回令牌 —— 让用户能先把手机上的
// 客户端配好，再回本机开开关。
func (s *Server) ServeLANInfo(w http.ResponseWriter, r *http.Request) {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodGet {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	settings := core.Settings{}
	if s.Store != nil {
		if st, err := s.Store.Settings(); err == nil {
			settings = st
		} else {
			log.Printf("警告：读设置失败，/api/lan-info 按默认值返回：%v", err)
		}
	}

	resp := lanInfoResponse{
		LANAccess: settings.LANAccess,
		LANPort:   settings.LANPort,
		Token:     s.LANToken(),
		URLs:      []string{},
	}
	if settings.LANAccess {
		port := settings.LANPort
		if port == 0 {
			// LANPort=0 表示跟随服务端口：请求自己就是打在这个端口上的，取 Host 里的端口。
			port = requestPort(r, 8787)
		}
		if ip := primaryPrivateIPv4(); ip != "" {
			resp.URLs = append(resp.URLs, fmt.Sprintf("http://%s:%d", ip, port))
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

// requestPort 从 Host 头里取端口，取不到用 fallback。
func requestPort(r *http.Request, fallback int) int {
	_, portStr, err := net.SplitHostPort(r.Host)
	if err != nil {
		return fallback
	}
	if port, err := strconv.Atoi(portStr); err == nil && port > 0 && port <= 65535 {
		return port
	}
	return fallback
}

// primaryPrivateIPv4 返回本机"对局域网出口"的 IPv4 地址。
//
// 先用 UDP dial 让系统按默认路由选一次源地址（只建 socket，不发包）：这台机器上
// 同时有 WSL 的 172.29.x、VirtualBox 的 192.168.56.x 和真实网卡的 192.168.1.x，
// 遍历网卡很容易挑到前两个虚拟地址，拼出来的 URL 手机根本连不上。
// 没有默认路由（断网/CI）时再退回遍历网卡取第一个私网 IPv4。
//
// 只认私网地址（10/8、172.16/12、192.168/16）：Tailscale 的 100.64/10 与公网
// 地址不算"局域网地址"。都没有就返回空串。
func primaryPrivateIPv4() string {
	if conn, err := net.Dial("udp4", "8.8.8.8:80"); err == nil {
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			if ip4 := ua.IP.To4(); ip4 != nil && ip4.IsPrivate() {
				_ = conn.Close()
				return ip4.String()
			}
		}
		_ = conn.Close()
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || !ip4.IsPrivate() {
				continue
			}
			return ip4.String()
		}
	}
	return ""
}
