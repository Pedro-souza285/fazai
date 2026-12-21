package win32

import (
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// After a failure GDI is used until the retry delay passes; the delay doubles with each failure in
// a row, so a session where duplication never works (Windows Sandbox, some remote sessions and
// virtual GPUs) stops paying for the attempt.
const (
	dxgiRetryAfterFailure = 30 * time.Second
	dxgiMaxRetryDelay     = 10 * time.Minute
)

// retryDelay is how long GDI stays in use after the n-th failure in a row (n >= 1).
func retryDelay(n int) time.Duration {
	d := dxgiRetryAfterFailure
	for i := 1; i < n && d < dxgiMaxRetryDelay; i++ {
		d *= 2
	}
	return min(d, dxgiMaxRetryDelay)
}

// duplicator is one monitor's live Desktop Duplication.
type duplicator interface {
	// capture returns the current frame as displayed. The size must be wantW×wantH; anything
	// else (a mode change) is a staleError.
	capture(wantW, wantH int) (*image.RGBA, error)
	// close releases the duplication; it is called once.
	close()
}

// staleError marks a duplication that no longer matches the desktop (access lost, a mode or
// rotation change, a removed device): rebuilding it once may succeed.
type staleError struct{ err error }

func (e *staleError) Error() string { return e.err.Error() }
func (e *staleError) Unwrap() error { return e.err }

// errNoDuplication is returned where Desktop Duplication does not exist (non-Windows builds).
var errNoDuplication = errors.New("win32: desktop duplication is not available")

// openPlatformDuplication opens a duplication of the named monitor; the Windows build sets it.
var openPlatformDuplication func(name string) (duplicator, error)

// dxgiCapturer keeps one duplication per monitor. A D3D immediate context is not thread safe, so
// every use goes through mu. The zero value is ready; open and now are seams for tests.
type dxgiCapturer struct {
	open func(name string) (duplicator, error)
	now  func() time.Time

	mu        sync.Mutex
	dups      map[string]duplicator
	failedAt  time.Time
	failures  int // in a row
	lastError error
	logged    bool
}

// capture returns the monitor named name as displayed, or an error that sends the caller to GDI.
// A failure is remembered for retryDelay so every screenshot does not pay for a doomed setup.
func (c *dxgiCapturer) capture(name string, wantW, wantH int) (*image.RGBA, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if c.failures > 0 && now.Sub(c.failedAt) < retryDelay(c.failures) {
		return nil, fmt.Errorf("win32: desktop duplication backing off: %w", c.lastError)
	}
	img, err := c.captureLocked(name, wantW, wantH)
	var stale *staleError
	if errors.As(err, &stale) {
		// Mode change, desktop switch or fullscreen app: rebuild the duplication once.
		c.drop(name)
		img, err = c.captureLocked(name, wantW, wantH)
	}
	if err != nil {
		c.drop(name)
		c.failedAt, c.lastError = c.clock(), err
		c.failures++
		return nil, err
	}
	c.failedAt, c.failures, c.lastError, c.logged = time.Time{}, 0, nil, false
	return img, nil
}

func (c *dxgiCapturer) captureLocked(name string, wantW, wantH int) (*image.RGBA, error) {
	d := c.dups[name]
	if d == nil {
		open := c.open
		if open == nil {
			open = openPlatformDuplication
		}
		if open == nil {
			return nil, errNoDuplication
		}
		var err error
		if d, err = open(name); err != nil {
			return nil, err
		}
		if d == nil {
			return nil, fmt.Errorf("win32: no duplication of %s", name)
		}
		if c.dups == nil {
			c.dups = map[string]duplicator{}
		}
		c.dups[name] = d
	}
	return d.capture(wantW, wantH)
}

func (c *dxgiCapturer) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// noteFallback reports whether this is the first GDI fallback since duplication last worked, so
// the reason is logged once instead of on every screenshot.
func (c *dxgiCapturer) noteFallback() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	first := !c.logged
	c.logged = true
	return first
}

func (c *dxgiCapturer) drop(name string) {
	if d := c.dups[name]; d != nil {
		delete(c.dups, name)
		d.close()
	}
}

// prune releases duplications of monitors that are no longer listed (unplugged, renamed after a
// topology change), so their GPU resources do not outlive them.
func (c *dxgiCapturer) prune(outs []desktop.Output) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := range c.dups {
		listed := false
		for _, o := range outs {
			if o.Name == n {
				listed = true
				break
			}
		}
		if !listed {
			c.drop(n)
		}
	}
}

// close releases every duplication; the capturer stays usable and reopens them on demand.
func (c *dxgiCapturer) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := range c.dups {
		c.drop(n)
	}
}
