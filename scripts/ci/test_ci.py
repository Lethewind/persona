import ast
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import types
import unittest
from unittest import mock

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import paths
import required
import run

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'test'))  # scripts/test/, for fake_exe
import fake_exe  # noqa: E402

# scripts/test/go_trimpath.sh --test's addition for the steps that only build and run test binaries (#26136).
DWARF_OFF = "-gcflags=github.com/nwverse/persona/server/internal/assistant=-dwarf=false -ldflags=-w"


class TrustedSourceRootTests(unittest.TestCase):
    def test_ci_implementation_can_target_an_explicit_source_checkout(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            implementation = root / "implementation"
            target = root / "target"
            (implementation / "scripts/ci").mkdir(parents=True)
            (implementation / "scripts/test").mkdir(parents=True)
            target.mkdir()
            (implementation / "scripts/ci/run.py").write_bytes(Path(__file__).with_name("run.py").read_bytes())
            (implementation / "scripts/ci/common.sh").write_bytes(Path(__file__).with_name("common.sh").read_bytes())
            (implementation / "scripts/test/target.py").write_text("print('implementation-target=' + __import__('pathlib').Path.cwd().name)\n")
            (target / "scripts").mkdir()
            (target / "scripts/test").mkdir()
            (target / "scripts/test/target.py").write_text("raise RuntimeError('worker modified the checker')\n")
            (implementation / "scripts/ci/guards.sh").write_text(
                "#!/bin/bash\nsource \"$(dirname \"$0\")/common.sh\"\nci_run Target 10 ci_python scripts/test/target.py\n")
            (implementation / "scripts/ci/guards.sh").chmod(0o755)
            environment = dict(os.environ, PERSONA_CI_SOURCE_ROOT=str(target))
            result = subprocess.run([host_bash.bash(), str(implementation / "scripts/ci/guards.sh")],
                                    cwd=implementation, env=environment, capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("implementation-target=target", result.stdout)
            self.assertNotIn("target=implementation", result.stdout)
            environment.pop("PERSONA_CI_SOURCE_ROOT")
            result = subprocess.run([host_bash.bash(), str(implementation / "scripts/ci/guards.sh")],
                                    cwd=implementation, env=environment, capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("implementation-target=implementation", result.stdout)

    def test_source_root_takes_the_hosts_absolute_spellings_and_refuses_relative_ones(self):
        # #33079: Windows' Python CI code sets and accepts C:\... and C:/... (Path.is_absolute()), so common.sh enters
        # them through cygpath. Off Windows a drive spelling is relative and refused as before, like any relative root.
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            target = root / "target"
            (root / "implementation/scripts/ci").mkdir(parents=True)
            target.mkdir()
            (root / "implementation/scripts/ci/common.sh").write_bytes(Path(__file__).with_name("common.sh").read_bytes())
            probe = root / "implementation/scripts/ci/probe.sh"
            probe.write_text('source "$(dirname "$0")/common.sh"\nprintf \'cwd=%s\\n\' "${PWD##*/}"\n')
            drive = [str(target), target.as_posix()] if host_bash.WINDOWS else ["C:" + target.as_posix(), "c:\\target"]
            for source_root, accepted in [*((spelling, host_bash.WINDOWS) for spelling in drive),
                                          ("target", False), ("./target", False), ("C:target", False)]:
                result = subprocess.run([host_bash.bash(), str(probe)], cwd=root, capture_output=True, text=True, timeout=30,
                                        env=dict(os.environ, PERSONA_CI_SOURCE_ROOT=source_root))
                if accepted:
                    self.assertEqual((result.returncode, result.stdout), (0, "cwd=target\n"), (source_root, result.stderr))
                else:
                    self.assertEqual((result.returncode, result.stdout), (2, ""), source_root)
                    self.assertIn("PERSONA_CI_SOURCE_ROOT must be absolute", result.stderr, source_root)


class PathTests(unittest.TestCase):
    def test_docs_do_not_start_macos(self):
        selected = paths.select(["docs/operations/testing.md"])
        self.assertTrue(selected["scripts"])
        self.assertFalse(selected["apple"])
        self.assertFalse(selected["android"])
        self.assertFalse(selected["web"])
        self.assertFalse(selected["server"])
        self.assertTrue(paths.select(["docs/assistant/prompts.md"])["server"])
        self.assertTrue(paths.select(["docs/protocol/protocol.md"])["server"])

    def test_platform_files_and_shared_inputs(self):
        for platform, filename in [("server", "server/internal/hub/hub.go"), ("web", "web/src/App.tsx"), ("android", "android/app/build.gradle.kts"), ("apple", "apple/Shared/Hub.swift"), ("runtimes", "sdk/ts/src/index.ts")]:
            self.assertTrue(paths.select([filename])[platform])
        self.assertTrue(paths.select(["scripts/mock/inbox_events.json"])["web"])
        self.assertTrue(paths.select(["schema/extension/example.json"])["apple"])

    def test_desktop_inputs_select_the_desktop_lane(self):
        for filename in ["desktop/src/main.ts", "web/src/main.tsx", "scripts/mock/mock_hub.py", "scripts/mock/mock_domains.py",
                         "scripts/mock/desktops_mock.py", "scripts/mock/github_mock.py", "scripts/mock/kb_selection_mock.py",
                         "scripts/mock/mail_mock.py", "scripts/mock/hub_update_mock.py", "scripts/mock/imessage_mock.py",
                         "scripts/mock/saved_prompts_mock.py", "scripts/mock/test_desktops_mock.py", "scripts/mock/stream_trace.py",
                         "spec/desktop-bridge.d.ts",
                         "server/cmd/password-wasm/main.go", "server/internal/passwordpake/pake.go", "server/go.mod", "server/go.sum"]:
            self.assertTrue(paths.select([filename])["desktop"], filename)
        self.assertFalse(paths.select(["server/internal/hub/hub.go"])["desktop"])
        # The synthetic hub loads every module of mock_domains.DOMAINS as it starts, so each one is a lane input too.
        registry = ast.parse((Path(paths.ROOT) / "scripts/mock/mock_domains.py").read_text())
        domains = next(ast.literal_eval(node.value) for node in registry.body if isinstance(node, ast.Assign)
                       and [getattr(t, "id", None) for t in node.targets] == ["DOMAINS"])
        self.assertIn("desktops_mock", domains)
        for name in domains:
            self.assertTrue(paths.select(["scripts/mock/%s.py" % name])["desktop"], name)

    def test_sdk_ts_sources_also_select_the_server_lane(self):
        # The trusted Deno adapter and the extension page tests bundle sdk/ts/src (#4221); the rest of sdk/ts is not.
        self.assertTrue(paths.select(["sdk/ts/src/wire.ts"])["server"])
        self.assertTrue(paths.select(["sdk/ts/src/wire.ts"])["runtimes"])
        # The shared Rust core: its own lane, and Android, whose tests load it.
        for filename in ["native/app-core/crates/persona-core/src/lib.rs", "spec/fixtures/continuity/append_and_gaps.json",
                         "spec/fixtures/sync-driver/lifecycle.json", "scripts/ci/core.sh"]:
            self.assertTrue(paths.select([filename])["core"], filename)
        self.assertTrue(paths.select(["native/app-core/Cargo.lock"])["android"])
        # The generated ArkTS codec and its host tests run in the same lane as the core they encode for (#7450).
        for filename in ["harmony/entry/src/main/ets/core/rustcore/Wire.ts", "harmony/entry/src/main/ets/core/PersonaCore.ts",
                         "harmony/entry/src/main/cpp/types/libpersona_core/index.d.ts", "harmony/tests/rustcore-wire.test.mjs",
                         "harmony/tests/core-host/replay.test.mjs"]:
            self.assertTrue(paths.select([filename])["core"], filename)
        self.assertFalse(paths.select(["web/src/App.tsx"])["core"])
        self.assertFalse(paths.select(["sdk/ts/README.md"])["server"])

    def test_source_authoring_sdk_and_gate_paths_select_runtime_ci(self):
        for filename in ["sdk/ts/scripts/check-source-bundle.mjs", "sdk/ts/scripts/source-authoring-worker.mjs",
                         "sdk/ts/scripts/source-authoring-tests.mjs", "sdk/ts/README.md", "scripts/ci/runtimes.sh"]:
            self.assertTrue(paths.select([filename])["runtimes"], filename)

    def test_infrastructure_and_dispatch_run_all(self):
        self.assertTrue(all(paths.select([".github/workflows/ci.yml"]).values()))
        self.assertTrue(all(paths.select([], True).values()))

    def test_dispatch_base_does_not_need_pr_payload(self):
        self.assertEqual(paths.resolve_base(), "origin/main")
        self.assertEqual(paths.resolve_base(event={"inputs": {"lanes": "auto"}}), "origin/main")
        self.assertEqual(paths.resolve_base(event={"pull_request": {"base": {"sha": "pr-base"}}}), "pr-base")
        self.assertEqual(paths.resolve_base(event={"merge_group": {"base_sha": "queue-base"}}), "queue-base")
        self.assertEqual(paths.resolve_base("override", {"pull_request": {"base": {"sha": "ignored"}}}), "override")

    def test_explicit_lanes_and_invalid_values(self):
        self.assertTrue(all(paths.select_lanes([], "all").values()))
        selected = paths.select_lanes(["apple/Shared/Hub.swift"], "server, web")
        self.assertEqual({name for name, enabled in selected.items() if enabled}, {"server", "web"})
        for value in ("", "typo", "auto,web", "image", "web,"):
            with self.assertRaises(ValueError, msg=value):
                paths.select_lanes([], value)

    def test_local_cli_without_github_environment(self):
        environment = {key: value for key, value in os.environ.items() if not key.startswith("GITHUB_")}
        command = [sys.executable, str(Path(__file__).with_name("paths.py"))]
        result = subprocess.run(command + ["--base", "HEAD"], env=environment, capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), paths.select([]))
        result = subprocess.run(command + ["--print-base", "--base", "HEAD"], env=environment, capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.strip()), 40)
        result = subprocess.run(command + ["--lanes", "server,web"], env=environment, capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), paths.select_lanes([], "server,web"))

    def test_explicit_all_selects_every_platform(self):
        self.assertTrue(all(paths.select_lanes([], "all").values()))
        self.assertTrue(all(paths.select_lanes([], all_platforms=True).values()))

    def test_unrelated_client_screens_do_not_start_server(self):
        for filename in ("android/feature/settings/Screen.kt", "android/app/build.gradle.kts", "apple/Mac/Screen.swift"):
            self.assertFalse(paths.select([filename])["server"], filename)
        for filename in ("android/core/contracts/Message.kt", "apple/Shared/Models.swift", "apple/Persona/Views/Interactions/InteractionViews.swift"):
            self.assertTrue(paths.select([filename])["server"], filename)

    def test_shard_implementation_changes_select_their_lane(self):
        self.assertTrue(paths.select(["scripts/ci/server-shards.py"])["server"])
        # server.sh composes every Go step's GOFLAGS with this helper (#10614).
        self.assertTrue(paths.select(["scripts/test/go_trimpath.sh"])["server"])
        self.assertTrue(paths.select(["scripts/ci/android-shards.py"])["android"])

    def test_the_callkit_guards_select_the_apple_lane(self):
        # The Apple lane runs both against real builds (#9290).
        for filename in ("scripts/release/check_no_callkit.py", "scripts/test/test_apple_no_callkit.py"):
            self.assertTrue(paths.select([filename])["apple"], filename)

    def test_deleted_and_renamed_old_paths_are_relevant(self):
        self.assertTrue(paths.select(["apple/Old.swift", "docs/archive/new.md"])["apple"])
        self.assertTrue(paths.select([".github/workflows/release.yml"])["image"])
        self.assertTrue(paths.select([".github/workflows/hub-image.yml"])["image"])

    def test_cross_client_tracking_yaml_selects_scripts_only_while_spec_fixtures_keep_platform_lanes(self):
        tracking_only = paths.select(["spec/cross-client-tracking.yaml"])
        self.assertTrue(tracking_only["scripts"])
        for lane in ("server", "web", "android", "apple", "core", "runtimes", "desktop", "image"):
            self.assertFalse(tracking_only[lane], lane)

        fixture = paths.select(["spec/fixtures/input-clip/cases.json"])
        for lane in ("server", "android", "apple", "runtimes", "scripts", "image"):
            self.assertTrue(fixture[lane], lane)

        self.assertTrue(all(paths.select(["spec/cross-client-tracking.yaml"], all_platforms=True).values()))


class PullRequestBaseTests(unittest.TestCase):
    """A PR is compared with the base branch as it is now, not where the PR was opened.

    actions/checkout checks out refs/pull/<n>/merge (first parent the current base tip, second the PR head);
    the event's pull_request.base.sha stays where the PR was opened. The cases build a throwaway repository.
    """

    def setUp(self):
        scratch = Path(tempfile.mkdtemp(prefix="ci-pr-base-"))
        self.addCleanup(shutil.rmtree, scratch, True)
        self.repo, self.event_file, self.output_file = scratch / "repo", scratch / "event.json", scratch / "output"
        self.repo.mkdir()
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "t@example.com")
        self.git("config", "user.name", "t")
        self.opened = self.commit("README.md", "start\n", "start")
        self.git("checkout", "-q", "-b", "pr")
        self.head = self.commit("docs/guide.md", "guide\n", "the PR's change")
        self.git("checkout", "-q", "main")
        self.tip = self.commit("web/src/App.tsx", "app\n", "landed on main after the PR was opened")
        self.git("checkout", "-q", "--detach", self.tip)
        self.git("merge", "-q", "--no-ff", "-m", "Merge the PR head into the base tip", self.head)
        self.event = {"pull_request": {"base": {"sha": self.opened}, "head": {"sha": self.head}}}

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), *args], check=True, capture_output=True, text=True,
                              timeout=30).stdout.strip()

    def commit(self, path, text, message):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def run_paths(self, *args, event=None):
        self.event_file.write_text(json.dumps(self.event if event is None else event))
        self.output_file.write_text("")
        environment = {key: value for key, value in os.environ.items() if not key.startswith("GITHUB_")}
        environment.update(GITHUB_EVENT_PATH=str(self.event_file), GITHUB_OUTPUT=str(self.output_file),
                           GITHUB_EVENT_NAME="pull_request")
        result = subprocess.run([sys.executable, str(Path(__file__).with_name("paths.py")), *args], cwd=self.repo,
                                env=environment, capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout.strip(), self.output_file.read_text()

    def test_merge_checkout_compares_with_the_current_base_tip(self):
        printed, output = self.run_paths("--print-base")
        self.assertEqual(printed, self.tip)
        self.assertIn("base=" + self.tip + "\n", output)
        # The privacy range then holds the PR's commits and the checkout's merge, not what main gained meanwhile.
        scanned = self.git("rev-list", printed + "..HEAD").split()
        self.assertIn(self.head, scanned)
        self.assertNotIn(self.tip, scanned)
        self.assertEqual(self.git("diff", "--name-only", printed + "...HEAD"), "docs/guide.md")
        lanes, _ = self.run_paths("--base", printed)
        self.assertFalse(json.loads(lanes)["web"])
        # The stale base would have counted main's Web change as the PR's.
        stale, _ = self.run_paths("--base", self.opened)
        self.assertTrue(json.loads(stale)["web"])
        self.assertIn(self.tip, self.git("rev-list", self.opened + "..HEAD").split())

    def test_fast_guards_use_the_first_parent_for_paths_and_core_rules(self):
        root = Path(__file__).resolve().parents[2]
        workflow = yaml.load((root / ".github/workflows/pr-fast-guards.yml").read_text(), Loader=yaml.BaseLoader)
        steps = workflow["jobs"]["static"]["steps"]
        select = next(step["run"] for step in steps if step.get("id") == "paths")
        metadata = next(step["run"] for step in steps if "Core label" in step.get("name", ""))
        self.git("checkout", "-q", "main")
        for name in ("scripts/ci/android-shards.py", "scripts/privacy_check.py", "config.example.json",
                     "scripts/hooks/core-change-check.py", "scripts/test/core_paths.py",
                     "scripts/test/module_classification.py", "schema/core-paths.txt",
                     "schema/module-classification.txt", "android/settings.gradle.kts"):
            target = self.repo / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(root / name, target)
        base = self.commit("server/main.go", "package main", "the base adds the guards and server code")
        runner = self.output_file.parent
        # RUNNER_TEMP is spelled as on the workflow's POSIX runner: the step's `tar -x -C "$RUNNER_TEMP"` unquotes its
        # argument, so a native Windows path's backslashes (\t, \NNN, ...) would become escapes (#33077).
        env = dict(os.environ, GITHUB_WORKSPACE=str(self.repo), GITHUB_EVENT_PATH=str(self.event_file),
                   GITHUB_ENV=str(runner / "env"), GITHUB_OUTPUT=str(self.output_file), RUNNER_TEMP=runner.as_posix())
        for path, expected, core in (
            ("docs/guide.md", [], False),
            ("docs/assistant/prompts.md", ["cross_cutting=true"], False),
            ("docs/extensions/lark-migration-inventory.md", ["cross_cutting=true"], False),
            ("harmony/entry/src/main/ets/core/KnowledgeMapOutline.ts", ["cross_cutting=true"], False),
            ("scripts/ci/wire_types_baseline.json", ["cross_cutting=true"], False),
            ("sdk/go/wire/wire_gen.go", ["cross_cutting=true"], True),
            ("server/internal/db/migrations/CLAUDE.md", ["archguard=true", "cross_cutting=true", "migrations=true", "guides=true"], True),
            ("schema/example.txt", ["archguard=true", "cross_cutting=true"], False),
            ("schema/core-paths.txt", ["archguard=true", "cross_cutting=true"], True),
        ):
            self.git("checkout", "-q", "--detach", base)
            head = self.commit(path, "guide", "edit a guide")
            self.git("checkout", "-q", "--detach", base)
            self.git("merge", "-q", "--no-ff", "-m", "synthetic merge", head)
            self.output_file.write_text("")
            env["PR_HEAD"] = head
            subprocess.run([host_bash.bash(), "-c", select], cwd=self.repo, env=env, check=True, capture_output=True)
            self.assertEqual(["base=" + base, *expected], self.output_file.read_text().splitlines())
            for labels, body, has_meta in (([], None, False), ([{"name": "core-change"}], "TBD", False),
                                           ([{"name": "core-change"}], "## Why this must change the core\nShared rules", True)):
                self.event_file.write_text(json.dumps({"pull_request": {"labels": labels, "body": body}}))
                result = subprocess.run([host_bash.bash(), "-e", "-c", metadata], cwd=self.repo, env=env,
                                        capture_output=True, text=True, encoding="utf-8")
                # Advisory only (#17195 / #33297): the workflow delegates to core-change-check.py's evaluate()
                # and never fails on missing core-change label or rationale.
                self.assertEqual(result.returncode, 0, (path, result.stdout, result.stderr))
                if not core:
                    self.assertIn("no tier-core path changed", result.stdout)
                    self.assertNotIn("::notice::", result.stdout)
                elif has_meta:
                    self.assertIn("::notice::core-change-check: core change with label and reason.", result.stdout)
                    self.assertIn(path, result.stdout)
                else:
                    self.assertIn("::notice::core-change-check: this PR changes Persona Core", result.stdout)
                    self.assertIn("does not need a label to merge", result.stdout)
                    self.assertIn(path, result.stdout)

        # Single source of truth (#33297): if the base core-change-check.py evaluate() returns ok=False,
        # the workflow step honors that policy decision and exits 1 with ::error::.
        blocker = runner / "scripts/hooks/core-change-check.py"
        blocker.write_text(
            "from pathlib import Path\n"
            "def read_files(p): return [n for n in Path(p).read_bytes().decode('utf-8').split('\\0') if n]\n"
            "def evaluate(files, labels, body): return False, 'core-change-check: blocked by policy\\n  ' + ','.join(files)\n",
            encoding="utf-8",
        )
        self.event_file.write_text(json.dumps({"pull_request": {"labels": [], "body": None}}))
        blocked = subprocess.run([host_bash.bash(), "-e", "-c", metadata], cwd=self.repo, env=env,
                                 capture_output=True, text=True, encoding="utf-8")
        self.assertEqual(blocked.returncode, 1, (blocked.stdout, blocked.stderr))
        self.assertIn("::error::core-change-check: blocked by policy", blocked.stdout)
        self.assertIn("core-change-check: blocked by policy", blocked.stderr)

    def test_android_release_compile_runs_only_for_android_changes_and_otherwise_fails_closed(self):
        # #27133: the selection step of .github/workflows/android-release-compile.yml, run on synthetic merges.
        root = Path(__file__).resolve().parents[2]
        workflow = yaml.load((root / ".github/workflows/android-release-compile.yml").read_text(), Loader=yaml.BaseLoader)
        select = next(step["run"] for step in workflow["jobs"]["changes"]["steps"] if step.get("id") == "paths")
        runner = self.output_file.parent
        env = {key: value for key, value in os.environ.items() if not key.startswith("GITHUB_")}
        env.update(GITHUB_OUTPUT=str(self.output_file), RUNNER_TEMP=str(runner), EVENT_NAME="pull_request")

        def selected(event="pull_request"):
            self.output_file.write_text("")
            result = subprocess.run([host_bash.bash(), "-c", select], cwd=self.repo, env=dict(env, EVENT_NAME=event),
                                    capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            return self.output_file.read_text().splitlines()

        # setUp's merge: the PR changed a doc while main gained a Web change; neither is an Android input.
        self.assertEqual(selected(), ["android=false"])
        self.assertEqual(selected("workflow_dispatch"), ["android=true"])
        # A file the lane sources runs before Gradle in every lane, so a break in it alone must not skip the compile.
        lane = (root / "scripts/ci/android.sh").read_text(encoding="utf-8")
        sourced = re.findall(r'^\s*(?:source|\.)\s+"\$ROOT/([^"]+)"', lane, re.M)
        self.assertIn("scripts/ci/common.sh", sourced)
        for path, expected in (
            ("android/feature/assistant/src/main/kotlin/Settings.kt", "true"),
            ("android/gradle.properties", "true"),
            ("scripts/ci/android.sh", "true"),
            *((path, "true") for path in sourced),
            (".github/workflows/android-release-compile.yml", "true"),
            # The Rust side of the core builds native libraries only; the Kotlin binding lives under android/.
            ("native/app-core/crates/persona-core/src/lib.rs", "false"),
            ("scripts/ci/android-shards.py", "false"),
            ("web/src/App.tsx", "false"),
        ):
            with self.subTest(path=path):
                self.git("checkout", "-q", "--detach", self.tip)
                head = self.commit(path, "changed\n", "the PR's change")
                self.git("checkout", "-q", "--detach", self.tip)
                self.git("merge", "-q", "--no-ff", "-m", "synthetic merge", head)
                self.assertEqual(selected(), ["android=" + expected])
        # Moving a file out of android/ still changes an Android input.
        self.git("checkout", "-q", "--detach", self.tip)
        self.commit("android/app/Moved.kt", "moved\n", "an Android file")
        base = self.git("rev-parse", "HEAD")
        self.git("mv", "android/app/Moved.kt", "Moved.kt")
        self.git("commit", "-q", "-m", "move it out")
        head = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "--detach", base)
        self.git("merge", "-q", "--no-ff", "-m", "synthetic merge", head)
        self.assertEqual(selected(), ["android=true"])
        # Not the two-parent synthetic merge: nothing was compared, so the compile runs.
        self.git("checkout", "-q", "--detach", self.head)
        self.assertEqual(selected(), ["android=true"])

    def test_event_base_sha_is_only_a_fallback(self):
        parents = (self.tip, self.head)
        self.assertEqual(paths.resolve_base(event=self.event, parents=parents), self.tip)
        self.assertEqual(paths.resolve_base(event=self.event), self.opened)
        self.assertEqual(paths.resolve_base(event=self.event, parents=(self.head,)), self.opened)
        self.assertEqual(paths.resolve_base(event=self.event, parents=(self.tip, self.opened)), self.opened)
        self.assertEqual(paths.resolve_base(event={"pull_request": {"base": {"sha": self.opened}}}, parents=parents), self.opened)
        self.assertEqual(paths.resolve_base("override", self.event, parents), "override")
        self.assertEqual(paths.resolve_base(event={"merge_group": {"base_sha": "queue-base"}}, parents=parents), "queue-base")
        self.assertEqual(paths.resolve_base(parents=parents), "origin/main")

    def test_head_checkout_and_newer_push_fall_back_to_the_event_base(self):
        # The event's head is not HEAD's second parent (the checkout is of another push): keep the event's base.
        newer = {"pull_request": {"base": {"sha": self.opened}, "head": {"sha": "0123456789abcdef0123456789abcdef01234567"}}}
        self.assertEqual(self.run_paths("--print-base", event=newer)[0], self.opened)
        # A checkout of the PR head itself is not a merge commit.
        self.git("checkout", "-q", "--detach", self.head)
        self.assertEqual(self.run_paths("--print-base")[0], self.opened)
        # An explicit base wins over both.
        self.assertEqual(self.run_paths("--print-base", "--base", self.tip)[0], self.tip)


class ManualWorkflowTests(unittest.TestCase):
    def test_dispatch_defaults_to_every_platform(self):
        root = Path(__file__).resolve().parents[2]
        workflows = sorted((root / '.github/workflows').glob('*.yml'))
        self.assertTrue(workflows)
        release_triggers = {
            'ui-governance.yml': {'pull_request': ''},
            'release.yml': {'push': {'tags': ['v*']}},
            'release-publish.yml': {'workflow_run': {'workflows': ['release-pr'], 'types': ['completed']}},
            'release-schedule.yml': {'schedule': [{'cron': '0 4 * * *'}, {'cron': '0 */2 * * *'}]},
            # #28097: once a day, the full CI run with the server test shards that release selection requires.
            'ci-server-tests.yml': {'schedule': [{'cron': '15 1 * * *'}]},
            # #26618/#26617: the Dist budget preflight also runs on PRs touching the budget inputs.
            'budget-check.yml': {'pull_request': {'paths': [
                'integrations/**',
                'server/internal/runtimepkg/**',
                'scripts/ci/dist_budget_check.sh',
                '.github/workflows/budget-check.yml',
            ]}},
            # #27133: every PR, so the check can be required; PRs without Android changes skip the compile job.
            'android-release-compile.yml': {'pull_request': ''},
            # #35566: the formal upgrade proof is path-gated to the controlled cutover sources.
            'upgrade-formal.yml': {'pull_request': {'paths': [
                'server/internal/upgrade/**',
                'server/internal/update/**',
                'server/internal/hub/selfupdate*.go',
                'server/internal/hubcli/**',
                'server/internal/managerupdate/**',
                'server/go.mod',
                'server/go.sum',
                'scripts/ci/upgrade_formal.sh',
                '.github/workflows/upgrade-formal.yml',
            ]}},
            'extensions-ci.yml': {'pull_request': {'paths': [
                'extensions/**',
                'pluginkit/**',
                'tools/**',
                'catalog/**',
                'scripts/extensions/**',
                'schema/extension/author.schema.json',
                'sdk/go/**',
                'sdk/ts/**',
                '.github/workflows/extensions-ci.yml',
            ]}},
        }
        for workflow in workflows:
            with self.subTest(workflow=workflow.name):
                triggers = yaml.load(workflow.read_text(), Loader=yaml.BaseLoader)['on']
                if workflow.name == 'release-pr.yml':
                    self.assertEqual(set(triggers), {'pull_request', 'push'})
                    self.assertEqual(triggers['push'], {'branches': ['main']})
                    self.assertEqual(set(triggers['pull_request']), {'types'})
                    self.assertCountEqual(triggers['pull_request']['types'],
                                          ['opened', 'synchronize', 'reopened', 'ready_for_review', 'edited'])
                elif workflow.name == 'pr-fast-guards.yml':
                    self.assertEqual(triggers, {'pull_request': {'types': [
                        'opened', 'synchronize', 'reopened', 'edited', 'labeled']}})
                elif workflow.name == 'harmony-native.yml':
                    self.assertEqual(set(triggers), {'workflow_dispatch', 'pull_request'})
                    self.assertEqual(set(triggers['pull_request']), {'types'})
                    self.assertCountEqual(triggers['pull_request']['types'],
                                          ['opened', 'labeled', 'synchronize', 'reopened'])
                    jobs = yaml.load(workflow.read_text(), Loader=yaml.BaseLoader)['jobs']
                    self.assertTrue(jobs)
                    for job_name, job in jobs.items():
                        with self.subTest(job=job_name):
                            self.assertIn("github.event_name == 'workflow_dispatch'", job.get('if', ''))
                            self.assertIn("contains(github.event.pull_request.labels.*.name, 'harmony-native')",
                                          job.get('if', ''))
                else:
                    self.assertIn('workflow_dispatch', triggers)
                    automatic = {event: value for event, value in triggers.items()
                                 if event not in ('workflow_dispatch', 'workflow_call')}
                    self.assertEqual(automatic, release_triggers.get(workflow.name, {}))
        ci = (root / '.github/workflows/ci.yml').read_text()
        self.assertNotIn('pull_request:', ci)
        full = ci.split('      full:\n', 1)[1].split('      lanes:\n', 1)[0]
        self.assertIn('type: boolean', full)
        self.assertIn('default: true', full)
        selection = ci.split('      - id: paths\n', 1)[1].split('\n  guards:\n', 1)[0]
        self.assertIn('CI_FULL: ${{ inputs.full }}', selection)
        self.assertIn('if [ "$CI_FULL" = true ]; then', selection)
        self.assertIn('python3 scripts/ci/paths.py --all', selection)
        for name in ('server', 'web', 'android', 'apple', 'core', 'runtimes', 'desktop', 'scripts'):
            block = re.split(r'\n  [a-z_]+:\n', ci.split('\n  ' + name + ':\n', 1)[1], maxsplit=1)[0]
            self.assertIn('needs: changes', block)
            self.assertIn('needs.changes.outputs.', block)
        gate = ci.split('\n  required:\n', 1)[1]
        self.assertIn('if: always()', gate)
        self.assertIn('run: python3 scripts/ci/required.py', gate)
        self.assertNotIn('continue-on-error:', ci)
        self.assertNotIn('pull_request', ci)

    def test_a_guard_failure_never_skips_a_platform_lane(self):
        root = Path(__file__).resolve().parents[2]
        jobs = yaml.load((root / '.github/workflows/ci.yml').read_text(), Loader=yaml.BaseLoader)['jobs']
        platforms = ('server', 'web', 'android', 'apple', 'core', 'runtimes', 'desktop', 'scripts')
        # Display names other tools and people look for stay as they were; the old combined job is split in two.
        self.assertEqual({name: jobs[name].get('name') for name in ('changes', 'guards', 'apple', 'required')},
                         {'changes': 'Manual path selection', 'guards': 'Manual repository guards',
                          'apple': 'iOS and Watch', 'required': 'CI required'})
        guards = jobs['guards']
        self.assertEqual(guards['needs'], 'changes')
        self.assertNotIn('if', guards)
        run = [step for step in guards['steps'] if step.get('run') == 'scripts/ci/guards.sh']
        self.assertEqual(len(run), 1)
        self.assertEqual(run[0]['name'], 'Repository guards')
        # One base per run: the guards check the commit path selection resolved, not a second origin/main.
        self.assertEqual(run[0]['env'], {'CI_BASE_SHA': '${{ needs.changes.outputs.base }}'})
        self.assertEqual(jobs['changes']['outputs']['base'], '${{ steps.base.outputs.base }}')
        self.assertNotIn('guards.sh', str(jobs['changes']['steps']))
        for name in platforms:
            with self.subTest(platform=name):
                self.assertEqual(jobs[name]['needs'], 'changes')
        needs = {name: [job['needs']] if isinstance(job.get('needs'), str) else job.get('needs', [])
                 for name, job in jobs.items()}
        dependents = sorted(name for name, needed in needs.items() if 'guards' in needed)
        self.assertEqual(dependents, ['required'])
        self.assertEqual(jobs['required']['needs'], ['changes', 'guards', *platforms])

    def test_required_reads_only_needs_from_a_shallow_checkout(self):
        root = Path(__file__).resolve().parents[2]
        required_job = yaml.load((root / '.github/workflows/ci.yml').read_text(), Loader=yaml.BaseLoader)['jobs']['required']
        checkout = next(step for step in required_job['steps'] if step.get('uses') == 'actions/checkout@v4')
        self.assertEqual(checkout['with'], {'persist-credentials': 'false'},
                         'the default depth fetches one commit instead of every branch')
        tree = ast.parse((root / 'scripts/ci/required.py').read_text())
        imported = {alias.name for node in ast.walk(tree) if isinstance(node, (ast.Import, ast.ImportFrom))
                    for alias in node.names}
        self.assertEqual(imported, {'json', 'os', 'sys'}, 'a shallow checkout has no history for git or subprocesses')

    def test_history_checkouts_fetch_file_contents_only_at_the_tip(self):
        # Path selection, the guards (commit privacy range, migration freeze, ratchets) and the scripts shards read
        # history and the base, but only a few files at the base: a blobless clone of every branch and tag, with each
        # blob a check reads at the base fetched on demand, skips the screenshot branches' contents (#12753).
        root = Path(__file__).resolve().parents[2]
        ci = yaml.load((root / '.github/workflows/ci.yml').read_text(), Loader=yaml.BaseLoader)['jobs']
        scripts = yaml.load((root / '.github/workflows/scripts-tests.yml').read_text(), Loader=yaml.BaseLoader)['jobs']
        for name, job in (('changes', ci['changes']), ('guards', ci['guards']), ('scripts', scripts['scripts'])):
            with self.subTest(job=name):
                checkout = next(step for step in job['steps'] if step.get('uses') == 'actions/checkout@v4')
                self.assertEqual(checkout['with'],
                                 {'fetch-depth': '0', 'filter': 'blob:none', 'persist-credentials': 'false'})

    def test_ui_governance_always_checks_the_merge_with_read_only_access(self):
        path = Path(__file__).resolve().parents[2] / '.github/workflows/ui-governance.yml'
        workflow = yaml.load(path.read_text(), Loader=yaml.BaseLoader)
        self.assertEqual(set(workflow['on']), {'pull_request', 'workflow_dispatch'})
        self.assertEqual(workflow['on']['pull_request'], '')
        self.assertEqual(workflow['permissions'], {'contents': 'read'})
        job = workflow['jobs']['governance']
        self.assertEqual(job['name'], 'Core UI Governance')
        self.assertNotIn('if', job)
        checkout, check = job['steps']
        self.assertIn("github.event_name == 'pull_request' && github.sha", checkout['with']['ref'])
        self.assertEqual(checkout['with']['fetch-depth'], '2')
        self.assertEqual(checkout['with']['filter'], 'blob:none')
        self.assertEqual(checkout['with']['sparse-checkout'], '/scripts/ci/')
        self.assertEqual(checkout['with']['sparse-checkout-cone-mode'], 'false')
        self.assertEqual(checkout['with']['persist-credentials'], 'false')
        self.assertNotIn('if', check)
        self.assertNotIn('continue-on-error', check)
        self.assertNotIn('PR_BASE', check['env'])
        self.assertEqual(check['env']['PR_HEAD'], '${{ github.event.pull_request.head.sha }}')
        self.assertEqual(check['env']['PERSONA_UI_FETCH_TYPESCRIPT'], '1')
        self.assertIn('"$base:scripts/ci"', check['run'])
        self.assertIn('"$base:scripts/test"', check['run'])
        self.assertIn('"$base:spec/ui-governance"', check['run'])
        self.assertIn('python3 -I -B "$RUNNER_TEMP/scripts/ci/changed_ratchets.py" --ui-only', check['run'])
        self.assertIn('--base "$base" --head HEAD', check['run'])
        self.assertNotRegex(check['run'], r'\b(?:PR_BASE|fetch|npm|npx|node)\b')

    def test_android_release_compile_is_a_requireable_read_only_compile(self):
        # #27133: the release APK's Kotlin compile on PRs, without what the release build needs beyond it.
        path = Path(__file__).resolve().parents[2] / '.github/workflows/android-release-compile.yml'
        text = path.read_text()
        workflow = yaml.load(text, Loader=yaml.BaseLoader)
        self.assertEqual(workflow['on'], {'pull_request': '', 'workflow_dispatch': ''})
        self.assertEqual(workflow['permissions'], {'contents': 'read'})
        self.assertEqual(workflow['concurrency']['cancel-in-progress'], 'true')
        self.assertIn('github.event.pull_request.number', workflow['concurrency']['group'])
        jobs = workflow['jobs']
        self.assertEqual(set(jobs), {'changes', 'compile'})
        changes, compile_job = jobs['changes'], jobs['compile']
        self.assertNotIn('if', changes)
        self.assertEqual(changes['outputs'], {'android': '${{ steps.paths.outputs.android }}'})
        checkout = changes['steps'][0]['with']
        self.assertEqual((checkout['ref'], checkout['fetch-depth'], checkout['filter'], checkout['persist-credentials']),
                         ('${{ github.sha }}', '2', 'blob:none', 'false'))
        # The required check: a stable name, skipped (which GitHub counts as passed) only on an explicit "false".
        self.assertEqual(compile_job['name'], 'Android release Kotlin compile')
        self.assertEqual(compile_job['needs'], 'changes')
        self.assertEqual(compile_job['if'], "!cancelled() && needs.changes.outputs.android != 'false'")
        steps = compile_job['steps']
        self.assertEqual(steps[0]['uses'], 'actions/checkout@v4')
        self.assertEqual(steps[0]['with'], {'persist-credentials': 'false'})
        self.assertEqual([step['run'] for step in steps if 'run' in step],
                         ["sdkmanager 'platforms;android-37.0' 'build-tools;37.0.0'",
                          'scripts/ci/android.sh --lane compile-release'])
        gradle = next(step for step in steps if step.get('uses') == 'gradle/actions/setup-gradle@v4')
        self.assertEqual(gradle['with'], {'cache-read-only': 'true'})
        # No signing material, protected environment, NDK, Rust or caches written from a PR.
        for absent in ('secrets.', 'environment:', 'ndk;', 'rustup', 'cache/save', 'continue-on-error'):
            self.assertNotIn(absent, text)

    def test_fast_guards_use_read_only_merge_checkouts_and_scope_go(self):
        path = Path(__file__).resolve().parents[2] / '.github/workflows/pr-fast-guards.yml'
        workflow = yaml.load(path.read_text(), Loader=yaml.BaseLoader)
        self.assertEqual(workflow['permissions'], {'contents': 'read'})
        self.assertEqual(workflow['concurrency']['cancel-in-progress'], 'true')
        self.assertIn('github.event.pull_request.number', workflow['concurrency']['group'])
        self.assertNotIn('pull_request.base.sha', path.read_text())
        jobs = workflow['jobs']
        for name, job in jobs.items():
            checkouts = [step for step in job['steps'] if str(step.get('uses', '')).startswith('actions/checkout@')]
            if name == 'archguard':
                self.assertEqual(checkouts, [])
                continue
            self.assertEqual(len(checkouts), 1)
            checkout = checkouts[0]['with']
            self.assertEqual(checkout['ref'], '${{ github.sha }}')
            self.assertEqual(checkout['fetch-depth'], '2')
            self.assertEqual(checkout['persist-credentials'], 'false')
        self.assertEqual(jobs['static']['if'], "github.event.pull_request.state == 'open'")
        # static's formatting step runs the bare `gofmt`, so it pins to the module's Go.
        go_setup = next(step for step in jobs['static']['steps'] if step.get('uses') == 'actions/setup-go@v5')
        self.assertEqual(go_setup['with'], {'go-version-file': 'server/go.mod'})
        self.assertEqual(jobs['archguard-checks']['needs'], 'static')
        self.assertIn("needs.static.outputs.archguard == 'true'", jobs['archguard-checks']['if'])
        self.assertIn(
            'AGY turnfsm JSONL trace cross-check',
            [step.get('name', '') for step in jobs['archguard-checks']['steps']],
        )
        self.assertEqual(jobs['cross-cutting-guards']['needs'], 'static')
        self.assertIn("needs.static.outputs.cross_cutting == 'true'", jobs['cross-cutting-guards']['if'])
        cross_checkout = next(
            step for step in jobs['cross-cutting-guards']['steps'] if str(step.get('uses', '')).startswith('actions/checkout@')
        )
        self.assertIn('harmony/entry/src/main/ets/core', cross_checkout['with']['sparse-checkout'].splitlines())
        self.assertEqual(jobs['archguard']['name'], 'Go archguard Delta Gate')
        self.assertEqual(jobs['archguard']['needs'], ['static', 'archguard-checks', 'cross-cutting-guards'])
        self.assertIn("!cancelled()", jobs['archguard']['if'])
        self.assertNotIn("needs.static.result", jobs['archguard']['if'])
        self.assertIn("needs.static.outputs.archguard == 'true'", jobs['archguard']['if'])
        self.assertIn("needs.static.outputs.cross_cutting == 'true'", jobs['archguard']['if'])

    def test_fast_guards_prefetch_missing_diff_blobs_in_one_batch(self):
        root = Path(__file__).resolve().parents[2]
        workflow = yaml.load((root / '.github/workflows/pr-fast-guards.yml').read_text(), Loader=yaml.BaseLoader)
        steps = workflow['jobs']['static']['steps']
        names = [step.get('name', '') for step in steps]
        prefetch_index = names.index('Prefetch missing blobs for the merge diff')
        privacy_index = names.index('Check privacy on the merge diff')
        self.assertLess(prefetch_index, privacy_index)
        prefetch = steps[prefetch_index]['run']

        def git(repo, *args, data=None):
            return subprocess.run(['git', '-C', str(repo), *args], input=data, capture_output=True,
                                  check=True, timeout=30).stdout.decode('utf-8')

        with tempfile.TemporaryDirectory() as temporary:
            base_dir = Path(temporary)
            origin = base_dir / 'origin.git'
            seed = base_dir / 'seed'
            clone = base_dir / 'clone'
            git(base_dir, 'init', '--bare', '-q', str(origin))
            git(origin, 'config', 'uploadpack.allowFilter', 'true')
            git(origin, 'config', 'uploadpack.allowAnySHA1InWant', 'true')

            git(base_dir, 'init', '-q', str(seed))
            git(seed, 'config', 'user.name', 'Test')
            git(seed, 'config', 'user.email', 'test@example.com')
            git(seed, 'checkout', '-q', '-b', 'main')

            def write_file(rel, text):
                target = seed / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(text, encoding='utf-8')

            write_file('scripts/privacy_check.py', '# sparse checked-out file\n')
            write_file('pkg/mod.go', 'package pkg\n// base\n')
            write_file('pkg/old.go', 'package pkg\n// deleted in pr\n')
            write_file('unrelated/big.txt', 'untouched unrelated blob\n')
            write_file('harmony/native/ssh/licenses/public-attribution.json', '{}\n')
            write_file('sub/CLAUDE.md', '# nested guide\n')
            git(seed, 'add', '-A')
            git(seed, 'commit', '-q', '-m', 'base commit')
            base_sha = git(seed, 'rev-parse', 'HEAD').strip()

            git(seed, 'checkout', '-q', '-b', 'pr')
            write_file('pkg/mod.go', 'package pkg\n// modified in pr\n')
            write_file('pkg/new.go', 'package pkg\n// added in pr\n')
            (seed / 'pkg/old.go').unlink()
            git(seed, 'add', '-A')
            git(seed, 'commit', '-q', '-m', 'pr commit')
            pr_sha = git(seed, 'rev-parse', 'HEAD').strip()

            git(seed, 'checkout', '-q', 'main')
            git(seed, 'merge', '-q', '--no-ff', '-m', 'synthetic merge', pr_sha)
            git(seed, 'remote', 'add', 'origin', origin.as_uri())
            git(seed, 'push', '-q', 'origin', 'HEAD:refs/pull/1/merge')

            def blob_oid(rev, rel):
                return git(seed, 'rev-parse', f'{rev}:{rel}').strip()

            expected_diff = {
                blob_oid(base_sha, 'pkg/mod.go'),
                blob_oid('HEAD', 'pkg/mod.go'),
                blob_oid('HEAD', 'pkg/new.go'),
                blob_oid(base_sha, 'pkg/old.go'),
                blob_oid('HEAD', 'harmony/native/ssh/licenses/public-attribution.json'),
            }
            guide_oid = blob_oid('HEAD', 'sub/CLAUDE.md')
            unrelated_oid = blob_oid('HEAD', 'unrelated/big.txt')

            git(base_dir, 'init', '-q', str(clone))
            git(clone, 'remote', 'add', 'origin', origin.as_uri())
            git(clone, 'config', 'core.sparseCheckout', 'true')
            (clone / '.git/info').mkdir(parents=True, exist_ok=True)
            (clone / '.git/info/sparse-checkout').write_text('/scripts/privacy_check.py\n', encoding='utf-8')
            git(clone, 'fetch', '-q', '--no-tags', '--filter=blob:none', '--depth=2',
                'origin', '+refs/pull/1/merge:refs/remotes/pull/1/merge')
            git(clone, 'checkout', '-q', '--force', 'refs/remotes/pull/1/merge')

            def missing_from(oids):
                listing = git(clone, 'rev-list', '--no-walk', '--objects', '--missing=print', '--stdin',
                              data=('\n'.join(sorted(oids)) + '\n').encode('ascii'))
                return {line[1:].split()[0] for line in listing.splitlines() if line.startswith('?')}

            all_oids = expected_diff | {guide_oid, unrelated_oid}
            self.assertEqual(missing_from(all_oids), all_oids)

            env = dict(os.environ, GITHUB_WORKSPACE=str(clone), BASE=base_sha, GUIDES='')
            res = subprocess.run([host_bash.bash(), '-e', '-c', prefetch], cwd=clone, env=env,
                                 capture_output=True, text=True, timeout=30)
            self.assertEqual(res.returncode, 0, (res.stdout, res.stderr))
            self.assertEqual(missing_from(expected_diff), set())
            self.assertEqual(missing_from({guide_oid, unrelated_oid}), {guide_oid, unrelated_oid})

            # With GUIDES=true, nested guide blobs are fetched too while unrelated repo blobs stay unfetched.
            res_guides = subprocess.run([host_bash.bash(), '-e', '-c', prefetch], cwd=clone,
                                        env=dict(env, GUIDES='true'), capture_output=True, text=True, timeout=30)
            self.assertEqual(res_guides.returncode, 0, (res_guides.stdout, res_guides.stderr))
            self.assertEqual(missing_from({guide_oid}), set())
            self.assertEqual(missing_from({unrelated_oid}), {unrelated_oid})

            # Once all required blobs are local, rerunning makes no network call even without origin.
            git(clone, 'remote', 'remove', 'origin')
            res_noop = subprocess.run([host_bash.bash(), '-e', '-c', prefetch], cwd=clone,
                                      env=dict(env, GUIDES='true'), capture_output=True, text=True, timeout=30)
            self.assertEqual(res_noop.returncode, 0, (res_noop.stdout, res_noop.stderr))
            self.assertIn('Prefetch: 0/', res_noop.stdout)

    def test_standalone_scripts_checkout_can_merge_base_origin_main(self):
        root = Path(__file__).resolve().parents[2]
        workflow = yaml.load((root / '.github/workflows/scripts-tests.yml').read_text(), Loader=yaml.BaseLoader)
        checkout = next(step for step in workflow['jobs']['scripts']['steps']
                        if step.get('uses') == 'actions/checkout@v4')
        self.assertEqual(checkout.get('with', {}).get('fetch-depth'), '0',
                         'standalone non-main dispatches need origin/main and shared history for git merge-base')

    def test_version_tag_publishes_a_release_after_the_image(self):
        root = Path(__file__).resolve().parents[2]
        path = root / '.github/workflows/release.yml'
        release = yaml.load(path.read_text(), Loader=yaml.BaseLoader)
        self.assertEqual(release['name'], 'release')
        self.assertEqual(set(release['on']), {'push', 'workflow_dispatch'})
        self.assertEqual(release['permissions'], {'contents': 'read'})
        self.assertNotIn('permissions', release['jobs']['smoke'])
        self.assertEqual(release['jobs']['publish']['needs'], ['authorize', 'smoke'])
        self.assertEqual(release['jobs']['publish']['permissions'], {'contents': 'write', 'packages': 'write'})
        steps = release['jobs']['publish']['steps']
        create = steps[-1]
        self.assertEqual(create['name'], 'Create GitHub Release')
        self.assertEqual(create['if'], "github.event_name == 'push' && github.ref_type == 'tag'")
        self.assertEqual(create['env']['GH_TOKEN'], '${{ secrets.GITHUB_TOKEN }}')
        self.assertEqual(create['env']['RELEASE_TAG'], '${{ github.ref_name }}')
        script = create['run']
        for argument in ('--verify-tag', '--title "$RELEASE_TAG"', '--generate-notes'):
            self.assertIn(argument, script)
        self.assertIn('if [[ "$RELEASE_TAG" == *-* ]]; then', script)
        self.assertIn('args+=(--prerelease)', script)
        self.assertIn('gh release create "$RELEASE_TAG" "${args[@]}"', script)
        self.assertNotIn('--target', script)

    def test_stable_release_is_not_latest_before_complete_hub_publication(self):
        root = Path(__file__).resolve().parents[2]
        release = yaml.load((root / '.github/workflows/release.yml').read_text(), Loader=yaml.BaseLoader)
        # When Darwin signing is enabled, its CI job is the complete hub artifact producer. Neither it nor desktop
        # package attachment owns the stable Latest pointer; verified hub coordination owns that after reuse.
        for job in ('darwin-cli-sign', 'desktop-publish'):
            text = yaml.dump(release['jobs'][job])
            self.assertNotIn('release edit', text)
            self.assertNotIn('--latest', text)
        upload = next(step for step in release['jobs']['darwin-cli-sign']['steps']
                      if step.get('name') == 'Upload signed Darwin downloads')
        for required in ('build-publish/bin/*.gz', 'build-publish/install.sh',
                         'build-publish/bin/VERSION', 'build-publish/bin/ci-latest.json', 'build-publish/bin/ci-SHA256SUMS'):
            self.assertIn(required, upload['run'])
        self.assertNotIn('build-publish/bin/latest.json', upload['run'])
        self.assertNotIn('build-publish/bin/SHA256SUMS', upload['run'])
        self.assertNotIn('--clobber', upload['run'])
        self.assertIn('*.exe.gz)', upload['run'])
        darwin = yaml.dump(release['jobs']['darwin-cli-sign'])
        self.assertIn('resume_github_release.py prepare', darwin)
        self.assertIn('resume_github_release.py restore', darwin)
        self.assertIn('PERSONA_RELEASE_BUILD', darwin)
        resume = next(step for step in release['jobs']['darwin-cli-sign']['steps']
                      if step.get('name') == 'Select reusable Release build')
        self.assertEqual(resume['if'], "steps.owner.outputs.release_pr == 'false'")
        for name in ('Build release command-line programs', 'Install the existing signing certificate',
                     'Sign and verify fixed-identifier binaries', 'Rebuild the manifest from the signed downloads',
                     'Upload signed Darwin downloads'):
            step = next(step for step in release['jobs']['darwin-cli-sign']['steps'] if step.get('name') == name)
            self.assertIn('steps.resume.outputs.coordinated', step['if'], name)
        create = release['jobs']['publish']['steps'][-1]
        self.assertEqual(create['name'], 'Create GitHub Release')
        self.assertIn('args=(--latest=false ', create['run'])
    def test_darwin_upload_reruns_verify_identical_assets_and_reject_conflicts(self):
        root = Path(__file__).resolve().parents[2]
        release = yaml.load((root / '.github/workflows/release.yml').read_text(), Loader=yaml.BaseLoader)
        upload = next(step for step in release['jobs']['darwin-cli-sign']['steps']
                      if step.get('name') == 'Upload signed Darwin downloads')
        # The step hashes with shasum, so its PATH keeps the directory the host's shasum is in (#33078): /usr/bin on
        # macOS and Linux, /usr/bin/core_perl in Git for Windows. Only a login shell puts that one on PATH
        # (/etc/profile.d), and shutil.which can't match a file without a PATHEXT extension, so Git Bash is asked, with
        # an empty HOME so that none of the user's profile files run.
        if host_bash.WINDOWS:
            with tempfile.TemporaryDirectory() as home:
                shasum = subprocess.run([host_bash.bash(), '-lc', 'command -v shasum'], env=dict(os.environ, HOME=home),
                                        capture_output=True, text=True, timeout=20).stdout.strip()
        else:
            shasum = shutil.which('shasum')
        self.assertTrue(shasum, 'the step hashes with shasum, which this computer does not have')
        host_path = os.path.dirname(shasum) + ':/usr/bin:/bin'

        def exercise(existing):
            with tempfile.TemporaryDirectory() as directory:
                fixture = Path(directory)
                binaries = fixture / 'build-publish/bin'
                binaries.mkdir(parents=True)
                payloads = {'personad-darwin-amd64.gz': b'amd64', 'personad-darwin-arm64.gz': b'arm64'}
                for name, body in payloads.items():
                    (binaries / name).write_bytes(body)
                remote = fixture / 'remote.json'
                remote.write_text(json.dumps(existing))
                fake_bin = fixture / 'bin'
                fake_bin.mkdir()
                # In this Python (fake_exe.PYTHON names it whole): the step's PATH may omit python3. fake_exe makes it a
                # program Windows starts too (#32687).
                fake_exe.write(fake_bin / 'gh', fake_exe.PYTHON + '''\
import hashlib, json, os, re, sys
from pathlib import Path
root = Path(os.environ["FIXTURE"])
remote_path = root / "remote.json"
assets = json.loads(remote_path.read_text())
args = sys.argv[1:]
if args[0] == "api":
    match = re.search(r'\\.name == "([^"]+)"', args[-1])
    for asset in assets:
        if asset["name"] == match.group(1):
            print(asset["digest"])
    raise SystemExit(0)
if args[:2] == ["release", "upload"]:
    path = Path(args[3])
    name = path.name
    with (root / "uploads.log").open("a") as log:
        log.write(name + "\\n")
    if any(asset["name"] == name for asset in assets):
        print("asset already exists", file=sys.stderr)
        raise SystemExit(1)
    assets.append({"name": name, "digest": "sha256:" + hashlib.sha256(path.read_bytes()).hexdigest()})
    remote_path.write_text(json.dumps(assets))
    raise SystemExit(0)
raise SystemExit(2)
''')
                result = subprocess.run([host_bash.bash(), '-c', upload['run']], cwd=fixture,
                                        env={'PATH': str(fake_bin) + ':' + host_path, 'FIXTURE': str(fixture),
                                             'GH_REPO': 'example/project', 'RELEASE_TAG': 'v1.2.3', 'GH_TOKEN': 'fixture'},
                                        capture_output=True, text=True, timeout=20)
                attempts = (fixture / 'uploads.log').read_text().splitlines() if (fixture / 'uploads.log').exists() else []
                return result, attempts

        import hashlib
        def asset(name, body):
            return {'name': name, 'digest': 'sha256:' + hashlib.sha256(body).hexdigest()}

        both = [asset('personad-darwin-amd64.gz', b'amd64'), asset('personad-darwin-arm64.gz', b'arm64')]
        result, attempts = exercise(both)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(attempts, [])
        result, attempts = exercise(both[:1])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(attempts, ['personad-darwin-arm64.gz'])
        result, attempts = exercise([asset('personad-darwin-amd64.gz', b'changed'), both[1]])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('conflicting Release asset', result.stderr)
        self.assertEqual(attempts, [])


class RequiredTests(unittest.TestCase):
    def needs(self):
        outputs = {name: "false" for name in ("server", "web", "android", "apple", "core", "runtimes", "desktop", "scripts")}
        outputs["scripts"] = "true"
        needs = {name: {"result": "skipped"} for name in outputs}
        needs["scripts"] = {"result": "success"}
        needs["changes"] = {"result": "success", "outputs": outputs}
        needs["guards"] = {"result": "success"}
        return needs

    def test_only_unselected_checks_can_skip(self):
        self.assertEqual(required.failures(self.needs()), [])
        needs = self.needs()
        needs["scripts"]["result"] = "skipped"
        self.assertTrue(required.failures(needs))

    def test_failed_cancelled_or_missing_results_fail(self):
        for result in ("failure", "cancelled", None):
            needs = self.needs()
            needs["scripts"]["result"] = result
            self.assertTrue(required.failures(needs))
        needs = self.needs()
        del needs["changes"]["outputs"]["apple"]
        self.assertTrue(required.failures(needs))

    def test_mac_removal_keeps_ios_required(self):
        needs = self.needs()
        needs['changes']['outputs']['apple'] = 'true'
        needs['apple']['result'] = 'success'
        self.assertEqual(required.failures(needs), [])
        for ios_result in ('failure', 'cancelled', 'skipped', None):
            needs['apple']['result'] = ios_result
            self.assertTrue(required.failures(needs))

    def test_path_selection_failure_never_passes(self):
        needs = self.needs()
        needs["changes"]["result"] = "failure"
        self.assertIn("path selection did not succeed: failure", required.failures(needs))

    def test_guard_failure_never_passes(self):
        for result in ("failure", "cancelled", "skipped", None):
            with self.subTest(result=result):
                needs = self.needs()
                needs["guards"]["result"] = result
                self.assertEqual(required.failures(needs), [f"repository guards did not succeed: {result}"])
        needs = self.needs()
        del needs["guards"]
        self.assertEqual(required.failures(needs), ["repository guards did not succeed: None"])

    def test_a_guard_failure_and_a_lane_failure_are_both_reported(self):
        needs = self.needs()
        needs["guards"]["result"] = "failure"
        needs["scripts"]["result"] = "failure"
        self.assertEqual(required.failures(needs),
                         ["repository guards did not succeed: failure", "scripts: selected but failure"])


class DesktopWorkflowTests(unittest.TestCase):
    def test_desktop_lane_and_explicit_unsigned_default(self):
        root = Path(__file__).resolve().parents[2]
        ci = (root / '.github/workflows/ci.yml').read_text()
        self.assertIn('uses: ./.github/workflows/desktop-test.yml', ci)
        self.assertIn('desktop: ${{ steps.paths.outputs.desktop }}', ci)
        self.assertIn('needs: [changes, guards, server, web, android, apple, core, runtimes, desktop, scripts]', ci)
        workflow = yaml.load((root / '.github/workflows/desktop-test.yml').read_text(), Loader=yaml.BaseLoader)
        self.assertEqual(set(workflow['jobs']), {'linux', 'macos', 'windows', 'update'})
        self.assertEqual(workflow['on']['workflow_call'], '')
        self.assertEqual(workflow['on']['workflow_dispatch'], '')
        text = (root / '.github/workflows/desktop-test.yml').read_text()
        self.assertNotIn('inputs.signed', text)
        self.assertNotIn('CSC_LINK', text)
        unsigned = yaml.load((root / 'desktop/electron-builder.unsigned.yml').read_text(), Loader=yaml.BaseLoader)
        self.assertEqual(unsigned['appId'], 'com.example.persona.desktop')
        self.assertEqual(unsigned['mac']['identity'], 'null')
        self.assertEqual(unsigned['mac']['notarize'], 'false')
        self.assertEqual(unsigned['forceCodeSigning'], 'false')
        self.assertEqual(unsigned['publish'], 'null')
        production = (root / 'desktop/electron-builder.yml').read_text()
        for fuse in ('runAsNode: false', 'enableCookieEncryption: true', 'enableNodeOptionsEnvironmentVariable: false',
                     'enableNodeCliInspectArguments: false', 'enableEmbeddedAsarIntegrityValidation: true',
                     'onlyLoadAppFromAsar: true', 'grantFileProtocolExtraPrivileges: false'):
            self.assertIn(fuse, production)
        self.assertIn('arch: [universal]', production)
        self.assertIn('target: nsis', production)
        for platform in ('server', 'web', 'android', 'apple', 'core', 'runtimes', 'desktop', 'scripts'):
            self.assertIn(f'"{platform}"', (root / 'scripts/ci/required.py').read_text())


class AppleWorkflowTests(unittest.TestCase):
    def test_native_mac_is_removed_and_ios_stays_required(self):
        root = Path(__file__).resolve().parents[2]
        workflow = (root / '.github/workflows/ci.yml').read_text()
        ios = workflow.split('\n  apple:\n', 1)[1].split('\n  core:\n', 1)[0]
        self.assertIn('    needs: changes\n', ios)
        self.assertIn("    if: needs.changes.outputs.apple == 'true'", ios)
        self.assertIn('    uses: ./.github/workflows/apple-test.yml', ios)
        self.assertIn('      lane: ios', ios)
        self.assertNotIn('apple_macos', workflow)
        gate = workflow.split('\n  required:\n', 1)[1]
        self.assertIn('needs: [changes, guards, server, web, android, apple, core, runtimes, desktop, scripts]', gate)
        self.assertNotIn('apple_macos', gate)
        self.assertNotIn('continue-on-error:', workflow)

    def test_reusable_lane_uses_quoted_environment_not_script_interpolation(self):
        root = Path(__file__).resolve().parents[2]
        workflow = (root / '.github/workflows/apple-test.yml').read_text()
        self.assertIn('options: [ios, ios18, ios-terminal, ios-build, ios-core-only, packages, ios-focused, ios-regressions, ios-model-picker, ios-ipad-diagnostic, vision]', workflow)
        self.assertIn("if: github.event_name == 'workflow_dispatch' && (inputs.lane == 'ios18' || inputs.lane == 'ios-terminal')", workflow)
        # The PersonaVision smoke (#19557) runs only when its lane is picked: never in the main job, nor for CI's ios lane.
        self.assertIn("\n  apple:\n    if: inputs.lane != 'ios18' && inputs.lane != 'ios-terminal' && inputs.lane != 'ios-build' && inputs.lane != 'ios-core-only' && inputs.lane != 'vision'\n", workflow)
        vision = workflow.split('\n  vision:\n', 1)[1].split('\n  ios-core-only:\n', 1)[0]
        self.assertIn("    if: inputs.lane == 'vision'\n", vision)
        self.assertIn('run: scripts/ci/apple.sh vision', vision)
        floor = workflow.split('\n  ios18:\n', 1)[1]
        for required in ('runs-on: macos-15', '/Applications/Xcode_26.3.app/Contents/Developer',
                         'run: scripts/ci/apple.sh ios18', 'run: scripts/ci/apple.sh ios-terminal', 'timeout-minutes: 150'):
            self.assertIn(required, floor)
        self.assertIn('APPLE_CI_LANE: ${{ inputs.lane }}', workflow)
        self.assertIn('run: scripts/ci/apple.sh "$APPLE_CI_LANE"', workflow)
        self.assertNotIn('continue-on-error:', workflow)
        script = (root / 'scripts/ci/apple.sh').read_text()
        package_gate = script.split("ci_run 'PersonaKit unit tests'", 1)[0].rsplit('\nif ', 1)[1]
        self.assertIn('[ "$LANE" = ios ]', package_gate)
        for required_batch in ('Unsigned iOS and embedded watch/extensions build',
                               'iOS offline unit and design/token tests',
                               'iOS HTML card tests (separate batch)',
                               'iOS bounded HTML security tests (separate batch)'):
            self.assertIn(required_batch, script)

    def test_resolved_variant_is_staged_only_in_the_disposable_source(self):
        root = Path(__file__).resolve().parents[2]
        script = (root / 'scripts/ci/apple.sh').read_text()
        for required in ('scripts/ci/apple_resolved.py',
                         '--tracked "$CI_ROOT/apple/Packages/PersonaSSH/Package.resolved"',
                         '--staged "$SOURCE/apple/Packages/PersonaSSH/Package.resolved"',
                         '--meta "$PERSONA_META_WEARABLES"'):
            self.assertIn(required, script)


class PostgresCleanupTests(unittest.TestCase):
    def test_server_fixture_removes_its_volume_on_success_and_failure(self):
        for run_status, ready_status in ((0, 0), (23, 0), (0, 19)):
            with self.subTest(run_status=run_status, ready_status=ready_status), \
                    tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                fixtures = root / "fixtures"
                fixtures.mkdir()
                shutil.copyfile(Path(__file__).with_name("server.sh"), root / "server.sh")
                copy_go_trimpath(root)
                # Run the real entrypoint and EXIT trap without starting Docker or Go tests.
                (root / "common.sh").write_text("""ci_run() { ci_run_step "$@"; }
ci_run_step() {
  local label="$1"
  shift 2
  case "$label" in
    'Postgres 18 fixture') "$@" ;;
    'Postgres readiness') return "$FIXTURE_READY_STATUS" ;;
    *) return 0 ;;
  esac
}
""")
                docker = root / "docker"
                docker.write_text("""#!/bin/sh
printf '%s\\n' "$*" >> "$FIXTURE_DOCKER_CALLS"
if [ "$1" = run ]; then exit "$FIXTURE_RUN_STATUS"; fi
""")
                docker.chmod(0o755)
                log = root / "docker-calls"
                environment = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                                   TMPDIR=str(fixtures), FIXTURE_DOCKER_CALLS=str(log),
                                   FIXTURE_RUN_STATUS=str(run_status), FIXTURE_READY_STATUS=str(ready_status))
                result = subprocess.run([host_bash.bash(), str(root / "server.sh"), "managers"], cwd=root,
                                        env=environment, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, run_status or ready_status, result.stderr)
                calls = [line.split() for line in log.read_text().splitlines()]
                self.assertEqual(len(calls), 2, calls)
                self.assertEqual(calls[0][:2], ["run", "--detach"])
                container = calls[0][calls[0].index("--name") + 1]
                self.assertEqual(calls[1], ["rm", "-fv", container])
                self.assertEqual(list(fixtures.iterdir()), [])


class ServerShardBudgetTests(unittest.TestCase):
    def test_isolated_lanes_initialize_ordinary_and_core_budgets(self):
        cases = [(lane, lane.removeprefix("core-"), "3300" if "managers" in lane else "600", lane.startswith("core-"))
                 for lane in ("node", "managers", "other", "core-node", "core-managers", "core-other")]
        for lane, shard, seconds, core in cases:
            with self.subTest(lane=lane), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                fixtures = root / "fixtures"
                fixtures.mkdir()
                shutil.copyfile(Path(__file__).with_name("server.sh"), root / "server.sh")
                copy_go_trimpath(root)
                log = root / "steps"
                (root / "common.sh").write_text("""ci_run() {
  printf '%s|%s|%s\n' "$1" "$2" "$GOFLAGS" >> "$FIXTURE_STEPS"
}
""")
                docker = root / "docker"
                docker.write_text("#!/bin/sh\nexit 0\n")
                docker.chmod(0o755)
                environment = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                                   TMPDIR=str(fixtures), FIXTURE_STEPS=str(log), GOFLAGS="-mod=readonly")
                environment.pop("PERSONA_GO_TEST_DWARF", None)
                result = subprocess.run([host_bash.bash(), str(root / "server.sh"), lane], cwd=root,
                                        env=environment, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                label = f"Server {shard} tests with Postgres" + (", core only" if core else "")
                steps = [line.split("|", 2) for line in log.read_text().splitlines()]
                flags = "-mod=readonly -trimpath " + DWARF_OFF + (" -tags=persona_core_only" if core else "")
                self.assertEqual([step for step in steps if step[0] == label], [[label, seconds, flags]])


def copy_go_trimpath(root):
    """server.sh composes GOFLAGS with scripts/test/go_trimpath.sh, relative to the repository root it runs from."""
    (root / "scripts/test").mkdir(parents=True)
    shutil.copyfile(Path(__file__).resolve().parents[1] / "test/go_trimpath.sh", root / "scripts/test/go_trimpath.sh")


class ServerGoFlagsTests(unittest.TestCase):
    def test_every_go_step_gets_trimpath_and_keeps_the_callers_flags(self):
        # Checkouts share compiled packages only under -trimpath (#10614). No step may replace GOFLAGS: vet clears
        # -ldflags on its command line instead, so the caller's flags and -trimpath reach it too.
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            shutil.copyfile(Path(__file__).with_name("server.sh"), root / "server.sh")
            copy_go_trimpath(root)
            log = root / "steps"
            (root / "common.sh").write_text("""ci_run() { ci_run_step "$@"; }
ci_run_step() {
  printf '%s|%s|%s\\n' "$1" "$GOFLAGS" "$*" >> "$FIXTURE_STEPS"
}
""")
            environment = dict(os.environ, GOFLAGS="-mod=readonly", FIXTURE_STEPS=str(log))
            result = subprocess.run([host_bash.bash(), str(root / "server.sh"), "build"], cwd=root, env=environment,
                                    capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            steps = [line.split("|", 2) for line in log.read_text().splitlines()]
            go_steps = [step for step in steps if " go " in step[2]]
            self.assertTrue(any("go vet -ldflags=" in step[2] for step in go_steps), steps)
            for label, goflags, command in go_steps:
                with self.subTest(step=label):
                    self.assertEqual(goflags, "-mod=readonly -trimpath")
                    self.assertNotIn("GOFLAGS=", command)


class ServerTestGoFlagsTests(unittest.TestCase):
    """The shards and the tag steps that test the assistant root package leave DWARF out of their test binaries
    (#26136); every other step keeps GOFLAGS."""

    TAG_STEPS = {"Core-only and module-less builds", "Builds without the recording module",
                 "Builds without the speech modules", "Builds without the Lark module",
                 "Builds without the connector modules"}
    SHARD_STEPS = {f"Server {shard} tests with Postgres" for shard in ("node", "managers", "other")}
    CORE_SHARD_STEPS = {label + ", core only" for label in SHARD_STEPS}
    # The patterns that reach the assistant root package: ./internal/assistant, ./internal/assistant/ and
    # ./internal/assistant/... (it includes the root; only ./internal/assistant/<sub>/... leaves it out), the import
    # path, and, run in server/, ./internal/... and ./....
    ASSISTANT_ROOT = re.compile(r"(?:\.|github\.com/nwverse/persona/server)/internal/assistant(?:/(?:\.\.\.)?)?"
                                r"(?=[\s'\"]|$)")
    SERVER_WIDE = re.compile(r"(?<!\S)\./(?:internal/)?\.\.\.(?=[\s'\"]|$)")

    def reaches_the_assistant_root(self, command):
        """Whether one of the command's go test runs builds the assistant root package's test binary."""
        in_server = "cd server && " in command
        return any("go test" in run and (self.ASSISTANT_ROOT.search(run) or in_server and self.SERVER_WIDE.search(run))
                   for run in re.split(r"&&|\|\||;", command))

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="server-test-goflags-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        shutil.copyfile(Path(__file__).with_name("server.sh"), self.root / "server.sh")
        copy_go_trimpath(self.root)
        self.steps = self.root / "steps"
        (self.root / "common.sh").write_text("""ci_run() {
  printf '%s|%s|%s\\n' "$1" "$GOFLAGS" "${*:3}" >> "$FIXTURE_STEPS"
}
""")
        docker = self.root / "docker"
        docker.write_text("#!/bin/sh\nexit 0\n")
        docker.chmod(0o755)
        fixtures = self.root / "fixtures"
        fixtures.mkdir()
        # The module and standard-extension directories the optional steps look for.
        for module in ("recording", "voice", "lark"):
            (self.root / "server/internal/modules" / module).mkdir(parents=True)
        for extension in ("github", "imessage"):
            (self.root / "server/extensions" / extension).mkdir(parents=True)
        self.environment = dict(os.environ, PATH=str(self.root) + os.pathsep + os.environ["PATH"],
                                TMPDIR=str(fixtures), FIXTURE_STEPS=str(self.steps), GOFLAGS="-mod=readonly")
        self.environment.pop("PERSONA_GO_TEST_DWARF", None)
        self.environment.pop("PERSONA_CI_SERVER_VETTED", None)

    def trace(self, lane="all", **env):
        self.steps.write_text("")
        result = subprocess.run([host_bash.bash(), str(self.root / "server.sh"), lane], cwd=self.root,
                                env=dict(self.environment, **env), capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        return [line.split("|", 2) for line in self.steps.read_text().splitlines()]

    def test_only_the_plain_shards_after_the_server_vet_skip_go_tests_vet(self):
        # With every lane, 'Server vet' (go vet ./... in server/, no tag, this GOOS) runs first, so the plain shards
        # pass --vetted and server-shards.py adds -vet=off to their go test; core only's tag selects files that vet has
        # not read, and a shard lane run alone (each hosted job) runs no vet: both keep go test's vet.
        rows = self.trace()
        labels = [label for label, _, _ in rows]
        vet = [(goflags, command) for label, goflags, command in rows if label == "Server vet"]
        self.assertEqual(vet, [("-mod=readonly -trimpath", "bash -c cd server && go vet -ldflags= ./...")])
        vetted = [label for label, _, command in rows if "--vetted" in command.split()]
        self.assertEqual(set(vetted), self.SHARD_STEPS)
        self.assertLess(labels.index("Server vet"), min(labels.index(label) for label in vetted))
        for label, goflags, command in rows:
            if label in self.SHARD_STEPS:
                self.assertEqual(command.split()[-1], "--vetted")
                self.assertNotIn("-tags", goflags)
        for lane in ("node", "managers", "other", "core-node", "core-managers", "core-other", "build"):
            with self.subTest(lane=lane):
                self.assertFalse([label for label, _, command in self.trace(lane) if "--vetted" in command])
                # scripts/ci/full.sh sets PERSONA_CI_SERVER_VETTED=0 when its server-build lane is not in the run, and
                # 1 when it is.
                for value in ("0", ""):
                    self.assertFalse([label for label, _, command in self.trace(lane, PERSONA_CI_SERVER_VETTED=value)
                                      if "--vetted" in command], value)
                vetted = [label for label, _, command in self.trace(lane, PERSONA_CI_SERVER_VETTED="1")
                          if "--vetted" in command.split()]
                self.assertEqual(vetted, [f"Server {lane} tests with Postgres"] if lane in ("node", "managers", "other")
                                 else [])

    def test_only_the_test_binary_steps_leave_dwarf_out(self):
        rows = self.trace()
        flagged = {label for label, goflags, _ in rows if DWARF_OFF in goflags}
        self.assertEqual(flagged, self.TAG_STEPS | self.SHARD_STEPS | self.CORE_SHARD_STEPS)
        self.assertEqual({label for label, _, command in rows if self.reaches_the_assistant_root(command)},
                         self.TAG_STEPS)
        for label, goflags, command in rows:
            with self.subTest(step=label):
                if label in self.CORE_SHARD_STEPS:
                    self.assertEqual(goflags, "-mod=readonly -trimpath " + DWARF_OFF + " -tags=persona_core_only")
                elif label in flagged:
                    self.assertEqual(goflags, "-mod=readonly -trimpath " + DWARF_OFF)
                else:
                    # Vet, build, the build lane, the release-like program builds, the test steps that do not build
                    # the assistant root package and the fixture steps keep GOFLAGS.
                    self.assertEqual(goflags, "-mod=readonly -trimpath")
                if self.reaches_the_assistant_root(command):
                    self.assertIn(label, flagged, "a step that tests the assistant root package keeps DWARF")
                if label in flagged:
                    self.assertNotIn("go build", command)
                    self.assertNotIn("go vet", command)
                self.assertNotIn("GOFLAGS=", command)

    def test_the_switch_keeps_dwarf_in_every_step(self):
        for label, goflags, _ in self.trace(PERSONA_GO_TEST_DWARF="1"):
            with self.subTest(step=label):
                core = label.endswith(", core only")
                self.assertEqual(goflags, "-mod=readonly -trimpath" + (" -tags=persona_core_only" if core else ""))


class ServerCompileLaneTests(unittest.TestCase):
    """compile is the four shared format/compile/vet steps and nothing else; build keeps every later acceptance."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="server-compile-lane-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        shutil.copyfile(Path(__file__).with_name("server.sh"), self.root / "server.sh")
        copy_go_trimpath(self.root)
        self.steps = self.root / "steps"
        (self.root / "common.sh").write_text("""ci_run() { ci_run_step "$@"; }
ci_run_step() {
  printf '%s\\t%s\\t%s\\n' "$1" "$2" "${*:3}" >> "$FIXTURE_STEPS"
}
""")
        self.environment = dict(os.environ, GOFLAGS="-mod=readonly", FIXTURE_STEPS=str(self.steps))

    def trace(self, *arguments):
        self.steps.write_text("")
        result = subprocess.run([host_bash.bash(), str(self.root / "server.sh"), *arguments], cwd=self.root,
                               env=self.environment, capture_output=True, text=True, timeout=30)
        rows = [line.split("\t", 2) for line in self.steps.read_text().splitlines()]
        return result, rows

    def test_compile_runs_exactly_the_four_shared_steps_and_no_fixture(self):
        result, rows = self.trace("compile")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([row[0] for row in rows],
                         ["Go formatting", "Server vet", "Server build", "Windows node build and vet"])
        self.assertEqual([row[1] for row in rows], ["120", "600", "600", "600"])
        self.assertFalse(any("Postgres" in row[0] or "tests with Postgres" in row[0] for row in rows))

    def test_build_uses_the_same_four_commands_and_keeps_every_later_step(self):
        _, compile_rows = self.trace("compile")
        result, build_rows = self.trace("build")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(build_rows[:4], compile_rows)
        labels = [row[0] for row in build_rows]
        for required in ("Server programs with build-tags.txt", "Tunnel tests with build-tags.txt",
                         "Core-only hub smoke", "Builds without each module", "Extension schema and SDK bundle",
                         "Go SDK tests", "Sample extension tests", "Core-only sample extension",
                         "Scheduled job sample"):
            self.assertIn(required, labels)
        self.assertEqual(len(labels), len(set(labels)), labels)  # no step duplicated by the shared function

    def test_unknown_lanes_and_extra_arguments_show_compile_in_usage(self):
        for arguments in (("complie",), ("compile", "extra")):
            with self.subTest(arguments=arguments):
                result = subprocess.run([host_bash.bash(), str(self.root / "server.sh"), *arguments], cwd=self.root,
                                        env=self.environment, capture_output=True, text=True, timeout=30)
                self.assertEqual(result.returncode, 2)
                self.assertIn("Usage: scripts/ci/server.sh [all|compile|build|", result.stderr)
                self.assertIn("core-other]", result.stderr)


class RunnerTests(unittest.TestCase):
    def invoke(self, command, timeout=5):
        return subprocess.run([sys.executable, str(Path(__file__).with_name("run.py")), "--label", "fixture", "--timeout", str(timeout), "--", sys.executable, "-c", command], capture_output=True, text=True, timeout=10)

    def test_success_and_failure(self):
        self.assertEqual(self.invoke("pass").returncode, 0)
        result = self.invoke("raise SystemExit(7)")
        self.assertEqual(result.returncode, 7)
        self.assertIn("FAIL fixture", result.stdout)

    def test_timeout_is_not_a_pass(self):
        result = self.invoke("import time; time.sleep(3)", 0.1)
        self.assertEqual(result.returncode, 124)
        self.assertIn("TIMEOUT fixture", result.stdout)

    def test_windows_termination_preserves_process_tree_cleanup_and_bounded_wait(self):
        for taskkill_code in (0, 1):
            with self.subTest(taskkill_code=taskkill_code):
                process = mock.Mock(pid=321)
                process.wait.return_value = 0
                with mock.patch.object(run, "WINDOWS", True), mock.patch.object(run.subprocess, "run", return_value=mock.Mock(returncode=taskkill_code)) as taskkill:
                    run.terminate(process)
                self.assertEqual(process.wait.call_args, mock.call(timeout=5))
                taskkill.assert_called_once_with(["taskkill", "/T", "/F", "/PID", "321"], capture_output=True, check=False)

    def test_failed_windows_termination_still_prints_timeout_verdict(self):
        process = mock.Mock(pid=321)
        process.wait.side_effect = [run.subprocess.TimeoutExpired("fixture", 0.1), run.subprocess.TimeoutExpired("fixture", 5)]
        process.kill.side_effect = OSError("already gone")
        with mock.patch.object(run, "WINDOWS", True), \
                mock.patch.object(run.subprocess, "Popen", return_value=process), \
                mock.patch.object(run.subprocess, "run", return_value=mock.Mock(returncode=1)) as taskkill, \
                mock.patch.object(run.signal, "signal"), \
                mock.patch("builtins.print") as output:
            result = run.run("fixture", 0.1, ["fixture"])
        self.assertEqual(result, 124)
        self.assertEqual(process.wait.call_args_list, [mock.call(timeout=0.1), mock.call(timeout=5)])
        process.kill.assert_called_once_with()
        taskkill.assert_called_once_with(["taskkill", "/T", "/F", "/PID", "321"], capture_output=True, check=False)
        self.assertEqual(output.call_args_list[-1], mock.call("::endgroup::\nTIMEOUT fixture (0.0s, exit 124)", flush=True))

    def test_posix_termination_uses_process_group_and_grace(self):
        process = mock.Mock(pid=321)
        process.wait.return_value = 0
        with mock.patch.object(run, "WINDOWS", False), mock.patch.object(run.os, "killpg", create=True) as killpg:
            run.terminate(process)
        killpg.assert_called_once_with(321, run.signal.SIGTERM)
        self.assertEqual(process.wait.call_args, mock.call(timeout=5))

    def test_posix_termination_test_works_when_os_lacks_killpg(self):
        fake_os = types.SimpleNamespace()
        with mock.patch.object(run, "os", fake_os):
            self.test_posix_termination_uses_process_group_and_grace()
        self.assertFalse(hasattr(fake_os, "killpg"))


if __name__ == "__main__":
    unittest.main()
