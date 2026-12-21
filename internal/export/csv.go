// Package export streams CSV files from stored history without loading the
// whole range into memory.
package export

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/store"
)

// Kind selects the source table for an export.
type Kind string

const (
	KindDetail Kind = "detail"
	KindHourly Kind = "hourly"
	KindDaily  Kind = "daily"
)

// Column IDs are the stable second header row. The first row is localized by
// the caller through Options.Headers.
var (
	DetailColumns  = []string{"timestamp", "source", "origin", "metric", "value", "unit"}
	SummaryColumns = []string{"start", "origin", "production_wh", "consumption_wh", "battery_charge_wh", "battery_discharge_wh", "grid_import_wh", "soc_min", "soc_max", "grid_outage_seconds", "samples", "gaps"}
)

const (
	MaxDetailRange  = 31 * 24 * time.Hour
	MaxSummaryRange = 5 * 365 * 24 * time.Hour
	bom             = "\xef\xbb\xbf"
)

var (
	ErrInvalidKind  = errors.New("export: unknown kind")
	ErrInvalidRange = errors.New("export: invalid date range")
	ErrRangeTooLong = errors.New("export: date range is too long")
)

// ParseKind validates a user-provided kind.
func ParseKind(s string) (Kind, error) {
	switch Kind(strings.ToLower(strings.TrimSpace(s))) {
	case KindDetail, KindHourly, KindDaily:
		return Kind(strings.ToLower(strings.TrimSpace(s))), nil
	default:
		return "", ErrInvalidKind
	}
}

// ValidateRange enforces the documented limits for each export kind.
func ValidateRange(kind Kind, from, to time.Time) error {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return ErrInvalidRange
	}
	span := to.Sub(from)
	switch kind {
	case KindDetail:
		if span > MaxDetailRange {
			return ErrRangeTooLong
		}
	case KindHourly, KindDaily:
		if span > MaxSummaryRange {
			return ErrRangeTooLong
		}
	default:
		return ErrInvalidKind
	}
	return nil
}

// Options configures one CSV export.
type Options struct {
	DB      *store.DB
	Origin  driver.Origin
	From    time.Time
	To      time.Time
	Kind    Kind
	Headers map[string]string // localized header for each column ID
}

// WriteCSV streams the export to w: a UTF-8 BOM, a localized header row, a
// stable technical ID row, then one row per record. Text cells are protected
// against spreadsheet formula injection.
func WriteCSV(ctx context.Context, w io.Writer, opt Options) error {
	if opt.DB == nil {
		return errors.New("export: database is required")
	}
	if err := ValidateRange(opt.Kind, opt.From, opt.To); err != nil {
		return err
	}
	if _, err := io.WriteString(w, bom); err != nil {
		return fmt.Errorf("export: write BOM: %w", err)
	}
	cw := csv.NewWriter(w)
	var columns []string
	switch opt.Kind {
	case KindDetail:
		columns = DetailColumns
	case KindHourly, KindDaily:
		columns = SummaryColumns
	}
	headers := make([]string, len(columns))
	for i, id := range columns {
		h := opt.Headers[id]
		if h == "" {
			h = id
		}
		headers[i] = sanitizeText(h)
	}
	if err := cw.Write(headers); err != nil {
		return fmt.Errorf("export: write header: %w", err)
	}
	if err := cw.Write(columns); err != nil {
		return fmt.Errorf("export: write column IDs: %w", err)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("export: flush header: %w", err)
	}

	switch opt.Kind {
	case KindDetail:
		if err := writeDetail(ctx, cw, opt); err != nil {
			return err
		}
	case KindHourly, KindDaily:
		if err := writeSummary(ctx, cw, opt); err != nil {
			return err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("export: flush rows: %w", err)
	}
	return nil
}

func sanitizeText(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

func writeDetail(ctx context.Context, cw *csv.Writer, opt Options) error {
	rows, err := opt.DB.QueryContext(ctx, `
		SELECT at, source, origin, payload FROM samples
		WHERE origin = ? AND at >= ? AND at < ?
		ORDER BY at, source`,
		string(opt.Origin), opt.From.UTC().UnixMilli(), opt.To.UTC().UnixMilli())
	if err != nil {
		return fmt.Errorf("export: query detail: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			atMs   int64
			source string
			origin string
			raw    string
		)
		if err := rows.Scan(&atMs, &source, &origin, &raw); err != nil {
			return fmt.Errorf("export: scan detail: %w", err)
		}
		var values map[metric.ID]float64
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			return fmt.Errorf("export: decode payload: %w", err)
		}
		ids := make([]string, 0, len(values))
		for id := range values {
			ids = append(ids, string(id))
		}
		sort.Strings(ids)
		ts := time.UnixMilli(atMs).UTC().Format(time.RFC3339Nano)
		for _, id := range ids {
			unit := ""
			if def, ok := metric.Lookup(metric.ID(id)); ok {
				unit = string(def.Unit)
			}
			record := []string{
				ts,
				sanitizeText(source),
				sanitizeText(origin),
				sanitizeText(id),
				strconv.FormatFloat(values[metric.ID(id)], 'f', -1, 64),
				sanitizeText(unit),
			}
			if err := cw.Write(record); err != nil {
				return fmt.Errorf("export: write detail row: %w", err)
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return fmt.Errorf("export: flush detail rows: %w", err)
		}
	}
	return rows.Err()
}

func writeSummary(ctx context.Context, cw *csv.Writer, opt Options) error {
	table, col := "hourly_summary", "hour_start"
	if opt.Kind == KindDaily {
		table, col = "daily_summary", "day_start"
	}
	query := `SELECT ` + col + `, origin, production_wh, consumption_wh, battery_charge_wh,
		battery_discharge_wh, grid_import_wh, soc_min, soc_max, grid_outage_seconds, samples, gaps
		FROM ` + table + ` WHERE origin = ? AND ` + col + ` >= ? AND ` + col + ` < ?
		ORDER BY ` + col
	rows, err := opt.DB.QueryContext(ctx, query,
		string(opt.Origin), opt.From.UTC().Unix(), opt.To.UTC().Unix())
	if err != nil {
		return fmt.Errorf("export: query summary: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var (
			startSec                            int64
			origin                              string
			prod, cons, charge, discharge, grid sql.NullFloat64
			socMin, socMax                      sql.NullFloat64
			outage                              float64
			samples, gaps                       int
		)
		if err := rows.Scan(&startSec, &origin, &prod, &cons, &charge, &discharge, &grid,
			&socMin, &socMax, &outage, &samples, &gaps); err != nil {
			return fmt.Errorf("export: scan summary: %w", err)
		}
		record := []string{
			time.Unix(startSec, 0).UTC().Format(time.RFC3339),
			sanitizeText(origin),
			nullable(prod),
			nullable(cons),
			nullable(charge),
			nullable(discharge),
			nullable(grid),
			nullable(socMin),
			nullable(socMax),
			strconv.FormatFloat(outage, 'f', -1, 64),
			strconv.Itoa(samples),
			strconv.Itoa(gaps),
		}
		if err := cw.Write(record); err != nil {
			return fmt.Errorf("export: write summary row: %w", err)
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return fmt.Errorf("export: flush summary rows: %w", err)
		}
	}
	return rows.Err()
}

func nullable(v sql.NullFloat64) string {
	if !v.Valid {
		return ""
	}
	return strconv.FormatFloat(v.Float64, 'f', -1, 64)
}
