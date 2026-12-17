package api

import "testing"

func TestP95IndexNearestRank(t *testing.T) {
	for n, want := range map[int]int{0: 0, 1: 0, 10: 9, 20: 18, 19: 18, 100: 94} {
		if got := p95Index(n); got != want {
			t.Errorf("p95Index(%d)=%d，want %d", n, got, want)
		}
	}
}
