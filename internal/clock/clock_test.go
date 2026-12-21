package clock

import (
	"context"
	"testing"
	"time"
)

func TestFakeSleepWakesWhenTimeAdvances(t *testing.T) {
	f := NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	done := make(chan bool, 1)
	go func() { done <- f.Sleep(context.Background(), 10*time.Second) }()
	f.WaitForSleepers(1)

	f.Advance(9 * time.Second)
	select {
	case <-done:
		t.Fatal("woke before the deadline")
	case <-time.After(20 * time.Millisecond):
	}
	f.Advance(time.Second)
	if ok := <-done; !ok {
		t.Error("Sleep should report the full duration elapsed")
	}
	if got := f.Now(); !got.Equal(time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)) {
		t.Errorf("Now = %v", got)
	}
}

func TestFakeSleepStopsOnContextCancel(t *testing.T) {
	f := NewFake(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- f.Sleep(ctx, time.Hour) }()
	f.WaitForSleepers(1)
	cancel()
	if ok := <-done; ok {
		t.Error("a canceled Sleep must report false")
	}
	if f.Sleepers() != 0 {
		t.Errorf("sleepers = %d after cancel", f.Sleepers())
	}
}

func TestRealSleep(t *testing.T) {
	var c Real
	if !c.Sleep(context.Background(), time.Millisecond) {
		t.Error("short sleep should complete")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c.Sleep(ctx, time.Hour) {
		t.Error("sleep on a canceled context must return false")
	}
}
