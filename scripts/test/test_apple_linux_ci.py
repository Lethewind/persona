"""Tests for scripts/ci/apple-linux.sh (Linux-runnable iOS automated verification)."""

from pathlib import Path
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parent))  # scripts/test/, for fake_exe
import fake_exe  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/ci/apple-linux.sh"


class AppleLinuxCITests(unittest.TestCase):
    def test_script_exists_is_executable_and_has_valid_bash_syntax(self):
        self.assertTrue(SCRIPT.is_file())
        self.assertTrue(os.access(SCRIPT, os.X_OK), "scripts/ci/apple-linux.sh must be executable")
        res = subprocess.run([host_bash.bash(), "-n", str(SCRIPT)], capture_output=True, text=True, timeout=30)
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_rejects_unknown_lane_and_extra_arguments(self):
        for args in (["unknown-lane"], ["all", "extra"]):
            with self.subTest(args=args):
                res = subprocess.run(
                    [host_bash.bash(), str(SCRIPT), *args],
                    cwd=ROOT, capture_output=True, text=True, timeout=30,
                )
                self.assertEqual(res.returncode, 2, res.stdout + res.stderr)

    def test_declares_all_expected_packages_and_mock_hub_enforcement(self):
        text = SCRIPT.read_text(encoding="utf-8")
        for marker in (
            "test_apple_no_callkit.py",
            "test_apple_compiler_traps.py",
            "test_apple_no_macos_branches.py",
            "-frontend",
            "-parse",
            "-swift-version",
            "scripts/mock/mock_hub.py",
            'PERSONA_E2E_HUB_REQUIRED="1"',
            "run_swift_package PersonaWire",
            "run_swift_package PersonaAppCore",
            "run_swift_package PersonaSettings",
            "run_swift_package PersonaChat 300",
            "run_swift_package PersonaAssistant 300",
            "run_swift_package PersonaAgentSwitch",
            "run_swift_package PersonaIntegrations",
            "run_swift_package TasksKernel",
            "run_swift_package PersonaNavigationSchedules",
            "run_swift_package PersonaInputKit",
            "run_swift_package PersonaScreenCore",
            "run_swift_package PersonaScreenKit",
            "run_swift_package PersonaCore",
            "scripts/test/isolation-lint",
            "-warnings-as-errors",
        ):
            self.assertIn(marker, text)

    def test_fails_clearly_when_non_linux_or_missing_swift_toolchain(self):
        if sys.platform != "win32":
            with tempfile.TemporaryDirectory(prefix="apple-linux-test-") as tmp:
                fake_bin = Path(tmp) / "bin"
                fake_bin.mkdir()
                fake_exe.write(fake_bin / "uname", "#!/bin/sh\necho Darwin\n")
                env = dict(os.environ, PATH=f"{fake_bin}:{os.environ['PATH']}")
                res = subprocess.run(
                    [host_bash.bash(), str(SCRIPT), "guards"],
                    cwd=ROOT, env=env, capture_output=True, text=True, timeout=30,
                )
                self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
                self.assertIn("requires Linux", res.stderr)

        if sys.platform == "linux":
            env = dict(os.environ, SWIFT_BIN="/nonexistent/swift", PATH="/usr/bin:/bin")
            res = subprocess.run(
                [host_bash.bash(), str(SCRIPT), "syntax"],
                cwd=ROOT, env=env, capture_output=True, text=True, timeout=30,
            )
            self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
            self.assertIn("missing swift toolchain", res.stderr)

    def test_persona_core_linux_modulemap_points_to_real_c_header(self):
        modulemap = ROOT / "apple/Packages/PersonaCore/Sources/PersonaCoreCLinux/module.modulemap"
        self.assertTrue(modulemap.is_file())
        content = modulemap.read_text(encoding="utf-8")
        self.assertIn("module PersonaCoreC", content)
        header_rel = content.split('header "', 1)[1].split('"', 1)[0]
        resolved = (modulemap.parent / header_rel).resolve()
        self.assertEqual(resolved, (ROOT / "native/app-core/crates/persona-core-ffi/include/persona_core.h").resolve())
        self.assertTrue(resolved.is_file())


if __name__ == "__main__":
    unittest.main()
