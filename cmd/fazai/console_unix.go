//go:build !windows

package main

// releaseConsole does nothing: only Windows opens a console window for a program started from the
// desktop.
func releaseConsole(daemonOptions) error { return nil }
