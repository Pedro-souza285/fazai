#!/bin/bash
# Remote-only live proof for the browser extension bridge. Run through tm-boat on
# an integrated worktree, never locally:
#
#   tm-boat test <integrated worktree> -- env FAZAI_REMOTE_LIVE=1 bash extension/testdata/boat-live.sh
#
# Outer stage (Boat host): build or reuse fazai-ci:latest through scripts/ci.sh,
# derive a test-only image from it with chromium, nodejs/npm and agent-browser@0.37.1
# (no host install, no credentials), then run it unprivileged with the repo at /src
# and the warm Go caches at /fz-go.
# Inner stage (Arch container): build ./cmd/fazai (integrated browser dispatch),
# start a private 0700 XDG_RUNTIME_DIR with headless sway (pixman, copied without
# file capabilities), try nested niri (winit) on that sway and fall back to sway
# for extension-only when niri is unavailable, then run
# TestLiveBrowserExtensionBridge with isolated WAYLAND_DISPLAY/NIRI_SOCKET.
# Every spawned process is tracked, bounded and reaped; the container and its
# compositors are removed on success and failure alike.
set -euo pipefail

log=""
die() {
	echo "boat-live: $*" >&2
	if [[ -n $log && -s $log ]]; then
		echo "boat-live: test log:" >&2
		cat "$log" >&2 || true
	fi
	log="" # printed once; cleanup must not repeat it
	exit 1
}

if [[ ${FAZAI_REMOTE_LIVE:-} != 1 ]]; then
	die "refusing to run without FAZAI_REMOTE_LIVE=1 (remote Boat only; never on a local desktop)"
fi

dir=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
script="$dir/extension/testdata/boat-live.sh"

if [[ -z ${FAZAI_BOAT_BOUND:-} ]]; then
	command -v timeout >/dev/null || die "timeout isn't installed"
	export FAZAI_BOAT_BOUND=1
	exec timeout --signal=TERM --kill-after=10s 2700s bash "$script" "$@"
fi

kids=()
declare -A kid_start=()

proc_fields() { # pid; sets p_state, p_pgrp, p_start from /proc/pid/stat
	local s rest
	local -a f
	[[ -r /proc/$1/stat ]] || return 1
	s=$(<"/proc/$1/stat") || return 1
	rest=${s##*) }
	read -r -a f <<<"$rest"
	((${#f[@]} >= 20)) || return 1
	p_state=${f[0]}
	p_pgrp=${f[2]}
	p_start=${f[19]}
}

track_pid() { # pid just started; remember its starttime for ownership checks
	local pid=$1 st=""
	if proc_fields "$pid"; then st=$p_start; fi
	kid_start[$pid]=$st
	kids+=("$pid")
}

kid_alive() { # pid; true while the tracked process is still that live process
	local pid want
	pid=$1
	want=${kid_start[$pid]:-}
	[[ -n $want ]] || return 1
	proc_fields "$pid" || return 1
	[[ $p_start == "$want" && $p_state != Z ]] || return 1
	return 0
}

signal_kid() { # signal, pid; signal only a tracked, still-owned process/group
	local sig pid want
	sig=$1
	pid=$2
	want=${kid_start[$pid]:-}
	[[ -n $want ]] || return 0
	proc_fields "$pid" || return 0
	[[ $p_start == "$want" ]] || return 0
	if [[ $p_pgrp == "$pid" ]]; then
		# Only signal a group whose leader is still our tracked process; never
		# fall back to a raw PID/group after it has been reaped or its PID reused.
		kill -s "$sig" -- "-$pid" 2>/dev/null || true
	else
		kill -s "$sig" "$pid" 2>/dev/null || true
	fi
}

drop_kid() { # pid already waited for
	local p keep=()
	if ((${#kids[@]})); then
		for p in "${kids[@]}"; do
			if [[ $p != "$1" ]]; then keep+=("$p"); fi
		done
	fi
	kids=("${keep[@]}")
	unset "kid_start[$1]" 2>/dev/null || true
}

kill_kids() {
	((${#kids[@]})) || return 0
	local p i alive
	for p in "${kids[@]}"; do
		signal_kid TERM "$p"
	done
	# Give timeout(1) up to its --kill-after grace to terminate a managed group
	# before escalating to SIGKILL here.
	for ((i = 0; i < 110; i++)); do
		alive=0
		for p in "${kids[@]}"; do
			if kid_alive "$p"; then alive=1; fi
		done
		((alive)) || break
		sleep 0.2
	done
	for p in "${kids[@]}"; do
		signal_kid KILL "$p"
	done
	wait "${kids[@]}" 2>/dev/null || true # reap, so nothing outlives the script
	kids=()
	kid_start=()
}

stop_kid() { # pid, reaps it and removes it from kids
	local p=$1 i
	signal_kid TERM "$p"
	for ((i = 0; i < 25; i++)); do
		if ! kid_alive "$p"; then break; fi
		sleep 0.2
	done
	signal_kid KILL "$p"
	wait "$p" 2>/dev/null || true
	drop_kid "$p"
}

if [[ ${FAZAI_BOAT_INNER:-} == 1 ]]; then
	# --- inner: inside the unprivileged Arch test container -------------------------
	cd "$dir"
	command -v setsid >/dev/null || die "setsid isn't installed"
	if [[ $(id -u) -eq 0 ]]; then
		die "the live browser test must run unprivileged, not as root"
	fi
	for tool in go sway chromium agent-browser timeout mktemp cat chmod; do
		command -v "$tool" >/dev/null || die "$tool isn't installed"
	done
	[[ -x /usr/bin/chromium ]] || die "/usr/bin/chromium isn't executable"

	work=$(mktemp -d /tmp/fazai-browser-live.XXXXXX)
	chmod 700 "$work"
	cleanup_inner() {
		local status=$? f
		trap - EXIT
		kill_kids
		if ((status != 0)) && [[ -d $work ]]; then
			for f in sway.log niri.log; do
				if [[ -s $work/$f ]]; then
					echo "--- $f (tail)" >&2
					tail -n 40 "$work/$f" >&2 || true
				fi
			done
		fi
		rm -rf "$work"
		exit "$status"
	}
	trap cleanup_inner EXIT
	trap 'exit 143' TERM INT

	run="$work/run"
	mkdir -m 0700 "$run"
	mkdir -m 0700 "$work/home" "$work/config" "$work/state" "$work/cache" "$work/data"
	export XDG_RUNTIME_DIR="$run"
	export HOME="$work/home"
	export XDG_CONFIG_HOME="$work/config"
	export XDG_STATE_HOME="$work/state"
	export XDG_CACHE_HOME="$work/cache"
	export XDG_DATA_HOME="$work/data"
	# Nothing of any real session may leak into the private compositors or test.
	unset SWAYSOCK I3SOCK DISPLAY WAYLAND_DISPLAY WAYLAND_SOCKET NIRI_SOCKET \
		HYPRLAND_INSTANCE_SIGNATURE FAZAI_SOCKET DBUS_SESSION_BUS_ADDRESS \
		XDG_SESSION_TYPE XDG_CURRENT_DESKTOP XDG_SESSION_DESKTOP

	# Build before any private compositor exists, so a cold compile cannot eat the
	# compositor/test wall clock.
	binary="$work/fazai"
	t_build=$SECONDS
	echo "boat-live: building ./cmd/fazai (integrated dispatch)"
	build_status=0
	setsid timeout --signal=TERM --kill-after=10s 1500s go build -o "$binary" ./cmd/fazai \
		>"$work/build.log" 2>&1 &
	build_pid=$!
	track_pid "$build_pid"
	wait "$build_pid" || build_status=$?
	drop_kid "$build_pid"
	if ((build_status != 0)); then
		if [[ -s $work/build.log ]]; then
			echo "boat-live: build log:" >&2
			cat "$work/build.log" >&2 || true
		fi
		die "building ./cmd/fazai failed (exit $build_status)"
	fi
	[[ -x $binary ]] || die "built binary is missing: $binary"
	echo "boat-live: built $binary in $((SECONDS - t_build))s"

	cat >"$work/sway.conf" <<'EOF'
xwayland disable
default_border none
default_floating_border none
hide_edge_borders both
focus_follows_mouse no
EOF
	cat >"$work/niri.kdl" <<'EOF'
prefer-no-csd
hotkey-overlay {
    skip-at-startup
}
animations {
    off
}
layout {
    gaps 0
    border {
        off
    }
    focus-ring {
        off
    }
}
EOF

	# sway refuses to exec its distro binary in a container when it carries
	# cap_sys_nice; reading and writing a private copy drops the xattrs.
	sway_src=$(command -v sway)
	cat "$sway_src" >"$work/sway"
	chmod 700 "$work/sway"

	first_socket() { # glob under the private runtime; sets $found
		local f
		found=""
		for f in "$run"/$1; do
			if [[ -S $f && $f != *.lock ]]; then
				found=$f
				return 0
			fi
		done
		return 1
	}

	echo "boat-live: starting private headless sway (pixman)"
	t_sway=$SECONDS
	setsid env -u DISPLAY -u WAYLAND_DISPLAY -u WAYLAND_SOCKET -u NIRI_SOCKET \
		-u SWAYSOCK -u I3SOCK -u HYPRLAND_INSTANCE_SIGNATURE -u WLR_BACKENDS -u WLR_RENDERER \
		PATH="$PATH" HOME="$HOME" XDG_RUNTIME_DIR="$run" XDG_CONFIG_HOME="$XDG_CONFIG_HOME" \
		LANG=C.UTF-8 WLR_BACKENDS=headless WLR_RENDERER=pixman WLR_HEADLESS_OUTPUTS=1 \
		WLR_LIBINPUT_NO_DEVICES=1 "$work/sway" --config "$work/sway.conf" \
		>"$work/sway.log" 2>&1 &
	sway_pid=$!
	track_pid "$sway_pid"

	sway_display=""
	sway_ipc=""
	sway_deadline=$((SECONDS + 30))
	while ((SECONDS < sway_deadline)); do
		if ! kid_alive "$sway_pid"; then
			die "headless sway exited during startup"
		fi
		if [[ -z $sway_display ]] && first_socket 'wayland-*'; then
			sway_display=${found##*/}
		fi
		if [[ -z $sway_ipc ]] && first_socket 'sway-ipc.*.sock'; then
			sway_ipc=$found
		fi
		if [[ -n $sway_display && -n $sway_ipc ]]; then break; fi
		sleep 0.2
	done
	[[ -n $sway_display && -n $sway_ipc ]] || die "headless sway never became ready (display ${sway_display:-none}, ipc ${sway_ipc:-none})"
	if command -v swaymsg >/dev/null 2>&1; then
		for ((i = 0; i < 50; i++)); do
			if SWAYSOCK="$sway_ipc" timeout 5s swaymsg -s "$sway_ipc" -t get_outputs >/dev/null 2>&1; then
				break
			fi
			sleep 0.1
		done
		if ! SWAYSOCK="$sway_ipc" timeout 5s swaymsg -s "$sway_ipc" 'output HEADLESS-1 mode --custom 1280x800' >/dev/null 2>&1; then
			echo "boat-live: warning: could not set the sway output size; keeping the default" >&2
		else
			sleep 0.5 # let the output finish configuring before anything maps
		fi
	fi
	echo "boat-live: headless sway ready display=$sway_display in $((SECONDS - t_sway))s"

	# Prefer nested niri (winit) on the private headless sway; fall back to sway
	# for the extension-only bridge proof when niri cannot start in the container.
	wayland_display=$sway_display
	niri_socket=""
	niri_pid=""
	if command -v niri >/dev/null 2>&1; then
		echo "boat-live: trying nested niri winit on the private sway"
		t_niri=$SECONDS
		setsid env -u DISPLAY -u NIRI_SOCKET -u SWAYSOCK -u I3SOCK \
			-u HYPRLAND_INSTANCE_SIGNATURE -u WLR_BACKENDS -u WLR_RENDERER \
			-u WLR_HEADLESS_OUTPUTS -u WLR_LIBINPUT_NO_DEVICES -u WAYLAND_SOCKET \
			PATH="$PATH" HOME="$HOME" XDG_RUNTIME_DIR="$run" XDG_CONFIG_HOME="$XDG_CONFIG_HOME" \
			LANG=C.UTF-8 WAYLAND_DISPLAY="$sway_display" LIBGL_ALWAYS_SOFTWARE=1 \
			niri -c "$work/niri.kdl" >"$work/niri.log" 2>&1 &
		niri_pid=$!
		track_pid "$niri_pid"

		niri_sock=""
		niri_display=""
		niri_ready=0
		niri_deadline=$((SECONDS + 25))
		while ((SECONDS < niri_deadline)); do
			if ! kid_alive "$niri_pid"; then break; fi
			if [[ -z $niri_sock ]]; then
				for f in "$run"/niri.*.sock; do
					if [[ -S $f ]]; then niri_sock=$f; break; fi
				done
			fi
			if [[ -z $niri_display ]]; then
				for f in "$run"/wayland-*; do
					if [[ -S $f && $f != *.lock && ${f##*/} != "$sway_display" ]]; then
						niri_display=${f##*/}
						break
					fi
				done
			fi
			if [[ -n $niri_sock && -n $niri_display ]]; then
				niri_ready=1
				break
			fi
			sleep 0.2
		done
		if ((niri_ready)); then
			niri_socket=$niri_sock
			wayland_display=$niri_display
			echo "boat-live: nested niri ready display=$wayland_display niri_socket=$niri_socket in $((SECONDS - t_niri))s"
		else
			if kid_alive "$niri_pid"; then
				reason="no niri sockets within 25s"
				stop_kid "$niri_pid"
			else
				reason="niri exited early"
				wait "$niri_pid" 2>/dev/null || true
				drop_kid "$niri_pid"
			fi
			niri_pid=""
			echo "boat-live: nested niri unavailable ($reason); falling back to headless sway for extension-only" >&2
			if [[ -s $work/niri.log ]]; then
				echo "--- niri.log (tail)" >&2
				tail -n 20 "$work/niri.log" >&2 || true
			fi
		fi
	else
		echo "boat-live: niri isn't installed; falling back to headless sway for extension-only" >&2
	fi

	runtime=sway
	if [[ -n $niri_socket ]]; then runtime=niri; fi
	t_test=$SECONDS
	echo "boat-live: running TestLiveBrowserExtensionBridge (compositor=$runtime, wayland=$wayland_display, niri_socket=${niri_socket:-none}, chromium=/usr/bin/chromium, binary=$binary)"
	log="$work/test.log"
	status=0
	setsid env -u DISPLAY -u SWAYSOCK -u I3SOCK -u HYPRLAND_INSTANCE_SIGNATURE \
		-u WAYLAND_SOCKET -u DBUS_SESSION_BUS_ADDRESS \
		PATH="$PATH" HOME="$HOME" XDG_RUNTIME_DIR="$run" \
		XDG_CONFIG_HOME="$XDG_CONFIG_HOME" XDG_STATE_HOME="$XDG_STATE_HOME" \
		XDG_CACHE_HOME="$XDG_CACHE_HOME" XDG_DATA_HOME="$XDG_DATA_HOME" \
		LANG=C.UTF-8 LIBGL_ALWAYS_SOFTWARE=1 \
		WAYLAND_DISPLAY="$wayland_display" NIRI_SOCKET="$niri_socket" \
		FAZAI_LIVE_BROWSER=1 \
		FAZAI_BROWSER_BINARY="$binary" \
		FAZAI_BROWSER_EXECUTABLE=/usr/bin/chromium \
		FAZAI_LIVE_CONTAINER=1 \
		timeout --signal=TERM --kill-after=10s 420s \
		go test -v -count=1 -timeout 6m -run '^TestLiveBrowserExtensionBridge$' ./internal/browser \
		>"$log" 2>&1 &
	test_pid=$!
	track_pid "$test_pid"
	wait "$test_pid" || status=$?
	drop_kid "$test_pid"
	echo "boat-live: TestLiveBrowserExtensionBridge exited $status after $((SECONDS - t_test))s"

	if ((status != 0)); then
		die "TestLiveBrowserExtensionBridge failed (exit $status) after $((SECONDS - t_test))s"
	fi
	if ! grep -q '^--- PASS: TestLiveBrowserExtensionBridge ' "$log"; then
		die "TestLiveBrowserExtensionBridge did not run and pass (missing test or skipped)"
	fi
	if ! kid_alive "$sway_pid"; then
		die "headless sway died during the test"
	fi
	if [[ -n $niri_socket ]] && ! kid_alive "$niri_pid"; then
		die "nested niri died during the test"
	fi
	cat "$log" # the test's own -v output, once
	log=""
	echo "boat-live: PASS TestLiveBrowserExtensionBridge in $((SECONDS - t_test))s (compositor=$runtime)"
	exit 0
fi

# --- outer: Boat host bootstrap and unprivileged test container --------------------
work=$(mktemp -d /tmp/fazai-boat-live.XXXXXX)
cname="fazai-browser-live-$$-$RANDOM"
docker=(docker)
cleanup_outer() {
	local status=$?
	trap - EXIT
	kill_kids
	timeout 30s "${docker[@]}" rm -f "$cname" >/dev/null 2>&1 || true
	rm -rf "$work"
	exit "$status"
}
trap cleanup_outer EXIT
trap 'exit 143' TERM INT

run_tracked() { # run command tracked in kids; returns its status
	"$@" &
	local pid=$! st=0
	track_pid "$pid"
	wait "$pid" || st=$?
	drop_kid "$pid"
	return "$st"
}

command -v setsid >/dev/null || die "setsid isn't installed"
if ! "${docker[@]}" info >/dev/null 2>&1; then
	docker=(sudo docker)
fi
if ! "${docker[@]}" info >/dev/null 2>&1; then
	die "docker isn't available (tried docker and sudo docker)"
fi
base_image=fazai-ci:latest
if ! "${docker[@]}" image inspect "$base_image" >/dev/null 2>&1; then
	t_base=$SECONDS
	echo "boat-live: base image $base_image is missing; building it with scripts/ci.sh"
	status=0
	run_tracked setsid timeout --signal=TERM --kill-after=10s 900s \
		env FAZAI_CI_CONTAINER=1 "$dir/scripts/ci.sh" true || status=$?
	if ((status != 0)); then
		die "building base image $base_image with scripts/ci.sh failed (exit $status)"
	fi
	echo "boat-live: built $base_image in $((SECONDS - t_base))s"
fi
if ! "${docker[@]}" image inspect "$base_image" >/dev/null 2>&1; then
	die "base image $base_image still isn't present after scripts/ci.sh true"
fi

image=fazai-ci-browser:0.37.1
if ! "${docker[@]}" image inspect "$image" >/dev/null 2>&1; then
	t_img=$SECONDS
	echo "boat-live: building test-only image $image (chromium, nodejs/npm, agent-browser@0.37.1)"
	mkdir -p "$work/empty"
	cat >"$work/Dockerfile" <<'DOCKERFILE'
FROM fazai-ci:latest
RUN pacman -Syu --noconfirm --needed chromium nodejs npm && pacman -Scc --noconfirm
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 PUPPETEER_SKIP_DOWNLOAD=1
RUN npm install -g --no-audit --no-fund agent-browser@0.37.1 && \
    chmod 0755 /usr/lib/node_modules/agent-browser/bin/agent-browser-linux-* && \
    npm cache clean --force
DOCKERFILE
	status=0
	run_tracked setsid timeout --signal=TERM --kill-after=10s 900s \
		"${docker[@]}" build -q -t "$image" -f "$work/Dockerfile" "$work/empty" || status=$?
	if ((status != 0)); then
		die "building test-only image $image failed (exit $status)"
	fi
	echo "boat-live: built $image in $((SECONDS - t_img))s"
else
	echo "boat-live: using existing test-only image $image"
fi

mkdir -p "$HOME/.fz-go"
echo "boat-live: starting unprivileged test container $cname"
t_run=$SECONDS
status=0
run_tracked setsid timeout --signal=TERM --kill-after=20s 2400s \
	"${docker[@]}" run --rm -i --init --name "$cname" \
	--shm-size=1g -v "$dir:/src" -v "$HOME/.fz-go:/fz-go" -w /src \
	--user "$(id -u):$(id -g)" -e HOME=/tmp -e FAZAI_CI_CONTAINER=1 \
	-e GOPATH=/fz-go -e GOCACHE=/fz-go/cache -e "GOFLAGS=-trimpath -buildvcs=false" \
	-e FAZAI_REMOTE_LIVE=1 -e FAZAI_BOAT_INNER=1 -e FAZAI_BOAT_BOUND=1 \
	-e FAZAI_LIVE_CONTAINER=1 \
	"$image" bash /src/extension/testdata/boat-live.sh || status=$?
if ((status != 0)); then
	die "test container failed (exit $status) after $((SECONDS - t_run))s"
fi
echo "boat-live: test container succeeded in $((SECONDS - t_run))s"
