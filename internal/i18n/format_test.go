package i18n

import (
	"testing"
	"time"
)

func TestNumber(t *testing.T) {
	b := MustDefault()
	cases := []struct {
		lang string
		v    float64
		dec  int
		want string
	}{
		{"en", 1234.5, 1, "1,234.5"},
		{"id", 1234.5, 1, "1.234,5"},
		{"en", 1234567, 0, "1,234,567"},
		{"id", 1234567, 0, "1.234.567"},
		{"en", 0.5, 2, "0.50"},
		{"id", 0.5, 2, "0,50"},
		{"en", 999, 0, "999"},
		{"en", 1000, 0, "1,000"},
		{"en", -12.34, 1, "-12.3"},
		{"id", -1234.56, 2, "-1.234,56"},
		{"en", -0.001, 1, "0.0"},
	}
	for _, c := range cases {
		if got := b.Number(c.lang, c.v, c.dec); got != c.want {
			t.Errorf("Number(%s, %v, %d) = %q, want %q", c.lang, c.v, c.dec, got, c.want)
		}
	}
}

func TestEnergyUnitBoundary(t *testing.T) {
	b := MustDefault()
	cases := []struct {
		lang string
		wh   float64
		want string
	}{
		{"en", 0, "0 Wh"},
		{"en", 850, "850 Wh"},
		{"en", 999.4, "999 Wh"},
		{"en", 999.6, "1.00 kWh"}, // rounds up to 1,000, so it must switch units
		{"en", 1000, "1.00 kWh"},
		{"en", 1250, "1.25 kWh"},
		{"id", 1250, "1,25 kWh"},
		{"id", 9999, "10,00 kWh"},
		{"en", 12345, "12.3 kWh"},
		{"id", 12345, "12,3 kWh"},
		{"en", -1500, "-1.50 kWh"},
	}
	for _, c := range cases {
		if got := b.Energy(c.lang, c.wh); got != c.want {
			t.Errorf("Energy(%s, %v) = %q, want %q", c.lang, c.wh, got, c.want)
		}
	}
}

func TestQuantityAndPower(t *testing.T) {
	b := MustDefault()
	if got := b.Quantity("id", 25.6, 1, "V"); got != "25,6 V" {
		t.Errorf("got %q", got)
	}
	if got := b.Quantity("en", 61, 0, "%"); got != "61%" {
		t.Errorf("percent should have no space, got %q", got)
	}
	if got := b.Power("id", 1234.4); got != "1.234 W" {
		t.Errorf("got %q", got)
	}
}

func TestDateAndTime(t *testing.T) {
	b := MustDefault()
	jkt, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Skip("tzdata not available")
	}
	at := time.Date(2026, 12, 21, 12, 5, 0, 0, time.UTC) // 19:05 in Jakarta

	cases := []struct {
		name, lang, got, want string
	}{
		{"en date", "en", b.Date("en", at, jkt), "Dec 21, 2026"},
		{"id date", "id", b.Date("id", at, jkt), "21 Des 2026"},
		{"en time", "en", b.Time("en", at, jkt), "7:05 PM"},
		{"id time", "id", b.Time("id", at, jkt), "19.05"},
		{"en datetime", "en", b.DateTime("en", at, jkt), "Dec 21, 2026, 7:05 PM"},
		{"id datetime", "id", b.DateTime("id", at, jkt), "21 Des 2026, 19.05"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, c.got, c.want)
		}
	}
	// The same instant in another zone shows a different clock time.
	if got := b.Time("id", at, time.UTC); got != "12.05" {
		t.Errorf("UTC time = %q", got)
	}
	// May is "Mei" in Indonesian.
	may := time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC)
	if got := b.Date("id", may, time.UTC); got != "3 Mei 2026" {
		t.Errorf("got %q", got)
	}
}

func TestDuration(t *testing.T) {
	b := MustDefault()
	cases := []struct {
		lang string
		d    time.Duration
		want string
	}{
		{"en", 20 * time.Second, "less than a minute"},
		{"id", 20 * time.Second, "kurang dari semenit"},
		{"en", time.Minute, "1 minute"},
		{"en", 45 * time.Minute, "45 minutes"},
		{"en", time.Hour, "1 hour"},
		{"en", 6*time.Hour + 20*time.Minute, "6 hours 20 minutes"},
		{"id", 6*time.Hour + 20*time.Minute, "6 jam 20 menit"},
		{"id", time.Hour, "1 jam"},
		{"en", 26*time.Hour + 40*time.Minute, "1 day 2 hours"},
		{"id", 50 * time.Hour, "2 hari 2 jam"},
	}
	for _, c := range cases {
		if got := b.Duration(c.lang, c.d); got != c.want {
			t.Errorf("Duration(%s, %v) = %q, want %q", c.lang, c.d, got, c.want)
		}
	}
}

func TestLocalizerMatchesBundle(t *testing.T) {
	l := MustDefault().For("id", time.UTC)
	if got := l.Energy(1250); got != "1,25 kWh" {
		t.Errorf("got %q", got)
	}
	if got := l.Duration(90 * time.Minute); got != "1 jam 30 menit" {
		t.Errorf("got %q", got)
	}
	if got := l.LanguageName("en"); got != "English" {
		t.Errorf("got %q", got)
	}
}
