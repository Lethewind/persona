#!/usr/bin/env python3
import argparse
import concurrent.futures
import collections
import contextlib
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/test"))
import go_partitions  # noqa: E402  (the partitioned packages' split, shared with the release build)
SHARDS = ("node", "managers", "other")
# scripts/ci/affected.sh: the packages a change affects (--packages-file), not a fixed shard.
AFFECTED = "affected"

# Every subprocess this shard starts runs in its own process group (POSIX: start_new_session makes the child a
# session leader whose PGID is its PID), so the whole descendant tree (server_test_env.py -> go test -> compile/link
# workers) can be reaped together on timeout or interruption. The grace period lets a group exit after SIGTERM before
# the SIGKILL backstop. It is longer than server_test_env's own 5s forwarding grace: when the direct child is the
# wrapper, its signal handler first reaps the go group, so the outer wait must outlast that inner sequence.
GROUP_TERM_GRACE_SECONDS = 10.0
# Poll interval while waiting for a process group to empty, and the bounded confirmation wait after SIGKILL (a
# process stuck in uninterruptible IO may take a moment to die even after SIGKILL).
GROUP_POLL_INTERVAL = 0.1
GROUP_KILL_CONFIRM_SECONDS = 5.0
# The conventional timeout exit status: run_grouped returns it after the group has been reaped.
GROUP_TIMEOUT_EXIT = 124
# The warm pre-compile covers only the non-partitioned ("rest") packages; the partitioned giant packages are warmed
# by their own concurrent `go test -list` calls. The defaults grew with the package tree (the managers shard held 169
# packages on 2026-12-07: 166 rest plus internal/assistant, internal/hub and internal/modules/voice), and both budgets
# are overridable with validated positive-integer environment variables for slower gate runners.
DEFAULT_WARM_TIMEOUT_SECONDS = 1200
DEFAULT_LISTING_TIMEOUT_SECONDS = 900
WARM_TIMEOUT_ENV = "PERSONA_SERVER_WARM_TIMEOUT_SECONDS"
LISTING_TIMEOUT_ENV = "PERSONA_SERVER_LISTING_TIMEOUT_SECONDS"


def positive_timeout_seconds(env_name, default):
    """Read a positive-integer seconds override from the environment. An empty value keeps the default; a bad value
    raises instead of silently shrinking or disabling the bound."""
    raw = os.environ.get(env_name)
    if raw is None or not raw.strip():
        return default
    try:
        value = int(raw.strip())
    except ValueError:
        raise ValueError(f"{env_name} must be a positive integer number of seconds, got {raw!r}") from None
    if value <= 0:
        raise ValueError(f"{env_name} must be a positive integer number of seconds, got {raw!r}")
    return value


def warm_timeout_seconds():
    return positive_timeout_seconds(WARM_TIMEOUT_ENV, DEFAULT_WARM_TIMEOUT_SECONDS)


def listing_timeout_seconds():
    return positive_timeout_seconds(LISTING_TIMEOUT_ENV, DEFAULT_LISTING_TIMEOUT_SECONDS)


# Import-time values kept as module constants for callers and tests that read them directly; the helpers re-read the
# environment on every call so an override (and a test patch) takes effect without reloading the module.
WARM_TIMEOUT_SECONDS = warm_timeout_seconds()
LISTING_TIMEOUT_SECONDS = listing_timeout_seconds()

# go test runs a subset of go vet's checks (`go help testflag`, -vet) on each package it tests, once the package has
# compiled, and the package's run waits for it: for internal/assistant that is on the test build's critical path.
# --vetted is the caller saying that its job also runs a full `go vet` over the same packages, test files included,
# for the same GOOS and with no build tag: scripts/ci/affected.sh, and scripts/ci/server.sh with every lane or as a
# lane of a scripts/ci/full.sh run with server-build. Their warm, listing and test commands then pass -vet=off.
# internal/assistant's shard tags only leave test files out (docs/operations/testing.md, "Shard tags for the assistant
# root package's tests"), so each of its groups compiles files that vet has read. go test keeps its vet for --guards'
# packages that are not among them, for every package under --race (the race tag adds files, race_test.go), and when
# PERSONA_GO_TEST_VET is set to anything but empty or 0.
# docs/operations/testing.md, "Test steps without go test's vet".
GO_TEST_VET_ENV = "PERSONA_GO_TEST_VET"


def go_test_vet_off(vetted, race=False):
    """Whether the go test commands of a --vetted run's packages pass -vet=off."""
    return vetted and not race and os.environ.get(GO_TEST_VET_ENV, "0") in ("", "0")


def build_flags(race=False, vet_off=False):
    """The flags a shard's warm, listing and test commands add for --race and for go_test_vet_off."""
    return (("-race",) if race else ()) + (("-vet=off",) if vet_off else ())

# Lane-log phase markers are deliberately plain key=value lines so a memory sample can be aligned to the second:
#   server-shards: phase=list-hub event=start utc=2026-12-08T12:00:00Z
#   server-shards: phase=list-hub event=end utc=2026-12-08T12:01:00Z status=ok elapsed_s=60.123
PHASE_UTC_FORMAT = "%Y-%m-%dT%H:%M:%SZ"


def phase_event(phase, event, **fields):
    timestamp = datetime.now(timezone.utc).strftime(PHASE_UTC_FORMAT)
    suffix = "".join(f" {key}={value}" for key, value in fields.items())
    print(f"server-shards: phase={phase} event={event} utc={timestamp}{suffix}", flush=True)


@contextlib.contextmanager
def phase_span(phase):
    """Print start/end markers for one phase. The yielded dict lets a caller set status (for example timeout) while
    an exception is still reported as error and re-raised."""
    started = time.monotonic()
    outcome = {"status": "ok"}
    phase_event(phase, "start")
    try:
        yield outcome
    except BaseException:
        outcome["status"] = "error"
        raise
    finally:
        phase_event(phase, "end", status=outcome["status"], elapsed_s=f"{time.monotonic() - started:.3f}")


def listing_phase(package, group=None):
    """Stable phase names used by the memory analysis: assistant groups are numbered 0..5, hub and voice have their
    own names, and any other giant package gets a sanitized basename."""
    if package == go_partitions.ASSISTANT_PACKAGE:
        label = getattr(group, "label", group)
        return f"list-assistant-group-{label}" if label is not None else "list-assistant"
    if package == "./internal/hub":
        return "list-hub"
    if package == "./internal/modules/voice":
        return "list-voice"
    stem = package.rstrip("/").rsplit("/", 1)[-1] or "package"
    return "list-" + re.sub(r"[^A-Za-z0-9_.-]+", "_", stem)


def listing_order(packages):
    """Assistant groups first, then hub and voice, then any other partitioned package. Listings run strictly one at
    a time in this order so their compiler peaks cannot add together (the old ThreadPoolExecutor did exactly that
    to assistant, hub and voice)."""
    priority = {go_partitions.ASSISTANT_PACKAGE: 0, "./internal/hub": 1, "./internal/modules/voice": 2}
    return sorted(packages, key=lambda package: priority.get(package, 3))


# Timeout diagnostics keep only the last lines of a phase's output (the package being compiled or listed is usually
# the last thing printed) and cap the total so a noisy build cannot flood the lane log. Output is redacted first:
# gate checkouts live under per-user home directories and subprocess output can carry paths or credential-shaped text.
DIAG_TAIL_MAX_LINES = 40
DIAG_TAIL_MAX_CHARS = 4000
_DIAG_HOME_PATH = re.compile(r"(?i)(/home/|/Users/)[^/\s\"'<>]+")
_DIAG_SECRET = re.compile(
    r"(?i)((?:token|password|passwd|secret|api[_\-]?key|authorization)(?:[\"']?\s*[:=]\s*))[^\s,;\"']+")


def redact_diagnostic(text):
    """Replace the user segment of home-directory paths and credential-shaped values in subprocess output."""
    text = _DIAG_HOME_PATH.sub(lambda match: match.group(1) + "<user>", text)
    text = _DIAG_SECRET.sub(r"\1<redacted>", text)
    return text


def diagnostic_tail(text, max_lines=DIAG_TAIL_MAX_LINES, max_chars=DIAG_TAIL_MAX_CHARS):
    """The bounded, redacted tail of captured phase output for a timeout report."""
    lines = [line.rstrip() for line in (text or "").splitlines() if line.strip()]
    tail = redact_diagnostic("\n".join(lines[-max_lines:]))
    if len(tail) > max_chars:
        tail = "…[earlier output truncated]…\n" + tail[-max_chars:]
    return tail


def _listing_package(command):
    """The package argument of a `go test -list ... <package>` command (its last non-flag argument), so a listing
    timeout diagnostic can name the stuck partitioned package."""
    if command and isinstance(command[-1], str) and not command[-1].startswith("-"):
        return command[-1]
    return None

# Every live process started through spawn_group, so a top-level SIGTERM/SIGINT (for example the outer lane
# timeout signaling this shard's own group) can reap all child groups before the shard dies.
ACTIVE_GROUPS = set()
ACTIVE_GROUPS_LOCK = threading.Lock()
# Re-entry guard for the process signal handler (a second signal must not run the reap sequence twice).
_SIGNAL_REAP_IN_PROGRESS = False


def spawn_group(command, *, cwd=None, stdout=None, stderr=None, stdin=None, env=None, **popen_kwargs):
    """Start command in a dedicated process group on POSIX (start_new_session=True).

    Descendants inherit the group unless they create their own session, which is what lets reap_group collect the
    Go toolchain tree instead of killing only the direct child. The process is tracked in ACTIVE_GROUPS until
    reap_group collects it.
    """
    kwargs = {"cwd": cwd, "stdout": stdout, "stderr": stderr, "stdin": stdin, "env": env}
    kwargs.update(popen_kwargs)
    if os.name == "posix":
        kwargs["start_new_session"] = True
    process = subprocess.Popen(command, **kwargs)
    with ACTIVE_GROUPS_LOCK:
        ACTIVE_GROUPS.add(process)
    return process


def _unregister_process(process):
    """Remove a process from ACTIVE_GROUPS without blocking on the lock.

    A signal handler can interrupt the main thread while it already owns ACTIVE_GROUPS_LOCK (a plain Lock is not
    reentrant), so the discard must never block; a single set.discard under the GIL is atomic enough.
    """
    if ACTIVE_GROUPS_LOCK.acquire(blocking=False):
        try:
            ACTIVE_GROUPS.discard(process)
        finally:
            ACTIVE_GROUPS_LOCK.release()
    else:
        ACTIVE_GROUPS.discard(process)


def group_has_members(pgid):
    """True if the POSIX process group still has any member (signal 0 probe)."""
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        # The group exists but this process may not signal it; for our own children this does not happen.
        return True
    return True


def _wait_group_empty(process, pgid, deadline):
    """Reap the direct child and poll the whole group until it is empty or deadline passes.

    The direct child can exit before its descendants (a `go` driver dying while a compile worker ignores SIGTERM),
    so process.wait() alone is insufficient: the killpg(0) probe tracks every member of the group.
    """
    while time.monotonic() < deadline:
        try:
            process.wait(timeout=GROUP_POLL_INTERVAL)
        except subprocess.TimeoutExpired:
            pass
        if not group_has_members(pgid):
            try:
                process.wait(timeout=0)
            except subprocess.TimeoutExpired:
                pass
            return True
        time.sleep(GROUP_POLL_INTERVAL)
    return not group_has_members(pgid)


def reap_group(process, grace=GROUP_TERM_GRACE_SECONDS):
    """Terminate a process started by spawn_group together with its whole group.

    POSIX: SIGTERM the group, then wait until EVERY group member is gone up to grace (not just the direct child);
    if members remain, SIGKILL the group and poll until the group is confirmed empty. Non-POSIX hosts degrade to
    terminate()/kill() on the direct child. Returns the direct child exit code and is safe to call on an
    already-reaped process.
    """
    try:
        if process.poll() is not None:
            return process.returncode
        if os.name == "posix":
            pgid = process.pid  # start_new_session makes the direct child the group leader with PGID == PID
            try:
                os.killpg(pgid, signal.SIGTERM)
            except ProcessLookupError:
                pass
            if not _wait_group_empty(process, pgid, time.monotonic() + grace):
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                _wait_group_empty(process, pgid, time.monotonic() + GROUP_KILL_CONFIRM_SECONDS)
            try:
                process.wait()
            except subprocess.TimeoutExpired:
                pass
            return process.returncode
        process.terminate()
        try:
            return process.wait(timeout=grace)
        except subprocess.TimeoutExpired:
            process.kill()
            return process.wait()
    finally:
        _unregister_process(process)


def _snapshot_active_groups(signal_context=False):
    """Snapshot tracked processes. In a signal handler never block on ACTIVE_GROUPS_LOCK: the interrupted main
    thread may already hold the non-reentrant lock, and a blocking acquire would deadlock the handler."""
    if not signal_context:
        with ACTIVE_GROUPS_LOCK:
            return list(ACTIVE_GROUPS)
    if ACTIVE_GROUPS_LOCK.acquire(blocking=False):
        try:
            return list(ACTIVE_GROUPS)
        finally:
            ACTIVE_GROUPS_LOCK.release()
    for _ in range(8):
        try:
            return list(ACTIVE_GROUPS)
        except RuntimeError:
            # A worker thread mutated the set during the unlocked copy; retry.
            time.sleep(GROUP_POLL_INTERVAL)
    return []


def reap_all_active_groups(signal_context=False):
    """Reap every tracked group (used by the top-level termination signal handler and tests)."""
    for process in _snapshot_active_groups(signal_context=signal_context):
        try:
            reap_group(process)
        except (OSError, subprocess.SubprocessError):
            pass


def handle_termination_signal(signum, frame):
    """SIGTERM/SIGINT handler for the shard process itself: reap all live child groups, then die by the default
    disposition so the caller (the lane wrapper or a terminal) sees the conventional signal exit."""
    global _SIGNAL_REAP_IN_PROGRESS
    if _SIGNAL_REAP_IN_PROGRESS:
        return
    _SIGNAL_REAP_IN_PROGRESS = True
    try:
        reap_all_active_groups(signal_context=True)
    finally:
        signal.signal(signum, signal.SIG_DFL)
        os.kill(os.getpid(), signum)


def run_grouped(command, *, label="command", timeout=None, cwd=None, stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL, env=None, grace=GROUP_TERM_GRACE_SECONDS):
    """Run command in its own group; on timeout reap the entire group and return GROUP_TIMEOUT_EXIT.

    This replaces subprocess.run(..., timeout=...): that path SIGKILLs only the direct child, which left the wrapper's
    go/compile descendants reparented to init and still consuming memory and the temporary sandbox. Here the timeout
    path reaps the group (SIGTERM, grace, SIGKILL, confirmed empty) and prints one concise diagnostic. The finally
    reaps/unregisters on every exit path, including a BaseException interrupt and normal completion.
    """
    process = spawn_group(command, cwd=cwd, stdout=stdout, stderr=stderr, env=env)
    try:
        try:
            return process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            reap_group(process, grace=grace)
            print(f"server-shards: {label} timed out after {timeout}s; its process group was reaped",
                  file=sys.stderr, flush=True)
            return GROUP_TIMEOUT_EXIT
    finally:
        reap_group(process, grace=grace)


def capture_grouped(command, *, timeout=None, cwd=None, env=None, label="command",
                    grace=GROUP_TERM_GRACE_SECONDS):
    """A check_output(text=True)-style capture whose group is fully reaped on timeout.

    Returns the stdout text. A non-zero exit raises subprocess.CalledProcessError like check_output; a timeout reaps
    the group first and then raises subprocess.TimeoutExpired with the partial stdout attached as ``output`` so the
    caller can print a bounded tail (the listing's stderr stays inherited and streams to the lane log). A reader thread
    drains the stdout pipe so a verbose child cannot block on a full pipe while the wait runs. The finally reaps and
    unregisters on every exit path, including a BaseException interrupt.
    """
    process = spawn_group(command, cwd=cwd, stdout=subprocess.PIPE, stderr=None, env=env)
    chunks = []

    def drain_stdout():
        while True:
            chunk = process.stdout.read(65536)
            if not chunk:
                break
            chunks.append(chunk)

    reader = threading.Thread(target=drain_stdout, daemon=True)
    reader.start()
    try:
        try:
            process.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            reap_group(process, grace=grace)
            reader.join(timeout=5.0)
            partial = b"".join(chunks).decode("utf-8", errors="replace")
            raise subprocess.TimeoutExpired(command, timeout, output=partial) from None
        reader.join(timeout=5.0)
        text = b"".join(chunks).decode("utf-8", errors="replace")
        if process.returncode != 0:
            raise subprocess.CalledProcessError(process.returncode, command, output=text)
        return text
    finally:
        reap_group(process, grace=grace)
        if process.stdout is not None:
            try:
                process.stdout.close()
            except OSError:
                pass


def shard_for(package):
    # modules/voice: the voice module (#13431), in the managers shard as internal/voice was.
    for name in ("node", "hub", "voice", "modules/voice", "assistant"):
        suffix = "/internal/" + name
        if package.endswith(suffix) or suffix + "/" in package:
            return "node" if name == "node" else "managers"
    return "other"


def select_packages(packages, shard):
    if shard not in SHARDS:
        raise ValueError(f"Unknown server shard: {shard}")
    return [package for package in packages if shard_for(package) == shard]


def server_test_env(database_file):
    """The server_test_env.py wrapper shared by partition listing and partition go test runs so both use the exact
    same cleaned environment and GOFLAGS (including -trimpath) and share GOCACHE (#14633)."""
    return [sys.executable, str(ROOT / "scripts/test/server_test_env.py"), "--database-file", database_file, "--"]


def list_test_names(package, database_file, race=False, tags=(), vet_off=False):
    """List the test names of one package/build-tag configuration through server_test_env.py. The caller loops over
    tag groups and uses these names for exact baseline subtraction and partitioning."""
    flags = build_flags(race, vet_off)
    prefix = server_test_env(database_file)

    def run_listing(command, cwd, env):
        return capture_grouped(command, timeout=listing_timeout_seconds(), cwd=cwd, env=env,
                               label=f"list tests of {package}")

    return go_partitions.list_names(ROOT / "server", package, prefix=prefix, flags=flags,
                                    extra_tags=tags, run_listing=run_listing)


def list_patterns(package, database_file, race=False, vet_off=False):
    """List one ordinary (non-tag-group) partitioned package's tests through server_test_env.py so GOCACHE is warmed
    with the matching build action ID before the shard fans out its partition workers. The listing runs through
    capture_grouped so a timeout reaps the wrapper and its go/compile tree instead of killing only the direct child."""
    flags = build_flags(race, vet_off)
    prefix = server_test_env(database_file)

    def run_listing(command, cwd, env):
        return capture_grouped(command, timeout=listing_timeout_seconds(), cwd=cwd, env=env,
                               label=f"list tests of {package}")

    return go_partitions.list_patterns(ROOT / "server", package, prefix=prefix, flags=flags,
                                       run_listing=run_listing)


def warm_packages(packages, shard, database_file, race=False, timeout=None, vet_off=False):
    """Pre-compile a large non-partitioned package set with go test -list ^$ through server_test_env.py so
    cold-GOCACHE runs do not duplicate dependency builds or thrash parallel compilers across concurrent rest batches.

    Only the non-partitioned ("rest") packages belong here: the partitioned giant packages are compiled by the
    serial listing calls in run_main with the same wrapper and flags, so warming them here too compiled each giant
    test binary twice in the same phase and could exhaust the warm budget before the shard's test segment.

    The command runs in its own process group with combined output captured to a temporary file; on timeout
    run_grouped reaps the whole group (the wrapper forwards termination to its own go group, and this outer reap is
    the backstop) and returns GROUP_TIMEOUT_EXIT, after which the last redacted output lines are printed to show the
    package that was stuck. A normal non-zero exit is returned to the caller and stays non-fatal here, matching the
    previous check=False behavior: the later listing/run steps report build errors.
    """
    if timeout is None:
        timeout = warm_timeout_seconds()
    # The managers warmup was measured at 5.5-6.9 GiB with three concurrent package compiles; two keeps the rest
    # phase below the giant-package peak. This does not change the test-runner -p in go_test().
    workers = {"node": 1, "managers": 2, "other": 4, AFFECTED: 3}[shard]
    command = server_test_env(database_file) + [
        "go", "test", *build_flags(race, vet_off), "-p", str(workers), "-list", "^$", *packages]
    with tempfile.TemporaryFile(prefix="persona-warm-") as warm_log:
        status = run_grouped(command, label="warm-packages go test -list", timeout=timeout,
                             cwd=ROOT / "server", stdout=warm_log, stderr=subprocess.STDOUT)
        if status == GROUP_TIMEOUT_EXIT:
            warm_log.seek(0)
            tail = diagnostic_tail(warm_log.read().decode("utf-8", errors="replace"))
            if tail:
                print(f"server-shards: last output of the warm package compile after {timeout}s "
                      f"(redacted, bounded):\n{tail}", file=sys.stderr, flush=True)
    return status


def go_test(shard, database_file, race=False, vet_off=False):
    """The go test command line a shard's processes start with, before their packages."""
    workers = {"node": 1, "managers": 3, "other": 4, AFFECTED: 3}[shard]
    command = [sys.executable, str(ROOT / "scripts/test/server_test_env.py"), "--database-file", database_file,
               "--", "go", "test", "-json", "-p", str(workers), "-count=1", "-timeout=10m"]
    command.extend(build_flags(race, vet_off))
    return command


REST_BATCHES = 4
REST_BATCH_MIN = 24


def rest_batches(packages):
    """Split a large non-partitioned package list round-robin so slow rest packages run across concurrent go test
    processes instead of serializing behind one -p queue."""
    if not packages:
        return []
    if len(packages) < REST_BATCH_MIN:
        return [packages]
    return [packages[i::REST_BATCHES] for i in range(REST_BATCHES)]


def partition_commands(prefix, package, entry):
    """The exact -run commands for one partitioned package. Ordinary packages have a list of patterns; tag-grouped
    packages (assistant) have TagGroupPartitions, whose tags are merged with the caller's GOFLAGS -tags per group."""
    entry = list(entry)
    commands = []
    if entry and all(isinstance(item, str) for item in entry):
        for pattern in entry:
            commands.append(prefix + ["-run", pattern, package])
        return commands
    for group in entry:
        tag_flags = go_partitions.merge_tag_flags((), group.tags) if group.tags else []
        for pattern in group.patterns:
            commands.append(prefix + tag_flags + ["-run", pattern, package])
    return commands


# Outer ci_run bounds for scripts/ci/affected.sh, whose package set varies with the diff instead of being a fixed
# shard. A small closure gets 900 s (still above the old fixed 600 s bound); a run that lists a partitioned giant,
# warms a large rest set or runs the repository guard tests gets 1800 s, the managers shard's
# outer bound in server.sh before #28119. The partitioned set and warm threshold come from the same functions the test run itself uses, so the
# budget cannot drift from what the run actually does. These are kill bounds, not targets: a passing small run is not
# deliberately slowed, and every Go test keeps its own -timeout=10m.
AFFECTED_TEST_BUDGET_SECONDS = 900
AFFECTED_HEAVY_TEST_BUDGET_SECONDS = 1800
AFFECTED_VET_BUDGET_SECONDS = 300
AFFECTED_HEAVY_VET_BUDGET_SECONDS = 600
# While a heavy affected run warms and lists large test binaries, its vet jobs must not add an unbounded number of
# concurrent dependency compilers. Zero keeps Go's default for a small closure.
AFFECTED_HEAVY_VET_WORKERS = 2


def affected_budgets(packages, guards=False):
    """The outer test/vet timeouts and vet package parallelism for one affected run. The guard command includes the
    hub and assistant contract-test packages, so --guards is heavy even when the changed package list is small."""
    rest, partitioned = go_partitions.split(packages)
    heavy = bool(guards or partitioned or len(rest) >= REST_BATCH_MIN)
    return {
        "heavy": heavy,
        "test_seconds": AFFECTED_HEAVY_TEST_BUDGET_SECONDS if heavy else AFFECTED_TEST_BUDGET_SECONDS,
        "vet_seconds": AFFECTED_HEAVY_VET_BUDGET_SECONDS if heavy else AFFECTED_VET_BUDGET_SECONDS,
        "vet_workers": AFFECTED_HEAVY_VET_WORKERS if heavy else 0,
    }


def commands(packages, shard, database_file, partitions=None, race=False, vet_off=False):
    """The go test processes a shard runs at once: one or more batches for its other packages, and one more per
    partition of each partitioned package it has (go_partitions: internal/node in the node shard, internal/assistant
    and internal/hub in the managers shard, internal/devices, internal/extmgr and internal/db in the other shard; the
    same split as the release build). partitions maps such a package to its -run patterns or to tag-group partitions.
    Each process keeps -p and -timeout; a tag-group process also gets its merged -tags value."""
    prefix = go_test(shard, database_file, race=race, vet_off=vet_off)
    rest, parts = go_partitions.split(packages)
    if not parts:
        return [prefix + batch for batch in rest_batches(packages)]
    partitions = partitions or {}
    for package in parts:
        if not partitions.get(package):
            raise ValueError(f"{package} needs its partitions")
    runs = [prefix + batch for batch in rest_batches(rest)]
    for package in parts:
        package_runs = partition_commands(prefix, package, partitions[package])
        if not package_runs:
            raise ValueError(f"{package} produced no runnable partitions; refusing to skip its tests")
        runs.extend(package_runs)
    return runs


class Results:
    """What a shard's go test -json events add up to: the slowest tests, and each failed test with the first lines it
    printed. Among thousands of passing tests' output a failure is easy to lose, all the more in a report that keeps
    only its head and tail (the PR watcher's), so the shard repeats the failures last."""

    PACKAGE_LINES = 20  # a package that fails outside its tests (build, panic, timeout): its last lines

    def __init__(self):
        self.slow, self.failed, self.output, self.package_output, self.build_output = [], [], {}, {}, {}

    def take(self, event, process=0):
        """Record one event of a go test process (a shard runs a partitioned package in several); return the text to
        print, if it has any."""
        package, test, action = event.get("Package", ""), event.get("Test"), event.get("Action")
        if action == "build-output":
            # Since Go 1.24 a package that does not compile (or fails go test's vet) reports its errors only as
            # build-output events. Dropping them made such a shard exit in seconds with no error text.
            text = event.get("Output", "")
            self.build_output.setdefault(event.get("ImportPath", ""), []).append(text)
            return text
        if action == "output":
            text = event.get("Output", "")
            if test:
                self.output.setdefault((process, package, test), []).append(text)
            else:
                lines = self.package_output.setdefault((process, package), collections.deque(maxlen=self.PACKAGE_LINES))
                lines.append(text)
            return text
        if action in ("pass", "fail", "skip") and test:
            printed = self.output.pop((process, package, test), [])
            if action != "skip":
                self.slow.append((event.get("Elapsed", 0), package, test))
            if action == "fail":
                self.failed.append((package, test, event.get("Elapsed", 0), printed))
        elif action == "fail":
            # A panic or timeout ends the package inside the tests still running, which never end on their own.
            for name in [name for name in self.output if name[:2] == (process, package)]:
                self.failed.append((package, name[2], None, self.output.pop(name)))
            lines = list(self.package_output.get((process, package), ()))
            if event.get("FailedBuild"):
                # The package's fail event names the build that failed; its errors are that build's output.
                lines = self.build_output.pop(event["FailedBuild"], [])[-self.PACKAGE_LINES:] + lines
            self.failed.append((package, None, event.get("Elapsed", 0), lines))
        return None

    def failures(self, tests=5, lines=5, width=300):
        """Each failed test and the first lines it printed (from its panic, if it has one); a parent failed only by
        its subtests is left out, and a package that failed outside its tests shows its last lines."""
        names = {(package, test) for package, test, _, _ in self.failed if test}
        blocks = []
        for package, test, elapsed, printed in self.failed:
            own = [line.rstrip()[:width] for line in printed if line.strip()]
            if test is None:
                if any(name[0] == package for name in names):
                    continue
                blocks.append([f"--- FAIL: {package} ({elapsed:.2f}s), outside any test; its last output:"] + own[-lines:])
                continue
            own = [line for line in own if not line.lstrip().startswith(("=== ", "--- "))]
            if not own and any(name[0] == package and name[1].startswith(test + "/") for name in names):
                continue
            panic = next((i for i, line in enumerate(own) if line.startswith("panic: ")), 0)
            took = "did not finish" if elapsed is None else f"{elapsed:.2f}s"
            blocks.append([f"--- FAIL: {test} ({package}, {took})"] + own[panic:panic + lines])
        summary = [line for block in blocks[:tests] for line in block]
        if len(blocks) > tests:
            summary.append(f"... and {len(blocks) - tests} more failed")
        return summary

    def report(self, shard, packages, runs, status):
        lines = [f"Server shard {shard}: {packages} packages in {runs} go test processes; exit {status}",
                 "Slowest test events (parent/subtest durations may overlap):"]
        lines += [f"SLOW {elapsed:.3f}s {package} {test}" for elapsed, package, test in sorted(self.slow, reverse=True)[:20]]
        failed = self.failures()
        if failed:
            lines += ["Failed tests (repeated from above with their first lines):"] + failed
        return lines


def guard_lists(check_fast=ROOT / "scripts/test/check-fast.sh"):
    """check-fast's repo-wide guards (#12842): the packages that run whole and (packages, -run pattern) for the guard
    tests of the others. One list for both, read from check-fast.sh, which scripts/test/test_check_fast_guards.py
    keeps in step with the tests. Only read: nothing here runs check-fast or takes a heavy-build slot, so there is no
    PERSONA_HEAVY_SLOTS=0 to set."""
    text = check_fast.read_text()

    def array(name):
        body = re.search(name + r"=\(([^)]*)\)", text).group(1)
        return [word for word in body.split() if word.startswith("./")]
    pattern = "".join(re.findall(r"'([^']*)'", re.search(r"GO_GUARD_TESTS=((?:'[^']*'\\?\n?)+)", text).group(1)))
    return array("GO_GUARD_PKGS"), array("GO_GUARD_TEST_PKGS"), pattern


def affected_commands(packages, database_file, partitions, guards, race=False, vet_off=False):
    """affected.sh's go test processes: the affected packages as commands() runs a shard, then the guard packages
    that are not among them, whole, and the guard tests of the guard test packages that are not. vet_off applies to
    the affected packages only: the caller's go vet does not cover the guard packages."""
    runs = commands(packages, AFFECTED, database_file, partitions, race=race, vet_off=vet_off) if packages else []
    if guards:
        whole, tested, pattern = guard_lists()
        prefix = go_test(AFFECTED, database_file, race=race)
        listed = set(packages)
        module = "github.com/nwverse/persona/server/"
        whole = [p for p in whole if module + p[2:] not in listed]
        tested = [p for p in tested if module + p[2:] not in listed]
        runs += [prefix + whole] if whole else []
        runs += [prefix + ["-run", pattern] + tested] if tested else []
    return runs


PANIC_FOLLOW_UPS = 3
_PANIC_MARKER = "panic: "
_PANIC_HUNG = re.compile(r"panic: test timed out: ((?:Test|Example|Fuzz)\w*)")
_PANIC_GOROUTINE = re.compile(r"panic: (?:Fail|Log|Skip)(?:f|Now)? in goroutine after ((?:Test|Example|Fuzz)\w*)")
_PANIC_RUNNING = re.compile(r"^\s+((?:Test|Example|Fuzz)\w*) \(")


def _split_go_test_command(command):
    """Split a shard command into (prefix_before_go, go_test_flags, run_pattern, packages)."""
    try:
        go_idx = command.index("go")
    except ValueError:
        return None
    if go_idx + 1 >= len(command) or command[go_idx + 1] != "test":
        return None
    prefix = list(command[:go_idx])
    rest = list(command[go_idx + 2:])
    flags = []
    packages = []
    run_pattern = None
    value_flags = {"-p", "-tags", "-run", "-skip", "-timeout", "-count", "-vet", "-gcflags", "-ldflags"}
    i = 0
    while i < len(rest):
        tok = rest[i]
        if tok == "-run" and i + 1 < len(rest):
            run_pattern = rest[i + 1]
            i += 2
            continue
        if tok.startswith("-run="):
            run_pattern = tok[len("-run="):]
            i += 1
            continue
        if tok in value_flags and i + 1 < len(rest):
            flags.extend((tok, rest[i + 1]))
            i += 2
            continue
        if tok.startswith("-"):
            flags.append(tok)
            i += 1
            continue
        packages.append(tok)
        i += 1
    return prefix, flags, run_pattern, packages


def _exact_list_tests(pattern):
    if pattern and pattern.startswith("^(") and pattern.endswith(")$"):
        body = pattern[2:-2]
        return body.split("|") if body else []
    return None


def _build_listing_flags(flags):
    """Keep only build-affecting flags for `go test -list .* <pkg>`."""
    keep_value = {"-tags", "-gcflags", "-ldflags", "-vet"}
    keep_bool = {"-race", "-trimpath"}
    out = []
    i = 0
    while i < len(flags):
        tok = flags[i]
        name = tok.split("=", 1)[0]
        if "=" not in tok and name in keep_value and i + 1 < len(flags):
            out.extend((tok, flags[i + 1]))
            i += 2
            continue
        if name in keep_value or name in keep_bool:
            out.append(tok)
        i += 1
    return out


def _list_package_tests_for_command(command, package):
    parts = _split_go_test_command(command)
    if parts is None:
        return []
    prefix, flags, _, _ = parts
    list_flags = _build_listing_flags(flags)
    cmd = [*prefix, "go", "test", *list_flags, "-list", ".*", package]
    output = capture_grouped(cmd, timeout=listing_timeout_seconds(), cwd=ROOT / "server",
                             label=f"list tests of {package} after panic")
    return go_partitions.names(output)


def _chunked_patterns(remaining, package):
    count = 1
    while True:
        try:
            return go_partitions.patterns(remaining, count, package)
        except ValueError as err:
            if "too long" not in str(err) or count >= len(remaining):
                raise
            count += 1


def _follow_up_commands(command, panicked_packages, list_tests):
    """Build fresh-process follow-up commands for every package in command that panicked with unrun tests."""
    parts = _split_go_test_command(command)
    if parts is None:
        return []
    prefix, flags, run_pattern, _ = parts
    listed_from_run = _exact_list_tests(run_pattern)
    follow_ups = []
    for pkg, (done, culprits) in sorted(panicked_packages.items()):
        if listed_from_run is not None:
            all_tests = listed_from_run
        else:
            try:
                all_tests = list_tests(command, pkg)
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired, ValueError):
                continue
        remaining = [name for name in all_tests if name not in done and name not in culprits]
        if not remaining:
            continue
        for pat in _chunked_patterns(remaining, pkg):
            follow_ups.append([*prefix, "go", "test", *flags, "-run", pat, pkg])
    return follow_ups


def _record_panic_event(pkg_states, event):
    pkg = event.get("Package", "")
    if not pkg:
        return
    state = pkg_states.setdefault(pkg, {
        "started": set(), "done": set(), "culprits": set(),
        "saw_panic": False, "running": False, "failed": False, "build_failed": False,
    })
    test = event.get("Test", "")
    action = event.get("Action", "")
    if test and "/" not in test:
        if action == "run":
            state["started"].add(test)
        elif action in ("pass", "fail", "skip"):
            state["done"].add(test)
    elif action == "fail" and not test:
        state["failed"] = True
        if event.get("FailedBuild"):
            state["build_failed"] = True
    text = event.get("Output", "")
    if text:
        if _PANIC_MARKER in text:
            state["saw_panic"] = True
        state["culprits"].update(_PANIC_HUNG.findall(text))
        state["culprits"].update(_PANIC_GOROUTINE.findall(text))
        if "running tests:" in text:
            state["running"] = True
        elif state["running"] and _PANIC_RUNNING.match(text):
            state["culprits"].add(_PANIC_RUNNING.match(text).group(1))


def _panicked_packages(pkg_states):
    out = {}
    for pkg, state in pkg_states.items():
        if not state["failed"] or state["build_failed"]:
            continue
        unfinished_started = state["started"] - state["done"]
        if not state["saw_panic"] and not unfinished_started:
            continue
        out[pkg] = (state["done"], state["culprits"] | unfinished_started)
    return out


def run_commands(runs, results, max_procs=0, list_tests=None):
    """Execute go test command lines, streaming JSON events into results. max_procs=0 runs all commands at once; a
    positive value caps concurrent go test processes (useful for high-partition -race runs on shared hosts). Every
    worker is its own process group and every exit/error/interrupt path reaps the whole group.

    If any package run (partitioned or non-partitioned) ends early with a panic, its tests that never ran are
    executed in fresh processes up to PANIC_FOLLOW_UPS rounds so one panic never hides later test results, while
    keeping the overall exit status non-zero."""
    if not runs:
        return 0
    list_tests = list_tests or _list_package_tests_for_command
    lock = threading.Lock()
    active = set()
    process_counter = 0

    def execute_wave(wave_runs):
        nonlocal process_counter
        wave_states = [{} for _ in wave_runs]

        def execute(item):
            wave_idx, proc_idx, command = item
            process = spawn_group(command, cwd=ROOT / "server", stdout=subprocess.PIPE, text=True)
            with lock:
                active.add(process)
            try:
                for line in process.stdout:
                    try:
                        event = json.loads(line)
                    except json.JSONDecodeError:
                        with lock:
                            print(line, end="", flush=True)
                        continue
                    _record_panic_event(wave_states[wave_idx], event)
                    with lock:
                        text = results.take(event, proc_idx)
                        if text is not None:
                            print(text, end="", flush=True)
                return process.wait()
            finally:
                process.stdout.close()
                # reap_group is idempotent: on a normal exit it only unregisters the tracked process; on a still-live
                # worker it TERM/KILLs the whole group. This runs on every exit path, including a worker exception.
                reap_group(process)
                with lock:
                    active.discard(process)

        indexed = []
        for wave_idx, command in enumerate(wave_runs):
            indexed.append((wave_idx, process_counter, command))
            process_counter += 1

        workers = len(wave_runs) if max_procs <= 0 else min(max_procs, len(wave_runs))
        pool = concurrent.futures.ThreadPoolExecutor(max_workers=workers)
        try:
            try:
                codes = list(pool.map(execute, indexed))
            except BaseException:
                # Ctrl-C or a worker failure must reap the still-running shard groups now; the pool's default shutdown
                # would wait on the workers while their go test trees keep running.
                with lock:
                    remaining = list(active)
                for process in remaining:
                    reap_group(process)
                pool.shutdown(wait=False, cancel_futures=True)
                raise
            pool.shutdown(wait=True)
            return next((code for code in codes if code), 0), wave_states
        finally:
            with lock:
                remaining = list(active)
            for process in remaining:
                reap_group(process)

    status, wave_states = execute_wave(runs)
    current_runs = runs
    for _ in range(PANIC_FOLLOW_UPS):
        next_runs = []
        for command, states in zip(current_runs, wave_states):
            panicked = _panicked_packages(states)
            if panicked:
                next_runs.extend(_follow_up_commands(command, panicked, list_tests))
        if not next_runs:
            break
        remaining_tests = sum(
            len(_exact_list_tests(_split_go_test_command(c)[2]) or ())
            for c in next_runs if _split_go_test_command(c) is not None
        )
        print(f"server-shards: a panic ended {len(next_runs)} package run(s) early; "
              f"running their {remaining_tests} test(s) that never ran in fresh processes", flush=True)
        more_status, wave_states = execute_wave(next_runs)
        if status == 0 and more_status != 0:
            status = more_status
        current_runs = next_runs
    return status


def run_main():
    parser = argparse.ArgumentParser()
    parser.add_argument("shard", choices=SHARDS + (AFFECTED,))
    parser.add_argument("--database-file", required=True)
    parser.add_argument("--packages-file", help="affected: the import paths to test, one per line")
    parser.add_argument("--guards", action="store_true", help="affected: also run check-fast's repo-wide guards")
    parser.add_argument("--race", action="store_true",
                        help="run go test with -race on the command line (never via GOFLAGS) and auto-scale partitions")
    parser.add_argument("--vetted", action="store_true",
                        help="the caller's job also runs a full go vet over these packages: their go test "
                             "commands pass -vet=off, unless --race is given or PERSONA_GO_TEST_VET is set to anything "
                             "but empty or 0 (the --guards packages outside them keep go test's vet)")
    parser.add_argument("--max-procs", type=int, default=0,
                        help="cap concurrent go test processes (0: run all shard processes at once)")
    args = parser.parse_args()
    if args.max_procs < 0:
        parser.error("--max-procs must be >= 0")
    if args.shard == AFFECTED:
        if not args.packages_file:
            parser.error("affected needs --packages-file")
        packages = [line.strip() for line in Path(args.packages_file).read_text().splitlines() if line.strip()]
        if not packages and not args.guards:
            print("Server affected: no Go package to test", flush=True)
            return 0
    else:
        try:
            listed = capture_grouped(["go", "list", "./..."], timeout=120, cwd=ROOT / "server",
                                     label="go list server packages")
        except subprocess.TimeoutExpired:
            print("Server shard: `go list ./...` timed out and its process group was reaped.",
                  file=sys.stderr, flush=True)
            return GROUP_TIMEOUT_EXIT
        packages = select_packages(listed.splitlines(), args.shard)
    if not packages and args.shard != AFFECTED:
        parser.error(f"No packages in server shard {args.shard}")
    vet_off = go_test_vet_off(args.vetted, race=args.race)
    if vet_off:
        print(f"server-shards: go test runs without its vet (-vet=off) for the {len(packages)} packages the caller's "
              f"go vet covers; {GO_TEST_VET_ENV}=1 keeps it", flush=True)
    rest, listed = go_partitions.split(packages)
    assistant_groups = None
    if go_partitions.ASSISTANT_PACKAGE in listed:
        try:
            assistant_groups = go_partitions.assistant_tag_group_specs()
        except (OSError, ValueError) as error:
            print(f"Server shard {args.shard}: invalid assistant shard-group configuration: {error}; "
                  "refusing to fall back to a full-package compile.", file=sys.stderr, flush=True)
            return 2
    if len(rest) >= REST_BATCH_MIN:
        # Warm only the non-partitioned packages. The partitioned giants are compiled one group at a time by the
        # listings below with the same wrapper and flags; warming them here too was a second, contention-heavy
        # compile of the same test binaries that the old 600s warm budget could not cover for the managers shard.
        with phase_span("warm") as phase:
            warm_status = warm_packages(rest, args.shard, args.database_file, race=args.race, vet_off=vet_off)
            if warm_status == GROUP_TIMEOUT_EXIT:
                phase["status"] = "timeout"
                print(f"Server shard {args.shard}: package warming timed out and its process group was reaped; "
                      "stopping before the shard workers.", file=sys.stderr, flush=True)
                return GROUP_TIMEOUT_EXIT
    else:
        phase_event("warm", "skip", packages=len(rest))
    try:
        # Listing compiles each partitioned package's tests. Keep these compilations strictly serial and order
        # assistant's groups before hub/voice: running them concurrently added assistant's 7-9 GiB peak to hub and
        # voice compiles. Wall time is higher, but the compile peak is bounded by one group at a time.
        partitions = {}
        for package in listing_order(listed):
            if package == go_partitions.ASSISTANT_PACKAGE:
                listings = []
                for label, tags in assistant_groups:
                    with phase_span(listing_phase(package, label)):
                        test_names = list_test_names(package, args.database_file, race=args.race, tags=tags,
                                                     vet_off=vet_off)
                    listings.append((label, tags, test_names))
                groups = go_partitions.partition_tag_listings(package, listings, race=args.race)
                for group in groups:
                    print(f"server-shards: {package} group={group.label} tags={','.join(group.tags)} "
                          f"tests={len(group.test_names)} partitions={len(group.patterns)}", flush=True)
                partitions[package] = groups
            else:
                with phase_span(listing_phase(package)):
                    partitions[package] = list_patterns(package, args.database_file, race=args.race,
                                                        vet_off=vet_off)
    except subprocess.TimeoutExpired as error:
        # capture_grouped already reaped the timed-out listing's whole group; fail the shard instead of tracing back.
        package = _listing_package(error.cmd)
        print(f"Server shard {args.shard}: listing the tests of {package or 'a partitioned package'} timed out "
              f"after {listing_timeout_seconds()}s and its process group was reaped.", file=sys.stderr, flush=True)
        tail = diagnostic_tail(getattr(error, "output", "") or "")
        if tail:
            print(f"server-shards: last captured listing output (redacted, bounded):\n{tail}",
                  file=sys.stderr, flush=True)
        print("server-shards: the listing's stderr (compile progress and errors) was streamed to the lane log.",
              file=sys.stderr, flush=True)
        return GROUP_TIMEOUT_EXIT
    except subprocess.CalledProcessError as error:
        # Listing a partitioned package's tests compiles it; a compile error ends the shard here, before any test.
        print(f"Server shard {args.shard}: could not list the tests of a partitioned package "
              f"(go test -list exit {error.returncode}); its build errors are printed above.", flush=True)
        return error.returncode or 1
    except ValueError as error:
        # Missing/duplicate clusters, a baseline mismatch or an impossible partition budget: fail closed. Never
        # catch this and continue with a default full-package listing.
        print(f"Server shard {args.shard}: refusing an unsafe tag-group partition: {error}",
              file=sys.stderr, flush=True)
        return 2
    if args.shard == AFFECTED:
        runs = affected_commands(packages, args.database_file, partitions, args.guards, race=args.race,
                                 vet_off=vet_off)
    else:
        runs = commands(packages, args.shard, args.database_file, partitions, race=args.race, vet_off=vet_off)
    results = Results()
    with phase_span("run-tests"):
        status = run_commands(runs, results, max_procs=args.max_procs)
    print("\n".join(results.report(args.shard, len(packages), len(runs), status)))
    return status


def main():
    """Entry point: install group-reaping termination handlers for the process's own signals, run the shard, and
    restore the previous handlers afterwards (the module is also imported and called directly by unit tests)."""
    previous_handlers = {}
    if os.name == "posix":
        for signum in (signal.SIGTERM, signal.SIGINT):
            previous_handlers[signum] = signal.getsignal(signum)
            signal.signal(signum, handle_termination_signal)
    try:
        return run_main()
    finally:
        if os.name == "posix":
            for signum, handler in previous_handlers.items():
                signal.signal(signum, handler)


if __name__ == "__main__":
    sys.exit(main())
