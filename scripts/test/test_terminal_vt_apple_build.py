"""Apple slice selection and portable metadata, without requiring an Apple SDK."""
import importlib.util
import os
from pathlib import Path
import plistlib
import sys
import tempfile
import unittest
from unittest.mock import patch


SCRIPTS = Path(__file__).resolve().parents[2] / "native/terminal-vt/scripts"
sys.path.insert(0, str(SCRIPTS))
SPEC = importlib.util.spec_from_file_location("terminal_vt_build_apple", SCRIPTS / "build_apple.py")
BUILD = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = BUILD
SPEC.loader.exec_module(BUILD)


class AppleSlicesTests(unittest.TestCase):
    def slices(self, system, machine, simulator_only=False):
        with patch.object(BUILD.platform, "machine", return_value=machine), patch.dict(
            os.environ, {"IPHONEOS_DEPLOYMENT_TARGET": "18.0", "MACOSX_DEPLOYMENT_TARGET": "15.0"}
        ):
            return BUILD.selected_slices(system, simulator_only)

    def test_intel_mac_keeps_device_arm64_and_builds_native_simulator_and_mac(self):
        slices = self.slices("Darwin", "x86_64")
        self.assertEqual([s.identifier for s in slices], ["ios-arm64", "ios-x86_64-simulator", "macos-x86_64"])
        self.assertEqual([s.zig_target for s in slices], ["aarch64-ios.18.0", "x86_64-ios.18.0-simulator", "x86_64-macos.15.0"])
        self.assertEqual([s.clang_target for s in slices], ["arm64-apple-ios18.0", "x86_64-apple-ios18.0-simulator", "x86_64-apple-macos15.0"])

    def test_other_hosts_keep_their_arm64_slices(self):
        for system, machine, identifiers in [
            ("Darwin", "arm64", ["ios-arm64", "ios-arm64-simulator", "macos-arm64"]),
            ("Linux", "x86_64", ["ios-arm64", "ios-arm64-simulator"]),
            ("Linux", "aarch64", ["ios-arm64", "ios-arm64-simulator"]),
        ]:
            with self.subTest(system=system, machine=machine):
                self.assertEqual([s.identifier for s in self.slices(system, machine)], identifiers)

    def test_simulator_only_uses_the_same_host_architecture(self):
        for system, machine in [("Darwin", "x86_64"), ("Darwin", "arm64"), ("Linux", "x86_64")]:
            with self.subTest(system=system, machine=machine):
                self.assertEqual(self.slices(system, machine, True), [self.slices(system, machine)[1]])

    def test_portable_metadata_and_archive_paths_match_each_slice(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            headers = root / "headers"
            headers.mkdir()
            (headers / BUILD.HEADER).write_text("/* test header */\n")
            slices = self.slices("Darwin", "x86_64")
            archives = {}
            for item in slices:
                archives[item.identifier] = root / (item.identifier + ".a")
                archives[item.identifier].write_bytes(item.identifier.encode())
            output = root / "portable.xcframework"
            BUILD.write_portable(output, slices, archives, headers)
            entries = plistlib.loads((output / "Info.plist").read_bytes())["AvailableLibraries"]
            for item, entry in zip(slices, entries):
                self.assertEqual(entry["LibraryIdentifier"], item.identifier)
                self.assertEqual(entry["SupportedArchitectures"], [item.arch])
                self.assertEqual(entry["SupportedPlatform"], item.platform)
                self.assertEqual(entry.get("SupportedPlatformVariant", ""), item.variant)
                self.assertEqual((output / item.identifier / BUILD.LIBRARY).read_bytes(), archives[item.identifier].read_bytes())
                self.assertEqual((output / item.identifier / "Headers" / BUILD.HEADER).read_bytes(), (headers / BUILD.HEADER).read_bytes())

    def test_only_matching_macos_architecture_executes_the_link_probe(self):
        for machine in ("x86_64", "arm64"):
            with self.subTest(machine=machine), tempfile.TemporaryDirectory() as temp:
                root = Path(temp)
                slices = [BUILD.Slice("macos", "macosx", "MacOSX", "15.0", arch=arch)
                          for arch in ("arm64", "x86_64")]
                slices += [BUILD.Slice("ios", "iphonesimulator", "iPhoneSimulator", "18.0", "simulator", arch=machine)]
                with patch.object(BUILD.platform, "machine", return_value=machine), patch.object(
                    BUILD.subprocess, "run"
                ) as run, patch.object(BUILD, "output_of", return_value="probe:\n\t/usr/lib/libSystem.B.dylib (compatibility version 1.0.0)"):
                    BUILD.verify_libsystem(root, slices, {"macosx": root, "iphonesimulator": root}, root, {})
                executed = [call.args[0] for call in run.call_args_list if len(call.args[0]) == 1]
                self.assertEqual(executed, [[root / ("check-macos-" + machine)]])


class TerminalVtBuildSupportTests(unittest.TestCase):
    def test_parse_jobs_preserves_default_and_allows_high_core_ci(self):
        support_spec = importlib.util.spec_from_file_location("terminal_vt_build_support_test", SCRIPTS / "build_support.py")
        support = importlib.util.module_from_spec(support_spec)
        support_spec.loader.exec_module(support)
        self.assertEqual(support.MANIFEST["defaults"]["jobs"], 2)
        for valid in ("1", "2", "4", "8", "16"):
            self.assertEqual(support.parse_jobs(valid), valid)
        for invalid in ("", "0", "-1", "17", "32", "two"):
            with self.assertRaises(ValueError):
                support.parse_jobs(invalid)


if __name__ == "__main__":
    unittest.main()
