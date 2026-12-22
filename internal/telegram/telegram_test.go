package telegram

import (
	"bytes"
	"context"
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
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

const testToken = "123456:SECRET-TEST-TOKEN"

type sentMessage struct {
	chatID int64
	text   string
}

type fakeAPI struct {
	t           *testing.T
	token       string
	server      *httptest.Server
	mu          sync.Mutex
	sent        []sentMessage
	rateLimited bool
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{t: t, token: testToken}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeAPI) handle(w http.ResponseWriter, r *http.Request) {
	prefix := "/bot" + f.token + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, prefix)
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	w.Header().Set("Content-Type", "application/json")
	switch method {
	case "getUpdates":
		_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
	case "sendMessage":
		f.mu.Lock()
		if f.rateLimited {
			f.rateLimited = false
			f.mu.Unlock()
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`)
			return
		}
		chatID := int64(body["chat_id"].(float64))
		text, _ := body["text"].(string)
		f.sent = append(f.sent, sentMessage{chatID: chatID, text: text})
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	default:
		http.Error(w, "unknown method", http.StatusNotFound)
	}
}

func (f *fakeAPI) messages() []sentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMessage(nil), f.sent...)
}

func (f *fakeAPI) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = nil
}

type fakeSource struct {
	in status.Input
}

func (f fakeSource) Snapshot(context.Context) (status.Input, error) { return f.in, nil }

type botHarness struct {
	t   *testing.T
	bot *Bot
	api *fakeAPI
	db  *store.DB
	clk *clock.Fake
	buf *bytes.Buffer
	loc *time.Location
}

func newBotHarness(t *testing.T, start time.Time, loc *time.Location, src status.Source) *botHarness {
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
	clk := clock.NewFake(start)
	api := newFakeAPI(t)
	client := NewClient(testToken)
	client.BaseURL = api.server.URL
	client.MinInterval = 0
	buf := &bytes.Buffer{}
	bundle, err := i18n.Default()
	if err != nil {
		t.Fatal(err)
	}
	bot, err := NewBot(Options{
		DB: db, Bundle: bundle, Client: client, Location: loc, Clock: clk,
		Log: slog.New(slog.NewTextHandler(buf, nil)), Source: src,
		Origin: driver.OriginSimulator, Interval: time.Hour, Demo: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &botHarness{t: t, bot: bot, api: api, db: db, clk: clk, buf: buf, loc: loc}
}

func (h *botHarness) pair(chatID int64, lang string) {
	h.t.Helper()
	ctx := context.Background()
	code, _, err := CreatePairingCode(ctx, h.db, h.clk.Now(), time.Minute)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := PairWithCode(ctx, h.db, code, chatID, h.clk.Now()); err != nil {
		h.t.Fatal(err)
	}
	if err := SetLanguage(ctx, h.db, chatID, lang); err != nil {
		h.t.Fatal(err)
	}
}

func TestPairingAllowlistAndSingleUse(t *testing.T) {
	h := newBotHarness(t, time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC), time.UTC, nil)
	ctx := context.Background()

	// An unpaired chat is ignored with no reply.
	if err := h.bot.HandleMessage(ctx, 100, "/status"); err != nil {
		t.Fatal(err)
	}
	if got := h.api.messages(); len(got) != 0 {
		t.Fatalf("unpaired chat got a reply: %+v", got)
	}

	code, _, err := CreatePairingCode(ctx, h.db, h.bot.clock.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.HandleMessage(ctx, 100, code); err != nil {
		t.Fatal(err)
	}
	msgs := h.api.messages()
	if len(msgs) != 1 || msgs[0].chatID != 100 || !strings.Contains(msgs[0].text, "Paired") {
		t.Fatalf("pairing confirmation = %+v", msgs)
	}
	chats, err := ListChats(ctx, h.db)
	if err != nil || len(chats) != 1 || chats[0].ChatID != 100 {
		t.Fatalf("chats = %+v, %v", chats, err)
	}

	// The same code cannot pair a second chat.
	h.api.reset()
	if err := h.bot.HandleMessage(ctx, 200, code); err != nil {
		t.Fatal(err)
	}
	if got := h.api.messages(); len(got) != 0 {
		t.Fatalf("reused code produced reply %+v", got)
	}
	chats, _ = ListChats(ctx, h.db)
	if len(chats) != 1 {
		t.Fatalf("reused code added a chat: %+v", chats)
	}

	// Revoked chats are ignored again.
	if err := RevokeChat(ctx, h.db, 100); err != nil {
		t.Fatal(err)
	}
	if err := h.bot.HandleMessage(ctx, 100, "/status"); err != nil {
		t.Fatal(err)
	}
	if got := h.api.messages(); len(got) != 0 {
		t.Fatalf("revoked chat got a reply: %+v", got)
	}
}

func TestPLNOutageNotifiesEachChatOnceInItsLanguage(t *testing.T) {
	start := time.Date(2026, 6, 21, 19, 0, 0, 0, time.UTC)
	h := newBotHarness(t, start, time.UTC, nil)
	h.pair(101, "en")
	h.pair(202, "id")
	h.api.reset()

	ctx := context.Background()
	eng := events.NewEngine(h.db, events.Options{Clock: h.clk})
	sub := eng.Events().Subscribe(64)
	defer sub.Cancel()
	world := simulator.NewWorld(simulator.Options{Seed: 1, Clock: h.clk, Location: time.UTC, InitialSOC: 0.6})
	feed := func(s simulator.Sample) {
		t.Helper()
		if err := eng.ObserveReading(ctx, driver.Reading{Device: "inv", Source: metric.Inverter, Origin: driver.OriginSimulator, At: s.At, Values: s.Inverter}); err != nil {
			t.Fatal(err)
		}
		if err := eng.ObserveReading(ctx, driver.Reading{Device: "bms", Source: metric.BMS, Origin: driver.OriginSimulator, At: s.At, Values: s.BMS}); err != nil {
			t.Fatal(err)
		}
	}
	drain := func() {
		for {
			select {
			case ev := <-sub.C():
				if err := h.bot.NotifyEvent(ctx, ev); err != nil {
					t.Fatal(err)
				}
			default:
				return
			}
		}
	}
	feed(world.Sample(h.clk.Now()))
	// Rapid on/off flicker for less than the stabilization window: no event.
	for i := 0; i < 3; i++ {
		h.clk.Advance(5 * time.Second)
		world.SetScenario(simulator.ScenarioGridOutage, true)
		feed(world.Sample(h.clk.Now()))
		h.clk.Advance(10 * time.Second)
		world.SetScenario(simulator.ScenarioGridOutage, false)
		feed(world.Sample(h.clk.Now()))
		h.clk.Advance(10 * time.Second)
		feed(world.Sample(h.clk.Now()))
	}
	drain()
	if got := h.api.messages(); len(got) != 0 {
		t.Fatalf("short flicker sent messages: %+v", got)
	}

	// One stable outage opens exactly one event.
	h.clk.Advance(5 * time.Second)
	world.SetScenario(simulator.ScenarioGridOutage, true)
	feed(world.Sample(h.clk.Now()))
	h.clk.Advance(20 * time.Second)
	feed(world.Sample(h.clk.Now()))
	h.clk.Advance(15 * time.Second)
	feed(world.Sample(h.clk.Now()))
	drain()
	msgs := h.api.messages()
	if len(msgs) != 2 {
		t.Fatalf("outage messages = %+v, want one per chat", msgs)
	}
	byChat := map[int64]string{}
	for _, m := range msgs {
		byChat[m.chatID] = m.text
	}
	if !strings.Contains(byChat[101], "The grid went out") {
		t.Errorf("English message = %q", byChat[101])
	}
	if !strings.Contains(byChat[202], "PLN padam pukul") {
		t.Errorf("Indonesian message = %q", byChat[202])
	}

	// Recovery publishes both the closed outage and grid_restored; only the
	// restoration is sent, never a duplicate outage notice.
	h.clk.Advance(10 * time.Minute)
	world.SetScenario(simulator.ScenarioGridOutage, false)
	feed(world.Sample(h.clk.Now()))
	h.clk.Advance(31 * time.Second)
	feed(world.Sample(h.clk.Now()))
	drain()
	msgs = h.api.messages()
	if len(msgs) != 4 {
		t.Fatalf("after recovery messages = %+v, want outage + restored per chat", msgs)
	}
	restored := 0
	for _, m := range msgs[2:] {
		if strings.Contains(m.text, "came back") || strings.Contains(m.text, "kembali") {
			restored++
		}
	}
	if restored != 2 {
		t.Errorf("restoration messages = %+v", msgs[2:])
	}
}

func TestCommandsAliasesAndLanguageSwitch(t *testing.T) {
	now := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	src := fakeSource{in: status.Input{
		Values: map[metric.ID]float64{
			metric.GridPresent: 1, metric.GridVoltage: 230, metric.OutputPower: 250,
			metric.PVPower: 420, metric.BMSSOC: 62, metric.BMSVoltage: 26.2,
			metric.BMSPower: 100, metric.BMSTempMOSFET: 30, metric.BMSCellDelta: 0.01,
			metric.BMSSOH: 98, metric.BMSCycles: 120, metric.InvMode: metric.ModeGrid,
		},
		Production:  status.EnergyValue{Available: true, Wh: 1200},
		Consumption: status.EnergyValue{Available: true, Wh: 1500},
	}}
	h := newBotHarness(t, now, time.UTC, src)
	h.pair(303, "id")
	h.api.reset()
	ctx := context.Background()

	checkReply := func(cmd, wantSubstr string) {
		t.Helper()
		before := len(h.api.messages())
		if err := h.bot.HandleMessage(ctx, 303, cmd); err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		msgs := h.api.messages()
		if len(msgs) != before+1 {
			t.Fatalf("%s: sent %d messages", cmd, len(msgs)-before)
		}
		got := msgs[len(msgs)-1].text
		if wantSubstr != "" && !strings.Contains(got, wantSubstr) {
			t.Errorf("%s reply = %q, want %q", cmd, got, wantSubstr)
		}
	}
	checkReply("/status", "Semua normal")
	checkReply("/summary", "Ringkasan harian")
	checkReply("/ringkasan", "Ringkasan harian")
	checkReply("/battery", "Baterai")
	checkReply("/baterai", "Baterai")
	checkReply("/solar", "Panel surya")
	checkReply("/panel", "Panel surya")
	checkReply("/grid", "PLN")
	checkReply("/pln", "PLN")
	checkReply("/events", "Belum ada kejadian")
	checkReply("/kejadian", "Belum ada kejadian")
	checkReply("/help", "Perintah VitaWatt")
	checkReply("/bantuan", "Perintah VitaWatt")
	checkReply("/summary 2026-06-21", "Ringkasan harian")
	checkReply("/summary 21-06-2026", "YYYY-MM-DD")
	checkReply("/lang xx", "Gunakan /lang")
	checkReply("/lang en", "Language set to English")
	chat, err := GetChat(ctx, h.db, 303)
	if err != nil || chat.Language != "en" {
		t.Fatalf("chat language = %+v, %v", chat, err)
	}
	checkReply("/status", "Everything is normal")
	checkReply("/bantuan", "VitaWatt commands")
	checkReply("/lang id", "Bahasa diatur ke Indonesia")
	checkReply("/tidakada", "Perintah tidak dikenal")
}

func TestDailySummaryUsesConfiguredHourAndTimezoneAndSendsOnce(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 6, 21, 20, 30, 0, 0, loc) // 13:30 UTC
	h := newBotHarness(t, start, loc, fakeSource{in: status.Input{Values: map[metric.ID]float64{
		metric.BMSSOC: 64, metric.BMSVoltage: 26.2, metric.OutputPower: 300, metric.PVPower: 500,
	}}})
	h.pair(404, "en")
	h.pair(505, "id")
	h.api.reset()
	ctx := context.Background()

	if err := h.db.SetSetting(ctx, "telegram_daily_hour", "21"); err != nil {
		t.Fatal(err)
	}
	writer, err := history.NewWriter(h.db, history.WriterOptions{Origin: driver.OriginSimulator, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{
		time.Date(2026, 6, 21, 10, 0, 0, 0, loc),
		time.Date(2026, 6, 21, 11, 0, 0, 0, loc),
	} {
		if err := writer.Write(ctx, driver.Reading{
			Device: "inv", Source: metric.Inverter, Origin: driver.OriginSimulator, At: at,
			Values: map[metric.ID]float64{metric.PVPower: 500, metric.OutputPower: 300},
		}); err != nil {
			t.Fatal(err)
		}
		if err := writer.Write(ctx, driver.Reading{
			Device: "bms", Source: metric.BMS, Origin: driver.OriginSimulator, At: at,
			Values: map[metric.ID]float64{metric.BMSPower: -50, metric.BMSSOC: 64},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(ctx); err != nil {
		t.Fatal(err)
	}
	eventAt := time.Date(2026, 6, 21, 18, 0, 0, 0, loc)
	if _, err := events.Record(ctx, h.db, events.RecordInput{
		Code: events.CodeSecurity, At: eventAt,
		Params: map[string]any{"action": "test", "username": "admin", "ip": "127.0.0.1"},
	}); err != nil {
		t.Fatal(err)
	}

	// Before the configured local hour nothing is sent.
	if err := h.bot.CheckDaily(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.api.messages(); len(got) != 0 {
		t.Fatalf("summary sent before 21:00 local: %+v", got)
	}
	h.clk.Advance(30 * time.Minute) // 21:00 Asia/Jakarta
	if err := h.bot.CheckDaily(ctx); err != nil {
		t.Fatal(err)
	}
	msgs := h.api.messages()
	if len(msgs) != 2 {
		t.Fatalf("daily summary messages = %+v, want one per chat", msgs)
	}
	byChat := map[int64]string{}
	for _, m := range msgs {
		byChat[m.chatID] = m.text
	}
	en := byChat[404]
	for _, want := range []string{"Daily summary for", "500 Wh", "300 Wh", "100%", "64%", "Events today: 1"} {
		if !strings.Contains(en, want) {
			t.Errorf("English summary missing %q:\n%s", want, en)
		}
	}
	idText := byChat[505]
	for _, want := range []string{"Ringkasan harian", "500 Wh", "300 Wh", "100%", "64%", "Kejadian hari ini: 1"} {
		if !strings.Contains(idText, want) {
			t.Errorf("Indonesian summary missing %q:\n%s", want, idText)
		}
	}
	// A second check on the same day does not duplicate the summary.
	if err := h.bot.CheckDaily(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.api.messages(); len(got) != 2 {
		t.Fatalf("second daily check sent duplicates: %+v", got)
	}
}

func TestClientRedactsTokenAndHandlesRateLimit(t *testing.T) {
	token := testToken
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":500,"description":"upstream failed `+token+`"}`)
	}))
	defer srv.Close()
	c := NewClient(token)
	c.BaseURL = srv.URL
	c.MinInterval = 0
	err := c.SendMessage(context.Background(), 1, "hello")
	if err == nil {
		t.Fatal("expected error from failing server")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("token leaked into error: %v", err)
	}

	api := newFakeAPI(t)
	api.rateLimited = true
	c2 := NewClient(token)
	c2.BaseURL = api.server.URL
	c2.MinInterval = 0
	start := time.Now()
	if err := c2.SendMessage(context.Background(), 9, "after limit"); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Error("retry did not wait for retry_after")
	}
	msgs := api.messages()
	if len(msgs) != 1 || msgs[0].chatID != 9 || msgs[0].text != "after limit" {
		t.Fatalf("rate-limited send = %+v", msgs)
	}
}

func TestTelegramPackageHasNoDeviceWriterPath(t *testing.T) {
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
					t.Errorf("%s imports %s; telegram must stay read-only", name, path)
				}
			}
		}
		full, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(full, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "Writer" {
				t.Errorf("%s references Writer; telegram must not write device settings", name)
			}
			return true
		})
	}
}

func TestPairingCodeExpires(t *testing.T) {
	h := newBotHarness(t, time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC), time.UTC, nil)
	ctx := context.Background()
	code, _, err := CreatePairingCode(ctx, h.db, h.bot.clock.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	h.clk.Advance(2 * time.Minute)
	if err := h.bot.HandleMessage(ctx, 700, code); err != nil {
		t.Fatal(err)
	}
	if got := h.api.messages(); len(got) != 0 {
		t.Fatalf("expired code replied: %+v", got)
	}
	if chats, err := ListChats(ctx, h.db); err != nil || len(chats) != 0 {
		t.Fatalf("expired code paired a chat: %+v, %v", chats, err)
	}
}

func TestBatteryModeChangeNotifiesOptedInChatsWithoutPowerFigure(t *testing.T) {
	start := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	h := newBotHarness(t, start, time.UTC, nil)
	h.pair(101, "en")
	h.pair(202, "id")
	h.pair(303, "en")
	ctx := context.Background()
	prefs := DefaultPrefs()
	prefs[CategoryBatteryMode] = false
	if err := SetPrefs(ctx, h.db, 303, prefs); err != nil {
		t.Fatal(err)
	}
	h.api.reset()

	for _, code := range []string{events.CodeBatteryCharging, events.CodeBatteryDischarging, events.CodeBatteryIdle} {
		ev, err := events.Record(ctx, h.db, events.RecordInput{Code: code, At: start, Params: map[string]any{"soc": 52.0}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.bot.NotifyEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	msgs := h.api.messages()
	if len(msgs) != 6 {
		t.Fatalf("messages = %+v, want three per opted-in chat and none for chat 303", msgs)
	}
	for _, m := range msgs {
		if m.chatID == 303 {
			t.Errorf("opted-out chat got %q", m.text)
		}
		if regexp.MustCompile(`\d\s?W\b`).MatchString(m.text) {
			t.Errorf("message carries a power value: %q", m.text)
		}
	}
	if !strings.Contains(msgs[0].text, "started charging") || !strings.Contains(msgs[1].text, "mulai mengisi") {
		t.Errorf("first messages = %q / %q", msgs[0].text, msgs[1].text)
	}
}

func TestEveryNotificationEndsWithWhatToDoAndAKnownCommand(t *testing.T) {
	start := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	h := newBotHarness(t, start, time.UTC, nil)
	h.pair(101, "en")
	h.pair(202, "id")
	ctx := context.Background()
	codes := []string{
		events.CodeGridOutage, events.CodeGridRestored, events.CodeBatteryLow, events.CodeBatteryCritical,
		events.CodeInverterFault, events.CodeBMSProtection, events.CodeHighTemp, events.CodeCellImbalance,
		events.CodeBatteryCharging, events.CodeBatteryDischarging, events.CodeBatteryIdle,
		events.CodeDeviceDisconnected, events.CodeDeviceConnected,
	}
	for _, code := range codes {
		if CategoryForEvent(code) == "" {
			t.Fatalf("%s is not a notified event", code)
		}
		h.api.reset()
		ev, err := events.Record(ctx, h.db, events.RecordInput{Code: code, At: start, Params: map[string]any{"soc": 20.0, "voltage": 23.5, "delta_v": 0.12, "temperature": 70.0, "sensor": "bms"}})
		if err != nil {
			t.Fatal(err)
		}
		if code == events.CodeBatteryLow || code == events.CodeBatteryCritical || code == events.CodeInverterFault ||
			code == events.CodeBMSProtection || code == events.CodeHighTemp || code == events.CodeCellImbalance || code == events.CodeGridOutage || code == events.CodeDeviceDisconnected {
			ev.EndedAt = time.Time{} // condition events are notified while ongoing
		}
		if err := h.bot.NotifyEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
		msgs := h.api.messages()
		if len(msgs) != 2 {
			t.Fatalf("%s: messages = %+v", code, msgs)
		}
		for _, m := range msgs {
			if strings.Contains(m.text, "telegram.action") {
				t.Errorf("%s: missing hint text: %q", code, m.text)
			}
			last := m.text[strings.LastIndex(m.text, "\n")+1:]
			if !strings.Contains(last, "/battery") && !strings.Contains(last, "/status") {
				t.Errorf("%s: last line %q names no command", code, last)
			}
		}
	}
}
