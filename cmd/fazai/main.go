// fazai is a voice computer-use assistant for Wayland: say what you want (dictated with Hex),
// Claude (your own Claude Code subscription) sees the screen and does it.
//
//	fazai                 run the daemon (HUD, overlay, agent); same as `fazai daemon`
//	fazai ctl <cmd>       control the running daemon (for compositor keybinds)
//	fazai mcp             MCP stdio server that Claude Code talks to (started by fazai itself)
//	fazai doctor          check the setup
//	fazai version
package main

import (
	"fmt"
	"os"
	"runtime"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func init() {
	// GTK must run on the process's main thread.
	runtime.LockOSThread()
}

func main() {
	args := os.Args[1:]
	cmd := "daemon"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "daemon":
		err = runDaemon(args)
	case "ctl":
		err = runCtl(args)
	case "mcp":
		err = runMCP(args)
	case "doctor":
		err = runDoctor(args)
	case "browser":
		err = runBrowser(args)
	case "browser-host":
		err = runBrowserHost(args)
	case "version", "--version":
		fmt.Println("fazai", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fazai:", err)
		os.Exit(1)
	}
}

const usage = `usage: fazai [command]

  daemon            run fazai (default)
    --demo          scripted demo turn, no Hex/Claude/compositor input
    --headless      no GTK UI (events logged to stderr)
  ctl talk          start listening, or stop and send if listening (bind to a key)
  ctl talk start|stop|cancel
  ctl ask <text>    send a typed request
  ctl cancel        stop the current turn
  ctl approve|deny  answer the pending approval
  ctl new           start a new conversation
  ctl show [hud|window]
  ctl yolo on|off|toggle  toggle approvals between yolo (ask for nothing) and the default
  ctl status        print the current state as JSON
  mcp               MCP stdio server for the selected agent (fazai starts it)
  doctor            check Hex, the selected agent, niri, input group, protocols
  browser install [--browser chrome|chromium|helium|brave|all]
                    let the fazai browser extension reach fazai (writes native host files)
  browser-host      native messaging host (the browser starts it)
  version
`
