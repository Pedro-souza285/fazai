package win32

import (
	"errors"
	"image"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// fakeDup is a duplication whose frames and failures a test scripts.
type fakeDup struct {
	name   string
	errs   []error // returned by successive captures; nil or exhausted means a frame
	calls  int
	closed int
}

func (d *fakeDup) capture(w, h int) (*image.RGBA, error) {
	d.calls++
	if len(d.errs) > 0 {
		err := d.errs[0]
		d.errs = d.errs[1:]
		if err != nil {
			return nil, err
		}
	}
	return image.NewRGBA(image.Rect(0, 0, w, h)), nil
}

func (d *fakeDup) close() { d.closed++ }

// fakeOpener hands out scripted duplications and records every one it opened.
type fakeOpener struct {
	mu      sync.Mutex
	openErr []error
	dupErrs [][]error
	opened  []*fakeDup
}

func (o *fakeOpener) open(name string) (duplicator, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.openErr) > 0 {
		err := o.openErr[0]
		o.openErr = o.openErr[1:]
		if err != nil {
			return nil, err
		}
	}
	d := &fakeDup{name: name}
	if len(o.dupErrs) > 0 {
		d.errs = o.dupErrs[0]
		o.dupErrs = o.dupErrs[1:]
	}
	o.opened = append(o.opened, d)
	return d, nil
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newTestCapturer(o *fakeOpener) (*dxgiCapturer, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_000_000, 0)}
	return &dxgiCapturer{open: o.open, now: clk.now}, clk
}

func TestRetryDelayBacksOff(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i, w := range want {
		if got := retryDelay(i + 1); got != w {
			t.Errorf("retryDelay(%d) = %v, want %v", i+1, got, w)
		}
	}
	for _, n := range []int{0, -1, 1000, int(^uint(0) >> 1)} {
		if d := retryDelay(n); d < dxgiRetryAfterFailure || d > dxgiMaxRetryDelay {
			t.Errorf("retryDelay(%d) = %v, outside [%v, %v]", n, d, dxgiRetryAfterFailure, dxgiMaxRetryDelay)
		}
	}
}

func TestCaptureReusesDuplication(t *testing.T) {
	o := &fakeOpener{}
	c, _ := newTestCapturer(o)
	for range 3 {
		img, err := c.capture(`\\.\DISPLAY1`, 4, 3)
		if err != nil || img.Bounds().Dx() != 4 || img.Bounds().Dy() != 3 {
			t.Fatalf("capture = %v, %v", img, err)
		}
	}
	if len(o.opened) != 1 || o.opened[0].calls != 3 {
		t.Fatalf("opened %d duplications, first captured %d times; want 1 and 3", len(o.opened), o.opened[0].calls)
	}
}

func TestCaptureBacksOffAfterFailure(t *testing.T) {
	boom := errors.New("no GPU access")
	o := &fakeOpener{openErr: []error{boom, boom}}
	c, clk := newTestCapturer(o)
	if _, err := c.capture("A", 2, 2); !errors.Is(err, boom) {
		t.Fatalf("first capture: %v, want %v", err, boom)
	}
	// Within the delay nothing is opened and the last error is reported.
	clk.t = clk.t.Add(dxgiRetryAfterFailure - time.Second)
	if _, err := c.capture("A", 2, 2); !errors.Is(err, boom) {
		t.Fatalf("capture while backing off: %v", err)
	}
	if len(o.opened) != 0 || len(o.openErr) != 1 {
		t.Fatalf("an open was attempted while backing off")
	}
	// After it, one attempt; a second failure doubles the delay.
	clk.t = clk.t.Add(2 * time.Second)
	if _, err := c.capture("A", 2, 2); !errors.Is(err, boom) {
		t.Fatalf("retry: %v", err)
	}
	if len(o.openErr) != 0 {
		t.Fatal("the retry did not try to open")
	}
	clk.t = clk.t.Add(dxgiRetryAfterFailure + time.Second)
	if _, err := c.capture("A", 2, 2); err == nil || len(o.opened) != 0 {
		t.Fatalf("second failure must back off for %v: err %v, opened %d", retryDelay(2), err, len(o.opened))
	}
	clk.t = clk.t.Add(retryDelay(2))
	if _, err := c.capture("A", 2, 2); err != nil {
		t.Fatalf("capture after the longer delay: %v", err)
	}
	// Success resets the count and the log note.
	if c.failures != 0 || c.lastError != nil || c.logged {
		t.Fatalf("success left failures=%d lastError=%v logged=%v", c.failures, c.lastError, c.logged)
	}
}

func TestCaptureRebuildsStaleDuplicationOnce(t *testing.T) {
	lost := &staleError{errors.New("access lost")}
	o := &fakeOpener{dupErrs: [][]error{{lost}}}
	c, _ := newTestCapturer(o)
	if _, err := c.capture("A", 2, 2); err != nil {
		t.Fatalf("capture after a rebuild: %v", err)
	}
	if len(o.opened) != 2 || o.opened[0].closed != 1 || o.opened[1].closed != 0 {
		t.Fatalf("opened %d, closes %d/%d; want the stale one closed and a new one kept", len(o.opened), o.opened[0].closed, o.opened[1].closed)
	}
	if c.failures != 0 {
		t.Fatalf("a successful rebuild counted as a failure")
	}
}

func TestCaptureStaleTwiceFails(t *testing.T) {
	lost := &staleError{errors.New("mode changed")}
	o := &fakeOpener{dupErrs: [][]error{{lost}, {lost}}}
	c, _ := newTestCapturer(o)
	_, err := c.capture("A", 2, 2)
	var stale *staleError
	if !errors.As(err, &stale) {
		t.Fatalf("capture = %v, want the stale error", err)
	}
	if len(o.opened) != 2 || o.opened[0].closed != 1 || o.opened[1].closed != 1 || len(c.dups) != 0 {
		t.Fatalf("both duplications must be released: opened %d, dups left %d", len(o.opened), len(c.dups))
	}
	if c.failures != 1 {
		t.Fatalf("failures = %d, want 1", c.failures)
	}
}

func TestCaptureFailureReleasesDuplication(t *testing.T) {
	o := &fakeOpener{dupErrs: [][]error{{errors.New("map failed")}}}
	c, _ := newTestCapturer(o)
	if _, err := c.capture("A", 2, 2); err == nil {
		t.Fatal("capture succeeded")
	}
	if len(o.opened) != 1 || o.opened[0].closed != 1 || len(c.dups) != 0 {
		t.Fatalf("the failed duplication was kept")
	}
}

func TestCaptureNilDuplication(t *testing.T) {
	c := &dxgiCapturer{open: func(string) (duplicator, error) { return nil, nil }}
	if _, err := c.capture("A", 1, 1); err == nil {
		t.Fatal("a nil duplication was used")
	}
	if len(c.dups) != 0 {
		t.Fatal("a nil duplication was cached")
	}
}

func TestCaptureWithoutPlatform(t *testing.T) {
	saved := openPlatformDuplication
	openPlatformDuplication = nil
	defer func() { openPlatformDuplication = saved }()
	var c dxgiCapturer
	if _, err := c.capture("A", 1, 1); !errors.Is(err, errNoDuplication) {
		t.Fatalf("capture = %v, want errNoDuplication", err)
	}
}

func TestPruneReleasesUnlistedMonitors(t *testing.T) {
	o := &fakeOpener{}
	c, _ := newTestCapturer(o)
	for _, n := range []string{"A", "B", "C"} {
		if _, err := c.capture(n, 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	c.prune([]desktop.Output{{Name: "B"}})
	for _, d := range o.opened {
		want := 1
		if d.name == "B" {
			want = 0
		}
		if d.closed != want {
			t.Errorf("%s closed %d times, want %d", d.name, d.closed, want)
		}
	}
	if len(c.dups) != 1 || c.dups["B"] == nil {
		t.Fatalf("dups left: %v", c.dups)
	}
	c.prune(nil)
	if len(c.dups) != 0 {
		t.Fatal("prune(nil) kept a duplication")
	}
}

func TestCloseReleasesAndReopens(t *testing.T) {
	o := &fakeOpener{}
	c, _ := newTestCapturer(o)
	for _, n := range []string{"A", "B"} {
		if _, err := c.capture(n, 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	c.close()
	c.close() // repeated close is harmless
	for _, d := range o.opened {
		if d.closed != 1 {
			t.Errorf("%s closed %d times, want 1", d.name, d.closed)
		}
	}
	if _, err := c.capture("A", 1, 1); err != nil || len(o.opened) != 3 {
		t.Fatalf("capture after close: %v, opened %d", err, len(o.opened))
	}
}

func TestNoteFallbackOncePerOutage(t *testing.T) {
	o := &fakeOpener{openErr: []error{errors.New("x")}}
	c, clk := newTestCapturer(o)
	c.capture("A", 1, 1)
	if !c.noteFallback() || c.noteFallback() {
		t.Fatal("the first fallback must be noted once")
	}
	clk.t = clk.t.Add(dxgiMaxRetryDelay)
	if _, err := c.capture("A", 1, 1); err != nil {
		t.Fatal(err)
	}
	if !c.noteFallback() {
		t.Fatal("a fallback after duplication worked again must be noted")
	}
}

func TestCaptureConcurrent(t *testing.T) {
	o := &fakeOpener{}
	c, _ := newTestCapturer(o)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := []string{"A", "B"}[i%2]
			for range 10 {
				if _, err := c.capture(name, 2, 2); err != nil {
					t.Error(err)
				}
				if i == 0 {
					c.prune([]desktop.Output{{Name: "A"}, {Name: "B"}})
				}
			}
		}()
	}
	wg.Wait()
	c.close()
	if len(o.opened) != 2 {
		t.Fatalf("opened %d duplications, want one per monitor", len(o.opened))
	}
}
