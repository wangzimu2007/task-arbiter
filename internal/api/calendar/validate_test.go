package calendar

import "testing"

// TestValidPriority 钉住 priority 的合法范围：-100..100（含两端）。
func TestValidPriority(t *testing.T) {
	cases := []struct {
		p    int
		want bool
	}{
		{-100, true},
		{-99, true},
		{-1, true},
		{0, true}, // 未设置
		{1, true},
		{99, true},
		{100, true},
		{-101, false},
		{101, false},
		{-1000, false},
		{1000, false},
	}
	for _, c := range cases {
		if got := ValidPriority(c.p); got != c.want {
			t.Errorf("ValidPriority(%d) = %v；期望 %v", c.p, got, c.want)
		}
	}
	// 常量本身也要自洽：范围内外各取一个代表值
	if !ValidPriority(PriorityMin) || !ValidPriority(PriorityMax) {
		t.Errorf("边界值 %d/%d 自身必须合法", PriorityMin, PriorityMax)
	}
	if ValidPriority(PriorityMin-1) || ValidPriority(PriorityMax+1) {
		t.Errorf("边界外一位 %d/%d 必须非法", PriorityMin-1, PriorityMax+1)
	}
}
