#!/bin/bash
# Parent-only real-agent live verification in a private nested niri. Run from
# the repository root (the parent orchestrator is the only intended caller):
#
#   FAZAI_LIVE_AGENT=claude cmd/fazai/testdata/live-agents-niri.sh
#
# FAZAI_LIVE_AGENT is claude (default), codex or opencode. Optional:
#   FAZAI_LIVE_AGENT_MODEL=<backend model id>
#   FAZAI_LIVE_AGENT_EFFORT=<low|medium|high|xhigh|max>
#   FAZAI_LIVE_TEST_TIMEOUT=420s   # bound for the test binary itself
#   FAZAI_LIVE_TEST_BIN=/absolute/path/to/fazai.test
#
# Without FAZAI_LIVE_TEST_BIN the parent script itself builds ./cmd/fazai into
# the private tree with go test -c. That cold GTK build can take several
# minutes. When FAZAI_LIVE_TEST_BIN is supplied it must be an absolute, clean,
# regular, executable, non-symlink file; it is only executed and is never
# removed or otherwise cleaned up by this script.
#
# The script preserves the login-source environment (HOME, CODEX_HOME,
# XDG_DATA_HOME, XDG_CONFIG_HOME, proxy variables and so on). It replaces only
# display/compositor/test IPC state: a unique 0700 work dir is created directly
# inside the verified user tmpfs /run/user/<uid>, marker-proved, and its xdg
# runtime holds the nested compositor's Wayland and niri sockets. Xvfb is only
# the outer display for niri itself; the test and every injected input use the
# private Wayland socket. No inherited WAYLAND_DISPLAY, WAYLAND_SOCKET, DISPLAY,
# NIRI_SOCKET or other compositor socket can reach the test.
#
# Process supervision is delegated to live-agents-niri.py before any session
# child starts. That supervisor uses pidfds and becomes a child subreaper: it
# never signals a reused numeric pid, never signals an already reaped test
# child, bounds startup/run/shutdown, loudly reports survivors, and removes only
# the exact verified private tree when cleanup is clean. The test writes no
# screenshots or audio; its output is a text-only summary.
set -euo pipefail
umask 077

log_prefix=live-agents-niri
die() {
	echo "$log_prefix: $*" >&2
	exit 1
}

script_dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
repo=$(cd -- "$script_dir/../../.." && pwd -P)

if [[ -z ${FAZAI_AGENTS_LIVE_BOUND:-} ]]; then
	export FAZAI_AGENTS_LIVE_BOUND=1
	# A parent may start us with SIGTERM blocked (agent shells do), and the mask is inherited: then
	# timeout, our TERM trap and dbus-run-session's stop of its dbus-daemon would never take effect,
	# leaving private daemons behind. Unblock it for this whole tree before anything starts.
	exec python3 -I -c 'import os, signal, sys; signal.pthread_sigmask(signal.SIG_UNBLOCK, {signal.SIGTERM, signal.SIGINT}); os.execvp(sys.argv[1], sys.argv[1:])' \
		timeout --signal=TERM --kill-after=10s 1200s "$script_dir/live-agents-niri.sh" "$@"
fi
(($# == 0)) || die "usage: cmd/fazai/testdata/live-agents-niri.sh (select with FAZAI_LIVE_AGENT)"

# Inherited display and compositor sockets are deliberately dropped before any
# private socket is created. Login-source variables are intentionally kept.
unset SWAYSOCK I3SOCK DISPLAY WAYLAND_DISPLAY WAYLAND_SOCKET NIRI_SOCKET \
	HYPRLAND_INSTANCE_SIGNATURE FAZAI_SOCKET FAZAI_TEST_HELPER \
	FAZAI_LIVE_WORK FAZAI_LIVE_TOKEN

tools=(niri Xvfb tr od findmnt stat timeout mktemp python3 readlink)
if [[ -z ${FAZAI_LIVE_TEST_BIN:-} ]]; then
	tools+=(go)
fi
for tool in "${tools[@]}"; do
	command -v "$tool" >/dev/null || die "$tool isn't installed"
done

if [[ -n ${FAZAI_LIVE_TEST_BIN:-} ]]; then
	[[ ${FAZAI_LIVE_TEST_BIN} == /* ]] || die "FAZAI_LIVE_TEST_BIN is not absolute"
	[[ $(readlink -m -- "$FAZAI_LIVE_TEST_BIN") == "$FAZAI_LIVE_TEST_BIN" ]] || die "FAZAI_LIVE_TEST_BIN is not a clean canonical path"
	[[ ! -L $FAZAI_LIVE_TEST_BIN && -f $FAZAI_LIVE_TEST_BIN && -x $FAZAI_LIVE_TEST_BIN ]] || die "FAZAI_LIVE_TEST_BIN is not a regular executable non-symlink"
fi

uid=$(id -u)
base=/run/user/$uid
[[ -d $base && ! -L $base ]] || die "$base is not a real directory"
[[ $(stat -c %u "$base") == "$uid" ]] || die "$base is not owned by this user"
[[ $(stat -c %a "$base") == 700 ]] || die "$base mode is not 0700"
fs_type=$(findmnt -T "$base" -no FSTYPE 2>/dev/null || true)
case "$fs_type" in
	tmpfs|ramfs) ;;
	*) die "$base filesystem is $fs_type, not tmpfs/ramfs" ;;
esac

work=$(mktemp -d "$base/fazai-agents-live.XXXXXX")
work_identity=$(stat -c '%u:%a:%d:%i' "$work")
marker_identity=
# Until exec reaches the Python supervisor no session child exists. This trap
# covers only shell-side failure/exec failure; the Python supervisor owns all
# later process and tree cleanup. It removes only the exact inode this shell
# created, and once the marker exists its exact inode/readback must match too.
shell_fallback_status=0
shell_fallback() {
	shell_fallback_status=$?
	trap - EXIT
	remove_ok=0
	if [[ $work == "$base"/fazai-agents-live.* && -d $work && ! -L $work ]] &&
		[[ $(stat -c '%u:%a:%d:%i' "$work" 2>/dev/null || printf missing) == "$work_identity" ]]; then
		remove_ok=1
		if [[ -n $marker_identity ]]; then
			if [[ ! -L $work/marker && -f $work/marker ]] &&
				[[ $(stat -c '%u:%a:%d:%i' "$work/marker" 2>/dev/null || printf missing) == "$marker_identity" ]] &&
				[[ $(cat "$work/marker" 2>/dev/null || printf missing) == "$token" ]]; then
				:
			else
				remove_ok=0
			fi
		fi
	fi
	if ((remove_ok)); then
		rm -rf -- "$work"
	else
		echo "$log_prefix: shell fallback left $work in place because its pinned inode/marker did not verify" >&2
	fi
	exit "$shell_fallback_status"
}
trap shell_fallback EXIT

chmod 700 "$work"
work_identity=$(stat -c '%u:%a:%d:%i' "$work")
[[ ! -L $work && -d $work ]] || die "private work dir is a symlink or missing"
[[ $(stat -c %u "$work") == "$uid" ]] || die "private work dir owner mismatch"
[[ $(stat -c %a "$work") == 700 ]] || die "private work dir mode is not 0700"

token=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
printf '%s\n' "$token" >"$work/marker"
chmod 600 "$work/marker"
[[ ! -L $work/marker && -f $work/marker ]] || die "private marker is not a regular file"
[[ $(stat -c %u "$work/marker") == "$uid" ]] || die "private marker owner mismatch"
[[ $(stat -c %a "$work/marker") == 600 ]] || die "private marker mode is not 0600"
[[ $(cat "$work/marker") == "$token" ]] || die "private marker readback mismatch"
marker_identity=$(stat -c '%u:%a:%d:%i' "$work/marker")

export FAZAI_LIVE_PARENT_REPO=$repo
export FAZAI_LIVE_PARENT_WORK=$work
export FAZAI_LIVE_TOKEN=$token
exec python3 "$script_dir/live-agents-niri.py"
