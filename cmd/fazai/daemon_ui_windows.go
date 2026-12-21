//go:build windows

package main

import "github.com/nathabonfim59/fazai/internal/ui/winhud"

// newUI is the native Windows HUD: the layered capsule with its overlay guards. There is no
// GTK text entry, main window, settings page or history on Windows; `--headless` still runs
// without any UI.
func newUI(daemonOptions) uiPart { return winhud.New() }
