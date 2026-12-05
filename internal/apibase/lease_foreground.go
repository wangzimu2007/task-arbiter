package apibase

import (
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// leaseForegroundHit 是「某个租约运行期间，真实前台 PID 属于它」的旁路事实。
// 只放内存，不落库；租约 release/强杀时清掉。
type leaseForegroundHit struct {
	Process string
	At      time.Time
}

// 这里按租约 ID 记录；查询/清理都走这两个小方法，不与业务状态锁耦合。
var leaseForegroundMu sync.Mutex
var leaseForegroundHits = map[string]leaseForegroundHit{}

func leaseOwnsForeground(l *core.Lease, rep ForegroundReport) bool {
	if l == nil || rep.PID <= 0 {
		return false
	}
	if l.HolderPID > 0 && l.HolderPID == rep.PID {
		return true
	}
	if l.TargetPID > 0 && l.TargetPID == rep.PID {
		return true
	}
	if l.ProcessReport != nil {
		if l.ProcessReport.Root.PID == rep.PID {
			return true
		}
		for _, c := range l.ProcessReport.Children {
			if c.PID == rep.PID {
				return true
			}
		}
	}
	return false
}

// noteLeaseForeground 在收到真实前台上报后，检查它是否属于当前活跃租约的进程树。
// 只有属于租约的 PID 才记账；用户自己切到浏览器/桌面不会被误算成任务占前台。
func (s *Server) noteLeaseForeground(rep ForegroundReport) {
	if s == nil || s.Store == nil || rep.PID <= 0 {
		return
	}
	st, err := s.Store.Load()
	if err != nil || st == nil {
		return
	}
	now := time.Now()
	proc := strings.TrimSpace(rep.Process)
	leaseForegroundMu.Lock()
	defer leaseForegroundMu.Unlock()
	for i := range st.Leases {
		l := &st.Leases[i]
		if leaseOwnsForeground(l, rep) {
			leaseForegroundHits[l.ID] = leaseForegroundHit{Process: proc, At: now}
		}
	}
}

// LeaseForeground 返回该租约期间是否观察到属于它的真实前台，以及进程名。
// 没有记录返回 (false, "")；调用方应在 release 前读取、随后 Forget。
func (s *Server) LeaseForeground(leaseID string) (bool, string) {
	leaseForegroundMu.Lock()
	defer leaseForegroundMu.Unlock()
	h, ok := leaseForegroundHits[leaseID]
	if !ok {
		return false, ""
	}
	return true, h.Process
}

// ForgetLeaseForeground 在租约结束时清理旁路记录，避免 ID 复用/内存增长。
func (s *Server) ForgetLeaseForeground(leaseID string) {
	leaseForegroundMu.Lock()
	delete(leaseForegroundHits, leaseID)
	leaseForegroundMu.Unlock()
}
