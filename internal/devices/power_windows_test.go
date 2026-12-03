//go:build windows

package devices

import "testing"

func TestParsePowerStatus(t *testing.T) {
	cases := []struct {
		name     string
		st       systemPowerStatus
		ac       bool
		acKnown  bool
		present  bool
		pct      int
		charging bool
	}{
		{"laptop on AC, full, charging", systemPowerStatus{ACLineStatus: 1, BatteryFlag: 0x08, BatteryLifePercent: 79}, true, true, true, 79, true},
		{"laptop on battery, high", systemPowerStatus{ACLineStatus: 0, BatteryFlag: 0x01, BatteryLifePercent: 55}, false, true, true, 55, false},
		{"desktop no battery on AC", systemPowerStatus{ACLineStatus: 1, BatteryFlag: batteryFlagNoBattery, BatteryLifePercent: batteryPercentUnknown}, true, true, false, 0, false},
		{"AC unknown", systemPowerStatus{ACLineStatus: 255, BatteryFlag: batteryFlagUnknown, BatteryLifePercent: batteryPercentUnknown}, false, false, false, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := parsePowerStatus(c.st)
			if !p.Available || p.ACLine != c.ac || p.ACKnown != c.acKnown || p.BatteryPresent != c.present {
				t.Fatalf("power=%+v want ac=%v acKnown=%v present=%v", p, c.ac, c.acKnown, c.present)
			}
			if c.pct > 0 {
				if p.BatteryPercent == nil || *p.BatteryPercent != c.pct {
					t.Fatalf("batteryPercent=%v want %d", p.BatteryPercent, c.pct)
				}
			} else if p.BatteryPercent != nil {
				t.Fatalf("batteryPercent 应为 nil，实际 %v", *p.BatteryPercent)
			}
			if p.BatteryCharging != c.charging {
				t.Fatalf("charging=%v want %v", p.BatteryCharging, c.charging)
			}
		})
	}
}
