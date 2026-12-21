// Package health runs fazai's setup checks: Claude Code, Hex, takeover, compositor input and
// capture protocols (the interactive desktop on Windows), the accessibility bus (UI Automation on
// Windows) and the optional browser extension. The checks are shared by `fazai doctor` and by the
// daemon's Recheck. They never change anything: no model calls, no recording, no virtual input,
// no kept screenshots, and no credentials in their output.
package health

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
)

// Check names one thing that must work.
type Check string

const (
	Claude   Check = "claude"
	Hex      Check = "hex"
	Takeover Check = "takeover"
	Input    Check = "input"
	Capture  Check = "capture"
	A11y     Check = "a11y"
	Browser  Check = "browser"
)

// order is how reports list checks.
var order = []Check{Claude, Hex, Takeover, Input, Capture, A11y, Browser}

// Title is the check's name in plain words.
func (c Check) Title() string {
	switch c {
	case Claude:
		return "Claude Code"
	case Hex:
		return "Hex"
	case Takeover:
		return "Takeover detection"
	case Input:
		return "Virtual input"
	case Capture:
		return "Screen capture"
	case A11y:
		return platformA11yTitle
	case Browser:
		return "Browser extension"
	}
	return string(c)
}

// Status is the outcome of one check.
type Status int

const (
	// The zero value is deliberately none of the real outcomes: a Result nobody filled in must
	// never read as working. The Checker turns it into a failure.
	invalidStatus Status = iota
	OK                   // working
	Failed               // not working
	Skipped              // not checked (no probe, or not available in this build)
)

func (s Status) String() string {
	switch s {
	case OK:
		return "ok"
	case Failed:
		return "fail"
	case Skipped:
		return "skipped"
	}
	return "invalid"
}

// Result is the outcome of one check. Text fields are single-line, sanitized and length-capped by
// the Checker.
type Result struct {
	Check Check
	// Label overrides Check.Title for display (doctor) when the Claude check slot represents a
	// different selected agent CLI (for example "Codex CLI" or "OpenCode").
	Label    string
	Required bool // a failure stops fazai from working, as opposed to an optional feature
	Status   Status
	Summary  string // what is wrong (Failed) or what was found (OK / Skipped); sentence case
	Fix      string // what the user can do about it; empty when nothing
	Detail   string // sanitized diagnostic from the underlying error; empty when none
}

// Title is the label shown for the check in reports and doctor.
func (r Result) Title() string {
	if r.Label != "" {
		return clean(r.Label)
	}
	return r.Check.Title()
}

// Text is the short message for the HUD and the Setup page: what is wrong, then how to fix it.
// It is "" unless the check failed.
func (r Result) Text() string {
	if r.Status != Failed {
		return ""
	}
	if r.Fix == "" {
		return r.Summary
	}
	return r.Summary + ". " + r.Fix
}

// Report is the outcome of one run, in the canonical check order.
type Report struct {
	Results []Result
}

// Result returns the outcome of c; ok is false when no probe covered it.
func (r Report) Result(c Check) (Result, bool) {
	for _, res := range r.Results {
		if res.Check == c {
			return res, true
		}
	}
	return Result{}, false
}

// Problems are the failed checks that must be fixed for fazai to work.
func (r Report) Problems() []Result {
	var out []Result
	for _, res := range r.Results {
		if res.Status == Failed && res.Required {
			out = append(out, res)
		}
	}
	return out
}

// Healthy reports whether no required check failed.
func (r Report) Healthy() bool { return len(r.Problems()) == 0 }

// Merge returns prev with the fields of every check this report covers replaced: "" when it is
// working, or skipped, and the problem text when it failed. Fields of checks that were not run keep
// their value, so the daemon keeps its live takeover text when it runs no takeover probe.
func (r Report) Merge(prev core.Health) core.Health {
	h := prev
	for _, res := range r.Results {
		text := res.Text()
		switch res.Check {
		case Claude:
			h.Claude = text
		case Hex:
			h.Hex = text
		case Takeover:
			h.Takeover = text
		case Input:
			h.Input = text
		case Capture:
			h.Capture = text
		case A11y:
			h.A11y = text
		case Browser:
			h.Browser = text
		}
	}
	return h
}

// CoreHealth is Merge onto an empty Health.
func (r Report) CoreHealth() core.Health { return r.Merge(core.Health{}) }

// Probe runs one or more checks. Checks lists every check Run reports, so the Checker can fail
// the ones Run leaves out. Run must watch its context: the Checker waits for it to return, so a
// probe owns the cleanup of everything it started (child processes, connections, goroutines) and
// does it before returning.
type Probe struct {
	Checks []Check
	Run    func(ctx context.Context) []Result
}

// Checker runs a fixed set of probes concurrently, each under its own deadline.
type Checker struct {
	Probes []Probe
	// PerProbe bounds each probe's context; default 5 s.
	PerProbe time.Duration
	// Total bounds every probe's context together; default 8 s.
	Total time.Duration
}

const (
	defaultPerProbe = 5 * time.Second
	defaultTotal    = 8 * time.Second
	// maxText caps every text field; sanitization collapses whitespace first.
	maxText = 400
)

// Run executes every probe and returns once all of them returned. Cancelling ctx, or running out
// of PerProbe or Total, cancels the probes' contexts; each production probe then returns promptly
// after reaping what it started, so Run never leaves work behind.
func (c *Checker) Run(ctx context.Context) Report {
	per, total := c.PerProbe, c.Total
	if per <= 0 {
		per = defaultPerProbe
	}
	if total <= 0 {
		total = defaultTotal
	}
	ctx, cancel := context.WithTimeout(ctx, total)
	defer cancel()

	results := make([][]Result, len(c.Probes)) // one slot per probe: no shared writes
	var wg sync.WaitGroup
	for i, p := range c.Probes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, per)
			defer cancel()
			var rs []Result
			if p.Run != nil { // a probe without a Run reports nothing, which complete turns into failures
				rs = p.Run(pctx)
			}
			// A success that arrives after the probe's deadline (or cancellation) is not trusted:
			// it may have been read before time ran out, and a late OK must not hide the timeout.
			if pctx.Err() != nil {
				rs = lateFailures(rs)
			}
			results[i] = complete(p, rs)
		}()
	}
	wg.Wait()
	var all []Result
	for _, rs := range results {
		all = append(all, rs...)
	}
	return Report{Results: finish(all)}
}

// lateFailures turns every OK result into a failure; failures and skips stay as reported.
func lateFailures(rs []Result) []Result {
	out := make([]Result, len(rs))
	for i, r := range rs {
		if r.Status == OK {
			r = Result{Check: r.Check, Label: r.Label, Required: r.Required, Status: Failed,
				Summary: r.Title() + ": the check didn't finish in time"}
		}
		out[i] = r
	}
	return out
}

// complete adds a failure for every check p covers that rs left out, so a probe can't make a
// problem disappear by returning nothing.
func complete(p Probe, rs []Result) []Result {
	have := map[Check]bool{}
	for _, r := range rs {
		have[r.Check] = true
	}
	for _, c := range p.Checks {
		if !have[c] {
			rs = append(rs, failAll(Probe{Checks: []Check{c}}, "the check returned no result", "")...)
		}
	}
	return rs
}

func failAll(p Probe, summary, fix string) []Result {
	rs := make([]Result, 0, len(p.Checks))
	for _, c := range p.Checks {
		rs = append(rs, Result{Check: c, Required: requiredByDefault(c), Status: Failed, Summary: c.Title() + ": " + summary, Fix: fix})
	}
	return rs
}

func requiredByDefault(c Check) bool { return c != A11y && c != Browser }

// finish sanitizes, de-duplicates (the first result per check wins) and orders results.
func finish(in []Result) []Result {
	seen := map[Check]bool{}
	var out []Result
	for _, r := range in {
		if seen[r.Check] {
			continue
		}
		seen[r.Check] = true
		if r.Status == Skipped && r.Required {
			// A check fazai needs can't be waved through by not running it.
			r = Result{Check: r.Check, Label: r.Label, Required: true, Status: Failed,
				Summary: r.Title() + ": a required check was skipped"}
		}
		if r.Status != OK && r.Status != Failed && r.Status != Skipped {
			r = Result{Check: r.Check, Label: r.Label, Required: requiredByDefault(r.Check), Status: Failed,
				Summary: r.Title() + ": the check returned an invalid result"}
		}
		r.Label = clean(r.Label)
		r.Summary = clean(r.Summary)
		r.Fix = clean(r.Fix)
		r.Detail = clean(r.Detail)
		out = append(out, r)
	}
	rank := map[Check]int{}
	for i, c := range order {
		rank[c] = i + 1
	}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Check] < rank[out[j].Check] })
	return out
}

// clean makes s one line without credentials or blobs and no longer than maxText runes.
func clean(s string) string {
	s = agent.SanitizeDiag(s)
	if r := []rune(s); len(r) > maxText {
		s = string(r[:maxText-1]) + "…"
	}
	return strings.TrimSpace(s)
}
