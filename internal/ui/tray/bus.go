package tray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	busWatcherName  = "org.kde.StatusNotifierWatcher"
	busWatcherPath  = dbus.ObjectPath("/org/kde/StatusNotifierWatcher")
	busWatcherIface = "org.kde.StatusNotifierWatcher"
	busItemPrefix   = "org.kde.StatusNotifierItem"

	// busCallTimeout bounds every outbound method call the tray makes (name request, watcher
	// registration, name release) so a stalled peer cannot wedge the runner.
	busCallTimeout    = 2 * time.Second
	busReleaseTimeout = 500 * time.Millisecond
	busSignalBuffer   = 32
)

// Run exports fazai's StatusNotifierItem and menu on a private session-bus connection and keeps
// them in sync with changes until ctx is cancelled or changes is closed. Call it in a dedicated
// goroutine, never on the UI thread; it touches no GTK and spawns no processes.
//
// A missing session bus or watcher is silent: Run returns nil immediately when no bus can be
// dialed, and with a bus but no watcher it keeps serving and registers as soon as a watcher
// appears or replaces the previous owner. It returns nil on cancellation or a closed changes
// channel after releasing its bus name and closing the connection.
func Run(ctx context.Context, initial Snapshot, changes <-chan Snapshot, act func(Action)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if act == nil {
		act = func(Action) {}
	}
	if ctx.Err() != nil {
		return nil
	}

	conn, err := busDialSession(ctx)
	if err != nil {
		// No usable session bus (headless session, no tray host): stay silent.
		return nil
	}

	itemName, err := busRequestItemName(ctx, conn)
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("tray: requesting bus name: %w", err)
	}

	sigs := make(chan *dbus.Signal, busSignalBuffer)
	conn.Signal(sigs)
	wctx, wcancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		wcancel()
		wg.Wait()
		conn.RemoveSignal(sigs)
		busReleaseName(conn, itemName)
		_ = conn.Close()
	}()

	it, err := newSNIItem(conn, initial, act)
	if err != nil {
		return fmt.Errorf("tray: %w", err)
	}
	m, err := exportMenu(conn, initial, act)
	if err != nil {
		return fmt.Errorf("tray: exporting menu: %w", err)
	}

	watchErr := busWatchOwnerChanges(ctx, conn)
	if watchErr != nil && ctx.Err() != nil {
		return nil
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if watchErr != nil {
			// Without the match rule we can still register with a watcher that is already there,
			// but we cannot hear about later ones.
			busWatchWatcher(wctx, conn, itemName, nil)
			return
		}
		busWatchWatcher(wctx, conn, itemName, sigs)
	}()

	for {
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case next, ok := <-changes:
			if !ok {
				return nil
			}
			if err := it.update(next); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("tray: updating status notifier item: %w", err)
			}
			if m != nil {
				if err := m.update(next); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return fmt.Errorf("tray: updating tray menu: %w", err)
				}
			}
		}
	}
}

var busItemSeq atomic.Uint64

// busItemName returns a bus name unique to this process and item instance, as SNI requires.
func busItemName() string {
	return fmt.Sprintf("%s-%d-%d", busItemPrefix, os.Getpid(), busItemSeq.Add(1))
}

// busRequestItemName acquires an owned well-known name for this item without queueing behind an
// existing owner.
func busRequestItemName(ctx context.Context, conn *dbus.Conn) (string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		name := busItemName()
		cctx, cancel := context.WithTimeout(ctx, busCallTimeout)
		var reply uint32
		err := conn.BusObject().CallWithContext(cctx, "org.freedesktop.DBus.RequestName",
			dbus.FlagNoAutoStart, name, uint32(dbus.NameFlagDoNotQueue)).Store(&reply)
		cancel()
		if err != nil {
			return "", err
		}
		if dbus.RequestNameReply(reply) == dbus.RequestNameReplyPrimaryOwner {
			return name, nil
		}
	}
	return "", errors.New("no unique StatusNotifierItem bus name available")
}

// busReleaseName best-effort releases the item name before the connection closes.
func busReleaseName(conn *dbus.Conn, name string) {
	if conn == nil || name == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), busReleaseTimeout)
	defer cancel()
	_ = conn.BusObject().CallWithContext(cctx, "org.freedesktop.DBus.ReleaseName",
		dbus.FlagNoAutoStart, name).Err
}

// busWatchOwnerChanges subscribes to watcher ownership changes before the first registration
// attempt, so a watcher that appears or is replaced is never missed.
func busWatchOwnerChanges(ctx context.Context, conn *dbus.Conn) error {
	cctx, cancel := context.WithTimeout(ctx, busCallTimeout)
	defer cancel()
	return conn.AddMatchSignalContext(cctx,
		dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, busWatcherName),
	)
}

// busRegisterItem asks the current watcher owner to track this item. FlagNoAutoStart keeps the
// bus from D-Bus-activating a watcher package when none is running.
func busRegisterItem(ctx context.Context, conn *dbus.Conn, itemName string) error {
	cctx, cancel := context.WithTimeout(ctx, busCallTimeout)
	defer cancel()
	obj := conn.Object(busWatcherName, busWatcherPath)
	return obj.CallWithContext(cctx, busWatcherIface+".RegisterStatusNotifierItem",
		dbus.FlagNoAutoStart, itemName).Err
}

// busWatcherOwner extracts the new owner from a watcher NameOwnerChanged signal. ok reports
// whether the signal is a watcher owner change at all; owner is empty when the watcher left.
func busWatcherOwner(sig *dbus.Signal) (owner string, ok bool) {
	if sig == nil || sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) != 3 {
		return "", false
	}
	name, _ := sig.Body[0].(string)
	if name != busWatcherName {
		return "", false
	}
	owner, _ = sig.Body[2].(string)
	return owner, true
}

// busWatchWatcher registers with a watcher already on the bus and re-registers whenever a
// watcher appears or replaces the previous owner. It stops when ctx ends or sigs closes.
func busWatchWatcher(ctx context.Context, conn *dbus.Conn, itemName string, sigs <-chan *dbus.Signal) {
	_ = busRegisterItem(ctx, conn, itemName)
	for {
		owner := ""
		select {
		case <-ctx.Done():
			return
		case sig, ok := <-sigs:
			if !ok {
				return
			}
			o, relevant := busWatcherOwner(sig)
			if !relevant || o == "" {
				continue
			}
			owner = o
		}

		// Fold in owner changes queued while we were idle or registering, keeping only the
		// newest owner: a replaced watcher gets one fresh registration, not a backlog.
	drain:
		for {
			select {
			case sig, ok := <-sigs:
				if !ok {
					return
				}
				if o, relevant := busWatcherOwner(sig); relevant {
					owner = o
				}
			default:
				break drain
			}
		}
		if owner == "" || ctx.Err() != nil {
			continue
		}
		_ = busRegisterItem(ctx, conn, itemName)
	}
}
