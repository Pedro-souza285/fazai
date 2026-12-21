//go:build !windows

package agent

// setProfileDirs points the platform's own profile variables at private directories. Linux
// CLIs read HOME, XDG_* and TMPDIR, which callers already override, so there is nothing more.
func (e envSet) setProfileDirs(home, roaming, local, tmp string) {}
