package winhud

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

const (
	// menuCloseWait bounds how long a guard waits for the tray menu to leave the screen.
	menuCloseWait = time.Second
	// menuClosePoll is how often it looks.
	menuClosePoll = 10 * time.Millisecond

	// The icon is retried after trayRetryFirst, doubling up to trayRetryMax, at most
	// trayRetries times in a row. A restarted taskbar announces itself and starts over.
	trayRetryFirst = time.Second
	trayRetryMax   = time.Minute
	trayRetries    = 8
)

var errMenuOpen = errors.New("winhud: the tray menu did not close")

// What the taskbar reports of the icon (NOTIFYICON_VERSION_4), in the callback's event word.
const (
	ninSelect     = 0x0400 // a left click
	ninKeySelect  = 0x0401 // Space or Enter
	wmContextMenu = 0x007B // a right click, Shift+F10 or the menu key
)

// trayActivates reports the taskbar events that open the menu.
func trayActivates(event uint16) bool {
	return event == ninSelect || event == ninKeySelect || event == wmContextMenu
}

// menuScan is what a look for fazai's popup menu windows found.
type menuScan uint8

const (
	menuUnknown menuScan = iota // the look could not finish: look again
	menuGone
	menuShown
)

// trayPlatform is what the shell needs of Windows. wake, inputClock and scanMenus work from any
// goroutine and never block; the rest runs on the tray thread, where a call to Explorer may take
// seconds.
type trayPlatform interface {
	// wake runs work on the tray thread, also while a menu is open, and then settle once no
	// menu is. Before the thread's window exists it does nothing: the first settle covers it.
	wake() error
	inputClock() uint64
	// scanMenus looks for a popup menu of fazai's on screen.
	scanMenus() menuScan

	// addIcon puts the icon in the notification area. After an error it may still be there, as
	// after one from modifyIcon: the shell removes it.
	addIcon(s tray.Snapshot) error
	modifyIcon(s tray.Snapshot) error
	removeIcon() error
	// trackMenu shows items at a screen position until one is chosen or the menu ends, and
	// returns the chosen item's id, 0 for none. Only its own result is a choice. While the menu
	// is up it runs work regularly, so a cancel that came before the menu's loop began, or
	// whose wake was lost, still ends it.
	trackMenu(items []tray.Item, x, y int) (uint32, error)
	// endMenu closes the menu trackMenu is showing.
	endMenu() error
	// setTimer calls retry once after d.
	setTimer(d time.Duration) error
}

// trayChoices is the menu model (trayModel) as the shell drives it.
type trayChoices interface {
	snapshot() tray.Snapshot
	open() (trayMenu, bool)
	choose(menu trayMenu, id uint32) bool
	dismiss()
	stop()
}

var _ trayChoices = (*trayModel)(nil)

// refusalNotice makes the model's refusal callback: it shows why Yolo mode was refused as a
// notice in the HUD, which the guards keep out of captures. An error the copy has no words for
// shows nothing. The notice names no conversation or turn, so it shows in whichever is current;
// the Yolo marker is untouched, following only the settings. Any goroutine; once the HUD
// stops, the queue refuses it.
func refusalNotice(post func(func()) error, apply func(core.Event)) func(error) {
	return func(err error) {
		msg := copybook.YoloRefusal(err)
		if msg == "" {
			return
		}
		if perr := post(func() { apply(core.Event{Kind: core.EvNotice, Text: msg}) }); perr != nil {
			slog.Debug("winhud: show a refused Yolo change", "err", perr)
		}
	}
}

// transientMenu is the tray menu as the overlay's guards see it: a fazai surface they must take
// off the screen before a capture or a pointer action, but on another thread.
type transientMenu interface {
	// hold refuses new menus while on and starts closing an open one. It never blocks.
	hold(k guardKind, on bool)
	// awaitClosed returns nil once no menu is on screen. It blocks, bounded: call it off the UI
	// thread, with the hold in place.
	awaitClosed() error
}

// trayShell is the notification area icon and its menu, apart from Windows itself. It lives on
// its own thread, because a popup menu runs a modal loop and Explorer may answer slowly: the
// HUD thread only records what changed and wakes it.
//
// Nothing that arrives in a message can act: the taskbar's callback, which any program may
// forge, at most opens the menu, and a choice is only ever trackMenu's own result, which the
// model checks again.
type trayShell struct {
	plat      trayPlatform
	model     trayChoices
	closeWait time.Duration

	mu      sync.Mutex
	held    [guardKinds]bool
	since   uint64 // a callback stamped at or before this predates the last guard edge
	up      bool   // a menu is open or about to be
	cancel  bool   // that menu must close, and its result is void
	pending bool   // the user asked for the menu, at x, y
	x, y    int
	dirty   bool // the icon must be redrawn
	closing bool
	// menus counts the menus shown and cleared is the count when none was last seen on screen:
	// only a menu shown since needs looking for.
	menus, cleared uint64

	// Tray-thread state.
	added    bool // the icon is there: it was added and nothing has failed or restarted since
	leftover bool // a failed icon could not be removed: it may still be there
	tries    int  // failures in a row
}

var _ transientMenu = (*trayShell)(nil)

func newTrayShell(plat trayPlatform, model trayChoices) *trayShell {
	return &trayShell{plat: plat, model: model, closeWait: menuCloseWait, dirty: true}
}

// refresh redraws the icon after the model's snapshot changed, and closes a menu showing the
// old one. Any goroutine.
func (s *trayShell) refresh() {
	s.mu.Lock()
	s.dirty = true
	s.cancel = s.up
	s.mu.Unlock()
	s.poke("refresh")
}

// hold implements transientMenu. Each edge also drops a menu asked for before it.
func (s *trayShell) hold(k guardKind, on bool) {
	s.mu.Lock()
	s.held[k] = on
	s.since = s.plat.inputClock()
	s.pending = false
	s.cancel = s.cancel || s.up
	up := s.up
	s.mu.Unlock()
	if up {
		s.model.dismiss()
		s.poke("close the menu")
	}
}

// awaitClosed implements transientMenu. The menu's own window is checked too: Windows may still
// be fading it out after the menu ended.
func (s *trayShell) awaitClosed() error {
	deadline := time.Now().Add(s.closeWait)
	for {
		s.mu.Lock()
		up, menus, none := s.up, s.menus, s.menus == s.cleared
		s.mu.Unlock()
		if !up {
			if none {
				return nil
			}
			if s.plat.scanMenus() == menuGone {
				s.mu.Lock()
				s.cleared = max(s.cleared, menus)
				s.mu.Unlock()
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			return errMenuOpen
		}
		time.Sleep(menuClosePoll)
	}
}

// stop refuses further menus and choices and closes an open menu, without waiting. The caller
// then ends the tray thread's loop. Any goroutine.
func (s *trayShell) stop() {
	s.mu.Lock()
	s.closing, s.pending = true, false
	s.cancel = s.up
	s.mu.Unlock()
	s.model.stop()
	s.poke("stop")
}

func (s *trayShell) poke(what string) {
	if err := s.plat.wake(); err != nil {
		slog.Debug("winhud: wake the tray", "for", what, "err", err)
	}
}

// activated records that the taskbar asked for the menu at a screen position, in a message
// stamped at. Without an icon there was nothing to click, so the message is not the taskbar's.
// One sent before or during a guard is dropped, so a click fazai itself made on the
// icon does not open the menu once the guard ends. Tray thread, inside the window procedure.
func (s *trayShell) activated(x, y int, at uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.added || s.closing || s.up || s.isHeldLocked() || stampTime(s.plat.inputClock(), at) <= s.since {
		return
	}
	s.pending, s.x, s.y = true, x, y
}

func (s *trayShell) isHeldLocked() bool {
	for _, h := range s.held {
		if h {
			return true
		}
	}
	return false
}

// taskbarCreated records that Explorer restarted and lost the icon, and ends a menu opened from
// it. Tray thread, possibly inside that menu.
func (s *trayShell) taskbarCreated() {
	s.added, s.leftover, s.tries = false, false, 0
	s.mu.Lock()
	s.dirty, s.pending = true, false
	s.cancel = s.up
	up := s.up
	s.mu.Unlock()
	if up {
		s.model.dismiss()
		s.work()
	}
}

// redraw records that the icon's size may have changed. Tray thread.
func (s *trayShell) redraw() {
	s.mu.Lock()
	s.dirty = true
	s.mu.Unlock()
}

// work runs in the window procedure when woken and regularly while a menu is up, inside its modal
// loop: it ends a menu that must close. Everything else waits for settle. Tray thread.
func (s *trayShell) work() {
	s.mu.Lock()
	end := s.up && s.cancel
	s.mu.Unlock()
	if !end {
		return
	}
	if err := s.plat.endMenu(); err != nil {
		slog.Debug("winhud: close the tray menu", "err", err)
	}
}

// retry is the timer set after a failure. Tray thread.
func (s *trayShell) retry() { s.redraw() }

// settle brings the icon up to date and shows a menu that was asked for. Tray thread, after
// each batch of messages and never inside a menu.
func (s *trayShell) settle() {
	s.syncIcon()
	s.showMenu()
}

// syncIcon adds or updates the icon. The HUD works without one, so a failure is only logged and
// retried.
func (s *trayShell) syncIcon() {
	s.mu.Lock()
	due := s.dirty && !s.closing
	s.dirty = false
	s.mu.Unlock()
	if !due {
		return
	}
	err := s.putIcon(s.model.snapshot())
	if err == nil {
		s.tries = 0
		return
	}
	s.mu.Lock()
	s.pending = false // no icon, no menu
	s.mu.Unlock()
	s.tries++
	if s.tries == 1 {
		slog.Warn("winhud: tray icon unavailable", "err", err)
	} else {
		slog.Debug("winhud: tray icon still unavailable", "err", err)
	}
	if s.tries > trayRetries {
		return // until the taskbar restarts or the snapshot changes
	}
	d := min(trayRetryFirst<<(s.tries-1), trayRetryMax)
	if err := s.plat.setTimer(d); err != nil {
		slog.Warn("winhud: retry the tray icon", "err", err)
	}
}

// putIcon adds or updates the icon. After a failure Explorer may have the icon all the same (it
// can answer too late), so it is taken away before another is added.
func (s *trayShell) putIcon(snap tray.Snapshot) error {
	if s.leftover {
		if err := s.plat.removeIcon(); err != nil {
			slog.Debug("winhud: remove an earlier tray icon", "err", err)
		} else {
			s.leftover = false
		}
	}
	var err error
	if s.added {
		err = s.plat.modifyIcon(snap)
	} else {
		err = s.plat.addIcon(snap)
	}
	s.added = err == nil
	if err == nil {
		s.leftover = false // one icon has this id, and it is the new one
		return nil
	}
	if rerr := s.plat.removeIcon(); rerr != nil {
		s.leftover = true
		err = errors.Join(err, fmt.Errorf("winhud: remove the failed tray icon: %w", rerr))
	}
	return err
}

// showMenu runs a menu that was asked for, from asking the model to acting on the choice.
func (s *trayShell) showMenu() {
	s.mu.Lock()
	ask, x, y := s.pending && !s.closing && !s.isHeldLocked(), s.x, s.y
	s.pending = false
	// From here a guard sees the menu as up, so it waits for this call to end it.
	s.up, s.cancel = ask, false
	s.mu.Unlock()
	if !ask {
		return
	}
	menu, id, err := s.runMenu(x, y)
	s.mu.Lock()
	void := s.cancel
	s.up, s.cancel = false, false
	s.mu.Unlock()
	if err != nil {
		slog.Warn("winhud: show the tray menu", "err", err)
	}
	if err != nil || void || id == 0 {
		s.model.dismiss()
		return
	}
	// A guard may start right here: the model checks its generation again before acting.
	s.model.choose(menu, id)
}

func (s *trayShell) runMenu(x, y int) (trayMenu, uint32, error) {
	menu, ok := s.model.open()
	if !ok {
		return menu, 0, nil
	}
	s.mu.Lock()
	void := s.cancel
	if !void {
		s.menus++
	}
	s.mu.Unlock()
	if void {
		return menu, 0, nil
	}
	// A cancel from here on is seen by work, which trackMenu keeps running.
	id, err := s.plat.trackMenu(menu.items, x, y)
	return menu, id, err
}

// finish removes the icon when the tray thread ends.
func (s *trayShell) finish() error {
	if !s.added && !s.leftover {
		return nil
	}
	s.added, s.leftover = false, false
	if err := s.plat.removeIcon(); err != nil {
		return fmt.Errorf("winhud: remove the tray icon: %w", err)
	}
	return nil
}
