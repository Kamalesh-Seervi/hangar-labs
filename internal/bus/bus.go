// Package bus is an in-process, typed publish/subscribe event bus.
//
// Publishing never blocks: each subscriber has a bounded buffer and, when it
// falls behind, its oldest undelivered events are dropped and counted. This
// keeps slow consumers (a stalled browser tab on an SSE stream) from ever
// stalling producers (an install job or a cluster watcher).
package bus

import (
	"sync"
	"sync/atomic"
)

// DefaultBuffer is the subscriber buffer size used when Subscribe gets <= 0.
const DefaultBuffer = 256

// Bus fans out values of type T to subscribers.
type Bus[T any] struct {
	mu        sync.RWMutex
	subs      map[*Subscription[T]]struct{}
	closed    bool
	published atomic.Uint64
}

// New returns an empty bus.
func New[T any]() *Bus[T] {
	return &Bus[T]{subs: make(map[*Subscription[T]]struct{})}
}

// Subscription receives events published after it was created.
type Subscription[T any] struct {
	bus     *Bus[T]
	ch      chan T
	filter  func(T) bool
	dropped atomic.Uint64
	closed  bool // guarded by bus.mu
}

// Subscribe registers a subscriber with the given buffer size. filter, when
// non-nil, selects which events are delivered (it runs on the publisher's
// goroutine and must be fast and non-blocking).
func (b *Bus[T]) Subscribe(buffer int, filter func(T) bool) *Subscription[T] {
	if buffer <= 0 {
		buffer = DefaultBuffer
	}
	s := &Subscription[T]{bus: b, ch: make(chan T, buffer), filter: filter}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		s.closed = true
		close(s.ch)
		return s
	}
	b.subs[s] = struct{}{}
	return s
}

// Publish delivers v to every matching subscriber without blocking.
func (b *Bus[T]) Publish(v T) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	b.published.Add(1)
	for s := range b.subs {
		if s.filter != nil && !s.filter(v) {
			continue
		}
		s.deliver(v)
	}
}

// Published returns the number of events published so far.
func (b *Bus[T]) Published() uint64 { return b.published.Load() }

// Subscribers returns the current number of subscribers.
func (b *Bus[T]) Subscribers() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// Close closes every subscription; later publishes are ignored.
func (b *Bus[T]) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for s := range b.subs {
		s.closeLocked()
	}
}

// C returns the channel events arrive on. It is closed when the subscription
// or the bus is closed.
func (s *Subscription[T]) C() <-chan T { return s.ch }

// Dropped returns how many events were discarded because the subscriber lagged.
func (s *Subscription[T]) Dropped() uint64 { return s.dropped.Load() }

// Close unsubscribes. It is safe to call more than once and concurrently with Publish.
func (s *Subscription[T]) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	s.closeLocked()
}

func (s *Subscription[T]) closeLocked() {
	if s.closed {
		return
	}
	s.closed = true
	delete(s.bus.subs, s)
	close(s.ch)
}

// deliver sends v, evicting the oldest buffered events if the buffer is full.
// It is called with bus.mu read-locked, so the channel cannot be closed underneath.
func (s *Subscription[T]) deliver(v T) {
	const maxEvictions = 4 // bounded in case concurrent publishers keep refilling
	for range maxEvictions {
		select {
		case s.ch <- v:
			return
		default:
		}
		select {
		case <-s.ch:
			s.dropped.Add(1)
		default:
		}
	}
	s.dropped.Add(1) // give up on v itself rather than spin
}
