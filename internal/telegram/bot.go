package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/nugweb/vitawatt/internal/bus"
	"github.com/nugweb/vitawatt/internal/clock"
	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/history"
	"github.com/nugweb/vitawatt/internal/i18n"
	"github.com/nugweb/vitawatt/internal/metric"
	"github.com/nugweb/vitawatt/internal/status"
	"github.com/nugweb/vitawatt/internal/store"
)

// Options configures a Bot. Zero values take the defaults noted below.
type Options struct {
	DB       *store.DB
	Bundle   *i18n.Bundle
	Client   *Client
	Location *time.Location
	Log      *slog.Logger
	Clock    clock.Clock
	Source   status.Source
	Origin   driver.Origin
	Interval time.Duration
	Demo     bool
}

// Bot handles Telegram updates, event notifications, and daily summaries. It
// never writes device settings or calls a device writer.
type Bot struct {
	db       *store.DB
	bundle   *i18n.Bundle
	client   *Client
	location *time.Location
	log      *slog.Logger
	clock    clock.Clock
	source   status.Source
	origin   driver.Origin
	interval time.Duration
	demo     bool
}

// NewBot builds a bot from opt.
func NewBot(opt Options) (*Bot, error) {
	if opt.DB == nil {
		return nil, errors.New("telegram: bot needs a database")
	}
	if opt.Client == nil {
		return nil, errors.New("telegram: bot needs a client")
	}
	if opt.Bundle == nil {
		b, err := i18n.Default()
		if err != nil {
			return nil, err
		}
		opt.Bundle = b
	}
	if opt.Location == nil {
		opt.Location = time.UTC
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.Clock == nil {
		opt.Clock = clock.Real{}
	}
	if opt.Interval <= 0 {
		opt.Interval = history.DefaultInterval
	}
	if opt.Origin == "" {
		sim, known := store.PathMode(opt.DB.Path())
		if known && sim {
			opt.Origin = driver.OriginSimulator
		} else {
			opt.Origin = driver.OriginReal
		}
	}
	return &Bot{
		db:       opt.DB,
		bundle:   opt.Bundle,
		client:   opt.Client,
		location: opt.Location,
		log:      opt.Log,
		clock:    opt.Clock,
		source:   opt.Source,
		origin:   opt.Origin,
		interval: opt.Interval,
		demo:     opt.Demo,
	}, nil
}

// Run starts long polling, event notifications, and the daily scheduler until
// ctx is canceled.
func (b *Bot) Run(ctx context.Context, eventBus *bus.Bus[events.Event]) error {
	var eventSub *bus.Subscription[events.Event]
	if eventBus != nil {
		eventSub = eventBus.Subscribe(128)
		defer eventSub.Cancel()
	}
	updates := make(chan Update, 32)
	go b.pollLoop(ctx, updates)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	if err := b.CheckDaily(ctx); err != nil && ctx.Err() == nil {
		b.log.Warn("telegram daily summary", "err", err)
	}
	for {
		var eventCh <-chan events.Event
		if eventSub != nil {
			eventCh = eventSub.C()
		}
		select {
		case <-ctx.Done():
			return nil
		case u := <-updates:
			if err := b.HandleUpdate(ctx, u); err != nil && ctx.Err() == nil {
				b.log.Warn("telegram update", "err", err)
			}
		case ev, ok := <-eventCh:
			if !ok {
				eventCh = nil
				continue
			}
			if err := b.NotifyEvent(ctx, ev); err != nil && ctx.Err() == nil {
				b.log.Warn("telegram notification", "err", err)
			}
		case <-ticker.C:
			if err := b.CheckDaily(ctx); err != nil && ctx.Err() == nil {
				b.log.Warn("telegram daily summary", "err", err)
			}
		}
	}
}

func (b *Bot) pollLoop(ctx context.Context, out chan<- Update) {
	var offset int64
	failures := 0
	for ctx.Err() == nil {
		updates, err := b.client.GetUpdates(ctx, offset, 25)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			delay := time.Second << min(failures-1, 5)
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
			b.log.Warn("telegram poll failed", "err", err, "retry_in", delay.String())
			b.clock.Sleep(ctx, delay)
			continue
		}
		failures = 0
		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			select {
			case out <- u:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (b *Bot) localizer(lang string) i18n.Localizer {
	return b.bundle.For(lang, b.location)
}

// HandleUpdate processes one Bot API update.
func (b *Bot) HandleUpdate(ctx context.Context, u Update) error {
	if u.Message == nil {
		return nil
	}
	return b.HandleMessage(ctx, u.Message.Chat.ID, u.Message.Text)
}

// HandleMessage processes the text of one message. Unknown chats are ignored
// without any reply unless they present a valid pairing code.
func (b *Bot) HandleMessage(ctx context.Context, chatID int64, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if strings.HasPrefix(text, "/") {
		fields := strings.Fields(text)
		cmd := strings.ToLower(fields[0])
		if i := strings.IndexByte(cmd, '@'); i >= 0 {
			cmd = cmd[:i]
		}
		if cmd == "/start" && len(fields) > 1 {
			return b.tryPair(ctx, chatID, fields[1])
		}
		chat, err := GetChat(ctx, b.db, chatID)
		if errors.Is(err, ErrChatNotFound) {
			return nil // unpaired chats get no reply at all
		}
		if err != nil {
			return err
		}
		return b.dispatch(ctx, chat, cmd, fields[1:])
	}
	return b.tryPair(ctx, chatID, text)
}

func (b *Bot) tryPair(ctx context.Context, chatID int64, code string) error {
	chat, err := PairWithCode(ctx, b.db, code, chatID, b.clock.Now())
	if errors.Is(err, ErrPairingInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	l := b.localizer(chat.Language)
	return b.client.SendMessage(ctx, chatID, l.T("telegram.pairing.confirm"))
}

func (b *Bot) dispatch(ctx context.Context, chat Chat, cmd string, args []string) error {
	l := b.localizer(chat.Language)
	reply := func(text string) error {
		return b.client.SendMessage(ctx, chat.ChatID, text)
	}
	switch cmd {
	case "/status":
		text, err := b.statusText(ctx, l)
		if err != nil {
			return err
		}
		return reply(text)
	case "/summary", "/ringkasan":
		text, err := b.summaryCommand(ctx, l, args)
		if err != nil {
			return err
		}
		return reply(text)
	case "/battery", "/baterai":
		text, err := b.batteryText(ctx, l)
		if err != nil {
			return err
		}
		return reply(text)
	case "/solar", "/panel":
		text, err := b.solarText(ctx, l)
		if err != nil {
			return err
		}
		return reply(text)
	case "/grid", "/pln":
		text, err := b.gridText(ctx, l)
		if err != nil {
			return err
		}
		return reply(text)
	case "/events", "/kejadian":
		text, err := b.eventsText(ctx, l)
		if err != nil {
			return err
		}
		return reply(text)
	case "/lang":
		if len(args) == 0 {
			return reply(l.T("telegram.lang.usage"))
		}
		lang := strings.ToLower(strings.TrimSpace(args[0]))
		if lang != "en" && lang != "id" {
			return reply(l.T("telegram.lang.usage"))
		}
		if err := SetLanguage(ctx, b.db, chat.ChatID, lang); err != nil {
			return err
		}
		return reply(b.localizer(lang).T("telegram.lang.changed"))
	case "/help", "/bantuan":
		return reply(l.T("telegram.help.title") + "\n\n" + l.T("telegram.help.body") + "\n\n" + l.T("telegram.help.glossary"))
	default:
		return reply(l.T("telegram.unknown_command"))
	}
}

func (b *Bot) currentReport(ctx context.Context) (status.Report, error) {
	var in status.Input
	if b.source != nil {
		snap, err := b.source.Snapshot(ctx)
		if err != nil {
			return status.Report{}, err
		}
		in = snap
	} else {
		snaps, err := history.Latest(ctx, b.db, b.origin)
		if err != nil {
			return status.Report{}, err
		}
		in.Values = map[metric.ID]float64{}
		for _, snapshot := range snaps {
			for id, v := range snapshot.Values {
				in.Values[id] = v
			}
		}
	}
	if in.Now.IsZero() {
		in.Now = b.clock.Now()
	}
	in.Demo = b.demo
	return status.Analyze(in), nil
}

func formatCondition(l i18n.Localizer, c status.Condition) string {
	args := make([]any, 0, len(c.Params)*2)
	for name, value := range c.Params {
		switch v := value.(type) {
		case time.Time:
			value = l.Time(v)
		case time.Duration:
			value = l.Duration(v)
		}
		args = append(args, name, value)
	}
	return l.T(c.Key, args...)
}

func (b *Bot) statusText(ctx context.Context, l i18n.Localizer) (string, error) {
	rep, err := b.currentReport(ctx)
	if err != nil {
		return "", err
	}
	text := formatCondition(l, rep.Condition)
	if !rep.LastUpdate.IsZero() {
		text += "\n" + l.T("telegram.status.updated", "time", l.DateTime(rep.LastUpdate))
	}
	return text, nil
}

func startOfLocalDay(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func sameLocalDay(a, b time.Time, loc *time.Location) bool {
	aa, bb := a.In(loc), b.In(loc)
	return aa.Year() == bb.Year() && aa.Month() == bb.Month() && aa.Day() == bb.Day()
}

func (b *Bot) summaryCommand(ctx context.Context, l i18n.Localizer, args []string) (string, error) {
	now := b.clock.Now()
	day := now
	if len(args) > 0 {
		parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(args[0]), b.location)
		if err != nil {
			return l.T("telegram.summary.bad_date"), nil
		}
		day = parsed
	}
	return b.summaryText(ctx, l, day, now)
}

func (b *Bot) summaryText(ctx context.Context, l i18n.Localizer, day, now time.Time) (string, error) {
	dayStart := startOfLocalDay(day, b.location)
	end := dayStart.AddDate(0, 0, 1)
	if end.After(now) {
		end = now
	}
	if end.Before(dayStart) {
		end = dayStart
	}
	totals, err := history.EnergyBetween(ctx, b.db, dayStart, end, b.origin, b.interval)
	if err != nil {
		return "", err
	}
	unavailable := l.T("telegram.summary.unavailable")
	production, consumption := unavailable, unavailable
	if totals.Production.Available {
		production = l.Energy(totals.Production.Wh)
	}
	if totals.Consumption.Available {
		consumption = l.Energy(totals.Consumption.Wh)
	}
	share := unavailable
	if totals.Production.Available && totals.Consumption.Available && totals.Consumption.Wh > 0 {
		pct := totals.Production.Wh / totals.Consumption.Wh * 100
		if pct > 100 {
			pct = 100
		}
		if pct < 0 {
			pct = 0
		}
		share = l.Quantity(pct, 0, "%")
	}
	socText := unavailable
	if sameLocalDay(day, now, b.location) {
		rep, rerr := b.currentReport(ctx)
		if rerr != nil {
			return "", rerr
		}
		if rep.SOCKnown {
			socText = l.Quantity(rep.BatterySOC, 0, "%")
		}
	} else {
		if err := history.EnsureSummaries(ctx, b.db, dayStart, end, b.origin, b.interval); err == nil {
			if rows, err := history.HourlySummaries(ctx, b.db, dayStart, end, b.origin); err == nil {
				for _, row := range rows {
					if st, ok := row.Metrics[metric.BMSSOC]; ok {
						socText = l.Quantity(st.Last, 0, "%")
					} else if st, ok := row.Metrics[metric.InvBattSOC]; ok {
						socText = l.Quantity(st.Last, 0, "%")
					}
				}
			}
		}
	}
	dayEvents, err := events.List(ctx, b.db, events.Filter{From: dayStart, To: end, Limit: 1000})
	if err != nil {
		return "", err
	}
	outages := 0
	var outageDuration time.Duration
	for _, ev := range dayEvents {
		if ev.Code != events.CodeGridOutage {
			continue
		}
		outages++
		if ev.Ongoing() {
			if end.After(ev.StartedAt) {
				outageDuration += end.Sub(ev.StartedAt)
			}
		} else {
			outageDuration += ev.Duration()
		}
	}
	lines := []string{
		l.T("telegram.summary.title", "date", l.Date(dayStart)),
		l.T("telegram.summary.production", "value", production),
		l.T("telegram.summary.consumption", "value", consumption),
		l.T("telegram.summary.solar_share", "value", share),
		l.T("telegram.summary.soc", "value", socText),
		l.T("telegram.summary.grid_outages", "count", outages, "duration", l.Duration(outageDuration)),
		l.T("telegram.summary.events", "count", len(dayEvents)),
	}
	return strings.Join(lines, "\n"), nil
}

func (b *Bot) batteryText(ctx context.Context, l i18n.Localizer) (string, error) {
	rep, err := b.currentReport(ctx)
	if err != nil {
		return "", err
	}
	vals := rep.Values
	var lines []string
	if soc, ok := vals[metric.BMSSOC]; ok {
		lines = append(lines, l.T("telegram.battery.soc", "value", l.Quantity(soc, 0, "%")))
	} else if soc, ok := vals[metric.InvBattSOC]; ok {
		lines = append(lines, l.T("telegram.battery.soc", "value", l.Quantity(soc, 0, "%")))
	}
	if v, ok := vals[metric.BMSVoltage]; ok {
		lines = append(lines, l.T("telegram.battery.voltage", "value", l.Quantity(v, 1, "V")))
	}
	if p, ok := vals[metric.BMSPower]; ok {
		lines = append(lines, l.T("telegram.battery.power", "value", l.Power(p)))
	}
	temp, hasTemp := vals[metric.BMSTempMOSFET]
	if !hasTemp {
		temp, hasTemp = vals[metric.BMSTempPack1]
	}
	if !hasTemp {
		temp, hasTemp = vals[metric.InvTemperature]
	}
	if hasTemp {
		lines = append(lines, l.T("telegram.battery.temp", "value", l.Quantity(temp, 1, "°C")))
	}
	if delta, ok := vals[metric.BMSCellDelta]; ok {
		lines = append(lines, l.T("telegram.battery.cell_delta", "value", l.Quantity(delta*1000, 0, "mV")))
	}
	if soh, ok := vals[metric.BMSSOH]; ok {
		lines = append(lines, l.T("telegram.battery.soh", "value", l.Quantity(soh, 0, "%")))
	}
	if cycles, ok := vals[metric.BMSCycles]; ok {
		lines = append(lines, l.T("telegram.battery.cycles", "value", l.Number(math.Round(cycles), 0)))
	}
	if len(lines) == 0 {
		return l.T("telegram.battery.unavailable"), nil
	}
	return l.T("telegram.battery.title") + "\n" + strings.Join(lines, "\n"), nil
}

func (b *Bot) solarText(ctx context.Context, l i18n.Localizer) (string, error) {
	rep, err := b.currentReport(ctx)
	if err != nil {
		return "", err
	}
	now := rep.Now
	unavailable := l.T("telegram.summary.unavailable")
	var lines []string
	if pv, ok := rep.Values[metric.PVPower]; ok {
		lines = append(lines, l.T("telegram.solar.now", "value", l.Power(pv)))
	}
	todayText := unavailable
	if rep.Production.Available {
		todayText = l.Energy(rep.Production.Wh)
	} else if totals, terr := history.EnergyBetween(ctx, b.db, startOfLocalDay(now, b.location), now, b.origin, b.interval); terr == nil && totals.Production.Available {
		todayText = l.Energy(totals.Production.Wh)
	}
	lines = append(lines, l.T("telegram.solar.today", "value", todayText))
	weekStart := startOfLocalDay(now.AddDate(0, 0, -6), b.location)
	weekText := unavailable
	if totals, terr := history.EnergyBetween(ctx, b.db, weekStart, now, b.origin, b.interval); terr == nil && totals.Production.Available {
		weekText = l.Energy(totals.Production.Wh)
	}
	lines = append(lines, l.T("telegram.solar.week", "value", weekText))
	if len(lines) == 0 {
		return l.T("telegram.solar.unavailable"), nil
	}
	return l.T("telegram.solar.title") + "\n" + strings.Join(lines, "\n"), nil
}

func outageStats(rows []events.Event, until time.Time) (int, time.Duration) {
	count := 0
	var duration time.Duration
	for _, ev := range rows {
		if ev.Code != events.CodeGridOutage {
			continue
		}
		count++
		if ev.Ongoing() {
			if until.After(ev.StartedAt) {
				duration += until.Sub(ev.StartedAt)
			}
		} else {
			duration += ev.Duration()
		}
	}
	return count, duration
}

func (b *Bot) gridText(ctx context.Context, l i18n.Localizer) (string, error) {
	rep, err := b.currentReport(ctx)
	if err != nil {
		return "", err
	}
	now := rep.Now
	var first string
	switch {
	case rep.GridOutage:
		first = l.T("telegram.grid.now_off")
	case rep.GridPresentKnown && rep.GridPresent:
		first = l.T("telegram.grid.now_on")
	default:
		first = l.T("telegram.grid.unknown")
	}
	from := startOfLocalDay(now.AddDate(0, 0, -6), b.location)
	rows, err := events.List(ctx, b.db, events.Filter{From: from, To: now.Add(time.Second), Limit: 1000})
	if err != nil {
		return "", err
	}
	count, duration := outageStats(rows, now)
	lines := []string{
		l.T("telegram.grid.title"),
		first,
		l.T("telegram.grid.week_outages", "count", count, "duration", l.Duration(duration)),
	}
	return strings.Join(lines, "\n"), nil
}

func (b *Bot) eventsText(ctx context.Context, l i18n.Localizer) (string, error) {
	rows, err := events.List(ctx, b.db, events.Filter{Limit: 10})
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return l.T("telegram.events.none"), nil
	}
	lines := []string{l.T("telegram.events.title")}
	for _, ev := range rows {
		lines = append(lines, l.T("telegram.events.line",
			"time", l.DateTime(ev.StartedAt),
			"text", events.Sentence(l, ev)))
	}
	return strings.Join(lines, "\n"), nil
}

func shouldNotifyEvent(ev events.Event) bool {
	if CategoryForEvent(ev.Code) == "" {
		return false
	}
	switch ev.Code {
	case events.CodeGridRestored, events.CodeDeviceConnected,
		events.CodeBatteryCharging, events.CodeBatteryDischarging, events.CodeBatteryIdle:
		return true
	}
	return ev.Ongoing()
}

// NotifyEvent sends one message per opted-in chat for an event.
func (b *Bot) NotifyEvent(ctx context.Context, ev events.Event) error {
	if !shouldNotifyEvent(ev) {
		return nil
	}
	chats, err := ListChats(ctx, b.db)
	if err != nil {
		return err
	}
	var errs []error
	for _, chat := range chats {
		if !Notifies(chat.Prefs, ev.Code) {
			continue
		}
		l := b.localizer(chat.Language)
		text := events.Sentence(l, ev) + "\n\n" + l.T("telegram.action."+ev.Code)
		if err := b.client.SendMessage(ctx, chat.ChatID, text); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// CheckDaily sends the daily summary to every chat that has not received it
// today once the configured local hour has been reached.
func (b *Bot) CheckDaily(ctx context.Context) error {
	hour := LoadDailyHour(ctx, b.db)
	now := b.clock.Now().In(b.location)
	if now.Hour() < hour {
		return nil
	}
	dateKey := now.Format("2006-01-02")
	chats, err := ListChats(ctx, b.db)
	if err != nil {
		return err
	}
	var errs []error
	for _, chat := range chats {
		if chat.LastDailyDate == dateKey {
			continue
		}
		l := b.localizer(chat.Language)
		text, err := b.summaryText(ctx, l, now, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("telegram: summary for chat %d: %w", chat.ChatID, err))
			continue
		}
		if err := b.client.SendMessage(ctx, chat.ChatID, text); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := SetLastDailyDate(ctx, b.db, chat.ChatID, dateKey); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
