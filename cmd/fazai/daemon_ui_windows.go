//go:build windows

package main

// The GTK UI is Linux-only. Until the native layered-window HUD exists the Windows daemon
// runs headless: events go to the log and fazai is driven with `fazai ctl`. This is an
// interim constructor; the native HUD replaces it before Windows ships.
func newUI(daemonOptions) uiPart { return &headlessUI{} }
