"""Exercise the executable and dependency cache without starting the connector or running pip."""
import hashlib
import io
import runpy
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from larkx_persona import real  # noqa: E402

PRIVATE = "/synthetic/private/path"


class LauncherTest(unittest.TestCase):
    def setUp(self):
        self.load_main = mock.Mock()

    def launch(self, version=(3, 9), missing=None):
        original_import = __import__

        def load(name, *args, **kwargs):
            if name == "larkx_persona.main":
                return self.load_main()
            if name == ("sqlite3" if missing == "_sqlite3" else missing):
                raise ModuleNotFoundError(PRIVATE, name=missing)
            return original_import(name, *args, **kwargs)

        self.stdout, self.stderr = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, "version_info", version), mock.patch.object(sys, "path", sys.path.copy()), \
                mock.patch("builtins.__import__", load), redirect_stdout(self.stdout), redirect_stderr(self.stderr):
            runpy.run_path(str(ROOT / "bin" / "larkx"), run_name="__main__")

    def test_failures_exit_before_importing_main(self):
        for version, missing, code, repair in (
            ((3, 8), "zoneinfo", "PYTHON_VERSION", "升级到 Python 3.9"),
            ((3, 9), "zoneinfo", "PYTHON_ZONEINFO", "安装包含该模块"),
            ((3, 9), "sqlite3", "PYTHON_SQLITE3", "安装带 _sqlite3"),
            ((3, 9), "_sqlite3", "PYTHON_SQLITE3", "安装带 _sqlite3"),
        ):
            with self.subTest(version=version, missing=missing):
                with self.assertRaises(SystemExit) as exit:
                    self.launch(version, missing)
                self.assertEqual(exit.exception.code, 1)
                self.load_main.assert_not_called()
                self.assertEqual(self.stdout.getvalue(), "")
                diagnostic = self.stderr.getvalue()
                self.assertEqual(len(diagnostic.splitlines()), 1)
                self.assertIn("[" + code + "]", diagnostic)
                self.assertIn(repair, diagnostic)
                self.assertNotIn(PRIVATE, diagnostic)
                self.assertNotIn("synthetic", diagnostic)

    def test_supported_python_leaves_stdout_to_main(self):
        self.load_main.return_value.main.side_effect = lambda: print('{"protocol":1}')
        self.launch()
        self.load_main.return_value.main.assert_called_once_with()
        self.assertEqual(self.stdout.getvalue(), '{"protocol":1}\n')
        self.assertEqual(self.stderr.getvalue(), "")

    def test_other_import_errors_propagate(self):
        self.load_main.side_effect = ImportError("unrelated")
        with self.assertRaisesRegex(ImportError, "unrelated"):
            self.launch()


class DependencyTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.requirements = root / "requirements.txt"
        contents = b"example==1 --hash=sha256:" + b"a" * 64 + b"\n"
        self.requirements.write_bytes(contents)
        digest = hashlib.sha256(contents).hexdigest()[:12]
        self.cache = root / f"deps-py{sys.version_info.major}{sys.version_info.minor}-{digest}"
        self.building = self.cache.with_suffix(".new")
        self.backend = real.RealBackend(tmp.name, tmp.name, "feishu")
        patch = mock.patch.object(real.subprocess, "run")
        self.run = patch.start()
        self.addCleanup(patch.stop)

    def assert_failure(self, code, repair):
        with redirect_stdout(io.StringIO()) as out, redirect_stderr(io.StringIO()) as err:
            with self.assertRaises(RuntimeError) as caught:
                self.backend._deps()
        self.assertEqual(out.getvalue() + err.getvalue(), "")
        self.assertIsNone(caught.exception.__context__)
        self.assertIsNone(caught.exception.__cause__)
        message = str(caught.exception)
        self.assertTrue(message.startswith("[" + code + "] "), message)
        self.assertIn(repair, message)
        self.assertNotIn(PRIVATE, message)
        self.assertNotIn("synthetic", message)
        self.assertNotIn(str(self.cache.parent), message)
        self.assertFalse(self.cache.exists())

    def test_cache_hit_needs_no_pip(self):
        self.cache.mkdir()
        with mock.patch.dict(sys.modules, {"pip": None}):
            self.assertEqual(self.backend._deps(), str(self.cache))
        self.run.assert_not_called()

    def test_pip_stderr_only_selects_a_diagnostic(self):
        for output, code, repair in (
            (b"No module named pip", "PIP_MISSING", "ensurepip"),
            (b"No module named 'pip._internal'", "PIP_MISSING", "ensurepip"),
            (b"Read timed out.", "PIP_TIMEOUT", "代理"),
            (b"ProxyError\nERROR: No matching distribution found", "PIP_NETWORK", "代理"),
            (b"Temporary failure in name resolution", "PIP_NETWORK", "网络"),
            (b"SSLError: CERTIFICATE_VERIFY_FAILED", "PIP_NETWORK", "证书"),
            (b"THESE PACKAGES DO NOT MATCH THE HASHES FROM THE REQUIREMENTS FILE", "PIP_HASH", "核对"),
            (b"other error\xff", "PIP_INSTALL", "pip 版本"),
        ):
            with self.subTest(output=output):
                self.run.return_value = subprocess.CompletedProcess([], 1, stderr=output + b"\n" + PRIVATE.encode())
                self.assert_failure(code, repair)

    def test_process_failures_never_chain_the_command_or_output(self):
        self.run.side_effect = subprocess.TimeoutExpired([PRIVATE], 300, stderr=PRIVATE.encode())
        self.assert_failure("PIP_TIMEOUT", "代理")
        self.run.side_effect = FileNotFoundError(PRIVATE)
        self.assert_failure("PIP_START", "执行权限")

    def test_unreadable_requirements_hide_local_paths(self):
        self.requirements.unlink()
        self.assert_failure("DEPS_IO", "扩展包")
        self.run.assert_not_called()

    def test_retry_rebuilds_from_scratch_and_only_publishes_success(self):
        old = self.cache.parent / "deps-py39-aaaaaaaaaaaa"
        old.mkdir()
        self.building.mkdir()

        def install(command, **kwargs):
            self.assertFalse(self.building.exists())
            self.building.mkdir()
            return subprocess.CompletedProcess(command, 1 if self.run.call_count == 1 else 0, stderr=b"")

        self.run.side_effect = install
        self.assert_failure("PIP_INSTALL", "重试")
        self.assertTrue(old.is_dir())
        self.assertFalse(self.building.exists())
        self.assertEqual(self.backend._deps(), str(self.cache))
        self.assertTrue(self.cache.is_dir())
        self.assertFalse(old.exists())
        self.assertFalse(self.building.exists())
        self.assertEqual(self.backend._deps(), str(self.cache))
        expected = mock.call(
            [sys.executable, "-m", "pip", "install", "--quiet", "--disable-pip-version-check", "--no-input",
             "--index-url", "https://pypi.org/simple", "--require-hashes", "--target", str(self.building),
             "-r", str(self.requirements)],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=300)
        self.assertEqual(self.run.call_args_list, [expected, expected])
