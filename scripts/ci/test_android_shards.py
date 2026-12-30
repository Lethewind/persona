import importlib.util
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
ANDROID_ROOT = ROOT / "android"
SPEC = importlib.util.spec_from_file_location("android_shards", HERE / "android-shards.py")
shards = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(shards)
SETTINGS = (ANDROID_ROOT / "settings.gradle.kts").read_text()
CI_LANES = shards.LANES[1:]


def expected_tasks(source, android_root=None):
    """The complete disjoint set of unit test, Android lint, build and guard tasks."""
    projects = shards.modules(source)
    lintable = shards.lintable_modules(projects, android_root)
    return (
        [project + ":test" for project in projects]
        + [project + ":lint" for project in lintable]
        + [":app:assembleDebug", ":app:moduleGuard"]
    )


class ShardTests(unittest.TestCase):
    def test_seventeen_lanes_run_every_test_lint_and_build_task_disjointly(self):
        synthetic = (
            'include(":app", ":core:new", ":feature:chat", ":feature:settings", '
            '":feature:agents", ":feature:assistant", ":feature:a", ":feature:b", '
            '":platform:new", ":module:new", ":spacepro", ":new")'
        )
        for source, android_root in ((SETTINGS, ANDROID_ROOT), (synthetic, None)):
            with self.subTest(source=source[:40]):
                selected = [task for lane in CI_LANES for task in shards.tasks(source, lane, android_root=android_root)]
                want = expected_tasks(source, android_root=android_root)
                self.assertEqual(len(selected), len(set(selected)))
                self.assertEqual(sorted(selected), sorted(want))

    def test_every_test_lint_and_build_task_lands_in_exactly_one_lane(self):
        projects = shards.modules(SETTINGS)
        lintable = shards.lintable_modules(projects, ANDROID_ROOT)
        lanes = {lane: shards.tasks(SETTINGS, lane, android_root=ANDROID_ROOT) for lane in CI_LANES}
        self.assertEqual(len(lanes), 17)
        for task in [project + ":test" for project in projects] + [project + ":lint" for project in lintable] + [":app:assembleDebug", ":app:moduleGuard"]:
            self.assertEqual(sum(task in selected for selected in lanes.values()), 1, task)
        special_empty = ("core-alone-test", "core-alone-lint", "hub-edition-core-only", "hub-edition-full")
        self.assertTrue(all(tasks for lane, tasks in lanes.items() if lane not in special_empty))
        for lane in special_empty:
            self.assertEqual(lanes[lane], [])
        self.assertIn(":core:data:lint", lanes["lint-core-module"])
        self.assertIn(":module:voice:lint", lanes["lint-core-module"])
        self.assertNotIn(":core:contracts:lint", lanes["lint-core-module"])  # pure JVM library has no Android lint task
        self.assertEqual(lanes["lint-feature-heavy"], [":feature:chat:lint", ":feature:settings:lint"])
        self.assertIn(":feature:assistant:lint", lanes["lint-feature-other"])
        self.assertEqual(lanes["lint-app"], [":app:lint"])
        self.assertIn(":spacepro:lint", lanes["lint-platform-spacepro"])
        self.assertIn(":platform:notify:lint", lanes["lint-platform-spacepro"])
        self.assertEqual(lanes["build-checks"], [":app:assembleDebug", ":app:moduleGuard"])
        self.assertEqual(lanes["test-feature-chat"], [":feature:chat:test"])
        self.assertEqual(lanes["test-feature-settings"], [":feature:settings:test"])
        self.assertEqual(lanes["test-feature-assistant-agents"], [":feature:agents:test", ":feature:assistant:test"])
        self.assertIn(":feature:inbox:test", lanes["test-feature-other"])
        self.assertIn(":feature:terminal:test", lanes["test-feature-other"])
        self.assertIn(":core:contracts:test", lanes["test-core-module"])  # JVM test lifecycle stays covered.
        self.assertIn(":module:voice:test", lanes["test-core-module"])  # The modules' own tests (#13433).
        self.assertEqual(lanes["test-app"], [":app:test"])  # Debug and Release, not testDebugUnitTest.
        self.assertIn(":spacepro:test", lanes["test-platform-spacepro"])
        self.assertIn(":platform:notify:test", lanes["test-platform-spacepro"])

    def test_literals_multiline_comments_duplicates_and_included_builds(self):
        source = '''
        includeBuild("build-logic")
        // include(":ignored")
        /* outer /* include(":ignored:too") */ comment */
        val text = "include(\\\":ignored\\\") // not a comment"
        val raw = """include(":ignored:raw")"""
        include(":app", /* inline */ ":core:domain",)
        include(
            ":feature:new", ":core:domain"
        )
        '''
        self.assertEqual(shards.modules(source), [":app", ":core:domain", ":feature:new"])

    def test_new_modules_and_nested_paths_have_a_fallback(self):
        source = 'include(":app", ":core:new", ":feature:new:deep", ":platform:new", ":new", ":core", ":module:new")'
        self.assertEqual(shards.tasks(source, "lint-core-module"), [":core:new:lint", ":module:new:lint"])
        self.assertEqual(shards.tasks(source, "lint-feature-heavy"), [])
        self.assertEqual(shards.tasks(source, "lint-feature-other"), [":feature:new:deep:lint"])
        self.assertEqual(shards.tasks(source, "lint-app"), [":app:lint"])
        self.assertEqual(shards.tasks(source, "lint-platform-spacepro"), [":core:lint", ":new:lint", ":platform:new:lint"])
        self.assertEqual(shards.tasks(source, "build-checks"), [":app:assembleDebug", ":app:moduleGuard"])
        self.assertEqual(shards.tasks(source, "test-feature-chat"), [])
        self.assertEqual(shards.tasks(source, "test-feature-settings"), [])
        self.assertEqual(shards.tasks(source, "test-feature-assistant-agents"), [])
        self.assertEqual(shards.tasks(source, "test-feature-other"), [":feature:new:deep:test"])
        self.assertEqual(shards.tasks(source, "test-core-module"), [":core:new:test", ":module:new:test"])
        self.assertEqual(shards.tasks(source, "test-app"), [":app:test"])
        self.assertEqual(shards.tasks(source, "test-platform-spacepro"), [":core:test", ":new:test", ":platform:new:test"])
        self.assertEqual(shards.tasks(source, "core-alone-test"), [])
        self.assertEqual(shards.tasks(source, "core-alone-lint"), [])
        self.assertEqual(shards.tasks(source, "hub-edition-core-only"), [])
        self.assertEqual(shards.tasks(source, "hub-edition-full"), [])

    def test_lintable_modules_fails_closed_on_missing_or_unknown_build_script(self):
        with tempfile.TemporaryDirectory(prefix="persona-android-lintable-") as tmp:
            root = Path(tmp)
            with self.assertRaises(ValueError):
                shards.lintable_modules([":app"], root)
            (root / "app").mkdir()
            (root / "app/build.gradle.kts").write_text('plugins { id("unknown.plugin") }\n')
            with self.assertRaises(ValueError):
                shards.lintable_modules([":app"], root)

    def test_full_and_build_checks_keep_expected_selectors(self):
        self.assertEqual(shards.tasks(SETTINGS, "full", android_root=ANDROID_ROOT),
                         ["lint", "test", ":app:assembleDebug", ":app:moduleGuard"])
        self.assertEqual(shards.tasks(SETTINGS, "build-checks", android_root=ANDROID_ROOT),
                         [":app:assembleDebug", ":app:moduleGuard"])
        self.assertEqual(shards.tasks('include(":app")', "build-checks"),
                         [":app:assembleDebug", ":app:moduleGuard"])

    def test_computed_or_malformed_declarations_fail_closed(self):
        for source in ('include(projects)', 'include(":core:$name")', 'include(":core:" + name)',
                       'include(":a" ":b")', 'include()', 'include(":a",', 'include(":../bad")',
                       'includeBuild("build-logic")', '/* unterminated', '"""unterminated',
                       'listOf(":new").forEach(::include)', 'include(":a"); include(extra)'):
            with self.subTest(source=source), self.assertRaises(ValueError):
                shards.modules(source)
        with self.assertRaises(ValueError):
            shards.tasks(SETTINGS, "typo")

    def test_cli_settings_errors_are_nonzero_without_task_output(self):
        result = subprocess.run(["python3", "-B", str(HERE / "android-shards.py"),
                                 "--settings", str(HERE / "missing-settings.gradle.kts"),
                                 "--lane", "test-app"], capture_output=True, text=True, timeout=10)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertIn("FAILED", result.stderr)

    def test_workflow_lanes_and_cache_write_policy(self):
        workflow = (ROOT / ".github/workflows/android-test.yml").read_text()
        self.assertIn("permissions:\n  actions: read\n  contents: read", workflow)
        for caller in ("ci.yml", "release-pr.yml"):
            with self.subTest(caller=caller):
                source = (ROOT / ".github/workflows" / caller).read_text()
                self.assertRegex(source, r"(?m)^permissions:\n  actions: read\n  contents: read\n")
        match = re.search(r"lane: \[([^\]]+)\]", workflow)
        self.assertIsNotNone(match)
        self.assertEqual([value.strip() for value in match[1].split(",")], list(CI_LANES))
        self.assertIn("fail-fast: false", workflow)
        self.assertIn("--lane '${{ matrix.lane }}' --profile", workflow)
        self.assertIn("id: preinstalled", workflow)
        self.assertIn("id: gradle-deps", workflow)
        self.assertIn("id: checks", workflow)
        self.assertIn("id: evidence", workflow)
        self.assertIn("CHECKS_OUTCOME: ${{ steps.checks.outcome }}", workflow)
        self.assertIn("EVIDENCE_OUTCOME: ${{ steps.evidence.outcome }}", workflow)
        self.assertIn("scripts/ci/android_result.py bind", workflow)
        self.assertIn("cache-disabled: ${{ steps.preinstalled.outputs.remote_gradle_cache == 'true' }}", workflow)
        self.assertIn("cache-read-only: ${{ (github.event_name != 'workflow_dispatch' && github.event_name != 'push') || github.ref != 'refs/heads/main' }}", workflow)
        self.assertIn("path: ~/.gradle/caches/modules-2/files-2.1", workflow)
        self.assertIn("id: terminal-vt-cache", workflow)
        self.assertIn("path: ~/.cache/persona/terminal-vt/artifacts", workflow)
        self.assertIn("id: hub-go-cache", workflow)
        # Preinstalled Robolectric check verifies exact Robolectric 4.17 API 30, 31, 35, 36, & 37 instrumented jars + nativeruntime without requiring legacy android-all.
        preinstalled = workflow.split("id: preinstalled", 1)[1].split("uses: actions/setup-java", 1)[0]
        self.assertNotIn('org/robolectric/android-all"', preinstalled)
        self.assertIn("android-all-instrumented-11-robolectric-6757853-i7.jar", preinstalled)
        self.assertIn("android-all-instrumented-12-robolectric-7732740-i7.jar", preinstalled)
        self.assertIn("android-all-instrumented-15-robolectric-13954326-i7.jar", preinstalled)
        self.assertIn("android-all-instrumented-16-robolectric-13921718-i7.jar", preinstalled)
        self.assertIn("android-all-instrumented-17-robolectric-15733970-i7.jar", preinstalled)
        self.assertIn("nativeruntime-dist-compat-*.jar", preinstalled)
        restore = workflow.split("- name: Restore public Robolectric runtime dependencies", 1)[1].split("- name:", 1)[0]
        save = workflow.split("- name: Save public Robolectric runtime dependencies", 1)[1].split("- name: Upload", 1)[0]
        self.assertNotIn("matrix.lane !=", restore + save)
        self.assertIn("steps.preinstalled.outputs.robolectric != 'true'", restore)
        self.assertIn("steps.preinstalled.outputs.robolectric != 'true'", save)
        self.assertIn("${{ runner.os }}-robolectric-v2-${{ matrix.lane }}-\n            ${{ runner.os }}-robolectric-v2-\n", restore)
        self.assertIn("(github.event_name == 'workflow_dispatch' || github.event_name == 'push') && github.ref == 'refs/heads/main'", save)
        self.assertIn("actions/cache/save@v4", save)
        cached_paths = re.findall(r"^\s+(~/.m2/\S+)$", workflow, re.M)
        self.assertEqual(set(cached_paths), {"~/.m2/repository/org/robolectric/android-all",
                                            "~/.m2/repository/org/robolectric/android-all-instrumented",
                                            "~/.m2/repository/org/robolectric/nativeruntime-dist-compat"})
        # Both steps include the native runtime: Maven Central's HTTP 429 must not make each uncached run fail (#14693).
        for step in (restore, save):
            self.assertIn("~/.m2/repository/org/robolectric/nativeruntime-dist-compat", step)
        self.assertNotIn("continue-on-error", workflow)
        self.assertIn("timeout-minutes: 90", workflow)
        aggregate = workflow.split("\n  result:\n", 1)[1]
        self.assertIn("needs: android", aggregate)
        self.assertIn("if: always()", aggregate)
        self.assertIn("gh run download", aggregate)
        self.assertIn("--pattern", aggregate)
        self.assertIn("GH_TOKEN: ${{ github.token }}", aggregate)
        self.assertNotIn("continue-on-error", aggregate)
        self.assertIn("scripts/ci/android_result.py verify", aggregate)
        self.assertIn("name: android-source-result-${{ steps.source.outputs.commit }}-${{ github.run_id }}-${{ github.run_attempt }}", aggregate)
        self.assertIn("if-no-files-found: error", aggregate)


class ShellLaneTests(unittest.TestCase):
    """Mock toolchain checks only; these tests do not claim an Android build passed."""

    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="persona-android-shards-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        for directory in ("scripts/ci", "scripts/app", "android/gradle/wrapper", "jdk/bin",
                          "sdk/platforms/android-37.0", "sdk/build-tools/37.0.0", "sdk/ndk/29.0.14206865"):
            (self.root / directory).mkdir(parents=True, exist_ok=True)
        for name in ("android.sh", "android-shards.py", "common.sh"):
            shutil.copyfile(HERE / name, self.root / "scripts/ci" / name)
        # Copy each included module's build.gradle.kts so lintable_modules() classifies Android vs JVM modules identically.
        for project in shards.modules(SETTINGS):
            rel = Path(*project.lstrip(":").split(":")) / "build.gradle.kts"
            target = self.root / "android" / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ANDROID_ROOT / rel, target)
        # The shared Rust core's pinned toolchain (core:rustcore's tests build it), with a stand-in rustup.
        (self.root / "native/app-core").mkdir(parents=True)
        (self.root / "native/app-core/rust-toolchain.toml").write_text('[toolchain]\nchannel = "1.98.0"\n')
        (self.root / "bin").mkdir()
        rustup = self.root / "bin/rustup"
        rustup.write_text('#!/usr/bin/env bash\nprintf \'%s\\n\' "$*" >> "$MOCK_RUSTUP_LOG"\n'
                          'if [[ "$1 $2 $3" == "target list --installed" ]]; then printf \'aarch64-linux-android\\nx86_64-linux-android\\n\'; fi\n')
        rustup.chmod(0o700)
        (self.root / "scripts/ci/test_android_shards.py").write_text("pass\n")
        # Real-hub driver is outside this mock toolchain test; record its invocation and sanitized evidence.
        (self.root / "scripts/ci/android-core-only-hub.py").write_text(
            "import os, pathlib, sys\n"
            "pathlib.Path(os.environ['MOCK_ANDROID_HUB_LOG']).write_text(' '.join(sys.argv[1:]) + '\\n')\n"
            "out = pathlib.Path(sys.argv[sys.argv.index('--evidence') + 1])\n"
            "out.parent.mkdir(parents=True, exist_ok=True)\n"
            "out.write_text('{}\\n')\n"
            "print('PASS Android hub editions: mock toolchain')\n")
        self.hub_log = self.root / "android-hub-driver-arguments"
        for name in ("test_android_i18n_check.py", "test_android_token_baseline.py",
                     "test_android_motion_baseline.py", "test_android_slot_order.py", "android_i18n_check.py",
                     "android_token_baseline.py", "android_motion_baseline.py", "android_slot_order.py",
                     "test_android_compose_budget.py", "test_android_nested_throwables.py",
                     "android_compose_budget.py", "android_nested_throwables.py"):
            (self.root / "scripts/app" / name).write_text("pass\n")
        (self.root / "scripts/assets").mkdir()
        (self.root / "scripts/assets/gen_tokens.py").write_text("pass\n")  # the generated-tokens check (#4209)
        (self.root / "scripts/assets/gen_icon_meanings.py").write_text("pass\n")  # the icon meanings check (#4209)
        (self.root / "scripts/test").mkdir()
        # The client domain guard's Android scan (docs/server/architecture.md "Domain model", 'Client modules').
        (self.root / "scripts/test/test_client_domain_modules.py").write_text("pass\n")
        (self.root / "android/settings.gradle.kts").write_text(SETTINGS)
        (self.root / "android/gradle/libs.versions.toml").write_text('[versions]\njdk = "21"\ncompileSdk = "37"\nbuildTools = "37.0.0"\n')
        (self.root / "android/gradle/wrapper/gradle-wrapper.jar").touch()
        (self.root / "sdk/platforms/android-37.0/android.jar").touch()
        java = self.root / "jdk/bin/java"
        java.write_text('#!/usr/bin/env bash\nprintf \'openjdk version "21"\\n\' >&2\n')
        java.chmod(0o700)
        shutil.copyfile(java, self.root / "jdk/bin/javac")
        (self.root / "jdk/bin/javac").chmod(0o700)
        (self.root / "android/gradlew").write_text('#!/usr/bin/env bash\nprintf \'%s\\n\' "$@" "--end-of-call--" >> "$MOCK_GRADLE_LOG"\nexit "${MOCK_GRADLE_STATUS:-0}"\n')
        self.log = self.root / "gradle-arguments"
        self.env = dict(os.environ, JAVA_HOME=str(self.root / "jdk"),
                        ANDROID_HOME=str(self.root / "sdk"), ANDROID_SDK_ROOT=str(self.root / "sdk"),
                        ANDROID_CI_TIMEOUT_SECONDS="10", ANDROID_CI_MAX_WORKERS="2",
                        MOCK_GRADLE_LOG=str(self.log), MOCK_RUSTUP_LOG=str(self.root / "rustup-arguments"),
                        MOCK_ANDROID_HUB_LOG=str(self.hub_log),
                        PATH=str(self.root / "bin") + os.pathsep + os.environ.get("PATH", ""))
        self.env.pop("ANDROID_CI_GRADLE_JVMARGS", None)
        self.env.pop("ANDROID_CI_KOTLIN_JVMARGS", None)
        self.env.pop("ANDROID_CI_TEST_FORKS", None)

    def calls(self):
        """Each Gradle invocation's arguments, in order (the mock appends one record per call)."""
        if not self.log.exists():
            return []
        out, current = [], []
        for line in self.log.read_text().splitlines():
            if line == "--end-of-call--":
                out.append(current)
                current = []
            else:
                current.append(line)
        return out

    def run_lane(self, *args):
        self.log.unlink(missing_ok=True)
        self.hub_log.unlink(missing_ok=True)
        return subprocess.run([host_bash.bash(), str(self.root / "scripts/ci/android.sh"), *args],
                              env=self.env, capture_output=True, text=True, timeout=30)

    def test_default_full_and_every_lane_use_expected_tasks(self):
        expected_core_alone = {
            "full": [":app:testDebugUnitTest", ":app:lintDebug"],
            "core-alone-test": [":app:testDebugUnitTest"],
            "core-alone-lint": [":app:lintDebug"],
        }
        for lane in shards.LANES:
            with self.subTest(lane=lane):
                result = self.run_lane(*([] if lane == "full" else ["--lane", lane]))
                self.assertEqual(result.returncode, 0, result.stderr)
                calls = self.calls()
                expected = shards.tasks(SETTINGS, lane, android_root=ANDROID_ROOT)
                if expected:
                    arguments = next(call for call in calls if "-Ppersona.releaseUnitTests=true" in call)
                    self.assertEqual(arguments[-len(expected):], expected)
                    self.assertIn("--max-workers=2", arguments)
                    # Each module's test runs its release unit tests too, which a local build leaves out (#10712).
                    self.assertIn("-Ppersona.releaseUnitTests=true", arguments)
                    self.assertNotIn("--profile", arguments)
                else:
                    self.assertFalse(any("-Ppersona.releaseUnitTests=true" in call for call in calls), calls)
                # Persona Core alone (#13433) splits into core-alone-test and core-alone-lint; hub checks split into core-only and full.
                alone = [call for call in calls if "-Ppersona.modules=" in call]
                want_alone = expected_core_alone.get(lane)
                hub_edition_flag = {
                    "full": "both",
                    "hub-edition-core-only": "core-only",
                    "hub-edition-full": "full",
                }.get(lane)
                hub_editions = hub_edition_flag is not None
                if want_alone:
                    self.assertEqual(len(alone), 1, calls)
                    self.assertEqual(alone[0][-len(want_alone):], want_alone)
                    self.assertIn("--max-workers=2", alone[0])
                else:
                    self.assertEqual(alone, [])
                # Resource and checker tests run in the build-checks lane.
                checks_lane = lane in ("full", "build-checks")
                self.assertEqual("translation checker tests" in result.stdout, checks_lane)
                # Motion ratchet + its unit tests run in the same build-checks lane as the token checks (#9897).
                self.assertEqual("motion checker tests" in result.stdout, checks_lane)
                self.assertEqual("motion literal baseline" in result.stdout, checks_lane)
                self.assertEqual(self.hub_log.exists(), hub_editions)
                if hub_editions:
                    hub_args = self.hub_log.read_text()
                    self.assertIn("--android-dir", hub_args)
                    self.assertIn(f"--edition {hub_edition_flag}", hub_args)
                    self.assertIn("--evidence", hub_args)
                self.assertIn("run 1.98.0 cargo --version", (self.root / "rustup-arguments").read_text())

    def test_parallel_checker_failure_is_reported(self):
        (self.root / "scripts/app/android_token_baseline.py").write_text("import sys; sys.exit(1)\n")
        result = self.run_lane("--lane", "build-checks")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("FAILED (design token baseline", result.stderr)

    def test_optional_gradle_kotlin_and_test_forks_overrides(self):
        # Local runs omit JVM/fork overrides and inherit android/gradle.properties, even if the host exports them.
        self.env.pop("ANDROID_CI_GRADLE_JVMARGS", None)
        self.env.pop("ANDROID_CI_KOTLIN_JVMARGS", None)
        self.env.pop("ANDROID_CI_TEST_FORKS", None)
        result = self.run_lane("--lane", "lint-feature-heavy")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(any(
            arg.startswith(("-Dorg.gradle.jvmargs=", "-Pkotlin.daemon.jvmargs=", "-Ppersona.testMaxParallelForks="))
            for call in self.calls() for arg in call
        ))
        # High-memory CI runners can override daemon heaps and test forks via environment variables.
        self.env["ANDROID_CI_GRADLE_JVMARGS"] = "-Xmx12g -Xss2m -Dfile.encoding=UTF-8"
        self.env["ANDROID_CI_KOTLIN_JVMARGS"] = "-Xmx10g -Xss2m"
        self.env["ANDROID_CI_TEST_FORKS"] = "6"
        for lane in ("lint-feature-heavy", "build-checks", "test-feature-chat", "core-alone-test", "core-alone-lint"):
            with self.subTest(lane=lane):
                result = self.run_lane("--lane", lane)
                self.assertEqual(result.returncode, 0, result.stderr)
                calls = self.calls()
                self.assertTrue(calls)
                for call in calls:
                    self.assertIn("-Dorg.gradle.jvmargs=-Xmx12g -Xss2m -Dfile.encoding=UTF-8", call)
                    self.assertIn("-Pkotlin.daemon.jvmargs=-Xmx10g -Xss2m", call)
                    self.assertIn("-Ppersona.testMaxParallelForks=6", call)
        # Non-positive ANDROID_CI_TEST_FORKS fails closed before launching Gradle.
        self.env["ANDROID_CI_TEST_FORKS"] = "0"
        result = self.run_lane("--lane", "test-feature-chat")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("ANDROID_CI_TEST_FORKS", result.stderr)
        self.assertFalse(self.log.exists())

    def test_compile_release_lane_compiles_only_the_release_kotlin(self):
        # #27133's PR check: the release APK's Kotlin compile, with no NDK, Rust, checkers, tests or hub.
        shutil.rmtree(self.root / "sdk/ndk")
        result = self.run_lane("--lane", "compile-release")
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.calls()
        self.assertEqual(len(calls), 1, calls)
        arguments = calls[0]
        self.assertEqual(arguments[-1], ":app:compileReleaseKotlin")
        self.assertNotIn("-Ppersona.releaseUnitTests=true", arguments)
        for flag in ("-PpersonaApplicationId=com.example.persona", "-PpersonaGoogleOAuthScheme=persona.oauth.unset",
                     "--max-workers=2", "--no-daemon"):
            self.assertIn(flag, arguments)
        self.assertFalse((self.root / "rustup-arguments").exists())
        self.assertFalse(self.hub_log.exists())
        self.assertNotIn("checker tests", result.stdout)
        self.assertIn("PASSED (lane compile-release)", result.stdout)
        self.env["MOCK_GRADLE_STATUS"] = "1"
        result = self.run_lane("--lane", "compile-release")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("FAILED (Gradle compile-release", result.stderr)

    def test_profile_and_gradle_failure_are_preserved(self):
        self.env["MOCK_GRADLE_STATUS"] = "1"
        result = self.run_lane("--profile", "--lane", "test-app")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--profile", self.log.read_text().splitlines())
        self.assertIn("FAILED (Gradle test-app", result.stderr)
        self.env["MOCK_GRADLE_STATUS"] = "124"
        result = self.run_lane("--lane", "test-app")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("TIMEOUT", result.stderr)

    def test_terminal_vt_jobs_accepts_high_core_range_and_rejects_out_of_bounds(self):
        for valid in ("1", "2", "8", "16"):
            with self.subTest(jobs=valid):
                self.env["PERSONA_TERMINAL_VT_JOBS"] = valid
                result = self.run_lane("--lane", "lint-app")
                self.assertEqual(result.returncode, 0, result.stderr)
        for invalid in ("0", "17", "abc", "-1"):
            with self.subTest(jobs=invalid):
                self.env["PERSONA_TERMINAL_VT_JOBS"] = invalid
                result = self.run_lane("--lane", "lint-app")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("PERSONA_TERMINAL_VT_JOBS", result.stderr)
                self.assertFalse(self.log.exists())
        self.env.pop("PERSONA_TERMINAL_VT_JOBS", None)

    def test_invalid_lane_and_parse_failure_never_launch_gradle(self):
        for args in (["--lane"], ["--lane", "typo"], ["--lane", "test-core"], ["--lane", "lint"],
                     ["--lane", "lint-build"], ["--lane", "lint-feature"], ["--lane", "lint-app-platform"],
                     ["--lane", "test-feature-0"], ["--lane", "test-feature-1-app"], ["--lane", "test-app-platform"],
                     ["--lane", "core-alone"], ["--lane", "core-only-hub"], ["--lane", "hub-editions"],
                     ["--lane", "lint-build-test-0"], ["--lane", "test-1"], ["--typo"]):
            self.assertEqual(self.run_lane(*args).returncode, 2)
        (self.root / "android/settings.gradle.kts").write_text('include(projects)')
        result = self.run_lane("--lane", "test-app")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Cannot enumerate", result.stderr)
        self.assertFalse(self.log.exists())

    def test_empty_lane_never_runs_default_gradle_tasks(self):
        (self.root / "android/settings.gradle.kts").write_text('include(":feature:only")')
        result = self.run_lane("--lane", "test-app")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("no modules", result.stdout)
        self.assertFalse(self.log.exists())


if __name__ == "__main__":
    unittest.main()
