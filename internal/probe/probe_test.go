package probe

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nugweb/vitawatt/internal/driver/pi30"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/driver/simulator/pi30serial"
)

func TestProbePI30SimulatorAndRawLog(t *testing.T) {
	world := simulator.NewWorld(simulator.Options{Seed: 1, InitialSOC: 0.6})
	server, err := pi30serial.Start(pi30serial.Options{World: world})
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	defer func() { _ = server.Close() }()
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "raw.log")
	report, err := Probe(context.Background(), Options{Port: server.Path(), LogPath: logPath, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if report.Protocol != "PI30" || !report.Compatible || report.Baud != 2400 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.MappedFields) == 0 {
		t.Fatal("no mapped fields reported")
	}
	joined := strings.Join(report.MappedFields, ",")
	for _, want := range []string{"grid.voltage", "pv.power", "inverter.mode", "inverter.warnings", "settings.battery_nominal_voltage"} {
		if !strings.Contains(joined, want) {
			t.Errorf("mapped fields %q missing %q", joined, want)
		}
	}
	if got := report.Answers["QPI"]; got != "PI30" {
		t.Errorf("QPI answer = %q, want PI30", got)
	}
	if got := report.Answers["QID"]; got != "[redacted]" {
		t.Errorf("QID answer = %q, want [redacted]", got)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(raw)
	if !strings.Contains(logText, "TX 515049beac0d") {
		t.Errorf("raw log does not contain QPI TX frame:\n%s", logText)
	}
	if !strings.Contains(logText, "RX ") {
		t.Errorf("raw log does not contain RX bytes:\n%s", logText)
	}
	md := report.Markdown()
	js, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	serial := "VW-SIM-00000001"
	for label, text := range map[string]string{"markdown": md, "json": string(js), "summary": report.Summary} {
		if strings.Contains(text, serial) {
			t.Errorf("%s leaked serial number: %s", label, text)
		}
		if strings.Contains(text, server.Path()) {
			t.Errorf("%s leaked device path: %s", label, text)
		}
	}
}

func TestProbeEmptyPortReportsUnknownWithoutHanging(t *testing.T) {
	path, cleanup := silentPTY(t)
	defer cleanup()
	start := time.Now()
	report, err := Probe(context.Background(), Options{
		Port: path, LogPath: filepath.Join(t.TempDir(), "raw.log"),
		Timeout:     20 * time.Millisecond,
		ModbusBauds: []int{9600}, ModbusSlaves: []int{1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Protocol != "unknown" || report.Compatible {
		t.Fatalf("report = %+v, want unknown/incompatible", report)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("probe took %v, want bounded timeout", elapsed)
	}
}

func silentPTY(t *testing.T) (string, func()) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(master)
		t.Skipf("cannot unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		_ = unix.Close(master)
		t.Skipf("cannot read pty number: %v", err)
	}
	path := "/dev/pts/" + itoa(n)
	slave, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(master)
		t.Skipf("cannot open %s: %v", path, err)
	}
	return path, func() {
		_ = unix.Close(slave)
		_ = unix.Close(master)
	}
}

type recordingPort struct {
	mu      sync.Mutex
	writes  int
	readBuf []byte
	pos     int
}

func (p *recordingPort) Read(dst []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pos >= len(p.readBuf) {
		return 0, nil
	}
	n := copy(dst, p.readBuf[p.pos:])
	p.pos += n
	return n, nil
}
func (p *recordingPort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.writes++
	return len(b), nil
}
func (p *recordingPort) Close() error                       { return nil }
func (p *recordingPort) ResetInputBuffer() error            { return nil }
func (p *recordingPort) SetReadTimeout(time.Duration) error { return nil }

func TestProbeRejectsWriteCommandsBeforeSendingBytes(t *testing.T) {
	ctx := context.Background()
	rec := &recordingPort{}
	ex := &exchange{port: rec, timeout: 10 * time.Millisecond}
	for _, cmd := range []string{"POP00", "PCP00", "MUCHGCR030", "QMOD\rPOP00"} {
		if _, err := ex.pi30Query(ctx, cmd); !errors.Is(err, pi30.ErrNotReadOnly) {
			t.Errorf("pi30Query(%q) = %v, want read-only rejection", cmd, err)
		}
	}
	for _, fn := range []byte{0x06, 0x10, 0x05, 0x0F} {
		if _, _, err := ex.modbusRead(ctx, 1, fn, 0, 1); !errors.Is(err, ErrModbusWriteForbidden) {
			t.Errorf("modbusRead(fn=%02x) = %v, want ErrModbusWriteForbidden", fn, err)
		}
		if _, err := buildModbusReadRequest(1, fn, 0, 1); !errors.Is(err, ErrModbusWriteForbidden) {
			t.Errorf("buildModbusReadRequest(fn=%02x) = %v, want ErrModbusWriteForbidden", fn, err)
		}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.writes != 0 {
		t.Errorf("rejected commands wrote %d times, want 0", rec.writes)
	}
}

func TestRedactionOfSerialNumbersAndPrivatePaths(t *testing.T) {
	qid := "VW-SIM-00000001"
	serial := "ABCDEF123456"
	privatePath := "/mnt/example/vitawatt/data"
	address := "00:00:5E:00:53:01"
	fixture := "QID: " + qid + "\nSerial: " + serial + "\nport " + privatePath + " /dev/ttyUSB0 " + address
	got := Redact(fixture)
	for _, secret := range []string{qid, serial, privatePath, "/dev/ttyUSB0", address} {
		if strings.Contains(got, secret) {
			t.Errorf("Redact left %q in %q", secret, got)
		}
	}
	if v := RedactValue("QID", qid); v != "[redacted]" {
		t.Errorf("RedactValue(QID) = %q", v)
	}
}
