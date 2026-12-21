package i18n

import "time"

// Glossary terms, in the order the Learn page shows them. Their texts live
// under glossary.term.<id>.name and glossary.term.<id>.meaning.
var GlossaryTerms = []string{"volt", "ampere", "watt", "energy", "va", "soc", "soh", "cell_delta"}

// Localizer is a Bundle bound to one language and time zone. Handlers put one
// in the template data so templates can write {{ .L.T "key" }}.
type Localizer struct {
	B    *Bundle
	Lang string
	Loc  *time.Location
}

// For returns a Localizer. Unknown languages and a nil location fall back to
// English and UTC.
func (b *Bundle) For(lang string, loc *time.Location) Localizer {
	if !b.Has(lang) {
		lang = Fallback
	}
	if loc == nil {
		loc = time.UTC
	}
	return Localizer{B: b, Lang: lang, Loc: loc}
}

func (l Localizer) T(key string, params ...any) string { return l.B.T(l.Lang, key, params...) }

func (l Localizer) Number(v float64, decimals int) string { return l.B.Number(l.Lang, v, decimals) }

func (l Localizer) Quantity(v float64, decimals int, unit string) string {
	return l.B.Quantity(l.Lang, v, decimals, unit)
}

func (l Localizer) Energy(wh float64) string { return l.B.Energy(l.Lang, wh) }

func (l Localizer) Power(w float64) string { return l.B.Power(l.Lang, w) }

func (l Localizer) Date(t time.Time) string { return l.B.Date(l.Lang, t, l.Loc) }

func (l Localizer) ShortDate(t time.Time) string { return l.B.ShortDate(l.Lang, t, l.Loc) }

func (l Localizer) Weekday(day time.Weekday) string { return l.B.Weekday(l.Lang, day) }

func (l Localizer) WeekdayDate(t time.Time) string {
	return l.B.WeekdayDate(l.Lang, t, l.Loc)
}

func (l Localizer) Hour(t time.Time) string { return l.B.Hour(l.Lang, t, l.Loc) }

func (l Localizer) Time(t time.Time) string { return l.B.Time(l.Lang, t, l.Loc) }

func (l Localizer) DateTime(t time.Time) string { return l.B.DateTime(l.Lang, t, l.Loc) }

func (l Localizer) Duration(d time.Duration) string { return l.B.Duration(l.Lang, d) }

// LocationName returns the IANA name of the localizer's time zone.
func (l Localizer) LocationName() string { return LocationName(l.Loc) }

// ZoneLabel describes the localizer's time zone at t, such as
// "WIB / Asia/Jakarta".
func (l Localizer) ZoneLabel(t time.Time) string { return ZoneLabel(l.Loc, t) }

// Term returns the name and plain-language meaning of a glossary term.
func (l Localizer) Term(id string) (name, meaning string) {
	return l.TermName(id), l.TermMeaning(id)
}

// TermName and TermMeaning exist for templates, which cannot take two results.
func (l Localizer) TermName(id string) string { return l.T("glossary.term." + id + ".name") }

func (l Localizer) TermMeaning(id string) string { return l.T("glossary.term." + id + ".meaning") }

// LanguageName returns a language's own name.
func (l Localizer) LanguageName(lang string) string { return l.B.Name(lang) }

// Languages lists the available language tags.
func (l Localizer) Languages() []string { return l.B.Languages() }
