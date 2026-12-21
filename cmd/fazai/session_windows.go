//go:build windows

package main

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// checkSession fails fast in session 0, where Windows services run without a desktop: there is
// nothing to see or click there, and a service would act for whoever signed in. The daemon belongs
// to the signed-in user's own session (a Startup shortcut or a logon task). The environment plays
// no part on Windows; the argument keeps the signature shared with Linux.
func checkSession(opts daemonOptions, _ func(string) string) error {
	return checkSessionID(opts, currentSessionID)
}

// currentSessionID is the Remote Desktop Services session this process runs in.
func currentSessionID() (uint32, error) {
	var id uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &id); err != nil {
		return 0, err
	}
	return id, nil
}

// checkSessionID is checkSession with the session lookup injected for tests. A lookup failure
// refuses to start: fazai can't tell a service session from the user's, so it doesn't guess.
func checkSessionID(opts daemonOptions, session func() (uint32, error)) error {
	if opts.Demo {
		return nil
	}
	id, err := session()
	if err != nil {
		return fmt.Errorf("can't tell which Windows session fazai runs in; start it from your own signed-in session: %w", err)
	}
	if id == 0 {
		return errors.New("fazai is running in session 0 (a service) without a desktop; start it from your own signed-in Windows session")
	}
	return nil
}
