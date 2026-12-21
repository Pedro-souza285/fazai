package agent

import (
	"os"
	"sync"
	"time"
)

// stdinCloser closes the parent's end of a child's stdin exactly once. On POSIX the close is
// immediate and also wakes a blocked write; on Windows it runs on one goroutine of its own,
// because closing a synchronous pipe waits for a write still in flight (see closeWriteEnd).
type stdinCloser struct {
	f    *os.File
	once sync.Once
	done chan struct{} // closed once the close has returned
}

func newStdinCloser(f *os.File) *stdinCloser {
	return &stdinCloser{f: f, done: make(chan struct{})}
}

// close starts the close the first time and does nothing afterwards.
func (c *stdinCloser) close() {
	c.once.Do(func() { closeWriteEnd(c.f, c.done) })
}

// settle closes stdin if nobody has yet and waits, at most d, for the close to return. It is
// called once the child has exited, when an in-flight write can no longer block: whatever was
// writing fails on the broken pipe and the close completes. It reports whether it did.
func (c *stdinCloser) settle(d time.Duration) bool {
	c.close()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.done:
		return true
	case <-t.C:
		return false
	}
}

// armWriteTimeout bounds one write on a pipe without deadlines (Windows): fail runs if the
// write is still in flight after d. disarm must be called when the write returns; once disarm
// has returned, fail has either already finished or will never run, so a timer that fires late
// can never end the process during a later write or turn.
func armWriteTimeout(d time.Duration, fail func()) (disarm func()) {
	// over is a one-slot lock holding "the write has returned": the timer holds it across fail,
	// so disarm waits for a kill already under way and the kill belongs to this write.
	over := make(chan bool, 1)
	over <- false
	t := time.AfterFunc(d, func() {
		done := <-over
		if !done {
			fail()
		}
		over <- done
	})
	return func() {
		t.Stop()
		<-over
		over <- true
	}
}
