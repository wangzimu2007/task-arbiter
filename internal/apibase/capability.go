package apibase

// T22 加固第一轮：桌面 capability（防伪造 X-Arbiter-Client: desktop）。
//
// 背景（review 实测攻击链）：X-Arbiter-Client: desktop 只是一个**约定头**，任何
// 本机程序都能加它绕开只读档；随后就能调 /api/processes、/api/settings 等「只有
// 桌面端能用」的接口。这类接口此前把「头里有 desktop」当授权，等于没有授权。
//
// 方案：服务启动时生成 32 字节随机 capability（64 hex），写一份到
// %PROGRAMDATA%\arbiter\desktop-cap.txt（SYSTEM/Administrators F + Users R ——
// 桌面端/用户脚本读得到，其它用户写不了），并保存在内存；**服务重启即轮换**。
// 敏感操作要求 X-Arbiter-Desktop-Cap 头 == 当前 capability 且带桌面客户端标记。
//
// 残余风险（写进 docs/API-v1.md 与 docs/DESKTOP.md，别当成硬边界）：
//   - 同一台机器、同一个用户身份下，任何程序都能读 ProgramData 里这个文件，因此
//     capability 只是「软边界」：它挡住的是「随便一个不知道文件的本机进程/网页脚本」，
//     不是「已经以该用户身份运行的恶意程序」。真正的归属证明靠 per-lease
//     reportToken + holderPid 后代校验 + 密码换来的短时令牌。
//   - 服务以 LocalSystem 运行时 ProgramData 是唯一交互用户可读的位置；普通用户跑
//     serve 时先试 ProgramData，写不进去退 %LOCALAPPDATA%，再退数据目录。

import (
	"crypto/subtle"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	// HeaderDesktopCap 是桌面端携带 capability 的请求头。
	HeaderDesktopCap = "X-Arbiter-Desktop-Cap"

	// DesktopCapFileName 是能力文件名；桌面端/脚本按本包的路径函数找，不各自拼。
	DesktopCapFileName = "desktop-cap.txt"
	// desktopCapBytes 是 capability 随机字节数：32B → 64 hex。
	desktopCapBytes = 32

	// EnvDesktopCap 是桌面 capability 的环境变量注入通道（T53）。
	//
	// 优先级：环境变量 > %PROGRAMDATA%/desktop-cap.txt > %LOCALAPPDATA% > 数据目录。
	// 服务端与桌面壳读同一个变量：给 CI/无人值守/演练一个「不落盘也能对齐」的通道。
	// 安全影响（文档 docs/DESKTOP.md 写清）：
	//   - 环境变量优先且**不落盘**：服务不会再生成/覆盖 capability 文件，桌面壳也不再读文件；
	//   - 值必须是 64 个 hex 字符（与自动生成同格式），不合法时忽略并落回文件；
	//   - 环境变量对能读进程环境的身份可见；它替代不了「服务重启即轮换」的默认安全属性，
	//     生产不建议长期固定，演练/自动化结束后应移除。
	EnvDesktopCap = "ARBITER_DESKTOP_CAP"
)

// desktopCapEnv 返回环境变量里合法的 capability；ok=false 表示未设置或不合法。
func desktopCapEnv() (string, bool) {
	cap := strings.TrimSpace(os.Getenv(EnvDesktopCap))
	if len(cap) != desktopCapBytes*2 {
		return "", false
	}
	if _, err := hex.DecodeString(cap); err != nil {
		return "", false
	}
	return cap, true
}

// DesktopCapEnvManaged 报告 capability 是否由环境变量管理（测试/文档用）。
func (s *Server) DesktopCapEnvManaged() bool {
	_, ok := desktopCapEnv()
	return ok
}

// DesktopCapabilityPaths 返回 capability 文件的候选位置（按优先级）。
//
// 与 service-addr.json 同一套回落：ProgramData（LocalSystem 服务场景唯一共享位置）
// → LOCALAPPDATA（普通用户跑 serve）→ 数据目录（极端环境兜底）。
func (s *Server) DesktopCapabilityPaths() []string {
	out := make([]string, 0, 3)
	if dir := ProgramDataDir(); dir != "" {
		out = append(out, filepath.Join(dir, DesktopCapFileName))
	}
	if dir := AppDataDir(); dir != "" {
		out = append(out, filepath.Join(dir, DesktopCapFileName))
	}
	out = append(out, filepath.Join(s.dataDir(), DesktopCapFileName))
	return out
}

// DesktopCapabilityPath 返回 capability 当前实际落点（最近一次写成功的路径）。
//
// 启动时 EnsureDesktopCapability 会写一次并把路径记在 s.desktopCapPath；没写过时
// 返回候选列表第一项（只是路径，不代表文件存在）。
func (s *Server) DesktopCapabilityPath() string {
	s.desktopCapMu.Lock()
	defer s.desktopCapMu.Unlock()
	if s.desktopCapPath != "" {
		return s.desktopCapPath
	}
	return s.DesktopCapabilityPaths()[0]
}

// EnsureDesktopCapability 在服务启动时生成并落盘 capability（随机值 + 路径日志）。
//
// 服务重启即轮换：每次启动都生成新值、覆盖文件；旧值立即失效。日志只给路径
// （capability 值是秘密，绝不打印）。
func (s *Server) EnsureDesktopCapability() {
	if _, ok := desktopCapEnv(); ok {
		log.Printf("桌面 capability 来自环境变量 %s（优先于文件，不生成/不覆盖落盘副本）", EnvDesktopCap)
		return
	}
	s.DesktopCapability()
	s.desktopCapMu.Lock()
	path := s.desktopCapPath
	err := s.desktopCapErr
	s.desktopCapMu.Unlock()
	if path != "" {
		log.Printf("桌面 capability 已就绪：%s（服务重启即轮换，值不写日志）", path)
	} else {
		log.Printf("警告：桌面 capability 落盘失败（仅本次运行有效）：%v", err)
	}
}

// DesktopCapability 返回当前进程的 capability；首次调用时生成并落盘。
//
// 用 sync.Mutex 保护，避免并发首调生成两份不同的值（一个进程内必须是同一个）。
// 落盘/日志只在 EnsureDesktopCapability（服务启动）里做，单测/内嵌场景不刷日志。
//
// T53：环境变量 ARBITER_DESKTOP_CAP 优先（合法 64 hex 时直接采用，不落盘）。
func (s *Server) DesktopCapability() string {
	s.desktopCapMu.Lock()
	defer s.desktopCapMu.Unlock()
	if s.desktopCap != "" {
		return s.desktopCap
	}
	if cap, ok := desktopCapEnv(); ok {
		s.desktopCap = cap
		// 不写文件：环境变量注入的本意就是「不落盘」，桌面壳同样优先读环境变量。
		s.desktopCapPath = ""
		return cap
	}
	cap := randomHex(desktopCapBytes)
	s.desktopCap = cap
	s.desktopCapPath = s.writeDesktopCapability(cap)
	return cap
}

// writeDesktopCapability 按候选顺序尝试写 capability 文件，返回成功路径。
//
// 顺序：先建目录 → 原子写文件 → 最后收紧 ACL（目录先收紧成只读会让非管理员进程
// 建不了临时文件）。ProgramData 用共享 ACL（3 条 ACE），其它位置用秘密文件 ACL。
// 全部失败返回空串（能力仍只在内存里生效，桌面端本轮读不到——第二轮再排障）。
func (s *Server) writeDesktopCapability(cap string) string {
	var firstErr error
	for _, path := range s.DesktopCapabilityPaths() {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := WriteFileAtomic(path, []byte(cap+"\n")); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		isShared := ProgramDataDir() != "" && strings.EqualFold(dir, ProgramDataDir())
		if isShared {
			if err := hardenSharedDir(dir); err != nil {
				log.Printf("警告：收紧 capability 目录 ACL 失败（不影响能力功能）：%s：%v", dir, err)
			}
			if err := hardenSharedFile(path); err != nil {
				log.Printf("警告：收紧 capability 文件 ACL 失败（不影响能力功能）：%s：%v", path, err)
			}
		} else if err := hardenSecretFile(path); err != nil {
			log.Printf("警告：收紧 capability 文件 ACL 失败（不影响能力功能）：%s：%v", path, err)
		}
		return path
	}
	s.desktopCapErr = firstErr
	return ""
}

// DesktopCapabilityMatches 恒定时间比较请求头里的 capability（空/长度不对＝不匹配）。
func (s *Server) DesktopCapabilityMatches(got string) bool {
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	want := s.DesktopCapability()
	if len(got) != len(want) {
		return false
	}
	return constantTimeEqual(got, want)
}

// constantTimeEqual 是包内恒定时间字符串比较（避免按比较耗时猜 capability 前缀）。
func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
