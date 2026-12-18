package core

import (
	"testing"
	"time"
)

func TestBusDeliversInOrderAndNeverBlocks(t *testing.T) {
	var b Bus
	ch, stop := b.Subscribe()
	defer stop()
	start := time.Now()
	for i := 0; i < 5000; i++ {
		kind := EvLevel
		if i%100 == 0 {
			kind = EvState
		}
		b.Publish(Event{Kind: kind, Turn: i})
	}
	if time.Since(start) > time.Second {
		t.Fatal("Publish blocked on a slow subscriber")
	}
	last, states := -1, 0
	deadline := time.After(3 * time.Second)
	for states < 50 {
		select {
		case ev := <-ch:
			if ev.Turn <= last {
				t.Fatalf("out of order: %d after %d", ev.Turn, last)
			}
			last = ev.Turn
			if ev.Kind == EvState {
				states++
			}
			if ev.At.IsZero() {
				t.Fatal("event not stamped")
			}
		case <-deadline:
			t.Fatalf("only %d of 50 state events arrived; non-droppable events must never be lost", states)
		}
	}
}

func TestBusUnsubscribe(t *testing.T) {
	var b Bus
	ch, stop := b.Subscribe()
	stop()
	stop() // idempotent
	b.Publish(Event{Kind: EvState})
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("event delivered after unsubscribe")
		}
	case <-time.After(time.Second):
		t.Fatal("channel not closed after unsubscribe")
	}
}
