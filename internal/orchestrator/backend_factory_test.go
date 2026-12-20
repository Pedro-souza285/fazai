package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/tools"
)

var wantRealToolInventory = []string{
	"screenshot",
	"click",
	"double_click",
	"right_click",
	"move",
	"drag",
	"scroll",
	"type_text",
	"press_keys",
	"windows",
	"focus_window",
	"elements",
	"click_element",
	"set_text",
	"launch_app",
	"open_url",
	"clipboard_get",
	"clipboard_set",
	"annotate",
	"clear_annotations",
	"wait",
	"run_command",
	"browser_tabs",
	"browser_activate",
	"browser_open",
	"browser_close",
	"browser_navigate",
	"browser_snapshot",
	"browser_click",
	"browser_fill",
	"browser_select",
	"browser_press",
	"browser_scroll",
	"browser_text",
	"browser_screenshot",
	"browser_wait",
}

func inventoryInit(names, capabilities []string) agent.Init {
	return agent.Init{Tools: canonicalToolNames(names), Capabilities: capabilities}
}

func inventoryToolList(names []string) []mcp.Tool {
	out := make([]mcp.Tool, 0, len(names))
	for _, name := range names {
		out = append(out, mcp.Tool{Name: name})
	}
	return out
}

func realRegistryToolNames(t *testing.T) []string {
	t.Helper()
	reg, err := tools.New(tools.Dependencies{})
	if err != nil {
		t.Fatalf("tools.New: %v", err)
	}
	list := reg.List()
	names := make([]string, 0, len(list))
	for _, tool := range list {
		names = append(names, tool.Name)
	}
	return names
}

func startNonClaudeNoInit(t *testing.T, kind core.AgentKind) (*harness, *fakeAgent, *fakeTurn) {
	t.Helper()
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Agent = kind }))
	h.agentHook = func(a *fakeAgent) { a.noInit = true }
	h.c.Submit("inspect")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.untilState(core.StateThinking)
	return h, a, ft
}

func finishInventoryTurn(h *harness, ft *fakeTurn) {
	h.t.Helper()
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestRealRegistryInventorySnapshotIs36IncludingBrowser(t *testing.T) {
	names := realRegistryToolNames(t)
	if !slices.Equal(names, wantRealToolInventory) {
		t.Fatalf("real registry inventory\n got %q\nwant %q", names, wantRealToolInventory)
	}
	if len(names) != 36 {
		t.Fatalf("real registry inventory has %d tools, want 36", len(names))
	}
	reg, err := tools.New(tools.Dependencies{})
	if err != nil {
		t.Fatalf("tools.New: %v", err)
	}
	bare, canonical, err := inventorySnapshot(reg.List())
	if err != nil {
		t.Fatalf("inventorySnapshot: %v", err)
	}
	if !slices.Equal(bare, wantRealToolInventory) {
		t.Fatalf("bare snapshot\n got %q\nwant %q", bare, wantRealToolInventory)
	}
	if len(canonical) != len(wantRealToolInventory) {
		t.Fatalf("canonical snapshot has %d entries, want %d", len(canonical), len(wantRealToolInventory))
	}
	for _, name := range wantRealToolInventory {
		if _, ok := canonical[canonicalToolPrefix+name]; !ok {
			t.Fatalf("canonical snapshot missing %q", canonicalToolPrefix+name)
		}
	}
	if err := validateCanonicalInventory(canonical, canonicalToolNames(wantRealToolInventory)); err != nil {
		t.Fatalf("exact real inventory rejected: %v", err)
	}
}

func TestInventorySnapshotRejectsInvalidBareInventoryWithoutLeaks(t *testing.T) {
	hostile := "bad\nsecret-inventory-name"
	for _, tc := range []struct {
		name  string
		names []string
	}{
		{"empty inventory", nil},
		{"empty name", []string{"screenshot", ""}},
		{"unsafe whitespace", []string{"screenshot", hostile}},
		{"uppercase", []string{"screenshot", "Click"}},
		{"hyphen", []string{"screenshot", "right-click"}},
		{"qualified name", []string{"screenshot", "mcp__fazai__click"}},
		{"other namespace in bare name", []string{"screenshot", "mcp__other__click"}},
		{"duplicate", []string{"screenshot", "click", "screenshot"}},
		{"too long", []string{strings.Repeat("x", 129)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := inventorySnapshot(inventoryToolList(tc.names))
			if err == nil {
				t.Fatalf("inventory %q accepted", tc.names)
			}
			if strings.Contains(err.Error(), hostile) || strings.Contains(err.Error(), "secret-inventory-name") {
				t.Fatalf("inventory error leaks a raw name: %q", err)
			}
		})
	}
}

func TestNonClaudeInitExactInventoryRejectionMatrix(t *testing.T) {
	goodBare := append([]string(nil), fakeToolNames...)
	goodCaps := []string{"fazai"}
	missing := append([]string(nil), goodBare[:len(goodBare)-1]...)
	extra := append(append([]string(nil), goodBare...), "extra")
	duplicateTools := canonicalToolNames(goodBare)
	duplicateTools = append(duplicateTools, duplicateTools[0])
	wrongNamespace := canonicalToolNames(goodBare)
	wrongNamespace[0] = "mcp__other__screenshot"
	emptyCanonical := canonicalToolNames(goodBare)
	emptyCanonical[0] = canonicalToolPrefix

	cases := []struct {
		name string
		init agent.Init
	}{
		{"no tools", agent.Init{Capabilities: goodCaps}},
		{"missing tool", inventoryInit(missing, goodCaps)},
		{"extra tool", inventoryInit(extra, goodCaps)},
		{"duplicate tool", agent.Init{Tools: duplicateTools, Capabilities: goodCaps}},
		{"wrong namespace", agent.Init{Tools: wrongNamespace, Capabilities: goodCaps}},
		{"empty canonical name", agent.Init{Tools: emptyCanonical, Capabilities: goodCaps}},
		{"no capability", inventoryInit(goodBare, nil)},
		{"wrong capability", inventoryInit(goodBare, []string{"other"})},
		{"two capabilities", inventoryInit(goodBare, []string{"fazai", "other"})},
	}
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		for _, tc := range cases {
			t.Run(string(kind)+"/"+tc.name, func(t *testing.T) {
				h, a, ft := startNonClaudeNoInit(t, kind)
				if r := h.result(h.call(a, "before", "screenshot")); r.err != ErrUnauthorized {
					t.Fatalf("call before init: %+v", r)
				}
				if err := a.opts.OnInit(tc.init); err == nil {
					t.Fatal("invalid non-Claude init accepted")
				}
				if r := h.result(h.call(a, "after", "screenshot")); r.err != ErrUnauthorized {
					t.Fatalf("call after rejected init: %+v", r)
				}
				finishInventoryTurn(h, ft)
			})
		}
	}
}

func TestNonClaudeInitExactInventoryAuthorizesOnlyActiveTurn(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		t.Run(string(kind), func(t *testing.T) {
			h, a, ft := startNonClaudeNoInit(t, kind)
			good := append([]string(nil), fakeToolNames...)
			reversed := canonicalToolNames(good)
			slices.Reverse(reversed)
			if err := a.opts.OnInit(agent.Init{Tools: reversed, Capabilities: []string{"fazai"}}); err != nil {
				t.Fatalf("exact canonical inventory rejected: %v", err)
			}
			if r := h.result(h.call(a, "active", "screenshot")); r.err != nil || r.res.IsError {
				t.Fatalf("active-turn call after exact init: %+v", r)
			}
			finishInventoryTurn(h, ft)
			if r := h.result(h.call(a, "inactive", "click")); r.err != nil || text(r.res) != noTaskText {
				t.Fatalf("call outside the active turn: %+v", r)
			}
			h.wantEffects("screenshot")
		})
	}
}

func TestNonClaudeRepeatedInitFailsClosed(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		for _, tc := range []struct {
			name   string
			repeat agent.Init
		}{
			{"exact repeat", inventoryInit(fakeToolNames, []string{"fazai"})},
			{"invalid repeat", inventoryInit(fakeToolNames[:len(fakeToolNames)-1], []string{"other"})},
		} {
			t.Run(string(kind)+"/"+tc.name, func(t *testing.T) {
				h, a, ft := startNonClaudeNoInit(t, kind)
				if err := a.opts.OnInit(inventoryInit(fakeToolNames, []string{"fazai"})); err != nil {
					t.Fatalf("first exact init rejected: %v", err)
				}
				if r := h.result(h.call(a, "verified", "screenshot")); r.err != nil || r.res.IsError {
					t.Fatalf("verified call before repeat: %+v", r)
				}
				if err := a.opts.OnInit(tc.repeat); err == nil {
					t.Fatal("repeated init accepted")
				}
				if r := h.result(h.call(a, "after-repeat", "screenshot")); r.err != ErrUnauthorized {
					t.Fatalf("call after repeated init: %+v", r)
				}
				finishInventoryTurn(h, ft)
				h.wantEffects("screenshot")
			})
		}
	}
}

func TestNonClaudeStaleCapabilityAfterRevocation(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		t.Run(string(kind), func(t *testing.T) {
			h, a, ft := startNonClaudeNoInit(t, kind)
			if err := a.opts.OnInit(inventoryInit(fakeToolNames, []string{"fazai"})); err != nil {
				t.Fatalf("exact init rejected: %v", err)
			}
			finishInventoryTurn(h, ft)
			h.c.NewConversation()
			h.untilState(core.StateIdle)
			if r := h.result(h.call(a, "stale", "screenshot")); r.err != ErrUnauthorized {
				t.Fatalf("stale capability after revocation: %+v", r)
			}
			if err := a.opts.OnInit(inventoryInit(fakeToolNames, []string{"fazai"})); err == nil {
				t.Fatal("init of a revoked non-Claude session accepted")
			}
		})
	}
}

func TestNonClaudeInventorySnapshotFrozenAtSessionStart(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Agent = core.AgentCodex }))
	h.tools.setInventory("screenshot", "click")
	h.agentHook = func(a *fakeAgent) { a.noInit = true }
	h.c.Submit("freeze")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.untilState(core.StateThinking)
	h.tools.setInventory("screenshot")
	if err := a.opts.OnInit(inventoryInit([]string{"screenshot", "click"}, []string{"fazai"})); err != nil {
		t.Fatalf("snapshot at session start was not preserved: %v", err)
	}
	finishInventoryTurn(h, ft)
}

func TestNonClaudeInvalidRegistryInventoryDoesNotStartFactory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		names []string
	}{
		{"empty", nil},
		{"duplicate", []string{"screenshot", "screenshot"}},
		{"unsafe", []string{"screenshot", "bad name"}},
		{"qualified", []string{"screenshot", "mcp__fazai__click"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Agent = core.AgentCodex }))
			h.tools.setInventory(tc.names...)
			h.c.Submit("do not start")
			ev := h.untilKind(core.EvError)
			if !strings.Contains(ev.Text, "capture fazai tool inventory") {
				t.Fatalf("error %q does not report inventory capture", ev.Text)
			}
			select {
			case opts := <-h.agentOpts:
				t.Fatalf("factory started despite invalid inventory: %+v", opts)
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}

func TestNonClaudeInitAcceptsRealRegistryInventory(t *testing.T) {
	names := realRegistryToolNames(t)
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		t.Run(string(kind), func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Agent = kind }))
			h.tools.setInventory(names...)
			h.agentHook = func(a *fakeAgent) { a.noInit = true }
			h.c.Submit("real inventory")
			a := h.nextAgent()
			ft := h.nextTurn(a)
			h.untilState(core.StateThinking)
			if err := a.opts.OnInit(inventoryInit(names, []string{"fazai"})); err != nil {
				t.Fatalf("real 36-tool inventory rejected: %v", err)
			}
			finishInventoryTurn(h, ft)
		})
	}
}

func TestNonClaudeKnownToolsAreBareAndIndependent(t *testing.T) {
	inventory := []string{"screenshot", "click", "run_command"}
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Agent = core.AgentOpenCode }))
	h.tools.setInventory(inventory...)
	h.agentHook = func(a *fakeAgent) { a.noInit = true }
	h.c.Submit("known tools")
	opts := h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.untilState(core.StateThinking)
	if !slices.Equal(opts.KnownTools, inventory) {
		t.Fatalf("KnownTools = %q, want bare inventory %q", opts.KnownTools, inventory)
	}
	for _, name := range opts.KnownTools {
		if strings.HasPrefix(name, canonicalToolPrefix) {
			t.Fatalf("KnownTools contains canonical name %q", name)
		}
	}
	opts.KnownTools[0] = "mutated_inventory"
	var registryNames []string
	for _, tool := range h.tools.List() {
		registryNames = append(registryNames, tool.Name)
	}
	if !slices.Equal(registryNames, inventory) {
		t.Fatalf("factory mutation reached the registry: %q", registryNames)
	}
	if err := a.opts.OnInit(inventoryInit(inventory, []string{"fazai"})); err != nil {
		t.Fatalf("exact comparison depended on the mutated factory slice: %v", err)
	}
	finishInventoryTurn(h, ft)
}

func TestOpenCodeKnownToolsMutationFailsClosed(t *testing.T) {
	h := newHarness(t,
		withSettings(func(s *core.Settings) { s.Agent = core.AgentOpenCode }),
		withDeps(func(d *Dependencies) {
			start := d.NewAgent
			d.NewAgent = func(ctx context.Context, opts agent.Options) (AgentSession, error) {
				if len(opts.KnownTools) > 0 {
					opts.KnownTools[0] = "mutated_inventory"
				}
				return start(ctx, opts)
			}
		}),
	)
	h.c.Submit("mutate inventory")
	opts := h.nextAgentOptions()
	if len(opts.KnownTools) == 0 || opts.KnownTools[0] != "mutated_inventory" {
		t.Fatalf("injected factory mutation did not happen: %q", opts.KnownTools)
	}
	h.nextAgent()
	h.untilState(core.StateError)
	h.wantEffects()
}

func TestInvalidReplacementInventoryRevokesWarmNonClaudeSession(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		t.Run(string(kind), func(t *testing.T) {
			h, a, ft := startNonClaudeNoInit(t, kind)
			firstOpts := h.nextAgentOptions()
			if !slices.Equal(firstOpts.KnownTools, fakeToolNames) {
				t.Fatalf("initial KnownTools = %q, want %q", firstOpts.KnownTools, fakeToolNames)
			}
			if err := a.opts.OnInit(inventoryInit(fakeToolNames, []string{"fazai"})); err != nil {
				t.Fatalf("exact init rejected: %v", err)
			}
			finishInventoryTurn(h, ft)
			h.tools.setInventory("screenshot", "screenshot")
			set := h.c.Settings()
			set.Model = "replacement-model"
			if err := h.c.UpdateSettings(set); err != nil {
				t.Fatal(err)
			}
			h.c.Submit("replace with invalid inventory")
			ev := h.untilKind(core.EvError)
			if !strings.Contains(ev.Text, "capture fazai tool inventory") {
				t.Fatalf("error %q does not report inventory capture", ev.Text)
			}
			if r := h.result(h.call(a, "old", "screenshot")); r.err != ErrUnauthorized {
				t.Fatalf("old warm capability after invalid replacement inventory: %+v", r)
			}
			select {
			case opts := <-h.agentOpts:
				t.Fatalf("replacement factory started despite invalid inventory: %+v", opts)
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}
