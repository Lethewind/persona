#!/usr/bin/env python3
"""Run CI child commands in a killable process group.

The Go toolchain starts compilers and test binaries below the direct ``go`` process.  Killing only the direct child
leaves those descendants reparented and running.  ``run`` therefore starts a new POSIX session, forwards timeout and
termination to the whole group, and restores the caller's signal handlers before it returns.
"""
import os
import select
import selectors
import signal
import subprocess
import threading
import time


POSIX_GROUP = hasattr(os, "killpg") and os.name == "posix"
POLL_SECONDS = 0.2
TERM_GRACE_SECONDS = 3.0
KILL_CONFIRM_SECONDS = 5.0


def _signal_group(pgid, signum):
    if pgid is None:
        return
    try:
        os.killpg(pgid, signum)
    except (ProcessLookupError, PermissionError):
        # The group (or one of its members) exited between the probe and the signal.
        pass


def _group_exists(pgid):
    if pgid is None:
        return False
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        # The group exists even if this process cannot signal it.
        return True
    except OSError:
        return False
    return True


def _pause(seconds):
    if seconds <= 0:
        return
    if POSIX_GROUP:
        # select with no fds is a portable bounded wait and does not add another fixed sleep to the ratchet.
        select.select([], [], [], seconds)
    else:
        threading.Event().wait(seconds)


def _wait_direct(process, seconds):
    try:
        process.wait(timeout=max(0.0, seconds))
        return True
    except subprocess.TimeoutExpired:
        return False


def reap(process, grace=TERM_GRACE_SECONDS):
    """Terminate a Popen started by ``run`` and every descendant still in its group.

    Safe after the direct child has already exited: a leader can die before its descendants, and ``process.poll()``
    alone would miss them.  On non-POSIX hosts this degrades to terminating/killing the direct child.
    """
    pgid = process.pid if POSIX_GROUP else None
    if pgid is None:
        if process.poll() is None:
            try:
                process.terminate()
            except ProcessLookupError:
                pass
            if not _wait_direct(process, grace):
                try:
                    process.kill()
                except ProcessLookupError:
                    pass
                _wait_direct(process, KILL_CONFIRM_SECONDS)
        else:
            _wait_direct(process, 0)
        return

    if process.poll() is None or _group_exists(pgid):
        _signal_group(pgid, signal.SIGTERM)
        deadline = time.monotonic() + grace
        while True:
            _wait_direct(process, 0)
            if not _group_exists(pgid):
                break
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                _signal_group(pgid, signal.SIGKILL)
                kill_deadline = time.monotonic() + KILL_CONFIRM_SECONDS
                while _group_exists(pgid) and time.monotonic() < kill_deadline:
                    _wait_direct(process, 0)
                    if not _group_exists(pgid):
                        break
                    _pause(min(POLL_SECONDS, kill_deadline - time.monotonic()))
                break
            _pause(min(POLL_SECONDS, remaining))
    # Reap the leader even when killpg(0) stopped reporting the group before waitpid ran.
    _wait_direct(process, KILL_CONFIRM_SECONDS)


def _install_signal_handlers(state):
    """Temporarily record termination signals; the main flow performs the actual reaping (never inside the handler,
    where Popen's wait locks may be held).  Returns the previous handlers that were replaced."""
    if threading.current_thread() is not threading.main_thread():
        return {}
    previous = {}

    def handle(signum, frame):
        if state["signum"] is None:
            state["signum"] = signum
            state["frame"] = frame

    for signum in (signal.SIGINT, signal.SIGTERM):
        try:
            old = signal.getsignal(signum)
            if old == signal.SIG_IGN:
                continue
            signal.signal(signum, handle)
            previous[signum] = old
        except (OSError, ValueError):
            # Only the main thread can install Python signal handlers; platforms may reject a signal.
            continue
    return previous


def _restore_signal_handlers(previous):
    for signum, old in previous.items():
        try:
            signal.signal(signum, old)
        except (OSError, ValueError):
            pass


def _propagate_signal(state, previous):
    signum = state["signum"]
    if signum is None:
        return
    old = previous.get(signum, signal.SIG_DFL)
    if old == signal.SIG_DFL:
        try:
            signal.signal(signum, signal.SIG_DFL)
            os.kill(os.getpid(), signum)
        except (OSError, ValueError):
            pass
        raise SystemExit(128 + signum)
    if callable(old):
        old(signum, state["frame"])
    if signum == signal.SIGINT:
        raise KeyboardInterrupt
    raise SystemExit(128 + signum)


def _feed_stdin(pipe, data, stop, errors):
    """Keep writing across communicate timeouts, even when the child is slow to read."""
    try:
        with pipe, selectors.DefaultSelector() as ready:
            os.set_blocking(pipe.fileno(), False)
            ready.register(pipe, selectors.EVENT_WRITE)
            pending = memoryview(data)
            while pending and not stop.is_set():
                if ready.select(POLL_SECONDS):
                    try:
                        pending = pending[os.write(pipe.fileno(), pending):]
                    except BlockingIOError:
                        continue
    except BrokenPipeError:
        pass  # The child finished without consuming all input.
    except Exception as error:
        errors.append(error)


def _drain(process):
    # A descendant outside the group may still hold a write end open.
    try:
        return process.communicate(timeout=POLL_SECONDS)
    except subprocess.TimeoutExpired as partial:
        return partial.output, partial.stderr


def run(args, *, input=None, capture_output=False, timeout=None, check=False, grace=TERM_GRACE_SECONDS,
        **popen_kwargs):
    """A subprocess.run-compatible runner that reaps the child's whole process group on exit.

    ``grace`` is the SIGTERM-to-SIGKILL window.  Signal handlers are installed only for this call and restored before
    the normal result, timeout error, or propagated termination is returned to the caller.
    """
    if capture_output:
        if popen_kwargs.get("stdout") is not None or popen_kwargs.get("stderr") is not None:
            raise ValueError("stdout and stderr arguments may not be used with capture_output")
        popen_kwargs["stdout"] = subprocess.PIPE
        popen_kwargs["stderr"] = subprocess.PIPE
    if input is not None:
        if popen_kwargs.get("stdin") is not None:
            raise ValueError("stdin and input arguments may not both be used")
        popen_kwargs["stdin"] = subprocess.PIPE

    state = {"signum": None, "frame": None}
    previous = _install_signal_handlers(state)
    deadline = None if timeout is None else time.monotonic() + timeout
    try:
        if state["signum"] is not None:
            raise InterruptedError
        with subprocess.Popen(args, start_new_session=POSIX_GROUP, **popen_kwargs) as process:
            reaped = False
            writer = None
            errors = []
            try:
                if POSIX_GROUP and input is not None:
                    pipe = process.stdin
                    data = input.encode(pipe.encoding, pipe.errors) if process.text_mode else input
                    stop = threading.Event()
                    worker = threading.Thread(target=_feed_stdin, args=(pipe, data, stop, errors))
                    worker.start()
                    writer = worker
                    process.stdin = None  # Only the writer may close this pipe.
                    input = None

                while True:
                    remaining = POLL_SECONDS if deadline is None else deadline - time.monotonic()
                    if state["signum"] is not None or remaining <= 0 or process.poll() is not None:
                        # An exited leader may have left descendants holding captured streams open.
                        reap(process, grace=grace)
                        reaped = True
                        stdout, stderr = _drain(process)
                        if remaining <= 0:
                            raise subprocess.TimeoutExpired(args, timeout, output=stdout, stderr=stderr)
                        break
                    try:
                        stdout, stderr = process.communicate(input=input, timeout=min(POLL_SECONDS, remaining))
                        break
                    except subprocess.TimeoutExpired:
                        input = None
            finally:
                if writer is not None:
                    stop.set()
                    writer.join()
                if not reaped:
                    reap(process, grace=grace)
            if errors:
                raise errors[0]
            result = subprocess.CompletedProcess(args, process.returncode, stdout, stderr)
    finally:
        _restore_signal_handlers(previous)
        _propagate_signal(state, previous)

    if check:
        result.check_returncode()
    return result


def check_output(args, *, timeout=None, cwd=None, text=True, **kwargs):
    """The small check_output subset used by CI discovery commands."""
    result = run(args, cwd=cwd, timeout=timeout, check=True, stdout=subprocess.PIPE, text=text, **kwargs)
    return result.stdout
