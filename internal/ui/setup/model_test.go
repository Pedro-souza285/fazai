package setup_test

import (
	"os"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/setup"
)

// wantRows pins each check to its title key and optionality, in the fixed row order: the
// six shared with `fazai doctor` — agent, Hex, takeover, virtual input, screen capture,
// accessibility — then the browser extension. The agent row's title is the shared name
// mapping's, which reuses the doctor's key for Claude.
var wantRows = []struct {
	id       setup.CheckID
	title    copybook.Key
	optional bool
	set      func(*core.Health, string)
}{
	{setup.CheckClaude, copybook.AgentName(core.AgentClaude), false, func(h *core.Health, s string) { h.Claude = s }},
	{setup.CheckHex, copybook.SetupCheckHex, false, func(h *core.Health, s string) { h.Hex = s }},
	{setup.CheckTakeover, copybook.SetupCheckTakeover, false, func(h *core.Health, s string) { h.Takeover = s }},
	{setup.CheckInput, copybook.SetupCheckInput, false, func(h *core.Health, s string) { h.Input = s }},
	{setup.CheckCapture, copybook.SetupCheckCapture, false, func(h *core.Health, s string) { h.Capture = s }},
	{setup.CheckA11y, copybook.SetupCheckA11y, true, func(h *core.Health, s string) { h.A11y = s }},
	{setup.CheckBrowser, copybook.SetupCheckBrowser, true, func(h *core.Health, s string) { h.Browser = s }},
}

func TestHealthy(t *testing.T) {
	v := setup.NewModel(core.Status{}).View()
	if !v.Healthy || v.Problems != 0 {
		t.Errorf("empty health: Healthy=%v Problems=%d, want healthy with no problems", v.Healthy, v.Problems)
	}
	if v.CompositorNote != "" || v.DoctorNote != "" {
		t.Errorf("notes = %q, %q; want both empty", v.CompositorNote, v.DoctorNote)
	}
	for i, row := range v.Rows {
		if !row.OK || row.Detail != "" {
			t.Errorf("row %d = %+v, want OK row with no detail", i, row)
		}
	}
}

func TestRowOrder(t *testing.T) {
	v := setup.NewModel(core.Status{}).View()
	if len(v.Rows) != len(wantRows) {
		t.Fatalf("len(Rows) = %d, want %d", len(v.Rows), len(wantRows))
	}
	for i, want := range wantRows {
		row := v.Rows[i]
		if row.ID != want.id || row.Title != want.title || row.Optional != want.optional {
			t.Errorf("row %d = {ID:%d Title:%q Optional:%v}, want {ID:%d Title:%q Optional:%v}",
				i, row.ID, row.Title, row.Optional, want.id, want.title, want.optional)
		}
	}
}

// TestEachCheck proves every Health field lands verbatim on its row, that required failures
// count as problems while the optional check never does, and that the diagnostics note
// appears on any failure.
func TestEachCheck(t *testing.T) {
	for _, want := range wantRows {
		var h core.Health
		want.set(&h, "the backend's own words: something is wrong")
		v := setup.NewModel(core.Status{Health: h}).View()
		row := v.Rows[int(want.id)]
		if row.OK {
			t.Errorf("%v: row OK with failing health text", want.id)
		}
		if row.Detail != "the backend's own words: something is wrong" {
			t.Errorf("%v: Detail = %q, health text not preserved verbatim", want.id, row.Detail)
		}
		for i, r := range v.Rows {
			if i != int(want.id) && !r.OK {
				t.Errorf("%v: row %d also failed: %+v", want.id, i, r)
			}
		}
		if v.DoctorNote != copybook.SetupDoctorNote {
			t.Errorf("%v: DoctorNote = %q, want %q", want.id, v.DoctorNote, copybook.SetupDoctorNote)
		}
		if want.optional {
			if v.Problems != 0 || !v.Healthy {
				t.Errorf("%v: optional failure counted: Problems=%d Healthy=%v", want.id, v.Problems, v.Healthy)
			}
		} else if v.Problems != 1 || v.Healthy {
			t.Errorf("%v: Problems=%d Healthy=%v, want 1 and false", want.id, v.Problems, v.Healthy)
		}
		compositor := want.id == setup.CheckInput || want.id == setup.CheckCapture
		if compositor && v.CompositorNote != copybook.SetupCompositorNote {
			t.Errorf("%v: CompositorNote = %q, want %q", want.id, v.CompositorNote, copybook.SetupCompositorNote)
		}
		if !compositor && v.CompositorNote != "" {
			t.Errorf("%v: CompositorNote = %q, want empty", want.id, v.CompositorNote)
		}
	}
}

func TestMultipleFailures(t *testing.T) {
	h := core.Health{
		Claude:  "claude not found",
		Hex:     "Hex isn't running",
		Capture: "compositor has no screencopy",
	}
	v := setup.NewModel(core.Status{Health: h}).View()
	if v.Healthy || v.Problems != 3 {
		t.Errorf("Problems=%d Healthy=%v, want 3 and false", v.Problems, v.Healthy)
	}
	for _, id := range []setup.CheckID{setup.CheckClaude, setup.CheckHex, setup.CheckCapture} {
		if v.Rows[int(id)].OK {
			t.Errorf("row %d OK despite failing health text", id)
		}
	}
	for _, id := range []setup.CheckID{setup.CheckTakeover, setup.CheckInput, setup.CheckA11y} {
		if !v.Rows[int(id)].OK {
			t.Errorf("row %d failed with no health text", id)
		}
	}
	if v.CompositorNote != copybook.SetupCompositorNote {
		t.Errorf("CompositorNote = %q, want %q", v.CompositorNote, copybook.SetupCompositorNote)
	}
	if v.DoctorNote != copybook.SetupDoctorNote {
		t.Errorf("DoctorNote = %q, want %q", v.DoctorNote, copybook.SetupDoctorNote)
	}
}

// TestRecovered applies failure reports then healthy ones: rows and notes must clear,
// fully and one check at a time.
func TestRecovered(t *testing.T) {
	m := setup.NewModel(core.Status{})
	failing := core.Health{Hex: "Hex isn't running", Input: "compositor has no virtual input"}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &failing})
	if v := m.View(); v.Problems != 2 || v.Healthy {
		t.Fatalf("after failures: Problems=%d Healthy=%v, want 2 and false", v.Problems, v.Healthy)
	}
	partial := core.Health{Input: "compositor has no virtual input"}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &partial})
	if v := m.View(); v.Problems != 1 || !v.Rows[setup.CheckHex].OK || v.Rows[setup.CheckInput].OK {
		t.Fatalf("after partial recovery: Problems=%d hex OK=%v input OK=%v",
			v.Problems, v.Rows[setup.CheckHex].OK, v.Rows[setup.CheckInput].OK)
	}
	fixed := core.Health{}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &fixed})
	v := m.View()
	if !v.Healthy || v.Problems != 0 || v.CompositorNote != "" || v.DoctorNote != "" {
		t.Errorf("after full recovery: Problems=%d Healthy=%v CompositorNote=%q DoctorNote=%q",
			v.Problems, v.Healthy, v.CompositorNote, v.DoctorNote)
	}
	for i, row := range v.Rows {
		if !row.OK || row.Detail != "" {
			t.Errorf("row %d still failing after recovery: %+v", i, row)
		}
	}
}

// TestApplyIgnores keeps the report on EvHealth with a nil Health and ignores other events,
// even ones that happen to carry a Health.
func TestApplyIgnores(t *testing.T) {
	h := core.Health{Claude: "claude not found"}
	m := setup.NewModel(core.Status{Health: h})
	m.Apply(core.Event{Kind: core.EvHealth})
	if got := m.View().Rows[setup.CheckClaude].Detail; got != "claude not found" {
		t.Errorf("nil Health replaced the report: Detail = %q", got)
	}
	stray := core.Health{Claude: "claude is fine now"}
	m.Apply(core.Event{Kind: core.EvNotice, Health: &stray})
	m.Apply(core.Event{Kind: core.EvState, Health: &stray})
	if got := m.View().Rows[setup.CheckClaude].Detail; got != "claude not found" {
		t.Errorf("unrelated event changed the report: Detail = %q", got)
	}
}

// TestAgentRowTitle: the first row is titled by the shared name mapping for the seeded
// agent, with the empty agent falling back to Claude.
func TestAgentRowTitle(t *testing.T) {
	for agent, want := range map[core.AgentKind]copybook.Key{
		"":                 copybook.SetupCheckClaude,
		core.AgentClaude:   copybook.SetupCheckClaude,
		core.AgentCodex:    copybook.AgentNameCodex,
		core.AgentOpenCode: copybook.AgentNameOpenCode,
	} {
		m := setup.NewModel(core.Status{Settings: core.Settings{Agent: agent}})
		if got := m.View().Rows[setup.CheckClaude].Title; got != want {
			t.Errorf("agent %q: row title %q, want %q", agent, got, want)
		}
	}
}

// TestAgentSwitch: a changed agent retitles the row and drops the previous agent's health
// text — the row is neither working nor failed, shows no detail, counts no problem and
// keeps the page from claiming health until the next report.
func TestAgentSwitch(t *testing.T) {
	m := setup.NewModel(core.Status{
		Health:   core.Health{Claude: "claude isn't logged in"},
		Settings: core.Settings{Agent: core.AgentClaude},
	})
	if !m.SetAgent(core.AgentCodex) {
		t.Fatal("SetAgent to a different kind reported no change")
	}
	v := m.View()
	r := v.Rows[setup.CheckClaude]
	if r.Title != copybook.AgentNameCodex {
		t.Errorf("title %q, want %q", r.Title, copybook.AgentNameCodex)
	}
	if !r.Pending || r.OK || r.Detail != "" {
		t.Errorf("row = %+v, want pending with no detail and no success", r)
	}
	if v.Problems != 0 {
		t.Errorf("a pending check counted as a problem: Problems = %d", v.Problems)
	}
	if !v.Checking || v.Healthy {
		t.Errorf("Checking=%v Healthy=%v, want checking and not healthy: no false success", v.Checking, v.Healthy)
	}
	if v.DoctorNote != "" {
		t.Errorf("DoctorNote = %q on a bare pending check, want none", v.DoctorNote)
	}

	fresh := core.Health{Claude: "codex isn't logged in"}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &fresh})
	v = m.View()
	r = v.Rows[setup.CheckClaude]
	if r.Pending || r.OK || r.Detail != "codex isn't logged in" {
		t.Errorf("after the report: row = %+v, want the new agent's failure verbatim", r)
	}
	if v.Checking || v.Healthy || v.Problems != 1 {
		t.Errorf("after the report: Checking=%v Healthy=%v Problems=%d, want false false 1",
			v.Checking, v.Healthy, v.Problems)
	}
}

// TestAgentSwitchRecovery: the refreshed report can also clear the agent check; the row
// is a plain working one under the new name.
func TestAgentSwitchRecovery(t *testing.T) {
	m := setup.NewModel(core.Status{
		Health:   core.Health{Claude: "claude isn't logged in"},
		Settings: core.Settings{Agent: core.AgentClaude},
	})
	m.SetAgent(core.AgentOpenCode)
	fresh := core.Health{}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &fresh})
	v := m.View()
	if !v.Healthy || v.Checking {
		t.Errorf("Healthy=%v Checking=%v, want healthy and done checking", v.Healthy, v.Checking)
	}
	if r := v.Rows[setup.CheckClaude]; !r.OK || r.Pending || r.Title != copybook.AgentNameOpenCode {
		t.Errorf("row = %+v, want a working OpenCode row", r)
	}
}

// TestFirstOpenFromUpdatedStatus pins the first Open after an agent change has landed in
// Status: the snapshot already carries the new agent and the backend's nonempty checking
// reason, which replaces the old agent's name and health verbatim until the next report.
func TestFirstOpenFromUpdatedStatus(t *testing.T) {
	const (
		old      = "claude isn't logged in. Run claude and log in."
		checking = "Checking whether Codex is logged in…"
	)
	// A page built before the switch showed the old agent's health.
	if r := setup.NewModel(core.Status{
		Settings: core.Settings{Agent: core.AgentClaude},
		Health:   core.Health{Claude: old},
	}).View().Rows[setup.CheckClaude]; r.Title != copybook.AgentName(core.AgentClaude) || r.Detail != old {
		t.Fatalf("old model row = %+v, want %q with the old failure", r, copybook.AgentName(core.AgentClaude))
	}

	// First Open after the switch seeds from the updated Status: new name, checking reason
	// verbatim, and no stale failure from the old agent.
	m := setup.NewModel(core.Status{
		Settings: core.Settings{Agent: core.AgentCodex},
		Health:   core.Health{Claude: checking},
	})
	v := m.View()
	r := v.Rows[setup.CheckClaude]
	if r.Title != copybook.AgentName(core.AgentCodex) {
		t.Errorf("first open title %q, want %q", r.Title, copybook.AgentName(core.AgentCodex))
	}
	if r.Detail != checking || r.OK {
		t.Errorf("first open row = %+v, want the literal checking reason %q", r, checking)
	}
	if r.Detail == old {
		t.Error("the old agent's health survived the updated Status")
	}
	if v.Checking || v.Healthy || v.Problems != 1 || v.DoctorNote != copybook.SetupDoctorNote {
		t.Errorf("first open view: Checking=%v Healthy=%v Problems=%d DoctorNote=%q; want the reason counted as a problem",
			v.Checking, v.Healthy, v.Problems, v.DoctorNote)
	}

	// The probe's answer replaces the checking reason verbatim, and a later healthy report
	// expires it.
	failed := core.Health{Claude: "codex isn't logged in. Run codex login."}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &failed})
	v = m.View()
	r = v.Rows[setup.CheckClaude]
	if r.Title != copybook.AgentName(core.AgentCodex) || r.Detail != failed.Claude || r.OK || v.Problems != 1 {
		t.Errorf("after codex report row = %+v Problems=%d, want the failure under Codex", r, v.Problems)
	}
	healthy := core.Health{}
	m.Apply(core.Event{Kind: core.EvHealth, Health: &healthy})
	v = m.View()
	r = v.Rows[setup.CheckClaude]
	if !r.OK || r.Detail != "" || r.Pending || r.Title != copybook.AgentName(core.AgentCodex) {
		t.Errorf("after healthy report row = %+v, want a working Codex row with the reason expired", r)
	}
	if !v.Healthy || v.Checking || v.Problems != 0 || v.DoctorNote != "" {
		t.Errorf("after healthy report: Healthy=%v Checking=%v Problems=%d DoctorNote=%q; want healthy with no notes",
			v.Healthy, v.Checking, v.Problems, v.DoctorNote)
	}

	// A healthy report can also arrive directly while the checking reason is shown.
	m = setup.NewModel(core.Status{
		Settings: core.Settings{Agent: core.AgentOpenCode},
		Health:   core.Health{Claude: checking},
	})
	m.Apply(core.Event{Kind: core.EvHealth, Health: &healthy})
	v = m.View()
	r = v.Rows[setup.CheckClaude]
	if !r.OK || r.Detail != "" || r.Pending || r.Title != copybook.AgentName(core.AgentOpenCode) || !v.Healthy {
		t.Errorf("checking reason did not expire on a healthy report: row = %+v Healthy=%v", r, v.Healthy)
	}
}

// TestAgentUnchanged: the same agent — including "" and "claude", one kind — changes
// nothing, so no settings write can stale a report it doesn't touch.
func TestAgentUnchanged(t *testing.T) {
	for _, pair := range [][2]core.AgentKind{
		{"", core.AgentClaude},
		{core.AgentClaude, ""},
		{core.AgentClaude, core.AgentClaude},
		{core.AgentCodex, core.AgentCodex},
	} {
		seed, write := pair[0], pair[1]
		m := setup.NewModel(core.Status{
			Health:   core.Health{Claude: "the agent's own words"},
			Settings: core.Settings{Agent: seed},
		})
		if m.SetAgent(write) {
			t.Errorf("seed %q write %q: reported a change", seed, write)
		}
		if r := m.View().Rows[setup.CheckClaude]; r.Pending || r.Detail != "the agent's own words" {
			t.Errorf("seed %q write %q: row = %+v, the report went stale for nothing", seed, write, r)
		}
	}
}

// TestPendingKeepsOtherProblems: an unchecked agent never masks a required failure
// elsewhere — the failure still counts and the diagnostics note still shows.
func TestPendingKeepsOtherProblems(t *testing.T) {
	m := setup.NewModel(core.Status{
		Health:   core.Health{Hex: "Hex isn't running"},
		Settings: core.Settings{Agent: core.AgentClaude},
	})
	m.SetAgent(core.AgentCodex)
	v := m.View()
	if v.Problems != 1 || v.Healthy {
		t.Errorf("Problems=%d Healthy=%v, want 1 and false: Hex still counts", v.Problems, v.Healthy)
	}
	if !v.Checking {
		t.Error("the agent row lost its pending state to another check's failure")
	}
	if v.Rows[setup.CheckHex].OK || v.Rows[setup.CheckHex].Detail != "Hex isn't running" {
		t.Errorf("hex row = %+v, want its failure verbatim", v.Rows[setup.CheckHex])
	}
	if v.DoctorNote != copybook.SetupDoctorNote {
		t.Errorf("DoctorNote = %q, want %q", v.DoctorNote, copybook.SetupDoctorNote)
	}
}

// TestBrowserOptional: the browser check is a second optional row — its failure shows
// verbatim and counts no problem, exactly like the accessibility bus.
func TestBrowserOptional(t *testing.T) {
	text := "the browser extension isn't connected. Install it, then check again."
	v := setup.NewModel(core.Status{Health: core.Health{Browser: text}}).View()
	r := v.Rows[setup.CheckBrowser]
	if r.OK || !r.Optional || r.Detail != text {
		t.Errorf("browser row = %+v, want an optional failure with the text verbatim", r)
	}
	if v.Problems != 0 {
		t.Errorf("an optional browser failure counted: Problems = %d", v.Problems)
	}
	if v.DoctorNote != copybook.SetupDoctorNote {
		t.Errorf("DoctorNote = %q, want %q", v.DoctorNote, copybook.SetupDoctorNote)
	}
}

// TestDetailVerbatim pins that health text arrives on the row byte-identical, including the
// "what is wrong. how to fix it" shape the backend already writes.
func TestDetailVerbatim(t *testing.T) {
	texts := []string{
		"Hex isn't running. Start Hex, then check again.",
		"Can't read the keyboard or mouse; add yourself to the input group",
		"weird: /dev/input/event3 (permission denied)",
	}
	for _, text := range texts {
		v := setup.NewModel(core.Status{Health: core.Health{Hex: text}}).View()
		if got := v.Rows[setup.CheckHex].Detail; got != text {
			t.Errorf("Detail = %q, want verbatim %q", got, text)
		}
	}
}

// TestBindsMatchPackaging compares the copyable snippet's lines with the active bindings in
// packaging/niri-binds.kdl: every nonempty line that isn't a comment, byte-identical and in
// order.
func TestBindsMatchPackaging(t *testing.T) {
	data, err := os.ReadFile("../../../packaging/niri-binds.kdl")
	if err != nil {
		t.Fatalf("packaging/niri-binds.kdl not readable: %v", err)
	}
	want := activeLines(string(data))
	got := activeLines(setup.Binds)
	if len(want) == 0 {
		t.Fatal("packaging/niri-binds.kdl has no active bindings")
	}
	for line := range strings.Lines(setup.Binds) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" || strings.HasPrefix(line, "//") {
			t.Errorf("setup.Binds must hold only active bindings, found %q", line)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("setup.Binds active lines =\n%s\nwant packaging/niri-binds.kdl active lines =\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func activeLines(s string) []string {
	var out []string
	for line := range strings.Lines(s) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// TestBindsCopyNamesPackagingKeys links the visible shortcut hints to the packaging binds:
// the combo niri binds to each fazai command must appear verbatim in the copy describing
// that action. TestBindsMatchPackaging pins only the snippet, so this still fails when the
// snippet matches packaging but the page names an old shortcut.
func TestBindsCopyNamesPackagingKeys(t *testing.T) {
	data, err := os.ReadFile("../../../packaging/niri-binds.kdl")
	if err != nil {
		t.Fatalf("packaging/niri-binds.kdl not readable: %v", err)
	}
	// Each ctl command a bind can spawn maps to the copy that names its shortcut.
	hints := map[string]copybook.Key{
		`"ctl" "talk"`:       copybook.SetupBindsTalk,
		`"ctl" "show" "hud"`: copybook.SetupBindsType,
	}
	seen := make(map[string]bool, len(hints))
	for _, line := range activeLines(string(data)) {
		combo, _, _ := strings.Cut(line, " ")
		for cmd, key := range hints {
			if !strings.Contains(line, cmd) {
				continue
			}
			seen[cmd] = true
			if text := copybook.Text(key); !strings.Contains(text, combo) {
				t.Errorf("%s is bound to %s, but %s = %q", cmd, combo, key, text)
			}
		}
	}
	for cmd := range hints {
		if !seen[cmd] {
			t.Errorf("no active packaging binding spawns %s", cmd)
		}
	}
}

// englishSetup pins every Setup key to its exact English copy, so no UI literal lives
// outside the copybook.
var englishSetup = map[copybook.Key]string{
	copybook.SetupIntro:          "What fazai needs to work",
	copybook.SetupCheckClaude:    "Claude Code",
	copybook.SetupCheckHex:       "Hex",
	copybook.SetupCheckTakeover:  "Takeover detection",
	copybook.SetupCheckInput:     "Virtual input",
	copybook.SetupCheckCapture:   "Screen capture",
	copybook.SetupCheckA11y:      "Accessibility bus",
	copybook.SetupCheckBrowser:   "Browser extension",
	copybook.SetupBrowserInstall: "Install the browser extension",
	copybook.SetupBrowserGuide:   "https://nathabonfim59.github.io/fazai/browser",
	copybook.SetupMarkUnchecked:  "Not checked yet",
	copybook.SetupChecking:       "Checking the new agent…",
	copybook.SetupCompositorNote: "Use niri or sway for virtual input and screen capture.",
	copybook.SetupDoctorNote:     "Run fazai doctor for diagnostics.",
	copybook.SetupHealthy:        "Everything fazai needs is working.",
	copybook.SetupRecheck:        "Check again",
	copybook.SetupBindsTitle:     "niri keyboard shortcuts",
	copybook.SetupBindsIntro:     "Paste inside the binds {} section of ~/.config/niri/config.kdl, then reload.",
	copybook.SetupBindsTalk:      "Press Mod+Alt+Space to start listening. Press it again to send.",
	copybook.SetupBindsType:      "Mod+Alt+Return opens the HUD to type a request.",
	copybook.SetupBindsCopy:      "Copy bindings",
	copybook.SetupBindsCopied:    "Bindings copied",
	copybook.SetupA11yCopyBinds:  "Copy niri keyboard shortcuts",
	copybook.SetupStartupTitle:   "Start at login",
	copybook.SetupStartupHint:    "Start fazai automatically when your Wayland session begins.",
	copybook.SetupStartupCommand: "systemctl --user enable --now fazai",
}

func TestEnglishStrings(t *testing.T) {
	for k, want := range englishSetup {
		if got := copybook.Text(k); got != want {
			t.Errorf("Text(%q) = %q, want %q", k, got, want)
		}
	}
}

// TestCopyStyle enforces docs/design.md over the resolved setup strings: nonempty, no
// exclamation marks, "…" as one character, single line, trimmed.
func TestCopyStyle(t *testing.T) {
	for k := range englishSetup {
		s := copybook.Text(k)
		if s == "" {
			t.Errorf("Text(%q) is empty", k)
			continue
		}
		if strings.Contains(s, "!") {
			t.Errorf("%q = %q contains an exclamation mark", k, s)
		}
		if strings.Contains(s, "..") {
			t.Errorf("%q = %q uses ASCII dots instead of “…”", k, s)
		}
		if strings.ContainsAny(s, "\n\t") {
			t.Errorf("%q = %q is not a single line", k, s)
		}
		if s != strings.TrimSpace(s) {
			t.Errorf("%q = %q has stray whitespace", k, s)
		}
	}
}

func TestSetupProblems(t *testing.T) {
	for n, want := range map[int]string{0: "0 problems to fix", 1: "1 problem to fix", 4: "4 problems to fix"} {
		if got := copybook.SetupProblems(n); got != want {
			t.Errorf("SetupProblems(%d) = %q, want %q", n, got, want)
		}
	}
}
