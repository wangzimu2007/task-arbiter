package core

import "testing"

func TestNetworkWeightForTask(t *testing.T) {
	cases := []struct {
		name string
		task Task
		want float64
	}{
		{"no-network", Task{Resources: map[string]int{"cpu": 1}}, 0},
		{"short-content", Task{DurationMin: 10, Resources: map[string]int{"network": 1, "cpu": 1}}, NetworkLightWeight},
		{"short-signin", Task{DurationMin: 5, Kind: "signin", Resources: map[string]int{"network": 1}}, NetworkLightWeight},
		{"long", Task{DurationMin: 52, Resources: map[string]int{"network": 1}}, NetworkHeavyWeight},
		{"game", Task{DurationMin: 5, Kind: "game", Resources: map[string]int{"network": 1}}, NetworkHeavyWeight},
		{"foreground", Task{DurationMin: 5, Resources: map[string]int{"network": 1, "foreground": 1}}, NetworkHeavyWeight},
	}
	for _, c := range cases {
		if got := NetworkWeightForTask(&c.task); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestNetworkUsedLegacy(t *testing.T) {
	leases := []Lease{
		{Resources: map[string]int{"network": 1}},                      // 老租约 -> 0.9
		{Resources: map[string]int{"network": 1}, NetworkWeight: 0.01}, // 轻
		{Resources: map[string]int{"cpu": 1}},
	}
	if got := NetworkUsed(leases); got != NetworkHeavyWeight+NetworkLightWeight {
		t.Fatalf("NetworkUsed=%v", got)
	}
}
