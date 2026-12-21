package pi30

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/pi30frame"
)

// Writable setting keys. Only A0 (working mode / output source priority) and
// A1 (maximum grid charging current) belong to the v1 whitelist; battery
// voltages, battery type, output voltage/frequency, and generator settings are
// deliberately absent.
const (
	SettingOutputSourcePriority = "output_source_priority"
	SettingUtilityChargeCurrent = "utility_charge_current"
)

// ErrNotWritable is returned when a write command is outside the settings
// whitelist.
var ErrNotWritable = errors.New("pi30: command is not on the settings write whitelist")

// ErrUnexpectedResponse is returned when a setter does not answer ACK.
var ErrUnexpectedResponse = errors.New("pi30: unexpected setter response")

var (
	popCommandPattern    = regexp.MustCompile(`^POP0[012]$`)
	muchgcCommandPattern = regexp.MustCompile(`^MUCHGC\d{3}$`)
)

// ValidateWriteCommand accepts only the two PI30 setter commands in the v1
// whitelist: POP for output source priority and MUCHGC for utility maximum
// charging current.
func ValidateWriteCommand(cmd string) error {
	if popCommandPattern.MatchString(cmd) || muchgcCommandPattern.MatchString(cmd) {
		return nil
	}
	return fmt.Errorf("%w: %q", ErrNotWritable, cmd)
}

// WritableSettings returns the two candidate settings registered by the PI30
// driver. Both stay experimental for every model until verified on hardware.
func (d *Driver) WritableSettings() []driver.Setting {
	return []driver.Setting{
		{
			Key:       SettingOutputSourcePriority,
			LabelKey:  "inverter.setting.output_source_priority.label",
			ImpactKey: "inverter.setting.output_source_priority.impact",
			Kind:      driver.SettingEnum,
			Options: []driver.SettingOption{
				{Value: "0", LabelKey: "inverter.setting.output_source_priority.option.0"},
				{Value: "1", LabelKey: "inverter.setting.output_source_priority.option.1"},
				{Value: "2", LabelKey: "inverter.setting.output_source_priority.option.2"},
			},
			SupportByModel: map[string]driver.Support{},
		},
		{
			Key:            SettingUtilityChargeCurrent,
			LabelKey:       "inverter.setting.utility_charge_current.label",
			ImpactKey:      "inverter.setting.utility_charge_current.impact",
			Kind:           driver.SettingNumber,
			Min:            0,
			Max:            120,
			Step:           1,
			Unit:           "A",
			SupportByModel: map[string]driver.Support{},
		},
	}
}

func (d *Driver) setting(key string) (driver.Setting, bool) {
	for _, s := range d.WritableSettings() {
		if s.Key == key {
			return s, true
		}
	}
	return driver.Setting{}, false
}

// ReadSetting reads the current value of one whitelisted setting from QPIRI.
func (d *Driver) ReadSetting(ctx context.Context, key string) (string, error) {
	if _, ok := d.setting(key); !ok {
		return "", fmt.Errorf("pi30: unknown setting %q", key)
	}
	payload, err := d.query(ctx, "QPIRI")
	if err != nil {
		return "", err
	}
	settings, err := ParseQPIRI(payload)
	if err != nil {
		return "", fmt.Errorf("pi30: QPIRI: %w", err)
	}
	d.settings = &settings
	switch key {
	case SettingOutputSourcePriority:
		switch settings.OutputSourcePriority {
		case 0, 1, 2:
			return strconv.Itoa(settings.OutputSourcePriority), nil
		default:
			return "", fmt.Errorf("pi30: unsupported output source priority %d", settings.OutputSourcePriority)
		}
	case SettingUtilityChargeCurrent:
		return strconv.FormatFloat(settings.MaxACChargeCurrent, 'f', -1, 64), nil
	default:
		return "", fmt.Errorf("pi30: unknown setting %q", key)
	}
}

// WriteSetting sends one whitelisted setter command. The caller is responsible
// for the verification, confirmation, and read-back gates; this method only
// enforces the protocol-level write whitelist and value range.
func (d *Driver) WriteSetting(ctx context.Context, key, value string) error {
	setting, ok := d.setting(key)
	if !ok {
		return fmt.Errorf("%w: unknown setting %q", ErrNotWritable, key)
	}
	canonical, err := setting.NormalizeValue(value)
	if err != nil {
		return err
	}
	var cmd string
	switch key {
	case SettingOutputSourcePriority:
		cmd = "POP0" + canonical
	case SettingUtilityChargeCurrent:
		n, err := strconv.Atoi(canonical)
		if err != nil {
			return fmt.Errorf("%w: %q", driver.ErrInvalidSettingValue, value)
		}
		cmd = fmt.Sprintf("MUCHGC%03d", n)
	default:
		return fmt.Errorf("pi30: unknown setting %q", key)
	}
	if err := ValidateWriteCommand(cmd); err != nil {
		return err
	}
	payload, err := d.exchange(ctx, cmd, pi30frame.Command(cmd))
	if err != nil {
		return err
	}
	if strings.TrimSpace(payload) != "ACK" {
		return fmt.Errorf("%w: %s answered %q", ErrUnexpectedResponse, cmd, payload)
	}
	return nil
}
