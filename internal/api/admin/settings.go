package admin

import (
	"encoding/json"
	"log"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
)

// 历史留存的可设范围：0=一直留存，其余为任意天数。
//
// 不再写死白名单 —— 30/90/180/365 只是前端下拉的便利档位，不是唯一合法值；
// 但也不能完全不设防（误填 1 天会让启动裁剪把历史一次删光），所以留一个
// 够宽的上限 3650 天（10 年）挡住手滑输入的离谱大数。
const (
	historyRetentionMin = 0
	historyRetentionMax = 3650
)

// ---------- 设置 ----------

// accessSettingsWiden 判断一次 POST /api/settings 是否在**放宽访问边界**（T52）。
//
// 只比较请求里显式出现的字段（指针非 nil），且只有方向为「放宽」才算：
//   - lanAccess false→true（打开局域网，整机暴露面扩大）；
//   - localAuthRequired true→false（本机令牌闸门消失）；
//   - aiAccessMode 变宽（off < readonly < readwrite，见 apibase.AccessModeRank）。
//
// 前端保存设置时**整份回传**是常态，所以「传了但值没变」不算放宽，不要求桌面身份；
// 收紧（readwrite→readonly、true→true 之类）也不拦 —— 否则只读档下连降档都要桌面端，
// 运维没法救急，且降档不扩大暴露面。
func accessSettingsWiden(cur core.Settings, aiMode *string, strict *bool, lan *bool) bool {
	if lan != nil && *lan && !cur.LANAccess {
		return true
	}
	if strict != nil && !*strict && cur.LocalAuthRequired {
		return true
	}
	if aiMode != nil && apibase.AccessModeRank(*aiMode) > apibase.AccessModeRank(cur.AIAccessMode) {
		return true
	}
	return false
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TermStart           *string `json:"termStart"`
		DefaultBufferBefore *int    `json:"defaultBufferBefore"`
		DefaultBufferAfter  *int    `json:"defaultBufferAfter"`
		// 历史留存天数：0=一直留存。用指针才能区分「没传」和「传了 0」。
		HistoryRetentionDays *int `json:"historyRetentionDays"`
		// 个人签到标题兼容（默认关）：仅显式开启后，标题含“签到”的普通任务才按签到类处理。
		SigninTitleCompat *bool `json:"signinTitleCompat"`
		// AI 访问模式：""/"readonly"（默认）| "readwrite" | "off"，改完立即生效。
		AIAccessMode *string `json:"aiAccessMode"`
		// 严格模式：本机请求也要令牌（health 豁免）。改完立即生效，不需要重启。
		LocalAuthRequired *bool `json:"localAuthRequired"`
		// 局域网访问：绑定相关，改动需要重启服务才生效（响应里回 restartRequired）。
		LANAccess *bool `json:"lanAccess"`
		LANPort   *int  `json:"lanPort"`
		// 首选服务端口：0=自动（候选序列），>0=先试这个端口；同样需要重启才生效。
		ServicePort *int `json:"servicePort"`
		// 外部占用检测：foreignScanEnabled 是三态开关（nil=没传/保持，false=显式关闭），
		// foreignScanUnknown 默认 false（只列已知签名命中），ignoredProcesses 是永久忽略名单。
		ForeignScanEnabled *bool     `json:"foreignScanEnabled"`
		ForeignScanUnknown *bool     `json:"foreignScanUnknown"`
		IgnoredProcesses   *[]string `json:"ignoredProcesses"`
		// T32 备份：保留份数（0=不自动删除，默认 7，1..90）与自动快照间隔小时
		// （0=关闭定时，默认 24，1..720）。指针才能区分「没传」和「传了 0」。
		BackupRetention     *int `json:"backupRetention"`
		BackupIntervalHours *int `json:"backupIntervalHours"`
		// T50：新增快照/导出是否加密（三态指针：nil=没传/保持，false=显式关闭，
		// true=显式开启；默认开）。改完立即生效（下一次备份就按新值），不需要重启。
		// 加密用机器密钥（data\backup-key.bin）或调用方显式口令，本字段不涉及密钥。
		BackupEncrypted *bool `json:"backupEncrypted"`
		// T35 通知：应用内通知中心总开关 / 系统 toast / 微信推送 URL / 免打扰时段与静音级别。
		// 全部用指针区分「没传（保持）」和「显式关闭/清空」；改完立即生效，不需要重启。
		NotifyEnabled   *bool   `json:"notifyEnabled"`
		NotifyToast     *bool   `json:"notifyToast"`
		NotifySound     *bool   `json:"notifySound"`
		NotifyWechatURL *string `json:"notifyWechatURL"`
		// NotifyWechatClear 是「清除推送地址」的显式标志（T36 混版本保护）。
		// 为什么需要：旧桌面端整份回传 settings 时永远带 notifyWechatURL:""，
		// 若把空串直接当清除，旧桌面 + 新服务一开设置就抹掉用户配置。现在空串
		// 单独出现 = 保持原值；只有 notifyWechatClear:true 才清除。
		NotifyWechatClear *bool   `json:"notifyWechatClear"`
		QuietFrom         *string `json:"quietFrom"`
		QuietTo           *string `json:"quietTo"`
		QuietMuteAll      *bool   `json:"quietMuteAll"`
		// T24 任务队列 DAG：同时运行任务数上限（0=不限，1..64），改完立即生效。
		MaxConcurrentTasks *int `json:"maxConcurrentTasks"`
		// T46 CPU 拓扑 / 用户预留核 / 自动绑定 / 放置策略：
		// cpuReservedCores 是逻辑核编号；默认按物理核连带 SMT 兄弟预留，
		// cpuReservedThreads=true 时只预留单个逻辑线程；cpuAffinityAuto 默认关；
		// cpuPlacementStrategy 见 internal/cpuplace（""=默认 balanced-stagger）。
		CPUReservedCores     *[]int  `json:"cpuReservedCores"`
		CPUReservedThreads   *bool   `json:"cpuReservedThreads"`
		CPUAffinityAuto      *bool   `json:"cpuAffinityAuto"`
		CPUPlacementStrategy *string `json:"cpuPlacementStrategy"`
		// ADB 模拟器前台检测（可选，默认关）：启用后 /api/devices 的 adb 字段来自
		// adb shell dumpsys window。adbPath 空 = PATH 里的 adb；adbSerial 空 = 自动选第一个。
		ADBForegroundEnabled   *bool   `json:"adbForegroundEnabled"`
		ADBPath                *string `json:"adbPath"`
		ADBSerial              *string `json:"adbSerial"`
		ADBForegroundAdmission *bool   `json:"adbForegroundAdmission"`
		// P2：通知来源静音列表（rule/backup/security/foreign/...）；手动发送不受影响。
		NotifyMutedSources *[]string `json:"notifyMutedSources"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if req.TermStart != nil {
		if _, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(*req.TermStart), time.Local); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "termStart 必须是 YYYY-MM-DD"))
			return
		}
	}
	if req.DefaultBufferBefore != nil && (*req.DefaultBufferBefore < 0 || *req.DefaultBufferBefore > 240) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "defaultBufferBefore 必须在 0..240"))
		return
	}
	if req.DefaultBufferAfter != nil && (*req.DefaultBufferAfter < 0 || *req.DefaultBufferAfter > 240) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "defaultBufferAfter 必须在 0..240"))
		return
	}
	if req.HistoryRetentionDays != nil && (*req.HistoryRetentionDays < historyRetentionMin || *req.HistoryRetentionDays > historyRetentionMax) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "historyRetentionDays 必须在 0..3650（0=一直留存）"))
		return
	}
	// AI 访问模式：空串表示回到默认 readonly；其它未知取值一律 400，别静默存进去。
	if req.AIAccessMode != nil && !apibase.ValidAccessMode(*req.AIAccessMode) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", `aiAccessMode 必须是 "" / "readwrite" / "readonly" / "off"`))
		return
	}
	if req.LANPort != nil && (*req.LANPort < 0 || *req.LANPort > 65535) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "lanPort 必须在 0..65535（0=跟随服务端口）"))
		return
	}
	if req.ServicePort != nil && (*req.ServicePort < 0 || *req.ServicePort > 65535) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "servicePort 必须在 0..65535（0=自动挑选）"))
		return
	}
	// T32 备份设置：0 是合法值（0 份 = 不自动删除；0 小时 = 关闭定时快照），
	// 上限挡手滑输入的离谱值（保留 90 份 / 间隔 30 天已经够宽）。
	if req.BackupRetention != nil && (*req.BackupRetention < 0 || *req.BackupRetention > core.MaxBackupRetention) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "backupRetention 必须在 0..90（0=不自动删除，默认 7）"))
		return
	}
	if req.BackupIntervalHours != nil && (*req.BackupIntervalHours < 0 || *req.BackupIntervalHours > core.MaxBackupIntervalHours) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "backupIntervalHours 必须在 0..720（0=关闭定时备份，默认 24）"))
		return
	}
	// T24 全局并发上限：0 = 不限（默认），1..64 = 超过就拒绝 acquire。
	if req.MaxConcurrentTasks != nil && (*req.MaxConcurrentTasks < 0 || *req.MaxConcurrentTasks > core.MaxConcurrentTasksLimit) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			"maxConcurrentTasks 必须在 0..64（0=不限）"))
		return
	}
	// T46 放置策略：只接受 4 个枚举值（"" = 默认策略）。
	// 预留核的具体校验放到 WithState 里：要按「物理核连带兄弟」展开后，
	// 再检查「至少留 1 个可用核」，需要先合并本次请求里的线程语义开关。
	if req.CPUPlacementStrategy != nil && !cpuplace.IsValidStrategy(*req.CPUPlacementStrategy) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			`cpuPlacementStrategy 必须是 "" / "balanced-stagger" / "prefer-p" / "background-aware" / "off"`))
		return
	}
	// ADB 前台检测：路径/串号只做长度与换行校验（本地可执行文件路径允许空格），
	// 空串 = 清除（路径回退 PATH、串号回退自动选择）。
	var adbPath, adbSerial string
	if req.ADBPath != nil {
		adbPath = strings.TrimSpace(*req.ADBPath)
		if len(adbPath) > 500 || strings.ContainsAny(adbPath, "\r\n") {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "adbPath 最长 500 且不能含换行"))
			return
		}
	}
	if req.ADBSerial != nil {
		adbSerial = strings.TrimSpace(*req.ADBSerial)
		if len(adbSerial) > 200 || strings.ContainsAny(adbSerial, "\r\n") {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "adbSerial 最长 200 且不能含换行"))
			return
		}
	}
	// 外部占用检测的永久忽略名单：统一 trim + 小写 + 去重后再限长，避免同一个进程
	// 因大小写/空格在名单里重复占位。上限与 POST /api/foreign-processes/ignore 一致。
	var ignoredProcesses []string
	if req.IgnoredProcesses != nil {
		ignoredProcesses = NormalizeIgnoredProcesses(*req.IgnoredProcesses)
		if len(ignoredProcesses) > maxIgnoredProcesses {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "ignoredProcesses 最多 200 条"))
			return
		}
	}
	// T35/T36 通知：微信推送 URL 只收 https（正文可能含任务标题与内部状态，不明文外发）。
	// 三态（混版本部署关键）：
	//   不传（或传 null）              = 保持原值；
	//   传非空新值                     = 更换；
	//   notifyWechatClear=true         = 清除；
	//   只传空串、没有 clear 标志       = **保持原值**（旧桌面端整份回传的兼容）。
	var notifyWechatURL string
	if req.NotifyWechatURL != nil {
		notifyWechatURL = strings.TrimSpace(*req.NotifyWechatURL)
		if notifyWechatURL != "" {
			if err := notify.ValidateWechatURL(notifyWechatURL); err != nil {
				writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
				return
			}
		}
	}
	wechatClear := req.NotifyWechatClear != nil && *req.NotifyWechatClear
	// T52 桌面身份闸：本请求是否在放宽访问边界（开 LAN / 关严格模式 / 提升 AI 写权限）？
	// 只有放宽才要求桌面身份；整份回传但值没变、或收紧方向的请求照旧放行。
	// 读当前设置失败时按最严格基线（空设置=readonly/仅本机）保守判断。
	current := core.Settings{}
	if s.Store != nil {
		if st, err := s.Store.Settings(); err == nil {
			current = st
		} else {
			log.Printf("警告：读当前设置失败，access 字段按最严格基线判断是否需桌面身份：%v", err)
		}
	}
	if accessSettingsWiden(current, req.AIAccessMode, req.LocalAuthRequired, req.LANAccess) {
		if !s.RequireDesktopIdentity(w, r) {
			return
		}
	}
	// 免打扰时段先只做 trim；格式 + 配对校验放 WithState 里（需要旧值补另一端）。
	quietFrom, quietTo := "", ""
	if req.QuietFrom != nil {
		quietFrom = strings.TrimSpace(*req.QuietFrom)
	}
	if req.QuietTo != nil {
		quietTo = strings.TrimSpace(*req.QuietTo)
	}
	// P2：通知来源静音列表：trim/去重/限长；不允许空串；最多 20 个来源。
	var mutedSources []string
	if req.NotifyMutedSources != nil {
		seen := map[string]bool{}
		for _, src := range *req.NotifyMutedSources {
			s := strings.TrimSpace(src)
			if s == "" || len(s) > 64 || strings.ContainsAny(s, "\r\n") {
				writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "notifyMutedSources 含非法来源"))
				return
			}
			if !seen[s] {
				seen[s] = true
				mutedSources = append(mutedSources, s)
			}
		}
		if len(mutedSources) > 20 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "notifyMutedSources 最多 20 个"))
			return
		}
	}
	s.WithStateAfter(w, func(st *core.State, after apibase.AfterCommit) (int, map[string]any) {
		// 旧设置值拷贝：保存成功后用它算「哪些字段从→到」（settings_updated 审计事件）。
		// 值拷贝够用：本处理器只整字段赋新值/新切片，不会原地改旧对象指向的内容。
		oldSettings := st.Settings
		// 记下旧的绑定设置：只有这些真的变了才提示重启（AI 访问模式不用重启）。
		oldLANAccess, oldLANPort, oldServicePort := st.Settings.LANAccess, st.Settings.LANPort, st.Settings.ServicePort
		// 严格模式从关→开时要保证令牌已存在：本机请求此后都要令牌，而令牌是懒生成的
		// （/api/lan-info 在严格模式下也要令牌），不提前生成会把自己锁在门外。
		oldLocalAuth := st.Settings.LocalAuthRequired

		if req.TermStart != nil {
			st.Settings.TermStart = strings.TrimSpace(*req.TermStart)
			st.Timetable.TermStart = st.Settings.TermStart
		}
		if req.DefaultBufferBefore != nil {
			st.Settings.DefaultBufferBefore = *req.DefaultBufferBefore
		}
		if req.DefaultBufferAfter != nil {
			st.Settings.DefaultBufferAfter = *req.DefaultBufferAfter
		}
		if req.HistoryRetentionDays != nil {
			st.Settings.HistoryRetentionDays = *req.HistoryRetentionDays
		}
		if req.SigninTitleCompat != nil {
			st.Settings.SigninTitleCompat = *req.SigninTitleCompat
		}
		if req.AIAccessMode != nil {
			st.Settings.AIAccessMode = strings.TrimSpace(*req.AIAccessMode)
		}
		if req.LocalAuthRequired != nil {
			st.Settings.LocalAuthRequired = *req.LocalAuthRequired
		}
		if req.LANAccess != nil {
			st.Settings.LANAccess = *req.LANAccess
		}
		if req.LANPort != nil {
			st.Settings.LANPort = *req.LANPort
		}
		if req.ServicePort != nil {
			st.Settings.ServicePort = *req.ServicePort
		}
		// 外部占用检测三件套：改完立即生效（GET /api/foreign-processes 每次现读设置，无缓存角色）。
		if req.ForeignScanEnabled != nil {
			st.Settings.ForeignScanEnabled = req.ForeignScanEnabled
		}
		if req.ForeignScanUnknown != nil {
			st.Settings.ForeignScanUnknown = *req.ForeignScanUnknown
		}
		if req.IgnoredProcesses != nil {
			st.Settings.IgnoredProcesses = ignoredProcesses
		}
		// T32 备份设置：立即生效（自动快照循环每次检查都现读设置），不需要重启。
		if req.BackupRetention != nil {
			v := *req.BackupRetention
			st.Settings.BackupRetention = &v
		}
		if req.BackupIntervalHours != nil {
			v := *req.BackupIntervalHours
			st.Settings.BackupIntervalHours = &v
		}
		// T50：备份加密开关（默认开）。立即生效：下一次快照/导出就按新值；
		// 关掉只影响**新**备份，已有加密备份照旧可恢复。不涉及密钥材料。
		if req.BackupEncrypted != nil {
			v := *req.BackupEncrypted
			st.Settings.BackupEncrypted = &v
		}
		// T35 通知设置：改完立即生效（桌面端每次发通知现读设置），不需要重启。
		if req.NotifyEnabled != nil {
			v := *req.NotifyEnabled
			st.Settings.NotifyEnabled = &v
		}
		if req.NotifyToast != nil {
			st.Settings.NotifyToast = *req.NotifyToast
			if req.NotifySound != nil {
				st.Settings.NotifySound = req.NotifySound
			}
		}
		if wechatClear {
			// 显式清除（优先级最高：即使同一次请求里带了 URL 也以清除为准）。
			st.Settings.NotifyWechatURL = ""
		} else if req.NotifyWechatURL != nil && notifyWechatURL != "" {
			// 只有非空新值才覆盖；空串没有 clear 标志 = 保持原值（旧桌面端兼容）。
			st.Settings.NotifyWechatURL = notifyWechatURL
		}
		if req.QuietFrom != nil {
			st.Settings.QuietFrom = quietFrom
		}
		if req.QuietTo != nil {
			st.Settings.QuietTo = quietTo
		}
		if req.QuietMuteAll != nil {
			st.Settings.QuietMuteAll = *req.QuietMuteAll
		}
		// T24：全局并发上限（0=不限），改完立即生效（acquire 每次现读设置）。
		if req.MaxConcurrentTasks != nil {
			st.Settings.MaxConcurrentTasks = *req.MaxConcurrentTasks
		}
		// T46 CPU：预留核 / 预留语义 / 自动绑定 / 放置策略。全部立即生效（每次请求现读
		// 设置），不需要重启。预留核统一去重升序保存，方便界面回显与审计 diff。
		if req.CPUReservedCores != nil {
			st.Settings.CPUReservedCores = cpuplace.SortIndices(*req.CPUReservedCores)
		}
		if req.CPUReservedThreads != nil {
			st.Settings.CPUReservedThreads = *req.CPUReservedThreads
		}
		if req.CPUAffinityAuto != nil {
			st.Settings.CPUAffinityAuto = *req.CPUAffinityAuto
		}
		if req.CPUPlacementStrategy != nil {
			v := strings.TrimSpace(*req.CPUPlacementStrategy)
			if v != "" {
				v = cpuplace.NormalizeStrategy(v) // 已校验合法；统一存小写枚举
			}
			st.Settings.CPUPlacementStrategy = v
		}
		// ADB 前台检测：nil = 保持原值；空串 = 清空（路径回退 PATH、串号回退自动）。
		if req.ADBForegroundEnabled != nil {
			st.Settings.ADBForegroundEnabled = *req.ADBForegroundEnabled
		}
		if req.ADBPath != nil {
			st.Settings.ADBPath = adbPath
		}
		if req.ADBSerial != nil {
			st.Settings.ADBSerial = adbSerial
		}
		if req.ADBForegroundAdmission != nil {
			st.Settings.ADBForegroundAdmission = *req.ADBForegroundAdmission
		}
		if req.NotifyMutedSources != nil {
			st.Settings.NotifyMutedSources = mutedSources
		}
		// 预留核校验：编号必须存在/在范围内；按物理核展开后不能把可用核全部预留
		// （至少留 1 个）。只有本次真的改了预留核或线程语义才校验，避免历史脏数据
		// 让任何一次设置保存都失败。
		if req.CPUReservedCores != nil || req.CPUReservedThreads != nil {
			topo := s.CPUTopologyFacts()
			if _, err := cpuplace.ValidateReserved(topo, st.Settings.CPUReservedCores, st.Settings.CPUReservedThreads); err != nil {
				return http.StatusBadRequest, errBody("invalid_param", err.Error())
			}
		}
		// 免打扰时段配对校验：只有本次真的改了才校验（避免历史脏数据让任何设置保存都失败）。
		// 规则见 internal/notify.ValidateQuietRange：都空=不启用；只填一端=400。
		if req.QuietFrom != nil || req.QuietTo != nil {
			from, to, err := notify.ValidateQuietRange(st.Settings.QuietFrom, st.Settings.QuietTo)
			if err != nil {
				return http.StatusBadRequest, errBody("invalid_param", err.Error())
			}
			st.Settings.QuietFrom, st.Settings.QuietTo = from, to
		}
		after(func() {
			// 审计：settings_updated（谁改了、哪些字段、从→到）。写失败只记日志 ——
			// 设置已经保存成功，不能因为审计旁路出问题把响应改成 500。
			if changes := settingsDiff(oldSettings, st.Settings); len(changes) > 0 {
				s.recordSettingsEvent(r, changes)
			}
			if st.Settings.LocalAuthRequired && !oldLocalAuth {
				// 只打印路径，不打印令牌内容。
				s.LANToken()
				log.Printf("严格模式已开启：本机请求也要令牌，令牌文件 %s（令牌会同步到 %%PROGRAMDATA%%\\arbiter）", s.LANTokenPath())
			}
			// 保存成功后立刻按新设置裁一次：用户把「一直留存」改成 30 天时，
			// 不该等下次重启才生效。失败只记日志，不影响保存结果。
			if n, err := s.PruneDurations(st.Settings.HistoryRetentionDays, s.CurTime()); err != nil {
				log.Printf("按新留存设置裁剪历史失败：%v", err)
			} else if n > 0 {
				log.Printf("按新留存设置裁剪历史：删除 %d 条", n)
			}
		})
		// restartRequired：监听地址（lanAccess/lanPort/servicePort）在启动时定，改完得重启；
		// 没变就不吓唬用户（前端每次都回传整份设置，比较值而不是传没传）。
		restartRequired := st.Settings.LANAccess != oldLANAccess ||
			st.Settings.LANPort != oldLANPort ||
			st.Settings.ServicePort != oldServicePort
		return http.StatusOK, map[string]any{
			"ok": true,
			// T36：与 /api/state 用同一个脱敏函数 —— 读回不含 notifyWechatURL，
			// 只有 notifyWechatConfigured / notifyWechatHint。客户端不能拿读回值做 diff。
			"settings":        core.RedactSettings(st.Settings),
			"restartRequired": restartRequired,
		}
	})
}

// ---------- 设置变更审计（T33）----------

// settingsDiff 按字段比较新旧设置，返回真正变化的字段及旧值/新值。
//
// 用反射遍历结构体字段而不是在 15 处 apply 后手记：以后加设置字段审计自动覆盖，
// 也不会漏掉某个字段。from/to 保留原始类型（指针字段的 nil 会序列化成 null）。
func settingsDiff(old, next core.Settings) []map[string]any {
	ov, nv := reflect.ValueOf(old), reflect.ValueOf(next)
	t := ov.Type()
	changes := make([]map[string]any, 0, 4)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" { // 未导出字段不参与
			continue
		}
		a, b := ov.Field(i), nv.Field(i)
		if reflect.DeepEqual(a.Interface(), b.Interface()) {
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			name = f.Name
		}
		// T36：敏感字段只记「变了」，不写 from/to（events 会进 /api/audit 与导出 zip，
		// 写原值等于把 Server酱 key 泄漏到审计里）。集合见 core.SensitiveSettingFields。
		if core.IsSensitiveSettingField(name) {
			changes = append(changes, map[string]any{
				"field":   name,
				"secret":  true,
				"changed": true,
			})
			continue
		}
		changes = append(changes, map[string]any{
			"field": name,
			"from":  a.Interface(),
			"to":    b.Interface(),
		})
	}
	return changes
}

// recordSettingsEvent 写一条 settings_updated 审计事件（detail 是 JSON）。
func (s *Server) recordSettingsEvent(r *http.Request, changes []map[string]any) {
	callerPID, callerProc := s.CallerInfo(r)
	detail, err := json.Marshal(map[string]any{
		"changes":       changes,
		"source":        actorOfRequest(r),
		"callerPid":     callerPID,
		"callerProcess": callerProc,
	})
	if err != nil {
		log.Printf("警告：设置审计事件序列化失败：%v", err)
		return
	}
	if err := s.Store.AppendEvent("settings_updated", actorOfRequest(r), string(detail),
		s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
		log.Printf("警告：设置审计事件写入失败（设置已生效）：%v", err)
	}
}
