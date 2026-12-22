package web

import (
	"context"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
)

type batteryCellView struct {
	Number  int
	Label   string
	Voltage string
	Value   float64
	Max     float64
	Highest bool
	Lowest  bool
}

type batteryStatView struct {
	Label string
	Value string
}

type batteryNowView struct {
	HasSOC bool
	SOC    string
	Status string
	Rows   []batteryStatView
}

type batteryView struct {
	HasBattery        bool
	Now               batteryNowView
	HasCells          bool
	CellsSummary      string
	DeltaSentence     string
	Cells             []batteryCellView
	HasTemps          bool
	TempSummary       string
	Temps             []batteryStatView
	HasHealth         bool
	SOH               string
	SOHSentence       string
	Cycles            string
	CyclesSentence    string
	HasSwitches       bool
	Switches          []batteryStatView
	BalancingSentence string
	Trend             batteryTrendView
}

func (w *Web) latestValues(ctx context.Context) (map[metric.ID]float64, time.Time, error) {
	if w.opts.Home != nil {
		in, err := w.opts.Home.Snapshot(ctx)
		if err == nil && len(in.Values) > 0 {
			values := make(map[metric.ID]float64, len(in.Values))
			for id, v := range in.Values {
				values[id] = v
			}
			var latest time.Time
			for _, dev := range in.Devices {
				if dev.LastSuccess.After(latest) {
					latest = dev.LastSuccess
				}
			}
			if latest.IsZero() && w.auth != nil && w.auth.DB() != nil {
				if snaps, lerr := history.Latest(ctx, w.auth.DB(), w.dataOrigin(ctx)); lerr == nil {
					for _, snap := range snaps {
						if snap.At.After(latest) {
							latest = snap.At
						}
					}
				}
			}
			if latest.IsZero() {
				latest = in.Now
			}
			return values, latest, nil
		}
	}
	if w.auth == nil || w.auth.DB() == nil {
		return nil, time.Time{}, nil
	}
	origin := w.dataOrigin(ctx)
	snaps, err := history.Latest(ctx, w.auth.DB(), origin)
	if err != nil {
		return nil, time.Time{}, err
	}
	values := map[metric.ID]float64{}
	var latest time.Time
	for _, snap := range snaps {
		if snap.At.After(latest) {
			latest = snap.At
		}
		for id, v := range snap.Values {
			values[id] = v
		}
	}
	return values, latest, nil
}

func (w *Web) handleBattery(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	rangeKey := r.URL.Query().Get("range")
	if rangeKey == "" {
		rangeKey = "24h"
	}
	var def batteryTrendRangeDef
	rangeOK := false
	for _, candidate := range batteryTrendRanges {
		if candidate.Key == rangeKey {
			def = candidate
			rangeOK = true
			break
		}
	}
	if !rangeOK {
		w.renderError(wr, r, user, http.StatusBadRequest, "battery.trend.bad_range")
		return
	}
	values, now, err := w.latestValues(r.Context())
	if err != nil {
		w.opts.Log.Error("battery snapshot", "err", err)
		w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
		return
	}
	p := w.r.NewPage(r, w.opts.Location, "battery.title")
	p.Current = "battery"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	p.Scripts = []string{"js/chart.js"}
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}
	view := buildBatteryView(p.L, values, now, w.opts.Location)
	if view.HasBattery {
		wallNow := time.Now()
		from := wallNow.Add(-def.Duration)
		trend, err := w.buildBatteryTrend(r.Context(), p.L, values, wallNow, rangeKey, from, wallNow)
		if err != nil {
			w.opts.Log.Error("battery trend", "err", err)
			w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
			return
		}
		trend.LastData = lastDataLine(p.L, now)
		trend.ZoneName = p.L.LocationName()
		view.Trend = trend
	}
	p.Data = view
	w.r.Render(wr, http.StatusOK, "battery", p)
}

func buildBatteryView(l i18nLocalizer, values map[metric.ID]float64, _ time.Time, _ *time.Location) batteryView {
	var v batteryView
	for id := range values {
		if _, ok := metric.CellNumber(id); ok {
			v.HasBattery = true
		}
		switch id {
		case metric.BMSSOC, metric.BMSSOH, metric.BMSVoltage, metric.BMSRemainingAh, metric.BMSCapacityAh,
			metric.BMSCycles, metric.BMSAlarms, metric.BMSBalancing, metric.BMSChargeMOSFET, metric.BMSDischMOSFET,
			metric.BMSTempMOSFET, metric.BMSTempBalancer, metric.BMSTempPack1, metric.BMSTempPack2:
			v.HasBattery = true
		}
	}

	if soc, ok := values[metric.BMSSOC]; ok {
		v.Now.HasSOC = true
		v.Now.SOC = l.Number(soc, 0)
	}
	power, hasPower := values[metric.BMSPower]
	current, hasCurrent := values[metric.BMSCurrent]
	charging, discharging := false, false
	switch {
	case hasPower:
		charging = power > metric.BatteryIdleWatts
		discharging = power < -metric.BatteryIdleWatts
	case hasCurrent:
		charging = current > metric.BatteryIdleAmperes
		discharging = current < -metric.BatteryIdleAmperes
	default:
		if charge, ok := values[metric.InvBattCharge]; ok && charge > 0.05 {
			charging = true
		}
		if disch, ok := values[metric.InvBattDisch]; ok && disch > 0.05 {
			discharging = true
		}
	}
	switch {
	case charging:
		v.Now.Status = l.T("battery.now.status_charging")
	case discharging:
		v.Now.Status = l.T("battery.now.status_discharging")
	case v.Now.HasSOC || hasPower || hasCurrent:
		v.Now.Status = l.T("battery.now.status_idle")
	}
	if voltage, ok := values[metric.BMSVoltage]; ok {
		v.Now.Rows = append(v.Now.Rows, batteryStatView{
			Label: l.T("battery.now.voltage"), Value: l.Quantity(voltage, 2, "V"),
		})
	}
	if hasPower {
		v.Now.Rows = append(v.Now.Rows, batteryStatView{
			Label: l.T("battery.now.power"),
			Value: batteryFlowText(l, power, 0, "W", "battery"),
		})
	} else if hasCurrent {
		v.Now.Rows = append(v.Now.Rows, batteryStatView{
			Label: l.T("battery.now.current"),
			Value: batteryFlowText(l, current, 1, "A", "battery"),
		})
	}
	if remaining, ok := values[metric.BMSRemainingAh]; ok {
		remainingText := l.Quantity(remaining, 1, "Ah")
		if capacity, capOK := values[metric.BMSCapacityAh]; capOK {
			remainingText = l.T("battery.now.remaining_of",
				"remaining", remainingText, "capacity", l.Quantity(capacity, 0, "Ah"))
		}
		v.Now.Rows = append(v.Now.Rows, batteryStatView{
			Label: l.T("battery.now.remaining"), Value: remainingText,
		})
	}

	type cell struct {
		n int
		v float64
	}
	var cells []cell
	for id, value := range values {
		if n, ok := metric.CellNumber(id); ok {
			cells = append(cells, cell{n: n, v: value})
		}
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].n < cells[j].n })
	if len(cells) > 0 {
		v.HasCells = true
		minV, maxV := cells[0].v, cells[0].v
		for _, c := range cells[1:] {
			if c.v < minV {
				minV = c.v
			}
			if c.v > maxV {
				maxV = c.v
			}
		}
		for _, c := range cells {
			v.Cells = append(v.Cells, batteryCellView{
				Number: c.n, Label: l.T("battery.cell_label", "n", c.n),
				Voltage: l.Quantity(c.v, 3, "V"), Value: c.v, Max: 4,
				Highest: maxV > minV && c.v == maxV, Lowest: maxV > minV && c.v == minV,
			})
		}
		minStr := l.Quantity(minV, 3, "V")
		maxStr := l.Quantity(maxV, 3, "V")
		v.CellsSummary = l.T("battery.cells_summary", "count", len(cells), "min", minStr, "max", maxStr)
		delta := maxV - minV
		if reported, ok := values[metric.BMSCellDelta]; ok {
			delta = reported
		}
		deltaText := l.Number(delta, 3)
		if delta >= 0.05 {
			v.DeltaSentence = l.T("battery.delta_imbalanced", "delta", deltaText)
		} else {
			v.DeltaSentence = l.T("battery.delta_balanced", "delta", deltaText)
		}
	}

	type tempSpec struct {
		id  metric.ID
		key string
	}
	tempSpecs := []tempSpec{
		{metric.BMSTempMOSFET, "battery.temp.mosfet"},
		{metric.BMSTempBalancer, "battery.temp.balancer"},
		{metric.BMSTempPack1, "battery.temp.pack1"},
		{metric.BMSTempPack2, "battery.temp.pack2"},
	}
	var warmest float64
	firstTemp := true
	for _, spec := range tempSpecs {
		val, ok := values[spec.id]
		if !ok {
			continue
		}
		v.HasTemps = true
		v.Temps = append(v.Temps, batteryStatView{Label: l.T(spec.key), Value: l.Quantity(val, 1, "°C")})
		if firstTemp || val > warmest {
			warmest = val
			firstTemp = false
		}
	}
	if v.HasTemps {
		v.TempSummary = l.T("battery.temp_summary", "temp", l.Quantity(warmest, 1, "°C"))
	}

	if soh, ok := values[metric.BMSSOH]; ok {
		v.HasHealth = true
		val := l.Quantity(soh, 0, "%")
		v.SOH = val
		v.SOHSentence = l.T("battery.soh_sentence", "soh", val)
	}
	if cycles, ok := values[metric.BMSCycles]; ok {
		v.HasHealth = true
		v.Cycles = l.Number(cycles, 0)
		v.CyclesSentence = l.T("battery.cycles_sentence", "count", int(math.Round(cycles)))
	}

	if charge, ok := values[metric.BMSChargeMOSFET]; ok {
		v.HasSwitches = true
		state := l.T("battery.blocked")
		if charge != 0 {
			state = l.T("battery.allowed")
		}
		v.Switches = append(v.Switches, batteryStatView{Label: l.T("battery.mosfet_charge"), Value: state})
	}
	if discharge, ok := values[metric.BMSDischMOSFET]; ok {
		v.HasSwitches = true
		state := l.T("battery.blocked")
		if discharge != 0 {
			state = l.T("battery.allowed")
		}
		v.Switches = append(v.Switches, batteryStatView{Label: l.T("battery.mosfet_discharge"), Value: state})
	}
	if balancing, ok := values[metric.BMSBalancing]; ok {
		v.HasSwitches = true
		if balancing != 0 {
			v.BalancingSentence = l.T("battery.balancing_on")
		} else {
			v.BalancingSentence = l.T("battery.balancing_off")
		}
	}
	return v
}
