package apibase

// 服务端代发微信推送（T36 补；T42 起成为「渠道框架」的兼容入口）。
//
// 为什么放在 apibase：它和局域网令牌/reveal 一样是「本机敏感动作」，门禁
// （loopback + 桌面身份）与限流应该跟访问控制住在同一层，路由只登记一条。
//
// T42 语义：
//   - 存在已启用的 serverchan 渠道 → 走渠道框架发送（渠道免打扰/级别同样生效）；
//   - 没有任何 serverchan 渠道 → 回退 legacy settings.notifyWechatURL（T36 行为不变）。
//     两者都没配置时才返回 skipped「未配置微信推送 URL」。
//
// 安全约定：
//   - 不新增任何「回读 URL」的接口；URL 只存在于服务端文件/DB；
//   - 所有响应与日志都不含 URL / 密钥（provider 的错误文本已脱敏）；
//   - 每分钟最多 6 条（本机脚本狂刷也不至于把用户微信打爆）。

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/notifylog"
)

// notifyWechatMaxPerMinute 是单实例每分钟最多代发条数（滑动窗口）。
const notifyWechatMaxPerMinute = 6

// notifyWechatRequest 是 POST /api/notify/wechat 的请求体。
//
// 字段名沿用 Server酱 v3 的契约（title / desp），桌面端旧实现也是这个形状。
type notifyWechatRequest struct {
	Title string `json:"title"`
	Desp  string `json:"desp"`
}

// ServeNotifyWechat 处理 POST /api/notify/wechat：服务端读渠道/legacy URL 发送。
//
// 门禁：仅 loopback + 桌面身份头（中间件还会校验 capability 与进程身份）。
//
// 响应语义（与桌面端旧 WechatPush 保持一致，前端不用改解析）：
//
//	200 {"ok":true}                           已发送
//	200 {"ok":false,"skipped":true,"reason"}  未配置 / 免打扰，未发
//	403 {"error":"desktop_required"}           非桌面身份
//	429 {"ok":false,"error":"..."}             超过每分钟限流
//	502 {"ok":false,"error":"..."}             发送失败（错误不含 URL/密钥）
func (s *Server) ServeNotifyWechat(w http.ResponseWriter, r *http.Request) {
	if !IsLoopback(r.RemoteAddr) {
		WriteJSON(w, http.StatusForbidden, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !strings.EqualFold(r.Header.Get(HeaderClient), ClientDesktop) {
		WriteJSON(w, http.StatusForbidden, map[string]any{
			"error": "desktop_required",
			"hint":  "微信推送只能由桌面端发起（本机 + X-Arbiter-Client: desktop）",
		})
		return
	}
	// P0：串行化发送+去重窗口，防止并发重复推送。
	s.notifySendMu.Lock()
	defer s.notifySendMu.Unlock()
	var req notifyWechatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		WriteJSON(w, http.StatusBadRequest,
			ErrBody("invalid_json", `请求体必须是 {"title":"...","desp":"..."}`))
		return
	}
	started := time.Now()
	callerPID, callerProc := s.CallerInfo(r)
	dedupeKey := notifyDedupeKey(req.Title, req.Desp)
	cw := &captureResponseWriter{ResponseWriter: w}
	w = cw
	// 无论从哪个分支返回，都统一按响应状态记录一条投递事实（P0）。
	defer func() {
		rec := notifylog.Record{
			Source: "wechat_compat", Title: req.Title,
			BodyHash: notifylog.HashBody(req.Title, req.Desp), BodyLen: len([]rune(req.Desp)),
			CallerPID: callerPID, CallerProcess: callerProc,
			Status: inferNotifyStatus(cw), Channel: "serverchan-compat",
			LatencyMS: time.Since(started).Milliseconds(),
		}
		if rec.Status == "sent" {
			s.markNotifySent(dedupeKey, s.CurTime())
		}
		s.RecordNotification(r, rec)
	}()
	if s.notifyDuplicate(dedupeKey, s.CurTime()) {
		WriteJSON(w, http.StatusOK, map[string]any{"ok": false, "skipped": true, "reason": "重复通知，已折叠"})
		return
	}
	now := s.CurTime()
	if s.Store == nil {
		WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "数据库未就绪"})
		return
	}
	settings, err := s.Store.Settings()
	if err != nil {
		log.Printf("微信推送：读取通知设置失败：%v", err)
		WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "读取通知设置失败"})
		return
	}
	// P3：服务端也尊重通知总开关（与前端/桌面 toast 规则一致）。
	// nil = 没设置过（默认开）；显式 false = 用户关掉 → 跳过，不发送。
	if settings.NotifyEnabled != nil && !*settings.NotifyEnabled {
		WriteJSON(w, http.StatusOK, map[string]any{
			"ok": false, "skipped": true, "reason": "通知总开关已关闭，未推送",
		})
		return
	}
	quiet := notify.InQuietHours(settings.QuietFrom, settings.QuietTo, now)
	mgr := s.notifyManager()
	channels, err := mgr.ServerChanChannels()
	if err != nil {
		log.Printf("微信推送：读取通知渠道失败：%v", err)
		WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "error": "读取通知渠道失败",
		})
		return
	}
	if len(channels) == 0 {
		// 兼容路径：没有任何 serverchan 渠道时按 legacy URL 发送（T36 行为）。
		rawURL := strings.TrimSpace(settings.NotifyWechatURL)
		if rawURL == "" {
			WriteJSON(w, http.StatusOK, map[string]any{
				"ok": false, "skipped": true, "reason": "未配置微信推送 URL",
			})
			return
		}
		if quiet {
			WriteJSON(w, http.StatusOK, map[string]any{
				"ok": false, "skipped": true, "reason": "免打扰时段，未推送",
			})
			return
		}
		if !s.notifyWechatAllowed(now) {
			WriteJSON(w, http.StatusTooManyRequests, map[string]any{
				"ok":    false,
				"error": "微信推送过于频繁（每分钟最多 6 条），请稍后再试",
			})
			return
		}
		if err := notify.SendWechat(s.WechatHTTPClient, rawURL, req.Title, req.Desp); err != nil {
			log.Printf("微信推送失败：%v", err)
			WriteJSON(w, http.StatusBadGateway, map[string]any{
				"ok": false, "error": "微信推送失败：" + err.Error(),
			})
			return
		}
		s.recordNotifyWechat(now)
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	// 渠道路径：先按全局免打扰、渠道免打扰、渠道最低级别筛出可发的渠道。
	if quiet {
		WriteJSON(w, http.StatusOK, map[string]any{
			"ok": false, "skipped": true, "reason": "免打扰时段，未推送",
		})
		return
	}
	msg := notify.Message{
		Severity: notify.SeverityInfo,
		Title:    req.Title,
		Body:     req.Desp,
		Event:    "wechat_compat",
	}
	eligible := make([]notify.Channel, 0, len(channels))
	for _, ch := range channels {
		if notify.SeverityRank(notify.SeverityInfo) < notify.SeverityRank(notify.NormalizeSeverity(ch.MinSeverity)) {
			continue
		}
		if ch.QuietHours.Active(now) {
			continue
		}
		eligible = append(eligible, ch)
	}
	if len(eligible) == 0 {
		WriteJSON(w, http.StatusOK, map[string]any{
			"ok": false, "skipped": true, "reason": "没有匹配当前级别的微信渠道（免打扰或最低级别限制）",
		})
		return
	}
	if !s.notifyWechatAllowed(now) {
		WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"ok":    false,
			"error": "微信推送过于频繁（每分钟最多 6 条），请稍后再试",
		})
		return
	}
	// 单次兼容请求最多 8 秒：桌面端 HTTP 超时 12s，不能因为重试把桌面拖到假超时。
	ctx, cancel := context.WithTimeout(r.Context(), notify.SendTimeout)
	defer cancel()
	lastErr := ""
	for _, ch := range eligible {
		delivery := mgr.SendChannel(ctx, ch, msg)
		if delivery.Status == notify.DeliverySent {
			s.recordNotifyWechat(now)
			WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		lastErr = delivery.LastError
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == "" {
		lastErr = "渠道发送失败"
	}
	log.Printf("微信推送失败（渠道框架）：%s", lastErr)
	WriteJSON(w, http.StatusBadGateway, map[string]any{
		"ok": false, "error": "微信推送失败：" + lastErr,
	})
}

// notifyWechatAllowed 判断滑动窗口内是否还有配额（只读，不占额度）。
//
// P3 口径：限流只对「真正尝试发送」计数——未配置/免打扰/总开关关闭不烧额度，
// 发送失败也不记账（见 recordNotifyWechat 只在成功后调用）。
func (s *Server) notifyWechatAllowed(now time.Time) bool {
	s.wechatMu.Lock()
	defer s.wechatMu.Unlock()
	s.pruneNotifyWechatLocked(now)
	return len(s.wechatTimes) < notifyWechatMaxPerMinute
}

// recordNotifyWechat 记录一次**成功发送**（滑动窗口内最多 N 条）。
func (s *Server) recordNotifyWechat(now time.Time) {
	s.wechatMu.Lock()
	defer s.wechatMu.Unlock()
	s.pruneNotifyWechatLocked(now)
	s.wechatTimes = append(s.wechatTimes, now)
}

// pruneNotifyWechatLocked 丢掉窗口外的旧记录（调用方已持 wechatMu）。
func (s *Server) pruneNotifyWechatLocked(now time.Time) {
	cut := now.Add(-time.Minute)
	kept := s.wechatTimes[:0]
	for _, at := range s.wechatTimes {
		if at.After(cut) {
			kept = append(kept, at)
		}
	}
	s.wechatTimes = kept
}
