package antble

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/nugweb/vitawatt/internal/metric"
)

// ErrShortFrame is returned when a frame is too small to decode.
var ErrShortFrame = errors.New("ant-ble: frame too short")

// ErrWrongFrame is returned when a frame has another function code.
var ErrWrongFrame = errors.New("ant-ble: unexpected frame function")

// Status is one decoded 0x11 status frame.
type Status struct {
	BatteryStatus    int
	Temperatures     []float64
	MOSFETTemp       float64
	BalancerTemp     float64
	TotalVoltage     float64
	CurrentA         float64 // raw BMS sign: negative while charging on the reference unit
	SOC              float64
	SOH              float64
	PowerW           float64 // raw BMS sign, see CurrentA
	RemainingAh      float64
	CapacityAh       float64
	ChargeMOSStatus  byte
	DischargeMOSStat byte
	BalancerStatus   byte
	ChargeOn         bool
	DischargeOn      bool
	Balancing        bool
	Cells            []float64
	CellMax          float64
	CellMin          float64
	CellDelta        float64
	Protections      uint64
	Warnings         uint64
}

// DeviceInfo is the decoded 0x12 device info frame (address 0x026c).
type DeviceInfo struct {
	Model   string
	Version string
}

// DecodeStatus decodes a plain status frame (extra section already stripped).
func DecodeStatus(frame []byte) (Status, error) {
	if len(frame) < 10 {
		return Status{}, ErrShortFrame
	}
	if frame[2] != funcStatus {
		return Status{}, fmt.Errorf("%w: 0x%02x", ErrWrongFrame, frame[2])
	}
	dataLen := int(frame[5])
	if len(frame) != 10+dataLen {
		return Status{}, fmt.Errorf("%w: length %d does not match data length %d", ErrShortFrame, len(frame), dataLen)
	}
	temps := int(frame[8])
	cells := int(frame[9])
	if temps > 4 || cells > 32 || len(frame) < 112+2*(temps+cells) {
		return Status{}, fmt.Errorf("%w: %d cells and %d temperature sensors need %d bytes, got %d",
			ErrShortFrame, cells, temps, 112+2*(temps+cells), len(frame))
	}
	u16 := func(i int) uint16 { return binary.LittleEndian.Uint16(frame[i:]) }
	i16 := func(i int) int16 { return int16(u16(i)) } //nolint:gosec // two's-complement decoding of 16-bit signed fields
	u32 := func(i int) uint32 { return binary.LittleEndian.Uint32(frame[i:]) }
	i32 := func(i int) int32 { return int32(u32(i)) } //nolint:gosec // two's-complement decoding of 32-bit signed fields

	s := Status{
		BatteryStatus: int(frame[7]),
		Protections:   uint64(u32(10)) | uint64(u32(14))<<32,
		Warnings:      uint64(u32(18)) | uint64(u32(22))<<32,
	}
	if len(frame) >= 26+cells*2+temps*2 {
		// Balancing bitmask occupies bytes 26..33.
		_ = u32(26)
	}
	s.Cells = make([]float64, cells)
	for i := 0; i < cells; i++ {
		s.Cells[i] = float64(u16(34+i*2)) * 0.001
	}
	offset := cells * 2
	s.Temperatures = make([]float64, temps)
	for i := 0; i < temps; i++ {
		s.Temperatures[i] = float64(i16(34 + offset + i*2))
	}
	offset += temps * 2
	need := func(idx, width int) error {
		if idx+width > len(frame) {
			return fmt.Errorf("%w: status frame ended before field at %d", ErrShortFrame, idx)
		}
		return nil
	}
	if err := need(34+offset, 64+2); err != nil {
		return Status{}, err
	}
	s.MOSFETTemp = float64(i16(34 + offset))
	s.BalancerTemp = float64(i16(36 + offset))
	s.TotalVoltage = float64(u16(38+offset)) * 0.01
	s.CurrentA = float64(i16(40+offset)) * 0.1
	s.SOC = float64(u16(42 + offset))
	s.SOH = float64(u16(44 + offset))
	s.DischargeMOSStat = frame[46+offset]
	s.ChargeMOSStatus = frame[47+offset]
	s.BalancerStatus = frame[48+offset]
	s.DischargeOn = s.DischargeMOSStat == 0x01
	s.ChargeOn = s.ChargeMOSStatus == 0x01
	s.Balancing = s.BalancerStatus == 0x04
	if err := need(50+offset, 12); err != nil {
		return Status{}, err
	}
	s.CapacityAh = float64(u32(50+offset)) * 0.000001
	s.RemainingAh = float64(u32(54+offset)) * 0.000001
	// bytes 58..61 hold total cycle capacity, unused here.
	s.PowerW = float64(i32(62 + offset))
	if err := need(74+offset, 12); err != nil {
		return Status{}, err
	}
	s.CellMax = float64(u16(74+offset)) * 0.001
	s.CellMin = float64(u16(78+offset)) * 0.001
	s.CellDelta = float64(u16(82+offset)) * 0.001
	if len(s.Cells) > 0 {
		// If the summary fields are zero but cells exist, derive them from the cells.
		if s.CellMax == 0 && s.CellMin == 0 {
			maxV, minV := s.Cells[0], s.Cells[0]
			for _, v := range s.Cells[1:] {
				if v > maxV {
					maxV = v
				}
				if v < minV {
					minV = v
				}
			}
			s.CellMax, s.CellMin, s.CellDelta = maxV, minV, maxV-minV
		}
	}
	return s, nil
}

// DecodeDeviceInfo decodes a 0x12 frame addressed to 0x026c.
func DecodeDeviceInfo(frame []byte) (DeviceInfo, error) {
	if len(frame) < 38 {
		return DeviceInfo{}, ErrShortFrame
	}
	if frame[2] != funcDeviceInfo {
		return DeviceInfo{}, fmt.Errorf("%w: 0x%02x", ErrWrongFrame, frame[2])
	}
	addr := uint16(frame[3]) | uint16(frame[4])<<8
	if addr != 0x026c {
		return DeviceInfo{}, fmt.Errorf("%w: device info address 0x%04x", ErrWrongFrame, addr)
	}
	return DeviceInfo{
		Model:   cString(frame[6:22]),
		Version: cString(frame[22:38]),
	}, nil
}

func cString(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimSpace(string(b))
}

// Alarms maps the ANT protection and warning bitmasks onto the normalized
// alarm bits of package metric.
func Alarms(protections, warnings uint64) int {
	var a int
	bit := func(mask uint64, i int) bool { return mask&(1<<uint(i)) != 0 }
	// Protections: bit 1/2 cell over voltage, 3 pack over voltage, 4/5 cell
	// under voltage, 6 pack under voltage, 7 cell difference, 8-10 over temp,
	// 11/12 under temp, 13 charge overcurrent, 14/15 discharge overcurrent,
	// 16 short circuit.
	if bit(protections, 1) || bit(protections, 2) {
		a |= metric.AlarmCellOver
	}
	if bit(protections, 3) {
		a |= metric.AlarmPackOver
	}
	if bit(protections, 4) || bit(protections, 5) {
		a |= metric.AlarmCellUnder
	}
	if bit(protections, 6) {
		a |= metric.AlarmPackUnder
	}
	if bit(protections, 7) {
		a |= metric.AlarmImbalance
	}
	for _, i := range []int{8, 9, 10} {
		if bit(protections, i) {
			a |= metric.AlarmOverTemp
		}
	}
	for _, i := range []int{11, 12} {
		if bit(protections, i) {
			a |= metric.AlarmUnderTemp
		}
	}
	if bit(protections, 13) {
		a |= metric.AlarmChargeCurrent
	}
	if bit(protections, 14) || bit(protections, 15) {
		a |= metric.AlarmDischargeCurrent
	}
	if bit(protections, 16) {
		a |= metric.AlarmShortCircuit
	}
	// Warnings: 0 cell over voltage, 1 pack over, 2 cell under, 3 pack under,
	// 4 cell difference, 5-10 over temperature, 7/8 under temperature,
	// 10 charge overcurrent, 11 discharge overcurrent.
	if bit(warnings, 0) {
		a |= metric.AlarmCellOver
	}
	if bit(warnings, 1) {
		a |= metric.AlarmPackOver
	}
	if bit(warnings, 2) {
		a |= metric.AlarmCellUnder
	}
	if bit(warnings, 3) {
		a |= metric.AlarmPackUnder
	}
	if bit(warnings, 4) {
		a |= metric.AlarmImbalance
	}
	for _, i := range []int{5, 6, 9, 10} {
		if bit(warnings, i) {
			a |= metric.AlarmOverTemp
		}
	}
	for _, i := range []int{7, 8} {
		if bit(warnings, i) {
			a |= metric.AlarmUnderTemp
		}
	}
	if bit(warnings, 10) {
		a |= metric.AlarmChargeCurrent
	}
	if bit(warnings, 11) {
		a |= metric.AlarmDischargeCurrent
	}
	return a
}

// Metrics converts a decoded status into normalized metrics. It only includes
// metrics present in the frame. The ANT reports current negative while
// charging on the reference unit, so it is negated to match the VitaWatt
// convention (positive while charging).
func Metrics(s Status) map[metric.ID]float64 {
	m := map[metric.ID]float64{
		metric.BMSVoltage:      round3(s.TotalVoltage),
		metric.BMSCurrent:      round3(-s.CurrentA),
		metric.BMSPower:        round2(-s.PowerW),
		metric.BMSSOC:          round2(s.SOC),
		metric.BMSSOH:          round2(s.SOH),
		metric.BMSRemainingAh:  round3(s.RemainingAh),
		metric.BMSCapacityAh:   round3(s.CapacityAh),
		metric.BMSCellMax:      round3(s.CellMax),
		metric.BMSCellMin:      round3(s.CellMin),
		metric.BMSCellDelta:    round3(s.CellDelta),
		metric.BMSTempMOSFET:   s.MOSFETTemp,
		metric.BMSTempBalancer: s.BalancerTemp,
	}
	if len(s.Temperatures) > 0 {
		m[metric.BMSTempPack1] = s.Temperatures[0]
	}
	if len(s.Temperatures) > 1 {
		m[metric.BMSTempPack2] = s.Temperatures[1]
	}
	for i, v := range s.Cells {
		m[metric.CellVoltage(i+1)] = round3(v)
	}
	m[metric.BMSChargeMOSFET] = boolFlag(s.ChargeOn)
	m[metric.BMSDischMOSFET] = boolFlag(s.DischargeOn)
	m[metric.BMSBalancing] = boolFlag(s.Balancing)
	m[metric.BMSAlarms] = float64(Alarms(s.Protections, s.Warnings))
	return m
}

func boolFlag(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
