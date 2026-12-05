package api

import "testing"

func TestMobileUIPage(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, _ := get(t, s, "/m")
	if code != 200 {
		t.Fatalf("手机端静态页应 200，实际 %d", code)
	}
}
