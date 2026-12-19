package conversations

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

var base = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func info(id, title string, age time.Duration) core.ConversationInfo {
	return core.ConversationInfo{ID: id, Title: title, Started: base.Add(-age), Updated: base.Add(-age), Turns: 1}
}

func conv(id, title string) core.Conversation {
	return core.Conversation{ID: id, Title: title, Started: base, Updated: base, Messages: []core.Message{
		{Role: core.RoleUser, Text: title, At: base},
		{Role: core.RoleStep, Step: &core.Step{ID: id + "-s", Title: "Opening " + id, Status: core.StepOK}},
		{Role: core.RoleAssistant, Text: "Done: " + id, At: base},
	}}
}

// fakeSource is a scripted Source. It is safe for the goroutine tests.
type fakeSource struct {
	mu      sync.Mutex
	list    []core.ConversationInfo
	listErr error
	convs   map[string]core.Conversation
	delErr  error
	calls   []string
}

func newSource() *fakeSource {
	s := &fakeSource{convs: map[string]core.Conversation{}}
	for _, i := range []core.ConversationInfo{info("a", "Newest", 0), info("b", "Middle", time.Hour), info("c", "Oldest", 2*time.Hour)} {
		s.list = append(s.list, i)
		s.convs[i.ID] = conv(i.ID, i.Title)
	}
	return s
}

func (s *fakeSource) record(c string) { s.calls = append(s.calls, c) }

func (s *fakeSource) Conversations() ([]core.ConversationInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("list")
	return append([]core.ConversationInfo(nil), s.list...), s.listErr
}

func (s *fakeSource) LoadConversation(id string) (core.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("load:" + id)
	c, ok := s.convs[id]
	if !ok {
		return core.Conversation{}, errors.New("no such conversation")
	}
	return c, nil
}

func (s *fakeSource) DeleteConversation(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("delete:" + id)
	if s.delErr != nil {
		return s.delErr
	}
	for i, r := range s.list {
		if r.ID == id {
			s.list = append(s.list[:i:i], s.list[i+1:]...)
		}
	}
	return nil
}

func (s *fakeSource) NewConversation() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("new")
}

func (s *fakeSource) restore(r core.ConversationInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append([]core.ConversationInfo{r}, s.list...)
}

func (s *fakeSource) count(call string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (s *fakeSource) has(prefix string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// harness runs a Model with manual scheduling: workers and main-thread replies wait in queues
// until the test runs them, so any interleaving can be built exactly.
type harness struct {
	t        *testing.T
	src      *fakeSource
	m        *Model
	workers  []func()
	replies  []func()
	notifies int
}

func newHarness(t *testing.T, current string) *harness {
	t.Helper()
	h := &harness{t: t, src: newSource()}
	h.m = newModel(h.src, Options{
		Post:      func(f func()) bool { h.replies = append(h.replies, f); return true },
		Notify:    func() { h.notifies++ },
		CurrentID: current,
	}, func(f func()) { h.workers = append(h.workers, f) })
	return h
}

func (h *harness) runWorkers() {
	q := h.workers
	h.workers = nil
	for _, f := range q {
		f()
	}
}

func (h *harness) deliver() {
	q := h.replies
	h.replies = nil
	for _, f := range q {
		f()
	}
}

// settle runs everything until no work is left.
func (h *harness) settle() {
	h.t.Helper()
	for i := 0; i < 100; i++ {
		if len(h.workers) == 0 && len(h.replies) == 0 {
			return
		}
		h.runWorkers()
		h.deliver()
	}
	h.t.Fatal("model never went idle")
}

// loaded refreshes and settles.
func (h *harness) loaded() View {
	h.t.Helper()
	h.m.Refresh()
	h.settle()
	return h.m.View()
}

func rowIDs(v View) string {
	ids := make([]string, len(v.Rows))
	for i, r := range v.Rows {
		ids[i] = r.ID
	}
	return strings.Join(ids, ",")
}

func hasRow(v View, id string) bool {
	for _, r := range v.Rows {
		if r.ID == id {
			return true
		}
	}
	return false
}
