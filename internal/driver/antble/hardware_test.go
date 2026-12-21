//go:build hardware

package antble

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
)

func hardwareAddress(t *testing.T) string {
	t.Helper()
	address := os.Getenv("VITAWATT_HARDWARE_BLE_ADDRESS")
	if address == "" {
		t.Skip("set VITAWATT_HARDWARE_BLE_ADDRESS to run against a real ANT BMS")
	}
	return address
}

func countCells(values map[metric.ID]float64) int {
	n := 0
	for i := 1; i <= maxCells; i++ {
		if _, ok := values[metric.CellVoltage(i)]; ok {
			n = i
		}
	}
	return n
}

// TestHardwareRead talks to a real ANT BMS over BlueZ. Run manually with
// VITAWATT_HARDWARE_BLE_ADDRESS set to the device address:
//
//	VITAWATT_HARDWARE_BLE_ADDRESS=00:00:5E:00:53:01 go test -tags hardware ./internal/driver/antble -run TestHardwareRead -v
func TestHardwareRead(t *testing.T) {
	address := hardwareAddress(t)
	backend, err := NewBlueZ()
	if err != nil {
		t.Skipf("system D-Bus unavailable: %v", err)
	}
	reg := driver.NewRegistry()
	Register(reg, backend)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var values map[metric.ID]float64
	for attempt := 1; attempt <= 2; attempt++ {
		d, _, err := reg.Open(ctx, driver.Config{
			ID: "ref-bms", Name: "Reference ANT BMS", Driver: "ant-ble",
			Params: map[string]string{"address": address, "timeout_seconds": "10"},
		})
		if err != nil {
			t.Fatalf("open reference BMS (attempt %d): %v", attempt, err)
		}
		values, err = d.Poll(ctx)
		if err != nil {
			_ = d.Close()
			t.Fatalf("read reference BMS (attempt %d): %v", attempt, err)
		}
		if err := d.Close(); err != nil {
			t.Fatalf("close reference BMS (attempt %d): %v", attempt, err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	soc, ok := values[metric.BMSSOC]
	if !ok || soc < 0 || soc > 100 {
		t.Fatalf("SOC = %v (present %v)", soc, ok)
	}
	volt, ok := values[metric.BMSVoltage]
	if !ok || volt < 10 || volt > 60 {
		t.Errorf("pack voltage = %v (present %v)", volt, ok)
	}
	current, ok := values[metric.BMSCurrent]
	if !ok || current < -500 || current > 500 {
		t.Errorf("current = %v (present %v)", current, ok)
	}
	cells := countCells(values)
	if cells == 0 {
		t.Error("no cell voltages reported")
	}
	packTemp1, ok1 := values[metric.BMSTempPack1]
	packTemp2, ok2 := values[metric.BMSTempPack2]
	mosfetTemp, ok3 := values[metric.BMSTempMOSFET]
	if !ok1 || !ok2 || !ok3 {
		t.Errorf("missing temperatures: pack1=%v pack2=%v mosfet=%v", ok1, ok2, ok3)
	}
	for _, temp := range []float64{packTemp1, packTemp2, mosfetTemp} {
		if temp < -30 || temp > 100 {
			t.Errorf("implausible temperature %.0f C", temp)
		}
	}
	for i := 1; i <= cells; i++ {
		cell := values[metric.CellVoltage(i)]
		if cell < 1.5 || cell > 4.5 {
			t.Errorf("cell %d voltage %v V is implausible", i, cell)
		}
	}
	t.Logf("reference BMS: SOC %.0f%% voltage %.2f V current %.1f A power %.0f W cells %d (%.3f-%.3f V) temps %.0f/%.0f/%.0f C",
		soc, volt, current, values[metric.BMSPower], cells,
		values[metric.BMSCellMin], values[metric.BMSCellMax],
		packTemp1, packTemp2, mosfetTemp)
}

// TestHardwareReuseExistingConnection verifies that a second driver reuses a
// BlueZ connection another client opened and that closing it leaves the link
// up for the owner.
func TestHardwareReuseExistingConnection(t *testing.T) {
	address := hardwareAddress(t)
	backend, err := NewBlueZ()
	if err != nil {
		t.Skipf("system D-Bus unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	owner, err := NewDriver(ctx, backend, address, 10*time.Second)
	if err != nil {
		t.Fatalf("open owner connection: %v", err)
	}
	defer func() { _ = owner.Close() }()
	if _, err := owner.Poll(ctx); err != nil {
		t.Fatalf("owner poll: %v", err)
	}
	reuser, err := NewDriver(ctx, backend, address, 10*time.Second)
	if err != nil {
		t.Fatalf("a second client must reuse the connected BlueZ device: %v", err)
	}
	if _, err := reuser.Poll(ctx); err != nil {
		_ = reuser.Close()
		t.Fatalf("reuser poll: %v", err)
	}
	if err := reuser.Close(); err != nil {
		t.Fatalf("close reuser: %v", err)
	}
	if _, err := owner.Poll(ctx); err != nil {
		t.Fatalf("owner poll after reuser closed: %v", err)
	}
}
