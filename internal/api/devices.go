package api

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// GET /api/devices —— 返回设备事实快照（与 /api/state.devices 同一份）。
//
// T48 新增的只读端点，v1 没有；只增不改。
//
// 语义：
//   - 结构见 docs/DEVICES.md：gpus[] / disks[] / power / network / session /
//     virtualization / security / audio / warnings[]；
//   - 每个分类带 available/known 标记，拿不到就是「不可用」，不伪造 0；
//   - 这个端点本身不参与准入；但 T49 起「多卡 / 只有核显」的机器会让同一份 GPU
//     列表参与按卡准入（见 docs/GPU-CARDS.md），单卡/无设备事实时判定不变；
//   - 非 Windows 返回空结构（ok=false），不 panic。
//
// 错误：405 method_not_allowed（只支持 GET）。
func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	apibase.WriteJSON(w, http.StatusOK, s.DeviceSnapshot())
}
