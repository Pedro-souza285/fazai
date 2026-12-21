package health

import (
	"errors"
	"strings"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// lookupAgent finds an agent CLI the way tools.RunProcess will start it: an absolute .exe, or the
// node.exe and script an npm .cmd shim names, looked up in the PATH of env (the environment the
// check runs it with). The shim is read, never run, so no argument passes through cmd.exe.
func lookupAgent(name string, env []string) (agentProgram, error) {
	ac, err := winsys.ResolveAgent(name, env)
	if err != nil {
		return agentProgram{}, err
	}
	return agentProgram{exe: ac.Path, pre: ac.Args}, nil
}

// lookupCodex is the Codex runtime resolver, so the check starts exactly what sessions start.
func lookupCodex(name string, env []string) (agentProgram, error) {
	argv, err := agent.ResolveCodexCommand(name, env)
	if err != nil {
		return agentProgram{}, err
	}
	if len(argv) == 0 || argv[0] == "" {
		return agentProgram{}, errors.New("resolve codex: empty command")
	}
	return agentProgram{exe: argv[0], pre: append([]string(nil), argv[1:]...)}, nil
}

// userHomeVar names the variable CLIs take the user's home folder from: Node's os.homedir and
// Go's os.UserHomeDir read USERPROFILE on Windows.
const userHomeVar = "USERPROFILE"

// openCodePlatformEnv moves the Windows profile folders into the private tree too: OpenCode's
// home-derived defaults follow USERPROFILE, and APPDATA, LOCALAPPDATA, TEMP and TMP would
// otherwise let it write logs, caches or state into the user's profile.
func openCodePlatformEnv(env []string, dirs map[string]string) []string {
	env = setEnv(env, "USERPROFILE", dirs["home"])
	env = setEnv(env, "APPDATA", dirs["configHome"])
	env = setEnv(env, "LOCALAPPDATA", dirs["dataHome"])
	env = setEnv(env, "TEMP", dirs["tmp"])
	return setEnv(env, "TMP", dirs["tmp"])
}

// envLastWins is true on Windows: of keys equal but for case, the child sees the last one.
const envLastWins = true

// envKeyEqual compares environment keys as Windows does: ignoring case. A per-drive entry such as
// "=C:=C:\" has an empty key before its first '=' and never matches a named variable.
func envKeyEqual(a, b string) bool { return a != "" && strings.EqualFold(a, b) }

// unsupportedLauncher reports a .cmd launcher that isn't an npm cmd-shim fazai can run without
// cmd.exe.
func unsupportedLauncher(err error) bool { return errors.Is(err, winsys.ErrUnsupportedShim) }
