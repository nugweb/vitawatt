package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/device"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

type fakeSource struct{ in status.Input }

func (f fakeSource) Snapshot(context.Context) (status.Input, error) { return f.in, nil }

type mcpHarness struct {
	t       *testing.T
	db      *store.DB
	srv     *Server
	http    *httptest.Server
	clk     *clock.Fake
	token   string
	tokenID int64
	logBuf  *bytes.Buffer
	now     time.Time
}

func newMCPHarness(t *testing.T) *mcpHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(context.Background(), filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	world := simulator.NewWorld(simulator.Options{Seed: 1, Clock: clk, Location: time.UTC, InitialSOC: 0.6})
	sample := world.Sample(now)
	vals := map[metric.ID]float64{}
	for id, v := range sample.Inverter {
		vals[id] = v
	}
	for id, v := range sample.BMS {
		vals[id] = v
	}
	src := fakeSource{in: status.Input{
		Now: now, Values: vals, Demo: true,
		Production:  status.EnergyValue{Available: true, Wh: 400},
		Consumption: status.EnergyValue{Available: true, Wh: 300},
	}}
	buf := &bytes.Buffer{}
	srv, err := NewServer(Options{
		DB: db, Source: src, Location: time.UTC, Log: slog.New(slog.NewTextHandler(buf, nil)),
		Clock: clk, Origin: driver.OriginSimulator, Interval: time.Hour, Demo: true, RateLimit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &mcpHarness{t: t, db: db, srv: srv, clk: clk, logBuf: buf, now: now}

	// Seed history: a complete older day for daily summaries and two today samples.
	w, err := history.NewWriter(db, history.WriterOptions{Origin: driver.OriginSimulator, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	writeSamples := func(at time.Time, pv, load float64) {
		t.Helper()
		if err := w.Write(context.Background(), driver.Reading{
			Device: "inv", Source: metric.Inverter, Origin: driver.OriginSimulator, At: at,
			Values: map[metric.ID]float64{metric.PVPower: pv, metric.OutputPower: load, metric.GridPresent: 1, metric.InvMode: metric.ModeGrid},
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.Write(context.Background(), driver.Reading{
			Device: "bms", Source: metric.BMS, Origin: driver.OriginSimulator, At: at,
			Values: map[metric.ID]float64{metric.BMSPower: -40, metric.BMSSOC: 60},
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeSamples(time.Date(2026, 6, 21, 10, 0, 0, 0, time.UTC), 400, 250)
	writeSamples(time.Date(2026, 6, 21, 11, 0, 0, 0, time.UTC), 400, 250)
	writeSamples(time.Date(2026, 6, 22, 11, 0, 0, 0, time.UTC), 500, 280)
	writeSamples(time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC), 520, 290)
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Seed a device and events.
	if _, err := device.Save(context.Background(), db, device.Config{
		Name: "Reference inverter", Kind: device.KindInverter, Driver: "pi30",
		Params: map[string]string{"port": "/dev/ttyUSB0"},
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Record(context.Background(), db, events.RecordInput{
		Code: events.CodeGridOutage, At: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Record(context.Background(), db, events.RecordInput{
		Code: events.CodeBatteryLow, At: now.Add(-time.Hour),
		Params: map[string]any{"soc": 18.0},
	}); err != nil {
		t.Fatal(err)
	}

	if err := SetEnabled(context.Background(), db, true); err != nil {
		t.Fatal(err)
	}
	expires := now.Add(24 * time.Hour)
	raw, tok, err := CreateToken(context.Background(), db, "test client", &expires, now)
	if err != nil {
		t.Fatal(err)
	}
	h.token = raw
	h.tokenID = tok.ID

	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	h.http = httptest.NewServer(mux)
	t.Cleanup(h.http.Close)
	return h
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func (h *mcpHarness) connect(ctx context.Context) *sdk.ClientSession {
	h.t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "vitawatt-test", Version: "1"}, nil)
	transport := &sdk.StreamableClientTransport{
		Endpoint:             h.http.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerTransport{token: h.token, base: http.DefaultTransport}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		h.t.Fatalf("MCP connect: %v", err)
	}
	h.t.Cleanup(func() { _ = session.Close() })
	return session
}

func decodeOut[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	if res == nil {
		t.Fatal("nil tool result")
	}
	if res.IsError {
		raw, _ := json.Marshal(res.Content)
		t.Fatalf("tool returned error: %s", raw)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode structured content %s: %v", raw, err)
	}
	return out
}

func TestAllSevenReadOnlyToolsMatchAPIsAndUsageIsRecorded(t *testing.T) {
	h := newMCPHarness(t)
	ctx := context.Background()
	session := h.connect(ctx)
	toolsRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotNames := map[string]bool{}
	for _, tool := range toolsRes.Tools {
		gotNames[tool.Name] = true
	}
	wantNames := []string{
		"get_current_status", "get_history", "get_daily_summary", "get_events",
		"get_battery_cells", "get_device_settings", "get_system_info",
	}
	for _, name := range wantNames {
		if !gotNames[name] {
			t.Errorf("tools/list missing %s (got %v)", name, gotNames)
		}
	}
	if len(toolsRes.Tools) != len(wantNames) {
		t.Errorf("tools/list has %d tools, want %d", len(toolsRes.Tools), len(wantNames))
	}

	call := func(name string, args map[string]any) *sdk.CallToolResult {
		t.Helper()
		res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}

	// get_current_status in both languages: localized summary changes, machine values do not.
	enRes := call("get_current_status", map[string]any{"lang": "en"})
	en := decodeOut[currentStatusOutput](t, enRes)
	idRes := call("get_current_status", map[string]any{"lang": "id"})
	idOut := decodeOut[currentStatusOutput](t, idRes)
	if en.Summary == idOut.Summary {
		t.Errorf("lang did not change summary: %q", en.Summary)
	}
	if !strings.Contains(en.Summary, "Everything is normal") && en.StatusCode != "status.ok_normal" {
		t.Errorf("English status summary = %q / %s", en.Summary, en.StatusCode)
	}
	if en.StatusCode != idOut.StatusCode || en.StatusLevel != idOut.StatusLevel {
		t.Errorf("lang changed machine status: %+v vs %+v", en, idOut)
	}
	if len(en.Values) == 0 || len(en.Values) != len(idOut.Values) {
		t.Errorf("values changed with lang: %d vs %d", len(en.Values), len(idOut.Values))
	}
	for k, v := range en.Values {
		if idOut.Values[k] != v {
			t.Errorf("value %s changed with lang: %v vs %v", k, v, idOut.Values[k])
		}
	}
	if en.Units[string(metric.PVPower)] != "W" {
		t.Errorf("unit for pv.power = %q", en.Units[string(metric.PVPower)])
	}

	// get_history matches history.History.
	from := time.Date(2026, 6, 22, 11, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 22, 12, 1, 0, 0, time.UTC)
	histRes := call("get_history", map[string]any{
		"metric": "pv.power", "from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339), "resolution": "detail", "lang": "en",
	})
	hist := decodeOut[historyOutput](t, histRes)
	apiHist, err := history.History(ctx, h.db, history.HistoryOptions{
		Metric: metric.PVPower, From: from, To: to, Resolution: history.ResolutionDetail,
		Origin: driver.OriginSimulator, Interval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if hist.Metric != string(apiHist.Metric) || len(hist.Points) != len(apiHist.Points) || len(hist.Points) == 0 {
		t.Fatalf("history points = %d, API = %d (%+v)", len(hist.Points), len(apiHist.Points), hist)
	}
	for i := range apiHist.Points {
		if hist.Points[i].Value != apiHist.Points[i].Value {
			t.Errorf("history point %d = %v, API %v", i, hist.Points[i].Value, apiHist.Points[i].Value)
		}
	}
	if hist.Unit != "W" || !strings.Contains(hist.Summary, "points") {
		t.Errorf("history output = %+v", hist)
	}

	// get_daily_summary matches history.DailySummaries.
	day, _ := time.Parse("2006-01-02", "2026-06-21")
	apiDaily, err := history.DailySummaries(ctx, h.db, day, day.AddDate(0, 0, 1), driver.OriginSimulator)
	if err != nil {
		t.Fatal(err)
	}
	dailyRes := call("get_daily_summary", map[string]any{"from": "2026-06-21", "to": "2026-06-21", "lang": "en"})
	daily := decodeOut[dailySummaryOutput](t, dailyRes)
	if len(daily.Days) != len(apiDaily) || len(daily.Days) == 0 {
		t.Fatalf("daily days = %d, API = %d", len(daily.Days), len(apiDaily))
	}
	if daily.Days[0].Production.Wh != apiDaily[0].Production.Wh || daily.Days[0].Consumption.Wh != apiDaily[0].Consumption.Wh {
		t.Errorf("daily energies = %+v, API %+v", daily.Days[0], apiDaily[0])
	}
	if !daily.Days[0].Production.Available || daily.Days[0].Production.Wh != 400 {
		t.Errorf("daily production = %+v, want 400 Wh available", daily.Days[0].Production)
	}

	// get_events matches events.List + events.Sentence.
	apiEvents, err := events.List(ctx, h.db, events.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	evRes := call("get_events", map[string]any{"limit": 10, "lang": "en"})
	evOut := decodeOut[eventsOutput](t, evRes)
	if len(evOut.Events) != len(apiEvents) || len(evOut.Events) != 2 {
		t.Fatalf("events = %+v, API %+v", evOut.Events, apiEvents)
	}
	if evOut.Events[0].Code != apiEvents[0].Code || evOut.Events[0].Sentence == "" {
		t.Errorf("event 0 = %+v", evOut.Events[0])
	}
	evResID := call("get_events", map[string]any{"level": "warning", "lang": "id"})
	evOutID := decodeOut[eventsOutput](t, evResID)
	if len(evOutID.Events) != 2 || evOutID.Events[0].Sentence == evOut.Events[0].Sentence {
		t.Errorf("events lang/filter = %+v", evOutID)
	}

	// get_battery_cells reports cells and summary.
	batRes := call("get_battery_cells", map[string]any{"lang": "en"})
	bat := decodeOut[batteryOutput](t, batRes)
	if bat.CellCount != 8 || len(bat.Cells) != 8 || bat.SOCPercent == nil || bat.Summary == "" {
		t.Errorf("battery output = %+v", bat)
	}
	var sum float64
	for _, c := range bat.Cells {
		sum += c.Voltage
	}
	if bat.VoltageVolt == nil || abs(sum-*bat.VoltageVolt) > 0.05 {
		t.Errorf("cells sum %.3f != pack %.3f", sum, *bat.VoltageVolt)
	}

	// get_device_settings returns the seeded device without secrets.
	devRes := call("get_device_settings", map[string]any{"lang": "en"})
	dev := decodeOut[deviceSettingsOutput](t, devRes)
	if len(dev.Devices) != 1 || dev.Devices[0].Driver != "pi30" || dev.Devices[0].Params["port"] != "/dev/ttyUSB0" {
		t.Errorf("device settings = %+v", dev)
	}

	// get_system_info includes version, demo mode, driver support, and devices.
	sysRes := call("get_system_info", map[string]any{"lang": "en"})
	sys := decodeOut[systemInfoOutput](t, sysRes)
	if !sys.Demo || !sys.MCPEnabled || sys.Version == "" || len(sys.Devices) != 1 || len(sys.Drivers) != 4 {
		t.Errorf("system info = %+v", sys)
	}
	if sys.Devices[0].DriverSupport != "experimental" {
		t.Errorf("pi30 support = %q, want experimental", sys.Devices[0].DriverSupport)
	}
	if sys.LastDataAt == "" {
		t.Error("system info last_data_at is empty")
	}

	// Every tool call was recorded in usage and token raw value is not stored.
	usage, err := Usage(ctx, h.db, h.tokenID, 100)
	if err != nil {
		t.Fatal(err)
	}
	seenTools := map[string]bool{}
	for _, u := range usage {
		seenTools[u.Tool] = true
	}
	for _, name := range wantNames {
		if !seenTools[name] {
			t.Errorf("usage missing tool call %s (have %v)", name, seenTools)
		}
	}
	var storedHash string
	if err := h.db.QueryRowContext(ctx, `SELECT token_hash FROM api_tokens WHERE id = ?`, h.tokenID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	tokenSum := sha256.Sum256([]byte(h.token))
	if storedHash != hex.EncodeToString(tokenSum[:]) || storedHash == h.token {
		t.Errorf("stored token hash = %q", storedHash)
	}
	if strings.Contains(h.logBuf.String(), h.token) {
		t.Error("raw token leaked into logs")
	}
	rawResult, _ := json.Marshal([]any{enRes.Content, enRes.StructuredContent, sysRes.Content, sysRes.StructuredContent})
	if strings.Contains(string(rawResult), h.token) {
		t.Error("raw token leaked into MCP responses")
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

type rawClient struct {
	t     *testing.T
	url   string
	token string
}

type rawResponse struct {
	Status int
	Header http.Header
}

func (c rawClient) post(body string) rawResponse {
	c.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.url+"/mcp", strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return rawResponse{Status: resp.StatusCode, Header: resp.Header.Clone()}
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`

func TestMCPAuthStatesDisabledExpiredRevokedAndWrongToken(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(ctx, filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	srv, err := NewServer(Options{DB: db, Location: time.UTC, Clock: clk, Origin: driver.OriginSimulator, RateLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c := rawClient{t: t, url: ts.URL}

	// Default off before the first token exists.
	if resp := c.post(initBody); resp.Status != http.StatusNotFound {
		t.Errorf("disabled default = %d, want 404", resp.Status)
	}

	validRaw, tok, err := CreateToken(ctx, db, "client", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if !Enabled(ctx, db) {
		t.Fatal("creating the first token should enable MCP")
	}
	c.token = ""
	if resp := c.post(initBody); resp.Status != http.StatusUnauthorized {
		t.Errorf("missing token = %d, want 401", resp.Status)
	}
	c.token = "vw_wrong"
	if resp := c.post(initBody); resp.Status != http.StatusUnauthorized {
		t.Errorf("wrong token = %d, want 401", resp.Status)
	}
	c.token = validRaw
	if resp := c.post(initBody); resp.Status != http.StatusOK {
		t.Errorf("valid token = %d, want 200", resp.Status)
	}

	// Expired token.
	expRaw, expTok, err := CreateToken(ctx, db, "expiring", ptrTime(now.Add(time.Minute)), now)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Minute)
	c.token = expRaw
	if resp := c.post(initBody); resp.Status != http.StatusUnauthorized {
		t.Errorf("expired token = %d, want 401", resp.Status)
	}
	c.token = validRaw
	clk.Advance(-2 * time.Minute) // valid token has no expiry

	// Revoked token.
	if err := RevokeToken(ctx, db, tok.ID, now); err != nil {
		t.Fatal(err)
	}
	c.token = validRaw
	if resp := c.post(initBody); resp.Status != http.StatusUnauthorized {
		t.Errorf("revoked token = %d, want 401", resp.Status)
	}
	// Revoking all tokens does not disable the global switch; a disabled switch
	// returns 404 for a different valid token.
	otherRaw, _, err := CreateToken(ctx, db, "other", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetEnabled(ctx, db, false); err != nil {
		t.Fatal(err)
	}
	c.token = otherRaw
	if resp := c.post(initBody); resp.Status != http.StatusNotFound {
		t.Errorf("disabled with valid token = %d, want 404", resp.Status)
	}
	_ = expTok
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestMCPRateLimitPerToken(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(store.Path(dir, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(ctx, filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	srv, err := NewServer(Options{DB: db, Location: time.UTC, Clock: clk, RateLimit: 2})
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := CreateToken(ctx, db, "limited", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c := rawClient{t: t, url: ts.URL, token: raw}
	for i := 0; i < 2; i++ {
		resp := c.post(initBody)
		if resp.Status == http.StatusTooManyRequests {
			t.Fatalf("request %d was rate limited too early", i+1)
		}
	}
	resp := c.post(initBody)
	if resp.Status != http.StatusTooManyRequests {
		t.Fatalf("third request = %d, want 429", resp.Status)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("rate limit response should carry Retry-After")
	}
	clk.Advance(time.Minute + time.Second)
	resp = c.post(initBody)
	if resp.Status == http.StatusTooManyRequests {
		t.Error("rate limit window did not reset after a minute")
	}
}

func TestMCPPackageHasNoWritePath(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, forbidden := range []string{"/device", "/probe", "/driver/pi30", "/driver/antble", "/driver/simulator"} {
				if strings.Contains(path, forbidden) {
					t.Errorf("%s imports %s; MCP must stay read-only", name, path)
				}
			}
		}
		full, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(full, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "Writer" {
				t.Errorf("%s references Writer; MCP must not write devices", name)
			}
			return true
		})
	}
}
