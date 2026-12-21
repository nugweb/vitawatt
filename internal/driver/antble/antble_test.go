package antble

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
)

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	b, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRealFixtureDecodesStatus(t *testing.T) {
	frame := loadFixture(t, "status_real.hex")
	p := &Parser{}
	frames := p.Feed(frame)
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	if frames[0].Function != funcStatus || frames[0].Address != 0 {
		t.Fatalf("frame = func 0x%02x addr 0x%04x", frames[0].Function, frames[0].Address)
	}
	st, err := DecodeStatus(frames[0].Raw)
	if err != nil {
		t.Fatal(err)
	}
	if st.BatteryStatus != 2 || len(st.Cells) != 8 || len(st.Temperatures) != 2 {
		t.Fatalf("status header = %+v", st)
	}
	if st.TotalVoltage != 26.59 || st.SOC != 35 || st.SOH != 100 {
		t.Errorf("voltage/SOC/SOH = %v/%v/%v", st.TotalVoltage, st.SOC, st.SOH)
	}
	if st.CurrentA != -6.7 {
		t.Errorf("raw current = %v, want -6.7 (discharging sign of BMS frame)", st.CurrentA)
	}
	if st.CellMax != 3.329 || st.CellMin != 3.322 || st.CellDelta != 0.007 {
		t.Errorf("cell summary = %v/%v/%v", st.CellMax, st.CellMin, st.CellDelta)
	}
	if st.MOSFETTemp != 30 || st.BalancerTemp != 30 || st.Temperatures[0] != 30 {
		t.Errorf("temperatures = mosfet %v balancer %v sensors %v", st.MOSFETTemp, st.BalancerTemp, st.Temperatures)
	}
	if !st.ChargeOn || !st.DischargeOn || st.Balancing {
		t.Errorf("switches = charge %v discharge %v balancing %v", st.ChargeOn, st.DischargeOn, st.Balancing)
	}
	if st.Protections != 0 || st.Warnings != 0x1c40000 {
		t.Errorf("bitmasks = prot %x warn %x", st.Protections, st.Warnings)
	}
	if st.CapacityAh != 100 || st.RemainingAh < 36.1 || st.RemainingAh > 36.2 {
		t.Errorf("capacity = %v remaining %v", st.CapacityAh, st.RemainingAh)
	}

	m := Metrics(st)
	if m[metric.BMSVoltage] != 26.59 || m[metric.BMSSOC] != 35 || m[metric.BMSCurrent] != 6.7 {
		t.Errorf("metrics = %+v", m)
	}
	if m[metric.BMSPower] != 175 || m[metric.BMSCellMax] != 3.329 || m[metric.BMSCellMin] != 3.322 {
		t.Errorf("metrics power/cells = %v/%v/%v", m[metric.BMSPower], m[metric.BMSCellMax], m[metric.BMSCellMin])
	}
	if m[metric.CellVoltage(1)] != 3.329 || m[metric.CellVoltage(8)] != 3.322 {
		t.Errorf("cells = %v %v", m[metric.CellVoltage(1)], m[metric.CellVoltage(8)])
	}
	if m[metric.BMSChargeMOSFET] != 1 || m[metric.BMSDischMOSFET] != 1 || m[metric.BMSBalancing] != 0 {
		t.Errorf("switches = %v/%v/%v", m[metric.BMSChargeMOSFET], m[metric.BMSDischMOSFET], m[metric.BMSBalancing])
	}
	if m[metric.BMSAlarms] != 0 {
		t.Errorf("alarms = %v, want 0", m[metric.BMSAlarms])
	}
	if _, ok := m[metric.BMSCycles]; ok {
		t.Error("cycles is not in the ANT status frame and must not be reported")
	}
}

func TestRealLiveFixtureDecodesStatus(t *testing.T) {
	frame := loadFixture(t, "status_real_live.hex")
	p := &Parser{}
	frames := p.Feed(frame)
	if len(frames) != 1 || frames[0].Function != funcStatus {
		t.Fatalf("frames = %+v", frames)
	}
	st, err := DecodeStatus(frames[0].Raw)
	if err != nil {
		t.Fatal(err)
	}
	if st.BatteryStatus != 2 || len(st.Cells) != 8 || len(st.Temperatures) != 2 {
		t.Fatalf("status header = %+v", st)
	}
	if st.TotalVoltage != 26.84 || st.SOC != 52 || st.SOH != 100 {
		t.Errorf("voltage/SOC/SOH = %v/%v/%v", st.TotalVoltage, st.SOC, st.SOH)
	}
	if round3(st.CurrentA) != -8.2 || st.PowerW != -217 {
		t.Errorf("raw current/power = %v/%v, want -8.2/-217", st.CurrentA, st.PowerW)
	}
	if st.MOSFETTemp != 30 || st.BalancerTemp != 30 || st.Temperatures[0] != 30 || st.Temperatures[1] != 30 {
		t.Errorf("temperatures = mosfet %v balancer %v sensors %v", st.MOSFETTemp, st.BalancerTemp, st.Temperatures)
	}
	if st.CellMax != 3.358 || st.CellMin != 3.352 || st.CellDelta != 0.006 {
		t.Errorf("cell summary = %v/%v/%v", st.CellMax, st.CellMin, st.CellDelta)
	}
	if st.Cells[0] != 3.352 || st.Cells[7] != 3.358 {
		t.Errorf("cells = %v", st.Cells)
	}
	m := Metrics(st)
	if m[metric.BMSVoltage] != 26.84 || m[metric.BMSSOC] != 52 || m[metric.BMSCurrent] != 8.2 || m[metric.BMSPower] != 217 {
		t.Errorf("metrics = %+v", m)
	}
	if m[metric.BMSTempPack1] != 30 || m[metric.BMSTempPack2] != 30 || m[metric.CellVoltage(8)] != 3.358 {
		t.Errorf("temperatures/cell 8 = %v/%v/%v", m[metric.BMSTempPack1], m[metric.BMSTempPack2], m[metric.CellVoltage(8)])
	}
}

func TestRealFixtureDeviceInfoWithExtraSection(t *testing.T) {
	frame := loadFixture(t, "device_info_real.hex")
	p := &Parser{}
	frames := p.Feed(frame)
	if len(frames) != 1 || frames[0].Function != funcDeviceInfo {
		t.Fatalf("frames = %+v", frames)
	}
	if len(frames[0].Raw) != 42 {
		t.Errorf("plain frame length = %d, want 42 (extra section stripped)", len(frames[0].Raw))
	}
	info, err := DecodeDeviceInfo(frames[0].Raw)
	if err != nil {
		t.Fatal(err)
	}
	if info.Model != "REDACTED-HW" || info.Version != "REDACTED-SW" {
		t.Errorf("info = %+v", info)
	}
}

func TestParserReassemblesAnySplitAndRejectsCorruption(t *testing.T) {
	status := loadFixture(t, "status_real.hex")
	info := loadFixture(t, "device_info_real.hex")
	for split := 1; split < len(status); split++ {
		p := &Parser{}
		if got := p.Feed(status[:split]); len(got) != 0 {
			t.Fatalf("split %d emitted early", split)
		}
		got := p.Feed(status[split:])
		if len(got) != 1 || got[0].Function != funcStatus {
			t.Fatalf("split %d frames = %d", split, len(got))
		}
	}
	for _, n := range []int{1, 2, 7, 20, 64} {
		p := &Parser{}
		var frames []Frame
		for i := 0; i < len(info); i += n {
			end := i + n
			if end > len(info) {
				end = len(info)
			}
			frames = append(frames, p.Feed(info[i:end])...)
		}
		if len(frames) != 1 || frames[0].Function != funcDeviceInfo {
			t.Fatalf("chunk size %d frames = %d", n, len(frames))
		}
	}
	// A corrupted CRC drops the frame and the next good frame still parses.
	bad := append([]byte(nil), status...)
	bad[len(bad)-4] ^= 0x01
	p := &Parser{}
	if got := p.Feed(bad); len(got) != 0 {
		t.Fatal("corrupted frame was accepted")
	}
	if got := p.Feed(status); len(got) != 1 {
		t.Fatal("good frame after corruption did not parse")
	}
}

func TestReadOnlyCommandWhitelist(t *testing.T) {
	if !IsReadCommand(StatusRequest) || !IsReadCommand(DeviceInfoRequest) {
		t.Fatal("read commands must be whitelisted")
	}
	writeRegister := BuildCommand(0x51, 0x0004, 0x01)
	if IsReadCommand(writeRegister) {
		t.Fatal("write register command must never be whitelisted")
	}
}

type fakeTransport struct {
	mu       sync.Mutex
	writes   [][]byte
	in       chan []byte
	writeErr error
	closed   bool
}

func newFakeTransport(chunks ...[]byte) *fakeTransport {
	t := &fakeTransport{in: make(chan []byte, 16)}
	for _, c := range chunks {
		t.in <- c
	}
	return t
}

func (t *fakeTransport) Write(_ context.Context, data []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.writeErr != nil {
		return t.writeErr
	}
	t.writes = append(t.writes, append([]byte(nil), data...))
	return nil
}

func (t *fakeTransport) Notifications() <-chan []byte { return t.in }

func (t *fakeTransport) Close() error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	close(t.in)
	return nil
}

type fakeBackend struct {
	mu       sync.Mutex
	connect  func(n int) (Transport, error)
	scans    []Device
	scanErr  error
	connects int
}

func (f *fakeBackend) Connect(_ context.Context, address string) (Transport, error) {
	f.mu.Lock()
	f.connects++
	n := f.connects
	connect := f.connect
	f.mu.Unlock()
	if address == "" {
		return nil, ErrNoAddress
	}
	return connect(n)
}

func (f *fakeBackend) Scan(context.Context, time.Duration) ([]Device, error) {
	return f.scans, f.scanErr
}

func splitChunks(b []byte, n int) [][]byte {
	var out [][]byte
	for i := 0; i < len(b); i += n {
		end := i + n
		if end > len(b) {
			end = len(b)
		}
		out = append(out, append([]byte(nil), b[i:end]...))
	}
	return out
}

func TestDriverPollsCapturedFrameWithWhitelistedWrites(t *testing.T) {
	status := loadFixture(t, "status_real.hex")
	tr := newFakeTransport(splitChunks(status, 20)...)
	backend := &fakeBackend{connect: func(int) (Transport, error) { return tr, nil }}
	reg := driver.NewRegistry()
	Register(reg, backend)
	d, origin, err := reg.Open(context.Background(), driver.Config{
		ID: "bms1", Name: "BMS", Driver: "ant-ble", Params: map[string]string{"address": "AA:BB"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if origin != driver.OriginReal {
		t.Errorf("origin = %q, want real", origin)
	}
	vals, err := d.Poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if vals[metric.BMSSOC] != 35 || vals[metric.BMSVoltage] != 26.59 {
		t.Errorf("values = %+v", vals)
	}
	if d.Info().Kind != metric.BMS || d.Info().Support != driver.Experimental {
		t.Errorf("info = %+v", d.Info())
	}
	caps := d.Capabilities()
	if caps.Cells != 8 || !caps.Has(metric.CellVoltage(8)) {
		t.Errorf("capabilities = %+v", caps)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.writes) != 2 {
		t.Fatalf("writes = %d, want device info handshake and status request", len(tr.writes))
	}
	for i, w := range tr.writes {
		if !IsReadCommand(w) {
			t.Errorf("driver wrote a non-whitelisted command: %x", w)
		}
		if i == 0 && string(w) != string(DeviceInfoRequest) {
			t.Errorf("first write = %x, want device info request", w)
		}
		if i == 1 && string(w) != string(StatusRequest) {
			t.Errorf("second write = %x, want status request", w)
		}
	}
	if !tr.closed {
		t.Error("Close should close the transport")
	}
}

func TestDriverReportsClientInUse(t *testing.T) {
	backend := &fakeBackend{connect: func(int) (Transport, error) { return nil, ErrInUse }}
	_, err := NewDriver(context.Background(), backend, "AA:BB", time.Second)
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("err = %v, want ErrInUse", err)
	}
	if !strings.Contains(err.Error(), "desktop or phone") {
		t.Errorf("error should include a plain-language hint: %v", err)
	}
}

func TestSupervisorReconnectsWithoutRestart(t *testing.T) {
	status := loadFixture(t, "status_real.hex")
	var (
		mu     sync.Mutex
		first  *fakeTransport
		second *fakeTransport
		opens  int
	)
	backend := &fakeBackend{}
	backend.connect = func(n int) (Transport, error) {
		mu.Lock()
		defer mu.Unlock()
		opens++
		if n == 1 {
			first = newFakeTransport()
			first.writeErr = errors.New("bluetooth link dropped")
			return first, nil
		}
		second = newFakeTransport(splitChunks(status, 20)...)
		return second, nil
	}
	reg := driver.NewRegistry()
	Register(reg, backend)
	sup := driver.NewSupervisor(reg, driver.Options{
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval:    50 * time.Millisecond,
		BackoffBase: 10 * time.Millisecond,
		BackoffMax:  20 * time.Millisecond,
		PollTimeout: time.Second,
	})
	if err := sup.Add(driver.Config{
		ID: "bms1", Name: "BMS", Driver: "ant-ble", Params: map[string]string{"address": "AA:BB", "timeout_seconds": "1"},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := sup.Readings().Subscribe(8)
	sup.Start(ctx)
	select {
	case r := <-sub.C():
		if r.Values[metric.BMSSOC] != 35 {
			t.Errorf("reading = %+v", r.Values)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("driver did not reconnect after the first link failure")
	}
	cancel()
	sup.Wait()
	mu.Lock()
	defer mu.Unlock()
	if opens < 2 {
		t.Errorf("connect attempts = %d, want at least 2", opens)
	}
	if first == nil || !first.closed {
		t.Error("first failed transport should be closed on reconnect")
	}
	_ = second
}

func TestScannerAndAdapterForWizard(t *testing.T) {
	backend := &fakeBackend{scans: []Device{
		{Name: "ANT BMS", Address: "00:00:5E:00:53:01", RSSI: -48},
		{Name: "Other", Address: "AA:BB", RSSI: -70},
	}}
	adapter := NewDeviceScanner(backend)
	var _ device.BLEScanner = adapter
	devs, err := adapter.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 2 || devs[0].Name != "ANT BMS" || devs[0].RSSI != -48 || devs[0].Address != "00:00:5E:00:53:01" {
		t.Fatalf("devices = %+v", devs)
	}

	broken := &fakeBackend{scanErr: errors.New("ant-ble: connect to system D-Bus: permission denied")}
	if _, err := NewDeviceScanner(broken).Scan(context.Background()); !errors.Is(err, device.ErrScannerUnavailable) {
		t.Errorf("scanner backend error = %v, want ErrScannerUnavailable", err)
	}
}
