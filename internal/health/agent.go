package health

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// CaptureExecFunc runs a program and returns its bounded stdout and stderr. A non-zero exit is an
// *ExitStatusError but both streams are still returned; truncated or incomplete output is
// ErrOutputIncomplete. Like ExecFunc it must return only after the program and everything it
// started are reaped. Stderr is captured because `codex login status` writes its answer there;
// callers must never echo either stream into a Result.
type CaptureExecFunc func(ctx context.Context, exe string, args, env []string, dir string) (stdout, stderr []byte, err error)

// AgentProbe checks the selected agent CLI (Settings.Agent). Empty and claude use the existing
// ClaudeProbe, codex and opencode use their own checks. Every kind reports the Claude check ID so
// the daemon's core.Health.Claude field and the Setup page don't need a per-kind contract; the
// Result Label names the selected CLI for doctor.
func AgentProbe(kind core.AgentKind) Probe {
	switch agent.NormalizeKind(kind) {
	case core.AgentClaude:
		return ClaudeProbe(ClaudeOptions{})
	case core.AgentCodex:
		return CodexProbe(CodexOptions{})
	case core.AgentOpenCode:
		return OpenCodeProbe(OpenCodeOptions{})
	default:
		return unknownAgentProbe(kind)
	}
}

func unknownAgentProbe(kind core.AgentKind) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(context.Context) []Result {
		return []Result{{
			Check: Claude, Label: "Agent", Required: true, Status: Failed,
			Summary: "Unknown agent",
			Fix:     "Choose claude, codex or opencode in settings.",
			Detail:  clean(string(kind)),
		}}
	}}
}

func agentResult(label string, status Status, summary, fix, detail string) Result {
	return Result{Check: Claude, Label: label, Required: true, Status: status, Summary: summary, Fix: fix, Detail: detail}
}

// runCapture is the bounded process runner for agent health checks. It uses the shared reviewed
// runner (tools.RunProcess) with its own process group, cancel kill and reap, bounded output on
// both streams, and exactly the given environment and working directory.
func runCapture(ctx context.Context, exe string, args, env []string, dir string) (stdout, stderr []byte, err error) {
	res, err := tools.RunProcess(ctx, tools.Cmd{
		Argv: append([]string{exe}, args...), Dir: dir, Env: env,
		MaxOutput: maxCapture, ReapGroup: true,
	})
	if err != nil {
		return res.Stdout, res.Stderr, err
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 || res.StderrDropped > 0 {
		return res.Stdout, res.Stderr, ErrOutputIncomplete
	}
	if res.ExitCode != 0 {
		return res.Stdout, res.Stderr, &ExitStatusError{Code: res.ExitCode}
	}
	return res.Stdout, res.Stderr, nil
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix)
		}
	}
	return ""
}

// setEnv replaces key in a sorted KEY=VALUE slice and appends it in sorted order.
func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, prefix+value)
	sort.Strings(out)
	return out
}

var versionRE = regexp.MustCompile(`^v?(\d+(?:\.\d+)+(?:[-+][0-9A-Za-z.-]+)?)$`)

// parseVersion extracts the version token from a short `--version` answer. Only the matched
// version, made of digits, dots and identifier punctuation, is ever returned; the rest is
// discarded.
func parseVersion(out []byte) (string, bool) {
	line := strings.TrimSpace(string(out))
	if line == "" {
		return "", false
	}
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if strings.IndexFunc(line, func(r rune) bool {
		return r == '\x1b' || (r < 0x20 && r != '\t')
	}) >= 0 {
		return "", false
	}
	for _, field := range strings.Fields(line) {
		m := versionRE.FindStringSubmatch(field)
		if m != nil && len(m[1]) <= 40 {
			return m[1], true
		}
	}
	return "", false
}

// parseStableVersion parses a clean three-component release version (major.minor.patch).
// Prerelease/build suffixes, missing components and extra components are rejected.
func parseStableVersion(v string) ([3]int, bool) {
	var got [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return got, false
	}
	for i, part := range parts {
		if part == "" {
			return got, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return got, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return got, false
		}
		got[i] = n
	}
	return got, true
}

// versionAtLeast reports whether v is a clean stable three-component release at least want.
func versionAtLeast(v string, want [3]int) bool {
	got, ok := parseStableVersion(v)
	if !ok {
		return false
	}
	for i := 0; i < 3; i++ {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}

type versionParser func(stdout, stderr []byte) (string, bool)

func parseVersionOutput(stdout, stderr []byte) (string, bool) {
	v, ok := parseVersion(stdout)
	if ok {
		return v, true
	}
	return parseVersion(stderr)
}

// readVersion runs `<app> --version` with the same sanitized environment and private directory as
// the login check. A failure returns a finished Result.
func readVersion(ctx context.Context, label, app, exe string, run CaptureExecFunc, env []string, dir string) (string, *Result) {
	return readVersionParsed(ctx, label, app, exe, run, env, dir, parseVersionOutput)
}

// readVersionParsed is readVersion with a CLI-specific parser, so a backend can reject ambiguous
// version tokens without changing the shared capture, timeout and exit-status handling.
func readVersionParsed(ctx context.Context, label, app, exe string, run CaptureExecFunc, env []string, dir string, parse versionParser) (string, *Result) {
	fail := func(summary, fix, detail string) *Result {
		r := agentResult(label, Failed, summary, fix, detail)
		return &r
	}
	stdout, stderr, runErr := run(ctx, exe, []string{"--version"}, env, dir)
	var killErr *tools.GroupKillError
	if errors.As(runErr, &killErr) {
		return "", fail("Couldn't stop the "+label+" check", "Run "+app+" --version in a terminal to see what it is waiting for.", killErr.Error())
	}
	if ctx.Err() != nil {
		return "", fail(label+" didn't answer in time", "Run "+app+" --version in a terminal to see what it is waiting for.", ctx.Err().Error())
	}
	if errors.Is(runErr, ErrOutputIncomplete) {
		return "", fail("Can't confirm the "+label+" version", "Run "+app+" --version in a terminal to see its answer.", "its answer was incomplete")
	}
	var exit *ExitStatusError
	if runErr != nil {
		detail := "could not run"
		if errors.As(runErr, &exit) {
			detail = exit.Error()
		}
		return "", fail(label+" gave an unexpected answer to --version", "Update "+label+", then run "+app+" --version in a terminal.", detail)
	}
	v, ok := parse(stdout, stderr)
	if !ok {
		return "", fail(label+" gave an unexpected answer to --version", "Update "+label+", then run "+app+" --version in a terminal.", "unreadable answer")
	}
	return v, nil
}

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// privateDirCandidates lists the memory-backed roots to try: the user's absolute
// XDG_RUNTIME_DIR from env, then /dev/shm. There is no on-disk fallback: if none verifies,
// preparePrivateDir fails closed so CLI artifacts never leave memory.
func privateDirCandidates(env []string) []string {
	var candidates []string
	if rt := envValue(env, "XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		candidates = append(candidates, rt)
	}
	candidates = append(candidates, "/dev/shm")
	return candidates
}

// verifyMemoryDir checks that path is a real directory (not a symlink) on tmpfs or ramfs, and
// that a shared-writable base is sticky (as /dev/shm is) so another user cannot remove our root.
func verifyMemoryDir(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("not an absolute path")
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("is a symlink")
	}
	if !st.IsDir() {
		return errors.New("not a directory")
	}
	if perm := st.Mode().Perm(); perm&0o022 != 0 && st.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("shared writable directory without sticky bit (mode %04o)", perm)
	}
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(path, &sfs); err != nil {
		return fmt.Errorf("stat filesystem: %w", err)
	}
	switch uint64(sfs.Type) {
	case tmpfsMagic, ramfsMagic:
		return nil
	default:
		return fmt.Errorf("filesystem type %#x is not tmpfs or ramfs", uint64(sfs.Type))
	}
}

// verifyPrivateRoot checks the root created beneath a verified memory base: a real 0700
// directory owned by this process on tmpfs or ramfs.
func verifyPrivateRoot(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return errors.New("not a directory")
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("mode %04o, want 0700", perm)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return verifyMemoryDir(path)
}

// preparePrivateDirIn tries each candidate base and creates a verified 0700 temp root beneath the
// first usable memory filesystem. It is the narrow seam for testing absent/unsafe bases.
func preparePrivateDirIn(candidates []string) (string, error) {
	var reasons []string
	for _, candidate := range candidates {
		base := filepath.Clean(candidate)
		if base == "." || base == "" || !filepath.IsAbs(base) {
			reasons = append(reasons, fmt.Sprintf("%q: not an absolute path", candidate))
			continue
		}
		if err := verifyMemoryDir(base); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		dir, err := os.MkdirTemp(base, "fazai-health-")
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			reasons = append(reasons, fmt.Sprintf("%s: chmod private directory: %v", base, err))
			continue
		}
		if err := verifyPrivateRoot(dir); err != nil {
			_ = os.RemoveAll(dir)
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		return dir, nil
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no candidate directories")
	}
	return "", fmt.Errorf("health: no verified tmpfs/ramfs directory for private state (%s)", strings.Join(reasons, "; "))
}

func preparePrivateDir(env []string, mk func(dir, pattern string) (string, error)) (string, error) {
	var (
		dir string
		err error
	)
	if mk != nil {
		// Injected fixtures may live on disk (t.TempDir); keep the narrow test seam but still
		// normalize permissions/path.
		dir, err = mk("", "fazai-health-")
	} else {
		dir, err = preparePrivateDirIn(privateDirCandidates(env))
	}
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		_ = os.RemoveAll(abs)
		return "", err
	}
	return abs, nil
}

func resolveExecutable(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty executable path")
	}
	return filepath.Abs(path)
}

func removePrivateDir(dir string) {
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func permissionDenied(err error) bool { return errors.Is(err, fs.ErrPermission) }

// sanitizedNonClaudeEnv applies the shared allowlist and then drops Claude-only credential
// variables (the subscription OAuth token and config dir) so Codex/OpenCode health commands
// never inherit another CLI's secret.
func sanitizedNonClaudeEnv(base []string) []string {
	env := agent.SanitizedEnv(base)
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "CLAUDE_CODE_OAUTH_TOKEN" || k == "CLAUDE_CONFIG_DIR" {
			continue
		}
		out = append(out, kv)
	}
	return out
}
