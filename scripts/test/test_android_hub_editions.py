"""The Android hub-edition harness must apply the same opt-in oracle as core-only-smoke (#21346).

`scripts/ci/android-core-only-hub.py` drives the production Android client against a disposable full hub. A fresh
sandbox hub has no `modules` settings row, so every built-in module loads except the ids in the combined opt-in
oracle: `modapi.OptInModules()`, settings defaults and module.json `"default": "off"`. Comparing the loaded list
against every `module.json` directory therefore fails the full phase with "manager modules differ from the build
manifest" even though the hub behaves correctly.

These tests pin the oracle to `module_ids() - opt_in_ids()` and pin the Compose lint-safe state collection in the
Cron editor test that the same Android lane runs.
"""

import importlib.util
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CI_DIR = ROOT / "scripts" / "ci"


def _load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


smoke = _load("core_only_smoke_under_test", CI_DIR / "core-only-smoke.py")
android_hub = _load("android_core_only_hub_under_test", CI_DIR / "android-core-only-hub.py")

ANDROID_HUB_SOURCE = (CI_DIR / "android-core-only-hub.py").read_text()
CRON_TEST = (ROOT / "android/feature/assistant/src/test/kotlin/persona/feature/assistant/proactive/CronTaskEditorTest.kt").read_text()


class AndroidHubEditionOracleTests(unittest.TestCase):
    def test_opt_in_ids_match_default_off_manifests(self):
        opt_in = set(smoke.opt_in_ids())
        manifest_off = set()
        for manifest in (ROOT / "server/internal/modules").glob("*/module.json"):
            import json
            data = json.loads(manifest.read_text())
            if data.get("default") == "off":
                manifest_off.add(data["id"])
        # Health and recording now register from the composition root, while external review is a settings opt-in.
        self.assertEqual(opt_in, manifest_off | {"external-review", "health", "recording"})
        self.assertEqual(manifest_off, {"execution-pools", "personal-todos", "task-workspace"})

    def test_full_edition_expected_set_excludes_opt_in(self):
        manifest = set(smoke.module_ids())
        expected = manifest - set(smoke.opt_in_ids())
        self.assertTrue(expected)
        self.assertNotIn("personal-todos", expected)
        self.assertNotIn("task-workspace", expected)
        self.assertNotIn("execution-pools", expected)
        self.assertNotIn("external-review", expected)
        self.assertNotIn("health", expected)
        self.assertNotIn("recording", expected)
        # The manager log lists every default-on built-in kernel module in
        # server/internal/modules/all (including standard-extension wrappers that
        # register module metadata in modules = append(...)).
        observed = {
            "captures",
            "computer-use",
            "engines-extra", "github", "imessage",
            "lark", "mail", "message-reactions", "phone-extra", "screen-share",
            "voice", "volc",
        }
        self.assertEqual(expected, observed)

    def test_android_hub_script_uses_the_opt_in_oracle(self):
        # The full phase must derive its expectation from opt_in_ids(), not compare against every manifest directory.
        self.assertIn("smoke.opt_in_ids()", ANDROID_HUB_SOURCE)
        self.assertIn("set(manifest_ids) - opt_in_ids", ANDROID_HUB_SOURCE)
        # The health-flag loop must use the same per-module expectation rather than flagging opt-in modules on.
        self.assertIn("expected_flag = edition == \"full\" and module in expected_modules", ANDROID_HUB_SOURCE)
        # The stale unconditional equality must not return.
        self.assertNotIn('check((set(loaded) == set(module_ids))', ANDROID_HUB_SOURCE)

    def test_default_off_module_ids_include_opt_in_and_default_off_standard_extensions(self):
        default_off = set(android_hub.default_off_module_ids())
        self.assertTrue(set(smoke.opt_in_ids()) <= default_off)
        self.assertIn("weekly-review", default_off)
        self.assertIn("imessage", default_off)
        self.assertIn("cache-monitor", default_off)
        self.assertIn("openai-speech", default_off)
        self.assertIn("volc", default_off)
        # Default-on modules and standard extensions must not be marked default-off.
        for active_by_default in ("voice", "knowledge-ui", "briefing", "knowledge-history", "second-opinion", "web-publishing"):
            self.assertNotIn(active_by_default, default_off)

    def test_validate_proof_handles_default_off_carried_modules(self):
        def make_proof(edition, *, active, flags, unregistered, active_unregistered, inactive_pages):
            full = edition == "full"
            recording_on = full and "recording" not in set(android_hub.default_off_module_ids())
            return {
                "schema": 1,
                "run_id": "run1",
                "edition": edition,
                "device_credential_issued": True,
                "current_device_confirmed": True,
                "modules_marker": True,
                "core_reads": {
                    "installed_managers": 1,
                    "sessions": 0,
                    "inbox_items": 0,
                    "todos": 0,
                    "paired_devices": 1,
                },
                "carried_modules": ["knowledge-ui", "voice", "weekly-review"],
                "active_modules": active,
                "hub_modules": {"recording": recording_on, "lark": full, "mail": full},
                "unregistered_module_debug_pages": unregistered,
                "unregistered_active_module_debug_pages": active_unregistered,
                "inactive_module_debug_pages": inactive_pages,
                "module_flags": flags,
            }

        full_flags = ["modules", "module.knowledge-ui", "module.voice", "module.lark", "module.mail"]
        android_hub.validate_proof(
            make_proof("full", active=["knowledge-ui", "voice"], flags=full_flags,
                       unregistered=1, active_unregistered=0, inactive_pages=1),
            "full", "run1",
        )
        android_hub.validate_proof(
            make_proof("core-only", active=[], flags=["modules"],
                       unregistered=3, active_unregistered=0, inactive_pages=3),
            "core-only", "run1",
        )
        # Default-off weekly-review erroneously flagged or active on a fresh full hub must fail.
        with self.assertRaises(android_hub.Failed):
            android_hub.validate_proof(
                make_proof("full", active=["knowledge-ui", "voice", "weekly-review"],
                           flags=full_flags + ["module.weekly-review"],
                           unregistered=0, active_unregistered=0, inactive_pages=0),
                "full", "run1",
            )
        # Active carried module leaving an unregistered debug page must fail.
        with self.assertRaises(android_hub.Failed):
            android_hub.validate_proof(
                make_proof("full", active=["knowledge-ui", "voice"], flags=full_flags,
                           unregistered=1, active_unregistered=1, inactive_pages=1),
                "full", "run1",
            )

    def test_cron_editor_test_collects_state_in_composition(self):
        self.assertIn("import androidx.lifecycle.compose.collectAsStateWithLifecycle", CRON_TEST)
        self.assertIn("val state by store.state.collectAsStateWithLifecycle()", CRON_TEST)
        # Reading the StateFlow's value directly inside setContent trips StateFlowValueCalledInComposition.
        self.assertNotIn("state = store.state.value", CRON_TEST)

    def test_run_gradle_passes_jvm_overrides_with_gradle_property_for_kotlin_daemon(self):
        import os
        from unittest import mock

        seen = []

        def fake_run(command, cwd, env, timeout):
            seen.append(command)
            return mock.Mock(returncode=0)

        with mock.patch.object(android_hub.subprocess, "run", side_effect=fake_run):
            with mock.patch.dict(os.environ, {
                "ANDROID_CI_MAX_WORKERS": "8",
                "ANDROID_CI_GRADLE_JVMARGS": "-Xmx12g -Xss2m -Dfile.encoding=UTF-8",
                "ANDROID_CI_KOTLIN_JVMARGS": "-Xmx8g -Xss2m",
            }, clear=False):
                android_hub.run_gradle(Path("/tmp/android"), Path("/tmp/fixture.json"), Path("/tmp/home"), 60)

        self.assertEqual(len(seen), 1)
        cmd = seen[0]
        self.assertIn("--max-workers=8", cmd)
        self.assertIn("-Dorg.gradle.jvmargs=-Xmx12g -Xss2m -Dfile.encoding=UTF-8", cmd)
        self.assertIn("-Pkotlin.daemon.jvmargs=-Xmx8g -Xss2m", cmd)
        self.assertNotIn("-Dkotlin.daemon.jvmargs=-Xmx8g -Xss2m", cmd)

    def test_selected_editions_supports_single_and_combined_modes(self):
        self.assertEqual(android_hub.selected_editions("both"), ("core-only", "full"))
        self.assertEqual(android_hub.selected_editions("core-only"), ("core-only",))
        self.assertEqual(android_hub.selected_editions("full"), ("full",))
        with self.assertRaises(ValueError):
            android_hub.selected_editions("unknown")

    def test_hub_script_waits_for_health_modules_marker_projection(self):
        self.assertIn('smoke.wait_for(f"{edition} hub modules marker"', ANDROID_HUB_SOURCE)


if __name__ == "__main__":
    unittest.main()
