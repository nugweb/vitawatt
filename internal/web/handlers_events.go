package web

import (
	"net/http"
	"time"

	"github.com/nugweb/vitawatt/internal/auth"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/order"
)

type eventLevelOption struct {
	Value string
	Label string
}

type eventRowView struct {
	Time         string
	Level        string
	PillLevel    string
	Icon         string
	LevelLabel   string
	Sentence     string
	Technical    string
	Ongoing      bool
	OngoingLabel string
}

type eventsView struct {
	From   string
	To     string
	Level  string
	Levels []eventLevelOption
	Rows   []eventRowView
	Error  string
}

func (w *Web) handleEvents(wr http.ResponseWriter, r *http.Request, user auth.User, _ auth.Session) {
	q := r.URL.Query()
	loc := w.locationFor(r)
	now := time.Now().In(loc)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	defFrom := day.AddDate(0, 0, -6)
	defTo := day
	fromRaw, toRaw := q.Get("from"), q.Get("to")
	levelRaw := q.Get("level")

	p := w.r.NewPage(r, loc, "events.title")
	p.Current = "events"
	p.Nav = buildNav(w.navItems(p.L, user.IsAdmin()))
	if !auth.RequestHTTPS(r) {
		p.Banners = append(p.Banners, InsecureBanner(p.L))
	}

	view := eventsView{
		From:  fromRaw,
		To:    toRaw,
		Level: levelRaw,
		Levels: []eventLevelOption{
			{Value: "", Label: p.L.T("events.filter.all")},
			{Value: string(events.LevelInfo), Label: p.L.T("events.level.info")},
			{Value: string(events.LevelWarning), Label: p.L.T("events.level.warning")},
			{Value: string(events.LevelDanger), Label: p.L.T("events.level.danger")},
		},
	}
	if view.From == "" {
		view.From = defFrom.Format(exportDateLayout)
	}
	if view.To == "" {
		view.To = defTo.Format(exportDateLayout)
	}
	if levelRaw != "" && levelRaw != string(events.LevelInfo) && levelRaw != string(events.LevelWarning) && levelRaw != string(events.LevelDanger) {
		view.Level = ""
		levelRaw = ""
	}

	parse := func(raw string) (time.Time, bool) {
		t, err := time.ParseInLocation(exportDateLayout, raw, loc)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	fromDay, fromOK := parse(view.From)
	toDay, toOK := parse(view.To)
	status := http.StatusOK
	if !fromOK || !toOK {
		view.Error = p.L.T("events.error.bad_date")
		status = http.StatusBadRequest
	} else {
		if toDay.Before(fromDay) {
			fromDay, toDay = toDay, fromDay
			view.From, view.To = fromDay.Format(exportDateLayout), toDay.Format(exportDateLayout)
		}
		var filter events.Filter
		filter.From = fromDay
		filter.To = toDay.AddDate(0, 0, 1)
		filter.Level = events.Level(levelRaw)
		rows, err := events.List(r.Context(), w.auth.DB(), filter)
		if err != nil {
			w.opts.Log.Error("list events", "err", err)
			w.renderError(wr, r, auth.User{}, http.StatusInternalServerError, "error.internal")
			return
		}
		for _, ev := range order.NewestFirst(rows, func(ev events.Event) time.Time { return ev.StartedAt }) {
			row := eventRowView{
				Time:       p.L.DateTime(ev.StartedAt),
				Level:      string(ev.Level),
				LevelLabel: p.L.T("events.level." + string(ev.Level)),
				Sentence:   events.Sentence(p.L, ev),
				Technical:  events.TechnicalText(ev),
				Ongoing:    ev.Ongoing(),
			}
			row.OngoingLabel = p.L.T("events.ongoing")
			switch ev.Level {
			case events.LevelDanger:
				row.PillLevel, row.Icon = "danger", "octagon-alert"
			case events.LevelInfo:
				row.PillLevel, row.Icon = "info", "info"
			default:
				row.PillLevel, row.Icon = "warn", "triangle-alert"
			}
			view.Rows = append(view.Rows, row)
		}
	}

	p.Data = view
	w.r.Render(wr, status, "events", p)
}
