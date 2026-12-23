package live

import "sync"

// Hub holds the current state, numbered by the global revision, and wakes
// subscribers when it changes. Each subscriber builds its own view from the
// state, so one poll feeds every subscriber.
type Hub[T any] struct {
	mu   sync.Mutex
	rev  int64
	cur  T
	subs map[chan struct{}]struct{}
}

// NewHub returns an empty hub.
func NewHub[T any]() *Hub[T] { return &Hub[T]{subs: map[chan struct{}]struct{}{}} }

// Publish replaces the state, advances the revision, and wakes subscribers.
func (h *Hub[T]) Publish(v T) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rev++
	h.cur = v
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default: // already woken; it reads the latest state anyway
		}
	}
	return h.rev
}

// Current returns the state and its revision.
func (h *Hub[T]) Current() (T, int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cur, h.rev
}

// Subscribe returns a channel that receives after every Publish, coalesced,
// and a function that ends the subscription.
func (h *Hub[T]) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}
