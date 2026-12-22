package events

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/i18n"
)

/*
Sentence renders one stored event in the reader's language. The row keeps only
a code and neutral parameters, so the same row reads as English for one user
and Indonesian for another.
*/
func Sentence(l i18n.Localizer, ev Event) string {
	timeText := l.Time(ev.StartedAt)
	args := []any{"time", timeText}

	switch ev.Code {
	case CodeGridOutage, CodeBatteryFull:
		return l.T("events.code."+ev.Code, args...)
	case CodeGridRestored:
		args = append(args, "duration", l.Duration(eventDuration(l, ev)))
		return l.T("events.code."+ev.Code, args...)
	case CodeBatteryCharging, CodeBatteryDischarging, CodeBatteryIdle:
		key := "events.code." + ev.Code
		if src := strParam(ev.Params, "source"); ev.Code == CodeBatteryCharging && (src == "solar" || src == "grid") {
			key += "_" + src
		}
		text := l.T(key, args...)
		if soc, ok := toFloat(ev.Params["soc"]); ok {
			text += " " + l.T("events.battery_state.soc", "soc", l.Quantity(soc, 0, "%"))
		}
		return text
	case CodeBatteryLow:
		args = append(args, "soc", l.Quantity(numParam(ev.Params, "soc"), 0, "%"))
		return l.T("events.code."+ev.Code, args...)
	case CodeBatteryCritical:
		args = append(args, "voltage", l.Quantity(numParam(ev.Params, "voltage"), 1, "V"))
		return l.T("events.code."+ev.Code, args...)
	case CodeInverterFault:
		args = append(args, "fault_code", int(math.Round(numParam(ev.Params, "fault_code"))))
		return l.T("events.code."+ev.Code, args...)
	case CodeInverterWarning, CodeBMSProtection:
		return l.T("events.code."+ev.Code, args...)
	case CodeCellImbalance:
		args = append(args, "delta_v", l.Quantity(numParam(ev.Params, "delta_v")*1000, 0, "mV"))
		return l.T("events.code."+ev.Code, args...)
	case CodeHighTemp:
		sensor := strParam(ev.Params, "sensor")
		if sensor == "" {
			sensor = "inverter"
		}
		args = append(args,
			"temperature", l.Quantity(numParam(ev.Params, "temperature"), 0, "°C"),
			"sensor", l.T("events.sensor."+sensor))
		return l.T("events.code."+ev.Code, args...)
	case CodeDeviceDisconnected:
		args = append(args,
			"device", strParam(ev.Params, "device"),
			"since", l.Time(time.UnixMilli(int64(math.Round(numParam(ev.Params, "since_ms")))).In(ev.StartedAt.Location())))
		return l.T("events.code."+ev.Code, args...)
	case CodeDeviceConnected:
		args = append(args,
			"device", strParam(ev.Params, "device"),
			"duration", l.Duration(eventDuration(l, ev)))
		return l.T("events.code."+ev.Code, args...)
	case CodeSettingChanged:
		args = append(args,
			"setting", strParam(ev.Params, "setting"),
			"old", valueText(ev.Params["old"]),
			"new", valueText(ev.Params["new"]),
			"user", strParam(ev.Params, "user"))
		return l.T("events.code."+ev.Code, args...)
	case CodeSecurity:
		args = append(args,
			"action", strParam(ev.Params, "action"),
			"username", strParam(ev.Params, "username"),
			"ip", strParam(ev.Params, "ip"))
		return l.T("events.code."+ev.Code, args...)
	default:
		return l.T("events.code."+ev.Code, args...)
	}
}

func eventDuration(l i18n.Localizer, ev Event) time.Duration {
	if secs, ok := ev.Params["duration_seconds"]; ok {
		if f, ok := toFloat(secs); ok {
			return time.Duration(f * float64(time.Second))
		}
	}
	return ev.Duration()
}

func numParam(p map[string]any, key string) float64 {
	f, _ := toFloat(p[key])
	return f
}

func strParam(p map[string]any, key string) string {
	if v, ok := p[key]; ok {
		return valueText(v)
	}
	return ""
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func valueText(v any) string {
	if v == nil {
		return ""
	}
	switch n := v.(type) {
	case string:
		return n
	case float64:
		if n == math.Trunc(n) && math.Abs(n) < 1e15 {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(n)
	case time.Time:
		return n.Format(time.RFC3339)
	default:
		return fmt.Sprint(v)
	}
}

// TechnicalText lists the stored parameters as support data next to the plain
// sentence, ordered by key so the output is stable.
func TechnicalText(ev Event) string {
	if len(ev.Params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(ev.Params))
	for k := range ev.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == "duration_seconds" {
			continue
		}
		if k == "since_ms" {
			ms, _ := toFloat(ev.Params[k])
			parts = append(parts, k+"="+time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339))
			continue
		}
		parts = append(parts, k+"="+valueText(ev.Params[k]))
	}
	return strings.Join(parts, ", ")
}
