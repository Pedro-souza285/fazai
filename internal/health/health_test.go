package health

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

func okProbe(c Check) Probe {
	return Probe{Checks: []Check{c}, Run: func(context.Context) []Result {
		return []Result{{Check: c, Required: true, Status: OK, Summary: "fine"}}
	}}
}

func TestCheckerOrdersResultsCanonically(t *testing.T) {
	ck := Checker{Probes: []Probe{okProbe(Browser), okProbe(A11y), okProbe(Capture), okProbe(Claude), okProbe(Takeover), okProbe(Hex), okProbe(Input)}}
	rep := ck.Run(context.Background())
	var got []Check
	for _, r := range rep.Results {
		got = append(got, r.Check)
	}
	want := []Check{Claude, Hex, Takeover, Input, Capture, A11y, Browser}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// Two probes that each wait for the other can only both finish if they run concurrently.
func TestCheckerRunsProbesConcurrently(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(2)
	meet := func(c Check) Probe {
		return Probe{Checks: []Check{c}, Run: func(ctx context.Context) []Result {
			wg.Done()
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			select {
			case <-done:
				return []Result{{Check: c, Required: true, Status: OK, Summary: "met"}}
			case <-ctx.Done():
				return []Result{{Check: c, Required: true, Status: Failed, Summary: "never met"}}
			}
		}}
	}
	ck := Checker{Probes: []Probe{meet(Claude), meet(Hex)}, PerProbe: 5 * time.Second}
	rep := ck.Run(context.Background())
	if !rep.Healthy() {
		t.Fatalf("probes did not overlap: %+v", rep.Results)
	}
}

// A cooperative probe sees its per-probe deadline, reports it, and Run waits for it to return.
func TestCheckerCancelsCooperativeProbeAtItsDeadline(t *testing.T) {
	returned := make(chan struct{})
	slow := Probe{Checks: []Check{Hex}, Run: func(ctx context.Context) []Result {
		defer close(returned)
		<-ctx.Done()
		return []Result{{Check: Hex, Required: true, Status: Failed, Summary: "Hex didn't answer in time", Detail: ctx.Err().Error()}}
	}}
	ck := Checker{Probes: []Probe{slow, okProbe(Claude)}, PerProbe: 30 * time.Millisecond, Total: 5 * time.Second}
	rep := ck.Run(context.Background())
	select {
	case <-returned:
	default:
		t.Fatal("Run returned before the probe did")
	}
	r, _ := rep.Result(Hex)
	if r.Status != Failed || !strings.Contains(r.Detail, "deadline") {
		t.Fatalf("hex: %+v", r)
	}
	if c, _ := rep.Result(Claude); c.Status != OK {
		t.Fatalf("a slow probe must not fail the others: %+v", c)
	}
}

func TestCheckerTotalBudgetBoundsEveryProbe(t *testing.T) {
	blocked := func(c Check) Probe {
		return Probe{Checks: []Check{c}, Run: func(ctx context.Context) []Result {
			<-ctx.Done()
			return []Result{{Check: c, Required: true, Status: Failed, Summary: "stopped"}}
		}}
	}
	ck := Checker{Probes: []Probe{blocked(Claude), blocked(Hex)}, PerProbe: time.Hour, Total: 30 * time.Millisecond}
	start := time.Now()
	rep := ck.Run(context.Background())
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Run took %v with a 30 ms budget", d)
	}
	if len(rep.Problems()) != 2 {
		t.Fatalf("problems: %+v", rep.Problems())
	}
}

func TestCheckerCancelledContextReachesProbes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	p := Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		close(started)
		<-ctx.Done()
		return []Result{{Check: Claude, Required: true, Status: Failed, Summary: "cancelled"}}
	}}
	go func() { <-started; cancel() }()
	ck := Checker{Probes: []Probe{p}}
	rep := ck.Run(ctx)
	if r, _ := rep.Result(Claude); r.Summary != "cancelled" {
		t.Fatalf("%+v", r)
	}
}

func TestCheckerFailsChecksAProbeLeftOut(t *testing.T) {
	empty := Probe{Checks: []Check{Input, Capture}, Run: func(context.Context) []Result {
		return []Result{{Check: Input, Required: true, Status: OK, Summary: "fine"}}
	}}
	rep := (&Checker{Probes: []Probe{empty}}).Run(context.Background())
	if r, _ := rep.Result(Input); r.Status != OK {
		t.Fatalf("input: %+v", r)
	}
	r, ok := rep.Result(Capture)
	if !ok || r.Status != Failed || !r.Required {
		t.Fatalf("a missing result must read as a required failure: %+v", r)
	}
	if rep.Healthy() {
		t.Fatal("report with a missing result is healthy")
	}
}

func TestCheckerKeepsFirstResultPerCheck(t *testing.T) {
	dup := Probe{Checks: []Check{Hex}, Run: func(context.Context) []Result {
		return []Result{
			{Check: Hex, Required: true, Status: Failed, Summary: "first"},
			{Check: Hex, Required: true, Status: OK, Summary: "second"},
		}
	}}
	rep := (&Checker{Probes: []Probe{dup}}).Run(context.Background())
	if len(rep.Results) != 1 || rep.Results[0].Summary != "first" {
		t.Fatalf("%+v", rep.Results)
	}
}

func TestCheckerSanitizesAndCapsText(t *testing.T) {
	long := strings.Repeat("word ", 400)
	p := Probe{Checks: []Check{Claude}, Run: func(context.Context) []Result {
		return []Result{{Check: Claude, Required: true, Status: Failed,
			Summary: "bad\x1b[31m red\x1b[0m\nline two",
			Fix:     long,
			Detail:  "token=sk-ant-abcdef123456 then Bearer abc.def and " + strings.Repeat("A", 100),
		}}
	}}
	r := (&Checker{Probes: []Probe{p}}).Run(context.Background()).Results[0]
	if strings.ContainsAny(r.Summary, "\x1b\n") {
		t.Fatalf("summary not one clean line: %q", r.Summary)
	}
	if n := len([]rune(r.Fix)); n > maxText {
		t.Fatalf("fix has %d runes", n)
	}
	for _, leak := range []string{"sk-ant-abcdef123456", "abc.def", strings.Repeat("A", 100)} {
		if strings.Contains(r.Detail, leak) {
			t.Fatalf("detail leaks %q: %q", leak, r.Detail)
		}
	}
}

func TestResultText(t *testing.T) {
	cases := []struct {
		r    Result
		want string
	}{
		{Result{Status: OK, Summary: "fine", Fix: "x"}, ""},
		{Result{Status: Skipped, Summary: "not checked"}, ""},
		{Result{Status: Failed, Summary: "Hex isn't running"}, "Hex isn't running"},
		{Result{Status: Failed, Summary: "Hex isn't running", Fix: "Start Hex."}, "Hex isn't running. Start Hex."},
	}
	for _, c := range cases {
		if got := c.r.Text(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.r, got, c.want)
		}
	}
}

func TestReportProblemsIgnoreOptionalAndSkipped(t *testing.T) {
	rep := Report{Results: []Result{
		{Check: Claude, Required: true, Status: OK},
		{Check: A11y, Required: false, Status: Failed, Summary: "bus"},
		{Check: Takeover, Required: false, Status: Failed, Summary: "no takeover"},
		{Check: Hex, Required: true, Status: Skipped},
	}}
	if !rep.Healthy() || len(rep.Problems()) != 0 {
		t.Fatalf("problems: %+v", rep.Problems())
	}
	rep.Results = append(rep.Results, Result{Check: Capture, Required: true, Status: Failed, Summary: "no capture"})
	if rep.Healthy() || len(rep.Problems()) != 1 || rep.Problems()[0].Check != Capture {
		t.Fatalf("problems: %+v", rep.Problems())
	}
}

// The daemon runs no takeover probe: its live takeover text must survive a recheck, and a check
// that recovered must clear its old text.
func TestMergeKeepsFieldsOfChecksNotRun(t *testing.T) {
	prev := core.Health{Claude: "old claude", Hex: "old hex", Takeover: "live takeover text", Input: "old input", A11y: "old a11y", Browser: "live browser text"}
	rep := Report{Results: []Result{
		{Check: Claude, Required: true, Status: OK},
		{Check: Hex, Required: true, Status: Failed, Summary: "Hex isn't running", Fix: "Start Hex."},
		{Check: A11y, Status: Skipped, Summary: "not checked"},
		{Check: Capture, Required: true, Status: Failed, Summary: "no screencopy"},
	}}
	got := rep.Merge(prev)
	want := core.Health{Claude: "", Hex: "Hex isn't running. Start Hex.", Takeover: "live takeover text", Input: "old input", Capture: "no screencopy", A11y: "", Browser: "live browser text"}
	if got != want {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if got := rep.CoreHealth(); got.Takeover != "" || got.Hex != want.Hex {
		t.Fatalf("CoreHealth %+v", got)
	}
}

func TestMergeUpdatesBrowserWhenProbed(t *testing.T) {
	prev := core.Health{Browser: "Browser extension is not connected", Takeover: "live takeover text"}
	rep := Report{Results: []Result{{Check: Browser, Status: OK, Summary: "Browser extension connected"}}}
	got := rep.Merge(prev)
	if got.Browser != "" || got.Takeover != "live takeover text" {
		t.Fatalf("Merge %+v", got)
	}
	rep.Results[0] = Result{Check: Browser, Status: Failed, Summary: "Browser extension is not connected", Fix: "Install the extension."}
	if got := rep.Merge(prev); got.Browser != "Browser extension is not connected. Install the extension." {
		t.Fatalf("Merge browser failure %q", got.Browser)
	}
}

// A probe that waits for its deadline and then returns a success must not hide the timeout.
func TestCheckerLateOKDoesNotHideTimeout(t *testing.T) {
	late := Probe{Checks: []Check{Hex, A11y}, Run: func(ctx context.Context) []Result {
		<-ctx.Done()
		return []Result{
			{Check: Hex, Required: true, Status: OK, Summary: "fine"},
			{Check: A11y, Status: Skipped, Summary: "not checked"},
		}
	}}
	rep := (&Checker{Probes: []Probe{late}, PerProbe: 20 * time.Millisecond}).Run(context.Background())
	r, _ := rep.Result(Hex)
	if r.Status != Failed || !r.Required || !strings.Contains(r.Summary, "in time") {
		t.Fatalf("%+v", r)
	}
	if a, _ := rep.Result(A11y); a.Status != Skipped {
		t.Fatalf("a skip is not a success and stays a skip: %+v", a)
	}
	if rep.Healthy() {
		t.Fatal("late OK made the report healthy")
	}
}

func TestCheckerRequiredSkippedIsAFailure(t *testing.T) {
	p := Probe{Checks: []Check{Capture}, Run: func(context.Context) []Result {
		return []Result{{Check: Capture, Required: true, Status: Skipped, Summary: "not checked"}}
	}}
	rep := (&Checker{Probes: []Probe{p}}).Run(context.Background())
	r, _ := rep.Result(Capture)
	if r.Status != Failed || !r.Required || rep.Healthy() {
		t.Fatalf("%+v", r)
	}
}

func TestCheckerNilRunFailsEveryCoveredCheck(t *testing.T) {
	rep := (&Checker{Probes: []Probe{{Checks: []Check{Input, Capture}}}}).Run(context.Background())
	for _, c := range []Check{Input, Capture} {
		r, ok := rep.Result(c)
		if !ok || r.Status != Failed || !r.Required {
			t.Fatalf("%s: %+v", c, r)
		}
	}
	if rep.Healthy() {
		t.Fatal("a probe without Run must not read as healthy")
	}
}

func TestCheckerMissingBrowserResultStaysOptional(t *testing.T) {
	rep := (&Checker{Probes: []Probe{{Checks: []Check{Browser}}}}).Run(context.Background())
	r, ok := rep.Result(Browser)
	if !ok || r.Status != Failed || r.Required {
		t.Fatalf("browser: %+v (ok %v)", r, ok)
	}
	if !rep.Healthy() {
		t.Fatalf("optional browser failure became a required problem: %+v", rep.Problems())
	}
}

// A Result nobody filled in, or with a made-up status, is never a success.
func TestCheckerInvalidStatusIsAFailure(t *testing.T) {
	p := Probe{Checks: []Check{Claude, Hex, A11y, Browser}, Run: func(context.Context) []Result {
		return []Result{
			{Check: Claude, Summary: "looks fine"},                             // zero Status
			{Check: Hex, Required: false, Status: Status(99), Summary: "fine"}, // unknown Status
			{Check: A11y, Summary: "fine"},
			{Check: Browser, Summary: "fine"},
		}
	}}
	rep := (&Checker{Probes: []Probe{p}}).Run(context.Background())
	for _, c := range []Check{Claude, Hex} {
		r, _ := rep.Result(c)
		if r.Status != Failed || !r.Required || !strings.Contains(r.Summary, "invalid result") {
			t.Fatalf("%s: %+v", c, r)
		}
	}
	for _, c := range []Check{A11y, Browser} {
		if r, _ := rep.Result(c); r.Status != Failed || r.Required {
			t.Fatalf("an invalid optional %s result fails but stays optional: %+v", c, r)
		}
	}
	if len(rep.Problems()) != 2 {
		t.Fatalf("optional browser/accessibility failures became required problems: %+v", rep.Problems())
	}
	if Status(0) == OK {
		t.Fatal("the zero Status must not be OK")
	}
}
