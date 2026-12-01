package apibase

// 服务地址公布（service-addr.json）：服务把自己「现在监听在哪」写进一个固定位置，
// 桌面端优先读它，而不是靠扫端口猜。
//
// 为什么需要它：端口是服务 -addr auto 自己挑的（8787/8788/8790..8850），桌面端
// 启动时无法预知；只靠「挨个端口探测」既慢，又可能命中别人的程序。服务主动公布
// + 桌面端用 GET /api/health 复核，才是可靠方向（探测只做兜底）。
//
// 文件位置：%LOCALAPPDATA%\arbiter\service-addr.json
// LOCALAPPDATA 为空（非 Windows 或极端环境）时退回 <数据目录>\service-addr.json；
// 数据目录与 cmd/arbiter 的 dataDir() 同一约定（ARBITER_DATA_DIR，默认 data）。
//
// 注意：文件只是「线索」，不是权威。服务被强杀时文件会残留（陈旧），所以桌面端
// 采用前必须再探一次 /api/health；服务优雅停止时会主动删除。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ServiceAddrFileName 是公布文件名；服务端与桌面端都通过 ServiceAddrPath() 取，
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

// ServiceAddrPath 返回公布文件的绝对/相对路径。
func ServiceAddrPath() string {
	if dir := AppDataDir(); dir != "" {
		return filepath.Join(dir, ServiceAddrFileName)
	}
	return filepath.Join(publishFallbackDataDir(), ServiceAddrFileName)
}

// publishFallbackDataDir 是 LOCALAPPDATA 缺失时的兜底数据目录，与 cmd/arbiter 的
// dataDir() 保持同一约定（同一个环境变量、同一个默认值）。
func publishFallbackDataDir() string {
	if v := strings.TrimSpace(os.Getenv("ARBITER_DATA_DIR")); v != "" {
		return v
	}
	return "data"
}

// PublishServiceAddr 把服务实际监听的地址原子写入公布文件。
//
// base 允许 "http://127.0.0.1:8787" 或 "127.0.0.1:8787"（自动补 http://，与
// addr.txt / 环境变量的宽松语义一致）；pid 传当前服务进程的 os.Getpid()。
// 目录不存在会先建；写临时文件再 rename，读的一方永远看不到半截 JSON。
func PublishServiceAddr(base string, pid int) error {
	u, err := parsePublishedBase(base)
	if err != nil {
		return err
	}
	rec := ServiceAddr{
		Base:      u.Scheme + "://" + u.Host,
		Addr:      u.Host,
		PID:       pid,
		Version:   core.Version,
		StartedAt: time.Now().Format(time.RFC3339),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return WriteFileAtomic(ServiceAddrPath(), append(data, '\n'))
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

// LoadServiceAddr 读取公布文件；文件不存在时返回的错误满足 os.IsNotExist。
func LoadServiceAddr() (ServiceAddr, error) {
	var rec ServiceAddr
	path := ServiceAddrPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, fmt.Errorf("解析 %s 失败：%w", path, err)
	}
	return rec, nil
}

// UnpublishServiceAddrPID 删除公布文件，但只在它是 pid 自己写的那一份时删。
//
// 为什么按 pid 判断：同一台机器可能同时跑一个服务实例和一个临时 serve 实例，
// 临时实例退出时把服务刚发布的记录删掉，桌面端就失去了「服务公布」这条最佳线索。
// 文件不存在 / 解析失败时不动它（可能是别人写的或手改的，宁可不删）。
func UnpublishServiceAddrPID(pid int) error {
	rec, err := LoadServiceAddr()
	if err != nil {
		return nil
	}
	if rec.PID != pid {
		return nil
	}
	return UnpublishServiceAddr()
}

// UnpublishServiceAddr 无条件删除公布文件；文件已不存在不算错误。
func UnpublishServiceAddr() error {
	if err := os.Remove(ServiceAddrPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// WriteFileAtomic 原子写文件：同目录临时文件 → fsync → rename。
//
// 读的一方（桌面端 / 排障脚本）永远只会看到旧的完整内容或新的完整内容，
// 不会读到写了一半的 JSON。目录不存在会先建（0755）。
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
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
