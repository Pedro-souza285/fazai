package health

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows"
)

// sessionFix is the takeover fix on Windows: low-level hooks only see input on the interactive
// desktop of the session fazai runs in.
const sessionFix = "Run fazai in your own signed-in desktop session, not as a service, then check again."

// platformTakeover is the Windows text: the watcher installs low-level keyboard and mouse hooks.
// There is no input group or device node to point at.
var platformTakeover = takeoverHints{
	permission: func(err error, fault string) bool {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED) || strings.Contains(strings.ToLower(fault), "access is denied")
	},
	permissionSummary: "Windows didn't let fazai watch the keyboard and mouse",
	permissionFix:     sessionFix,
	otherFix: func(_ error, fault string) string {
		// takeover's hook runner allows one watcher per process.
		if strings.Contains(fault, "another watcher is running") {
			return "Another takeover watcher in fazai is still stopping; wait a moment, then check again."
		}
		return sessionFix
	},
}
