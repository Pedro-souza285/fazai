#!/usr/bin/env python3
"""pidfd/subreaper supervisor for the parent-only live-agents niri test.

This file is invoked only by live-agents-niri.sh. It intentionally uses no
third-party modules. Process identity is retained as (pid, starttime) plus a
pidfd; numeric pids are never used for signalling after a child has been
reaped, and scans only adopt live children of this subreaper before opening a
pidfd and revalidating their identity.
"""

import ctypes
import errno
import glob
import os
import re
import select
import shutil
import signal
import stat
import subprocess
import sys
import time

PR_SET_CHILD_SUBREAPER = 36
LOG_PREFIX = "live-agents-niri"
SUPERVISION_REQUIRED = (
    (signal, "pidfd_send_signal"),
    (os, "pidfd_open"),
    (os, "waitid"),
    (os, "WEXITED"),
    (os, "WNOHANG"),
    (os, "WNOWAIT"),
    (os, "P_ALL"),
)
SUPERVISION_SUPPORTED = all(hasattr(module, name) for module, name in SUPERVISION_REQUIRED)


class LiveError(Exception):
    pass


libc = ctypes.CDLL(None, use_errno=True)


def pidfd_send_signal(pidfd, sig):
    signal.pidfd_send_signal(pidfd, sig)


def become_subreaper():
    result = libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
    if result != 0:
        err = ctypes.get_errno()
        raise LiveError(f"prctl(PR_SET_CHILD_SUBREAPER): {os.strerror(err)}")


class ProcStat:
    def __init__(self, state, ppid, pgrp, start):
        self.state = state
        self.ppid = ppid
        self.pgrp = pgrp
        self.start = start


def read_proc_stat(pid):
    try:
        with open(f"/proc/{pid}/stat", "r", encoding="ascii") as f:
            data = f.read()
        close_comm = data.rindex(")")
        fields = data[close_comm + 2 :].split()
        if len(fields) < 20:
            return None
        return ProcStat(fields[0], int(fields[1]), int(fields[2]), int(fields[19]))
    except (OSError, ValueError, IndexError):
        return None


def proc_owner(pid):
    try:
        return os.stat(f"/proc/{pid}").st_uid
    except OSError:
        return None


def append_error_once(errors, message):
    if message not in errors:
        errors.append(message)


class Child:
    """A child whose identity is pinned by pid/starttime and a pidfd."""

    def __init__(self, popen, name):
        self.popen = popen
        self.pid = popen.pid
        self.name = name
        st = read_proc_stat(self.pid)
        if st is None:
            raise LiveError(f"{name} pid {self.pid} exited before its identity could be recorded")
        self.start = st.start
        self.owned = proc_owner(self.pid) == os.geteuid()
        self.pidfd = os.pidfd_open(self.pid)
        self.reaped = False
        self.returncode = None

    @classmethod
    def adopt(cls, pid, start, name):
        obj = cls.__new__(cls)
        obj.popen = None
        obj.pid = pid
        obj.name = name
        obj.start = start
        obj.owned = proc_owner(pid) == os.geteuid()
        obj.pidfd = os.pidfd_open(pid)
        obj.reaped = False
        obj.returncode = None
        return obj

    def key(self):
        return (self.pid, self.start)

    def identity(self):
        return f"{self.name}:pid={self.pid}:start={self.start}"

    def _mark_reaped(self, returncode):
        self.reaped = True
        self.returncode = returncode
        if self.pidfd is not None:
            try:
                os.close(self.pidfd)
            except OSError:
                pass
            self.pidfd = None

    def poll(self):
        if self.reaped:
            return self.returncode
        if self.popen is not None:
            rc = self.popen.poll()
            if rc is not None:
                self._mark_reaped(rc)
            return rc
        try:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
        except ChildProcessError:
            self._mark_reaped(self.returncode if self.returncode is not None else 0)
            return self.returncode
        if pid == 0:
            return None
        rc = os.waitstatus_to_exitcode(status)
        self._mark_reaped(rc)
        return rc

    def signal(self, sig, errors):
        if self.reaped or self.pidfd is None:
            return
        if not self.owned:
            append_error_once(errors, f"{self.identity()} is not owned by this user; not signalled")
            return
        try:
            pidfd_send_signal(self.pidfd, sig)
        except OSError as exc:
            if exc.errno not in (errno.ESRCH, errno.EBADF):
                append_error_once(errors, f"signal {self.identity()}: {exc}")


def child_key(pid, start):
    return (pid, start)


def collect_untracked(children):
    """Adopt direct children of this subreaper without trusting stale pids.

    A child of this process cannot have its pid recycled while it is live or an
    unreaped zombie. The pidfd is opened before the second stat revalidation;
    subsequent signals use only that pidfd.
    """
    me = os.getpid()
    try:
        names = os.listdir("/proc")
    except OSError:
        return
    for name in names:
        if not name.isdigit():
            continue
        pid = int(name)
        st = read_proc_stat(pid)
        if st is None or st.ppid != me:
            continue
        key = child_key(pid, st.start)
        if key in children:
            continue
        if st.state in ("Z", "X"):
            # An untracked zombie cannot act and does not need a pidfd. Reap this
            # exact direct child so the definitive waitid proof can reach ECHILD.
            try:
                os.waitpid(pid, os.WNOHANG)
            except ChildProcessError:
                pass
            continue
        try:
            child = Child.adopt(pid, st.start, "detached-descendant")
        except OSError:
            continue
        st2 = read_proc_stat(pid)
        if st2 is None or st2.ppid != me or st2.start != st.start:
            try:
                os.close(child.pidfd)
            except OSError:
                pass
            continue
        children[key] = child


def poll_live(children):
    live = []
    for child in list(children.values()):
        if child.reaped:
            continue
        if child.poll() is None:
            live.append(child)
    return live


def children_remain():
    """Definitive child-existence proof that never reaps a tracked Popen.

    waitid(P_ALL, WNOHANG|WNOWAIT) raises ECHILD only when this process has no
    children at all. Unlike waitpid(-1), WNOWAIT cannot steal the wait status
    of a tracked subprocess, and it also reveals still-running adopted children.
    """
    try:
        os.waitid(os.P_ALL, 0, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        return True
    except ChildProcessError:
        return False


def wait_all(children, budget):
    deadline = time.monotonic() + budget
    while True:
        collect_untracked(children)
        live = poll_live(children)
        if not live and not children_remain():
            return True
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            collect_untracked(children)
            return not poll_live(children) and not children_remain()
        time.sleep(min(0.05, remaining))


def signal_phase(children, sig, budget, errors):
    """Signal every currently known and newly adopted child within one bound."""
    deadline = time.monotonic() + budget
    while True:
        collect_untracked(children)
        live = poll_live(children)
        if not live and not children_remain():
            return True
        for child in live:
            child.signal(sig, errors)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return False
        # wait_all rescans after each reap, so children adopted while this phase
        # waits are discovered and signalled within the same phase deadline.
        if wait_all(children, min(0.1, remaining)):
            return True


def wait_one(child, budget):
    deadline = time.monotonic() + budget
    poller = select.poll()
    poller.register(child.pidfd, select.POLLIN)
    while True:
        rc = child.poll()
        if rc is not None:
            return rc
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError(child.name)
        poller.poll(min(250, int(remaining * 1000)))


def spawn_child(children, argv, name, env=None, cwd=None, stdout=None, pass_fds=(), preexec_fn=None):
    popen = subprocess.Popen(
        argv,
        env=env,
        cwd=cwd,
        stdout=stdout,
        stderr=subprocess.STDOUT if stdout is not None else None,
        stdin=subprocess.DEVNULL,
        close_fds=True,
        start_new_session=True,
        pass_fds=pass_fds,
        preexec_fn=preexec_fn,
    )
    child = Child(popen, name)
    children[child.key()] = child
    return child


def spawn_logged(children, argv, name, log_path, **kwargs):
    with open(log_path, "wb", buffering=0) as log:
        return spawn_child(children, argv, name, stdout=log, **kwargs)


def cleanup_children(children):
    errors = []
    if not children and not SUPERVISION_SUPPORTED:
        return errors, False
    if signal_phase(children, signal.SIGTERM, 2.5, errors):
        return errors, False
    if signal_phase(children, signal.SIGKILL, 3.0, errors):
        return errors, False
    survivors = poll_live(children)
    for child in survivors:
        errors.append(f"SURVIVOR after bounded cleanup: {child.identity()}")
    remain = children_remain()
    if remain and not survivors:
        errors.append("SURVIVOR after bounded cleanup: an adopted child exists but could not be identified")
    return errors, bool(survivors) or remain


def verify_test_bin(path):
    if not path:
        return None
    if not os.path.isabs(path) or os.path.normpath(path) != path or os.path.realpath(path) != path:
        raise LiveError("FAZAI_LIVE_TEST_BIN is not a clean canonical absolute path")
    try:
        st = os.lstat(path)
    except OSError as exc:
        raise LiveError(f"FAZAI_LIVE_TEST_BIN: {exc}") from exc
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode) or not (st.st_mode & 0o111):
        raise LiveError("FAZAI_LIVE_TEST_BIN is not a regular executable non-symlink")
    return path


class TreeIdentity:
    def __init__(self, root, marker):
        self.root_dev = root.st_dev
        self.root_ino = root.st_ino
        self.root_uid = root.st_uid
        self.root_mode = stat.S_IMODE(root.st_mode)
        self.marker_dev = marker.st_dev
        self.marker_ino = marker.st_ino
        self.marker_uid = marker.st_uid
        self.marker_mode = stat.S_IMODE(marker.st_mode)

    def same(self, other):
        return vars(self) == vars(other)


def read_verified_marker(path, st, token):
    """Read the small marker only after proving a regular pinned inode.

    O_NONBLOCK plus a one-second poll makes even a race with an unexpected file
    type bounded; the fstat regular-file/inode check is the actual type proof.
    """
    flags = os.O_RDONLY | os.O_NONBLOCK | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0)
    try:
        fd = os.open(path, flags)
    except OSError as exc:
        raise LiveError(f"open private marker: {exc}") from exc
    try:
        opened = os.fstat(fd)
        if not stat.S_ISREG(opened.st_mode):
            raise LiveError("private marker is not a regular file after open")
        if (opened.st_dev, opened.st_ino) != (st.st_dev, st.st_ino):
            raise LiveError("private marker inode changed while it was opened")
        poller = select.poll()
        poller.register(fd, select.POLLIN)
        if not poller.poll(1000):
            raise LiveError("private marker read timed out")
        data = os.read(fd, 256)
        if data.decode("ascii", "strict").strip() != token:
            raise LiveError("private marker readback mismatch")
    except UnicodeDecodeError as exc:
        raise LiveError("private marker is not ASCII") from exc
    finally:
        os.close(fd)

def verify_private_tree(work, token):
    """Verify the private root/marker and pin their exact inode identity."""
    base = f"/run/user/{os.geteuid()}"
    if os.path.dirname(work) != base or not os.path.basename(work).startswith("fazai-agents-live."):
        raise LiveError("private work dir is not directly inside the verified user runtime")
    try:
        root = os.lstat(work)
        marker_path = os.path.join(work, "marker")
        marker = os.lstat(marker_path)
    except OSError as exc:
        raise LiveError(f"private tree guard: {exc}") from exc
    if stat.S_ISLNK(root.st_mode) or not stat.S_ISDIR(root.st_mode):
        raise LiveError(f"{work} has the wrong object type")
    if stat.S_ISLNK(marker.st_mode) or not stat.S_ISREG(marker.st_mode):
        raise LiveError(f"{marker_path} has the wrong object type")
    if root.st_uid != os.geteuid() or stat.S_IMODE(root.st_mode) != 0o700:
        raise LiveError(f"{work} has unsafe owner or mode")
    if marker.st_uid != os.geteuid() or stat.S_IMODE(marker.st_mode) != 0o600:
        raise LiveError(f"{marker_path} has unsafe owner or mode")
    read_verified_marker(marker_path, marker, token)
    return TreeIdentity(root, marker)


def parse_duration(value, default):
    if not value:
        return default
    match = re.fullmatch(r"([1-9][0-9]*)([smh]?)", value)
    if not match:
        raise LiveError(f"invalid duration {value!r}; use an integer optionally suffixed by s, m or h")
    scale = {"": 1, "s": 1, "m": 60, "h": 3600}[match.group(2)]
    seconds = int(match.group(1)) * scale
    if seconds > 900:
        raise LiveError("test timeout exceeds the outer parent bound")
    return seconds


def clean_socket(path):
    try:
        st = os.lstat(path)
    except OSError:
        return False
    return stat.S_ISSOCK(st.st_mode) and not stat.S_ISLNK(st.st_mode) and st.st_uid == os.geteuid()


def find_socket(xdg, pattern):
    for path in sorted(glob.glob(os.path.join(xdg, pattern))):
        if path.endswith(".lock"):
            continue
        if clean_socket(path):
            return path
    return None


def wait_condition(seconds, description, fn, guards):
    deadline = time.monotonic() + seconds
    while True:
        value = fn()
        if value:
            return value
        for child in guards:
            rc = child.poll()
            if rc is not None:
                raise LiveError(f"{child.name} exited with status {rc} while waiting for {description}")
        if time.monotonic() >= deadline:
            raise LiveError(f"{description} never appeared")
        time.sleep(0.1)


def print_file(path):
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as f:
            data = f.read()
        sys.stdout.write(data)
        if data and not data.endswith("\n"):
            sys.stdout.write("\n")
    except OSError:
        pass


def print_tail(path, lines=40):
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as f:
            tail = f.readlines()[-lines:]
    except OSError:
        return
    if tail:
        print(f"--- {os.path.basename(path)} (tail)", file=sys.stderr)
        sys.stderr.write("".join(tail))


def remove_private_tree(work, token, identity):
    """Remove only the same inode-pinned private tree verified at startup."""
    current = verify_private_tree(work, token)
    if not identity.same(current):
        raise LiveError("private root or marker inode/mode/owner changed; refusing recursive removal")
    shutil.rmtree(work)


def compositor_clean_env(base_env):
    env = dict(base_env)
    for key in (
        "SWAYSOCK",
        "I3SOCK",
        "DISPLAY",
        "WAYLAND_DISPLAY",
        "WAYLAND_SOCKET",
        "NIRI_SOCKET",
        "HYPRLAND_INSTANCE_SIGNATURE",
        "FAZAI_SOCKET",
        "FAZAI_TEST_HELPER",
    ):
        env.pop(key, None)
    return env


def main():
    repo = os.environ.get("FAZAI_LIVE_PARENT_REPO", "")
    work = os.environ.get("FAZAI_LIVE_PARENT_WORK", "")
    token = os.environ.get("FAZAI_LIVE_TOKEN", "")
    children = {}
    tree_identity = None
    status = 1
    test_log = os.path.join(work, "test.log") if work else ""
    test_log_printed = False
    try:
        if not repo or not work or not token:
            raise LiveError("missing parent repository, work dir or private marker token")
        if not SUPERVISION_SUPPORTED:
            raise LiveError("python3 lacks pidfd/waitid support required for safe process supervision")
        tree_identity = verify_private_tree(work, token)
        become_subreaper()
        external_bin = verify_test_bin(os.environ.get("FAZAI_LIVE_TEST_BIN", ""))
        if external_bin:
            testbin = external_bin
        else:
            testbin = os.path.join(work, "fazai.test")
            build = spawn_logged(
                children,
                ["go", "test", "-c", "-o", testbin, "./cmd/fazai"],
                "compile",
                os.path.join(work, "build.log"),
                env=dict(os.environ),
                cwd=repo,
            )
            try:
                rc = wait_one(build, 600)
            except TimeoutError as exc:
                raise LiveError("go test -c ./cmd/fazai timed out") from exc
            if rc != 0:
                raise LiveError(f"go test -c ./cmd/fazai failed with status {rc}")

        xdg = os.path.join(work, "xdg")
        tmp = os.path.join(work, "tmp")
        test_cwd = os.path.join(work, "test-cwd")
        for path in (xdg, tmp, test_cwd):
            os.mkdir(path, 0o700)
            os.chmod(path, 0o700)

        display_path = os.path.join(work, "xdisplay")
        display_fd = os.open(display_path, os.O_RDWR | os.O_CREAT | os.O_TRUNC, 0o600)

        xvfb = spawn_logged(
            children,
            ["Xvfb", "-displayfd", str(display_fd), "-nolisten", "tcp", "-screen", "0", "1280x800x24"],
            "Xvfb",
            os.path.join(work, "xvfb.log"),
            pass_fds=(display_fd,),
        )
        os.close(display_fd)

        def display_number():
            try:
                with open(display_path, "r", encoding="ascii") as f:
                    value = f.read().strip()
                return value if value.isdigit() else None
            except OSError:
                return None

        number = wait_condition(15, "Xvfb display", display_number, [xvfb])

        niri_env = compositor_clean_env(os.environ)
        niri_env["DISPLAY"] = ":" + number
        niri_env["LIBGL_ALWAYS_SOFTWARE"] = "1"
        niri_env["XDG_RUNTIME_DIR"] = xdg
        niri = spawn_logged(
            children,
            ["niri", "-c", os.path.join(repo, "internal/ui/testdata/niri-headless.kdl")],
            "niri",
            os.path.join(work, "comp.log"),
            env=niri_env,
        )
        niri_socket = wait_condition(20, "niri IPC socket", lambda: find_socket(xdg, "niri.*.sock"), [niri])
        wayland_socket = wait_condition(15, "private Wayland socket", lambda: find_socket(xdg, "wayland-*"), [niri])
        time.sleep(0.5)  # let the nested output finish configuring before clients map

        test_env = compositor_clean_env(os.environ)
        test_env.update(
            {
                "FAZAI_LIVE_AGENTS": "1",
                "FAZAI_LIVE_WORK": work,
                "FAZAI_LIVE_TOKEN": token,
                "FAZAI_SOCKET": os.path.join(work, "fazai.sock"),
                "GSK_RENDERER": "cairo",
                "XDG_RUNTIME_DIR": xdg,
                "NIRI_SOCKET": niri_socket,
                "WAYLAND_DISPLAY": wayland_socket,
                "TMPDIR": tmp,
            }
        )
        test_budget = parse_duration(os.environ.get("FAZAI_LIVE_TEST_TIMEOUT", "420s"), 420)
        test = spawn_logged(
            children,
            [testbin, "-test.run", "^TestLiveAgents$", "-test.v"],
            "test",
            test_log,
            env=test_env,
            cwd=test_cwd,
        )
        try:
            rc = wait_one(test, test_budget)
        except TimeoutError as exc:
            raise LiveError(f"live agent test exceeded its bounded {test_budget}s run") from exc
        print_file(test_log)
        test_log_printed = True
        if rc != 0:
            raise LiveError(f"live agent test exited with status {rc}")
        try:
            with open(test_log, "r", encoding="utf-8", errors="replace") as f:
                log_text = f.read()
        except OSError as exc:
            raise LiveError(f"read live test log: {exc}") from exc
        if not re.search(r"^--- PASS: TestLiveAgents", log_text, re.MULTILINE):
            raise LiveError("live agent test did not pass; a skip is a parent-gate failure")
        print(f"{LOG_PREFIX}: done ({os.environ.get('FAZAI_LIVE_AGENT', 'claude')})", file=sys.stderr)
        status = 0
    except (LiveError, OSError) as exc:
        print(f"{LOG_PREFIX}: {exc}", file=sys.stderr)
    finally:
        cleanup_errors, survivors = cleanup_children(children)
        for error in cleanup_errors:
            print(f"{LOG_PREFIX}: {error}", file=sys.stderr)
        if cleanup_errors or survivors:
            status = 1
        if tree_identity is not None:
            if not test_log_printed and os.path.exists(test_log):
                print_file(test_log)
            if status != 0:
                for name in ("comp.log", "xvfb.log", "build.log"):
                    print_tail(os.path.join(work, name))
        if tree_identity is None:
            print(f"{LOG_PREFIX}: private tree left in place because its initial guard did not pass", file=sys.stderr)
        elif survivors or cleanup_errors:
            print(f"{LOG_PREFIX}: private tree left in place because process cleanup was not clean", file=sys.stderr)
        else:
            try:
                remove_private_tree(work, token, tree_identity)
            except (LiveError, OSError) as exc:
                print(f"{LOG_PREFIX}: cleanup private tree: {exc}", file=sys.stderr)
                status = 1
    return status


def termination(signum, _frame):
    raise SystemExit(128 + signum)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, termination)
    signal.signal(signal.SIGINT, termination)
    try:
        sys.exit(main())
    except LiveError as exc:
        print(f"{LOG_PREFIX}: {exc}", file=sys.stderr)
        sys.exit(1)
