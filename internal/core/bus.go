package core

import (
	"sync"
	"time"
)

// Bus fans events out to subscribers without ever blocking the publisher. Each subscriber has its
// own queue; when a subscriber falls more than DropAfter events behind, droppable kinds (level,
// partial, assistant delta) are discarded for it while everything else is kept.
type Bus struct {
	mu   sync.Mutex
	subs map[*subscriber]struct{}
}

// DropAfter is the queue length past which droppable events are discarded for a subscriber.
const DropAfter = 256

type subscriber struct {
	mu     sync.Mutex
	queue  []Event
	wake   chan struct{}
	out    chan Event
	closed chan struct{}
}

// Droppable reports whether an event kind may be lost by a slow subscriber.
func Droppable(k EventKind) bool {
	return k == EvLevel || k == EvPartial || k == EvAssistantDelta
}

// Subscribe registers a subscriber. Call the returned function to unsubscribe.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	s := &subscriber{wake: make(chan struct{}, 1), out: make(chan Event, 64), closed: make(chan struct{})}
	b.mu.Lock()
	if b.subs == nil {
		b.subs = map[*subscriber]struct{}{}
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	go s.pump()
	var once sync.Once
	return s.out, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, s)
			b.mu.Unlock()
			close(s.closed)
		})
	}
}

// Publish stamps ev (if At is zero) and queues it for every subscriber.
func (b *Bus) Publish(ev Event) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	b.mu.Lock()
	subs := make([]*subscriber, 0, len(b.subs))
	for s := range b.subs {
		subs = append(subs, s)
	}
	b.mu.Unlock()
	for _, s := range subs {
		s.mu.Lock()
		if len(s.queue) >= DropAfter && Droppable(ev.Kind) {
			s.mu.Unlock()
			continue
		}
		s.queue = append(s.queue, ev)
		s.mu.Unlock()
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (s *subscriber) pump() {
	defer close(s.out)
	for {
		s.mu.Lock()
		q := s.queue
		s.queue = nil
		s.mu.Unlock()
		for _, ev := range q {
			select {
			case s.out <- ev:
			case <-s.closed:
				return
			}
		}
		select {
		case <-s.wake:
		case <-s.closed:
			return
		}
	}
}
