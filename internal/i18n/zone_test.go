package i18n

import (
	"testing"
	"time"
)

func TestSameInstantRendersDifferentlyPerZone(t *testing.T) {
	at := time.Date(2026, 12, 21, 19, 14, 0, 0, time.UTC)
	jkt, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatal(err)
	}
	b := MustDefault()
	utcEN := b.For("en", time.UTC)
	jktEN := b.For("en", jkt)
	if utcEN.DateTime(at) == jktEN.DateTime(at) {
		t.Fatalf("UTC and Jakarta rendered the same datetime: %q", utcEN.DateTime(at))
	}
	if got := utcEN.DateTime(at); got != "Dec 21, 2026, 7:14 PM" {
		t.Errorf("UTC en datetime = %q", got)
	}
	if got := jktEN.DateTime(at); got != "Dec 22, 2026, 2:14 AM" {
		t.Errorf("Jakarta en datetime = %q", got)
	}
	idJkt := b.For("id", jkt)
	if got := idJkt.DateTime(at); got != "22 Des 2026, 02.14" {
		t.Errorf("Jakarta id datetime = %q", got)
	}
	if got := idJkt.ZoneLabel(at); got != "WIB / Asia/Jakarta" {
		t.Errorf("Jakarta zone label = %q", got)
	}
	if got := utcEN.ZoneLabel(at); got != "UTC" {
		t.Errorf("UTC zone label = %q", got)
	}
	if got := utcEN.LocationName(); got != "UTC" {
		t.Errorf("UTC location name = %q", got)
	}
	if got := jktEN.LocationName(); got != "Asia/Jakarta" {
		t.Errorf("Jakarta location name = %q", got)
	}
}
