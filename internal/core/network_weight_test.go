package core

import "testing"

func TestNetworkClassForTask(t *testing.T) {
	cases := []struct {
		name string
		task Task
		want string
	}{
		{"no-network", Task{Resources: map[string]int{"cpu": 1}}, ""},
		{"short-content", Task{DurationMin: 10, Resources: map[string]int{"network": 1, "cpu": 1}}, NetworkClassLight},
		{"short-signin", Task{DurationMin: 5, Kind: "signin", Resources: map[string]int{"network": 1}}, NetworkClassLight},
		{"normal", Task{DurationMin: 52, Resources: map[string]int{"network": 1}}, NetworkClassNormal},
		{"long", Task{DurationMin: 120, Resources: map[string]int{"network": 1}}, NetworkClassStream},
		{"game", Task{DurationMin: 5, Kind: "game", Resources: map[string]int{"network": 1}}, NetworkClassStream},
		{"foreground", Task{DurationMin: 5, Resources: map[string]int{"network": 1, "foreground": 1}}, NetworkClassStream},
		{"explicit", Task{DurationMin: 5, NetworkClass: "bulk", Resources: map[string]int{"network": 1}}, NetworkClassBulk},
	}
	for _, c := range cases {
		if got := NetworkClassForTask(&c.task); got != c.want {
			t.Fatalf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestNetworkWeights(t *testing.T) {
	cases := map[string]float64{
		NetworkClassStream: NetworkWeightStream,
		NetworkClassBulk:   NetworkWeightBulk,
		NetworkClassNormal: NetworkWeightNormal,
		NetworkClassLight:  NetworkWeightLight,
		"":                 0,
	}
	for class, want := range cases {
		if got := NetworkWeightForClass(class); got != want {
			t.Fatalf("%q: got %v want %v", class, got, want)
		}
	}
}

func TestNetworkUsedLegacy(t *testing.T) {
	leases := []Lease{
		{Resources: map[string]int{"network": 1}},                      // 老租约 -> stream
		{Resources: map[string]int{"network": 1}, NetworkWeight: 0.01}, // 轻
		{Resources: map[string]int{"network": 1}, NetworkWeight: 0.15}, // normal
		{Resources: map[string]int{"cpu": 1}},
	}
	want := NetworkWeightStream + NetworkWeightLight + NetworkWeightNormal
	if got := NetworkUsed(leases); got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("NetworkUsed=%v want %v", got, want)
	}
	wantRate := float64(DefaultNetworkStreamKBps + DefaultNetworkLightKBps + DefaultNetworkNormalKBps)
	if got := NetworkRateUsedKBps(leases); got != wantRate {
		t.Fatalf("NetworkRateUsedKBps=%v want %v", got, wantRate)
	}
}
