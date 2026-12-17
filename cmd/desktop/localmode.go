//go:build windows

package main

// ---------- T75-B：桌面壳本地库回退（默认只读 / 显式可写且必须持锁）----------
//
// 背景（T75 审计 P1）：桌面壳连不上本机服务时，会回退到直接打开本地库。T75-B 之前
// 这里用 store.Open（可写、不拿锁）——如果服务（或另一个实例）正指向同一个库，就是
// 两个「全表 DELETE + 全量 INSERT」的写者互相覆盖，后写的静默赢、先写的改动丢失。
// 单写者保证（T75-A）只覆盖了 serve / service run，桌面壳这条回退路径是当时的缺口。
//
// 现在的规则：
//
//   - 默认只读回退：连不上服务时用 store.OpenReadOnly 打开本地库（不建库、不迁移、
//     不碰 -wal/-shm，见 internal/store/verify.go 的语义）。界面能看数据，所有写操作
//     在进入 api 之前就被 readOnlyAPI 拦下，返回明确的「本地只读模式」错误，而不是
//     等 SQLite 报 readonly 再变成笼统的 500。
//   - 显式可写：只有命令行传 -allow-local-write 才允许写，并且**启动前必须先拿到同一
//     把库写锁**（store.AcquireLock，与 serve/service run 同一套内核排他规则）。拿不到
//     锁 → 拒绝启动并提示「服务正在使用该库」，**绝不降级成无锁继续写**。锁持有到进程
//     退出（main 里 defer Release）。
//   - 只影响桌面壳的本地回退路径：服务端行为（serve/service run 的单写者门）不变。
//
// 平台细节、锁文件保留策略与排障见 internal/store/lock.go 与 docs/SINGLE-WRITER.md。

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/metrics"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// FlagAllowLocalWrite 是桌面壳「允许可写打开本地库」的 CLI flag 名（不含前导 -）。
const FlagAllowLocalWrite = "allow-local-write"

// localDBMode 是桌面壳本地回退打开库的方式。
type localDBMode int

const (
	// localDBReadOnly 是默认回退：只读打开，能看不能写。
	localDBReadOnly localDBMode = iota
	// localDBWritable 是显式 -allow-local-write 且已取得库写锁：可写。
	localDBWritable
)

// String 用于日志/测试断言。
func (m localDBMode) String() string {
	if m == localDBWritable {
		return "writable"
	}
	return "readonly"
}

// errLocalWriteLockHeld 是「显式可写但库写锁被另一个进程持有」的稳定哨兵错误。
//
// 调用方用 errors.Is 判断（main 据此打印「服务正在使用该库」的拒绝启动提示）；
// 错误文本会带锁文件路径与可行动建议，但真正的锁事实由操作系统句柄保证。
var errLocalWriteLockHeld = errors.New("服务正在使用该库")

// decideLocalDBMode 决定本地库的打开方式（纯函数，不碰文件系统、不碰锁）。
//
//   - 不开可写（默认） → 只读；读者不需要也不应该去抢写锁。
//   - 开可写且锁空闲   → 可写。
//   - 开可写但锁被占   → 拒绝，返回包装 errLocalWriteLockHeld 的错误。
//
// lockHeld 由调用方根据 store.AcquireLock 的返回值判定（*store.LockHeldError 为 true）。
func decideLocalDBMode(allowWrite, lockHeld bool) (localDBMode, error) {
	if !allowWrite {
		return localDBReadOnly, nil
	}
	if lockHeld {
		return localDBWritable, fmt.Errorf(
			"拒绝以可写方式启动：%w（另一个写者已持有库写锁，可能是 arbiter serve/service 正在运行）。"+
				"先停掉占用该库的服务/进程再重试，或去掉 -%s 用只读模式查看",
			errLocalWriteLockHeld, FlagAllowLocalWrite)
	}
	return localDBWritable, nil
}

// parseAllowLocalWrite 从命令行参数解析 -allow-local-write（纯函数，便于单测）。
//
// 支持 -allow-local-write / --allow-local-write / -allow-local-write=true|1 三种写法；
// 其它参数一律忽略（桌面壳由 Wails 启动，可能带它自己的参数）。默认 false = 只读。
func parseAllowLocalWrite(args []string) bool {
	for _, raw := range args[1:] {
		a := raw
		switch a {
		case "-" + FlagAllowLocalWrite, "--" + FlagAllowLocalWrite,
			"-" + FlagAllowLocalWrite + "=true", "-" + FlagAllowLocalWrite + "=1",
			"--" + FlagAllowLocalWrite + "=true", "--" + FlagAllowLocalWrite + "=1":
			return true
		}
	}
	return false
}

// localRuntime 是本地库回退打开后的运行对象。
//
// lock 只在可写模式非 nil：持有到进程退出，main 负责 defer Release。只读模式不拿
// 写锁（读者不需要），lock 为 nil。
type localRuntime struct {
	app      *App
	db       *store.DB
	dbPath   string
	lock     *store.Lock
	readOnly bool
}

// openLocalStore 按策略打开本地库。
//
//   - allowWrite=false：store.OpenReadOnly。文件不存在/损坏时返回错误（只读回退不会
//     新建或迁移库——那正是「默认只读」要保证的）。
//   - allowWrite=true：先 store.AcquireLock，**拿到锁之后**才 store.Open（创建/迁移）；
//     锁被另一个进程持有返回包装 errLocalWriteLockHeld 的错误，不降级。
//
// 返回的 lock 由调用方持有（进程退出前 Release），这里不在出错路径泄漏句柄。
func openLocalStore(dbPath string, allowWrite bool) (*store.DB, *store.Lock, localDBMode, error) {
	if !allowWrite {
		mode, _ := decideLocalDBMode(false, false)
		db, err := store.OpenReadOnly(dbPath)
		if err != nil {
			return nil, nil, mode, fmt.Errorf(
				"默认只读回退无法打开本地库（只读模式不会新建/迁移库）：%w。"+
					"请先启动本机服务，或用 -%s 启动桌面壳初始化可写本地库", err, FlagAllowLocalWrite)
		}
		return db, nil, mode, nil
	}

	lock, err := store.AcquireLock(dbPath)
	if err != nil {
		var held *store.LockHeldError
		if errors.As(err, &held) {
			mode, modeErr := decideLocalDBMode(true, true)
			return nil, nil, mode, fmt.Errorf("%w（锁文件：%s）", modeErr, held.Path)
		}
		return nil, nil, localDBWritable, fmt.Errorf("获取库写锁失败（单写者保证）：%w", err)
	}

	mode, modeErr := decideLocalDBMode(true, false)
	if modeErr != nil {
		// 纯函数在 allowWrite && !lockHeld 时永远返回 nil；这里只做防御，不吞锁。
		_ = lock.Release()
		return nil, nil, mode, modeErr
	}
	db, err := store.Open(dbPath)
	if err != nil {
		_ = lock.Release()
		return nil, nil, mode, fmt.Errorf("以可写方式打开本地库失败：%w", err)
	}
	// R3-V3 C17：显式可写本地首启也执行与 serve 相同的默认容量播种（空库/新库才播种；
	// 已有配置/显式空/显式零不回填）。这样“先用 -allow-local-write 初始化”的首启路径
	// 不会得到一个 0 容量的空库；默认只读回退仍不建库、不播种（缺库报可行动错误）。
	if seeded, serr := db.EnsureDefaultResources(core.DefaultEmptyMachineResources()); serr != nil {
		_ = db.Close()
		_ = lock.Release()
		return nil, nil, mode, fmt.Errorf("本地库初始化默认资源失败：%w", serr)
	} else if seeded {
		log.Printf("本地可写首启：已初始化基础资源容量 cpu=2 gpu=0 foreground=1 network=1")
	}
	return db, lock, mode, nil
}

// newLocalApp 打开本地库、建本地数据源的 App（服务探测失败时的回退路径）。
//
// T75-B 起默认只读；allowWrite 只应由命令行 -allow-local-write 置 true。调用方负责
// 关闭返回的 db、进程退出前 Release 返回的 lock。
func newLocalApp(allowWrite bool) (*localRuntime, error) {
	dbFile, dbSource := dbPathSource()
	db, lock, mode, err := openLocalStore(dbFile, allowWrite)
	if err != nil {
		return nil, err
	}
	readOnly := mode == localDBReadOnly

	probes := adapters.New(adapters.DefaultForegroundPatterns())
	// T34：资源趋势的 CSV 与令牌一样落在「数据目录」= 库文件所在目录。
	// 连服务模式时由服务进程采样，桌面壳不重复采；只读回退时也不写旁路 CSV。
	dataDir := filepath.Dir(dbFile)
	srv := api.New(db, probes)
	// T48：本机库模式也注入真实设备探针（只用于展示 + 告警，不参与准入）。
	srv.Devices = devices.NewProber()
	srv.DataDir = dataDir

	var apiFace arbiterAPI = srv
	if readOnly {
		// 只读：所有写入口在桌面层就被拦住（见 readOnlyAPI），
		// 写型的启动初始化（渠道迁移 / 自动备份 / 指标采样 / 亲和性设置）全部跳过。
		apiFace = readOnlyAPI{arbiterAPI: srv}
		logTray("本地只读回退：服务未连接，以只读方式打开本地库 " + dbFile +
			"（写操作会被拒绝；显式 -" + FlagAllowLocalWrite + " 且取得库写锁后可写）")
	} else {
		// 可写：保留原有本地模式的全部初始化（与服务模式同一套幂等逻辑）。
		srv.AffinitySetter = adapters.SetProcessAffinity
		// T42：本地库模式也要做 legacy 微信 URL → 通知渠道的一次性迁移。
		srv.EnsureNotifyChannels()
		safego.Go("core-util-sampler", func() { probes.StartCoreUtilSampler(context.Background()) })
		log.Printf("CPU 拓扑：%s", apibase.FormatCPUTopologyLog(srv.CPUTopologyFacts()))
		logTray("本地可写模式：已取得库写锁 " + lock.Path() + "，打开本地库 " + dbFile)
		if dbSource == "user" {
			logFallbackDataDir(dbFile)
		}
		// T34：可写模式起采样循环（启动即采一次，之后每 60s；保留 7 天）。
		metrics.NewSampler(metrics.Path(dataDir), probes).Start(context.Background())
		// T32/T59：可写模式跑「启动时 + 每小时」自动快照。
		srv.StartBackupAuto(context.Background())
	}

	app := &App{srv: apiFace, db: db, dbPath: dbFile, readOnly: readOnly}
	return &localRuntime{app: app, db: db, dbPath: dbFile, lock: lock, readOnly: readOnly}, nil
}

// localReadOnlyDetail 是只读模式下写操作返回给前端的可行动说明（原样显示）。
const localReadOnlyDetail = "本地只读模式：服务未连接，写操作被拒绝。" +
	"以 -" + FlagAllowLocalWrite + " 启动桌面壳并取得库写锁后才能修改。"

// readOnlyAPI 在默认只读回退模式下包住 api.Server：读全部透传，写全部拦下并返回
// 可读的本地只读错误。
//
// 为什么在桌面层拦一层：只读连接的 Store.Save 会返回「只读连接不允许写库」，经
// api 变成 500，而桌面壳的 result() 对 5xx 只给出笼统的「服务端错误」——用户看不到
// 为什么保存不了。这里在进入 api 之前返回 403 + read_only + detail，前端 errText
// 会把 read_only 映射成「服务处于只读模式」，并附上可行动的 detail。
//
// 只放行 GET/HEAD：桌面壳的写操作全部走 POST；POST 里没有「纯读」端点（reval 令牌会
// 生成并落盘、导出会写审计事件），所以只读模式下统一拒绝是正确口径。
type readOnlyAPI struct {
	arbiterAPI
}

// localReadOnlyBody 返回只读拦截的统一响应体（error 码复用前端的 read_only 映射）。
func localReadOnlyBody() map[string]any {
	return map[string]any{"error": "read_only", "detail": localReadOnlyDetail}
}

func (ro readOnlyAPI) blocked() (map[string]any, int) {
	return localReadOnlyBody(), http.StatusForbidden
}

// ApproveTask 在只读模式下拒绝（批准会写任务状态与审计）。
func (ro readOnlyAPI) ApproveTask(string) (map[string]any, int) { return ro.blocked() }

// DeleteTask 在只读模式下拒绝。
func (ro readOnlyAPI) DeleteTask(string) (map[string]any, int) { return ro.blocked() }

// ReleaseTask 在只读模式下拒绝（释放租约要写库）。
func (ro readOnlyAPI) ReleaseTask(string) (map[string]any, int) { return ro.blocked() }

// HandleJSON 只透传 GET/HEAD（读），其余方法（写）一律 403。
func (ro readOnlyAPI) HandleJSON(method, path string, body []byte) (map[string]any, int) {
	switch method {
	case http.MethodGet, http.MethodHead:
		return ro.arbiterAPI.HandleJSON(method, path, body)
	}
	return ro.blocked()
}
