#!/bin/bash
# Live UI capture harness for Boat CI. Run it through the container so host
# flags stay behind the opt-in boundary:
#
#   scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-capture.sh [all|smoke|tests|widgets|both|hud-states|hud-panels|hud-controls|hud-perf]
#
# It boots one private headless sway (software renderer, no input devices,
# one scale-2 output), focuses that output, starts bin/fazai --demo, drives
# it with `ctl` and snapshots each scene with grim at native scale. `smoke`
# runs only the sway + grim self-check: no fazai, zero injection. `tests`
# compiles and invokes the instrumented internal/ui live test binary inside
# the same private headless session, prints function coverage for host+HUD
# and exports captured PNGs even on failure. `widgets` compiles the
# instrumented internal/ui/hud test binary and runs TestLiveWidgets (the
# real HUD's geometry), TestOverflows and TestReplyHeights in the same private session,
# printing internal/ui/hud coverage. `both` runs `tests` and `widgets` followed by the `--demo` scenes
# and ctl flows under one private sway to save Boat starts.
#
# The B-M4 review modes each run one internal/ui/hud live test, uninstrumented,
# in a process of its own (GTK is per process): `hud-states` TestLiveHUDStates
# and `hud-panels` TestLiveHUDPanels capture the HUD scenes the demo flow does
# not reach; `hud-controls` TestLiveHUDControls breaks each scene and the
# counters' inputs and needs their checks to fail; `hud-perf` TestLiveHUDPerf
# is the one frame-timing and hidden-quiet measurement run. Run hud-controls
# before hud-perf.
#
# Fixed scene order in `all`/`both` mode (each builds on the previous state):
#   hud-idle       daemon up, HUD hidden
#   hud-entry      ctl show hud: the typed entry is visible
#   hud-listening  voice capture with partial words on screen
#   hud-approval   pending approval prompt
#   hud-reply      streamed final reply after approving
# After `hud-reply`, it also checks talk cancel, ask+deny, ask+cancel, new
# conversation and clean SIGTERM exit.
#
# Every PNG is printed to stdout as a marked block so the Boat log is the
# transfer:
#   ### FAZAI-PNG-BEGIN scene=<s> output=<o> scale=<n>
#   <one base64 line>
#   ### FAZAI-PNG-END
# Decode a saved log into review PNGs with:
#   FAZAI_EXTRACT_LOG=boat.log FAZAI_CAPTURE_DIR=/tmp/fz-ui/B-M1 \
#     go test ./internal/ui/uitest -run TestExtractLog -v
# Set FAZAI_CAPTURE_DIR before running to also copy PNGs into a directory.
# FAZAI_BIN overrides the daemon binary (default: bin/fazai, built if absent).
set -euo pipefail

daemon_log=""
die() {
	echo "live-capture: $*" >&2
	if [[ -n $daemon_log && -s $daemon_log ]]; then
		echo "live-capture: daemon log:" >&2
		cat "$daemon_log" >&2 || true
	fi
	exit 1
}

[[ ${FAZAI_LIVE_UI:-} == 1 ]] || die "set FAZAI_LIVE_UI=1 to run live UI captures"
dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ -z ${FAZAI_SCENE_BOUND:-} ]]; then
	export FAZAI_SCENE_BOUND=1
	exec timeout --signal=TERM --kill-after=10s 1200s "$dir/live-capture.sh" "$@"
fi
mode=${1:-all}
case "$mode" in
	all|smoke|tests|widgets|both|hud-states|hud-panels|hud-controls|hud-perf) ;;
	*) die "usage: live-capture.sh [all|smoke|tests|widgets|both|hud-states|hud-panels|hud-controls|hud-perf]" ;;
esac
(($# <= 1)) || die "usage: live-capture.sh [all|smoke|tests|widgets|both|hud-states|hud-panels|hud-controls|hud-perf]"

cd "$dir/../../.." # repo root: internal/ui/testdata -> .
BIN=${FAZAI_BIN:-bin/fazai}

# Cleanup is armed before any child starts; it kills only the processes this
# script spawned and removes only its own mktemp dir.
work=$(mktemp -d /tmp/fazai-live.XXXXXX)
kids=()
cleanup() {
	trap - EXIT
	if ((${#kids[@]})); then
		kill "${kids[@]}" 2>/dev/null || true
		for _ in $(seq 25); do
			alive=0
			for p in "${kids[@]}"; do
				if kill -0 "$p" 2>/dev/null; then alive=1; fi
			done
			((alive)) || break
			sleep 0.2
		done
		kill -9 "${kids[@]}" 2>/dev/null || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT

for tool in sway swaymsg grim base64 timeout; do
	command -v "$tool" >/dev/null || die "$tool isn't installed"
done

# Pre-compile before starting sway so cold gotk4 builds don't consume sway/daemon budgets.
test_bin="$work/ui.test"
if [[ $mode == all || $mode == both ]]; then
	[[ -x $BIN ]] || go build -o "$BIN" ./cmd/fazai
fi
if [[ $mode == tests || $mode == both ]]; then
	go test -c -cover -coverpkg=./internal/ui,./internal/ui/hud -o "$test_bin" ./internal/ui
fi
widgets_bin="$work/hud.test"
if [[ $mode == widgets || $mode == both ]]; then
	go test -c -cover -coverpkg=./internal/ui/hud -o "$widgets_bin" ./internal/ui/hud
fi
review_bin="$work/hud-review.test"
review_test=""
case "$mode" in
	hud-states) review_test=TestLiveHUDStates ;;
	hud-panels) review_test=TestLiveHUDPanels ;;
	hud-controls) review_test=TestLiveHUDControls ;;
	hud-perf) review_test=TestLiveHUDPerf ;;
esac
if [[ -n $review_test ]]; then
	go test -c -o "$review_bin" ./internal/ui/hud
fi

# The distro sway binary carries cap_sys_nice which containers refuse to exec;
# a private copy drops the file capability (no extra privileges are added).
install -m 0700 "$(command -v sway)" "$work/sway"
SWAY_BIN="$work/sway"

# One scale-2 output for M1: a single target keeps focus and capture
# deterministic. A second output is one config line away when needed.
OUTPUT=HEADLESS-1
SCALE=2
SIZE=1600x1000

export XDG_RUNTIME_DIR="$work/xdg"
mkdir -m 0700 -p "$XDG_RUNTIME_DIR"
export FAZAI_SOCKET="$work/fazai.sock"
unset SWAYSOCK DISPLAY WAYLAND_DISPLAY WAYLAND_SOCKET # anything inherited must not leak in

wait_file() { # path, budget in seconds, description
	local deadline=$((SECONDS + $2))
	until [[ -e $1 ]]; do
		((SECONDS < deadline)) || die "$3 never appeared"
		sleep 0.1
	done
}

state() { "$BIN" ctl status 2>/dev/null || true; }

conv_id() {
	local st
	st=$(state)
	if [[ $st =~ \"conversation\":\"([^\"]+)\" ]]; then
		printf '%s' "${BASH_REMATCH[1]}"
	fi
}

wait_state() { # wanted state, budget in seconds
	local deadline=$((SECONDS + $2)) st=""
	while :; do
		st=$(state)
		if [[ $st == *"\"state\":\"$1\""* ]]; then
			return 0
		fi
		((SECONDS < deadline)) || die "state $1 not reached within $2s (last: $st)"
		sleep 0.2
	done
}

emit_png() { # scene name, file path
	local scene=$1 f=$2
	if [[ ! -s $f ]]; then
		echo "live-capture: empty PNG for scene $scene" >&2
		return 1
	fi
	if [[ $(head -c 4 "$f") != $'\x89PNG' ]]; then
		echo "live-capture: malformed PNG for scene $scene" >&2
		return 1
	fi
	if [[ -n ${FAZAI_CAPTURE_DIR:-} ]]; then
		mkdir -p "$FAZAI_CAPTURE_DIR"
		cp "$f" "$FAZAI_CAPTURE_DIR/$scene.$OUTPUT.png"
	fi
	printf '### FAZAI-PNG-BEGIN scene=%s output=%s scale=%s\n' "$scene" "$OUTPUT" "$SCALE"
	base64 -w0 "$f"
	printf '\n### FAZAI-PNG-END\n'
}

capture() { # scene name
	local f="$work/$1.$OUTPUT.png" err=""
	if ! err=$(timeout 10 grim -o "$OUTPUT" "$f" 2>&1); then
		die "grim failed for scene $1: $err"
	fi
	emit_png "$1" "$f" || die "capture failed for scene $1"
}

# --- sway up -----------------------------------------------------------------
WLR_BACKENDS=headless WLR_RENDERER=pixman WLR_LIBINPUT_NO_DEVICES=1 WLR_HEADLESS_OUTPUTS=1 \
	"$SWAY_BIN" --config "$dir/sway-headless.conf" &
sway_pid=$!
kids+=("$sway_pid")

# sway picks wayland-N itself; discover it inside the private runtime.
deadline=$((SECONDS + 15))
until [[ -n ${WAYLAND_DISPLAY:-} ]]; do
	for f in "$XDG_RUNTIME_DIR"/wayland-*; do
		if [[ -S $f && $f != *.lock ]]; then WAYLAND_DISPLAY=${f##*/}; fi
	done
	[[ -n ${WAYLAND_DISPLAY:-} ]] && break
	((SECONDS < deadline)) || die "wayland socket never appeared"
	sleep 0.2
done
export WAYLAND_DISPLAY

deadline=$((SECONDS + 10))
until [[ -n ${SWAYSOCK:-} ]]; do
	for f in "$XDG_RUNTIME_DIR"/sway-ipc.*.sock; do
		if [[ -S $f ]]; then SWAYSOCK=$f; fi
	done
	[[ -n ${SWAYSOCK:-} ]] && break
	((SECONDS < deadline)) || die "sway IPC socket never appeared"
	sleep 0.2
done
export SWAYSOCK

deadline=$((SECONDS + 10))
until swaymsg -t get_outputs 2>/dev/null | grep -q "\"$OUTPUT\""; do
	((SECONDS < deadline)) || die "output $OUTPUT never appeared"
	sleep 0.2
done
swaymsg "output $OUTPUT mode --custom $SIZE scale $SCALE pos 0 0" >/dev/null
swaymsg "focus output $OUTPUT" >/dev/null
sleep 0.5 # let the output finish configuring before anything maps

capture smoke
if [[ $mode == smoke ]]; then exit 0; fi

if [[ -n $review_test ]]; then
	review_log="$work/review.log"
	review_status=0
	FAZAI_LIVE_UI=1 FAZAI_LIVE_PRIVATE=1 GSK_RENDERER=cairo \
		"$review_bin" -test.v -test.count=1 -test.timeout=120s \
		-test.run "^${review_test}\$" >"$review_log" 2>&1 || review_status=$?
	cat "$review_log"
	# Verdicts go to stdout, the fd the PNG blocks above went to: a stderr line can land
	# inside a base64 line still draining from the pipe.
	if ((review_status != 0)); then
		echo "live-capture: $review_test failed (exit $review_status)"
		exit 1
	fi
	if ! grep -q "^--- PASS: $review_test " "$review_log"; then
		echo "live-capture: $review_test did not run and pass"
		exit 1
	fi
	echo "live-capture: $mode done"
	exit 0
fi

if [[ $mode == tests || $mode == both ]]; then
	test_caps="$work/test-captures"
	cover_prof="$work/live.cover"
	test_log="$work/tests.log"
	mkdir -p "$test_caps"
	test_status=0
	# TestLiveOverlay and TestLiveNiriOverlay belong to live-outputs.sh and
	# live-niri.sh; an unanchored TestLive would run them here and fail.
	FAZAI_LIVE_UI=1 FAZAI_LIVE_PRIVATE=1 FAZAI_LIVE_OUTPUT="$OUTPUT" \
		FAZAI_TEST_CAPTURE_DIR="$test_caps" GSK_RENDERER=cairo \
		"$test_bin" -test.v -test.count=1 -test.timeout=60s \
		-test.run '^TestLiveGTKHostLifecycle$' \
		-test.coverprofile="$cover_prof" >"$test_log" 2>&1 || test_status=$?
	cat "$test_log"
	if [[ -s $cover_prof ]]; then
		# Boat merges stdout+stderr by read timing: keep this on stdout so it
		# can't split a PNG base64 line still draining from the pipe.
		echo "live-capture: coverage (internal/ui + internal/ui/hud):"
		go tool cover -func="$cover_prof" 2>&1 || true
	fi
	# Export captured scenes even when the test binary fails so diagnostics
	# survive; a failed export fails the run after the rest was emitted.
	export_failed=0
	shopt -s nullglob
	for f in "$test_caps"/*."$OUTPUT".png; do
		base=${f##*/}
		scene=${base%."$OUTPUT".png}
		emit_png "$scene" "$f" || export_failed=1
	done
	shopt -u nullglob
	((test_status == 0)) || die "live Go tests failed (exit $test_status)"
	grep -q "^--- PASS: TestLiveGTKHostLifecycle " "$test_log" ||
		die "TestLiveGTKHostLifecycle did not run and pass"
	((export_failed == 0)) || die "exporting captured scenes failed"
	if [[ $mode == tests ]]; then
		echo "live-capture: tests done" >&2
		exit 0
	fi
	swaymsg "focus output $OUTPUT" >/dev/null
fi

if [[ $mode == widgets || $mode == both ]]; then
	widgets_cover="$work/widgets.cover"
	widgets_log="$work/widgets.log"
	widgets_status=0
	FAZAI_LIVE_UI=1 FAZAI_LIVE_PRIVATE=1 GSK_RENDERER=cairo \
		"$widgets_bin" -test.v -test.count=1 -test.timeout=60s \
		-test.run '^(TestLiveWidgets|TestOverflows|TestReplyHeights)$' \
		-test.coverprofile="$widgets_cover" >"$widgets_log" 2>&1 || widgets_status=$?
	cat "$widgets_log"
	if [[ -s $widgets_cover ]]; then
		# Same fd as the widget PNG blocks cat'ed above: a stderr line here
		# landed inside base64 at byte 48173 on Boat and broke extraction.
		echo "live-capture: coverage (internal/ui/hud, TestLiveWidgets + TestOverflows + TestReplyHeights):"
		go tool cover -func="$widgets_cover" 2>&1 || true
	fi
	((widgets_status == 0)) || die "live widget tests failed (exit $widgets_status)"
	missing=""
	for wt in TestLiveWidgets TestOverflows TestReplyHeights; do
		grep -q "^--- PASS: $wt " "$widgets_log" || missing+="${missing:+ }$wt"
	done
	[[ -z $missing ]] || die "live widget tests did not run and pass: $missing"
	if [[ $mode == widgets ]]; then
		echo "live-capture: widgets done" >&2
		exit 0
	fi
	swaymsg "focus output $OUTPUT" >/dev/null
fi

# --- daemon + scenes ----------------------------------------------------------
daemon_log="$work/daemon.log"
GSK_RENDERER=cairo "$BIN" --demo 2>"$daemon_log" &
daemon_pid=$!
kids+=("$daemon_pid")
wait_file "$FAZAI_SOCKET" 15 "fazai socket $FAZAI_SOCKET"
deadline=$((SECONDS + 10))
until [[ -n $(state) ]]; do
	((SECONDS < deadline)) || die "fazai ctl never answered"
	sleep 0.2
done

sleep 0.6 # settle past startup mapping
capture hud-idle
"$BIN" ctl show hud || die "ctl show hud failed"
sleep 1.0 # let the entry map and take focus
capture hud-entry
"$BIN" ctl talk start || die "ctl talk start failed"
wait_state listening 8
sleep 1.2 # let partial words reach the HUD
capture hud-listening
"$BIN" ctl talk stop || die "ctl talk stop failed"
wait_state waiting 25
sleep 0.8 # let the banner finish opening
capture hud-approval
"$BIN" ctl approve || die "ctl approve failed"
wait_state done 25
sleep 0.8 # let the reply finish streaming
capture hud-reply

# --- extra ctl flow checks after the fixed scene set --------------------------
"$BIN" ctl talk start || die "ctl talk start (cancel flow) failed"
wait_state listening 8
"$BIN" ctl talk cancel || die "ctl talk cancel failed"
wait_state idle 8

"$BIN" ctl ask "Star the fazai repo" || die "ctl ask (deny flow) failed"
wait_state waiting 25
"$BIN" ctl deny || die "ctl deny failed"
wait_state done 10

"$BIN" ctl ask "Cancel mid turn" || die "ctl ask (cancel flow) failed"
deadline=$((SECONDS + 10))
while :; do
	st=$(state)
	if [[ -n $st && $st != *'"state":"idle"'* && $st != *'"state":"done"'* ]]; then
		break
	fi
	((SECONDS < deadline)) || die "busy state not reached after ctl ask (last: $st)"
	sleep 0.1
done
"$BIN" ctl cancel || die "ctl cancel failed"
wait_state idle 10

prev_conv=$(conv_id)
[[ -n $prev_conv ]] || die "ctl status missing conversation ID before ctl new (last: $(state))"
"$BIN" ctl new || die "ctl new failed"
deadline=$((SECONDS + 5))
while :; do
	cur_conv=$(conv_id)
	if [[ -n $cur_conv && $cur_conv != "$prev_conv" ]]; then
		break
	fi
	((SECONDS < deadline)) || die "ctl new did not change conversation ID from $prev_conv (last: $(state))"
	sleep 0.1
done

kill -TERM "$daemon_pid"
wait "$daemon_pid" || die "fazai --demo exited non-zero on SIGTERM"
kids=("$sway_pid")

echo "live-capture: done" >&2
