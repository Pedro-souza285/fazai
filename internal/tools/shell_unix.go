//go:build !windows

package tools

// defaultPath is the PATH a command gets when the daemon's environment has none.
const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// fallbackPath returns defaultPath; Windows computes its own from the system directories.
func fallbackPath() string { return defaultPath }

// shellName is how run_command's description names the shell.
const shellName = "/bin/sh -c"

// commandScope is how run_command's description says what a timeout ends.
const commandScope = "it runs in the user's home directory and is killed, with the processes it started in its process group, after timeout_seconds " +
	"(default 30, at most 300); background jobs in that same process group do not outlive it."

// shellArgv runs an approved command line through the POSIX shell.
func shellArgv(cmdline string) ([]string, error) { return []string{"/bin/sh", "-c", cmdline}, nil }

// checkShellLine has nothing to add on POSIX: sh -c runs any valid text without NUL bytes.
func checkShellLine(string) error { return nil }

// envKey is the identity of an environment variable name: POSIX names are case-sensitive.
func envKey(k string) string { return k }

// dedupEnv keeps env as it is: POSIX duplicates are passed on, as they always were.
func dedupEnv(env []string) []string { return env }

// platformEnvAllow adds nothing to envAllow on POSIX.
var platformEnvAllow []string
