package agent

import (
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestArmWriteTimeoutDisarmedNeverFires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fired atomic.Int32
		disarm := armWriteTimeout(5*time.Millisecond, func() { fired.Add(1) })
		disarm()
		time.Sleep(time.Hour) // the bubble's clock: every timer that could fire has
		synctest.Wait()
		if got := fired.Load(); got != 0 {
			t.Fatalf("fail ran %d times after disarm", got)
		}
		disarm() // idempotent
	})
}

func TestArmWriteTimeoutFiresWhileArmed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fired atomic.Int32
		disarm := armWriteTimeout(5*time.Millisecond, func() { fired.Add(1) })
		time.Sleep(10 * time.Millisecond)
		synctest.Wait()
		if got := fired.Load(); got != 1 {
			t.Fatalf("fail ran %d times, want 1", got)
		}
		disarm()
	})
}

func TestArmWriteTimeoutLateFireFinishesBeforeDisarm(t *testing.T) {
	// The timer fires while the write is still in flight; disarm (the write returning) must
	// wait for fail, so a kill is never left to land in a later write or turn.
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var finished, returned atomic.Bool
		disarm := armWriteTimeout(time.Millisecond, func() {
			<-release
			finished.Store(true)
		})
		time.Sleep(2 * time.Millisecond) // the timer fires; fail blocks on release
		synctest.Wait()
		go func() {
			disarm()
			returned.Store(true)
		}()
		synctest.Wait() // disarm is blocked behind fail
		if returned.Load() {
			t.Fatal("disarm returned while fail was still running")
		}
		close(release)
		synctest.Wait()
		if !finished.Load() || !returned.Load() {
			t.Fatalf("finished = %v, disarm returned = %v; want both", finished.Load(), returned.Load())
		}
	})
}

func TestStdinCloserClosesOnceAndSettles(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c := newStdinCloser(w)
	c.close()
	c.close()
	if !c.settle(5 * time.Second) {
		t.Fatal("close did not settle")
	}
	if !c.settle(time.Millisecond) {
		t.Fatal("a settled close reported unsettled")
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after close = %v, want os.ErrClosed", err)
	}
	// The reader sees the end of its input, as the child would.
	buf := make([]byte, 1)
	if n, err := r.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("read after close = %d, %v; want 0, io.EOF", n, err)
	}
}

func TestStdinCloserSettleWithoutClose(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c := newStdinCloser(w)
	if !c.settle(5 * time.Second) {
		t.Fatal("settle did not close an open stdin")
	}
	buf := make([]byte, 1)
	if n, err := r.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("read after settle = %d, %v; want 0, io.EOF", n, err)
	}
}
