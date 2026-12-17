//go:build windows

package adapters

import "testing"

// R3-V2 B2 / R2-11：32 位输入计时回绕与边界。
func TestIdleSecFromTicks_WrapAndBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		now     uint64
		last    uint32
		wantSec int64
	}{
		// R2-11 指定样例：now=2^32+5000ms、last=4000ms（理论 1 秒）；旧 uint64 相减会得 4,294,968s。
		{"wrap_1s", 1<<32 + 5000, 4000, 1},
		{"normal_6s", 10000, 4000, 6},
		{"idle_299", 303000, 4000, 299},
		{"idle_300", 304000, 4000, 300},
		{"wrap_after_49d_normal", 1<<32 + 304000, 4000, 300},
		{"now_before_last_conservative", 4000, 5000, 0},
		{"implausible_over_24d_conservative", 0x80000001, 0, 0},
	}
	for _, tc := range cases {
		if got := idleSecFromTicks(tc.now, tc.last); got != tc.wantSec {
			t.Errorf("%s: idleSecFromTicks(%d, %d) = %d, want %d", tc.name, tc.now, tc.last, got, tc.wantSec)
		}
	}
}
