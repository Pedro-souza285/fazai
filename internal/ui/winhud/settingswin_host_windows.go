//go:build windows

package winhud

import (
	"log/slog"

	"github.com/nathabonfim59/fazai/internal/core"
)

// The HUD thread's side of the settings window: the overlay owns its visibility, as it does
// for every fazai surface, so no capture shows it and no injected input reaches it.

// settingsHost connects the settings thread to the HUD. Every func only posts or reads.
func (h *HUD) settingsHost() settingsHost {
	post := func(what string, fn func()) {
		if err := h.q.post(fn); err != nil {
			slog.Debug("winhud: settings window", "change", what, "err", err)
		}
	}
	return settingsHost{
		present: func(hwnd uintptr) { post("show", func() { h.presentSettings(hwnd) }) },
		dismiss: func() { post("close", h.dismissSettings) },
		guarded: func() bool { return h.ov == nil || h.ov.pointerHeld() },
		// The HUD edge and the overlay follow a save at once, as on Linux.
		applied: func(s core.Settings) {
			post("apply", func() {
				if h.loop != nil {
					h.loop.applySettings(s)
					h.loop.dirty = true
				}
			})
		},
	}
}

// presentSettings registers the window before its first show and brings it up, or forward.
// UI thread.
func (h *HUD) presentSettings(hwnd uintptr) {
	if h.prefsRef == nil || h.prefsHWND != hwnd {
		ref, err := h.ov.register(roleWindow, settingsSurface{hwnd})
		if err != nil {
			slog.Warn("winhud: guard the settings window", "err", err)
			return
		}
		h.prefsRef, h.prefsHWND = ref, hwnd
	}
	if err := h.prefsRef.setIntended(true); err != nil {
		slog.Warn("winhud: show the settings window", "err", err)
		return
	}
	h.prefs.post("activate", h.prefs.activate)
}

// dismissSettings hides the window; its drafts stay for the next open. UI thread.
func (h *HUD) dismissSettings() {
	if h.prefsRef == nil {
		return
	}
	if err := h.prefsRef.setIntended(false); err != nil {
		slog.Warn("winhud: close the settings window", "err", err)
	}
}

func (h *HUD) releaseSettings() {
	if h.prefsRef != nil {
		if err := h.prefsRef.unregister(); err != nil {
			slog.Debug("winhud: release the settings window", "err", err)
		}
		h.prefsRef = nil
	}
}
