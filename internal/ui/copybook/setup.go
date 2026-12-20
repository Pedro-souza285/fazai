package copybook

import "fmt"

// Setup page copy: check titles, the compositor and diagnostics notes, the summary line,
// the niri bindings section and the autostart hint. The health text itself arrives from the
// backend with its fix already written and is shown literally; only the page's own framing
// has keys here.
const (
	// SetupHeadline is the page's header.
	SetupHeadline Key = "Setup"

	// SetupIntro leads the page above the checks.
	SetupIntro Key = "What fazai needs to work"

	// SetupOptional tags the checks fazai works without.
	SetupOptional Key = "Optional"
	// Accessible names of a check row's mark; the shape alone carries the state on screen.
	SetupMarkOK     Key = "Working"
	SetupMarkFailed Key = "Not working"
	// SetupMarkUnchecked names the agent check's mark after the saved agent changed:
	// the check hasn't run for it yet, so it is neither working nor failed.
	SetupMarkUnchecked Key = "Not checked yet"

	// Check row titles, the names `fazai doctor` prints. SetupCheckClaude doubles as the
	// agent's display name (see agent.go): the first row speaks for the saved agent.
	SetupCheckClaude   Key = "Claude Code"
	SetupCheckHex      Key = "Hex"
	SetupCheckTakeover Key = "Takeover detection"
	SetupCheckInput    Key = "Virtual input"
	SetupCheckCapture  Key = "Screen capture"
	SetupCheckA11y     Key = "Accessibility bus"
	SetupCheckBrowser  Key = "Browser extension"

	// The browser row's install link, shown while the extension is disconnected.
	// SetupBrowserGuide is Part W's published guide, the link's target.
	SetupBrowserInstall Key = "Install the browser extension"
	SetupBrowserGuide   Key = "https://nathabonfim59.github.io/fazai/browser"

	// SetupChecking is the summary line while the agent check hasn't run for the new
	// agent: the page never claims health it doesn't know.
	SetupChecking Key = "Checking the new agent…"

	// SetupCompositorNote explains what virtual input and screen capture need.
	SetupCompositorNote Key = "Use niri or sway for virtual input and screen capture."
	// SetupDoctorNote points at the command-line check report while any check fails.
	SetupDoctorNote Key = "Run fazai doctor for diagnostics."

	// SetupHealthy is the summary line while no required check fails.
	SetupHealthy Key = "Everything fazai needs is working."

	// SetupRecheck labels the button that runs the checks again.
	SetupRecheck Key = "Check again"

	// niri key bindings section. SetupBindsTalk explains the toggle: press to start,
	// press again to send. SetupBindsType names the text shortcut.
	SetupBindsTitle    Key = "niri keyboard shortcuts"
	SetupBindsIntro    Key = "Paste inside the binds {} section of ~/.config/niri/config.kdl, then reload."
	SetupBindsTalk     Key = "Press Mod+Alt+Space to start listening. Press it again to send."
	SetupBindsType     Key = "Mod+Alt+Return opens the HUD to type a request."
	SetupBindsCopy     Key = "Copy bindings"
	SetupBindsCopied   Key = "Bindings copied"
	SetupA11yCopyBinds Key = "Copy niri keyboard shortcuts"

	// Autostart section: how fazai launches with the session.
	SetupStartupTitle   Key = "Start at login"
	SetupStartupHint    Key = "Start fazai automatically when your Wayland session begins."
	SetupStartupCommand Key = "systemctl --user enable --now fazai"
)

const (
	setupProblemOne   = "%d problem to fix"
	setupProblemOther = "%d problems to fix"
)

// SetupProblems formats the failed-checks line like `fazai doctor` does: "1 problem to
// fix", "3 problems to fix".
func SetupProblems(n int) string {
	f := setupProblemOther
	if n == 1 {
		f = setupProblemOne
	}
	return fmt.Sprintf(f, n)
}
