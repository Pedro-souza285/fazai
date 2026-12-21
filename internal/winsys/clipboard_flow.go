package winsys

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrClipboardEmpty means the clipboard holds no text.
var ErrClipboardEmpty = errors.New("clipboard holds no text")

// ErrClipboardBusy means another program kept the clipboard open past the timeout.
var ErrClipboardBusy = errors.New("another program is holding the clipboard")

const (
	cfUnicodeText = 13

	// clipboardChunkUnits bounds each copy out of the clipboard's memory: reading never holds
	// more than this plus the kept text, however large the clipboard is.
	clipboardChunkUnits = 32 << 10
	clipboardRetry      = 20 * time.Millisecond
)

// clipboardOS is the Win32 clipboard and global memory, behind an interface so the order of
// calls, the ownership of memory and every failure path are tested without the real clipboard.
// Handles and addresses are opaque: only the Windows implementation dereferences them.
type clipboardOS interface {
	// lockThread pins the goroutine to its OS thread: the open clipboard and the owner window
	// belong to the thread.
	lockThread() (unlock func())
	now() time.Time
	sleep(time.Duration)

	// newOwner creates a message-only window to own the clipboard while writing: with a NULL
	// owner EmptyClipboard sets no owner and SetClipboardData then fails.
	newOwner() (owner uintptr, destroy func(), err error)
	open(owner uintptr) (bool, error)
	close() error
	empty() error
	available(format uint32) (bool, error)
	data(format uint32) (uintptr, error)
	// setData hands h to the clipboard; on success the system owns it.
	setData(format uint32, h uintptr) error

	// globalText copies NUL-terminated units into new movable global memory.
	globalText(units []uint16) (uintptr, error)
	free(h uintptr)
	size(h uintptr) (uintptr, error)
	lock(h uintptr) (uintptr, error)
	unlock(h uintptr)
	// copyUnits copies n units starting at address p.
	copyUnits(p uintptr, n int) ([]uint16, error)
}

// withClipboard opens the clipboard for owner on a locked OS thread, retrying until timeout, runs
// fn and closes it on every path. It stops retrying with ctx.Err() when ctx ends: the clipboard is
// then never opened.
func withClipboard(ctx context.Context, c clipboardOS, timeout time.Duration, owner uintptr, fn func() error) error {
	if timeout < 0 {
		return fmt.Errorf("clipboard timeout %s is negative", timeout)
	}
	deadline := c.now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := c.open(owner)
		if err != nil {
			return fmt.Errorf("open clipboard: %w", err)
		}
		if ok {
			break
		}
		if !c.now().Before(deadline) {
			return ErrClipboardBusy
		}
		c.sleep(clipboardRetry)
	}
	err := fn()
	if cerr := c.close(); err == nil && cerr != nil {
		err = fmt.Errorf("close clipboard: %w", cerr)
	}
	return err
}

// readClipboard returns up to max UTF-8 bytes of the clipboard text and the bytes left out.
func readClipboard(c clipboardOS, timeout time.Duration, max int) (string, int64, error) {
	if max < 0 {
		return "", 0, fmt.Errorf("read clipboard: limit %d is negative", max)
	}
	unlock := c.lockThread()
	defer unlock()
	d := newBoundedText(max)
	err := withClipboard(context.Background(), c, timeout, 0, func() error {
		if ok, err := c.available(cfUnicodeText); err != nil {
			return fmt.Errorf("read clipboard: %w", err)
		} else if !ok {
			return ErrClipboardEmpty
		}
		// The clipboard keeps owning h: never freed here, valid until the clipboard closes.
		h, err := c.data(cfUnicodeText)
		if err != nil {
			return fmt.Errorf("read clipboard: %w", err)
		}
		if h == 0 {
			return errors.New("read clipboard: no data")
		}
		return readGlobal(c, h, d)
	})
	if err != nil {
		return "", 0, err
	}
	text, dropped := d.result()
	return text, dropped, nil
}

// readGlobal feeds the UTF-16 text in global memory h to d in bounded chunks, stopping at the
// first NUL or the end of the block, whichever comes first.
func readGlobal(c clipboardOS, h uintptr, d *boundedText) error {
	size, err := c.size(h)
	if err != nil {
		return fmt.Errorf("read clipboard: %w", err)
	}
	if size == 0 {
		return errors.New("read clipboard: data has no size")
	}
	p, err := c.lock(h)
	if err != nil {
		return fmt.Errorf("read clipboard: %w", err)
	}
	if p == 0 {
		return errors.New("read clipboard: cannot lock the data")
	}
	defer c.unlock(h)
	units := size / 2 // an odd trailing byte is not a unit
	// off < units <= size/2, so off*2 stays below size and p+off*2 inside the block on 386 too.
	for off := uintptr(0); off < units; {
		n := min(units-off, clipboardChunkUnits)
		chunk, err := c.copyUnits(p+off*2, int(n))
		if err != nil {
			return fmt.Errorf("read clipboard: %w", err)
		}
		if d.feed(chunk) {
			break
		}
		off += n
	}
	return nil
}

// writeClipboard is writeClipboardContext that is never canceled.
func writeClipboard(c clipboardOS, timeout time.Duration, text string) error {
	return writeClipboardContext(context.Background(), c, timeout, text)
}

// writeClipboardContext replaces the clipboard with text; empty text empties it. The memory is
// prepared before the clipboard is opened, so the clipboard is emptied only when there is data to
// set, and it is freed on every path where the system did not take it. When ctx ends before the
// clipboard is emptied it returns ctx.Err() and leaves the clipboard as it was; once emptied, the
// transfer finishes, since stopping there would lose the old text without setting the new one.
func writeClipboardContext(ctx context.Context, c clipboardOS, timeout time.Duration, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	units, err := encodeClipboardText(text)
	if err != nil {
		return fmt.Errorf("write clipboard: %w", err)
	}
	var h uintptr
	if len(units) > 1 { // more than the terminator
		if h, err = c.globalText(units); err != nil {
			return fmt.Errorf("write clipboard: %w", err)
		}
		if h == 0 {
			return errors.New("write clipboard: out of memory")
		}
	}
	owned := h != 0 // fazai frees h unless SetClipboardData took it
	defer func() {
		if owned {
			c.free(h)
		}
	}()
	unlock := c.lockThread()
	defer unlock()
	owner, destroy, err := c.newOwner()
	if err != nil {
		return fmt.Errorf("write clipboard: %w", err)
	}
	if owner == 0 {
		destroy()
		return errors.New("write clipboard: no owner window")
	}
	// Destroyed after the clipboard closes: deferred before withClipboard returns.
	defer destroy()
	return withClipboard(ctx, c, timeout, owner, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.empty(); err != nil {
			return fmt.Errorf("write clipboard: empty: %w", err)
		}
		if h == 0 {
			return nil
		}
		if err := c.setData(cfUnicodeText, h); err != nil {
			return fmt.Errorf("write clipboard: %w", err)
		}
		owned = false
		return nil
	})
}
