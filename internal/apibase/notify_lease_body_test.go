package apibase

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// M1/M2：租约通知正文必须区分“未知按占用”与“确认存活”，且不能承诺宽限期后必释放。
// 覆盖 holder-only、holder+root、root-only（holder=0）三种输入。
func TestLeaseTransitionBodies(t *testing.T) {
	cases := []struct {
		name  string
		lease core.Lease
	}{
		{"holder_only", core.Lease{ID: "l1", TaskID: "t1", Title: "任务一", HolderPID: 1234}},
		{"holder_and_root", core.Lease{ID: "l2", TaskID: "t2", Title: "任务二", HolderPID: 1234,
			ProcessReport: &core.ProcessReport{Root: core.ProcessRef{PID: 5678}}}},
		{"root_only", core.Lease{ID: "l3", TaskID: "t3", Title: "任务三",
			ProcessReport: &core.ProcessReport{Root: core.ProcessRef{PID: 5678}}}},
	}
	overrunMust := []string{"宽限期已结束", "尚未确认相关进程均已退出", "租约仍占用资源", "达到超期上限后将回收租约", "不会终止进程"}
	expiredMust := []string{"已到期", "当前仍占用资源", "宽限期结束后仍可能保留租约"}
	for _, tc := range cases {
		over := leaseOverrunBody(tc.lease)
		for _, kw := range overrunMust {
			if !strings.Contains(over, kw) {
				t.Errorf("%s overrun 正文缺 %q：%s", tc.name, kw, over)
			}
		}
		// 不能把“查询未知/按占用保留”断言为“仍在运行”。
		if strings.Contains(over, "仍在运行") || strings.Contains(over, "仍在运行；") {
			t.Errorf("%s overrun 正文不应断言仍在运行：%s", tc.name, over)
		}
		exp := leaseExpiredBody(tc.lease)
		for _, kw := range expiredMust {
			if !strings.Contains(exp, kw) {
				t.Errorf("%s expired 正文缺 %q：%s", tc.name, kw, exp)
			}
		}
		if strings.Contains(exp, "自动回收") || strings.Contains(exp, "会自动回收") {
			t.Errorf("%s expired 正文不应承诺自动回收：%s", tc.name, exp)
		}
	}
}
