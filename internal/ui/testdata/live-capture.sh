#!/bin/bash
# Live UI capture harness for Boat CI. Run it through the container so host
# flags stay behind the opt-in boundary:
#
#   scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-capture.sh [all|smoke]
#
# It boots one private headless sway (software renderer, no input devices,
# one scale-2 output), focuses that output, starts bin/fazai --demo, drives
# it with `ctl` and snapshots each scene with grim at native scale. `smoke`
# runs only the sway + grim self-check: no fazai, zero injection.
#
# Fixed scene order (each builds on the previous controller state):
#   hud-idle       daemon up, HUD hidden
#   hud-entry      ctl show hud: the typed entry is visible
#   hud-listening  voice capture with partial words on screen
#   hud-approval   pending approval prompt
#   hud-reply      streamed final reply after approving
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

die() { echo "live-capture: $*" >&2; exit 1; }

[[ ${FAZAI_LIVE_UI:-} == 1 ]] || die "set FAZAI_LIVE_UI=1 to run live UI captures"
dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
if [[ -z ${FAZAI_SCENE_BOUND:-} ]]; then
	export FAZAI_SCENE_BOUND=1
	exec timeout --signal=TERM --kill-after=10s 300s "$dir/live-capture.sh" "$@"
fi
smoke_only=0
case "${1:-all}" in
	all) ;;
	smoke) smoke_only=1 ;;
	*) die "usage: live-capture.sh [all|smoke]" ;;
esac
(($# <= 1)) || die "usage: live-capture.sh [all|smoke]"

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
unset SWAYSOCK DISPLAY WAYLAND_DISPLAY # anything inherited must not leak in

wait_file() { # path, budget in seconds, description
	local deadline=$((SECONDS + $2))
	until [[ -e $1 ]]; do
		((SECONDS < deadline)) || die "$3 never appeared"
		sleep 0.1
	done
}

state() { "$BIN" ctl status 2>/dev/null || true; }

wait_state() { # wanted state, budget in seconds
	local deadline=$((SECONDS + $2))
	until [[ $(state) == *"\"state\":\"$1\""* ]]; do
		((SECONDS < deadline)) || die "state $1 not reached within $2s (last: $(state))"
		sleep 0.2
	done
}

capture() { # scene name
	local f="$work/$1.$OUTPUT.png"
	timeout 10 grim -o "$OUTPUT" "$f" || die "grim failed for scene $1"
	[[ -s $f ]] || die "grim produced no frame for scene $1"
	[[ $(head -c 4 "$f") == $'\x89PNG' ]] || die "grim wrote a malformed frame for scene $1"
	if [[ -n ${FAZAI_CAPTURE_DIR:-} ]]; then
		mkdir -p "$FAZAI_CAPTURE_DIR"
		cp "$f" "$FAZAI_CAPTURE_DIR/$1.$OUTPUT.png"
	fi
	printf '### FAZAI-PNG-BEGIN scene=%s output=%s scale=%s\n' "$1" "$OUTPUT" "$SCALE"
	base64 -w0 "$f"
	printf '\n### FAZAI-PNG-END\n'
}

# --- sway up -----------------------------------------------------------------
WLR_BACKENDS=headless WLR_RENDERER=pixman WLR_LIBINPUT_NO_DEVICES=1 WLR_HEADLESS_OUTPUTS=1 \
	"$SWAY_BIN" --config "$dir/sway-headless.conf" &
kids+=("$!")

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
if ((smoke_only)); then exit 0; fi

# --- daemon + scenes ----------------------------------------------------------
[[ -x $BIN ]] || go build -o "$BIN" ./cmd/fazai
GSK_RENDERER=cairo "$BIN" --demo &
kids+=("$!")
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

echo "live-capture: done" >&2
