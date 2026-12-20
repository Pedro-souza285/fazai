#!/bin/bash
# Live multi-output harness for the click-through overlay (B-M2 2b/2c) on Boat CI.
# Run it through the container so host flags stay behind the opt-in boundary:
#
#   scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-outputs.sh \
#       [smoke|canvas|overlay|conversations|settings|setup|pages|window|shell|pointer|both]
#
# Every session boots its own private headless sway (software renderer, no input
# devices, three outputs) in a fresh /tmp/fazai-live.*/xdg runtime, so nothing
# of the user's desktop is reachable. Logical layout (x,y,w,h @scale):
#
#   HEADLESS-3  -1024,0,1024,768 @1   negative origin
#   HEADLESS-1      0,0, 800,500 @2   1600x1000 pixels, the focused output
#   HEADLESS-2    800,0,1280,800 @1
#
# Heights differ, so the seams at x=0 and x=800 are shared only for y<500 and
# open below. Modes:
#   smoke    sway + grim self-check, no Go build, no fazai, no input: verifies the
#            three geometries via get_outputs, grabs all three, disables HEADLESS-3
#            and verifies the remaining two.
#   canvas         ./internal/ui/canvas        ^TestLiveCanvas$
#   overlay        ./internal/ui               ^TestLiveOverlay$
#   window         ./internal/ui               ^TestLiveWindow$
#   pointer        ./internal/ui/capture/pointergtk and ./internal/ui/hud
#                  frame-barrier, real-pointer input-region and HUD restore tests
#   interaction    ./internal/ui               ^TestLiveInteraction$ (real keys and
#                  pointer through a virtual keyboard and pointer, warmed before the
#                  window maps; keyboard and focus of the window and its pages)
#   ime            ./internal/ui/hud           ^TestLiveIME$ (at least 2 PNGs)
#   shell          ./internal/ui/window        ^TestLiveShell$ (the window shell with fake
#                  pages; at least 4 PNGs)
#   conversations  ./internal/ui/conversations ^TestLiveConversations$
#   settings       ./internal/ui/settings      ^TestLiveSettings$ and ^TestLiveSettingsPicker$
#   setup          ./internal/ui/setup         ^TestLiveSetup$
#   pages          conversations, settings and setup: all three binaries are
#                  built before the first compositor starts, then each runs in
#                  a fresh session (settings runs the page and picker in separate
#                  processes)
#   both     canvas then overlay, each in a fresh runtime with all outputs clean.
# A run where the named test does not pass (including "no tests to run" and
# skips) fails; the page and window modes also fail when they export no PNG, and the
# shell mode when it exports fewer than 4.
# Test binaries are built with -cover before any sway starts and get function
# coverage printed for the packages each mode instruments.
#
# Environment handed to the tests (besides GSK_RENDERER=cairo, FAZAI_LIVE_UI=1,
# FAZAI_LIVE_PRIVATE=1, WAYLAND_DISPLAY, XDG_RUNTIME_DIR and SWAYSOCK of the
# private sway, so tests can hotplug with `swaymsg output HEADLESS-N disable`):
#   FAZAI_LIVE_DIR      owned transient dir; write PNGs as <scene>.HEADLESS-N.png
#   FAZAI_LIVE_LAYOUT   "HEADLESS-1=0,0,800,500@2 HEADLESS-2=800,0,1280,800@1 ..."
#   FAZAI_LIVE_OUTPUT   HEADLESS-1, the focused output
# Everything in FAZAI_LIVE_DIR is exported as marked blocks on stdout, also when
# the tests fail; a malformed PNG, a .png not named for a known output or a
# failed export fails the run. Format as in live-capture.sh:
#   ### FAZAI-PNG-BEGIN scene=<s> output=<o> scale=<n>
#   <one base64 line>
#   ### FAZAI-PNG-END
# Decode with the uitest TestExtractLog flow described in live-capture.sh. Set
# FAZAI_CAPTURE_DIR to also copy the PNGs into a directory.
set -euo pipefail

log=""
die() {
	echo "live-outputs: $*" >&2
	if [[ -n $log && -s $log ]]; then
		echo "live-outputs: test log:" >&2
		cat "$log" >&2 || true
	fi
	log="" # printed once; cleanup must not repeat it
	exit 1
}

[[ ${FAZAI_LIVE_UI:-} == 1 ]] || die "set FAZAI_LIVE_UI=1 to run live output captures"
dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ -z ${FAZAI_OUTPUTS_BOUND:-} ]]; then
	export FAZAI_OUTPUTS_BOUND=1
	exec timeout --signal=TERM --kill-after=10s 1500s "$dir/live-outputs.sh" "$@"
fi
mode=${1:-both}
usage="usage: live-outputs.sh [smoke|canvas|overlay|conversations|settings|setup|pages|window|interaction|ime|shell|pointer|both]"
case "$mode" in
	smoke|canvas|overlay|conversations|settings|setup|pages|window|interaction|ime|shell|pointer|both) ;;
	*) die "$usage" ;;
esac
(($# <= 1)) || die "$usage"

cd "$dir/../../.." # repo root: internal/ui/testdata -> .

# Anything inherited from the user's session must not leak in.
unset SWAYSOCK I3SOCK DISPLAY WAYLAND_DISPLAY WAYLAND_SOCKET NIRI_SOCKET \
	HYPRLAND_INSTANCE_SIGNATURE FAZAI_SOCKET FAZAI_LIVE_DIR

for tool in sway swaymsg grim python3 base64 timeout mktemp install; do
	command -v "$tool" >/dev/null || die "$tool isn't installed"
done

# --- layout ---------------------------------------------------------------------
OUTPUTS=(HEADLESS-1 HEADLESS-2 HEADLESS-3)
FOCUS=HEADLESS-1
# The only geometry source: logical "x y width height" and an integer scale per
# output. Pixel modes, positions and the FAZAI_LIVE_LAYOUT string derive from it.
declare -A RECT=([HEADLESS-1]="0 0 800 500" [HEADLESS-2]="800 0 1280 800" [HEADLESS-3]="-1024 0 1024 768")
declare -A SCALE=([HEADLESS-1]=2 [HEADLESS-2]=1 [HEADLESS-3]=1)
# Scale after TestLiveCanvas's rescale step (swaymsg output HEADLESS-2 scale 2), for the
# PNG markers of its scenes named rescaled*.
declare -A RESCALED=([HEADLESS-2]=2)
declare -A PIXELS POS
layout=""
for o in "${OUTPUTS[@]}"; do
	read -r x y w h <<<"${RECT[$o]}"
	PIXELS[$o]="$((w * SCALE[$o]))x$((h * SCALE[$o]))"
	POS[$o]="$x $y"
	layout+="${layout:+ }$o=$x,$y,$w,$h@${SCALE[$o]}"
done

# --- cleanup: armed before any child starts ---------------------------------------
kids=()
sess=""
caps=""
build=$(mktemp -d /tmp/fazai-live-build.XXXXXX)

kill_kids() {
	((${#kids[@]})) || return 0
	kill "${kids[@]}" 2>/dev/null || true
	local alive p
	for _ in $(seq 25); do
		alive=0
		for p in "${kids[@]}"; do
			if kill -0 "$p" 2>/dev/null; then alive=1; fi
		done
		((alive)) || break
		sleep 0.2
	done
	kill -9 "${kids[@]}" 2>/dev/null || true
	wait "${kids[@]}" 2>/dev/null || true # reap, so nothing outlives the session
	kids=()
}

drop_kid() { # pid already waited for
	local p keep=()
	for p in "${kids[@]}"; do
		if [[ $p != "$1" ]]; then keep+=("$p"); fi
	done
	kids=("${keep[@]}")
}

end_session() {
	kill_kids
	if [[ -n $sess ]]; then rm -rf "$sess"; fi
	sess=""
}

cleanup() {
	trap - EXIT
	# Killed mid-test (outer timeout, TERM): keep what the test left behind.
	if [[ -n $log && -s $log ]]; then
		echo "live-outputs: test log:" >&2
		cat "$log" >&2 || true
	fi
	if [[ -n $log && -d ${caps:-} ]]; then export_pngs "$caps" || true; fi
	end_session
	rm -rf "$build"
}
trap cleanup EXIT
trap 'exit 143' TERM INT # run the EXIT trap even while waiting on a child

# --- helpers ------------------------------------------------------------------------
# check_layout <disabled output or ""> <active outputs...>: exactly those outputs
# are active with the expected logical rect and scale, the disabled one is not.
# Python's stdlib parses the IPC JSON: scripts/ci.sh installs python, not jq.
check_py=$(
	cat <<'PY'
import json, sys
off, want = sys.argv[1], sys.argv[2:]
try:
    outs = json.load(sys.stdin)
except ValueError:
    print("get_outputs gave no JSON")
    sys.exit(1)
act = {o["name"]: o for o in outs if o.get("active")}
for w in want:  # "NAME x y width height scale"
    name, *num = w.split()
    exp = [float(v) for v in num]
    o = act.get(name)
    got = None
    if o is not None:
        r = o["rect"]
        got = [float(v) for v in (r["x"], r["y"], r["width"], r["height"], o["scale"])]
    if got != exp:
        print("%s is %s, want %s (x y width height scale)" % (name, got or "inactive or missing", exp))
        sys.exit(1)
if off and off in act:
    print("%s is still active" % off)
    sys.exit(1)
if len(act) != len(want):
    print("%d active outputs, want %d" % (len(act), len(want)))
    sys.exit(1)
PY
)

check_layout() {
	local off=$1 n spec=()
	shift
	for n in "$@"; do spec+=("$n ${RECT[$n]} ${SCALE[$n]}"); done
	last=$(swaymsg -r -t get_outputs 2>/dev/null | python3 -I -c "$check_py" "$off" "${spec[@]}") || return 1
}

wait_layout() { # budget in seconds, then check_layout args
	local deadline=$((SECONDS + $1)) last=""
	shift
	until check_layout "$@"; do
		((SECONDS < deadline)) || die "output layout not reached: $last"
		sleep 0.2
	done
}

emit_png() { # scene, output, file
	local scene=$1 o=$2 f=$3
	if [[ ! -s $f ]]; then
		echo "live-outputs: empty PNG for scene $scene on $o" >&2
		return 1
	fi
	if [[ $(head -c 4 "$f") != $'\x89PNG' ]]; then
		echo "live-outputs: malformed PNG for scene $scene on $o" >&2
		return 1
	fi
	if [[ -n ${FAZAI_CAPTURE_DIR:-} ]]; then
		mkdir -p "$FAZAI_CAPTURE_DIR" && cp "$f" "$FAZAI_CAPTURE_DIR/$scene.$o.png" || {
			echo "live-outputs: copying $scene on $o into FAZAI_CAPTURE_DIR failed" >&2
			return 1
		}
	fi
	local b64 scale=${SCALE[$o]}
	# TestLiveCanvas rescales outputs before its scenes named rescaled*.
	if [[ $scene == rescaled* && -n ${RESCALED[$o]:-} ]]; then scale=${RESCALED[$o]}; fi
	b64=$(base64 -w0 "$f") || { echo "live-outputs: base64 failed for $scene on $o" >&2; return 1; }
	printf '### FAZAI-PNG-BEGIN scene=%s output=%s scale=%s\n%s\n### FAZAI-PNG-END\n' \
		"$scene" "$o" "$scale" "$b64"
}

# export_pngs <dir>: emit every <scene>.HEADLESS-N.png as a marked block. Anything
# malformed, any png that isn't named for a known output and any emit failure fails
# the export (after the rest was emitted, so diagnostics survive). Sets $exported.
exported=0
export_pngs() {
	local f base scene o bad=0 re='^(.+)\.(HEADLESS-[0-9]+)\.png$'
	exported=0
	shopt -s nullglob
	for f in "$1"/*.png; do
		base=${f##*/}
		if [[ ! $base =~ $re ]]; then
			echo "live-outputs: $base isn't named <scene>.HEADLESS-N.png" >&2
			bad=1
			continue
		fi
		scene=${BASH_REMATCH[1]}
		o=${BASH_REMATCH[2]}
		if [[ -z ${SCALE[$o]:-} ]]; then
			echo "live-outputs: $base names unknown output $o" >&2
			bad=1
			continue
		fi
		if emit_png "$scene" "$o" "$f"; then exported=$((exported + 1)); else bad=1; fi
	done
	shopt -u nullglob
	return "$bad"
}

# --- sway session -------------------------------------------------------------------
start_session() {
	# The directory name is what uitest.PrivateWayland requires: /tmp/fazai-live.*/xdg.
	sess=$(mktemp -d /tmp/fazai-live.XXXXXX)
	export XDG_RUNTIME_DIR="$sess/xdg"
	mkdir -m 0700 -p "$XDG_RUNTIME_DIR"
	caps="$sess/captures"
	mkdir -m 0700 "$caps"
	unset SWAYSOCK WAYLAND_DISPLAY

	# The distro sway binary carries cap_sys_nice which containers refuse to exec;
	# a private copy drops the file capability (no extra privileges are added).
	install -m 0700 "$(command -v sway)" "$sess/sway"
	WLR_BACKENDS=headless WLR_RENDERER=pixman WLR_LIBINPUT_NO_DEVICES=1 WLR_HEADLESS_OUTPUTS=${#OUTPUTS[@]} \
		"$sess/sway" --config "$dir/sway-headless.conf" &
	kids+=("$!")

	# sway picks wayland-N itself; discover it inside the private runtime.
	local f deadline=$((SECONDS + 15))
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

	local o
	for o in "${OUTPUTS[@]}"; do
		deadline=$((SECONDS + 10))
		until swaymsg -t get_outputs 2>/dev/null | grep -q "\"$o\""; do
			((SECONDS < deadline)) || die "output $o never appeared"
			sleep 0.2
		done
	done
	for o in "${OUTPUTS[@]}"; do
		swaymsg "output $o mode --custom ${PIXELS[$o]} scale ${SCALE[$o]} pos ${POS[$o]}" >/dev/null ||
			die "configuring $o failed"
	done
	swaymsg "focus output $FOCUS" >/dev/null || die "focusing $FOCUS failed"
	wait_layout 10 "" "${OUTPUTS[@]}"
	sleep 0.5 # let the outputs finish configuring before anything maps
}

# --- test runs ----------------------------------------------------------------------
# build_test <name> <package> <coverpkg>: compiled before any sway so cold builds
# don't eat its budget. COVERED records the instrumented packages for the log.
declare -A COVERED
build_test() {
	COVERED[$1]=$3
	go test -c -cover -coverpkg="$3" -o "$build/$1.test" "$2" ||
		die "compiling $2 failed"
}

# run_test <name> <package> <test> [min PNGs]: min PNGs defaults to 0 (no count
# requirement); the page and window modes pass 1 so an empty capture dir fails, the
# shell mode 4.
run_test() {
	local name=$1 pkg=$2 test=$3 min_pngs=${4:-0} status=0
	start_session
	log="$sess/$name.log"
	local prof="$sess/$name.cover"
	(
		cd "$pkg"
		FAZAI_LIVE_UI=1 FAZAI_LIVE_PRIVATE=1 FAZAI_LIVE_DIR="$caps" FAZAI_TEST_CAPTURE_DIR="$caps" \
			FAZAI_LIVE_LAYOUT="$layout" FAZAI_LIVE_OUTPUT="$FOCUS" GSK_RENDERER=cairo \
			exec timeout --signal=TERM --kill-after=10s 150s \
			"$build/$name.test" -test.v -test.count=1 -test.timeout=120s \
			-test.run "^$test\$" -test.coverprofile="$prof"
	) >"$log" 2>&1 &
	local pid=$!
	kids+=("$pid")
	wait "$pid" || status=$?
	drop_kid "$pid"
	cat "$log"
	if [[ -s $prof ]]; then
		echo "live-outputs: coverage ($name: ${COVERED[$name]}):" >&2
		go tool cover -func="$prof" >&2 || true
	fi
	# Export captured frames even when the tests fail so diagnostics survive; a bad
	# export fails the run too, but never hides the test's own verdict.
	local failed="" export_failed=""
	export_pngs "$caps" || export_failed="; exporting captured frames failed"
	if ((status != 0)); then
		failed="$test failed (exit $status)"
	elif ! grep -q "^--- PASS: $test " "$log"; then
		failed="$test did not run and pass (no matching test, or it skipped)"
	elif ((exported < min_pngs)); then
		failed="$test passed but produced $exported PNGs, want at least $min_pngs"
	fi
	if [[ -z $failed && -n $export_failed ]]; then failed=${export_failed#; }; else failed+=$export_failed; fi
	log=""
	end_session
	[[ -z $failed ]] || die "$failed"
	echo "live-outputs: $name done" >&2
}

smoke() {
	start_session
	local o f err size
	for o in "${OUTPUTS[@]}"; do
		f="$caps/smoke.$o.png"
		# -s is the output's own scale: native pixels, 1600x1000 for HEADLESS-1.
		if ! err=$(timeout 10 grim -s "${SCALE[$o]}" -o "$o" "$f" 2>&1); then
			die "grim failed for $o: $err"
		fi
		size=$(python3 -I -c 'import struct, sys
data = open(sys.argv[1], "rb").read(24)
print("%dx%d" % struct.unpack(">II", data[16:24]))' "$f") || die "reading the PNG size of $f failed"
		[[ $size == "${PIXELS[$o]}" ]] || die "$o capture is $size, want ${PIXELS[$o]}"
	done
	export_pngs "$caps" || die "exporting the smoke captures failed"
	((exported == ${#OUTPUTS[@]})) || die "exported $exported smoke PNGs, want ${#OUTPUTS[@]}"
	swaymsg "output ${OUTPUTS[2]} disable" >/dev/null || die "disabling ${OUTPUTS[2]} failed"
	wait_layout 10 "${OUTPUTS[2]}" "${OUTPUTS[0]}" "${OUTPUTS[1]}"
	end_session
	echo "live-outputs: smoke done" >&2
}

case "$mode" in
	smoke) smoke ;;
	canvas)
		build_test canvas ./internal/ui/canvas ./internal/ui,./internal/ui/canvas
		run_test canvas ./internal/ui/canvas TestLiveCanvas
		;;
	overlay)
		build_test overlay ./internal/ui ./internal/ui,./internal/ui/canvas
		run_test overlay ./internal/ui TestLiveOverlay
		;;
	conversations|settings|setup|pages)
		pages=("$mode")
		if [[ $mode == pages ]]; then pages=(conversations settings setup); fi
		for page in "${pages[@]}"; do
			build_test "$page" "./internal/ui/$page" "./internal/ui/$page"
		done
		for page in "${pages[@]}"; do
			run_test "$page" "./internal/ui/$page" "TestLive${page^}" 1
			if [[ $page == settings ]]; then
				run_test settings ./internal/ui/settings TestLiveSettingsPicker 1
			fi
		done
		;;
	window)
		build_test window ./internal/ui \
			./internal/ui,./internal/ui/window,./internal/ui/conversations,./internal/ui/settings,./internal/ui/setup
		run_test window ./internal/ui TestLiveWindow 1
		;;
	interaction)
		build_test interaction ./internal/ui \
			./internal/ui,./internal/ui/window,./internal/ui/conversations,./internal/ui/settings,./internal/ui/setup
		run_test interaction ./internal/ui TestLiveInteraction 1
		;;
	pointer)
		build_test pointer ./internal/ui/capture/pointergtk ./internal/ui/capture/pointergtk
		build_test hudpointer ./internal/ui/hud ./internal/ui/hud,./internal/ui/capture/pointergtk
		run_test pointer ./internal/ui/capture/pointergtk TestLiveParticipantCommitBarrier
		run_test pointer ./internal/ui/capture/pointergtk TestLiveParticipantInputRegions
		run_test pointer ./internal/ui/capture/pointergtk TestLivePopupPassThrough
		run_test hudpointer ./internal/ui/hud TestLiveHUDPointerRestore
		;;
	ime)
		build_test ime ./internal/ui/hud ./internal/ui/hud
		run_test ime ./internal/ui/hud TestLiveIME 2
		;;
	shell)
		build_test shell ./internal/ui/window ./internal/ui/window
		run_test shell ./internal/ui/window TestLiveShell 4
		;;
	both)
		build_test canvas ./internal/ui/canvas ./internal/ui,./internal/ui/canvas
		build_test overlay ./internal/ui ./internal/ui,./internal/ui/canvas
		run_test canvas ./internal/ui/canvas TestLiveCanvas
		run_test overlay ./internal/ui TestLiveOverlay
		;;
esac
