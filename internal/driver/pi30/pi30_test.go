package pi30

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/driver/simulator/pi30serial"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/pi30frame"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestFramingAndCRC16Vectors(t *testing.T) {
	cases := map[string]uint16{"QPI": 0xBEAC, "QPIGS": 0xB7A9}
	for cmd, want := range cases {
		if got := pi30frame.CRC16([]byte(cmd)); got != want {
			t.Errorf("CRC16(%q) = %04X, want %04X", cmd, got, want)
		}
	}
	frame, err := EncodeCommand("QPI")
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(frame); got != "515049beac0d" {
		t.Errorf("QPI frame = %s, want 515049beac0d", got)
	}
	wire := pi30frame.Response("PI30")
	if got := hex.EncodeToString(wire); got != "28504933309a0b0d" {
		t.Errorf("PI30 response = %s, want 28504933309a0b0d", got)
	}
	if payload, err := pi30frame.DecodeResponse(wire); err != nil || payload != "PI30" {
		t.Errorf("DecodeResponse = %q, %v", payload, err)
	}
}

func TestParseQPIGSDocFixture(t *testing.T) {
	q, err := ParseQPIGS(fixture(t, "qpigs_doc.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if q.GridVoltage != 0 || q.OutputVoltage != 230.0 || q.OutputPower != 119 || q.OutputLoad != 3 {
		t.Errorf("unexpected QPIGS values: %+v", q)
	}
	if q.BatteryVoltage != 57.50 || q.BatteryChargeCurrent != 12 || q.BatterySOC != 100 {
		t.Errorf("unexpected battery values: %+v", q)
	}
	if q.PVVoltage != 103.8 || q.PVCurrent != 14 || q.PVPower != 856 {
		t.Errorf("unexpected PV values: %+v", q)
	}
	if q.StatusFlags != "00110110" {
		t.Errorf("flags = %q", q.StatusFlags)
	}
}

func TestParsersMatchSimulatorFixtures(t *testing.T) {
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	world := simulator.NewWorld(simulator.Options{
		Seed: 1, Clock: clock.NewFake(noon), Location: time.UTC, InitialSOC: 0.6,
	})
	qpigs, ok := world.PI30Response("QPIGS")
	if !ok {
		t.Fatal("simulator did not answer QPIGS")
	}
	q, err := ParseQPIGS(qpigs)
	if err != nil {
		t.Fatal(err)
	}
	sample := world.Sample(noon).Inverter
	checks := []struct {
		name string
		got  float64
		want float64
		tol  float64
	}{
		{"grid voltage", q.GridVoltage, sample[metric.GridVoltage], 0.11},
		{"output voltage", q.OutputVoltage, sample[metric.OutputVoltage], 0.11},
		{"output power", q.OutputPower, sample[metric.OutputPower], 1},
		{"battery voltage", q.BatteryVoltage, sample[metric.InvBattVoltage], 0.11},
		{"battery SOC", q.BatterySOC, sample[metric.InvBattSOC], 1},
		{"PV power", q.PVPower, sample[metric.PVPower], 1},
	}
	for _, c := range checks {
		if d := q.gotDiff(c.got, c.want); d > c.tol {
			t.Errorf("%s: got %.2f want %.2f", c.name, c.got, c.want)
		}
	}

	modePayload, _ := world.PI30Response("QMOD")
	mode, err := ParseQMOD(modePayload)
	if err != nil || mode != sample[metric.InvMode] {
		t.Errorf("QMOD = %q parsed %.0f, want %.0f, err %v", modePayload, mode, sample[metric.InvMode], err)
	}
	ws, err := ParseQPIWS(fixture(t, "qpiws_sim.txt"))
	if err != nil || ws != 0 {
		t.Errorf("empty QPIWS = %d, %v", ws, err)
	}
	world.SetScenario(simulator.ScenarioGridOutage, true)
	world.SetScenario(simulator.ScenarioHighTemp, true)
	wsPayload, _ := world.PI30Response("QPIWS")
	ws, err = ParseQPIWS(wsPayload)
	if err != nil {
		t.Fatal(err)
	}
	if ws&metric.WarnGridLost == 0 || ws&metric.WarnOverTemp == 0 {
		t.Errorf("QPIWS warnings = %d, want grid lost and over temp", ws)
	}
}

func (q QPIGS) gotDiff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}

func TestParseQPIRISimulatorFixture(t *testing.T) {
	s, err := ParseQPIRI(fixture(t, "qpiri_sim.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if s.GridRatingVoltage != 230 || s.OutputRatingActive != 1200 || s.BatteryNominalVoltage != 25.6 {
		t.Errorf("unexpected QPIRI ratings: %+v", s)
	}
	if s.BatteryBulkVoltage != 28.4 || s.BatteryFloatVoltage != 27.2 || s.BatteryType != 2 {
		t.Errorf("unexpected QPIRI battery settings: %+v", s)
	}
	if s.MaxACChargeCurrent != 30 || s.MaxChargeCurrent != 60 || s.OutputSourcePriority != 0 || s.ChargeSourcePriority != 0 {
		t.Errorf("unexpected QPIRI currents/priorities: %+v", s)
	}
}

func TestBrokenResponsesReturnErrorsWithoutPanic(t *testing.T) {
	for _, payload := range []string{"NAK", "", "1 2 3", strings.Repeat("x", 10)} {
		if _, err := ParseQPIGS(payload); err == nil {
			t.Errorf("ParseQPIGS(%q) succeeded, want error", payload)
		}
		if _, err := ParseQMOD(payload); err == nil && payload != "1 2 3" {
			t.Errorf("ParseQMOD(%q) succeeded, want error", payload)
		}
		if _, err := ParseQPIWS(payload); err == nil {
			t.Errorf("ParseQPIWS(%q) succeeded, want error", payload)
		}
		if _, err := ParseQPIRI(payload); err == nil {
			t.Errorf("ParseQPIRI(%q) succeeded, want error", payload)
		}
	}
	if _, err := ParseQPIGS("1 2 3"); !errors.Is(err, ErrMalformed) {
		t.Errorf("short QPIGS error = %v, want ErrMalformed", err)
	}
	if _, err := ParseQPIGS("NAK"); !errors.Is(err, ErrNAK) {
		t.Errorf("NAK QPIGS error = %v, want ErrNAK", err)
	}
	badFrame := pi30frame.Response("PI30")
	badFrame[len(badFrame)-2] ^= 0xFF
	if _, err := pi30frame.DecodeResponse(badFrame); !errors.Is(err, pi30frame.ErrCRC) {
		t.Errorf("bad CRC error = %v", err)
	}
	if _, err := pi30frame.DecodeResponse(pi30frame.Response("PI30")[:4]); err == nil {
		t.Error("truncated frame decoded without error")
	}
}

type fakePort struct {
	mu     sync.Mutex
	writes [][]byte
}

func (f *fakePort) Read([]byte) (int, error)           { return 0, nil }
func (f *fakePort) Close() error                       { return nil }
func (f *fakePort) ResetInputBuffer() error            { return nil }
func (f *fakePort) SetReadTimeout(time.Duration) error { return nil }
func (f *fakePort) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, append([]byte(nil), p...))
	return len(p), nil
}

func TestWriteCommandsRejectedBeforePortTouched(t *testing.T) {
	fp := &fakePort{}
	d := NewDriver(fp)
	for _, cmd := range []string{"POP00", "PCP00", "MUCHGCR030", "QPI\rPOP00"} {
		if err := ValidateReadCommand(cmd); !errors.Is(err, ErrNotReadOnly) {
			t.Errorf("ValidateReadCommand(%q) = %v, want ErrNotReadOnly", cmd, err)
		}
		if _, err := d.query(context.Background(), cmd); !errors.Is(err, ErrNotReadOnly) {
			t.Errorf("query(%q) = %v, want ErrNotReadOnly", cmd, err)
		}
	}
	fp.mu.Lock()
	defer fp.mu.Unlock()
	if len(fp.writes) != 0 {
		t.Errorf("write command sent %d byte buffers", len(fp.writes))
	}
}

func TestDriverPTYSupervisorConnectedDisconnectedReconnect(t *testing.T) {
	server, err := pi30serial.Start(pi30serial.Options{})
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	portPath := server.Path()
	serverRunning := true
	defer func() {
		if serverRunning {
			_ = server.Close()
		}
	}()

	reg := driver.NewRegistry()
	Register(reg)
	sup := driver.NewSupervisor(reg, driver.Options{
		Interval: 20 * time.Millisecond, PollTimeout: 200 * time.Millisecond,
		StaleAfter: 40 * time.Millisecond, DisconnectedAfter: 120 * time.Millisecond,
		BackoffBase: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
	})
	if err := sup.Add(driver.Config{ID: "inv", Name: "Inverter", Driver: "pi30", Params: map[string]string{"port": portPath}}); err != nil {
		t.Fatal(err)
	}
	statuses := sup.Statuses().Subscribe(128)
	readings := sup.Readings().Subscribe(128)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup.Start(ctx)
	defer func() { cancel(); sup.Wait() }()

	waitReading := func(label string) driver.Reading {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for {
			select {
			case r, ok := <-readings.C():
				if !ok {
					t.Fatalf("%s: readings channel closed", label)
				}
				if _, ok := r.Values[metric.OutputVoltage]; ok {
					return r
				}
			case <-deadline:
				t.Fatalf("%s: timed out waiting for reading", label)
			}
		}
	}
	waitState := func(label string, want driver.State) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case st, ok := <-statuses.C():
				if !ok {
					t.Fatalf("%s: status channel closed", label)
				}
				if st.State == want {
					return
				}
			case <-deadline:
				t.Fatalf("%s: timed out waiting for status %s", label, want)
			}
		}
	}

	r := waitReading("initial connect")
	if r.Source != metric.Inverter || r.Origin != driver.OriginReal {
		t.Errorf("reading source/origin = %v/%v", r.Source, r.Origin)
	}
	if r.Values[metric.InvMode] != float64(metric.ModeGrid) && r.Values[metric.InvMode] != float64(metric.ModeBattery) {
		t.Errorf("mode = %v", r.Values[metric.InvMode])
	}

	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	serverRunning = false
	waitState("simulator stopped", driver.StateDisconnected)

	var restarted *pi30serial.Server
	for i := 0; i < 20; i++ {
		restarted, err = pi30serial.Start(pi30serial.Options{})
		if err != nil {
			t.Fatalf("restart simulator: %v", err)
		}
		if restarted.Path() == portPath {
			break
		}
		// A different pty number would not match the configured device path.
		_ = restarted.Close()
		restarted = nil
		time.Sleep(20 * time.Millisecond)
	}
	if restarted == nil {
		t.Fatalf("could not restart simulator on %s", portPath)
	}
	server = restarted
	serverRunning = true
	waitReading("reconnected")
	waitState("connected again", driver.StateConnected)
}
