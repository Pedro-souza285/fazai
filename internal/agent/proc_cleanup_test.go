package agent

import (
	"errors"
	"testing"
)

func TestGatedCleanup(t *testing.T) {
	cleanErr := errors.New("cleanup failed")
	t.Run("drained runs cleanup", func(t *testing.T) {
		calls := 0
		err := gatedCleanup(true, func() error { calls++; return cleanErr })
		if calls != 1 || !errors.Is(err, cleanErr) {
			t.Fatalf("calls %d, err %v; want one call and its error", calls, err)
		}
	})
	t.Run("unknown refuses", func(t *testing.T) {
		calls := 0
		err := gatedCleanup(false, func() error { calls++; return nil })
		if calls != 0 || !errors.Is(err, errCleanupRefused) {
			t.Fatalf("calls %d, err %v; want no call and errCleanupRefused", calls, err)
		}
	})
	t.Run("drained without cleanup", func(t *testing.T) {
		if err := gatedCleanup(true, nil); err != nil {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRPCRunCleanupGated(t *testing.T) {
	t.Run("unknown refuses for good", func(t *testing.T) {
		calls := 0
		p := &rpcProcess{cleanup: func() error { calls++; return nil }}
		err := p.runCleanup(false)
		if !errors.Is(err, errCleanupRefused) {
			t.Fatalf("err = %v, want errCleanupRefused", err)
		}
		// A refusal consumes cleanup: a later drained call never touches the tree.
		if err := p.runCleanup(true); !errors.Is(err, errCleanupRefused) || calls != 0 {
			t.Fatalf("second call: err %v, calls %d; want the refusal kept and no call", err, calls)
		}
	})
	t.Run("drained runs once", func(t *testing.T) {
		calls := 0
		cleanErr := errors.New("remove failed")
		p := &rpcProcess{cleanup: func() error { calls++; return cleanErr }}
		if err := p.runCleanup(true); !errors.Is(err, cleanErr) {
			t.Fatalf("err = %v, want the cleanup error", err)
		}
		if err := p.runCleanup(true); !errors.Is(err, cleanErr) || calls != 1 {
			t.Fatalf("second call: err %v, calls %d; want one call", err, calls)
		}
	})
}
