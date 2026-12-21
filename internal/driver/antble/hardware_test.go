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

// TestHardwareRead talks to a real ANT BMS over BlueZ. Run manually with the
// desktop/phone BMS app disconnected and VITAWATT_HARDWARE_BLE_ADDRESS set to
// the device address:
//
//	VITAWATT_HARDWARE_BLE_ADDRESS=00:00:5E:00:53:01 go test -tags hardware ./internal/driver/antble -run TestHardwareRead -v
func TestHardwareRead(t *testing.T) {
	address := os.Getenv("VITAWATT_HARDWARE_BLE_ADDRESS")
	if address == "" {
		t.Skip("set VITAWATT_HARDWARE_BLE_ADDRESS to run against a real ANT BMS")
	}
	backend, err := NewBlueZ()
	if err != nil {
		t.Skipf("system D-Bus unavailable: %v", err)
	}
	reg := driver.NewRegistry()
	Register(reg, backend)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var values map[metric.ID]float64
	for attempt := 1; attempt <= 2; attempt++ {
		d, _, err := reg.Open(ctx, driver.Config{
			ID: "ref-bms", Name: "Reference ANT BMS", Driver: "ant-ble",
			Params: map[string]string{"address": address, "timeout_seconds": "8"},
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
	if _, ok := values[metric.CellVoltage(1)]; !ok {
		t.Error("no cell voltages reported")
	}
	if _, ok := values[metric.BMSCurrent]; !ok {
		t.Error("no current reported")
	}
	t.Logf("reference BMS: SOC %.0f%% voltage %.2f V current %.1f A cells %v", soc, volt, values[metric.BMSCurrent], len(values)-14)
}
