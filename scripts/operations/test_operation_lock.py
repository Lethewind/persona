"""Operation locks must serialize unrelated callers and allow nested release steps."""
import fcntl
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import operation_lock

SCRIPT = Path(__file__).with_name("operation_lock.py")


class OperationLockTests(unittest.TestCase):
    def test_busy_release_returns_75_without_running_command(self):
        with tempfile.TemporaryDirectory() as home:
            lock = Path(home) / ".local/state/persona/locks/release.lock"
            lock.parent.mkdir(parents=True)
            with lock.open("a") as stream:
                fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
                env = dict(os.environ, HOME=home)
                env.pop("PERSONA_OPERATION_LOCKS", None)
                result = subprocess.run([sys.executable, str(SCRIPT), "release", "--", sys.executable,
                                         "-c", "raise Exception('must not run')"], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 75, result.stderr)
                self.assertIn("busy", result.stdout)

    def test_nested_release_and_result(self):
        with tempfile.TemporaryDirectory() as home:
            env = dict(os.environ, HOME=home)
            env.pop("PERSONA_OPERATION_LOCKS", None)
            command = [sys.executable, str(SCRIPT), "release", "--", sys.executable,
                       str(SCRIPT), "release", "--", sys.executable, "-c", "raise SystemExit(3)"]
            result = subprocess.run(command, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 3, result.stderr)
            self.assertEqual(result.stdout.count("acquired"), 1)

    def test_deploy_uses_existing_promotion_lock(self):
        with tempfile.TemporaryDirectory() as home:
            root = Path(home) / ".persona"
            lock = root / "releases/hub/.publish.lock"
            lock.parent.mkdir(parents=True)
            import socket
            cfg = Path(home) / "config.json"
            cfg.write_text(json.dumps({"hub": {"machine": "hub"}, "machines": [
                {"id": "hub", "hostnames": [socket.gethostname()]}]}))
            with lock.open("a") as stream:
                fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
                env = dict(os.environ, HOME=home, PERSONA_CONFIG=str(cfg), PERSONA_HOME=str(root))
                env.pop("PERSONA_OPERATION_LOCKS", None)
                result = subprocess.run([sys.executable, str(SCRIPT), "deploy", "--", sys.executable,
                                         "-c", "raise Exception('must not run')"], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 75, result.stderr)

    def test_inherited_lock_env_handles_empty_false_and_sets_locked_flag(self):
        with tempfile.TemporaryDirectory() as home:
            base_env = dict(os.environ, HOME=home)
            base_env.pop("PERSONA_OPERATION_DEPLOY_LOCKED", None)
            base_env.pop("PERSONA_OPERATION_RELEASE_LOCKED", None)

            empty_env = dict(base_env, PERSONA_OPERATION_LOCKS="")
            empty_run = subprocess.run([sys.executable, str(SCRIPT), "release", "--", sys.executable,
                                        "-c", "import os,sys; sys.exit(0 if os.environ.get('PERSONA_OPERATION_RELEASE_LOCKED')=='1' else 9)"],
                                       env=empty_env, capture_output=True, text=True, timeout=10)
            self.assertEqual(empty_run.returncode, 0, empty_run.stderr)
            self.assertIn("acquired", empty_run.stdout)

            lock = Path(home) / ".local/state/persona/locks/release.lock"
            with lock.open("a") as stream:
                fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
                false_env = dict(base_env, PERSONA_OPERATION_LOCKS='{"release": false}')
                false_run = subprocess.run([sys.executable, str(SCRIPT), "release", "--", sys.executable,
                                            "-c", "raise SystemExit(0)"],
                                           env=false_env, capture_output=True, text=True, timeout=10)
                self.assertEqual(false_run.returncode, 75, false_run.stderr)

            inherited_env = dict(base_env, PERSONA_OPERATION_LOCKS='{"deploy": true}')
            inherited_run = subprocess.run([sys.executable, str(SCRIPT), "deploy", "--", sys.executable,
                                            "-c", "import os,sys; sys.exit(0 if os.environ.get('PERSONA_OPERATION_DEPLOY_LOCKED')=='1' else 8)"],
                                           env=inherited_env, capture_output=True, text=True, timeout=10)
            self.assertEqual(inherited_run.returncode, 0, inherited_run.stderr)

            bad_env = dict(base_env, PERSONA_OPERATION_LOCKS="[]")
            bad_run = subprocess.run([sys.executable, str(SCRIPT), "release", "--", sys.executable, "-c", "pass"],
                                     env=bad_env, capture_output=True, text=True, timeout=10)
            self.assertNotEqual(bad_run.returncode, 0)
            self.assertNotIn("Traceback", bad_run.stderr)

    def test_remote_deploy_passes_ssh_option_separator_and_rejects_bad_targets(self):
        with tempfile.TemporaryDirectory() as home:
            base = Path(home)
            bindir = base / "bin"
            bindir.mkdir()
            calls = base / "ssh-calls.json"
            fake_ssh = bindir / "ssh"
            fake_ssh.write_text(
                "#!" + sys.executable + "\n"
                "import json, sys\n"
                f"open({str(calls)!r}, 'w').write(json.dumps(sys.argv[1:]))\n"
                "print('READY', flush=True)\n"
                "sys.stdin.read()\n"
            )
            fake_ssh.chmod(0o755)
            cfg = base / "config.json"
            cfg.write_text(json.dumps({
                "hub": {"machine": "remote-hub"},
                "machines": [{"id": "remote-hub", "ssh": "hub.example.test", "hostnames": ["other-host.invalid"]}],
            }))
            env = dict(os.environ, HOME=home, PERSONA_CONFIG=str(cfg),
                       PATH=f"{bindir}:{os.environ.get('PATH', '/usr/bin:/bin')}")
            env.pop("PERSONA_OPERATION_LOCKS", None)
            ok = subprocess.run([sys.executable, str(SCRIPT), "deploy", "--", sys.executable, "-c", "pass"],
                                env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(ok.returncode, 0, ok.stderr)
            ssh_args = json.loads(calls.read_text())
            sep_idx = ssh_args.index("--")
            self.assertEqual(ssh_args[sep_idx + 1], "hub.example.test")

            calls.unlink()
            for bad_cfg in (
                {"hub": {"machine": "remote-hub"}, "machines": [{"id": "remote-hub", "ssh": "-oProxyCommand=bad"}]},
                {"hub": {"machine": "remote-hub"}, "machines": [{"id": "remote-hub", "ssh": "bad host"}]},
                {"hub": {"machine": "missing-hub"}, "machines": []},
            ):
                cfg.write_text(json.dumps(bad_cfg))
                bad = subprocess.run([sys.executable, str(SCRIPT), "deploy", "--", sys.executable, "-c", "pass"],
                                     env=env, capture_output=True, text=True, timeout=10)
                self.assertNotEqual(bad.returncode, 0)
                self.assertFalse(calls.exists())

    def test_stop_child_tolerates_vanished_process_group(self):
        with tempfile.TemporaryDirectory() as home:
            fake_child = MagicMock()
            fake_child.pid = 999999
            fake_child.poll.return_value = None
            handlers = {}

            def capture_signal(sig, handler):
                handlers[sig] = handler

            wait_calls = 0

            def fake_wait(**kwargs):
                nonlocal wait_calls
                wait_calls += 1
                if wait_calls == 1:
                    handlers[signal.SIGTERM](signal.SIGTERM, None)
                if wait_calls == 2:
                    raise subprocess.TimeoutExpired(cmd="true", timeout=3)
                return -signal.SIGKILL

            fake_child.wait.side_effect = fake_wait
            env = dict(os.environ, HOME=home)
            env.pop("PERSONA_OPERATION_LOCKS", None)
            with patch.dict(os.environ, env, clear=True), \
                    patch.object(sys, "argv", ["operation_lock.py", "release", "--", "true"]), \
                    patch.object(operation_lock.subprocess, "Popen", return_value=fake_child), \
                    patch.object(operation_lock.signal, "signal", side_effect=capture_signal), \
                    patch.object(operation_lock.os, "killpg", side_effect=ProcessLookupError):
                with self.assertRaises(SystemExit) as cm:
                    operation_lock.main()
            self.assertEqual(cm.exception.code, 128 + signal.SIGTERM)

    def test_stop_child_tolerates_eperm_and_finally_waits_remote_when_stdin_close_fails(self):
        with self.subTest("killpg_eperm"), tempfile.TemporaryDirectory() as home:
            fake_child = MagicMock()
            fake_child.pid = 999999
            fake_child.poll.return_value = None
            handlers = {}

            def capture_signal(sig, handler):
                handlers[sig] = handler

            wait_calls = 0

            def fake_wait(**kwargs):
                nonlocal wait_calls
                wait_calls += 1
                if wait_calls == 1:
                    handlers[signal.SIGTERM](signal.SIGTERM, None)
                if wait_calls == 2:
                    raise subprocess.TimeoutExpired(cmd="true", timeout=3)
                return -signal.SIGKILL

            fake_child.wait.side_effect = fake_wait
            env = dict(os.environ, HOME=home)
            env.pop("PERSONA_OPERATION_LOCKS", None)
            with patch.dict(os.environ, env, clear=True), \
                    patch.object(sys, "argv", ["operation_lock.py", "release", "--", "true"]), \
                    patch.object(operation_lock.subprocess, "Popen", return_value=fake_child), \
                    patch.object(operation_lock.signal, "signal", side_effect=capture_signal), \
                    patch.object(operation_lock.os, "killpg", side_effect=PermissionError):
                with self.assertRaises(SystemExit) as cm:
                    operation_lock.main()
            self.assertEqual(cm.exception.code, 128 + signal.SIGTERM)

        with self.subTest("remote_stdin_broken_pipe_still_waits_and_closes_stdout"), tempfile.TemporaryDirectory() as home:
            fake_remote = MagicMock()
            fake_remote.stdout.readline.return_value = "READY\n"
            fake_remote.stdin.close.side_effect = BrokenPipeError("ssh exited")
            fake_remote.poll.return_value = None
            fake_remote.wait.return_value = 0

            fake_child = MagicMock()
            fake_child.pid = 999998
            fake_child.wait.return_value = 0

            cfg = {"hub": {"machine": "remote-hub"}, "machines": [
                {"id": "remote-hub", "ssh": "hub.example.test", "hostnames": ["other-host.invalid"]},
            ]}
            env = dict(os.environ, HOME=home)
            env.pop("PERSONA_OPERATION_LOCKS", None)
            with patch.dict(os.environ, env, clear=True), \
                    patch.object(sys, "argv", ["operation_lock.py", "deploy", "--", "true"]), \
                    patch.object(operation_lock, "load", return_value=cfg), \
                    patch.object(operation_lock.subprocess, "check_output", return_value=""), \
                    patch.object(operation_lock.select, "select", return_value=([fake_remote.stdout], [], [])), \
                    patch.object(operation_lock.subprocess, "Popen", side_effect=[fake_remote, fake_child]):
                result = operation_lock.main()
            self.assertEqual(result, 0)
            fake_remote.wait.assert_called_once_with(timeout=5)
            fake_remote.stdout.close.assert_called_once()


if __name__ == "__main__":
    unittest.main()
