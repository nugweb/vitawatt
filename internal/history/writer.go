package history

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// WriterOptions tunes the sample writer. Zero values take sensible defaults.
type WriterOptions struct {
	// Origin is the data origin this writer accepts. Empty infers it from the
	// database file name (vitawatt-sim.db is simulator, vitawatt.db is real).
	Origin        driver.Origin
	Interval      time.Duration // nominal poll interval for gap detection; default 5s
	FlushInterval time.Duration // how often Run flushes buffered readings; default 2s
	BatchSize     int           // readings buffered before an immediate flush; default 200
}

// Writer accepts driver readings, stores them in batches, and keeps hourly and
// daily summaries up to date. It refuses readings whose origin does not match
// its database, so simulated data can never enter the real database (D14).
type Writer struct {
	db        *store.DB
	origin    driver.Origin
	interval  time.Duration
	flushEach time.Duration
	batchSize int

	mu           sync.Mutex
	buf          []driver.Reading
	touchedHours map[int64]struct{} // unix milliseconds of hour start
	touchedDays  map[int64]struct{} // unix seconds of day start
	maxAt        time.Time
	closed       bool
}

// NewWriter validates the database mode and returns a writer for it.
func NewWriter(db *store.DB, opt WriterOptions) (*Writer, error) {
	origin := opt.Origin
	simPath, knownPath := store.PathMode(db.Path())
	if origin == "" {
		if knownPath && simPath {
			origin = driver.OriginSimulator
		} else {
			origin = driver.OriginReal
		}
	}
	if origin != driver.OriginReal && origin != driver.OriginSimulator {
		return nil, fmt.Errorf("history: unknown origin %q", origin)
	}
	if knownPath {
		if simPath && origin != driver.OriginSimulator {
			return nil, fmt.Errorf("history: refusing to write real readings into simulator database %s", db.Path())
		}
		if !simPath && origin != driver.OriginReal {
			return nil, fmt.Errorf("history: refusing to write simulator readings into real database %s", db.Path())
		}
	}
	if err := ensureDataOrigin(context.Background(), db, origin); err != nil {
		return nil, err
	}
	flushEach := opt.FlushInterval
	if flushEach <= 0 {
		flushEach = 2 * time.Second
	}
	batchSize := opt.BatchSize
	if batchSize <= 0 {
		batchSize = 200
	}
	return &Writer{
		db:           db,
		origin:       origin,
		interval:     normalizeInterval(opt.Interval),
		flushEach:    flushEach,
		batchSize:    batchSize,
		touchedHours: map[int64]struct{}{},
		touchedDays:  map[int64]struct{}{},
	}, nil
}

func ensureDataOrigin(ctx context.Context, db *store.DB, origin driver.Origin) error {
	got, ok, err := db.GetSetting(ctx, "data_origin")
	if err != nil {
		return fmt.Errorf("history: read data origin: %w", err)
	}
	if ok {
		if got != string(origin) {
			return fmt.Errorf("history: database %s holds %q data, refusing to write %q data", db.Path(), got, origin)
		}
		return nil
	}
	if err := db.SetSetting(ctx, "data_origin", string(origin)); err != nil {
		return fmt.Errorf("history: record data origin: %w", err)
	}
	return nil
}

// Origin returns the origin this writer accepts.
func (w *Writer) Origin() driver.Origin { return w.origin }

// Write queues one reading. It flushes immediately when the batch is full.
func (w *Writer) Write(ctx context.Context, r driver.Reading) error {
	if r.Origin != w.origin {
		return fmt.Errorf("history: refusing to write %q reading into the %q database", r.Origin, w.origin)
	}
	if r.Source != metric.Inverter && r.Source != metric.BMS {
		return fmt.Errorf("history: reading has unknown source %q", r.Source)
	}
	if r.At.IsZero() {
		return fmt.Errorf("history: reading has no timestamp")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return fmt.Errorf("history: writer is closed")
	}
	w.buf = append(w.buf, r)
	w.touchedHours[r.At.UTC().Truncate(time.Hour).UnixMilli()] = struct{}{}
	w.touchedDays[r.At.UTC().Truncate(24*time.Hour).Unix()] = struct{}{}
	if w.maxAt.IsZero() || r.At.After(w.maxAt) {
		w.maxAt = r.At
	}
	if len(w.buf) >= w.batchSize {
		return w.flushLocked(ctx)
	}
	return nil
}

// Flush writes every buffered reading and rolls up any bucket that is now
// complete.
func (w *Writer) Flush(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flushLocked(ctx)
}

func (w *Writer) flushLocked(ctx context.Context) error {
	if len(w.buf) == 0 {
		return nil
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("history: begin flush: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx,
		`INSERT OR REPLACE INTO samples (at, source, origin, payload) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("history: prepare sample insert: %w", err)
	}
	for _, r := range w.buf {
		raw, err := json.Marshal(r.Values)
		if err != nil {
			_ = stmt.Close()
			return fmt.Errorf("history: encode reading: %w", err)
		}
		if _, err := stmt.ExecContext(ctx, r.At.UTC().UnixMilli(), string(r.Source), string(r.Origin), string(raw)); err != nil {
			_ = stmt.Close()
			return fmt.Errorf("history: insert sample: %w", err)
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("history: commit flush: %w", err)
	}
	w.buf = nil
	return w.rollupCompletedLocked(ctx)
}

func (w *Writer) rollupCompletedLocked(ctx context.Context) error {
	maxMs := w.maxAt.UTC().UnixMilli()
	maxSec := w.maxAt.UTC().Unix()
	for hMs := range w.touchedHours {
		if hMs+time.Hour.Milliseconds() <= maxMs {
			if err := RollupHour(ctx, w.db, time.UnixMilli(hMs), w.origin, w.interval); err != nil {
				return err
			}
			delete(w.touchedHours, hMs)
		}
	}
	for d := range w.touchedDays {
		if d+86400 <= maxSec {
			if err := RollupDay(ctx, w.db, time.Unix(d, 0).UTC(), w.origin); err != nil {
				return err
			}
			delete(w.touchedDays, d)
		}
	}
	return nil
}

// Close flushes everything, rolls up the currently open hour and day, and marks
// the writer closed.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	if err := w.flushLocked(ctx); err != nil {
		return err
	}
	for hMs := range w.touchedHours {
		if err := RollupHour(ctx, w.db, time.UnixMilli(hMs), w.origin, w.interval); err != nil {
			return err
		}
		delete(w.touchedHours, hMs)
	}
	for d := range w.touchedDays {
		if err := RollupDay(ctx, w.db, time.Unix(d, 0).UTC(), w.origin); err != nil {
			return err
		}
		delete(w.touchedDays, d)
	}
	w.closed = true
	return nil
}

// Run subscribes to a reading bus and flushes on FlushInterval and on context
// cancellation. It returns when the context ends or the subscription closes.
func (w *Writer) Run(ctx context.Context, sub *bus.Subscription[driver.Reading]) error {
	ticker := time.NewTicker(w.flushEach)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return w.Flush(flushCtx)
		case <-ticker.C:
			if err := w.Flush(ctx); err != nil {
				return err
			}
		case r, ok := <-sub.C():
			if !ok {
				return w.Flush(ctx)
			}
			if err := w.Write(ctx, r); err != nil {
				return err
			}
		}
	}
}
