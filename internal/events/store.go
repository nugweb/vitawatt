package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nugweb/vitawatt/internal/order"
	"github.com/nugweb/vitawatt/internal/store"
)

const selectColumns = `SELECT id, code, level, started_at, ended_at, params, device FROM events`

// RecordInput describes an event written directly by another feature, such as
// a setting change or a security notice.
type RecordInput struct {
	Code   string
	Level  Level
	At     time.Time
	Params map[string]any
	Device string
}

// Record inserts one event row using the code plus parameters contract. The
// sentence is rendered later in the reader's language.
func Record(ctx context.Context, db *store.DB, in RecordInput) (Event, error) {
	if db == nil {
		return Event{}, fmt.Errorf("events: no database")
	}
	if in.Code == "" {
		return Event{}, fmt.Errorf("events: record needs a code")
	}
	level := in.Level
	if level == "" {
		level = LevelForCode(in.Code)
	}
	if !level.Valid() {
		return Event{}, fmt.Errorf("events: unknown level %q", level)
	}
	at := in.At
	if at.IsZero() {
		at = time.Now()
	}
	params := in.Params
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return Event{}, fmt.Errorf("events: encode params: %w", err)
	}
	res, err := db.ExecContext(ctx, `
		INSERT INTO events (code, level, started_at, ended_at, params, device)
		VALUES (?, ?, ?, ?, ?, ?)`,
		in.Code, string(level), at.UTC().UnixMilli(), at.UTC().UnixMilli(), string(raw), in.Device)
	if err != nil {
		return Event{}, fmt.Errorf("events: insert %s: %w", in.Code, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Event{}, fmt.Errorf("events: insert id: %w", err)
	}
	return Event{
		ID:        id,
		Code:      in.Code,
		Level:     level,
		StartedAt: at.UTC(),
		EndedAt:   at.UTC(),
		Params:    params,
		Device:    in.Device,
	}, nil
}

func insertOpen(ctx context.Context, db *store.DB, code string, level Level, startedAt time.Time, params map[string]any, device string) (Event, error) {
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return Event{}, fmt.Errorf("events: encode params: %w", err)
	}
	res, err := db.ExecContext(ctx, `
		INSERT INTO events (code, level, started_at, ended_at, params, device)
		VALUES (?, ?, ?, NULL, ?, ?)`,
		code, string(level), startedAt.UTC().UnixMilli(), string(raw), device)
	if err != nil {
		return Event{}, fmt.Errorf("events: insert %s: %w", code, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Event{}, fmt.Errorf("events: insert id: %w", err)
	}
	return Event{ID: id, Code: code, Level: level, StartedAt: startedAt.UTC(), Params: params, Device: device}, nil
}

func closeOpen(ctx context.Context, db *store.DB, id int64, endedAt time.Time) (Event, error) {
	if _, err := db.ExecContext(ctx, `UPDATE events SET ended_at = ? WHERE id = ?`, endedAt.UTC().UnixMilli(), id); err != nil {
		return Event{}, fmt.Errorf("events: close event %d: %w", id, err)
	}
	row := db.QueryRowContext(ctx, selectColumns+` WHERE id = ?`, id)
	return scanEvent(row)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanEvent(s scanner) (Event, error) {
	var (
		ev      Event
		level   string
		started int64
		ended   sql.NullInt64
		params  string
		device  string
	)
	if err := s.Scan(&ev.ID, &ev.Code, &level, &started, &ended, &params, &device); err != nil {
		return Event{}, err
	}
	ev.Level = Level(level)
	ev.StartedAt = time.UnixMilli(started).UTC()
	if ended.Valid {
		ev.EndedAt = time.UnixMilli(ended.Int64).UTC()
	}
	ev.Params = map[string]any{}
	if params != "" {
		if err := json.Unmarshal([]byte(params), &ev.Params); err != nil {
			return Event{}, fmt.Errorf("events: decode params of event %d: %w", ev.ID, err)
		}
	}
	ev.Device = device
	return ev, nil
}

// Filter selects events. Zero From/To mean unbounded; empty Level means all.
type Filter struct {
	From  time.Time
	To    time.Time
	Level Level
	Limit int
}

// List returns events ordered newest first.
func List(ctx context.Context, db *store.DB, f Filter) ([]Event, error) {
	if db == nil {
		return nil, nil
	}
	q := selectColumns + ` WHERE 1=1`
	var args []any
	if !f.From.IsZero() {
		q += ` AND started_at >= ?`
		args = append(args, f.From.UTC().UnixMilli())
	}
	if !f.To.IsZero() {
		q += ` AND started_at < ?`
		args = append(args, f.To.UTC().UnixMilli())
	}
	if f.Level != "" {
		q += ` AND level = ?`
		args = append(args, string(f.Level))
	}
	q += ` ORDER BY started_at DESC, id DESC`
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	q += ` LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("events: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("events: list: %w", err)
	}
	return order.NewestFirst(out, func(e Event) time.Time { return e.StartedAt }), nil
}

// ListOverlapping returns events whose episode overlaps [from, to), including
// ongoing conditions that started before from. Ordered newest first.
func ListOverlapping(ctx context.Context, db *store.DB, from, to time.Time, limit int) ([]Event, error) {
	if db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := db.QueryContext(ctx,
		selectColumns+` WHERE started_at < ? AND (ended_at IS NULL OR ended_at >= ?) ORDER BY started_at DESC, id DESC LIMIT ?`,
		to.UTC().UnixMilli(), from.UTC().UnixMilli(), limit)
	if err != nil {
		return nil, fmt.Errorf("events: list overlapping: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("events: list overlapping: %w", err)
	}
	return order.NewestFirst(out, func(e Event) time.Time { return e.StartedAt }), nil
}
