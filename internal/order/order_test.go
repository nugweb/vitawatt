package order_test

import (
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/order"
)

func TestNewestFirstOrdersByTimeDescendingAndKeepsInput(t *testing.T) {
	base := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)
	items := []struct {
		name string
		at   time.Time
	}{
		{"middle", base},
		{"oldest", base.Add(-time.Hour)},
		{"newest", base.Add(time.Hour)},
		{"middle-2", base},
	}
	got := order.NewestFirst(items, func(v struct {
		name string
		at   time.Time
	}) time.Time {
		return v.at
	})
	want := []string{"newest", "middle", "middle-2", "oldest"}
	for i, name := range want {
		if got[i].name != name {
			t.Fatalf("position %d = %q, want %q (all: %+v)", i, got[i].name, name, got)
		}
	}
	if items[0].name != "middle" {
		t.Fatalf("input slice was modified: %+v", items)
	}
}
