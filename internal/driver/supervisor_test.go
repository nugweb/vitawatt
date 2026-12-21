package driver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/metric"
)

var errBoom = errors.New("device not answering")

// control scripts a fake device and counts what the supervisor does to it.
type control struct {
	mu     sync.Mutex
	polls  int
	opens  int
	closes int
	// poll decides the result of poll number n (1-based).
	poll func(n int) (map[metric.ID]float64, error)
	// open can fail a connection attempt.
	open func(n int) error
	caps Capabilities
}

type fakeDriver struct{ c *control }

func (f fakeDriver) Info() Info {
	return Info{Driver: "fake", Kind: metric.Inverter, Support: Experimental, Model: "Fake 1"}
}
func (f fakeDriver) Capabilities() Capabilities { return f.c.caps }
func (f fakeDriver) Close() error {
	f.c.mu.Lock()
	f.c.closes++
	f.c.mu.Unlock()
	return nil
}
func (f fakeDriver) Poll(context.Context) (map[metric.ID]float64, error) {
	f.c.mu.Lock()
	f.c.polls++
	n := f.c.polls
	poll := f.c.poll
	f.c.mu.Unlock()
	return poll(n)
}

func (c *control) factory(context.Context, Config) (Driver, error) {
	c.mu.Lock()
	c.opens++
	n := c.opens
	open := c.open
	c.mu.Unlock()
	if open != nil {
		if err := open(n); err != nil {
			return nil, err
		}
	}
	return fakeDriver{c}, nil
}

func (c *control) counts() (polls, opens, closes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.polls, c.opens, c.closes
}

type harness struct {
	t        *testing.T
	clk      *clock.Fake
	ctl      *control
	sup      *Supervisor
	readings *subscriber[Reading]
	statuses *subscriber[Status]
	cancel   context.CancelFunc
}

type subscriber[T any] struct{ ch <-chan T }

func (s *subscriber[T]) next(t *testing.T) T {
	t.Helper()
	select {
	case v := <-s.ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a published value")
		panic("unreachable")
	}
}

func (s *subscriber[T]) none(t *testing.T) {
	t.Helper()
	select {
	case v := <-s.ch:
		t.Fatalf("unexpected value published: %+v", v)
	case <-time.After(30 * time.Millisecond):
	}
}

func newHarness(t *testing.T, ctl *control) *harness {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC))
	reg := NewRegistry()
	reg.Register("fake", OriginSimulator, ctl.factory)
	sup := NewSupervisor(reg, Options{
		Clock: clk,
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	h := &harness{t: t, clk: clk, ctl: ctl, sup: sup}
	rs := sup.Readings().Subscribe(64)
	ss := sup.Statuses().Subscribe(64)
	h.readings, h.statuses = &subscriber[Reading]{rs.C()}, &subscriber[Status]{ss.C()}
	return h
}

func (h *harness) start() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.sup.Start(ctx)
	h.t.Cleanup(h.stop)
}

func (h *harness) stop() {
	if h.cancel != nil {
		h.cancel()
		h.sup.Wait()
		h.cancel = nil
	}
}

// step waits until the supervisor is sleeping, then lets d pass.
func (h *harness) step(d time.Duration) {
	h.t.Helper()
	h.clk.WaitForSleepers(1)
	h.clk.Advance(d)
}

func okValues() map[metric.ID]float64 {
	return map[metric.ID]float64{metric.PVPower: 420, metric.GridPresent: 1}
}

func basicCtl() *control {
	return &control{
		caps: Capabilities{Metrics: []metric.ID{metric.PVPower, metric.GridPresent}},
		poll: func(int) (map[metric.ID]float64, error) { return okValues(), nil },
	}
}

func TestFirstPollIsImmediateAndPublishesReadingAndStatus(t *testing.T) {
	h := newHarness(t, basicCtl())
	if err := h.sup.Add(Config{ID: "inv", Name: "Inverter", Driver: "fake"}); err != nil {
		t.Fatal(err)
	}
	h.start()

	r := h.readings.next(t)
	if r.Device != "inv" || r.Source != metric.Inverter || r.Origin != OriginSimulator {
		t.Errorf("reading = %+v", r)
	}
	if r.Values[metric.PVPower] != 420 {
		t.Errorf("values = %v", r.Values)
	}
	if !r.At.Equal(h.clk.Now()) {
		t.Errorf("reading time %v should be the clock's now %v", r.At, h.clk.Now())
	}
	st := h.statuses.next(t)
	if st.State != StateConnected || st.Device != "inv" || st.LastSuccess.IsZero() {
		t.Errorf("status = %+v", st)
	}
}

func TestPollsAgainAfterTheInterval(t *testing.T) {
	h := newHarness(t, basicCtl())
	_ = h.sup.Add(Config{ID: "inv", Driver: "fake", Interval: 5 * time.Second})
	h.start()
	first := h.readings.next(t)

	h.step(4 * time.Second)
	h.readings.none(t)
	h.step(time.Second)
	second := h.readings.next(t)
	if got := second.At.Sub(first.At); got != 5*time.Second {
		t.Errorf("readings were %v apart, want 5s", got)
	}
	h.statuses.next(t) // the initial connect
	h.statuses.none(t) // a second success is not a state change
}

func TestFailuresGoStaleThenDisconnectedThenRecover(t *testing.T) {
	ctl := basicCtl()
	ctl.poll = func(n int) (map[metric.ID]float64, error) {
		if n >= 2 && n <= 9 {
			return nil, errBoom
		}
		return okValues(), nil
	}
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "inv", Driver: "fake", Interval: 5 * time.Second})
	h.start()

	if st := h.statuses.next(t); st.State != StateConnected {
		t.Fatalf("first status = %+v", st)
	}
	h.readings.next(t)

	// Retry delays after the 5 s interval: 2, 4, 8, 16, 30, 30, 30 seconds.
	// Silence therefore reaches 5, 7, 11, 19, 35, 65, 95, 125 seconds.
	waits := []time.Duration{5, 2, 4, 8, 16, 30, 30, 30}
	var seen []State
	for _, w := range waits {
		h.step(w * time.Second)
		for {
			select {
			case st := <-h.statuses.ch:
				seen = append(seen, st.State)
				continue
			case <-time.After(40 * time.Millisecond):
			}
			break
		}
	}
	want := []State{StateStale, StateDisconnected}
	if len(seen) < 2 || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("state changes during the outage = %v, want %v first", seen, want)
	}

	// The next attempt succeeds and everything returns to normal.
	h.step(30 * time.Second)
	h.readings.next(t)
	if st := h.statuses.next(t); st.State != StateConnected || st.Err != "" {
		t.Errorf("after recovery status = %+v", st)
	}

	polls, opens, closes := ctl.counts()
	if polls < 10 || opens < 9 {
		t.Errorf("polls=%d opens=%d: the supervisor should reopen the device after every failure", polls, opens)
	}
	if closes < 8 {
		t.Errorf("closes=%d: failed connections must be closed", closes)
	}
}

func TestShortBlipDoesNotChangeStatus(t *testing.T) {
	ctl := basicCtl()
	ctl.poll = func(n int) (map[metric.ID]float64, error) {
		if n == 2 {
			return nil, errBoom
		}
		return okValues(), nil
	}
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "inv", Driver: "fake", Interval: 5 * time.Second})
	h.start()
	h.statuses.next(t)
	h.readings.next(t)

	h.step(5 * time.Second) // poll 2 fails
	h.step(2 * time.Second) // backoff, poll 3 succeeds
	h.readings.next(t)
	h.statuses.none(t)
}

func TestDeviceThatNeverAnswersIsDisconnectedWithItsError(t *testing.T) {
	ctl := basicCtl()
	ctl.open = func(int) error { return errors.New("no such device") }
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "bms", Driver: "fake"})
	h.start()

	h.clk.WaitForSleepers(1) // first open failed, now backing off
	snap := h.sup.Snapshot()
	if len(snap) != 1 || snap[0].Status.State != StateDisconnected || snap[0].Status.Err != "no such device" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap[0].Latest != nil || !snap[0].Status.LastSuccess.IsZero() {
		t.Errorf("a silent device has no latest reading: %+v", snap[0])
	}
	h.statuses.none(t) // it started disconnected, so nothing changed
}

func TestUnsupportedAndInvalidMetricsAreDropped(t *testing.T) {
	ctl := basicCtl()
	ctl.poll = func(int) (map[metric.ID]float64, error) {
		return map[metric.ID]float64{
			metric.PVPower:     100,
			metric.BMSSOC:      55,         // not in capabilities
			metric.GridPresent: math.NaN(), // not finite
			"made.up":          1,          // not a real metric
		}, nil
	}
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "inv", Driver: "fake"})
	h.start()

	r := h.readings.next(t)
	if len(r.Values) != 1 || r.Values[metric.PVPower] != 100 {
		t.Errorf("values = %v, want only pv.power", r.Values)
	}
}

func TestCellVoltagesFollowTheDeclaredCellCount(t *testing.T) {
	ctl := basicCtl()
	ctl.caps = Capabilities{Metrics: []metric.ID{metric.BMSSOC}, Cells: 2}
	ctl.poll = func(int) (map[metric.ID]float64, error) {
		return map[metric.ID]float64{
			metric.BMSSOC:         50,
			metric.CellVoltage(1): 3.3,
			metric.CellVoltage(2): 3.31,
			metric.CellVoltage(3): 3.32, // beyond the declared cell count
		}, nil
	}
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "bms", Driver: "fake"})
	h.start()
	r := h.readings.next(t)
	if len(r.Values) != 3 {
		t.Errorf("values = %v, want soc and two cells", r.Values)
	}
	if _, ok := r.Values[metric.CellVoltage(3)]; ok {
		t.Error("a cell beyond the declared count must be dropped")
	}
}

func TestSnapshotReportsInfoOriginAndLatest(t *testing.T) {
	h := newHarness(t, basicCtl())
	_ = h.sup.Add(Config{ID: "b", Name: "B", Driver: "fake"})
	_ = h.sup.Add(Config{ID: "a", Name: "A", Driver: "fake"})
	h.start()
	h.readings.next(t)
	h.readings.next(t)

	snap := h.sup.Snapshot()
	if len(snap) != 2 || snap[0].Config.ID != "a" || snap[1].Config.ID != "b" {
		t.Fatalf("snapshot should be sorted by ID: %+v", snap)
	}
	for _, d := range snap {
		if d.Info.Model != "Fake 1" || d.Origin != OriginSimulator || d.Latest == nil || d.Status.State != StateConnected {
			t.Errorf("device %s = %+v", d.Config.ID, d)
		}
		if d.Config.Interval != 5*time.Second {
			t.Errorf("default interval = %v, want 5s", d.Config.Interval)
		}
	}
}

func TestRemoveStopsPollingAndForgetsTheDevice(t *testing.T) {
	ctl := basicCtl()
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "inv", Driver: "fake"})
	h.start()
	h.readings.next(t)

	h.sup.Remove("inv")
	if len(h.sup.Snapshot()) != 0 {
		t.Error("a removed device must disappear from the snapshot")
	}
	h.stop() // waits for the loop to finish, proving Remove really stopped it
	if _, _, closes := ctl.counts(); closes != 1 {
		t.Errorf("closes = %d, want the driver closed once", closes)
	}
}

func TestAddAfterStartBeginsPollingImmediately(t *testing.T) {
	h := newHarness(t, basicCtl())
	h.start()
	if err := h.sup.Add(Config{ID: "late", Driver: "fake"}); err != nil {
		t.Fatal(err)
	}
	if r := h.readings.next(t); r.Device != "late" {
		t.Errorf("reading = %+v", r)
	}
	if err := h.sup.Add(Config{ID: "late", Driver: "fake"}); err == nil {
		t.Error("adding the same ID twice must fail")
	}
	if err := h.sup.Add(Config{Driver: "fake"}); err == nil {
		t.Error("a device without an ID must be rejected")
	}
}

func TestStoppingClosesTheDriver(t *testing.T) {
	ctl := basicCtl()
	h := newHarness(t, ctl)
	_ = h.sup.Add(Config{ID: "inv", Driver: "fake"})
	h.start()
	h.readings.next(t)
	h.stop()
	if _, _, closes := ctl.counts(); closes != 1 {
		t.Errorf("closes = %d, want 1", closes)
	}
}

func TestUnknownDriverIsReportedNotFatal(t *testing.T) {
	h := newHarness(t, basicCtl())
	_ = h.sup.Add(Config{ID: "x", Driver: "does-not-exist"})
	h.start()
	h.clk.WaitForSleepers(1)
	snap := h.sup.Snapshot()
	if snap[0].Status.State != StateDisconnected || snap[0].Status.Err != `unknown driver "does-not-exist"` {
		t.Errorf("status = %+v", snap[0].Status)
	}
}

func TestBackoffDoublesUpToTheMaximum(t *testing.T) {
	s := NewSupervisor(NewRegistry(), Options{BackoffBase: 2 * time.Second, BackoffMax: 30 * time.Second})
	want := []time.Duration{2, 4, 8, 16, 30, 30, 30}
	for i, w := range want {
		if got := s.backoff(i + 1); got != w*time.Second {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w*time.Second)
		}
	}
}

func TestRegistry(t *testing.T) {
	reg := NewRegistry()
	reg.Register("a", OriginReal, basicCtl().factory)
	reg.Register("b", OriginSimulator, basicCtl().factory)
	if got := reg.Names(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("names = %v", got)
	}
	if o, ok := reg.Origin("b"); !ok || o != OriginSimulator {
		t.Errorf("origin = %v, %v", o, ok)
	}
	if _, ok := reg.Origin("zzz"); ok {
		t.Error("unknown driver must not have an origin")
	}
	defer func() {
		if recover() == nil {
			t.Error("registering a driver twice must panic")
		}
	}()
	reg.Register("a", OriginReal, basicCtl().factory)
}

func TestCapabilitiesAll(t *testing.T) {
	c := Capabilities{Metrics: []metric.ID{metric.BMSSOC}, Cells: 2}
	all := c.All()
	if len(all) != 3 || !c.Has(metric.CellVoltage(2)) || c.Has(metric.CellVoltage(3)) || c.Has(metric.PVPower) {
		t.Errorf("All = %v", all)
	}
}
