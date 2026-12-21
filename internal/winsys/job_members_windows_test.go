package winsys

import (
	"bufio"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestProcessIDListABI(t *testing.T) {
	// ABI: the list starts with two DWORDs, 8 bytes on 386 and amd64.
	if got := unsafe.Sizeof(jobProcessIDHeader{}); got != 8 {
		t.Errorf("process id list header is %d bytes, want 8", got)
	}
	// ABI: NumberOfProcessIdsInList is the second DWORD.
	if got := unsafe.Offsetof(jobProcessIDHeader{}.Listed); got != 4 {
		t.Errorf("NumberOfProcessIdsInList at offset %d, want 4", got)
	}
	// ABI: the ULONG_PTR id array follows the header without padding on both architectures.
	if got := jobProcessIDHeaderWords * int(unsafe.Sizeof(uintptr(0))); got != 8 {
		t.Errorf("ids start at offset %d, want 8", got)
	}
}

// heldHandles returns how many process handles j holds.
func heldHandles(j *Job) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.members.held)
}

// startPair starts a leader and one descendant in a job and returns the descendant's id.
func startPair(t *testing.T, mode JobMode) (*Process, int) {
	t.Helper()
	c := helperCmd(t, "spawn")
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := startInJob(t, c, mode)
	return p, readPid(t, bufio.NewReader(out))
}

func TestQueryProcessIDs(t *testing.T) {
	p, child := startPair(t, Contained)
	want := []uint32{uint32(p.Pid()), uint32(child)}
	slices.Sort(want)
	pids, err := queryProcessIDs(p.Job().h, jobListStart)
	slices.Sort(pids)
	if err != nil || !slices.Equal(pids, want) {
		t.Fatalf("process ids = %v, %v; want %v", pids, err, want)
	}
	// Two processes do not fit in room for one: the caller has to be told.
	if pids, err := queryProcessIDs(p.Job().h, 1); !errors.Is(err, errListIncomplete) {
		t.Fatalf("process ids with room for one = %v, %v; want errListIncomplete", pids, err)
	}
}

// The byte count the kernel reports for a job without processes must pass validation too: Drain
// lists an empty job on every normal exit.
func TestQueryProcessIDsOfEmptyJob(t *testing.T) {
	j, err := NewJob(Contained)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for _, room := range []int{1, jobListStart, maxJobMembers} {
		if pids, err := queryProcessIDs(j.h, room); err != nil || len(pids) != 0 {
			t.Errorf("process ids of an empty job with room for %d = %v, %v; want none", room, pids, err)
		}
	}
	if drained, err := j.Drain(); !drained || err != nil {
		t.Errorf("Drain of an empty job = %v, %v; want drained", drained, err)
	}
}

func TestJobContains(t *testing.T) {
	p, pid := startPair(t, Contained)
	child, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	if in, err := p.Job().Contains(child); !in || err != nil {
		t.Fatalf("Contains(descendant) = %v, %v; want true", in, err)
	}
	// A real handle: the CurrentProcess pseudo handle has the value of InvalidHandle.
	self, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(self)
	if in, err := p.Job().Contains(self); in || err != nil {
		t.Fatalf("Contains(this process) = %v, %v; want false", in, err)
	}
	if _, err := p.Job().Contains(0); err == nil {
		t.Fatal("Contains(0) succeeded")
	}
	if drained, err := p.Job().Drain(); !drained || err != nil {
		t.Fatalf("Drain = %v, %v", drained, err)
	}
	// Not documented either way, so only recorded.
	in, err := p.Job().Contains(child)
	t.Logf("Contains(exited descendant) = %v, %v", in, err)
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := p.Job().Contains(child); !errors.Is(err, ErrClosed) {
		t.Fatalf("Contains after Close = %v, want ErrClosed", err)
	}
}

func TestTerminateKeepsHandlesUntilDrainOrClose(t *testing.T) {
	for _, end := range []string{"drain", "close"} {
		t.Run(end, func(t *testing.T) {
			p, _ := startPair(t, Detached)
			j := p.Job()
			for i := range 2 {
				if err := p.Terminate(); err != nil {
					t.Fatalf("Terminate #%d: %v", i+1, err)
				}
				if n := heldHandles(j); n != 2 {
					t.Fatalf("after Terminate #%d the job holds %d handles, want 2", i+1, n)
				}
			}
			if end == "drain" {
				if drained, err := j.Drain(); !drained || err != nil {
					t.Fatalf("Drain = %v, %v; want drained", drained, err)
				}
			} else if err := j.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if n := heldHandles(j); n != 0 {
				t.Fatalf("%d handles left after %s", n, end)
			}
		})
	}
}

func TestDrainOfClosedJobIsNotDrained(t *testing.T) {
	j, err := NewJob(Contained)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if drained, err := j.Drain(); drained || !errors.Is(err, ErrClosed) || !errors.Is(err, ErrJobNotDrained) {
		t.Fatalf("Drain = %v, %v; want not drained with ErrClosed and ErrJobNotDrained", drained, err)
	}
}

func TestConcurrentTerminateDrainClose(t *testing.T) {
	p, pid := startPair(t, Contained)
	child := openPid(t, pid)
	j := p.Job()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := j.Terminate(); err != nil && !errors.Is(err, ErrClosed) {
				t.Errorf("Terminate: %v", err)
			}
		})
		wg.Go(func() {
			if drained, err := j.Drain(); err != nil && !errors.Is(err, ErrClosed) || err == nil && !drained {
				t.Errorf("Drain = %v, %v", drained, err)
			}
		})
	}
	wg.Go(func() {
		if err := j.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	wg.Wait()
	if n := heldHandles(j); n != 0 {
		t.Fatalf("%d handles left after Close", n)
	}
	if !exitedWithin(t, child, 10*time.Second) {
		t.Fatal("the descendant survived")
	}
}
