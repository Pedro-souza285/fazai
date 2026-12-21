//go:build !windows

package tools

import (
	"strings"
	"testing"
)

// POSIX names are case-sensitive and duplicates are passed on in order, exactly as before the
// Windows port: only Windows folds and deduplicates.
func TestSanitizeEnvPOSIXKeepsDuplicatesAndCase(t *testing.T) {
	got := sanitizeEnv([]string{"PATH=/a", "HOME=/h", "PATH=/b", "Path=/c", "home=/x", "LC_ALL=C", "lc_all=c"})
	if strings.Join(got, ",") != "PATH=/a,HOME=/h,PATH=/b,LC_ALL=C" {
		t.Fatalf("env %q", got)
	}
	// "Path" is not PATH here: the fallback is still added.
	got = sanitizeEnv([]string{"Path=/c"})
	if strings.Join(got, ",") != "PATH="+defaultPath {
		t.Fatalf("env %q", got)
	}
}

func TestShellArgvPOSIX(t *testing.T) {
	line := `echo "a b" | tr a b; exit 3`
	argv, err := shellArgv(line)
	if err != nil || strings.Join(argv, "\x00") != strings.Join([]string{"/bin/sh", "-c", line}, "\x00") {
		t.Fatalf("argv %q, %v", argv, err)
	}
	if err := checkShellLine("a\nb\r\nc"); err != nil {
		t.Fatalf("a multi-line script was refused: %v", err)
	}
}

// The Linux description is unchanged by the port.
func TestRunCommandDescriptionPOSIX(t *testing.T) {
	want := "Run a shell command with /bin/sh -c and return its exit code, stdout and stderr (each truncated past 32 KiB). " +
		"The user is always asked to approve the exact command first. Use it only when no other tool can do the job; " +
		"it runs in the user's home directory and is killed, with the processes it started in its process group, after timeout_seconds " +
		"(default 30, at most 300); background jobs in that same process group do not outlive it. To open an app or URL use launch_app or open_url instead."
	if d := runCommandDef().desc; d != want {
		t.Fatalf("description\n got %q\nwant %q", d, want)
	}
}
