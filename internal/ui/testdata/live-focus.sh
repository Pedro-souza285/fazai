#!/bin/bash
# Live keyboard-focus proof for the HUD on sway and niri (Boat only). Run it through
# the container so host flags stay behind the opt-in boundary:
#
#   scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-focus.sh <sway|niri|both> [smoke]
#
# `both` runs niri, then sway, each as its own bounded, isolated run (own private dir,
# compositor, fixture and daemon); sway runs even if niri failed, and the exit status
# is non-zero when either failed.
#
# One private runtime dir (/tmp/fazai-focus.*), one compositor, one fixture, one daemon:
#   sway  headless backend, software renderer, one scale-2 output
#   niri  nested as a winit window under a private Xvfb (niri has no headless backend)
# `wev` is the focus fixture: a plain window that logs every keyboard enter, leave and
# key. bin/fazai --demo is the HUD under test. TestLiveFocus (uitest/focus_test.go)
# drives the foundation virtual keyboard and pointer inside the private compositor and
# prints a FOCUS-RESULT line per surface saying whether the compositor needed a click
# to give the HUD the keyboard. The test refuses to send anything unless the Wayland
# and IPC sockets it sees are the private ones created here.
#
# `smoke` starts only the compositor and wev and checks that wev got keyboard focus:
# no fazai, and no input except, on sway, the one inert Shift tap that gives the
# headless seat a keyboard (see "keyboard fixture" below). A full run builds
# bin/fazai first when it is missing.
set -euo pipefail

die() { echo "live-focus: $*" >&2; exit 1; }

usage="usage: live-focus.sh <sway|niri|both> [smoke]"
[[ ${FAZAI_LIVE_UI:-} == 1 ]] || die "set FAZAI_LIVE_UI=1 to run the live focus proof"
comp=${1:-}
[[ $comp == sway || $comp == niri || $comp == both ]] || die "$usage"
smoke=0
case "${2:-}" in
	"") ;;
	smoke) smoke=1 ;;
	*) die "$usage" ;;
esac
(($# <= 2)) || die "$usage"

dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ $comp == both ]]; then
	# Each run re-executes itself under its own timeout; nothing is shared between them
	# except bin/fazai, which the first full run builds when it is missing.
	failed=()
	for c in niri sway; do
		echo "live-focus: ===== $c =====" >&2
		if ! "$dir/live-focus.sh" "$c" "${@:2}"; then failed+=("$c"); fi
	done
	if ((${#failed[@]})); then
		echo "live-focus: FAILED on: ${failed[*]}" >&2
		exit 1
	fi
	echo "live-focus: both compositors passed" >&2
	exit 0
fi
if [[ -z ${FAZAI_FOCUS_BOUND:-} ]]; then
	# A full run may have to build the daemon (gotk4 is slow cold): give it more time.
	budget=300s
	((smoke)) || budget=900s
	export FAZAI_FOCUS_BOUND=1
	exec timeout --signal=TERM --kill-after=10s "$budget" "$dir/live-focus.sh" "$@"
fi
cd "$dir/../../.." # repo root: internal/ui/testdata -> .

for tool in wev stdbuf timeout "$comp"; do
	command -v "$tool" >/dev/null || die "$tool isn't installed"
done
# Go is needed for the proof, and for the sway keyboard fixture even in smoke.
if ((!smoke)) || [[ $comp == sway ]]; then command -v go >/dev/null || die "go isn't installed"; fi
if [[ $comp == niri ]]; then
	for tool in Xvfb tr; do command -v "$tool" >/dev/null || die "$tool isn't installed"; done
fi

# The daemon binary is built before anything private exists, so a build failure or a
# slow first build leaves nothing running.
if ((!smoke)); then
	BIN=${FAZAI_BIN:-bin/fazai}
	if [[ ! -x $BIN ]]; then
		mkdir -p "$(dirname -- "$BIN")"
		go build -o "$BIN" ./cmd/fazai || die "go build failed"
	fi
	BIN=$(cd -- "$(dirname -- "$BIN")" && pwd -P)/$(basename -- "$BIN")
fi

work=$(mktemp -d /tmp/fazai-focus.XXXXXX)
kids=() # every process this script starts, by PID; nothing else is ever signalled
cleanup() {
	local status=$?
	trap - EXIT
	if ((status != 0)); then
		for f in comp.log xvfb.log keyboard.log fazai.log wev.log; do
			if [[ -s $work/$f ]]; then
				echo "--- $f (tail)" >&2
				tail -n 30 "$work/$f" >&2 || true
			fi
		done
	fi
	if ((${#kids[@]})); then
		kill "${kids[@]}" 2>/dev/null || true
		local p alive i
		for i in $(seq 25); do
			alive=0
			for p in "${kids[@]}"; do
				if kill -0 "$p" 2>/dev/null; then alive=1; fi
			done
			((alive)) || break
			sleep 0.2
		done
		kill -9 "${kids[@]}" 2>/dev/null || true
		wait "${kids[@]}" 2>/dev/null || true
	fi
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 143' TERM INT # a SIGTERM from `timeout` still runs cleanup

# Private identity for the test's guard: a token and the dir that holds it.
FAZAI_FOCUS_TOKEN=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
printf '%s\n' "$FAZAI_FOCUS_TOKEN" >"$work/marker"
export FAZAI_FOCUS_TOKEN FAZAI_FOCUS_WORK=$work FAZAI_FOCUS_COMPOSITOR=$comp
export XDG_RUNTIME_DIR="$work/xdg"
mkdir -m 0700 -p "$XDG_RUNTIME_DIR"
export FAZAI_SOCKET="$work/fazai.sock"
# Anything inherited from a real session must not leak in.
unset SWAYSOCK I3SOCK NIRI_SOCKET DISPLAY WAYLAND_DISPLAY WAYLAND_SOCKET HYPRLAND_INSTANCE_SIGNATURE

# One compiled test binary serves the sway keyboard fixture and the proof, so both
# are plain tracked processes (the go tool would hide the real PID behind itself).
if ((!smoke)) || [[ $comp == sway ]]; then
	go test -c -o "$work/uitest.test" ./internal/ui/uitest || die "building the uitest binary failed"
fi
# The parser and the environment guard are what make the input below safe and the log
# readable, so a full run proves them first, before any compositor or input exists.
if ((!smoke)); then
	timeout 120 "$work/uitest.test" -test.run '^(TestParseWev|TestWaitStableAway|TestCheckFocusEnv)$' -test.v ||
		die "the wev parser, settle logic or private-environment guard tests failed"
fi

diag="" # a function that prints context when a wait_for gives up
alive_or_die() { # pid, name
	kill -0 "$1" 2>/dev/null || die "$2 exited early"
}

wait_for() { # budget in seconds, description, command...
	local deadline=$((SECONDS + $1)) what=$2
	shift 2
	until "$@"; do
		if ((SECONDS >= deadline)); then
			[[ -z $diag ]] || "$diag" >&2
			die "$what never appeared"
		fi
		[[ -z ${comp_pid:-} ]] || alive_or_die "$comp_pid" "$comp"
		sleep 0.2
	done
}

# first_socket sets $found to the one socket matching a glob inside the private
# runtime, or fails when there is none yet.
found=""
first_socket() {
	local f
	for f in "$XDG_RUNTIME_DIR"/$1; do
		if [[ -S $f && $f != *.lock ]]; then found=$f; return 0; fi
	done
	return 1
}

# --- compositor ---------------------------------------------------------------
comp_pid=""
case $comp in
sway)
	# The distro sway binary carries cap_sys_nice which containers refuse to exec;
	# a private copy drops the file capability (no extra privileges are added).
	install -m 0700 "$(command -v sway)" "$work/sway"
	# focus_follows_mouse off: a pointer left over the fixture must not hand it focus.
	printf 'include "%s/sway-headless.conf"\nfocus_follows_mouse no\n' "$dir" >"$work/sway.conf"
	WLR_BACKENDS=headless WLR_RENDERER=pixman WLR_LIBINPUT_NO_DEVICES=1 WLR_HEADLESS_OUTPUTS=1 \
		"$work/sway" --config "$work/sway.conf" >"$work/comp.log" 2>&1 &
	comp_pid=$!
	kids+=("$comp_pid")
	wait_for 15 "sway IPC socket" first_socket 'sway-ipc.*.sock'
	export SWAYSOCK=$found
	;;
niri)
	# -displayfd lets Xvfb pick a free display and report it once it is ready.
	Xvfb -displayfd 9 -nolisten tcp -screen 0 1280x800x24 9>"$work/xdisplay" >"$work/xvfb.log" 2>&1 &
	kids+=("$!")
	wait_for 15 "Xvfb display" test -s "$work/xdisplay"
	# niri without a command nests itself as a winit window on that X display; the
	# display is set for niri alone and not exported to anything else.
	DISPLAY=":$(tr -d '\n' <"$work/xdisplay")" LIBGL_ALWAYS_SOFTWARE=1 \
		niri -c "$dir/niri-headless.kdl" >"$work/comp.log" 2>&1 &
	comp_pid=$!
	kids+=("$comp_pid")
	wait_for 20 "niri IPC socket" first_socket 'niri.*.sock'
	export NIRI_SOCKET=$found
	;;
esac
wait_for 15 "wayland socket" first_socket 'wayland-*'
WAYLAND_DISPLAY=${found##*/}
export WAYLAND_DISPLAY

if [[ $comp == sway ]]; then
	# One scale-2 output, focused, as in live-capture.sh.
	wait_for 10 "output HEADLESS-1" bash -c 'swaymsg -t get_outputs 2>/dev/null | grep -q "\"HEADLESS-1\""'
	swaymsg "output HEADLESS-1 mode --custom 1600x1000 scale 2 pos 0 0" >/dev/null
	swaymsg "focus output HEADLESS-1" >/dev/null
	sleep 0.5 # let the output finish configuring before anything maps
fi

# --- keyboard fixture (sway) ----------------------------------------------------
# Headless sway has no input devices, so its seat has no keyboard and a client never
# gets a wl_keyboard: wev would log nothing. A virtual keyboard keeps the capability for
# as long as its connection lives, so a private test process creates one (one inert
# Shift press and release inside this isolated session, after the same guard the proof
# uses) and holds it until this script stops it. niri nested under X gets its keyboard
# from the host X server and needs none.
if [[ $comp == sway ]]; then
	FAZAI_LIVE_UI=1 FAZAI_FOCUS_HOLD=1 "$work/uitest.test" -test.run '^TestLiveKeyboardFixture$' -test.v \
		>"$work/keyboard.log" 2>&1 &
	kb_pid=$!
	kids+=("$kb_pid")
	kb_diag() {
		echo "--- swaymsg -t get_seats"
		swaymsg -t get_seats 2>&1 || true
		echo "--- keyboard fixture alive: $(kill -0 "$kb_pid" 2>/dev/null && echo yes || echo no)"
	}
	diag=kb_diag
	wait_for 20 "sway virtual keyboard" test -e "$work/keyboard.ready"
	diag=""
fi

# --- fixture ------------------------------------------------------------------
# stdbuf: wev's stdout is a file here, so its default full buffering would hide events.
stdbuf -oL wev -f wl_keyboard >"$work/wev.log" 2>&1 &
wev_pid=$!
kids+=("$wev_pid")
wev_diag() {
	echo "--- wev alive: $(kill -0 "$wev_pid" 2>/dev/null && echo yes || echo no)"
	echo "--- wev -h"
	wev -h 2>&1 | head -n 20 || true
	if [[ $comp == sway ]]; then
		echo "--- swaymsg -t get_seats"
		swaymsg -t get_seats 2>&1 || true
		echo "--- keyboard.log"
		cat "$work/keyboard.log" 2>&1 || true
	fi
	echo "--- wev.log is $(stat -c %s "$work/wev.log" 2>/dev/null || echo '?') bytes"
}
diag=wev_diag
wait_for 15 "wev keyboard focus" grep -q 'wl_keyboard\] enter' "$work/wev.log"
diag=""
if ((smoke)); then
	echo "live-focus: smoke ok on $comp: wev holds keyboard focus"
	exit 0
fi

# --- HUD under test and the proof ----------------------------------------------
GSK_RENDERER=cairo "$BIN" --demo >"$work/fazai.log" 2>&1 &
kids+=("$!")
daemon_up() { "$BIN" ctl status >/dev/null 2>&1; }
wait_for 15 "fazai socket $FAZAI_SOCKET" daemon_up
sleep 0.6 # settle past startup mapping

FAZAI_LIVE_UI=1 "$work/uitest.test" -test.run '^TestLiveFocus$' -test.v 2>&1 | tee "$work/test.log"
grep -h 'FOCUS-RESULT' "$work/test.log" >&2 || true
echo "live-focus: $comp done" >&2
