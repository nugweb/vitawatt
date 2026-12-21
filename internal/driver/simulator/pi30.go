package simulator

import (
	"fmt"

	"github.com/nugweb/vitawatt/internal/metric"
)

// PI30Response answers one PI30 query from the world's current state. The
// second result is false for commands the simulator does not recognize, which
// the serial server answers with NAK.
func (w *World) PI30Response(cmd string) (string, bool) {
	s := w.Sample(w.opt.Clock.Now())
	switch cmd {
	case "QPI":
		return "PI30", true
	case "QID":
		return "VW-SIM-00000001", true
	case "QVFW":
		return "VERFW:00072.70", true
	case "QMOD":
		return qmod(s.Inverter[metric.InvMode]), true
	case "QPIWS":
		return qpiws(int(s.Inverter[metric.InvWarnings])), true
	case "QPIGS":
		return qpigs(s.Inverter), true
	case "QPIRI":
		return "230.0 5.5 230.0 50.0 5.5 1200 1200 25.6 26.0 24.0 28.4 27.2 2 30 060 1 0 0 1 01 0 0 27.6 0 1", true
	default:
		return "NAK", false
	}
}

// PI30Commands lists the queries the serial simulator answers.
var PI30Commands = []string{"QPI", "QID", "QVFW", "QPIGS", "QMOD", "QPIWS", "QPIRI"}

func qmod(mode float64) string {
	switch int(mode) {
	case metric.ModeFault:
		return "F"
	case metric.ModeBattery:
		return "B"
	case metric.ModeGrid:
		return "L"
	case metric.ModeStandby:
		return "S"
	default:
		return "P"
	}
}

// qpiws renders the 32 QPIWS warning flags. Only positions with a defined
// meaning in the public PI30 table are used.
func qpiws(warnings int) string {
	var flags [32]byte
	for i := range flags {
		flags[i] = '0'
	}
	set := func(i int, bit int) {
		if warnings&bit != 0 {
			flags[i] = '1'
		}
	}
	set(1, metric.WarnFault)     // inverter fault
	set(5, metric.WarnGridLost)  // line fail warning
	set(9, metric.WarnOverTemp)  // over temperature fault
	set(10, metric.WarnFanFault) // fan locked fault
	set(11, metric.WarnBatteryHigh)
	set(12, metric.WarnBatteryLow) // battery low alarm
	set(16, metric.WarnOverload)
	set(26, metric.WarnPVHigh)
	return string(flags[:])
}

// qpigs renders the 21-field QPIGS general status response.
func qpigs(v map[metric.ID]float64) string {
	flags := []byte("00000000")
	if v[metric.OutputPower] > 0 {
		flags[3] = '1' // load on
	}
	if v[metric.InvBattCharge] > 0 {
		flags[5] = '1' // charging on
		flags[6] = '1' // SCC charging on
	}
	return fmt.Sprintf(
		"%05.1f %04.1f %05.1f %04.1f %04.0f %04.0f %03.0f %03.0f %05.2f %03.0f %03.0f %04.0f %04.1f %05.1f %05.2f %05.0f %s %02d %02d %03.0f %s",
		v[metric.GridVoltage],
		v[metric.GridFrequency],
		v[metric.OutputVoltage],
		v[metric.OutputFrequency],
		v[metric.OutputApparent],
		v[metric.OutputPower],
		v[metric.OutputLoad],
		380.0, // DC bus voltage
		v[metric.InvBattVoltage],
		v[metric.InvBattCharge],
		v[metric.InvBattSOC],
		v[metric.InvTemperature],
		v[metric.PVCurrent],
		v[metric.PVVoltage],
		v[metric.InvBattVoltage],
		v[metric.InvBattDisch],
		string(flags),
		0,
		0,
		v[metric.PVPower],
		"010",
	)
}
