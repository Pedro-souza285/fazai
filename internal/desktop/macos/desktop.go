package macos

import (
	"os"
	"path/filepath"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/ax"
)

// Desktop is the macOS screen, windows and accessibility backends, sharing what they know.
type Desktop struct {
	Screen  *Screen
	Windows *Windows
	A11y    *ax.Backend
}

// NewDesktop returns the backends. It contacts nothing and asks for no permission: what is missing
// shows as an error of the call that needs it.
func NewDesktop() Desktop {
	sys := nativeDesktop{}
	session := func() error { return sys.session().err() }
	d := &desk{sys: sys, self: ownIdentity(sys)}
	w := &Windows{d: d, focus: ax.NewFocuser(session)}
	return Desktop{Screen: &Screen{d: d}, Windows: w, A11y: ax.New(ax.Config{Windows: w, Session: session})}
}

// ownIdentity is this process as the window list would show it.
func ownIdentity(sys system) ownID {
	pid := os.Getpid()
	a := sys.app(pid)
	own := ownID{pid: pid, path: a.path, bundle: a.bundle}
	if own.path == "" {
		if p, err := os.Executable(); err == nil {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				p = r
			}
			own.path = p
		}
	}
	return own
}

var _ desktop.A11y = (*ax.Backend)(nil)
