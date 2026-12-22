package web

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
)

type cardFieldView struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
}

type cardView struct {
	Kind    string          `json:"kind"`
	Icon    string          `json:"icon"`
	Title   string          `json:"title"`
	Value   string          `json:"value"`
	Unit    string          `json:"unit"`
	Caption string          `json:"caption"`
	Term    string          `json:"term,omitempty"`
	ID      string          `json:"id"`
	Runtime string          `json:"runtime,omitempty"`
	Fields  []cardFieldView `json:"fields,omitempty"`
}

type notConnectedView struct {
	Kind       string `json:"kind"`
	Icon       string `json:"icon"`
	Title      string `json:"title"`
	ActionHref string `json:"-"`
}

type flowEdgeView struct {
	Known   bool   `json:"known"`
	Active  bool   `json:"active"`
	Width   int    `json:"width"`
	Rate    string `json:"rate"`
	Reverse bool   `json:"reverse"`
	Label   string `json:"label"`
}

type flowView struct {
	Title         string       `json:"title"`
	Alt           string       `json:"alt"`
	Solar         flowEdgeView `json:"solar"`
	Home          flowEdgeView `json:"home"`
	Batt          flowEdgeView `json:"battery"`
	Grid          flowEdgeView `json:"grid"`
	InverterKnown bool         `json:"inverter_known"`
	BattKnown     bool         `json:"battery_known"`
}

type deviceStatusView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	State      string `json:"state"`
	StateLabel string `json:"state_label"`
	Pill       string `json:"pill"`
	Error      string `json:"error"`
}

type homeView struct {
	ConditionText string             `json:"condition_text"`
	StatusLevel   string             `json:"status_level"`
	StatusIcon    string             `json:"status_icon"`
	LevelLabel    string             `json:"level_label"`
	UpdatedText   string             `json:"updated_text"`
	Demo          bool               `json:"demo"`
	Stale         bool               `json:"stale"`
	Disconnected  bool               `json:"disconnected"`
	HasData       bool               `json:"has_data"`
	NoDevices     bool               `json:"no_devices"`
	CanSetup      bool               `json:"-"`
	Flow          flowView           `json:"flow"`
	Cards         []cardView         `json:"cards"`
	Unconnected   []notConnectedView `json:"unconnected,omitempty"`
	Devices       []deviceStatusView `json:"devices"`
}

type learnData struct {
	Terms []string
}

func (w *Web) homeRefresh() time.Duration {
	if w.opts.HomeRefresh > 0 {
		return w.opts.HomeRefresh
	}
	return time.Second
}

func (w *Web) homeReport(r *http.Request) (status.Report, error) {
	if w.opts.Home == nil {
		return status.Analyze(status.Input{Now: time.Now()}), nil
	}
	in, err := w.opts.Home.Snapshot(r.Context())
	if err != nil {
		return status.Report{}, err
	}
	if in.Now.IsZero() {
		in.Now = time.Now()
	}
	return status.Analyze(in), nil
}

func (w *Web) renderHome(wr http.ResponseWriter, r *http.Request, user auth.User) {
	report, err := w.homeReport(r)
	if err != nil {
		w.opts.Log.Error("home snapshot", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	r = withPagePrefs(r, user.Language, user.Timezone)
	p := w.r.NewPage(r, w.opts.Location, "home.title")
	p.User = newPageUser(p.L, user)
	p.Current = "home"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	p.Scripts = []string{"js/home.js"}
	p.MainClass = "main--home"
	view := buildHomeView(p.L, report, user.IsAdmin())
	view.CanSetup = user.IsAdmin()
	p.Data = view
	if report.Demo {
		p.Banners = append(p.Banners, DemoBanner(p.L))
	}
	if report.Disconnected {
		device := p.L.T("home.device_generic")
		for _, d := range report.Devices {
			age := report.Now.Sub(d.LastSuccess)
			if d.State == driver.StateDisconnected || d.LastSuccess.IsZero() || age > 2*time.Minute {
				if d.Name != "" {
					device = d.Name
				}
				break
			}
		}
		p.Banners = append(p.Banners, DisconnectedBanner(p.L, device))
	} else if report.Stale {
		p.Banners = append(p.Banners, StaleBanner(p.L, report.StaleAge))
	}
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	w.r.Render(wr, http.StatusOK, "home", p)
}

func (w *Web) handleLearn(wr http.ResponseWriter, r *http.Request, user auth.User) {
	p := w.r.NewPage(r, w.opts.Location, "learn.title")
	p.Current = "learn"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	p.Data = learnData{Terms: append([]string(nil), i18n.GlossaryTerms...)}
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	w.r.Render(wr, http.StatusOK, "learn", p)
}

func (w *Web) handleHomeStream(wr http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(wr)
	_ = rc.SetWriteDeadline(time.Time{})
	h := wr.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	_, _ = fmt.Fprint(wr, "retry: 3000\n\n")
	_ = rc.Flush()

	send := func() bool {
		report, err := w.homeReport(r)
		if err != nil {
			w.opts.Log.Error("home stream snapshot", "err", err)
			return true
		}
		p := w.r.NewPage(r, w.opts.Location, "")
		view := buildHomeView(p.L, report, currentRouteIdentity(r).user.IsAdmin())
		raw, err := json.Marshal(view)
		if err != nil {
			w.opts.Log.Error("home stream marshal", "err", err)
			return true
		}
		if _, err := fmt.Fprintf(wr, "event: update\ndata: %s\n\n", raw); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send() {
		return
	}
	ticker := time.NewTicker(w.homeRefresh())
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

func localizeCondition(l i18n.Localizer, c status.Condition) string {
	args := make([]any, 0, len(c.Params)*2)
	for name, value := range c.Params {
		switch v := value.(type) {
		case time.Time:
			value = l.Time(v)
		case time.Duration:
			value = l.Duration(v)
		}
		args = append(args, name, value)
	}
	return l.T(c.Key, args...)
}

func levelKey(level status.Level) string {
	switch level {
	case status.LevelOK:
		return "status.level_ok"
	case status.LevelDanger:
		return "status.level_danger"
	default:
		return "status.level_warn"
	}
}

func formatUpdated(l i18n.Localizer, report status.Report) string {
	if report.LastUpdate.IsZero() {
		return l.T("home.updated_none")
	}
	age := report.Now.Sub(report.LastUpdate)
	if age < 0 {
		age = 0
	}
	if age < time.Minute {
		secs := int(age / time.Second)
		if secs < 1 {
			secs = 1
		}
		return l.T("home.updated_seconds", "count", secs)
	}
	return l.T("home.updated_duration", "age", l.Duration(age))
}

func modeLabel(l i18n.Localizer, mode int, known bool) string {
	if !known {
		return l.T("home.mode.unknown")
	}
	switch mode {
	case metric.ModeStandby:
		return l.T("home.mode.standby")
	case metric.ModeGrid:
		return l.T("home.mode.grid")
	case metric.ModeBattery:
		return l.T("home.mode.battery")
	case metric.ModeFault:
		return l.T("home.mode.fault")
	default:
		return l.T("home.mode.unknown")
	}
}

func edgeRate(power float64) string {
	switch {
	case power < 200:
		return "slow"
	case power < 800:
		return "medium"
	default:
		return "fast"
	}
}

func edgeWidth(active bool, power float64) int {
	if !active {
		return 0
	}
	w := 2 + int(math.Min(6, math.Abs(power)/300))
	if w < 2 {
		w = 2
	}
	return w
}

func deviceErrorText(l i18n.Localizer, raw string) string {
	msg := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case msg == "" || msg == "not connected yet":
		return ""
	case strings.Contains(msg, "already connected") || strings.Contains(msg, "another client"):
		return l.T("home.device.error_in_use")
	case strings.Contains(msg, "no ant bms service"):
		return l.T("home.device.error_not_ant")
	case strings.Contains(msg, "bluetooth device not found") || strings.Contains(msg, "does not exist"):
		return l.T("home.device.error_not_found")
	case strings.Contains(msg, "did not answer"):
		return l.T("home.device.error_timeout")
	case strings.Contains(msg, "unknown driver"):
		return l.T("home.device.error_unknown_driver")
	case strings.Contains(msg, "system d-bus") || strings.Contains(msg, "bluez") || strings.Contains(msg, "bluetooth scanner"):
		return l.T("home.device.error_bluetooth")
	case strings.Contains(msg, "serial port") || strings.Contains(msg, "cannot open serial"):
		return l.T("home.device.error_serial")
	default:
		return l.T("home.device.error_generic")
	}
}

func buildDeviceStatuses(l i18n.Localizer, report status.Report) []deviceStatusView {
	if len(report.Devices) == 0 {
		return nil
	}
	out := make([]deviceStatusView, 0, len(report.Devices))
	for _, d := range report.Devices {
		name := d.Name
		if name == "" {
			name = d.ID
		}
		state := "disconnected"
		labelKey := "home.device.state_disconnected"
		pill := "danger"
		switch {
		case d.State == driver.StateConnected:
			state, labelKey, pill = "connected", "home.device.state_connected", "ok"
		case d.State == driver.StateStale:
			state, labelKey, pill = "stale", "home.device.state_stale", "warn"
		case d.State == driver.StateDisconnected && d.LastSuccess.IsZero() && (d.Err == "" || d.Err == "not connected yet"):
			state, labelKey, pill = "connecting", "home.device.state_connecting", "info"
		}
		errText := deviceErrorText(l, d.Err)
		if state == "connecting" && errText == "" {
			errText = l.T("home.device.connecting_hint")
		}
		out = append(out, deviceStatusView{
			ID: d.ID, Name: name, State: state, StateLabel: l.T(labelKey), Pill: pill, Error: errText,
		})
	}
	return out
}

func hasInverterData(values map[metric.ID]float64) bool {
	for _, id := range []metric.ID{
		metric.GridVoltage, metric.GridFrequency, metric.GridPresent,
		metric.OutputVoltage, metric.OutputFrequency, metric.OutputPower,
		metric.OutputApparent, metric.OutputLoad, metric.PVVoltage,
		metric.PVCurrent, metric.PVPower, metric.InvBattVoltage,
		metric.InvBattCharge, metric.InvBattDisch, metric.InvBattSOC,
		metric.InvTemperature, metric.InvMode, metric.InvWarnings, metric.InvFaultCode,
	} {
		if _, ok := values[id]; ok {
			return true
		}
	}
	return false
}

func hasBatteryData(values map[metric.ID]float64) bool {
	for id := range values {
		if _, ok := metric.CellNumber(id); ok {
			return true
		}
	}
	for _, id := range []metric.ID{
		metric.BMSSOC, metric.BMSVoltage, metric.BMSCurrent, metric.BMSPower,
		metric.BMSSOH, metric.BMSRemainingAh, metric.BMSCapacityAh, metric.BMSCycles,
		metric.BMSCellDelta, metric.BMSTempMOSFET, metric.BMSTempBalancer,
		metric.BMSTempPack1, metric.BMSTempPack2,
	} {
		if _, ok := values[id]; ok {
			return true
		}
	}
	return false
}

func batteryMaxTemp(values map[metric.ID]float64) (float64, bool) {
	var max float64
	found := false
	for _, id := range []metric.ID{
		metric.BMSTempMOSFET, metric.BMSTempPack1, metric.BMSTempPack2, metric.BMSTempBalancer,
	} {
		if v, ok := values[id]; ok {
			if !found || v > max {
				max = v
				found = true
			}
		}
	}
	return max, found
}

func batteryCellDelta(values map[metric.ID]float64) (float64, bool) {
	if delta, ok := values[metric.BMSCellDelta]; ok {
		return delta, true
	}
	minV, maxV := 0.0, 0.0
	found := false
	for id, v := range values {
		if _, ok := metric.CellNumber(id); !ok {
			continue
		}
		if !found {
			minV, maxV, found = v, v, true
			continue
		}
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	if !found {
		return 0, false
	}
	return maxV - minV, true
}

func batteryFlowText(l i18nLocalizer, value float64, decimals int, unit, scope string) string {
	threshold := metric.BatteryIdleWatts
	if unit == "A" {
		threshold = metric.BatteryIdleAmperes
	}
	charging := value > threshold
	discharging := value < -threshold
	if discharging {
		value = -value
	}
	formatted := l.Quantity(value, decimals, unit)
	switch {
	case charging && scope == "battery":
		return l.T("battery.now.charging_power", "value", formatted)
	case charging:
		return l.T("home.card.power_charging", "value", formatted)
	case discharging && scope == "battery":
		return l.T("battery.now.discharging_power", "value", formatted)
	case discharging:
		return l.T("home.card.power_discharging", "value", formatted)
	default:
		return l.Quantity(value, decimals, unit)
	}
}

func buildHomeView(l i18n.Localizer, report status.Report, admin bool) homeView {
	v := homeView{
		ConditionText: localizeCondition(l, report.Condition),
		StatusLevel:   string(report.Condition.Level),
		StatusIcon:    report.Condition.Icon,
		LevelLabel:    l.T(levelKey(report.Condition.Level)),
		UpdatedText:   formatUpdated(l, report),
		Demo:          report.Demo,
		Stale:         report.Stale,
		Disconnected:  report.Disconnected,
		HasData:       len(report.Values) > 0,
		NoDevices:     !report.Demo && len(report.Devices) == 0,
		Devices:       buildDeviceStatuses(l, report),
	}

	pv, pvOK := report.Value(metric.PVPower)
	load, loadOK := report.Value(metric.OutputPower)
	voltage, voltageOK := report.Value(metric.BMSVoltage)
	if !voltageOK {
		voltage, voltageOK = report.Value(metric.InvBattVoltage)
	}

	// Cards are only built for metrics the drivers actually reported.
	if pvOK {
		caption := l.T("home.card.today_unavailable")
		if report.Production.Available {
			caption = l.T("home.card.today_solar", "energy", l.Energy(report.Production.Wh))
		}
		if report.SolarShareKnown {
			caption += " " + l.T("home.card.solar_share", "percent", l.Number(report.SolarSharePercent, 0))
		}
		v.Cards = append(v.Cards, cardView{
			Kind: "solar", Icon: "sun", Title: l.T("home.card.solar"),
			Value: l.Number(pv, 0), Unit: "W", Caption: caption, Term: "watt", ID: "card-solar",
		})
	}
	if loadOK {
		caption := l.T("home.card.today_unavailable")
		if report.Consumption.Available {
			caption = l.T("home.card.today_home", "energy", l.Energy(report.Consumption.Wh))
		}
		v.Cards = append(v.Cards, cardView{
			Kind: "load", Icon: "house", Title: l.T("home.card.home"),
			Value: l.Number(load, 0), Unit: "W", Caption: caption, Term: "watt", ID: "card-home",
		})
	}
	batteryKnown := report.SOCKnown || voltageOK || hasBatteryData(report.Values)
	if batteryKnown {
		icon := "battery-full"
		statusKey := "home.card.battery_idle"
		switch {
		case report.BatteryCharging:
			icon = "battery-charging"
			statusKey = "home.card.battery_charging"
		case report.BatteryDischarging:
			icon = "battery-low"
			statusKey = "home.card.battery_discharging"
		}
		caption := l.T(statusKey)
		runtimeText := ""
		if report.BatteryDischarging && report.RuntimeKnown {
			runtimeText = l.T("home.card.battery_runtime", "duration", l.Duration(report.Runtime))
		}
		value := l.Number(voltage, 2)
		unit := "V"
		term := "volt"
		if report.SOCKnown {
			value = l.Number(report.BatterySOC, 0)
			unit = "%"
			term = "soc"
		}
		fields := make([]cardFieldView, 0, 4)
		if report.SOCKnown && voltageOK {
			fields = append(fields, cardFieldView{
				Key: "voltage", Label: l.T("home.card.voltage"), Value: l.Quantity(voltage, 2, "V"),
			})
		}
		if power, ok := report.Value(metric.BMSPower); ok {
			fields = append(fields, cardFieldView{
				Key: "power", Label: l.T("home.card.power"),
				Value: batteryFlowText(l, power, 0, "W", "home"),
			})
		} else if current, ok := report.Value(metric.BMSCurrent); ok {
			fields = append(fields, cardFieldView{
				Key: "power", Label: l.T("home.card.current"),
				Value: batteryFlowText(l, current, 1, "A", "home"),
			})
		}
		if maxTemp, ok := batteryMaxTemp(report.Values); ok {
			fields = append(fields, cardFieldView{
				Key: "temp", Label: l.T("home.card.temp_max"), Value: l.Quantity(maxTemp, 1, "°C"),
			})
		}
		if delta, ok := batteryCellDelta(report.Values); ok {
			fields = append(fields, cardFieldView{
				Key: "cell_delta", Label: l.T("home.card.cell_delta"), Value: l.Quantity(delta, 3, "V"),
			})
		}
		v.Cards = append(v.Cards, cardView{
			Kind: "battery", Icon: icon, Title: l.T("home.card.battery"),
			Value: value, Unit: unit, Caption: caption, Term: term, ID: "card-battery",
			Runtime: runtimeText, Fields: fields,
		})
	}
	if report.GridPresentKnown || report.ModeKnown {
		value := l.T("home.mode.unknown")
		if report.GridPresentKnown {
			if report.GridPresent {
				value = l.T("home.card.grid_connected")
			} else {
				value = l.T("home.card.grid_outage")
			}
		}
		caption := ""
		if report.ModeKnown {
			caption = l.T("home.card.grid_mode", "mode", modeLabel(l, report.InverterMode, true))
		}
		v.Cards = append(v.Cards, cardView{
			Kind: "grid", Icon: "plug", Title: l.T("home.card.grid"),
			Value: value, Unit: "", Caption: caption, Term: "", ID: "card-grid",
		})
	}

	inverterKnown := hasInverterData(report.Values)
	actionHref := ""
	if admin {
		actionHref = "/settings#settings-devices-heading"
	}
	if !pvOK {
		v.Unconnected = append(v.Unconnected, notConnectedView{
			Kind: "solar", Icon: "sun", Title: l.T("home.card.solar"), ActionHref: actionHref,
		})
	}
	if !inverterKnown {
		v.Unconnected = append(v.Unconnected, notConnectedView{
			Kind: "inverter", Icon: "gauge", Title: l.T("home.flow.inverter"), ActionHref: actionHref,
		})
	}
	if !report.GridPresentKnown {
		v.Unconnected = append(v.Unconnected, notConnectedView{
			Kind: "grid", Icon: "plug", Title: l.T("home.card.grid"), ActionHref: actionHref,
		})
	}

	// Flow diagram. Each edge carries its own translated label plus the visual
	// encoding (width and animation rate) derived from the current power.
	var battW float64
	battOK := false
	if bp, ok := report.Value(metric.BMSPower); ok {
		battW, battOK = bp, true
	} else if volt, vOK := report.Value(metric.InvBattVoltage); vOK {
		charge, cOK := report.Value(metric.InvBattCharge)
		disch, dOK := report.Value(metric.InvBattDisch)
		if (cOK || dOK) && volt > 0 {
			battW = (charge - disch) * volt
			battOK = true
		}
	}
	var gridW float64
	gridOK := false
	if report.GridPresentKnown && report.GridPresent && loadOK && pvOK && battOK {
		gridW = math.Max(0, load-pv+battW)
		gridOK = true
	}
	if !report.GridPresentKnown || !report.GridPresent {
		gridW = 0
		gridOK = report.GridPresentKnown
	}

	solarActive := pvOK && pv > 1
	homeActive := loadOK && load > 1
	battActive := battOK && math.Abs(battW) > metric.BatteryIdleWatts
	gridActive := gridOK && gridW > 1

	solarLabel := ""
	if pvOK {
		solarLabel = l.T("home.flow.solar_power", "power", l.Power(pv))
	}
	homeLabel := ""
	if loadOK {
		homeLabel = l.T("home.flow.home_power", "power", l.Power(load))
	}
	battLabel := ""
	if battOK {
		battLabel = l.T("home.flow.battery_idle")
		if battActive {
			if battW > 0 {
				battLabel = l.T("home.flow.battery_charge", "power", l.Power(battW))
			} else {
				battLabel = l.T("home.flow.battery_discharge", "power", l.Power(-battW))
			}
		}
	}
	gridKnown := report.GridPresentKnown || gridOK
	gridLabel := ""
	if gridKnown {
		gridLabel = l.T("home.flow.grid_power", "power", l.Power(gridW))
		if report.GridPresentKnown && !report.GridPresent {
			gridLabel = l.T("home.flow.grid_absent")
		} else if !gridOK {
			gridLabel = l.T("home.flow.grid_connected")
		}
	}
	parts := make([]string, 0, 4)
	for _, label := range []string{solarLabel, homeLabel, battLabel, gridLabel} {
		if label != "" {
			parts = append(parts, label)
		}
	}
	v.Flow = flowView{
		Title:         l.T("home.flow.title"),
		Alt:           l.T("home.flow.alt_prefix", "parts", strings.Join(parts, ", ")),
		Solar:         flowEdgeView{Known: pvOK, Active: solarActive, Width: edgeWidth(solarActive, pv), Rate: edgeRate(pv), Label: solarLabel},
		Home:          flowEdgeView{Known: loadOK, Active: homeActive, Width: edgeWidth(homeActive, load), Rate: edgeRate(load), Label: homeLabel},
		Batt:          flowEdgeView{Known: battOK, Active: battActive, Width: edgeWidth(battActive, battW), Rate: edgeRate(math.Abs(battW)), Reverse: battW < 0, Label: battLabel},
		Grid:          flowEdgeView{Known: gridKnown, Active: gridActive, Width: edgeWidth(gridActive, gridW), Rate: edgeRate(gridW), Label: gridLabel},
		InverterKnown: inverterKnown,
		BattKnown:     batteryKnown,
	}
	return v
}

func flowClasses(edge flowEdgeView) string {
	var b strings.Builder
	b.WriteString("flow-edge")
	if edge.Active {
		b.WriteString(" flow-edge--active flow-edge--")
		b.WriteString(edge.Rate)
	}
	if edge.Reverse {
		b.WriteString(" flow-edge--reverse")
	}
	return b.String()
}
