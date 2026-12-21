package pi30

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/pi30frame"
)

type scriptedPort struct {
	mu        sync.Mutex
	writes    [][]byte
	responses [][]byte
	readBuf   []byte
}

func newScriptedPort(responses ...string) *scriptedPort {
	p := &scriptedPort{}
	for _, r := range responses {
		if len(r) >= 2 && r[:2] == "A:" {
			p.responses = append(p.responses, pi30frame.Response(r[2:]))
		} else {
			p.responses = append(p.responses, []byte(r))
		}
	}
	return p
}

func (p *scriptedPort) Read(out []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.readBuf) == 0 {
		return 0, nil
	}
	out[0] = p.readBuf[0]
	p.readBuf = p.readBuf[1:]
	return 1, nil
}

func (p *scriptedPort) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.writes = append(p.writes, append([]byte(nil), data...))
	if len(p.responses) > 0 {
		p.readBuf = append(p.readBuf, p.responses[0]...)
		p.responses = p.responses[1:]
	}
	return len(data), nil
}

func (p *scriptedPort) Close() error                       { return nil }
func (p *scriptedPort) ResetInputBuffer() error            { return nil }
func (p *scriptedPort) SetReadTimeout(time.Duration) error { return nil }

func (p *scriptedPort) sentCommands(t *testing.T) []string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.writes))
	for _, wire := range p.writes {
		cmd, err := pi30frame.DecodeCommand(wire)
		if err != nil {
			t.Fatalf("decode sent frame: %v", err)
		}
		out = append(out, cmd)
	}
	return out
}

func TestWritableSettingsWhitelistIsOnlyModeAndGridCurrent(t *testing.T) {
	d := NewDriver(newScriptedPort())
	settings := d.WritableSettings()
	if len(settings) != 2 {
		t.Fatalf("writable settings = %d, want 2", len(settings))
	}
	want := map[string]bool{SettingOutputSourcePriority: true, SettingUtilityChargeCurrent: true}
	for _, s := range settings {
		if !want[s.Key] {
			t.Errorf("unexpected writable setting %q", s.Key)
		}
		if s.SupportFor("any-model") != driver.Experimental {
			t.Errorf("%s default support = %q, want experimental", s.Key, s.SupportFor("any-model"))
		}
		if s.LabelKey == "" || s.ImpactKey == "" {
			t.Errorf("%s missing plain-language metadata", s.Key)
		}
	}
}

func TestValidateWriteCommandRejectsSettingsOutsideWhitelist(t *testing.T) {
	for _, cmd := range []string{"POP02", "POP01", "MUCHGC030", "MUCHGC000"} {
		if err := ValidateWriteCommand(cmd); err != nil {
			t.Errorf("ValidateWriteCommand(%q) = %v, want nil", cmd, err)
		}
	}
	for _, cmd := range []string{"POP03", "PCP00", "MUCHGCR030", "MUCHGC1234", "PBCV44.0", "PCVV48.0", "A2"} {
		if err := ValidateWriteCommand(cmd); !errors.Is(err, ErrNotWritable) {
			t.Errorf("ValidateWriteCommand(%q) = %v, want ErrNotWritable", cmd, err)
		}
	}
}

func TestWriteSettingSendsCorrectCommandsAndValidatesValue(t *testing.T) {
	port := newScriptedPort("A:ACK", "A:ACK", "A:ACK")
	d := NewDriver(port)
	ctx := context.Background()

	if err := d.WriteSetting(ctx, SettingOutputSourcePriority, "2"); err != nil {
		t.Fatalf("write output source priority: %v", err)
	}
	if err := d.WriteSetting(ctx, SettingUtilityChargeCurrent, "030"); err != nil {
		t.Fatalf("write utility charge current: %v", err)
	}
	got := port.sentCommands(t)
	if len(got) != 2 || got[0] != "POP02" || got[1] != "MUCHGC030" {
		t.Fatalf("sent commands = %v, want [POP02 MUCHGC030]", got)
	}

	before := len(got)
	for _, tc := range []struct {
		key, value string
		want       error
	}{
		{SettingOutputSourcePriority, "3", driver.ErrInvalidSettingValue},
		{SettingUtilityChargeCurrent, "121", driver.ErrInvalidSettingValue},
		{SettingUtilityChargeCurrent, "not-a-number", driver.ErrInvalidSettingValue},
		{"battery_voltage_limit", "28", ErrNotWritable},
	} {
		err := d.WriteSetting(ctx, tc.key, tc.value)
		if !errors.Is(err, driver.ErrInvalidSettingValue) && !errors.Is(err, ErrNotWritable) {
			t.Errorf("WriteSetting(%q, %q) = %v, want invalid value or not writable", tc.key, tc.value, err)
		}
	}
	if sent := port.sentCommands(t); len(sent) != before {
		t.Errorf("rejected writes touched the port: %v", sent[before:])
	}
}

func TestWriteSettingReportsNAKAndUnexpectedReply(t *testing.T) {
	d := NewDriver(newScriptedPort("A:NAK"))
	if err := d.WriteSetting(context.Background(), SettingOutputSourcePriority, "1"); !errors.Is(err, ErrNAK) {
		t.Fatalf("NAK error = %v, want ErrNAK", err)
	}
	d = NewDriver(newScriptedPort("A:OK"))
	if err := d.WriteSetting(context.Background(), SettingUtilityChargeCurrent, "10"); !errors.Is(err, ErrUnexpectedResponse) {
		t.Fatalf("unexpected reply error = %v, want ErrUnexpectedResponse", err)
	}
}

func TestReadSettingReturnsQPIRIValues(t *testing.T) {
	payload := fixture(t, "qpiri_sim.txt")
	d := NewDriver(newScriptedPort(string(pi30frame.Response(payload))))
	ctx := context.Background()
	priority, err := d.ReadSetting(ctx, SettingOutputSourcePriority)
	if err != nil || priority != "0" {
		t.Errorf("output priority = %q, %v; want 0", priority, err)
	}
	d2 := NewDriver(newScriptedPort(string(pi30frame.Response(payload))))
	current, err := d2.ReadSetting(ctx, SettingUtilityChargeCurrent)
	if err != nil || current != "30" {
		t.Errorf("utility current = %q, %v; want 30", current, err)
	}
	if _, err := d2.ReadSetting(ctx, "battery_voltage_limit"); err == nil {
		t.Error("unknown setting read succeeded, want error")
	}
}
