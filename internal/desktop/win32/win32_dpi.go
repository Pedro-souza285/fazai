package win32

import (
	"errors"
	"fmt"
)

// dpiAwarenessPerMonitorAware is DPI_AWARENESS_PER_MONITOR_AWARE, what both per-monitor contexts
// (v1 and v2) report: physical pixels on every monitor.
const dpiAwarenessPerMonitorAware = 2

// dpiAwarenessResult decides what a failed SetProcessDpiAwarenessContext means. denied is
// ERROR_ACCESS_DENIED (the mode was set before); awareness is the DPI_AWARENESS in force, read
// with qerr. Only an earlier per-monitor mode is acceptable: in any other mode Windows scales
// coordinates and fazai's single physical-pixel plane would not hold.
func dpiAwarenessResult(denied bool, setErr error, awareness int, qerr error) error {
	if !denied {
		if setErr == nil {
			return errors.New("win32: enable per-monitor DPI awareness failed")
		}
		return fmt.Errorf("win32: enable per-monitor DPI awareness: %w", setErr)
	}
	if qerr != nil {
		return fmt.Errorf("win32: DPI awareness was already set and cannot be checked: %w", qerr)
	}
	if awareness != dpiAwarenessPerMonitorAware {
		return fmt.Errorf("win32: DPI awareness was already set to mode %d, not per-monitor", awareness)
	}
	return nil
}
