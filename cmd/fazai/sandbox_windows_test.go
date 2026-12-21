//go:build windows

package main

import (
	"fmt"
	"os"
)

// testNoProfile is a relative, so never valid, profile folder.
const testNoProfile = "fazai-test-no-profile"

// No test of this package may reach the user's real profile. On Windows the settings and history
// store, Hex discovery and agent state use %APPDATA% and %LOCALAPPDATA% when no XDG variable is
// set, and an unset variable may make a consumer fall back to the shell's known folder, which is
// the real profile. So both are set to a relative sentinel before any test runs: every consumer
// refuses a non-absolute profile folder, a test that forgets its own XDG_CONFIG_HOME or
// XDG_STATE_HOME fails closed instead of reading or writing real files, and nothing is created on
// disk. Tests that need a profile set an absolute one with t.Setenv.
func init() {
	for _, k := range []string{"APPDATA", "LOCALAPPDATA"} {
		if err := os.Setenv(k, testNoProfile); err != nil {
			fmt.Fprintf(os.Stderr, "fazai tests: can't neutralize %s: %v\n", k, err)
			os.Exit(2)
		}
	}
}
