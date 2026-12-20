package settings

import (
	"reflect"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
)

// modelCtl counts ListModels calls. By default it answers through the demo controller's
// bus; with deferReply the test injects replies itself, including out-of-order and late
// ones.
type modelCtl struct {
	*fake.Controller
	calls      []core.AgentKind
	deferReply bool
}

func (c *modelCtl) ListModels(a core.AgentKind) {
	c.calls = append(c.calls, a)
	if !c.deferReply {
		c.Controller.ListModels(a)
	}
}

func newModelState(t *testing.T, deferReply bool) (*state, *modelCtl) {
	t.Helper()
	ctl := &modelCtl{Controller: fake.New(), deferReply: deferReply}
	if err := ctl.Controller.UpdateSettings(core.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	s := &state{ctl: ctl}
	s.open()
	return s, ctl
}

// TestCatalogRequestOnDemandAndCoalesce: opening never lists; a request is issued on demand,
// a duplicate while it is in flight is coalesced, a different agent is independent, and
// after the reply a later demand may request again.
func TestCatalogRequestOnDemandAndCoalesce(t *testing.T) {
	s, ctl := newModelState(t, true)
	if len(ctl.calls) != 0 {
		t.Fatalf("open called ListModels %d times, want 0", len(ctl.calls))
	}
	v := s.catalogView(core.AgentClaude)
	if v.Loading || v.Loaded || v.Err != "" {
		t.Errorf("initial view = %+v, want idle", v)
	}
	if !s.requestModels(core.AgentClaude) {
		t.Fatal("first request reported no request")
	}
	if s.requestModels(core.AgentClaude) || s.requestModels("") {
		t.Fatal("duplicate in-flight request was not coalesced")
	}
	if !s.requestModels(core.AgentOpenCode) {
		t.Fatal("request for another agent was coalesced or failed")
	}
	wantCalls := []core.AgentKind{core.AgentClaude, core.AgentOpenCode}
	if !reflect.DeepEqual(ctl.calls, wantCalls) {
		t.Errorf("ListModels calls = %v, want %v", ctl.calls, wantCalls)
	}
	if !s.catalogView(core.AgentClaude).Loading || !s.catalogView(core.AgentOpenCode).Loading {
		t.Error("pending agents do not show loading")
	}

	reply := core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}}
	if !s.apply(core.Event{Kind: core.EvModels, Models: &reply}) {
		t.Fatal("reply for the draft agent reported no change")
	}
	if s.catalogView(core.AgentClaude).Loading || !s.catalogView(core.AgentClaude).Loaded {
		t.Error("reply did not finish loading")
	}
	if !s.catalogView(core.AgentOpenCode).Loading {
		t.Error("OpenCode reply state was disturbed by Claude's reply")
	}
	if !s.requestModels(core.AgentClaude) {
		t.Error("request after a completed reply was not issued")
	}
	if len(ctl.calls) != 3 || ctl.calls[2] != core.AgentClaude {
		t.Errorf("calls after re-request = %v, want third Claude", ctl.calls)
	}
}

// TestCatalogFakeBusRoundTrip drives the real fake controller's ListModels and applies the
// EvModels it publishes through the bus.
func TestCatalogFakeBusRoundTrip(t *testing.T) {
	s, ctl := newModelState(t, false)
	ch, stop := ctl.Subscribe()
	defer stop()
	if !s.requestModels(core.AgentCodex) {
		t.Fatal("request not issued")
	}
	var ev core.Event
	select {
	case ev = <-ch:
	case <-time.After(time.Second):
		t.Fatal("fake controller published no EvModels")
	}
	if ev.Kind != core.EvModels || ev.Models == nil {
		t.Fatalf("got event %+v, want EvModels with a list", ev)
	}
	if !s.apply(ev) {
		t.Error("Codex reply did not change draft view")
	}
	v := s.catalogView(core.AgentCodex)
	if !v.Loaded || v.Loading || v.Err != "" || len(v.Models) == 0 {
		t.Errorf("Codex view = %+v, want loaded demo models", v)
	}
	if got := s.catalogView(core.AgentClaude); got.Loaded || len(got.Models) != 0 {
		t.Errorf("Claude view cross-contaminated: %+v", got)
	}
}

// TestCatalogRoutesOutOfOrderReplies: replies for two pending agents are stored per agent
// whichever arrives first, and each stored reply reports a change because the picker shows
// every agent's status, not only the draft agent's list.
func TestCatalogRoutesOutOfOrderReplies(t *testing.T) {
	s, _ := newModelState(t, true)
	s.requestModels(core.AgentClaude)
	s.requestModels(core.AgentCodex)
	codex := core.ModelList{Agent: core.AgentCodex, Models: []core.ModelInfo{{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", Default: true}}}
	claude := core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}, {ID: "sonnet", Name: "Sonnet"}}}
	if !s.apply(core.Event{Kind: core.EvModels, Models: &codex}) {
		t.Error("Codex reply reported no change: its status row changed")
	}
	if !s.apply(core.Event{Kind: core.EvModels, Models: &claude}) {
		t.Error("Claude reply reported no change while Claude is the draft agent")
	}
	cv, xv := s.catalogView(core.AgentClaude), s.catalogView(core.AgentCodex)
	if len(cv.Models) != 2 || cv.Models[0].ID != "opus" || cv.Err != "" {
		t.Errorf("Claude view = %+v", cv)
	}
	if len(xv.Models) != 1 || xv.Models[0].ID != "gpt-6.3-astra" {
		t.Errorf("Codex view = %+v", xv)
	}
	if cv.Loading || xv.Loading {
		t.Error("out-of-order replies left an agent loading")
	}
}

// TestCatalogWrongNilEmptyErrorLateSafe covers every unhelpful reply shape.
func TestCatalogWrongNilEmptyErrorLateSafe(t *testing.T) {
	s, ctl := newModelState(t, true)
	s.requestModels(core.AgentClaude)

	// Nil list.
	if s.apply(core.Event{Kind: core.EvModels}) || s.apply(core.Event{Kind: core.EvModels, Models: nil}) {
		t.Error("nil model list changed state")
	}
	if !s.catalogView(core.AgentClaude).Loading || len(ctl.calls) != 1 {
		t.Error("nil reply disturbed the pending request")
	}

	// Wrong agent: no request in flight for OpenCode, so it is ignored and Claude stays loading.
	wrong := core.ModelList{Agent: core.AgentOpenCode, Models: []core.ModelInfo{{ID: "x/y", Name: "X"}}}
	if s.apply(core.Event{Kind: core.EvModels, Models: &wrong}) {
		t.Error("wrong-agent reply changed state")
	}
	if v := s.catalogView(core.AgentClaude); !v.Loading || v.Loaded || len(v.Models) != 0 {
		t.Errorf("wrong-agent reply disturbed Claude: %+v", v)
	}
	if v := s.catalogView(core.AgentOpenCode); v.Loading || v.Loaded || len(v.Models) != 0 {
		t.Errorf("unsolicited OpenCode reply was stored: %+v", v)
	}

	// Error reply: stored with the literal error and no models.
	failed := core.ModelList{Agent: core.AgentClaude, Err: "opencode isn't installed"}
	if !s.apply(core.Event{Kind: core.EvModels, Models: &failed}) {
		t.Fatal("error reply for draft agent reported no change")
	}
	v := s.catalogView(core.AgentClaude)
	if !v.Loaded || v.Loading || v.Err != "opencode isn't installed" || len(v.Models) != 0 {
		t.Errorf("error reply view = %+v", v)
	}
	if v.SelectedUnavailable {
		t.Error("error reply marked the saved model unavailable")
	}

	// Late duplicate: Claude has no request in flight anymore, so a second reply is ignored.
	late := core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "late", Name: "Late"}}}
	if s.apply(core.Event{Kind: core.EvModels, Models: &late}) {
		t.Error("duplicate late reply changed state")
	}
	if got := s.catalogView(core.AgentClaude); got.Err != "opencode isn't installed" || len(got.Models) != 0 {
		t.Errorf("late duplicate overwrote the stored result: %+v", got)
	}

	// Empty result with no error is a real loaded answer.
	s.retryModels(core.AgentClaude)
	empty := core.ModelList{Agent: core.AgentClaude}
	if !s.apply(core.Event{Kind: core.EvModels, Models: &empty}) {
		t.Fatal("empty reply reported no change")
	}
	v = s.catalogView(core.AgentClaude)
	if !v.Loaded || v.Err != "" || len(v.Models) != 0 || len(v.Matches) != 0 {
		t.Errorf("empty reply view = %+v", v)
	}
}

// TestCatalogLateReplyAfterSwitch: a pending reply that arrives after the draft switched
// agent is stored with its own agent without touching the new draft's view.
func TestCatalogLateReplyAfterSwitch(t *testing.T) {
	s, _ := newModelState(t, true)
	s.requestModels(core.AgentClaude)
	if !s.setAgent(core.AgentOpenCode) {
		t.Fatal("agent switch reported no change")
	}
	claude := core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "opus", Name: "Opus"}}}
	if !s.apply(core.Event{Kind: core.EvModels, Models: &claude}) {
		t.Error("stored Claude reply reported no change: its status row changed")
	}
	if v := s.catalogView(core.AgentClaude); !v.Loaded || len(v.Models) != 1 {
		t.Errorf("late Claude reply not stored for Claude: %+v", v)
	}
	if v := s.catalogView(core.AgentOpenCode); v.Loaded || v.Loading {
		t.Errorf("OpenCode view touched by Claude's late reply: %+v", v)
	}
}

// TestCatalogRetry: retry clears the error result, shows loading and forces a fresh
// ListModels. While that request is in flight neither retry nor demand starts a second one:
// same-agent replies carry no request ID, so two in flight would be impossible to tell apart.
func TestCatalogRetry(t *testing.T) {
	s, ctl := newModelState(t, true)
	s.requestModels(core.AgentOpenCode)
	failed := core.ModelList{Agent: core.AgentOpenCode, Err: "not logged in"}
	s.apply(core.Event{Kind: core.EvModels, Models: &failed})
	if v := s.catalogView(core.AgentOpenCode); v.Err == "" {
		t.Fatal("setup: no error stored")
	}
	if !s.retryModels(core.AgentOpenCode) {
		t.Fatal("retry reported no request")
	}
	v := s.catalogView(core.AgentOpenCode)
	if !v.Loading || v.Loaded || v.Err != "" || len(v.Models) != 0 {
		t.Errorf("after retry: %+v, want loading with no stale result", v)
	}
	if len(ctl.calls) != 2 {
		t.Fatalf("ListModels calls = %d, want 2", len(ctl.calls))
	}
	if s.retryModels(core.AgentOpenCode) {
		t.Error("retry while pending forced a second in-flight request")
	}
	if s.requestModels(core.AgentOpenCode) {
		t.Error("request while pending was not coalesced after retry")
	}
	if len(ctl.calls) != 2 {
		t.Errorf("ListModels calls = %d, want 2 with only one request in flight", len(ctl.calls))
	}
	ok := core.ModelList{Agent: core.AgentOpenCode, Models: []core.ModelInfo{{ID: "openai/gpt-6-astra", Name: "GPT-6 Astra"}}}
	s.apply(core.Event{Kind: core.EvModels, Models: &ok})
	v = s.catalogView(core.AgentOpenCode)
	if !v.Loaded || v.Loading || v.Err != "" || len(v.Models) != 1 || v.Models[0].ID != "openai/gpt-6-astra" {
		t.Errorf("after reply: %+v", v)
	}
}

// TestCatalogSearchDerived: matches follow query and reply changes, ignore case and outer
// spaces, search both Name and exact ID, and preserve provider/model exactly.
func TestCatalogSearchDerived(t *testing.T) {
	s, _ := newModelState(t, true)
	s.requestModels(core.AgentOpenCode)
	reply := core.ModelList{Agent: core.AgentOpenCode, Models: []core.ModelInfo{
		{ID: "openai/gpt-6-astra", Name: "GPT-6 Astra"},
		{ID: "kimi-code-plan-global/k3.1-pro", Name: "Kimi K3.1 Pro"},
		{ID: "anthropic/claude-opus-4-7", Name: "Claude Opus", Default: true},
	}}
	s.apply(core.Event{Kind: core.EvModels, Models: &reply})

	if got := s.catalogView(core.AgentOpenCode); len(got.Matches) != 3 {
		t.Fatalf("empty query matches %d models, want 3", len(got.Matches))
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"astra", []string{"openai/gpt-6-astra"}},
		{"  KIMI  ", []string{"kimi-code-plan-global/k3.1-pro"}},
		{"k3.1", []string{"kimi-code-plan-global/k3.1-pro"}},
		{"openai/", []string{"openai/gpt-6-astra"}},
		{"opus", []string{"anthropic/claude-opus-4-7"}},
		{"missing", nil},
	} {
		if !s.setModelQuery(tc.query) {
			t.Errorf("setModelQuery(%q) reported no change", tc.query)
		}
		if s.setModelQuery(tc.query) {
			t.Errorf("setModelQuery(%q) repeated reported a change", tc.query)
		}
		v := s.catalogView(core.AgentOpenCode)
		if v.Query != tc.query {
			t.Errorf("view query = %q, want %q", v.Query, tc.query)
		}
		var got []string
		for _, m := range v.Matches {
			got = append(got, m.ID)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("query %q matches %v, want %v", tc.query, got, tc.want)
		}
		if len(v.Models) != 3 {
			t.Errorf("query %q changed full Models to %d", tc.query, len(v.Models))
		}
	}
	// A later reply replaces the catalog and the existing query is re-applied.
	s.setModelQuery("astra")
	s.retryModels(core.AgentOpenCode)
	newer := core.ModelList{Agent: core.AgentOpenCode, Models: []core.ModelInfo{{ID: "x/astra-2", Name: "Astra 2"}}}
	s.apply(core.Event{Kind: core.EvModels, Models: &newer})
	v := s.catalogView(core.AgentOpenCode)
	if len(v.Models) != 1 || len(v.Matches) != 1 || v.Matches[0].ID != "x/astra-2" {
		t.Errorf("after replacing reply with active query: %+v", v)
	}
}

// TestCatalogQueryClearsOnAgentSwitch: the search box belongs to the agent being picked, so
// a real switch starts the next agent with an empty search. A no-op pick is not a switch.
func TestCatalogQueryClearsOnAgentSwitch(t *testing.T) {
	s, _ := newModelState(t, true)
	if !s.setModelQuery("opus") {
		t.Fatal("initial query reported no change")
	}
	if !s.setAgent(core.AgentCodex) {
		t.Fatal("agent switch reported no change")
	}
	if got := s.catalogView(core.AgentCodex).Query; got != "" {
		t.Errorf("query after switch = %q, want empty", got)
	}

	s.setModelQuery("gpt")
	if s.setAgent(core.AgentCodex) {
		t.Error("no-op agent pick reported a change")
	}
	if got := s.catalogView(core.AgentCodex).Query; got != "gpt" {
		t.Errorf("query after no-op pick = %q, want gpt", got)
	}
	if !s.setAgent(core.AgentClaude) {
		t.Fatal("switch back reported no change")
	}
	if got := s.catalogView(core.AgentClaude).Query; got != "" {
		t.Errorf("query after switching back = %q, want empty", got)
	}
}

// TestCatalogQueryClearsWhenAgentRebasesOrDiscards: user picks are not the only way the
// visible agent changes: following an external settings change and discarding an agent draft
// both restart that agent's search too.
func TestCatalogQueryClearsWhenAgentRebasesOrDiscards(t *testing.T) {
	s, ctl := newModelState(t, true)
	s.setModelQuery("opus")
	elsewhere := core.DefaultSettings()
	elsewhere.Agent = core.AgentCodex
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	if !s.apply(core.Event{Kind: core.EvSettings}) {
		t.Fatal("external agent change reported no change")
	}
	if s.agent() != core.AgentCodex || s.catalogView(core.AgentCodex).Query != "" {
		t.Errorf("after rebase: agent %q query %q", s.agent(), s.catalogView(core.AgentCodex).Query)
	}

	if !s.setAgent(core.AgentOpenCode) {
		t.Fatal("draft agent switch reported no change")
	}
	s.setModelQuery("kimi")
	s.discard()
	if s.agent() != core.AgentCodex || s.catalogView(core.AgentCodex).Query != "" {
		t.Errorf("after discard: agent %q query %q", s.agent(), s.catalogView(core.AgentCodex).Query)
	}
}

// TestCatalogViewCachesModelsAndMatches: a view is cheap to repeat while neither the catalog
// nor the query changed: the picker can redraw rows without copying or scanning the list.
func TestCatalogViewCachesModelsAndMatches(t *testing.T) {
	s, _ := newModelState(t, true)
	s.requestModels(core.AgentOpenCode)
	reply := core.ModelList{Agent: core.AgentOpenCode, Models: []core.ModelInfo{
		{ID: "openai/gpt-6-astra", Name: "GPT-6 Astra"},
		{ID: "kimi-code-plan-global/k3.1-pro", Name: "Kimi K3.1 Pro"},
	}}
	s.apply(core.Event{Kind: core.EvModels, Models: &reply})
	s.setModelQuery("gpt")

	first := s.catalogView(core.AgentOpenCode)
	second := s.catalogView(core.AgentOpenCode)
	if len(first.Models) != 2 || len(first.Matches) != 1 || len(second.Matches) != 1 {
		t.Fatalf("views = %+v and %+v", first, second)
	}
	if &first.Models[0] != &second.Models[0] {
		t.Error("repeated catalogView copied the model list")
	}
	if &first.Matches[0] != &second.Matches[0] {
		t.Error("repeated catalogView recomputed or copied the matches")
	}
}

// TestCatalogSelectionDoesNotSpillIntoOtherAgents: a view for another agent is only its
// catalog status. The draft selection, including the empty CLI default, belongs solely to
// the draft agent's view.
func TestCatalogSelectionDoesNotSpillIntoOtherAgents(t *testing.T) {
	set := core.DefaultSettings()
	set.Model = "claude-opus-4-7"
	ctl := &modelCtl{Controller: fake.New(), deferReply: true}
	if err := ctl.Controller.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	s := &state{ctl: ctl}
	s.open()

	s.requestModels(core.AgentCodex)
	reply := core.ModelList{Agent: core.AgentCodex, Models: []core.ModelInfo{{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra"}}}
	s.apply(core.Event{Kind: core.EvModels, Models: &reply})

	if v := s.catalogView(core.AgentClaude); v.Selected != "claude-opus-4-7" || v.DefaultSelected || v.SelectedUnavailable {
		t.Errorf("draft agent view = %+v, want its saved model selected", v)
	}
	if v := s.catalogView(core.AgentCodex); v.Selected != "" || v.DefaultSelected || v.SelectedUnavailable {
		t.Errorf("other agent view = %+v, want no selection spillover", v)
	}

	if !s.setAgent(core.AgentCodex) {
		t.Fatal("agent switch reported no change")
	}
	if v := s.catalogView(core.AgentCodex); v.Selected != "" || !v.DefaultSelected || v.SelectedUnavailable {
		t.Errorf("new draft agent view = %+v, want the CLI default selected", v)
	}
	if v := s.catalogView(core.AgentClaude); v.Selected != "" || v.DefaultSelected || v.SelectedUnavailable {
		t.Errorf("former draft agent view = %+v, want no selection", v)
	}
}

// TestCatalogHealthDoesNotLeakAcrossSavedAgentSwitch: Health.Claude is tagged with the agent
// it checked. An agent switch leaves the new saved agent unchecked until a fresh EvHealth,
// rather than showing the previous agent's reason.
func TestCatalogHealthDoesNotLeakAcrossSavedAgentSwitch(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	ctl.health = core.Health{Claude: "claude isn't logged in"}
	s := &state{ctl: ctl}
	s.open()
	if v := s.catalogView(core.AgentClaude); !v.Saved || !v.HealthChecked || v.Health != "claude isn't logged in" {
		t.Fatalf("initial Claude view = %+v", v)
	}

	elsewhere := core.DefaultSettings()
	elsewhere.Agent = core.AgentCodex
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if v := s.catalogView(core.AgentCodex); !v.Saved || v.HealthChecked || v.Health != "" {
		t.Errorf("Codex view after switch = %+v, want saved but unchecked", v)
	}
	if v := s.catalogView(core.AgentClaude); v.Saved || v.Health != "" {
		t.Errorf("former saved agent view = %+v, want unsaved and no health", v)
	}

	health := core.Health{Claude: "codex isn't logged in"}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &health}) {
		t.Fatal("fresh agent health reported no change")
	}
	if v := s.catalogView(core.AgentCodex); !v.HealthChecked || v.Health != "codex isn't logged in" {
		t.Errorf("Codex health = %q checked %v, want the fresh check", v.Health, v.HealthChecked)
	}
	if s.apply(core.Event{Kind: core.EvHealth, Health: &health}) {
		t.Error("unchanged agent health reported a change")
	}
}

// TestCatalogHealthQueuedBeforeSwitchDoesNotTagNewAgent: controller memory can already hold
// the new agent when an older health event reaches the page. The event is tagged by the
// settings snapshot the page had reached in event order, never by that newer memory.
func TestCatalogHealthQueuedBeforeSwitchDoesNotTagNewAgent(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	elsewhere := core.DefaultSettings()
	elsewhere.Agent = core.AgentCodex
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}

	// The settings event is still queued, but this health result was already on its way for
	// Claude. It must stay with Claude even though Settings() now says Codex.
	stale := core.Health{Claude: "claude isn't logged in"}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &stale}) {
		t.Fatal("pre-switch health reported no change")
	}
	if !s.apply(core.Event{Kind: core.EvSettings}) {
		t.Fatal("agent switch reported no change")
	}
	if v := s.catalogView(core.AgentCodex); !v.Saved || v.HealthChecked || v.Health != "" {
		t.Errorf("Codex view = %+v, want saved but unchecked", v)
	}

	fresh := core.Health{Claude: "codex isn't logged in"}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &fresh}) {
		t.Fatal("post-switch health reported no change")
	}
	if v := s.catalogView(core.AgentCodex); !v.HealthChecked || v.Health != "codex isn't logged in" {
		t.Errorf("Codex view after fresh health = %+v", v)
	}
}

// TestCatalogHealthInvalidatedOnEverySavedAgentSwitch: even switching back to the agent that
// was checked does not revive its old result. Every saved-agent change waits for a fresh
// EvHealth.
func TestCatalogHealthInvalidatedOnEverySavedAgentSwitch(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	ctl.health = core.Health{Claude: "claude isn't logged in"}
	s := &state{ctl: ctl}
	s.open()
	if v := s.catalogView(core.AgentClaude); !v.HealthChecked {
		t.Fatalf("setup: Claude is unchecked: %+v", v)
	}

	codex := core.DefaultSettings()
	codex.Agent = core.AgentCodex
	if err := ctl.Controller.UpdateSettings(codex); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	back := core.DefaultSettings()
	if err := ctl.Controller.UpdateSettings(back); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if v := s.catalogView(core.AgentClaude); !v.Saved || v.HealthChecked || v.Health != "" {
		t.Errorf("Claude after A-B-A switch = %+v, want saved but unchecked", v)
	}

	if !s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Claude: "claude isn't running"}}) {
		t.Fatal("fresh health reported no change")
	}
	if v := s.catalogView(core.AgentClaude); !v.HealthChecked || v.Health != "claude isn't running" {
		t.Errorf("after fresh health: %+v", v)
	}
}

// TestCatalogEmptyHealthCanFinishUnchecked: an empty Health.Claude is a passed check. Even
// though its text equals the unchecked zero value, the transition still re-renders the row.
func TestCatalogEmptyHealthCanFinishUnchecked(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	elsewhere := core.DefaultSettings()
	elsewhere.Agent = core.AgentCodex
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if v := s.catalogView(core.AgentCodex); v.HealthChecked || v.Health != "" {
		t.Fatalf("after switch: %+v, want unchecked", v)
	}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}}) {
		t.Fatal("passing empty health after an unchecked switch reported no change")
	}
	if v := s.catalogView(core.AgentCodex); !v.HealthChecked || v.Health != "" {
		t.Errorf("after passing health: %+v, want checked and empty", v)
	}
	if s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}}) {
		t.Error("repeated passing health reported a change")
	}
}

// TestCatalogDefaultDistinctAndUnavailable: the empty CLI default is distinct from every
// returned ID, and an unlisted nonempty saved model is reported unavailable only after a
// successful load.
func TestCatalogDefaultDistinctAndUnavailable(t *testing.T) {
	set := core.DefaultSettings()
	set.Agent = core.AgentCodex
	set.Model = "gpt-6.3-astra"
	ctl := &modelCtl{Controller: fake.New(), deferReply: true}
	if err := ctl.Controller.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	s := &state{ctl: ctl}
	s.open()

	// Before any reply, a nonempty saved model is not yet known to be unavailable.
	if v := s.catalogView(core.AgentCodex); v.SelectedUnavailable {
		t.Error("model marked unavailable before load")
	}
	s.requestModels(core.AgentCodex)
	reply := core.ModelList{Agent: core.AgentCodex, Models: []core.ModelInfo{
		{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", Default: true},
		{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol"},
	}}
	s.apply(core.Event{Kind: core.EvModels, Models: &reply})
	v := s.catalogView(core.AgentCodex)
	if v.DefaultSelected || v.Selected != "gpt-6.3-astra" || v.SelectedUnavailable {
		t.Errorf("known saved model view = %+v", v)
	}
	for _, m := range v.Matches {
		if m.ID == "" {
			t.Error("catalog synthesized an empty model ID for the CLI default")
		}
	}
	// The agent's Default flag does not merge with the CLI default: selecting "" switches
	// to the CLI default explicitly.
	if !s.setModel("") {
		t.Fatal("setModel default reported no change")
	}
	v = s.catalogView(core.AgentCodex)
	if !v.DefaultSelected || v.Selected != "" || v.SelectedUnavailable {
		t.Errorf("CLI default view = %+v", v)
	}
	// An unlisted nonempty saved model is reported unavailable.
	s.setModel("removed-model")
	v = s.catalogView(core.AgentCodex)
	if v.DefaultSelected || !v.SelectedUnavailable {
		t.Errorf("unlisted model view = %+v, want unavailable", v)
	}
}

// TestCatalogNeverAutoSavesOrTouchesHealth: catalog traffic and search never write settings,
// never clear Applied and never touch Health. Replies are copied on input so callers cannot
// mutate the stored catalog; views reuse the cached slices because the picker never mutates them.
func TestCatalogNeverAutoSavesOrTouchesHealth(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	ctl.health = core.Health{Hex: "Hex isn't running"}
	s := &state{ctl: ctl}
	s.open()
	s.form.Effort = "low"
	s.save()
	if !s.saved || ctl.updates != 1 {
		t.Fatalf("setup save: saved %v updates %d", s.saved, ctl.updates)
	}
	s.requestModels(core.AgentClaude)
	models := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}
	reply := core.ModelList{Agent: core.AgentClaude, Models: models}
	s.apply(core.Event{Kind: core.EvModels, Models: &reply})
	s.setModelQuery("op")

	if ctl.updates != 1 || !s.saved || s.dirty() {
		t.Errorf("catalog changed save state: updates %d saved %v dirty %v", ctl.updates, s.saved, s.dirty())
	}
	if s.hex != "Hex isn't running" {
		t.Errorf("catalog changed health hint to %q", s.hex)
	}
	// Mutating the caller's reply slice after apply does not change the stored catalog.
	models[0].ID = "mutated"
	models[0].Name = "Mutated"
	v := s.catalogView(core.AgentClaude)
	if v.Models[0].ID != "opus" || v.Matches[0].Name != "Opus" {
		t.Errorf("stored catalog aliased caller slice: %+v", v)
	}
	// A repeated view reuses the cached slices instead of copying them again.
	again := s.catalogView(core.AgentClaude)
	if &v.Models[0] != &again.Models[0] || &v.Matches[0] != &again.Matches[0] {
		t.Error("repeated catalogView copied cached slices")
	}
}

// TestCatalogAfterClose: closed state issues no ListModels, ignores every reply and query
// change, and reports an empty view.
func TestCatalogAfterClose(t *testing.T) {
	s, ctl := newModelState(t, true)
	s.requestModels(core.AgentClaude)
	s.setModelQuery("op")
	s.close()
	calls := len(ctl.calls)
	if s.requestModels(core.AgentClaude) || s.retryModels(core.AgentClaude) {
		t.Error("closed state issued a model request")
	}
	if s.setModelQuery("new") {
		t.Error("closed state changed the search query")
	}
	for _, ev := range []core.Event{
		{Kind: core.EvModels, Models: &core.ModelList{Agent: core.AgentClaude}},
		{Kind: core.EvSettings},
	} {
		if s.apply(ev) {
			t.Errorf("closed state accepted %s", ev.Kind)
		}
	}
	if len(ctl.calls) != calls {
		t.Errorf("closed state called ListModels %d more times", len(ctl.calls)-calls)
	}
	v := s.catalogView(core.AgentClaude)
	if v.Loading || v.Loaded || v.Query != "" || len(v.Models) != 0 || len(v.Matches) != 0 || v.Selected != "" {
		t.Errorf("closed view = %+v, want empty", v)
	}
}

// TestCatalogSavedHealthOnlyForSavedAgent: Health.Claude is the saved agent's check and is
// shown literally on its row only; other agents get their catalog error or stay unchecked.
// A model list never implies a check passed.
func TestCatalogSavedHealthOnlyForSavedAgent(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings()) // saved agent: the empty default, Claude
	ctl.health = core.Health{Claude: "claude isn't logged in"}
	s := &state{ctl: ctl}
	s.open()

	v := s.catalogView(core.AgentClaude)
	if !v.Saved || v.Health != "claude isn't logged in" {
		t.Errorf("Claude view = %+v, want saved with the literal check", v)
	}
	for _, a := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		if v := s.catalogView(a); v.Saved || v.Health != "" || v.Loaded {
			t.Errorf("%s view = %+v, want not saved and unchecked", a, v)
		}
	}

	// EvHealth updates the saved agent's row only.
	s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Claude: "claude isn't running"}})
	if got := s.catalogView(core.AgentClaude).Health; got != "claude isn't running" {
		t.Errorf("Health = %q, want the latest check", got)
	}
	if s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Claude: "claude isn't running"}}) {
		t.Error("an unchanged check reported a change")
	}

	// A catalog error lands on the other agent, not on Health: requests never imply checks.
	s.requestModels(core.AgentOpenCode)
	failed := core.ModelList{Agent: core.AgentOpenCode, Err: "opencode isn't installed"}
	s.apply(core.Event{Kind: core.EvModels, Models: &failed})
	v = s.catalogView(core.AgentOpenCode)
	if v.Saved || v.Health != "" || v.Err != "opencode isn't installed" {
		t.Errorf("OpenCode error view = %+v, want unsaved, no health, catalog error", v)
	}
	if got := s.catalogView(core.AgentClaude); got.Health != "claude isn't running" || got.Err != "" {
		t.Errorf("another agent's catalog error touched the saved row: %+v", got)
	}

	// The saved agent changes: only the Saved marker moves. The old check reason does not
	// leak onto the new agent, which stays unchecked until a fresh EvHealth.
	elsewhere := core.DefaultSettings()
	elsewhere.Agent = core.AgentCodex
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if v := s.catalogView(core.AgentClaude); v.Saved || v.Health != "" {
		t.Errorf("former saved agent still marked: %+v", v)
	}
	if v := s.catalogView(core.AgentCodex); !v.Saved || v.HealthChecked || v.Health != "" {
		t.Errorf("Codex view = %+v, want saved but unchecked", v)
	}
}

// TestCatalogSavedAfterOwnSave: Saved follows a save made through the page itself, not only
// external changes. The new agent stays unchecked until that recheck's EvHealth arrives.
func TestCatalogSavedAfterOwnSave(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	ctl.health = core.Health{Claude: "claude isn't logged in"}
	s := &state{ctl: ctl}
	s.open()
	s.form.SetAgent(core.AgentCodex)
	s.form.SetModel("gpt-6.3-astra")
	s.edited()
	s.save()
	if s.failed != "" {
		t.Fatalf("save failed: %s", s.failed)
	}
	if ctl.rechecks != 1 {
		t.Errorf("agent-changing save started %d rechecks, want 1", ctl.rechecks)
	}
	if v := s.catalogView(core.AgentCodex); !v.Saved || v.HealthChecked || v.Health != "" {
		t.Errorf("just-saved agent view = %+v, want saved but unchecked", v)
	}
	if v := s.catalogView(core.AgentClaude); v.Saved || v.Health != "" {
		t.Errorf("previous agent still saved or checked: %+v", v)
	}
	if s.apply(core.Event{Kind: core.EvSettings}) {
		t.Error("own-save echo reported a visible change")
	}
	if v := s.catalogView(core.AgentCodex); v.HealthChecked {
		t.Errorf("own-save echo checked the agent before EvHealth: %+v", v)
	}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}}) {
		t.Fatal("passing recheck health reported no change")
	}
	if v := s.catalogView(core.AgentCodex); !v.HealthChecked || v.Health != "" {
		t.Errorf("after recheck health: %+v, want checked and passing", v)
	}
}

// TestCatalogViewDoesNotReadSettings: rendering rows must not call back into the controller.
// The saved agent comes from the settings snapshot already event-rebased into the form.
func TestCatalogViewDoesNotReadSettings(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	reads := ctl.reads
	for range 8 {
		s.catalogView(core.AgentClaude)
		s.catalogView(core.AgentCodex)
		s.catalogView(core.AgentOpenCode)
	}
	if ctl.reads != reads {
		t.Errorf("catalog views read Settings %d times", ctl.reads-reads)
	}
}

// TestCatalogClosedViewHasNoHealth: a closed state reports nothing saved and no check.
func TestCatalogClosedViewHasNoHealth(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	ctl.health = core.Health{Claude: "claude isn't running"}
	s := &state{ctl: ctl}
	s.open()
	s.close()
	v := s.catalogView(core.AgentClaude)
	if v.Saved || v.Health != "" {
		t.Errorf("closed view = %+v, want unsaved with no health", v)
	}
}
