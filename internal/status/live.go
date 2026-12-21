package status

import (
	"context"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// LiveSource builds home-page snapshots from the running supervisor and the
// stored sample history. It is used by the server in demo mode; tests can
// substitute any Source.
type LiveSource struct {
	Supervisor *driver.Supervisor
	DB         *store.DB
	Origin     driver.Origin
	Demo       bool
	Location   *time.Location
	Interval   time.Duration
	Clock      clock.Clock

	mu              sync.Mutex
	gridOutageSince time.Time
}

// NewLiveSource creates a live snapshot source.
func NewLiveSource(sup *driver.Supervisor, db *store.DB, origin driver.Origin, demo bool, loc *time.Location, interval time.Duration, clk clock.Clock) *LiveSource {
	if loc == nil {
		loc = time.UTC
	}
	if interval <= 0 {
		interval = history.DefaultInterval
	}
	if clk == nil {
		clk = clock.Real{}
	}
	return &LiveSource{Supervisor: sup, DB: db, Origin: origin, Demo: demo, Location: loc, Interval: interval, Clock: clk}
}

// Snapshot implements Source.
func (s *LiveSource) Snapshot(ctx context.Context) (Input, error) {
	now := s.Clock.Now()
	in := Input{Now: now, Demo: s.Demo, Values: map[metric.ID]float64{}, StaleAfter: 15 * time.Second, DisconnectedAfter: 2 * time.Minute}

	if s.Supervisor != nil {
		for _, st := range s.Supervisor.Snapshot() {
			dev := Device{ID: st.Config.ID, Name: st.Config.Name, Source: st.Info.Kind, State: st.Status.State, LastSuccess: st.Status.LastSuccess, Err: st.Status.Err}
			if st.Latest != nil {
				if dev.Source == "" {
					dev.Source = st.Latest.Source
				}
				for id, v := range st.Latest.Values {
					in.Values[id] = v
				}
			}
			in.Devices = append(in.Devices, dev)
		}
	}

	// With no configured devices in real mode there is nothing to show, even
	// if old samples remain in the database from a previous configuration.
	if s.Supervisor != nil && len(in.Devices) == 0 && !s.Demo {
		return in, nil
	}

	// After a restart the supervisor may not have polled yet; the last stored
	// samples are still the honest current state, marked with their age.
	if s.DB != nil {
		hadLiveValues := len(in.Values) > 0
		snaps, err := history.Latest(ctx, s.DB, s.Origin)
		if err != nil {
			return Input{}, err
		}
		for _, snap := range snaps {
			if !hadLiveValues {
				for id, v := range snap.Values {
					in.Values[id] = v
				}
			}
			found := false
			for i := range in.Devices {
				if in.Devices[i].Source == snap.Source {
					if in.Devices[i].LastSuccess.IsZero() {
						in.Devices[i].LastSuccess = snap.At
					}
					found = true
					break
				}
			}
			if !found && len(in.Devices) == 0 {
				in.Devices = append(in.Devices, Device{ID: string(snap.Source), Source: snap.Source, State: driver.StateDisconnected, LastSuccess: snap.At})
			}
		}
	}

	gp, gpOK := in.Values[metric.GridPresent]
	warnings, hasWarnings := in.Values[metric.InvWarnings]
	outage := (gpOK && gp == 0) || (hasWarnings && int(warnings)&metric.WarnGridLost != 0)
	s.mu.Lock()
	if outage && s.gridOutageSince.IsZero() {
		s.gridOutageSince = now
	}
	if !outage {
		s.gridOutageSince = time.Time{}
	}
	in.GridOutageSince = s.gridOutageSince
	s.mu.Unlock()

	if s.DB != nil {
		dayStart := startOfDay(now, s.Location)
		totals, err := history.EnergyBetween(ctx, s.DB, dayStart, now, s.Origin, s.Interval)
		if err != nil {
			return Input{}, err
		}
		in.Production = EnergyValue{Available: totals.Production.Available, Wh: totals.Production.Wh}
		in.Consumption = EnergyValue{Available: totals.Consumption.Available, Wh: totals.Consumption.Wh}
		in.GridImport = EnergyValue{Available: totals.GridImport.Available, Wh: totals.GridImport.Wh}

		if len(in.Values) > 0 {
			res, err := history.History(ctx, s.DB, history.HistoryOptions{
				Metric:     metric.OutputPower,
				From:       now.Add(-15 * time.Minute),
				To:         now,
				Resolution: history.ResolutionDetail,
				Origin:     s.Origin,
				Interval:   s.Interval,
			})
			if err != nil {
				return Input{}, err
			}
			if len(res.Points) >= 2 {
				var sum float64
				for _, p := range res.Points {
					sum += p.Value
				}
				in.AvgLoadW = sum / float64(len(res.Points))
				in.AvgLoadKnown = true
			}
		}
	}
	return in, nil
}

func startOfDay(now time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}
