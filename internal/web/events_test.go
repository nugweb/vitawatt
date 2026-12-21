package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/store"
)

func newEventsHarness(t *testing.T) *webHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), dir+"/backups"); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(db, auth.Options{})
	rt, err := NewRouter(Options{
		Location: time.UTC,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:     svc,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &webHarness{t: t, h: rt, router: rt, svc: svc, db: db, dir: dir}
}

func TestEventsPageFiltersAndMarksOngoing(t *testing.T) {
	h := newEventsHarness(t)
	h.setupAdmin()
	cookie := h.loginCookie("admin", "correct horse battery")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if _, err := events.Record(ctx, h.db, events.RecordInput{
		Code: events.CodeGridOutage, Level: events.LevelWarning, At: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.ExecContext(ctx, `UPDATE events SET ended_at = NULL WHERE code = ?`, events.CodeGridOutage); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Record(ctx, h.db, events.RecordInput{
		Code: events.CodeBatteryLow, Level: events.LevelWarning, At: now.Add(-48 * time.Hour),
		Params: map[string]any{"soc": 19.0},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Record(ctx, h.db, events.RecordInput{
		Code: events.CodeSettingChanged, Level: events.LevelInfo, At: now.Add(-time.Minute),
		Params: map[string]any{"setting": "inverter.mode", "old": "grid", "new": "battery", "user": "Rina"},
	}); err != nil {
		t.Fatal(err)
	}

	today := now.Format(exportDateLayout)
	rec := h.request(http.MethodGet, "http://example.test/events?from="+today+"&to="+today, nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("events page = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Ongoing") {
		t.Error("ongoing event should be marked")
	}
	if !strings.Contains(body, "The grid went out") || !strings.Contains(body, "Rina") {
		t.Error("events in range should render")
	}
	if strings.Contains(body, "Battery is at 19%") {
		t.Error("event outside the date range should be filtered out")
	}

	rec = h.request(http.MethodGet, "http://example.test/events?from="+today+"&to="+today+"&level=info", nil, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("events level filter = %d", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "Rina") {
		t.Error("info event should pass the info filter")
	}
	if strings.Contains(body, "The grid went out") {
		t.Error("warning event should be excluded by the info filter")
	}

	rec = h.request(http.MethodGet, "http://example.test/events?from=bad", nil, cookie)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "YYYY-MM-DD") {
		t.Errorf("bad date should report a validation error, got %d", rec.Code)
	}
}
