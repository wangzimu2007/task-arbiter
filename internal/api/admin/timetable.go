package admin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/timetable"
)

// 课表导入（TIMETABLE-IMPORT）：把 CSV/TSV/JSON/ICS/XLSX 解析成课表块并追加。
//
// 与 /api/calendar 的关系：**只增不改**。导入的块与手工建的块同构
// （Policy=free、Source=import、cal- 前缀 id），已有块一个字节都不动。
// 解析规则、坏行跳过语义与逐行错误文案都在 internal/timetable，本文件只做 HTTP 外壳。

// maxImportBytes 是单次导入文件的上限（base64 解码后的字节数）。
const maxImportBytes = 5 << 20 // 5MB

// maxImportBodyBytes 是请求体上限：5MB 文件 base64 后约 6.9MB，留一点余量。
const maxImportBodyBytes = 8 << 20 // 8MB

// importTimetableReq 是 POST /api/timetable/import 的请求体。
type importTimetableReq struct {
	Filename      string `json:"filename"`
	ContentBase64 string `json:"contentBase64"`
}

// handleTimetableImport 导入课表：解析成功即追加到 st.Timetable.Blocks，返回逐行结果。
func (s *Server) handleTimetableImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxImportBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_json", "读请求体失败"))
		return
	}
	if len(raw) > maxImportBodyBytes {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			fmt.Sprintf("请求体不能超过 %d MB", maxImportBodyBytes>>20)))
		return
	}
	var req importTimetableReq
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_json", err.Error()))
			return
		}
	}
	if strings.TrimSpace(req.Filename) == "" {
		// 文件名决定格式判断；没有文件名时仍可按内容嗅探，所以只要求不为空串占位
		req.Filename = "课表"
	}

	content, err := decodeBase64(req.ContentBase64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "contentBase64 不是合法的 base64"))
		return
	}
	if len(bytes.TrimSpace(content)) == 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "文件是空的"))
		return
	}
	if len(content) > maxImportBytes {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			fmt.Sprintf("文件不能超过 %d MB", maxImportBytes>>20)))
		return
	}

	blocks, rowErrs, err := timetable.Parse(req.Filename, content)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
		return
	}
	if len(blocks) == 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "没有解析出任何课表块"))
		return
	}

	var added []map[string]any
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		used := make(map[string]bool, len(st.Timetable.Blocks)+len(blocks))
		for _, b := range st.Timetable.Blocks {
			used[b.ID] = true
		}
		for i := range blocks {
			b := blocks[i]
			b.ID = newTimetableBlockID(used)
			used[b.ID] = true
			blocks[i] = b
			added = append(added, timetableBlockOut(b))
		}
		st.Timetable.Blocks = insertBeforeBusy(st.Timetable.Blocks, blocks)
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{
			"ok":       true,
			"imported": len(added),
			"skipped":  len(rowErrs),
			"errors":   rowErrs, // JSON 空切片是 []，不是 null
			"blocks":   added,
		}
	})
}

// decodeBase64 解 contentBase64：标准带 padding 优先，退一步容忍无 padding。
func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// newTimetableBlockID 生成课表块 id：沿用手工建块的 "cal-" + 8 位随机 hex，
// 只为避开已用 id（随机 id 撞一次的概率极低，但课表是长期数据，值得防）。
func newTimetableBlockID(used map[string]bool) string {
	for {
		id := "cal-" + core.NewID(8)
		if !used[id] {
			return id
		}
	}
}

// insertBeforeBusy 把导入块插到第一个保留段（busy）之前。
//
// 只决定导入块显示/兼容数组里的位置，**不影响裁决**：core.PolicyAt 已改为显式规则
// （priority → 窄块 → busy → 晚开始，见 docs/TIMETABLE-POLICY.md），与数组顺序无关。
// 保持"课表在前"只是为了让 /api/state 的 calendar 与旧版界面顺序一致。
func insertBeforeBusy(existing, add []core.Block) []core.Block {
	at := len(existing)
	for i, b := range existing {
		if b.Policy == core.PolicyBusy {
			at = i
			break
		}
	}
	out := make([]core.Block, 0, len(existing)+len(add))
	out = append(out, existing[:at]...)
	out = append(out, add...)
	out = append(out, existing[at:]...)
	return out
}

// timetableBlockOut 是导入响应里的块形状（够前端显示，不多带内部字段）。
func timetableBlockOut(b core.Block) map[string]any {
	out := map[string]any{
		"id":    b.ID,
		"label": b.Label,
		"days":  b.Days,
		"start": b.Start,
		"end":   b.End,
	}
	if !b.Weeks.IsEmpty() {
		out["weeks"] = b.Weeks
	}
	if b.Color != "" {
		out["color"] = b.Color
	}
	return out
}

// handleTimetableTemplate 下载导入模板：GET /api/timetable/template?format=csv|xlsx。
//
// csv 直接回 CSV（带 BOM）；xlsx 回真正的 xlsx。万一 xlsx 生成失败（运行时异常），
// 降级成 CSV 并带 X-Fallback: csv，而不是让用户拿到 500。
func (s *Server) handleTimetableTemplate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}

	format := strings.TrimSpace(r.URL.Query().Get("format"))
	file, err := timetable.Template(format)
	if err != nil && !strings.EqualFold(format, "xlsx") {
		// 不支持的格式（例如 format=pdf）：明确 400，不静默给 CSV
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
		return
	}

	fallback := false
	if err != nil {
		// 走到这里说明 format=xlsx 但生成失败 → 降级 CSV
		csvFile, csvErr := timetable.Template("csv")
		if csvErr != nil {
			writeJSON(w, http.StatusInternalServerError, errBody("internal_error", csvErr.Error()))
			return
		}
		file, fallback = csvFile, true
	}

	w.Header().Set("Content-Type", file.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", file.Filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(file.Data)))
	w.Header().Set("Cache-Control", "no-store")
	if fallback {
		w.Header().Set("X-Fallback", "csv")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(file.Data)
}
