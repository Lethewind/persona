"""Synthetic process-tree tests for the CI process-group runner.

Every child is a short Python process; nothing here invokes Go or a real build tool.
"""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _proc  # noqa: E402


GRANDCHILD_CODE = """\
import time
while True:
    time.sleep(0.05)
"""

DRIVER_CODE = """\
import json, os, signal, subprocess, sys, time
if os.environ.get("PROC_IGNORE_TERM"):
    signal.signal(signal.SIGTERM, signal.SIG_IGN)  # Inherited across exec by the grandchild.
marker = os.environ["PROC_TEST_MARKER"]
child = subprocess.Popen([sys.executable, "-c", os.environ["PROC_TEST_GRANDCHILD_CODE"]])
with open(marker + ".tmp", "w", encoding="utf-8") as handle:
    json.dump({"child": os.getpid(), "grandchild": child.pid, "pgid": os.getpgid(os.getpid())}, handle)
os.replace(marker + ".tmp", marker)
if os.environ.get("PROC_EXIT"):
    os._exit(0)
while True:
    time.sleep(0.05)
"""

SIGNAL_PARENT_CODE = """\
import os, sys
sys.path.insert(0, sys.argv[1])
import _proc
try:
    result = _proc.run([sys.executable, "-c", os.environ["PROC_TEST_DRIVER_CODE"]], grace=0.5)
    print("unexpected return", result.returncode, flush=True)
except KeyboardInterrupt:
    sys.exit(130)
"""


def wait_for_file(path, timeout=10.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if path.exists():
            return True
        time.sleep(0.02)
    return False


def pid_gone(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    except PermissionError:
        return False
    return False


def wait_pid_gone(pid, timeout=10.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if pid_gone(pid):
            return True
        time.sleep(0.05)
    return False


class ProcRunTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="proc-test-")
        self.addCleanup(self.tmp.cleanup)
        self.marker = Path(self.tmp.name) / "tree.json"
        self.env = dict(os.environ, PROC_TEST_MARKER=str(self.marker),
                        PROC_TEST_GRANDCHILD_CODE=GRANDCHILD_CODE,
                        PROC_TEST_DRIVER_CODE=DRIVER_CODE)

    def tree_pids(self):
        data = json.loads(self.marker.read_text(encoding="utf-8"))
        return data["child"], data["grandchild"], data["pgid"]

    def tearDown(self):
        if _proc.POSIX_GROUP and self.marker.exists():
            try:
                _, _, pgid = self.tree_pids()
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
            except (OSError, ValueError):
                pass

    def test_normal_completion_preserves_stdout_stderr_and_returncode(self):
        code = "import sys; print('out'); print('err', file=sys.stderr); sys.exit(7)"
        result = _proc.run([sys.executable, "-c", code], capture_output=True, text=True)
        self.assertEqual(7, result.returncode)
        self.assertEqual("out\n", result.stdout)
        self.assertEqual("err\n", result.stderr)
        with self.assertRaises(subprocess.CalledProcessError):
            _proc.run([sys.executable, "-c", "import sys; sys.exit(2)"], check=True, capture_output=True)

    def test_isolated_import_uses_only_the_staged_helper(self):
        scripts = Path(_proc.__file__).resolve().parent
        (self.marker.parent / "_proc.py").write_text("raise AssertionError('loaded from cwd')", encoding="utf-8")
        probe = """import runpy, sys
from pathlib import Path
before = sys.path[:]
module = runpy.run_path(sys.argv[1])
assert sys.path == before
assert Path(module['_proc'].__file__) == Path(sys.argv[1]).with_name('_proc.py')
"""
        for script in ("archguard_delta.py", "affected.py"):
            with self.subTest(script=script):
                subprocess.run([sys.executable, "-I", "-B", "-c", probe, str(scripts / script)],
                               cwd=self.marker.parent, check=True, timeout=10)

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_communication_error_reaps_tree(self):
        def fail(**kwargs):
            self.assertTrue(wait_for_file(self.marker))
            raise OSError("read failure")

        with mock.patch.object(subprocess.Popen, "communicate", side_effect=fail):
            with self.assertRaisesRegex(OSError, "read failure"):
                _proc.run([sys.executable, "-c", DRIVER_CODE], env=self.env, grace=0.5, capture_output=True)
        self.assert_tree_gone()

    def test_large_input_survives_slow_reader_and_reaches_eof(self):
        payload = "abcdefgh" * 131072
        code = "import sys, time; time.sleep(0.5); sys.stdout.write(sys.stdin.read())"
        result = _proc.run([sys.executable, "-c", code], input=payload, text=True,
                           capture_output=True, timeout=8, check=True)
        self.assertEqual(payload, result.stdout)

    def test_early_exit_with_unread_input(self):
        result = _proc.run([sys.executable, "-c", "pass"], input=b"x" * 1048576, timeout=5)
        self.assertEqual(0, result.returncode)

    def test_check_output_allows_stderr_redirection(self):
        code = "import sys; print('warning', file=sys.stderr, flush=True); print('ok')"
        self.assertEqual("warning\nok\n", _proc.check_output([sys.executable, "-c", code],
                                                            stderr=subprocess.STDOUT))

    def test_signal_before_launch_prevents_spawn(self):
        def interrupt(state):
            state["signum"] = signal.SIGINT
            return {signal.SIGINT: signal.default_int_handler}

        with mock.patch.object(_proc, "_install_signal_handlers", interrupt), \
                mock.patch.object(_proc, "_restore_signal_handlers"), mock.patch.object(subprocess, "Popen") as start:
            with self.assertRaises(KeyboardInterrupt):
                _proc.run(["unused"])
            start.assert_not_called()

    def test_drain_returns_partial_output_if_pipe_stays_open(self):
        process = mock.Mock()
        process.communicate.side_effect = subprocess.TimeoutExpired([], 1, output=b"out", stderr=b"err")
        self.assertEqual((b"out", b"err"), _proc._drain(process))
        process.communicate.assert_called_once_with(timeout=_proc.POLL_SECONDS)

    def assert_tree_gone(self):
        self.assertTrue(wait_for_file(self.marker))
        child, grandchild, pgid = self.tree_pids()
        self.assertTrue(wait_pid_gone(child), "direct child survived")
        self.assertTrue(wait_pid_gone(grandchild), "grandchild survived as an orphan")
        self.assertFalse(_proc._group_exists(pgid))

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_normal_exit_cleans_grandchild_holding_stdout(self):
        result = _proc.run([sys.executable, "-c", DRIVER_CODE], env=dict(self.env, PROC_EXIT="1"),
                           timeout=5, grace=0.5, capture_output=True)
        self.assertEqual(0, result.returncode)
        self.assert_tree_gone()

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_sigkill_cleans_tree_ignoring_sigterm(self):
        with mock.patch.object(_proc, "_signal_group", wraps=_proc._signal_group) as send:
            with self.assertRaises(subprocess.TimeoutExpired):
                _proc.run([sys.executable, "-c", DRIVER_CODE], env=dict(self.env, PROC_IGNORE_TERM="1"),
                          timeout=2.0, grace=0.5, capture_output=True)
        self.assert_tree_gone()
        pgid = self.tree_pids()[2]
        self.assertEqual([mock.call(pgid, signal.SIGTERM), mock.call(pgid, signal.SIGKILL)], send.call_args_list)

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_timeout_kills_the_child_and_its_grandchild(self):
        with self.assertRaises(subprocess.TimeoutExpired):
            _proc.run([sys.executable, "-c", DRIVER_CODE], env=self.env, timeout=2.0, grace=0.5,
                      input=b"x" * 1048576,
                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.assert_tree_gone()

    def _assert_signal_cleans_tree(self, signum):
        parent = subprocess.Popen(
            [sys.executable, "-c", SIGNAL_PARENT_CODE, str(Path(_proc.__file__).resolve().parent)],
            env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            self.assertTrue(wait_for_file(self.marker))
            child, grandchild, pgid = self.tree_pids()
            os.kill(parent.pid, signum)
            parent.wait(timeout=15)
            if signum == signal.SIGTERM:
                self.assertEqual(-signal.SIGTERM, parent.returncode)
            else:
                self.assertEqual(130, parent.returncode)
            self.assertTrue(wait_pid_gone(child), "signalled direct child survived")
            self.assertTrue(wait_pid_gone(grandchild), "signalled grandchild survived as an orphan")
            self.assertFalse(_proc._group_exists(pgid))
        finally:
            if parent.poll() is None:
                parent.kill()
                parent.wait(timeout=5)

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_sigterm_cleans_the_whole_tree_and_preserves_signal_exit(self):
        self._assert_signal_cleans_tree(signal.SIGTERM)

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_sigint_cleans_the_whole_tree_and_propagates_interrupt(self):
        self._assert_signal_cleans_tree(signal.SIGINT)

    def test_signal_handlers_are_restored_after_a_normal_call(self):
        before_term = signal.getsignal(signal.SIGTERM)
        before_int = signal.getsignal(signal.SIGINT)
        _proc.run([sys.executable, "-c", "pass"])
        self.assertIs(before_term, signal.getsignal(signal.SIGTERM))
        self.assertIs(before_int, signal.getsignal(signal.SIGINT))

    def test_non_main_thread_does_not_install_signal_handlers(self):
        result = []

        def work():
            result.append(_proc.run([sys.executable, "-c", "print('thread-ok')"], capture_output=True, text=True))

        thread = threading.Thread(target=work)
        thread.start()
        thread.join(timeout=15)
        self.assertFalse(thread.is_alive())
        self.assertEqual("thread-ok\n", result[0].stdout)

    def test_non_posix_mode_still_runs_and_reaps_the_direct_child(self):
        with mock.patch.object(_proc, "POSIX_GROUP", False):
            result = _proc.run([sys.executable, "-c", "print('portable')"], capture_output=True, text=True)
        self.assertEqual(0, result.returncode)
        self.assertEqual("portable\n", result.stdout)


if __name__ == "__main__":
    unittest.main()
