#!/bin/bash
# Live niri harness for the click-through overlay (B-M2 2c) on Boat CI. Run it
# through the container so host flags stay behind the opt-in boundary:
#
#   scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-niri.sh [overlay|window|pointer|tray]
#
# niri has no headless backend, so the session nests it as a winit window under a
# private Xvfb (one output), with its own /tmp/fazai-live.*/xdg runtime: nothing
# of the user's desktop is reachable and no display or IPC variable is
# inherited. It then runs ./internal/ui inside the private session:
# ^TestLiveNiriOverlay$ (the default overlay mode), ^TestLiveNiriWindow$
# (window mode), ^TestLiveNiriPassThrough$ (pointer mode, the pass-through
# proof) or ^TestLiveNiriTray$ (tray mode). A run where the test does not pass (including "no tests to
# run" and skips), or that produces no captures, fails. The test binary is
# built with -cover before any private process starts; coverage for the
# packages the mode exercises is printed.
#
# Pointer mode differs in two ways: its niri config is generated from
# niri-headless.kdl plus a window rule that tiles the test's receiving window
# full-width at the output top (under the HUD capsule), and the test runs with
# disposable XDG_CONFIG_HOME, XDG_STATE_HOME and FAZAI_SOCKET inside the private
# session dir. Tray mode uses those disposable homes too, runs only the test
# binary under dbus-run-session after niri is up, and configures the winit output
# at scale 2.
#
# Environment handed to the test (besides GSK_RENDERER=cairo, FAZAI_LIVE_UI=1,
# FAZAI_LIVE_PRIVATE=1, WAYLAND_DISPLAY, XDG_RUNTIME_DIR and NIRI_SOCKET of the
# private niri, plus DBUS_SESSION_BUS_ADDRESS and FAZAI_LIVE_TRAY=1 in tray mode):
#   FAZAI_LIVE_DIR      owned transient dir; write PNGs as <scene>.<output>.png
#   FAZAI_LIVE_LAYOUT   "winit=0,0,1280,800@1 ..." as reported by niri IPC
#   FAZAI_LIVE_OUTPUT   the niri output name, e.g. winit
# Everything in FAZAI_LIVE_DIR is exported as marked blocks on stdout, also when
# the test fails; a malformed PNG, a .png not named for a known output or a
# failed export fails the run. Format as in live-capture.sh:
#   ### FAZAI-PNG-BEGIN scene=<s> output=<o> scale=<n>
#   <one base64 line>
#   ### FAZAI-PNG-END
# Set FAZAI_CAPTURE_DIR to also copy the PNGs into a directory.
set -euo pipefail

log=""
die() {
	echo "live-niri: $*" >&2
	if [[ -n $log && -s $log ]]; then
		echo "live-niri: test log:" >&2
		cat "$log" >&2 || true
	fi
	log="" # printed once; cleanup must not repeat it
	exit 1
}

[[ ${FAZAI_LIVE_UI:-} == 1 ]] || die "set FAZAI_LIVE_UI=1 to run the live niri proof"
dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
mode=${1:-overlay}
if [[ -z ${FAZAI_NIRI_BOUND:-} ]]; then
	export FAZAI_NIRI_BOUND=1
	# A parent may start us with SIGTERM blocked (agent shells do), and the mask is inherited: then
	# timeout, our TERM trap and dbus-run-session's stop of its dbus-daemon would never take effect,
	# leaving private daemons behind. Unblock it for this whole tree before anything starts.
	exec python3 -I -c 'import os, signal, sys; signal.pthread_sigmask(signal.SIG_UNBLOCK, {signal.SIGTERM, signal.SIGINT}); os.execvp(sys.argv[1], sys.argv[1:])' \
		timeout --signal=TERM --kill-after=10s 1200s "$dir/live-niri.sh" "$@"
fi
usage="usage: live-niri.sh [overlay|window|pointer|tray]"
case "$mode" in
	overlay)
		test_name=TestLiveNiriOverlay
		coverpkg=./internal/ui,./internal/ui/canvas,./internal/ui/scene,./internal/ui/uitest
		;;
	window)
		test_name=TestLiveNiriWindow
		coverpkg=./internal/ui,./internal/ui/window,./internal/ui/conversations,./internal/ui/settings,./internal/ui/setup
		;;
	pointer)
		test_name=TestLiveNiriPassThrough
		coverpkg=./internal/ui,./internal/ui/hud,./internal/ui/capture,./internal/ui/window,./internal/tools
		;;
	tray)
		test_name=TestLiveNiriTray
		coverpkg=./internal/ui,./internal/ui/tray
		;;
	*) die "$usage" ;;
esac
(($# <= 1)) || die "$usage"

cd "$dir/../../.." # repo root: internal/ui/testdata -> .

# Anything inherited from the user's session must not leak in.
unset SWAYSOCK I3SOCK DISPLAY WAYLAND_DISPLAY WAYLAND_SOCKET NIRI_SOCKET \
	HYPRLAND_INSTANCE_SIGNATURE FAZAI_SOCKET FAZAI_LIVE_DIR FAZAI_LIVE_TRAY \
	FAZAI_LIVE_LAYOUT FAZAI_LIVE_OUTPUT NIRI_CONFIG XDG_CONFIG_HOME XDG_STATE_HOME
unset DBUS_SESSION_BUS_ADDRESS

for tool in niri Xvfb tr python3 base64 timeout mktemp go; do
	command -v "$tool" >/dev/null || die "$tool isn't installed"
done
if [[ $mode == tray ]]; then
	command -v dbus-run-session >/dev/null || die "dbus-run-session isn't installed"
fi

# --- cleanup: armed before any child starts ------------------------------------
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

# tray_cleanup unmounts FUSE mounts at or below the session tree, deepest first,
# and reports leftover mounts and processes still using the private runtime dir.
tray_cleanup() { # session tree
	python3 -I - "$1" <<'PY'
import os, pathlib, re, subprocess, sys
root = os.fsencode(sys.argv[1].rstrip("/"))
prefix = root + b"/"

def mounts():
    found = []
    with open("/proc/self/mountinfo", "rb") as f:
        for line in f:
            fields = line.split()
            if len(fields) < 5:
                continue
            point = re.sub(rb"\\([0-7]{3})", lambda m: bytes([int(m.group(1), 8)]), fields[4])
            if (point == root or point.startswith(prefix)) and point not in found:
                found.append(point)
    return sorted(found, key=lambda p: (p.count(b"/"), len(p)), reverse=True)

for point in mounts():
    try:
        subprocess.run(["fusermount3", "-u", os.fsdecode(point)], timeout=3)
    except (OSError, subprocess.TimeoutExpired) as err:
        print("live-niri: unmount failed:", os.fsdecode(point), err, file=sys.stderr)

left = mounts()
for point in left:
    print("live-niri: still mounted under session:", os.fsdecode(point), file=sys.stderr)

marker = b"XDG_RUNTIME_DIR=" + root + b"/xdg"
ignore = {os.getpid(), os.getppid()}
survivors = []
for path in pathlib.Path("/proc").glob("[0-9]*/environ"):
    pid = int(path.parent.name)
    if pid in ignore:
        continue
    try:
        if marker in path.read_bytes().split(b"\0"):
            survivors.append(pid)
    except OSError:
        continue
for pid in sorted(survivors):
    print("live-niri: survivor process", pid, "has private runtime dir", file=sys.stderr)
sys.exit(1 if left or survivors else 0)
PY
}

end_session() {
	local tree=$sess
	sess=""
	kill_kids
	[[ -n $tree ]] || return 0
	if [[ $mode == tray ]]; then
		tray_cleanup "$tree" || return 1
	fi
	rm -rf -- "$tree" || return 1
}

cleanup() {
	local status=$?
	trap - EXIT
	# On failure show what niri and the test said, and keep any captured PNGs.
	if ((status != 0)) && [[ -n $sess ]]; then
		local f
		for f in comp.log xvfb.log; do
			if [[ -s $sess/$f ]]; then
				echo "--- $f (tail)" >&2
				tail -n 30 "$sess/$f" >&2 || true
			fi
		done
	fi
	if [[ -n $log && -s $log ]]; then
		echo "live-niri: test log:" >&2
		cat "$log" >&2 || true
	fi
	if [[ -n $log && -d ${caps:-} ]]; then export_pngs "$caps" || true; fi
	end_session || status=1
	rm -rf -- "$build" || status=1
	exit "$status"
}
trap cleanup EXIT
trap 'exit 143' TERM INT # run the EXIT trap even while waiting on a child

# --- helpers -------------------------------------------------------------------
comp_pid=""
alive_or_die() { # pid, name
	kill -0 "$1" 2>/dev/null || die "$2 exited early"
}

wait_for() { # budget in seconds, description, command...
	local deadline=$((SECONDS + $1)) what=$2
	shift 2
	until "$@"; do
		if ((SECONDS >= deadline)); then die "$what never appeared"; fi
		[[ -z $comp_pid ]] || alive_or_die "$comp_pid" niri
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

emit_png() { # scene, output, file
	local scene=$1 o=$2 f=$3
	if [[ ! -s $f ]]; then
		echo "live-niri: empty PNG for scene $scene on $o" >&2
		return 1
	fi
	if [[ $(head -c 4 "$f") != $'\x89PNG' ]]; then
		echo "live-niri: malformed PNG for scene $scene on $o" >&2
		return 1
	fi
	if [[ -n ${FAZAI_CAPTURE_DIR:-} ]]; then
		mkdir -p "$FAZAI_CAPTURE_DIR" && cp "$f" "$FAZAI_CAPTURE_DIR/$scene.$o.png" || {
			echo "live-niri: copying $scene on $o into FAZAI_CAPTURE_DIR failed" >&2
			return 1
		}
	fi
	local b64
	b64=$(base64 -w0 "$f") || { echo "live-niri: base64 failed for $scene on $o" >&2; return 1; }
	printf '### FAZAI-PNG-BEGIN scene=%s output=%s scale=%s\n%s\n### FAZAI-PNG-END\n' \
		"$scene" "$o" "${SCALE[$o]}" "$b64"
}

# export_pngs <dir>: emit every <scene>.<output>.png as a marked block. Anything
# malformed, any png whose output is not in the discovered layout and any emit
# failure fails the export (after the rest was emitted, so diagnostics survive).
exported=0
export_pngs() {
	local f base o bad=0 re='^(.+)\.([A-Za-z0-9_-]+)\.png$'
	exported=0
	shopt -s nullglob
	for f in "$1"/*.png; do
		base=${f##*/}
		if [[ ! $base =~ $re || -z ${SCALE[${BASH_REMATCH[2]}]:-} ]]; then
			echo "live-niri: $base isn't named <scene>.<known output>.png" >&2
			bad=1
			continue
		fi
		o=${BASH_REMATCH[2]}
		if emit_png "${BASH_REMATCH[1]}" "$o" "$f"; then exported=$((exported + 1)); else bad=1; fi
	done
	shopt -u nullglob
	return "$bad"
}

# --- niri session ---------------------------------------------------------------
# The discovered layout is the only geometry source: name, logical rect and real
# scale per output, straight from the compositor's own IPC.
declare -A SCALE
layout=""
FOCUS=""

niri_outputs_py=$(
	cat <<'PY'
import json, sys
outs = json.load(sys.stdin)
for name, o in outs.items():
    lo = o["logical"]
    print("%s %g %g %g %g %g" % (name, lo["x"], lo["y"], lo["width"],
        lo["height"], lo["scale"]))
PY
)

read_layout() {
	local line n x y w h s
	layout=""
	FOCUS=""
	SCALE=()
	while read -r line; do
		read -r n x y w h s <<<"$line"
		SCALE[$n]="$s"
		layout+="${layout:+ }$n=$x,$y,$w,$h@$s"
		[[ -n $FOCUS ]] || FOCUS=$n
	done <<<"$(niri msg --json outputs 2>/dev/null | python3 -I -c "$niri_outputs_py" 2>/dev/null)"
	[[ -n $FOCUS ]]
}

# pointer_kdl writes the pointer mode's niri config: the shared headless base plus
# one window rule. window-rule is a repeatable section (layout is not, so it can't
# be amended by appending); matching the receiver's title makes it a full-width
# column, which puts its button under the HUD capsule at the output top.
pointer_kdl() { # destination
	cat "$dir/niri-headless.kdl" >"$1" || return 1
	cat >>"$1" <<'KDL'

// Test receiver window: tile it across the whole output so its button lies under
// the HUD capsule. Matched by the title TestLiveNiriPassThrough gives the window.
window-rule {
	match title="^fazai-passthrough-receiver$"
	default-column-width { proportion 1.0; }
}
KDL
}

# tray_kdl writes the tray mode's niri config: the shared headless base plus a
# scale-2 winit output. The test requires the compositor to report scale 2; there
# is no fallback while this support is being verified.
tray_kdl() { # destination
	cat "$dir/niri-headless.kdl" >"$1" || return 1
	cat >>"$1" <<'KDL'

output "winit" {
	scale 2.0
}
KDL
}

start_session() {
	# The directory name is what uitest.PrivateWayland requires: /tmp/fazai-live.*/xdg.
	sess=$(mktemp -d /tmp/fazai-live.XXXXXX)
	export XDG_RUNTIME_DIR="$sess/xdg"
	mkdir -m 0700 -p "$XDG_RUNTIME_DIR"
	caps="$sess/captures"
	mkdir -m 0700 "$caps"
	unset WAYLAND_DISPLAY NIRI_SOCKET

	kdl="$dir/niri-headless.kdl"
	case "$mode" in
		pointer)
			kdl="$sess/niri.kdl"
			pointer_kdl "$kdl" || die "writing the pointer-mode niri config failed"
			;;
		tray)
			kdl="$sess/niri.kdl"
			tray_kdl "$kdl" || die "writing the tray-mode niri config failed"
			mkdir -m 0700 "$sess/dbus-services" || die "creating the tray bus servicedir failed"
			cat >"$sess/dbus-session.conf" <<EOF || die "writing the tray-mode bus config failed"
<busconfig>
  <type>session</type>
  <listen>unix:tmpdir=/tmp</listen>
  <auth>EXTERNAL</auth>
  <servicedir>$sess/dbus-services</servicedir>
  <policy context="default">
    <allow send_destination="*"/>
    <allow receive_sender="*"/>
    <allow own="*"/>
  </policy>
</busconfig>
EOF
			;;
	esac

	# -displayfd lets Xvfb pick a free display and report it once it is ready.
	Xvfb -displayfd 9 -nolisten tcp -screen 0 1280x800x24 9>"$sess/xdisplay" >"$sess/xvfb.log" 2>&1 &
	kids+=("$!")
	wait_for 15 "Xvfb display" test -s "$sess/xdisplay"

	# niri without a command nests itself as a winit window on that X display; the
	# display is set for niri alone and not exported to anything else.
	DISPLAY=":$(tr -d '\n' <"$sess/xdisplay")" LIBGL_ALWAYS_SOFTWARE=1 \
		niri -c "$kdl" >"$sess/comp.log" 2>&1 &
	comp_pid=$!
	kids+=("$comp_pid")
	wait_for 20 "niri IPC socket" first_socket 'niri.*.sock'
	export NIRI_SOCKET=$found
	wait_for 15 "wayland socket" first_socket 'wayland-*'
	WAYLAND_DISPLAY=${found##*/}
	export WAYLAND_DISPLAY

	wait_for 15 "niri output layout" read_layout
}

# --- test run ---------------------------------------------------------------------
# Compiled before any private process starts, so a cold gotk4 build can't eat
# the session's budgets.
go test -c -cover -coverpkg="$coverpkg" -o "$build/ui.test" ./internal/ui ||
	die "compiling ./internal/ui failed"

start_session
log="$sess/$mode.log"
prof="$sess/$mode.cover"
(
	cd ./internal/ui
	if [[ $mode == pointer || $mode == tray ]]; then
		# Throwaway config, state and socket: the proof never touches the real ones.
		mkdir -m 0700 -p "$sess/config" "$sess/state"
		export XDG_CONFIG_HOME="$sess/config" XDG_STATE_HOME="$sess/state" \
			FAZAI_SOCKET="$sess/fazai.sock"
	fi
	runner=()
	if [[ $mode == tray ]]; then
		export FAZAI_LIVE_TRAY=1 GTK_A11Y=none GIO_USE_VFS=local
		runner=(dbus-run-session --config-file="$sess/dbus-session.conf" --)
	fi
	FAZAI_LIVE_UI=1 FAZAI_LIVE_PRIVATE=1 FAZAI_LIVE_DIR="$caps" \
		FAZAI_LIVE_LAYOUT="$layout" FAZAI_LIVE_OUTPUT="$FOCUS" GSK_RENDERER=cairo \
		exec timeout --signal=TERM --kill-after=10s 150s \
		"${runner[@]}" "$build/ui.test" -test.v -test.count=1 -test.timeout=120s \
		-test.run "^${test_name}\$" -test.coverprofile="$prof"
) >"$log" 2>&1 &
test_pid=$!
kids+=("$test_pid")
status=0
wait "$test_pid" || status=$?
drop_kid "$test_pid" # already reaped; never signal it again
if [[ -s $prof ]]; then
	echo "live-niri: coverage ($mode: $coverpkg):" >&2
	go tool cover -func="$prof" >&2 || true
fi
# Export captured frames even when the test fails so diagnostics survive; a bad
# export fails the run too, but never hides the test's own verdict.
failed=""
export_pngs "$caps" || failed="exporting captured frames failed"
if [[ $mode == tray ]] && grep -Eq "dbus-daemon\[[0-9]+\]:.* (Activating service name=|Successfully activated service )" "$log"; then
	failed="private bus activated a D-Bus service${failed:+; $failed}"
fi
if ((status != 0)); then
	failed="$test_name failed (exit $status)${failed:+; $failed}"
elif ! grep -q "^--- PASS: $test_name " "$log"; then
	failed="$test_name did not run and pass (no matching test, or it skipped)${failed:+; $failed}"
elif ((exported == 0)); then
	failed="$test_name passed but produced no captures${failed:+; $failed}"
fi
# On failure die with the session still up: die() prints the test log, and the
# EXIT cleanup tails comp.log/xvfb.log before tearing everything down.
[[ -z $failed ]] || die "$failed"
cat "$log" # the test's own output, once
log="" # success: nothing left for cleanup to print
end_session
echo "live-niri: done" >&2
