package bus

import (
	"sync"
	"testing"
	"time"
)

func TestEverySubscriberGetsEveryValue(t *testing.T) {
	b := New[int]()
	a, c := b.Subscribe(8), b.Subscribe(8)
	for i := 1; i <= 3; i++ {
		b.Publish(i)
	}
	for _, s := range []*Subscription[int]{a, c} {
		for want := 1; want <= 3; want++ {
			if got := <-s.C(); got != want {
				t.Errorf("got %d, want %d", got, want)
			}
		}
	}
}

func TestSlowSubscriberNeverBlocksPublisherAndKeepsNewest(t *testing.T) {
	b := New[int]()
	slow := b.Subscribe(2)
	fast := b.Subscribe(1000)

	done := make(chan struct{})
	go func() {
		for i := 1; i <= 500; i++ {
			b.Publish(i)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Publish blocked on a slow subscriber")
	}

	if got := <-slow.C(); got != 499 {
		t.Errorf("slow subscriber's oldest kept value = %d, want 499", got)
	}
	if got := <-slow.C(); got != 500 {
		t.Errorf("slow subscriber's newest value = %d, want 500", got)
	}
	if slow.Dropped() != 498 {
		t.Errorf("dropped = %d, want 498", slow.Dropped())
	}
	if len(fast.C()) != 500 || fast.Dropped() != 0 {
		t.Errorf("fast subscriber lost values: len=%d dropped=%d", len(fast.C()), fast.Dropped())
	}
}

func TestCancelStopsDeliveryAndClosesChannel(t *testing.T) {
	b := New[int]()
	s := b.Subscribe(4)
	b.Publish(1)
	s.Cancel()
	s.Cancel() // safe to repeat
	b.Publish(2)

	if v, ok := <-s.C(); !ok || v != 1 {
		t.Errorf("first receive = %d, %v; want buffered 1", v, ok)
	}
	if _, ok := <-s.C(); ok {
		t.Error("channel should be closed after Cancel")
	}
}

func TestConcurrentPublishAndCancel(t *testing.T) {
	b := New[int]()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				b.Publish(j)
			}
		}()
		go func() {
			defer wg.Done()
			s := b.Subscribe(4)
			for j := 0; j < 20; j++ {
				select {
				case <-s.C():
				default:
				}
			}
			s.Cancel()
		}()
	}
	wg.Wait()
}
