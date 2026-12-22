// Package metric names every measurement VitaWatt understands. Drivers turn
// device-specific data into these metrics, and everything else (storage,
// events, the dashboard) works only with them.
package metric

import (
	"strconv"
	"strings"
)

// ID names one metric, for example "pv.power".
type ID string

// Unit is the base unit a metric is stored in.
type Unit string

const (
	Volt    Unit = "V"
	Ampere  Unit = "A"
	Watt    Unit = "W"
	VoltAmp Unit = "VA"
	Hertz   Unit = "Hz"
	Celsius Unit = "°C"
	Percent Unit = "%"
	AmpHour Unit = "Ah"
	Count   Unit = ""
	Flag    Unit = "flag"    // 0 or 1
	Enum    Unit = "enum"    // a small whole number with named values
	Bitmask Unit = "bitmask" // a whole number whose bits are normalized flags
)

// Source says which device kind a metric comes from.
type Source string

const (
	Inverter Source = "inverter"
	BMS      Source = "bms"
)

// Def describes a metric.
type Def struct {
	ID     ID
	Unit   Unit
	Source Source
	Desc   string
}

// Battery idle band. A BMS reports pack current in 0.1 A steps and its current
// sensor flickers between 0 and one step while nothing flows, so a battery only
// counts as charging or discharging above these magnitudes. Display and status
// code use them; stored samples and energy totals keep the raw readings.
const (
	BatteryIdleWatts   = 3.0
	BatteryIdleAmperes = 0.1
)

// Inverter metrics.
const (
	GridVoltage     ID = "grid.voltage"
	GridFrequency   ID = "grid.frequency"
	GridPresent     ID = "grid.present"
	OutputVoltage   ID = "output.voltage"
	OutputFrequency ID = "output.frequency"
	OutputPower     ID = "output.power"
	OutputApparent  ID = "output.apparent_power"
	OutputLoad      ID = "output.load_percent"
	PVVoltage       ID = "pv.voltage"
	PVCurrent       ID = "pv.current"
	PVPower         ID = "pv.power"
	InvBattVoltage  ID = "inverter.battery.voltage"
	InvBattCharge   ID = "inverter.battery.charge_current"
	InvBattDisch    ID = "inverter.battery.discharge_current"
	InvBattSOC      ID = "inverter.battery.soc"
	InvTemperature  ID = "inverter.temperature"
	InvMode         ID = "inverter.mode"
	InvWarnings     ID = "inverter.warnings"
	InvFaultCode    ID = "inverter.fault_code"
)

// BMS metrics.
const (
	BMSVoltage        ID = "bms.voltage"
	BMSCurrent        ID = "bms.current" // positive while charging, negative while discharging
	BMSPower          ID = "bms.power"
	BMSSOC            ID = "bms.soc"
	BMSSOH            ID = "bms.soh"
	BMSRemainingAh    ID = "bms.remaining_ah"
	BMSCapacityAh     ID = "bms.capacity_ah"
	BMSCycles         ID = "bms.cycles"
	BMSCellMax        ID = "bms.cell.max"
	BMSCellMin        ID = "bms.cell.min"
	BMSCellDelta      ID = "bms.cell.delta"
	BMSTempMOSFET     ID = "bms.temp.mosfet"
	BMSTempBalancer   ID = "bms.temp.balancer"
	BMSTempPack1      ID = "bms.temp.pack1"
	BMSTempPack2      ID = "bms.temp.pack2"
	BMSChargeMOSFET   ID = "bms.mosfet.charge"
	BMSDischMOSFET    ID = "bms.mosfet.discharge"
	BMSBalancing      ID = "bms.balancing"
	BMSAlarms         ID = "bms.alarms"
	cellPrefix           = "bms.cell."
	cellVoltageSuffix    = ".voltage"
)

// Inverter working modes, the values of InvMode.
const (
	ModeStandby = 0
	ModeGrid    = 1 // the house runs from the grid
	ModeBattery = 2 // the house runs from solar and battery
	ModeFault   = 3
)

// Normalized inverter warning bits (InvWarnings). Each driver maps its own
// device flags onto these.
const (
	WarnGridLost    = 1 << iota // the grid is down
	WarnBatteryLow              // battery low alarm
	WarnBatteryHigh             // battery voltage too high
	WarnOverTemp                // inverter too hot
	WarnOverload                // output overloaded
	WarnFanFault                // fan locked
	WarnPVHigh                  // PV voltage too high
	WarnFault                   // the inverter reports a fault
)

// Normalized BMS alarm bits (BMSAlarms).
const (
	AlarmCellOver         = 1 << iota // a cell voltage is too high
	AlarmCellUnder                    // a cell voltage is too low
	AlarmPackOver                     // pack voltage too high
	AlarmPackUnder                    // pack voltage too low
	AlarmChargeCurrent                // charge current too high
	AlarmDischargeCurrent             // discharge current too high
	AlarmShortCircuit                 // short circuit protection tripped
	AlarmOverTemp                     // a temperature is too high
	AlarmUnderTemp                    // a temperature is too low
	AlarmImbalance                    // cells are badly out of balance
)

var static = []Def{
	{GridVoltage, Volt, Inverter, "Grid voltage"},
	{GridFrequency, Hertz, Inverter, "Grid frequency"},
	{GridPresent, Flag, Inverter, "1 when the grid is available"},
	{OutputVoltage, Volt, Inverter, "Output voltage to the house"},
	{OutputFrequency, Hertz, Inverter, "Output frequency"},
	{OutputPower, Watt, Inverter, "Active power to the house"},
	{OutputApparent, VoltAmp, Inverter, "Apparent power to the house"},
	{OutputLoad, Percent, Inverter, "Output load as a share of the inverter's rating"},
	{PVVoltage, Volt, Inverter, "Solar panel voltage"},
	{PVCurrent, Ampere, Inverter, "Solar panel current"},
	{PVPower, Watt, Inverter, "Solar panel power"},
	{InvBattVoltage, Volt, Inverter, "Battery voltage as the inverter sees it"},
	{InvBattCharge, Ampere, Inverter, "Battery charge current"},
	{InvBattDisch, Ampere, Inverter, "Battery discharge current"},
	{InvBattSOC, Percent, Inverter, "Battery charge level as the inverter reports it"},
	{InvTemperature, Celsius, Inverter, "Inverter heatsink temperature"},
	{InvMode, Enum, Inverter, "Working mode (ModeStandby, ModeGrid, ModeBattery, ModeFault)"},
	{InvWarnings, Bitmask, Inverter, "Normalized warning bits"},
	{InvFaultCode, Count, Inverter, "Device fault code, 0 when none"},

	{BMSVoltage, Volt, BMS, "Pack voltage"},
	{BMSCurrent, Ampere, BMS, "Pack current, positive while charging"},
	{BMSPower, Watt, BMS, "Pack power, positive while charging"},
	{BMSSOC, Percent, BMS, "State of charge"},
	{BMSSOH, Percent, BMS, "State of health"},
	{BMSRemainingAh, AmpHour, BMS, "Remaining capacity"},
	{BMSCapacityAh, AmpHour, BMS, "Total capacity"},
	{BMSCycles, Count, BMS, "Charge cycles"},
	{BMSCellMax, Volt, BMS, "Highest cell voltage"},
	{BMSCellMin, Volt, BMS, "Lowest cell voltage"},
	{BMSCellDelta, Volt, BMS, "Difference between the highest and lowest cell"},
	{BMSTempMOSFET, Celsius, BMS, "MOSFET temperature"},
	{BMSTempBalancer, Celsius, BMS, "Balancer temperature"},
	{BMSTempPack1, Celsius, BMS, "Battery temperature sensor 1"},
	{BMSTempPack2, Celsius, BMS, "Battery temperature sensor 2"},
	{BMSChargeMOSFET, Flag, BMS, "1 when charging is allowed"},
	{BMSDischMOSFET, Flag, BMS, "1 when discharging is allowed"},
	{BMSBalancing, Flag, BMS, "1 while cells are being balanced"},
	{BMSAlarms, Bitmask, BMS, "Normalized alarm bits"},
}

var byID = func() map[ID]Def {
	m := make(map[ID]Def, len(static))
	for _, d := range static {
		m[d.ID] = d
	}
	return m
}()

// Defs returns the fixed metrics. Per-cell voltages are described by CellVoltage.
func Defs() []Def { return append([]Def(nil), static...) }

// CellVoltage returns the ID of cell n's voltage (n starts at 1).
func CellVoltage(n int) ID { return ID(cellPrefix + strconv.Itoa(n) + cellVoltageSuffix) }

// CellNumber extracts n from a "bms.cell.<n>.voltage" ID.
func CellNumber(id ID) (int, bool) {
	s := string(id)
	if !strings.HasPrefix(s, cellPrefix) || !strings.HasSuffix(s, cellVoltageSuffix) {
		return 0, false
	}
	n, err := strconv.Atoi(s[len(cellPrefix) : len(s)-len(cellVoltageSuffix)])
	if err != nil || n < 1 || n > 64 {
		return 0, false
	}
	return n, true
}

// Lookup describes a metric. It knows the fixed metrics and per-cell voltages.
func Lookup(id ID) (Def, bool) {
	if d, ok := byID[id]; ok {
		return d, true
	}
	if _, ok := CellNumber(id); ok {
		return Def{ID: id, Unit: Volt, Source: BMS, Desc: "Cell voltage"}, true
	}
	return Def{}, false
}
