package admin

// 审计日志查询（T33）：GET /api/audit。
//
// 数据源是 events 表（查询逻辑在 store.Events）；本文件只做 HTTP 形状与参数校验。
// 只读端点：只接受 GET/HEAD。只读档（默认档）下 AccessMiddleware 只拦写请求，
// 所以 GET 天然放行，不需要加入任何白名单。
//
// 参数：
//   - limit：默认 50，允许 1..500；
//   - offset：默认 0，允许 >=0；
//   - kind：可选；以 "*" 结尾按前缀匹配（如 "backup*"），其它按精确匹配；
//   - actor：可选，精确匹配（api / desktop / ...，本机标识，见 docs/AUDIT-LOG.md）；
//   - since：可选，RFC3339（如 2026-12-02T00:00:00+08:00）；按本地墙上时间换算后比较。
//
// 返回 {"items":[{id,kind,actor,detail,at}...],"total":N,"limit":N,"offset":N}，新的在前。
// 参数非法一律 400 invalid_param（不静默夹取，否则客户端会以为分页/过滤生效了）。

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	auditDefaultLimit = 50
	auditMaxLimit     = 500
)

// actorOfRequest 标记审计事件是谁触发的：桌面端（X-Arbiter-Client: desktop）→ "desktop"，
// 其它本机 HTTP 客户端（AI 代理 / 脚本）→ "api"。
//
// 不是账号体系，只是本机标识 —— 见 docs/AUDIT-LOG.md 的隐私说明。
func actorOfRequest(r *http.Request) string {
	if r != nil && strings.EqualFold(r.Header.Get(apibase.HeaderClient), apibase.ClientDesktop) {
		return "desktop"
	}
	return "api"
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	q := r.URL.Query()

	limit := auditDefaultLimit
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > auditMaxLimit {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "limit 必须是 1..500 的整数"))
			return
		}
		limit = n
	}
	offset := 0
	if v := strings.TrimSpace(q.Get("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "offset 必须是非负整数"))
			return
		}
		offset = n
	}
	kind := strings.TrimSpace(q.Get("kind"))
	actor := strings.TrimSpace(q.Get("actor"))
	since := ""
	if v := strings.TrimSpace(q.Get("since")); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
				"since 必须是 RFC3339 时间（如 2026-12-02T00:00:00+08:00）"))
			return
		}
		// 事件时间统一存本地墙上时间（"2006-01-02T15:04:05"），这里把 since 换算成
		// 同一格式，字符串比较即时间比较（events 量小，不需要额外索引）。
		since = t.Local().Format("2006-01-02T15:04:05")
	}

	items, total, err := s.Store.Events(limit, offset, kind, actor, since)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("io_error", err.Error()))
		return
	}
	// T36：历史事件里可能还留着敏感字段原值（旧版 settingsDiff 写过 from/to）。
	// 读侧统一做防御性脱敏（新事件本来就只有 {field,secret,changed}）；
	// 导出 zip 的 events.json 走同一个 core.RedactAuditDetail。
	secrets := []string{}
	if st, serr := s.Store.Settings(); serr == nil {
		secrets = append(secrets, st.NotifyWechatURL)
	}
	for i := range items {
		items[i].Detail = core.RedactAuditDetail(items[i].Detail, secrets...)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  apibase.OrEmpty(items),
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}
