package metric

import "testing"

func TestEveryStaticMetricIsUniqueAndDescribed(t *testing.T) {
	seen := map[ID]bool{}
	for _, d := range Defs() {
		if seen[d.ID] {
			t.Errorf("%s is defined twice", d.ID)
		}
		seen[d.ID] = true
		if d.Desc == "" || d.Source == "" {
			t.Errorf("%s needs a description and a source", d.ID)
		}
		got, ok := Lookup(d.ID)
		if !ok || got != d {
			t.Errorf("Lookup(%s) = %+v, %v", d.ID, got, ok)
		}
	}
}

func TestCellVoltageIDs(t *testing.T) {
	if got := CellVoltage(3); got != "bms.cell.3.voltage" {
		t.Errorf("CellVoltage(3) = %q", got)
	}
	for n := 1; n <= 16; n++ {
		got, ok := CellNumber(CellVoltage(n))
		if !ok || got != n {
			t.Errorf("round trip %d = %d, %v", n, got, ok)
		}
		if def, ok := Lookup(CellVoltage(n)); !ok || def.Unit != Volt || def.Source != BMS {
			t.Errorf("Lookup(cell %d) = %+v, %v", n, def, ok)
		}
	}
	for _, bad := range []ID{"bms.cell.0.voltage", "bms.cell.x.voltage", "bms.cell.65.voltage", "bms.cell.3", "grid.voltage"} {
		if _, ok := CellNumber(bad); ok {
			t.Errorf("CellNumber(%q) should be invalid", bad)
		}
	}
	if _, ok := Lookup("nope.nothing"); ok {
		t.Error("unknown metric should not be found")
	}
}

func TestBitmasksAreDistinct(t *testing.T) {
	warns := []int{WarnGridLost, WarnBatteryLow, WarnBatteryHigh, WarnOverTemp, WarnOverload, WarnFanFault, WarnPVHigh, WarnFault}
	alarms := []int{AlarmCellOver, AlarmCellUnder, AlarmPackOver, AlarmPackUnder, AlarmChargeCurrent, AlarmDischargeCurrent, AlarmShortCircuit, AlarmOverTemp, AlarmUnderTemp, AlarmImbalance}
	for name, bits := range map[string][]int{"warnings": warns, "alarms": alarms} {
		var all int
		for _, b := range bits {
			if b == 0 || all&b != 0 {
				t.Errorf("%s has a duplicate or zero bit: %d", name, b)
			}
			all |= b
		}
	}
}
