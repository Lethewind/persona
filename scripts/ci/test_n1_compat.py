import os
import subprocess
import sys
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import n1_compat  # noqa: E402


class ChoosePreviousTests(unittest.TestCase):
    def test_newest_stable_tag_not_at_head(self):
        tags = [("v0.15.0", "head"), ("v0.14.0", "old"), ("v0.13.0", "older")]
        self.assertEqual("v0.14.0", n1_compat.choose_previous(tags, "head"))

    def test_prerelease_tags_are_skipped(self):
        self.assertEqual("v0.13.0", n1_compat.choose_previous([("v0.14.0-beta.1", "x"), ("v0.13.0", "y")], "head"))

    def test_no_previous_release(self):
        self.assertIsNone(n1_compat.choose_previous([("v0.13.0-beta.5", "head")], "head"))


class WireTests(unittest.TestCase):
    def test_release_recorder_compares_typed_frames_and_replays_captures_separately(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            probe = Path("server/internal/compatprobe")
            previous = root / "previous"
            (previous / probe).mkdir(parents=True)
            (root / probe / "testdata").mkdir(parents=True)
            (root / probe / "wire_corpus_test.go").touch()
            frozen = root / probe / "testdata/wire-corpus-v0.16.0.json"
            frozen.write_text('{"nodeproto.handshake":{"version":1},"app.hello":{"protocol":1}}')
            with patch.object(n1_compat, "ROOT", root), patch.object(n1_compat, "go_test") as run:
                recorded = root / "wire.json"
                recorded.write_text('{"nodeproto.handshake":{"version":1}}')
                n1_compat.check_wire("v0.16.0", previous, {})
                run.assert_any_call(previous / "server", "^TestRecordWireCorpus$", {"PERSONA_WIRE_CORPUS_OUT": str(recorded)},
                                    "release wire recorder", "compatprobe")
                run.assert_called_with(root / "server", "^TestWireCorpusReplay$", {}, "wire replay", "compatprobe")
                recorded.write_text('{"nodeproto.handshake":{"version":2}}')
                with self.assertRaisesRegex(n1_compat.Failed, "differ from the frozen corpus"):
                    n1_compat.check_wire("v0.16.0", previous, {})


class PostgresCleanupTests(unittest.TestCase):
    def test_start_postgres_removes_container_when_readiness_times_out(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(argv)
            if argv[1] == "exec":
                return subprocess.CompletedProcess(argv, 1, "", "starting")
            return subprocess.CompletedProcess(argv, 0, "", "")

        with patch.object(n1_compat.subprocess, "run", side_effect=fake_run), \
                patch.object(n1_compat.time, "monotonic", side_effect=[0.0, 91.0]), \
                patch.object(n1_compat.time, "sleep"):
            with self.assertRaisesRegex(n1_compat.Failed, "readiness timed out"):
                n1_compat.start_postgres("persona-n1-timeout")
        self.assertIn([n1_compat.DOCKER, "rm", "-f", "persona-n1-timeout"], calls)

    def test_start_postgres_removes_container_when_port_lookup_fails(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(argv)
            if argv[1] == "port":
                raise subprocess.CalledProcessError(1, argv)
            return subprocess.CompletedProcess(argv, 0, "", "")

        with patch.object(n1_compat.subprocess, "run", side_effect=fake_run):
            with self.assertRaises(subprocess.CalledProcessError):
                n1_compat.start_postgres("persona-n1-portfail")
        self.assertIn([n1_compat.DOCKER, "rm", "-f", "persona-n1-portfail"], calls)

    def test_main_removes_container_if_setup_fails_before_worktree_step(self):
        calls = []

        def fake_run(argv, **kwargs):
            calls.append(argv)
            return subprocess.CompletedProcess(argv, 0, "", "")

        expected_container = f"persona-n1-{os.getpid()}"
        with patch.dict(os.environ, {"N1_PREVIOUS_TAG": "v0.16.0"}, clear=False), \
                patch.object(n1_compat, "git", return_value=subprocess.CompletedProcess([], 0, "a" * 40 + "\n", "")), \
                patch.object(n1_compat, "start_postgres", return_value="postgres://persona:n1-only@127.0.0.1:5432/persona"), \
                patch.object(n1_compat, "clean_environment", side_effect=OSError("env failed")), \
                patch.object(n1_compat.subprocess, "run", side_effect=fake_run):
            os.environ.pop("PERSONA_N1_DATABASE_URL", None)
            with self.assertRaisesRegex(OSError, "env failed"):
                n1_compat.main()
        self.assertIn([n1_compat.DOCKER, "rm", "-f", expected_container], calls)


if __name__ == "__main__":
    unittest.main()
