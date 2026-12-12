package apibase

// 服务地址公布（service-addr.json）：服务把自己「现在监听在哪」写进一个固定位置，
// 桌面端优先读它，而不是靠扫端口猜。
//
// 为什么需要它：端口是服务 -addr auto 自己挑的（8787/8788/8790..8850），桌面端
// 启动时无法预知；只靠「挨个端口探测」既慢，又可能命中别人的程序。服务主动公布
// + 桌面端用 GET /api/health 复核，才是可靠方向（探测只做兜底）。
//
// 文件位置（按优先级尝试，第一个能写的生效）：
//  1. %PROGRAMDATA%\arbiter\service-addr.json —— 机器级共享位置，服务以 LocalSystem
//     运行时唯一能被交互用户读到的地方（LOCALAPPDATA 会是系统 profile）；ACL 动态
//     派生：目录/文件都是 SYSTEM(F) + Administrators(F) + Users(R)。
//  2. %LOCALAPPDATA%\arbiter\service-addr.json —— 非服务进程（普通用户跑的 serve）
//     或 ProgramData 写不进去时的回落。
//  3. <数据目录>\service-addr.json —— LOCALAPPDATA 也缺失（非 Windows/极端环境）时兜底。
//     数据目录与 cmd/arbiter 的 dataDir() 同一约定（ARBITER_DATA_DIR，默认 data）。
//
// 注意：文件只是「线索」，不是权威。服务被强杀时文件会残留（陈旧），所以桌面端
// 采用前必须再探一次 /api/health；服务优雅停止时会主动删除（所有候选位置里 pid
// 匹配的那份）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
)

// ServiceAddrFileName 是公布文件名；服务端与桌面端都通过本包的路径函数取，
// 不各自拼路径（拼两份迟早有一边改漏）。
const ServiceAddrFileName = "service-addr.json"

// ServiceAddr 是服务公布的本机访问地址，字段与 service-addr.json 一一对应。
type ServiceAddr struct {
	Base      string `json:"base"`      // 完整基址，如 http://127.0.0.1:8787
	Addr      string `json:"addr"`      // host:port，如 127.0.0.1:8787
	PID       int    `json:"pid"`       // 公布它的服务进程（桌面端/运维判断是否还活着）
	Version   string `json:"version"`   // 服务版本
	StartedAt string `json:"startedAt"` // 监听成功时刻（RFC3339，带本机时区偏移）
}

// AppDataDir 返回每用户配置目录 %LOCALAPPDATA%\arbiter；LOCALAPPDATA 为空时返回 ""。
//
// 桌面端的 desktop.json（手动指定服务地址）也放这个目录，所以导出给 cmd/desktop 复用。
func AppDataDir() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		return ""
	}
	return filepath.Join(base, "arbiter")
}

// ProgramDataDir 返回机器级配置目录 %PROGRAMDATA%\arbiter；PROGRAMDATA 为空时返回 ""。
//
// 服务以 LocalSystem 运行时 %LOCALAPPDATA% 指向系统 profile（%SystemRoot%\system32\
// config\systemprofile\AppData\Local），登录用户根本读不到；ProgramData 是两边都能
// 读到的共享位置，所以公布文件与令牌副本都优先放这里。
func ProgramDataDir() string {
	base := strings.TrimSpace(os.Getenv("PROGRAMDATA"))
	if base == "" {
		return ""
	}
	return filepath.Join(base, "arbiter")
}

// AppDataServiceAddrPath 返回 %LOCALAPPDATA%\arbiter\service-addr.json；LOCALAPPDATA
// 为空时返回空串（调用方跳过这一档）。
func AppDataServiceAddrPath() string {
	if dir := AppDataDir(); dir != "" {
		return filepath.Join(dir, ServiceAddrFileName)
	}
	return ""
}

// ProgramDataServiceAddrPath 返回 %PROGRAMDATA%\arbiter\service-addr.json；
// PROGRAMDATA 为空时返回空串。
func ProgramDataServiceAddrPath() string {
	if dir := ProgramDataDir(); dir != "" {
		return filepath.Join(dir, ServiceAddrFileName)
	}
	return ""
}

// ProgramDataLANTokenPath 返回 %PROGRAMDATA%\arbiter\lan-token.txt（令牌副本）；
// PROGRAMDATA 为空时返回空串。
func ProgramDataLANTokenPath() string {
	if dir := ProgramDataDir(); dir != "" {
		return filepath.Join(dir, lanTokenFileName)
	}
	return ""
}

// ServiceAddrPaths 返回公布文件的候选路径（按优先级排序，最后一项恒为数据目录兜底）。
func ServiceAddrPaths() []string {
	out := make([]string, 0, 3)
	if p := ProgramDataServiceAddrPath(); p != "" {
		out = append(out, p)
	}
	if p := AppDataServiceAddrPath(); p != "" {
		out = append(out, p)
	}
	out = append(out, filepath.Join(publishFallbackDataDir(), ServiceAddrFileName))
	return out
}

// ServiceAddrPath 返回当前首选的公布文件路径（只是路径，不代表文件存在）。
//
// 取候选列表的第一项：PROGRAMDATA 有就 ProgramData，否则 LOCALAPPDATA，最后数据目录。
// 真正写盘用 PublishServiceAddr —— 它会按候选依次尝试，写不进去才回落。
func ServiceAddrPath() string {
	return ServiceAddrPaths()[0]
}

// publishFallbackDataDir 是 LOCALAPPDATA 缺失时的兜底数据目录，与 cmd/arbiter 的
// dataDir() 保持同一约定（同一个环境变量、同一个默认值）。
func publishFallbackDataDir() string {
	if v := strings.TrimSpace(os.Getenv("ARBITER_DATA_DIR")); v != "" {
		return v
	}
	return "data"
}

// PublishServiceAddr 把服务实际监听的地址原子写入公布文件，返回实际落盘路径。
//
// base 允许 "http://127.0.0.1:8787" 或 "127.0.0.1:8787"（自动补 http://，与
// addr.txt / 环境变量的宽松语义一致）；pid 传当前服务进程的 os.Getpid()。
// 按 ServiceAddrPaths() 顺序尝试：ProgramData 优先（LocalSystem 服务场景必需），
// 写不进去再退 LOCALAPPDATA，最后退数据目录；目录不存在会先建。
// 写临时文件再 rename，读的一方永远看不到半截 JSON。
func PublishServiceAddr(base string, pid int) (string, error) {
	u, err := parsePublishedBase(base)
	if err != nil {
		return "", err
	}
	rec := ServiceAddr{
		Base:      u.Scheme + "://" + u.Host,
		Addr:      u.Host,
		PID:       pid,
		Version:   buildinfo.Snapshot().Version,
		StartedAt: time.Now().Format(time.RFC3339),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	data = append(data, '\n')

	var lastErr error
	for _, path := range ServiceAddrPaths() {
		if err := WriteFileAtomic(path, data); err != nil {
			lastErr = err
			continue
		}
		// ProgramData 是机器级共享位置：目录与文件都收紧成动态 3 条 ACE，
		// 避免机器上任意账号改写公布地址（把桌面端引到别的端口）。
		// 收紧失败不影响"已公布"这个事实（文件已经写好了），只留一行日志。
		if path == ProgramDataServiceAddrPath() {
			if err := hardenSharedDir(filepath.Dir(path)); err != nil {
				log.Printf("警告：收紧 ProgramData 公布目录 ACL 失败（不影响公布）：%s：%v", filepath.Dir(path), err)
			} else if err := hardenSharedFile(path); err != nil {
				log.Printf("警告：收紧 ProgramData 公布文件 ACL 失败（不影响公布）：%s：%v", path, err)
			}
		}
		return path, nil
	}
	if lastErr == nil {
		lastErr = errors.New("没有可写的公布文件位置")
	}
	return "", lastErr
}

// parsePublishedBase 校验并规整服务基址：只接受 http(s)，必须有 host。
func parsePublishedBase(base string) (*url.URL, error) {
	s := strings.TrimSpace(base)
	if s == "" {
		return nil, errors.New("服务基址为空")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("服务基址无法解析：%w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("服务基址只支持 http/https，收到 %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("服务基址缺少 host：%q", base)
	}
	return u, nil
}

// LoadServiceAddrFrom 读取指定路径的公布文件；文件不存在时返回的错误满足 os.IsNotExist。
func LoadServiceAddrFrom(path string) (ServiceAddr, error) {
	var rec ServiceAddr
	if strings.TrimSpace(path) == "" {
		return rec, os.ErrNotExist
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 受控调用方：本包与 cmd/desktop 只传 ServiceAddrPaths()/ProgramData/AppData 固定候选，非请求输入
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, fmt.Errorf("解析 %s 失败：%w", path, err)
	}
	return rec, nil
}

// LoadServiceAddr 按候选顺序读取公布文件，返回第一份存在的记录。
//
// 全部不存在时返回满足 os.IsNotExist 的错误（保持既有契约）。
func LoadServiceAddr() (ServiceAddr, error) {
	var lastErr error
	for _, path := range ServiceAddrPaths() {
		rec, err := LoadServiceAddrFrom(path)
		if err == nil {
			return rec, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = os.ErrNotExist
	}
	return ServiceAddr{}, lastErr
}

// UnpublishServiceAddrPID 删除公布文件，但只在它是 pid 自己写的那一份时删。
//
// 为什么按 pid 判断：同一台机器可能同时跑一个服务实例和一个临时 serve 实例，
// 临时实例退出时把服务刚发布的记录删掉，桌面端就失去了「服务公布」这条最佳线索。
// 所有候选位置都检查一遍（服务可能写的是 ProgramData 或 LOCALAPPDATA 那份）。
// 文件不存在 / 解析失败时不动它（可能是别人写的或手改的，宁可不删）。
func UnpublishServiceAddrPID(pid int) error {
	for _, path := range ServiceAddrPaths() {
		rec, err := LoadServiceAddrFrom(path)
		if err != nil {
			continue
		}
		if rec.PID != pid {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// UnpublishServiceAddr 无条件删除所有候选位置的公布文件；文件已不存在不算错误。
func UnpublishServiceAddr() error {
	for _, path := range ServiceAddrPaths() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// WriteFileAtomic 原子写文件：同目录临时文件 → fsync → rename。
//
// 读的一方（桌面端 / 排障脚本）永远只会看到旧的完整内容或新的完整内容，
// 不会读到写了一半的 JSON。目录不存在会先建（0755）。
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	// 失败路径统一清理临时文件；rename 成功后 tmp 已不存在，Remove 返回错误也无所谓。
	defer func() { _ = os.Remove(tmp) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	// Sync 一下再 rename：公布文件很小，这点代价换来「崩溃后不会留下空文件」。
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadSharedLANToken 读取服务发到 %PROGRAMDATA%\arbiter\lan-token.txt 的令牌副本。
//
// 用途：严格模式（settings.localAuthRequired）下本机请求也要令牌，桌面端/脚本
// 从没权限读服务数据目录，只能读这份机器级副本。文件不存在/内容不合法返回空串
// （默认模式根本不需要令牌，不算错误）。
func LoadSharedLANToken() string {
	path := ProgramDataLANTokenPath()
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：%PROGRAMDATA%\arbiter + 常量 lan-token.txt（服务写、桌面端读），非请求输入
	if err != nil {
		return ""
	}
	tok := strings.TrimSpace(string(raw))
	if !isLANToken(tok) {
		return ""
	}
	return tok
}
