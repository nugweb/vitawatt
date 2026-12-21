// Package bus fans values out to subscribers inside the process. Publishing
// never blocks: a subscriber that cannot keep up loses its oldest values.
package bus

import "sync"

// Bus delivers each published value to every subscriber.
type Bus[T any] struct {
	mu   sync.RWMutex
	subs map[*Subscription[T]]struct{}
}

// New returns an empty bus.
func New[T any]() *Bus[T] {
	return &Bus[T]{subs: map[*Subscription[T]]struct{}{}}
}

// Subscription is one subscriber's queue.
type Subscription[T any] struct {
	bus     *Bus[T]
	ch      chan T
	mu      sync.Mutex
	dropped uint64
	closed  bool
}

// C returns the channel values arrive on. It is closed by Cancel.
func (s *Subscription[T]) C() <-chan T { return s.ch }

// Dropped returns how many values were discarded because the queue was full.
func (s *Subscription[T]) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Cancel stops delivery and closes the channel. It is safe to call twice.
func (s *Subscription[T]) Cancel() {
	s.bus.mu.Lock()
	delete(s.bus.subs, s)
	s.bus.mu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

// Subscribe registers a subscriber that buffers up to size values.
func (b *Bus[T]) Subscribe(size int) *Subscription[T] {
	if size < 1 {
		size = 1
	}
	s := &Subscription[T]{bus: b, ch: make(chan T, size)}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// Publish hands v to every subscriber without waiting for any of them. When a
// subscriber's queue is full, its oldest value is dropped to make room, so
// slow consumers see recent data rather than stale data.
func (b *Bus[T]) Publish(v T) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for s := range b.subs {
		s.deliver(v)
	}
}

func (s *Subscription[T]) deliver(v T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for {
		select {
		case s.ch <- v:
			return
		default:
		}
		select {
		case <-s.ch:
			s.dropped++
		default:
		}
	}
}
