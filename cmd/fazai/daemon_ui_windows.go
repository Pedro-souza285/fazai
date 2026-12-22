//go:build windows

package main

import "github.com/nathabonfim59/fazai/internal/ui/winhud"

// newUI is the native Windows HUD: the layered capsule with its overlay guards, the tray icon
// and the settings window. There is no GTK text entry, main window or history on Windows;
// `--headless` still runs without any UI.
func newUI(daemonOptions) uiPart { return winhud.New() }
