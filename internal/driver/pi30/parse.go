package pi30

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nugweb/vitawatt/internal/metric"
)

// Protocol errors callers can act on.
var (
	ErrNAK         = errors.New("pi30: device answered NAK")
	ErrMalformed   = errors.New("pi30: malformed response")
	ErrNotReadOnly = errors.New("pi30: command is not on the read-only whitelist")
)

// QPIGS is the general status response.
type QPIGS struct {
	GridVoltage             float64
	GridFrequency           float64
	OutputVoltage           float64
	OutputFrequency         float64
	OutputApparent          float64
	OutputPower             float64
	OutputLoad              float64
	BusVoltage              float64
	BatteryVoltage          float64
	BatteryChargeCurrent    float64
	BatterySOC              float64
	InverterTemperature     float64
	PVCurrent               float64
	PVVoltage               float64
	SCCBatteryVoltage       float64
	BatteryDischargeCurrent float64
	StatusFlags             string
	PVPower                 float64
}

// QPIRI is the inverter rating/settings response. The first 18 fields are the
// stable part of the public PI30 definition; newer firmware appends more.
type QPIRI struct {
	GridRatingVoltage      float64
	GridRatingCurrent      float64
	OutputRatingVoltage    float64
	OutputRatingFrequency  float64
	OutputRatingCurrent    float64
	OutputRatingApparent   float64
	OutputRatingActive     float64
	BatteryNominalVoltage  float64
	BatteryRechargeVoltage float64
	BatteryUnderVoltage    float64
	BatteryBulkVoltage     float64
	BatteryFloatVoltage    float64
	BatteryType            int
	MaxACChargeCurrent     float64
	MaxChargeCurrent       float64
	InputVoltageRange      int
	OutputSourcePriority   int
	ChargeSourcePriority   int
	ParallelMax            int
	MachineType            int
	Topology               int
	OutputMode             int
	BatteryRedischarge     float64
	PVOKCondition          int
	PVPowerBalance         int
	Raw                    []string
}

// ParseQPIGS parses one QPIGS payload (without the leading bracket and CRC).
func ParseQPIGS(payload string) (QPIGS, error) {
	if strings.TrimSpace(payload) == "NAK" {
		return QPIGS{}, ErrNAK
	}
	f := strings.Fields(payload)
	if len(f) < 17 {
		return QPIGS{}, fmt.Errorf("%w: QPIGS has %d fields, want at least 17", ErrMalformed, len(f))
	}
	nums := make([]float64, 0, 16)
	for i := 0; i < 16; i++ {
		v, err := parseFloat(f[i])
		if err != nil {
			return QPIGS{}, fmt.Errorf("%w: QPIGS field %d: %w", ErrMalformed, i+1, err)
		}
		nums = append(nums, v)
	}
	flags := f[16]
	if len(flags) < 8 || strings.Trim(flags, "01") != "" {
		return QPIGS{}, fmt.Errorf("%w: QPIGS status flags %q", ErrMalformed, flags)
	}
	out := QPIGS{
		GridVoltage:             nums[0],
		GridFrequency:           nums[1],
		OutputVoltage:           nums[2],
		OutputFrequency:         nums[3],
		OutputApparent:          nums[4],
		OutputPower:             nums[5],
		OutputLoad:              nums[6],
		BusVoltage:              nums[7],
		BatteryVoltage:          nums[8],
		BatteryChargeCurrent:    nums[9],
		BatterySOC:              nums[10],
		InverterTemperature:     nums[11],
		PVCurrent:               nums[12],
		PVVoltage:               nums[13],
		SCCBatteryVoltage:       nums[14],
		BatteryDischargeCurrent: nums[15],
		StatusFlags:             flags[:8],
	}
	if len(f) > 19 {
		pvPower, err := parseFloat(f[19])
		if err != nil {
			return QPIGS{}, fmt.Errorf("%w: QPIGS PV power: %w", ErrMalformed, err)
		}
		out.PVPower = pvPower
	} else {
		out.PVPower = out.PVVoltage * out.PVCurrent
	}
	return out, nil
}

// ParseQMOD maps the single-letter mode response to a metric working mode.
func ParseQMOD(payload string) (float64, error) {
	if strings.TrimSpace(payload) == "NAK" {
		return 0, ErrNAK
	}
	s := strings.TrimSpace(payload)
	if s == "" {
		return 0, fmt.Errorf("%w: empty QMOD response", ErrMalformed)
	}
	switch s[0] {
	case 'P', 'L':
		return float64(metric.ModeGrid), nil
	case 'B':
		return float64(metric.ModeBattery), nil
	case 'S':
		return float64(metric.ModeStandby), nil
	case 'F':
		return float64(metric.ModeFault), nil
	default:
		return 0, fmt.Errorf("%w: unknown QMOD mode %q", ErrMalformed, s)
	}
}

// ParseQPIWS maps the 32 warning flags to normalized warning bits.
func ParseQPIWS(payload string) (int, error) {
	if strings.TrimSpace(payload) == "NAK" {
		return 0, ErrNAK
	}
	s := strings.TrimSpace(payload)
	if len(s) < 32 {
		return 0, fmt.Errorf("%w: QPIWS has %d flags, want 32", ErrMalformed, len(s))
	}
	s = s[:32]
	if strings.Trim(s, "01") != "" {
		return 0, fmt.Errorf("%w: QPIWS contains non-binary flags %q", ErrMalformed, s)
	}
	at := func(i int) bool { return s[i] == '1' }
	var w int
	if at(1) {
		w |= metric.WarnFault
	}
	if at(5) {
		w |= metric.WarnGridLost
	}
	if at(9) {
		w |= metric.WarnOverTemp
	}
	if at(10) {
		w |= metric.WarnFanFault
	}
	if at(11) {
		w |= metric.WarnBatteryHigh
	}
	if at(12) {
		w |= metric.WarnBatteryLow
	}
	if at(16) {
		w |= metric.WarnOverload
	}
	if at(26) {
		w |= metric.WarnPVHigh
	}
	return w, nil
}

// ParseQPIRI parses the inverter rating/settings payload.
func ParseQPIRI(payload string) (QPIRI, error) {
	if strings.TrimSpace(payload) == "NAK" {
		return QPIRI{}, ErrNAK
	}
	f := strings.Fields(payload)
	if len(f) < 18 {
		return QPIRI{}, fmt.Errorf("%w: QPIRI has %d fields, want at least 18", ErrMalformed, len(f))
	}
	var out QPIRI
	vals := make([]float64, 18)
	for i := 0; i < 18; i++ {
		v, err := parseFloat(f[i])
		if err != nil {
			return QPIRI{}, fmt.Errorf("%w: QPIRI field %d: %w", ErrMalformed, i+1, err)
		}
		vals[i] = v
	}
	out.GridRatingVoltage = vals[0]
	out.GridRatingCurrent = vals[1]
	out.OutputRatingVoltage = vals[2]
	out.OutputRatingFrequency = vals[3]
	out.OutputRatingCurrent = vals[4]
	out.OutputRatingApparent = vals[5]
	out.OutputRatingActive = vals[6]
	out.BatteryNominalVoltage = vals[7]
	out.BatteryRechargeVoltage = vals[8]
	out.BatteryUnderVoltage = vals[9]
	out.BatteryBulkVoltage = vals[10]
	out.BatteryFloatVoltage = vals[11]
	out.BatteryType = int(vals[12])
	out.MaxACChargeCurrent = vals[13]
	out.MaxChargeCurrent = vals[14]
	out.InputVoltageRange = int(vals[15])
	out.OutputSourcePriority = int(vals[16])
	out.ChargeSourcePriority = int(vals[17])
	out.Raw = append([]string(nil), f...)
	if len(f) > 18 {
		out.ParallelMax = parseIntOrZero(f[18])
	}
	if len(f) > 19 {
		out.MachineType = parseIntOrZero(f[19])
	}
	if len(f) > 20 {
		out.Topology = parseIntOrZero(f[20])
	}
	if len(f) > 21 {
		out.OutputMode = parseIntOrZero(f[21])
	}
	if len(f) > 22 {
		if v, err := parseFloat(f[22]); err == nil {
			out.BatteryRedischarge = v
		}
	}
	if len(f) > 23 {
		out.PVOKCondition = parseIntOrZero(f[23])
	}
	if len(f) > 24 {
		out.PVPowerBalance = parseIntOrZero(f[24])
	}
	return out, nil
}

// MappedFields lists the metrics the driver derives from PI30 responses.
func MappedFields() []string {
	return []string{
		string(metric.GridVoltage),
		string(metric.GridFrequency),
		string(metric.GridPresent),
		string(metric.OutputVoltage),
		string(metric.OutputFrequency),
		string(metric.OutputApparent),
		string(metric.OutputPower),
		string(metric.OutputLoad),
		string(metric.PVVoltage),
		string(metric.PVCurrent),
		string(metric.PVPower),
		string(metric.InvBattVoltage),
		string(metric.InvBattCharge),
		string(metric.InvBattDisch),
		string(metric.InvBattSOC),
		string(metric.InvTemperature),
		string(metric.InvMode),
		string(metric.InvWarnings),
		string(metric.InvFaultCode),
	}
}

func parseFloat(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("non-finite number %q", s)
	}
	return v, nil
}

func parseIntOrZero(s string) int {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return v
}
