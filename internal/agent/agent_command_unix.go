//go:build !windows

package agent

// resolveAgentCommand keeps the Linux resolution: an absolute path (relative names made
// absolute) or a PATH lookup, with no leading arguments. env is unused: Linux resolution has
// always used the daemon's PATH.
func resolveAgentCommand(name, fallback string, env []string) ([]string, error) {
	p, err := resolveExecutable(name, fallback)
	if err != nil {
		return nil, err
	}
	return []string{p}, nil
}
