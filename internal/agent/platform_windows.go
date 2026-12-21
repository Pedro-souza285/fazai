package agent

import "strings"

// platformEnvAllow lists the Windows variables the agent CLIs need where POSIX has HOME and the
// XDG directories: the system root (much of Win32 fails without SystemRoot), the profile
// folders and the temp directories. ComSpec is left out on purpose: the agents run no shell,
// and an inherited ComSpec could name any program.
var platformEnvAllow = []string{
	"PATHEXT", "SystemRoot", "SystemDrive", "windir", "OS",
	"USERPROFILE", "USERNAME", "USERDOMAIN", "HOMEDRIVE", "HOMEPATH",
	"APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
	"CommonProgramFiles", "CommonProgramFiles(x86)", "CommonProgramW6432",
	"TEMP", "TMP", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
}

// envFold maps a variable name to the form Windows compares: names are case-insensitive, so
// "Path" and "PATH" are one variable and the last of them wins, as in os/exec.
func envFold(k string) string { return strings.ToUpper(k) }

// newWorkDir creates Claude's empty working directory as a private, ACL-protected tree under
// the user's local application data, and returns how to remove it.
func newWorkDir(env []string) (string, func() error, error) {
	d, err := newPrivateDir(env, "fazai-claude-")
	if err != nil {
		return "", nil, err
	}
	return d.root, d.remove, nil
}
