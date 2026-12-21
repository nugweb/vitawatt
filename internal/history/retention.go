package history

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/store"
)

const (
	// DefaultRetentionDays is how long detail samples are kept by default.
	DefaultRetentionDays = 30
	// DefaultRetentionBatch bounds one delete statement so a large cleanup
	// does not hold the database write lock for long.
	DefaultRetentionBatch = 1000
	settingRetentionDays  = "retention_days"
)

// RetentionOptions tunes a retention run. Zero values use defaults.
type RetentionOptions struct {
	Now       time.Time     // default: Clock.Now() or time.Now()
	Clock     clock.Clock   // optional time source, ignored when Now is set
	Days      int           // 0 means read the retention_days setting (default 30)
	BatchSize int           // delete batch size; default 1000
	Interval  time.Duration // sampling interval for missing rollups; default 5s
	Origin    driver.Origin // default read from the database data_origin setting
}

// RetentionResult reports what one retention run did.
type RetentionResult struct {
	Cutoff  time.Time
	Deleted int64
	Batches int
}

// RetentionDays reads the configured retention in days.
func RetentionDays(ctx context.Context, db *store.DB) (int, error) {
	raw, ok, err := db.GetSetting(ctx, settingRetentionDays)
	if err != nil {
		return 0, fmt.Errorf("history: read retention setting: %w", err)
	}
	if !ok || raw == "" {
		return DefaultRetentionDays, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 1 {
		return 0, fmt.Errorf("history: retention_days setting %q is not a positive whole number", raw)
	}
	return days, nil
}

// SetRetentionDays stores the retention window in days.
func SetRetentionDays(ctx context.Context, db *store.DB, days int) error {
	if days < 1 {
		return fmt.Errorf("history: retention days must be at least 1, got %d", days)
	}
	if err := db.SetSetting(ctx, settingRetentionDays, strconv.Itoa(days)); err != nil {
		return fmt.Errorf("history: write retention setting: %w", err)
	}
	return nil
}

func databaseOrigin(ctx context.Context, db *store.DB, explicit driver.Origin) (driver.Origin, error) {
	if explicit != "" {
		return explicit, nil
	}
	raw, ok, err := db.GetSetting(ctx, "data_origin")
	if err != nil {
		return "", fmt.Errorf("history: read data origin: %w", err)
	}
	if ok && raw != "" {
		return driver.Origin(raw), nil
	}
	if sim, known := store.PathMode(db.Path()); known && sim {
		return driver.OriginSimulator, nil
	}
	return driver.OriginReal, nil
}

// RunRetention makes sure summaries exist before deleting detail samples older
// than the retention window. Summaries are never deleted.
func RunRetention(ctx context.Context, db *store.DB, opt RetentionOptions) (RetentionResult, error) {
	now := opt.Now
	if now.IsZero() {
		if opt.Clock != nil {
			now = opt.Clock.Now()
		} else {
			now = time.Now()
		}
	}
	days := opt.Days
	if days <= 0 {
		var err error
		days, err = RetentionDays(ctx, db)
		if err != nil {
			return RetentionResult{}, err
		}
	}
	origin, err := databaseOrigin(ctx, db, opt.Origin)
	if err != nil {
		return RetentionResult{}, err
	}
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	interval := normalizeInterval(opt.Interval)
	batch := opt.BatchSize
	if batch <= 0 {
		batch = DefaultRetentionBatch
	}

	// Every sample older than the cutoff must have its summaries first.
	var earliest int64
	err = db.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(at), 0) FROM samples WHERE origin = ? AND at < ?`,
		string(origin), cutoff.UTC().UnixMilli()).Scan(&earliest)
	if err != nil {
		return RetentionResult{}, fmt.Errorf("history: find oldest samples: %w", err)
	}
	if earliest > 0 {
		from := time.UnixMilli(earliest).UTC()
		if err := EnsureSummaries(ctx, db, from, cutoff, origin, interval); err != nil {
			return RetentionResult{}, fmt.Errorf("history: summarize before retention: %w", err)
		}
		// The day that owns the cutoff hour may now have its final hourly row;
		// refresh any day touched by the deleted range.
		if err := rollupDaysInRange(ctx, db, from, cutoff, origin); err != nil {
			return RetentionResult{}, err
		}
	}

	result := RetentionResult{Cutoff: cutoff}
	for {
		res, err := db.ExecContext(ctx,
			`DELETE FROM samples WHERE rowid IN (
				SELECT rowid FROM samples WHERE origin = ? AND at < ? ORDER BY at LIMIT ?
			)`, string(origin), cutoff.UTC().UnixMilli(), batch)
		if err != nil {
			return result, fmt.Errorf("history: delete expired samples: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return result, fmt.Errorf("history: count deleted samples: %w", err)
		}
		if affected == 0 {
			break
		}
		result.Deleted += affected
		result.Batches++
		if affected < int64(batch) {
			break
		}
	}
	return result, nil
}

func rollupDaysInRange(ctx context.Context, db *store.DB, from, to time.Time, origin driver.Origin) error {
	startSec := from.UTC().Truncate(24 * time.Hour).Unix()
	endSec := to.UTC().Unix() + 86400
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT (hour_start / 86400) * 86400 FROM hourly_summary WHERE origin = ? AND hour_start >= ? AND hour_start < ? ORDER BY 1`,
		string(origin), startSec, endSec)
	if err != nil {
		return fmt.Errorf("history: list retention days: %w", err)
	}
	var days []int64
	for rows.Next() {
		var d int64
		if err := rows.Scan(&d); err != nil {
			_ = rows.Close()
			return err
		}
		days = append(days, d)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, d := range days {
		if err := RollupDay(ctx, db, time.Unix(d, 0).UTC(), origin); err != nil {
			return err
		}
	}
	return nil
}

// ErrOriginMismatch is returned when a caller asks for data of an origin that
// does not belong to the database.
var ErrOriginMismatch = errors.New("history: origin does not match database")
