package winsys

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// fakeMembers is a job whose processes are plain ids. A handle is the id plus fakeHandleBase.
type fakeMembers struct {
	total    uint32
	pids     []uint32
	exitedP  map[uint32]bool
	foreign  map[uint32]bool
	gone     map[uint32]bool
	openErr  map[uint32]error
	totalErr error
	listErr  error
	inErr    error
	waitErr  error
	closeErr error
	onList   func()

	lists  int
	open   map[uintptr]int // open count per handle
	opened int
}

const fakeHandleBase = 100_000

func (f *fakeMembers) members() *jobMembers {
	f.open = make(map[uintptr]int)
	m := newJobMembers(memberOps{
		total: func() (uint32, error) { return f.total, f.totalErr },
		list: func() ([]uint32, error) {
			f.lists++
			pids := slices.Clone(f.pids)
			if f.onList != nil {
				f.onList()
			}
			return pids, f.listErr
		},
		open: func(pid uint32) (uintptr, error) {
			if f.gone[pid] {
				return 0, errProcessGone
			}
			if err := f.openErr[pid]; err != nil {
				return 0, err
			}
			h := uintptr(pid) + fakeHandleBase
			f.open[h]++
			f.opened++
			return h, nil
		},
		member: func(h uintptr) (bool, error) { return !f.foreign[uint32(h-fakeHandleBase)], f.inErr },
		exited: func(h uintptr) (bool, error) { return f.exitedP[uint32(h-fakeHandleBase)], f.waitErr },
		close: func(h uintptr) error {
			f.open[h]--
			if f.open[h] == 0 {
				delete(f.open, h)
			}
			return f.closeErr
		},
	})
	return &m
}

func (f *fakeMembers) wantNoneOpen(t *testing.T) {
	t.Helper()
	if len(f.open) != 0 {
		t.Fatalf("handles still open: %v", f.open)
	}
}

func TestMembersHeldUntilExited(t *testing.T) {
	f := &fakeMembers{total: 2, pids: []uint32{1, 2}, exitedP: map[uint32]bool{}}
	m := f.members()
	if !m.capture() {
		t.Fatal("two running processes were not reported as new")
	}
	if m.capture() || f.opened != 2 {
		t.Fatalf("a second capture reopened held processes (%d opens)", f.opened)
	}
	// The job lists nobody any more, but only one of the two has exited.
	f.pids = nil
	f.exitedP[1] = true
	if n := m.reap(); n != 1 {
		t.Fatalf("reap = %d, want one still exiting", n)
	}
	f.exitedP[2] = true
	if n := m.reap(); n != 0 {
		t.Fatalf("reap = %d, want none", n)
	}
	f.wantNoneOpen(t)
	if drained, err := m.verdict(true, nil); !drained || err != nil {
		t.Fatalf("verdict = %v, %v; want drained", drained, err)
	}
}

func TestMembersSkipsWhatNeedsNoWait(t *testing.T) {
	f := &fakeMembers{
		total: 3, pids: []uint32{1, 2, 3},
		gone: map[uint32]bool{1: true}, foreign: map[uint32]bool{2: true}, exitedP: map[uint32]bool{3: true},
	}
	m := f.members()
	if m.capture() {
		t.Fatal("a gone, a foreign or an exited process was reported as new")
	}
	f.wantNoneOpen(t)
	if drained, err := m.verdict(true, nil); !drained || err != nil {
		t.Fatalf("verdict = %v, %v; want drained", drained, err)
	}
}

// Anything that may leave a process untracked must make the job count as not drained.
func TestMembersFailuresAreNotDrained(t *testing.T) {
	boom := errors.New("boom")
	for name, f := range map[string]*fakeMembers{
		"total":  {totalErr: boom},
		"list":   {listErr: boom},
		"open":   {openErr: map[uint32]error{1: boom}},
		"member": {inErr: boom},
		"wait":   {waitErr: boom},
	} {
		t.Run(name, func(t *testing.T) {
			f.total, f.pids = 1, []uint32{1}
			m := f.members()
			for range 5 {
				m.capture()
				m.reap()
			}
			for range 2 {
				drained, err := m.verdict(true, nil)
				if drained || !errors.Is(err, boom) || !errors.Is(err, ErrJobNotDrained) {
					t.Fatalf("verdict = %v, %v; want ErrJobNotDrained with the cause, each time", drained, err)
				}
				if n := strings.Count(err.Error(), "boom"); n != 1 {
					t.Fatalf("the same failure is repeated %d times: %v", n, err)
				}
			}
			if err := m.releaseAll(); err != nil {
				t.Fatalf("releaseAll repeated a reported failure: %v", err)
			}
			f.wantNoneOpen(t)
		})
	}
}

// Callers refuse to touch the job's files on ErrJobNotDrained alone, so it comes with every
// inconclusive drain, once, and never with a conclusive one.
func TestVerdictNotDrainedIsAlwaysErrJobNotDrained(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name    string
		drained bool
		err     error
	}{
		{"no cause", false, nil},
		{"query failure", false, boom},
		{"timeout", false, fmt.Errorf("%w: 1 still running", ErrJobNotDrained)},
		{"drained", true, nil},
		{"drained, terminate failed", true, boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drained, err := (&fakeMembers{}).members().verdict(tc.drained, tc.err)
			if drained != tc.drained || errors.Is(err, ErrJobNotDrained) == drained {
				t.Fatalf("verdict = %v, %v", drained, err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, lost the cause %v", err, tc.err)
			}
			if !drained && strings.Count(err.Error(), ErrJobNotDrained.Error()) != 1 {
				t.Fatalf("ErrJobNotDrained is not there exactly once: %v", err)
			}
		})
	}
}

func TestMembersPartialListIsStillCaptured(t *testing.T) {
	f := &fakeMembers{total: 9, pids: []uint32{1}, listErr: errListIncomplete}
	m := f.members()
	if !m.capture() || len(m.held) != 1 {
		t.Fatalf("held %d processes of a partial list, want 1", len(m.held))
	}
	if err := m.releaseAll(); !errors.Is(err, errListIncomplete) {
		t.Fatalf("releaseAll = %v, want errListIncomplete", err)
	}
	f.wantNoneOpen(t)
}

func TestMembersCloseFailureIsReportedOnce(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeMembers{total: 1, pids: []uint32{1}, exitedP: map[uint32]bool{}, closeErr: boom}
	m := f.members()
	m.capture()
	f.exitedP[1] = true
	m.reap()
	if drained, err := m.verdict(true, nil); !drained || !errors.Is(err, boom) {
		t.Fatalf("verdict = %v, %v; want drained with the close failure", drained, err)
	}
	if err := m.releaseAll(); err != nil {
		t.Fatalf("releaseAll = %v, want nothing new", err)
	}
}

func TestMembersReleaseAllReportsWhatNoVerdictDid(t *testing.T) {
	open, closing := errors.New("open refused"), errors.New("close refused")
	f := &fakeMembers{total: 2, pids: []uint32{1, 2}, openErr: map[uint32]error{1: open}, closeErr: closing}
	m := f.members()
	m.capture()
	if err := m.releaseAll(); !errors.Is(err, open) || !errors.Is(err, closing) {
		t.Fatalf("releaseAll = %v, want both failures", err)
	}
	f.wantNoneOpen(t)
}

func TestMembersListsAgainWhileProcessesJoin(t *testing.T) {
	f := &fakeMembers{total: 1, pids: []uint32{1}}
	joined := false
	f.onList = func() {
		if !joined {
			joined = true
			f.total++
			f.pids = append(f.pids, 2)
		}
	}
	m := f.members()
	m.capture()
	if f.lists != 2 || len(m.held) != 2 {
		t.Fatalf("lists %d, held %d; want 2, 2", f.lists, len(m.held))
	}
	if drained, err := m.verdict(true, nil); !drained || err != nil {
		t.Fatalf("verdict = %v, %v; want drained once the list settled", drained, err)
	}
	// A job that never stops growing is listed a bounded number of times, and then a process
	// may have gone unseen.
	f.lists = 0
	f.onList = func() { f.total++ }
	m.capture()
	if f.lists != jobListTries {
		t.Fatalf("lists = %d, want %d", f.lists, jobListTries)
	}
	if drained, err := m.verdict(true, nil); drained || !errors.Is(err, errJobGrowing) || !errors.Is(err, ErrJobNotDrained) {
		t.Fatalf("verdict = %v, %v; want not drained, errJobGrowing", drained, err)
	}
	if err := m.releaseAll(); err != nil {
		t.Fatalf("releaseAll = %v, want nothing new", err)
	}
	f.wantNoneOpen(t)
}

func TestMembersHandleCountIsBounded(t *testing.T) {
	f := &fakeMembers{total: maxJobMembers + 10}
	for pid := uint32(1); pid <= maxJobMembers+10; pid++ {
		f.pids = append(f.pids, pid)
	}
	m := f.members()
	m.capture()
	if len(m.held) != maxJobMembers || len(f.open) != maxJobMembers {
		t.Fatalf("held %d, open %d; want %d", len(m.held), len(f.open), maxJobMembers)
	}
	if drained, err := m.verdict(true, nil); drained || !errors.Is(err, errTooManyMembers) {
		t.Fatalf("verdict = %v, %v; want not drained, errTooManyMembers", drained, err)
	}
	_ = m.releaseAll()
	f.wantNoneOpen(t)
}

func TestErrorSetIsBounded(t *testing.T) {
	var s errorSet
	for i := range maxMemberErrors + 3 {
		s.add(fmt.Errorf("failure %d", i))
	}
	if len(s.errs) != maxMemberErrors {
		t.Fatalf("kept %d errors, want %d", len(s.errs), maxMemberErrors)
	}
	if err := s.unreported(); err == nil || !strings.Contains(err.Error(), "3 more") {
		t.Fatalf("unreported = %v, want the dropped ones counted", err)
	}
}

func TestDecodeProcessIDs(t *testing.T) {
	for _, tc := range []struct {
		name             string
		assigned, listed uint32
		ids              []uintptr
		returned         uint32
		truncated        bool
		want             []uint32
		incomplete, bad  bool
	}{
		{name: "empty", ids: make([]uintptr, 2), returned: 8},
		{name: "two", assigned: 2, listed: 2, ids: []uintptr{5, 6, 0}, returned: 24, want: []uint32{5, 6}},
		{name: "truncated", assigned: 3, listed: 2, ids: []uintptr{5, 6}, returned: 999, truncated: true, want: []uint32{5, 6}, incomplete: true},
		{name: "fewer than assigned", assigned: 3, listed: 1, ids: []uintptr{5, 0}, returned: 16, want: []uint32{5}, incomplete: true},
		{name: "more than room", assigned: 3, listed: 3, ids: []uintptr{5, 6}, returned: 24, bad: true},
		{name: "more than assigned", assigned: 1, listed: 2, ids: []uintptr{5, 6}, returned: 24, bad: true},
		{name: "too few bytes", assigned: 2, listed: 2, ids: []uintptr{5, 6}, returned: 16, bad: true},
		{name: "too many bytes", assigned: 2, listed: 2, ids: []uintptr{5, 6}, returned: 25, bad: true},
		{name: "zero id", assigned: 1, listed: 1, ids: []uintptr{0}, returned: 16, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeProcessIDs(tc.assigned, tc.listed, tc.ids, tc.returned, 8, 8, tc.truncated)
			if errors.Is(err, errListIncomplete) != tc.incomplete || (err != nil) != (tc.incomplete || tc.bad) {
				t.Fatalf("err = %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestListProcessIDsGrowsToTheBound(t *testing.T) {
	var rooms []int
	pids, err := listProcessIDs(func(room int) ([]uint32, error) {
		rooms = append(rooms, room)
		if room < 256 {
			return nil, errListIncomplete
		}
		return []uint32{7}, nil
	})
	if err != nil || !slices.Equal(pids, []uint32{7}) || !slices.Equal(rooms, []int{64, 128, 256}) {
		t.Fatalf("got %v, %v after %v", pids, err, rooms)
	}
	rooms = nil
	pids, err = listProcessIDs(func(room int) ([]uint32, error) {
		rooms = append(rooms, room)
		return []uint32{7}, errListIncomplete
	})
	want := []int{64, 128, 256, 512, 1024, 2048, maxJobMembers}
	if !errors.Is(err, errListIncomplete) || !slices.Equal(pids, []uint32{7}) || !slices.Equal(rooms, want) {
		t.Fatalf("got %v, %v after %v; want the partial list at the bound", pids, err, rooms)
	}
}
