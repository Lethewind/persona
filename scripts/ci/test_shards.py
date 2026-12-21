import importlib.util
import io
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]


def load(name):
    spec = importlib.util.spec_from_file_location(name.replace("-", "_"), ROOT / "scripts/ci" / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


server = load("server-shards")
python = load("python-tests")


def forbidden_init_or_test_main(source):
    """init and TestMain run once per test binary. A shard-tagged file is excluded from most groups, so declaring
    either there would make setup differ between groups (or run only in one). Return the forbidden function name for
    a tagged file, otherwise None. Methods such as (x T) init(...) do not match because a receiver follows func."""
    build = ""
    for line in source.splitlines():
        if line.startswith("package "):
            break
        if line.startswith("//go:build "):
            build = line[len("//go:build "):]
    if not re.search(r"\bassistant_shard\b", build):
        return None
    match = re.search(r"(?m)^func\s+(init|TestMain)\s*\(", source)
    return match.group(1) if match else None


def tagged_assistant_files_with_init_or_test_main():
    root = ROOT / "server/internal/assistant"
    problems = []
    for path in sorted(root.glob("*_test.go")):
        function = forbidden_init_or_test_main(path.read_text(encoding="utf-8"))
        if function:
            problems.append(f"{path.name}: func {function}(")
    return problems


class ServerShardCommandTests(unittest.TestCase):
    node = ["example/server/internal/node", "example/server/internal/node/sub"]

    def test_the_node_shard_runs_internal_node_in_its_partitions_beside_its_other_packages(self):
        runs = server.commands(self.node, "node", "/tmp/db.json",
                               {"./internal/node": ["^(TestA|TestD)$", "^(TestB|TestE)$", "^(TestC|TestF)$"]})
        self.assertEqual(len(runs), 4)
        for run in runs:
            self.assertEqual(run[run.index("go"):run.index("go") + 7],
                             ["go", "test", "-json", "-p", "1", "-count=1", "-timeout=10m"])
            self.assertIn("/tmp/db.json", run)
        self.assertEqual(runs[0][-1], "example/server/internal/node/sub")
        self.assertEqual([run[-3:] for run in runs[1:]], [["-run", "^(TestA|TestD)$", "./internal/node"],
                                                          ["-run", "^(TestB|TestE)$", "./internal/node"],
                                                          ["-run", "^(TestC|TestF)$", "./internal/node"]])

    def test_the_managers_shard_runs_internal_assistant_hub_and_voice_in_their_partitions(self):
        managers = ["example/server/internal/assistant", "example/server/internal/assistant/fleet",
                    "example/server/internal/hub", "example/server/internal/modules/voice"]
        self.assertEqual(server.select_packages(managers + self.node, "managers"), managers)
        runs = server.commands(managers, "managers", "/tmp/db.json",
                               {"./internal/assistant": ["^(TestX)$", "^(TestY)$"], "./internal/hub": ["^(TestH)$"],
                                "./internal/modules/voice": ["^(TestV)$"]})
        self.assertEqual(len(runs), 5)
        for run in runs:
            self.assertEqual(run[run.index("go"):run.index("go") + 7],
                             ["go", "test", "-json", "-p", "3", "-count=1", "-timeout=10m"])
        self.assertEqual(runs[0][-2:], ["-timeout=10m", "example/server/internal/assistant/fleet"])
        self.assertEqual([run[-3:] for run in runs[1:]], [["-run", "^(TestX)$", "./internal/assistant"],
                                                          ["-run", "^(TestY)$", "./internal/assistant"],
                                                          ["-run", "^(TestH)$", "./internal/hub"],
                                                          ["-run", "^(TestV)$", "./internal/modules/voice"]])

    def test_shards_without_a_partitioned_package_stay_one_process(self):
        self.assertEqual(len(server.commands(["example/server/internal/assistant/fleet"], "managers", "/tmp/db.json")), 1)
        self.assertEqual(len(server.commands(["example/server/internal/node/sub"], "node", "/tmp/db.json")), 1)
        self.assertEqual(len(server.commands(["example/server/internal/assistantwire"], "other", "/tmp/db.json")), 1)

    def test_large_rest_lists_are_batched_round_robin_while_small_lists_stay_one_process(self):
        small_rest = [f"example/server/internal/pkg{i:02d}" for i in range(server.REST_BATCH_MIN - 1)]
        self.assertEqual(len(server.commands(small_rest, "other", "/tmp/db.json")), 1)
        self.assertEqual(len(server.commands(small_rest + ["example/server/internal/db"], "other", "/tmp/db.json",
                                             {"./internal/db": ["^(TestDB)$"]})), 2)

        large_rest = [f"example/server/internal/pkg{i:02d}" for i in range(server.REST_BATCH_MIN)]
        plain_runs = server.commands(large_rest, "other", "/tmp/db.json")
        self.assertEqual(len(plain_runs), server.REST_BATCHES)
        prefix = server.go_test("other", "/tmp/db.json")
        batched = []
        for index, run in enumerate(plain_runs):
            self.assertEqual(run[:len(prefix)], prefix)
            batch = run[len(prefix):]
            self.assertEqual(batch, large_rest[index::server.REST_BATCHES])
            batched.extend(batch)
        self.assertCountEqual(batched, large_rest)
        self.assertEqual(len(set(batched)), len(large_rest))

        mixed = large_rest + ["example/server/internal/db", "example/server/internal/devices"]
        partitions = {
            "./internal/db": ["^(TestDB1)$", "^(TestDB2)$"],
            "./internal/devices": ["^(TestDev1)$", "^(TestDev2)$"],
        }
        mixed_runs = server.commands(mixed, "other", "/tmp/db.json", partitions)
        self.assertEqual(len(mixed_runs), server.REST_BATCHES + 4)
        self.assertEqual(mixed_runs[:server.REST_BATCHES], plain_runs)
        self.assertEqual([run[-3:] for run in mixed_runs[server.REST_BATCHES:]], [
            ["-run", "^(TestDB1)$", "./internal/db"],
            ["-run", "^(TestDB2)$", "./internal/db"],
            ["-run", "^(TestDev1)$", "./internal/devices"],
            ["-run", "^(TestDev2)$", "./internal/devices"],
        ])
        self.assertEqual(server.rest_batches([]), [])

    def test_a_partitioned_package_never_runs_without_its_partitions(self):
        for packages, shard in ((self.node, "node"), (["example/server/internal/assistant"], "managers")):
            with self.assertRaises(ValueError):
                server.commands(packages, shard, "/tmp/db.json", {})
            with self.assertRaises(ValueError):
                server.commands(packages, shard, "/tmp/db.json")

    def test_partition_listing_uses_the_same_server_test_env_prefix_as_partition_runs(self):
        db = "/tmp/db.json"
        prefix = server.server_test_env(db)
        for shard in (*server.SHARDS, server.AFFECTED):
            self.assertEqual(server.go_test(shard, db)[:len(prefix)], prefix)
        listing = "TestA\nTestB\nok  \texample/server/internal/assistant\t0.1s\n"
        with mock.patch.object(server, "capture_grouped", return_value=listing) as captured:
            patterns = server.list_patterns("./internal/assistant", db)
        self.assertEqual(patterns, ["^(TestA)$", "^(TestB)$"])
        self.assertEqual(captured.call_args.args[0], [*prefix, "go", "test", "-list", ".*", "./internal/assistant"])
        self.assertEqual(captured.call_args.kwargs["cwd"], ROOT / "server")
        self.assertEqual(captured.call_args.kwargs["timeout"], server.LISTING_TIMEOUT_SECONDS)

    def test_assistant_group_commands_merge_goflags_tags(self):
        groups = [
            server.go_partitions.TagGroupPartitions(
                "0", ("assistant_shard",), ("TestUntagged",), ("^(TestUntagged)$",)),
            server.go_partitions.TagGroupPartitions(
                "1", ("assistant_shard", "assistant_inbox"), ("TestInbox",), ("^(TestInbox)$",)),
        ]
        with mock.patch.dict(os.environ, {"GOFLAGS": "-trimpath -tags=persona_core_only"}):
            runs = server.commands(["./internal/assistant"], "managers", "/tmp/db.json",
                                   {"./internal/assistant": groups})
        self.assertEqual(len(runs), 2)
        for run, group in zip(runs, groups):
            tags = run[run.index("-tags") + 1].split(",")
            self.assertIn("persona_core_only", tags)
            for tag in group.tags:
                self.assertIn(tag, tags)
            self.assertEqual(run[-3:], ["-run", group.patterns[0], "./internal/assistant"])

    def test_managers_warmup_uses_two_package_workers_but_test_runs_keep_their_workers(self):
        with mock.patch.object(server, "run_grouped", return_value=0) as warm:
            server.warm_packages(["example/server/internal/pkg"], "managers", "/tmp/db.json")
        command = warm.call_args.args[0]
        self.assertEqual(command[command.index("-p") + 1], "2")
        self.assertEqual(server.go_test("managers", "/tmp/db.json")[
            server.go_test("managers", "/tmp/db.json").index("-p") + 1], "3")

    def test_phase_markers_are_utc_and_listing_phases_have_stable_names(self):
        output = io.StringIO()
        with mock.patch.object(sys, "stdout", output):
            with server.phase_span("list-hub"):
                pass
        text = output.getvalue()
        self.assertRegex(text, r"phase=list-hub event=start utc=\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z")
        self.assertRegex(text, r"phase=list-hub event=end utc=\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z "
                               r"status=ok elapsed_s=\d+\.\d{3}")
        self.assertEqual(server.listing_phase("./internal/hub"), "list-hub")
        self.assertEqual(server.listing_phase("./internal/modules/voice"), "list-voice")
        self.assertEqual(server.listing_phase("./internal/assistant", "3"), "list-assistant-group-3")
        self.assertEqual(server.listing_order([
            "./internal/modules/voice", "./internal/db", "./internal/hub", "./internal/assistant"]),
            ["./internal/assistant", "./internal/hub", "./internal/modules/voice", "./internal/db"])
        source = (ROOT / "scripts/ci/server-shards.py").read_text()
        run_main = source.split("def run_main():", 1)[1].split("def main():", 1)[0]
        self.assertNotIn("ThreadPoolExecutor", run_main,
                         "giant-package listings must be serial; only test execution may use a pool")

    def test_main_lists_partitions_through_server_test_env_before_spawning_workers(self):
        db = "/tmp/db.json"
        events = []

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "example/server/internal/assistant\nexample/server/internal/assistant/fleet\n"
            events.append(("list", command))
            return "TestOne\nTestTwo\nok  \texample/server/internal/assistant\t0.1s\n"

        class FakeProcess:
            def __init__(self, command, **kwargs):
                events.append(("run", command))
                self.stdout = io.StringIO("")
                self.returncode = 0

            def poll(self):
                return self.returncode

            def wait(self, timeout=None):
                return self.returncode

        with mock.patch.object(sys, "argv", ["server-shards.py", "managers", "--database-file", db]), \
                mock.patch.dict(os.environ, {"GOFLAGS": ""}), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server.subprocess, "Popen", side_effect=FakeProcess), \
                mock.patch.object(sys, "stdout", io.StringIO()):
            self.assertEqual(server.main(), 0)
        list_calls = [cmd for kind, cmd in events if kind == "list"]
        run_calls = [cmd for kind, cmd in events if kind == "run"]
        self.assertEqual(len(list_calls), 6)  # group 0 plus the five configured cluster groups
        self.assertEqual(len(run_calls), 3)  # fleet + group 0's two assistant partitions
        self.assertEqual(events[0][0], "list")
        prefix = server.server_test_env(db)
        specs = server.go_partitions.assistant_tag_group_specs()
        self.assertEqual(list_calls[0], [*prefix, "go", "test", "-tags", "assistant_shard",
                                         "-list", ".*", "./internal/assistant"])
        for command, (_, tags) in zip(list_calls, specs):
            self.assertEqual(command[-1], "./internal/assistant")
            self.assertEqual(command[command.index("-tags") + 1].split(","), list(tags))
        for command in run_calls:
            self.assertEqual(command[:len(prefix)], prefix)

    def test_main_race_assistant_groups_expand_a_low_budget_and_run_with_max_procs(self):
        db = "/tmp/db.json"
        specs = server.go_partitions.assistant_tag_group_specs()
        listed_labels = []
        run_calls = []

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "example/server/internal/assistant\n"
            tags = command[command.index("-tags") + 1].split(",")
            label = next(label for label, expected in specs if list(expected) == tags)
            listed_labels.append(label)
            extra = "" if label == "0" else f"TestGroup{label}\n"
            return "TestBase\n" + extra + "ok  \texample/server/internal/assistant\t0.1s\n"

        class FakeProcess:
            def __init__(self, command, **kwargs):
                run_calls.append(command)
                self.stdout = io.StringIO("")
                self.returncode = 0

            def poll(self):
                return self.returncode

            def wait(self, timeout=None):
                return self.returncode

        output = io.StringIO()
        with mock.patch.object(sys, "argv", ["server-shards.py", "managers", "--database-file", db,
                                              "--race", "--max-procs", "2"]), \
                mock.patch.dict(os.environ, {"GOFLAGS": ""}), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server.go_partitions, "partition_count", return_value=4), \
                mock.patch.object(server.subprocess, "Popen", side_effect=FakeProcess), \
                mock.patch.object(sys, "stdout", output):
            self.assertEqual(server.main(), 0)
        self.assertEqual(listed_labels, ["0", "1", "2", "3", "4", "5"])
        self.assertEqual(len(run_calls), 6)
        by_tags = {tuple(cmd[cmd.index("-tags") + 1].split(",")): cmd for cmd in run_calls}
        self.assertEqual(len(by_tags), len(specs))
        for label, tags in specs:
            command = by_tags[tuple(tags)]
            self.assertIn("-race", command)
            self.assertEqual(command[-1], "./internal/assistant")
            self.assertIn(f"TestGroup{label}" if label != "0" else "TestBase",
                          command[command.index("-run") + 1])
        self.assertIn("phase=run-tests event=start", output.getvalue())

    def test_main_warms_large_rest_lists_before_spawning_workers(self):
        db = "/tmp/db.json"
        rest_pkgs = [f"example/server/internal/pkg{i:02d}" for i in range(server.REST_BATCH_MIN)]
        events = []

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "\n".join(rest_pkgs) + "\n"
            raise AssertionError(f"unexpected capture: {command}")

        def fake_warm(command, **kwargs):
            events.append(("warm", command))
            return 0

        class FakeProcess:
            def __init__(self, command, **kwargs):
                events.append(("run", command))
                self.stdout = io.StringIO("")
                self.returncode = 0

            def poll(self):
                return self.returncode

            def wait(self, timeout=None):
                return self.returncode

        with mock.patch.object(sys, "argv", ["server-shards.py", "other", "--database-file", db]), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server, "run_grouped", side_effect=fake_warm), \
                mock.patch.object(server.subprocess, "Popen", side_effect=FakeProcess), \
                mock.patch.object(sys, "stdout", io.StringIO()):
            self.assertEqual(server.main(), 0)
        self.assertEqual([kind for kind, _ in events], ["warm"] + ["run"] * server.REST_BATCHES)
        prefix = server.server_test_env(db)
        self.assertEqual(events[0][1], [*prefix, "go", "test", "-p", "4", "-list", "^$", *rest_pkgs])

    def test_main_stops_after_a_warm_timeout_instead_of_spawning_workers(self):
        db = "/tmp/db.json"
        rest_pkgs = [f"example/server/internal/pkg{i:02d}" for i in range(server.REST_BATCH_MIN)]
        previous_term = signal.getsignal(signal.SIGTERM)
        previous_int = signal.getsignal(signal.SIGINT)

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "\n".join(rest_pkgs) + "\n"
            raise AssertionError(f"unexpected capture: {command}")

        with mock.patch.object(sys, "argv", ["server-shards.py", "other", "--database-file", db]), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server, "run_grouped", return_value=server.GROUP_TIMEOUT_EXIT), \
                mock.patch.object(server.subprocess, "Popen",
                                  side_effect=AssertionError("no shard worker may start after a warm timeout")), \
                mock.patch.object(sys, "stdout", io.StringIO()):
            self.assertEqual(server.main(), server.GROUP_TIMEOUT_EXIT)
        # The entry wrapper restores the process's previous signal handlers after the in-process test call.
        self.assertEqual(signal.getsignal(signal.SIGTERM), previous_term)
        self.assertEqual(signal.getsignal(signal.SIGINT), previous_int)

    def test_main_warms_only_rest_packages_and_leaves_partitioned_to_listing(self):
        db = "/tmp/db.json"
        # Manager-shard ordinary packages (assistant subpackages are selected into managers but are not partitioned).
        rest_pkgs = [f"example/server/internal/assistant/fleet{i:02d}" for i in range(server.REST_BATCH_MIN)]
        all_pkgs = rest_pkgs + ["example/server/internal/assistant"]
        events = []

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "\n".join(all_pkgs) + "\n"
            events.append(("list", command))
            return "TestOne\nTestTwo\nok  \texample/server/internal/assistant\t0.1s\n"

        def fake_warm(command, **kwargs):
            events.append(("warm", command))
            return 0

        class FakeProcess:
            def __init__(self, command, **kwargs):
                events.append(("run", command))
                self.stdout = io.StringIO("")
                self.returncode = 0

            def poll(self):
                return self.returncode

            def wait(self, timeout=None):
                return self.returncode

        with mock.patch.object(sys, "argv", ["server-shards.py", "managers", "--database-file", db]), \
                mock.patch.dict(os.environ, {"GOFLAGS": ""}), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server, "run_grouped", side_effect=fake_warm), \
                mock.patch.object(server.subprocess, "Popen", side_effect=FakeProcess), \
                mock.patch.object(sys, "stdout", io.StringIO()), \
                mock.patch.object(sys, "stderr", io.StringIO()):
            self.assertEqual(server.main(), 0)
        warm_calls = [cmd for kind, cmd in events if kind == "warm"]
        list_calls = [cmd for kind, cmd in events if kind == "list"]
        run_calls = [cmd for kind, cmd in events if kind == "run"]
        self.assertEqual(len(warm_calls), 1)
        warm_command = warm_calls[0]
        list_index = warm_command.index("-list")
        warm_package_args = warm_command[list_index + 2:]  # skip "-list" and the "^$" selector
        self.assertEqual(warm_package_args, rest_pkgs)
        self.assertNotIn("example/server/internal/assistant", warm_package_args)
        # The assistant giant is listed under its canonical ./internal/... name, once per tag group.
        self.assertEqual(len(list_calls), 6)
        self.assertTrue(all(cmd[-1] == "./internal/assistant" for cmd in list_calls))
        # 4 rest batches plus the two partitions produced from the two listed test names.
        self.assertEqual(len(run_calls), server.REST_BATCHES + 2)
        partition_runs = [cmd for cmd in run_calls if "-run" in cmd]
        self.assertEqual(len(partition_runs), 2)
        self.assertTrue(all(cmd[-1] == "./internal/assistant" for cmd in partition_runs))

    def test_main_listing_timeout_names_the_package_and_prints_its_tail(self):
        db = "/tmp/db.json"
        packages = ["example/server/internal/assistant"]  # only the partitioned package: no warm phase

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "\n".join(packages) + "\n"
            error = subprocess.TimeoutExpired(command, 900)
            error.output = "LISTING_TAIL_MARKER: stuck while compiling internal/assistant\n"
            raise error

        stderr = io.StringIO()
        with mock.patch.object(sys, "argv", ["server-shards.py", "managers", "--database-file", db]), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server.subprocess, "Popen",
                                  side_effect=AssertionError("no shard worker may start after a listing timeout")), \
                mock.patch.object(sys, "stdout", io.StringIO()), \
                mock.patch.object(sys, "stderr", stderr):
            self.assertEqual(server.main(), server.GROUP_TIMEOUT_EXIT)
        text = stderr.getvalue()
        self.assertIn("./internal/assistant", text)
        self.assertIn("LISTING_TAIL_MARKER", text)
        self.assertIn("timed out", text)
        self.assertIn("streamed to the lane log", text)

    def test_race_flag_forwards_cli_race_and_max_procs_caps_concurrency(self):
        import threading

        db = "/tmp/db.json"
        rest_pkgs = [f"example/server/internal/pkg{i:02d}" for i in range(server.REST_BATCH_MIN)]
        all_pkgs = rest_pkgs + ["example/server/internal/db"]
        events = []
        popen_kwargs = []
        guard = threading.Lock()
        running = 0
        peak = 0
        second_started = threading.Event()

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                return "\n".join(all_pkgs) + "\n"
            events.append(("list", command))
            return "\n".join(f"TestDB{i:03d}" for i in range(1200)) + "\nok  \texample/server/internal/db\t0.1s\n"

        def fake_warm(command, **kwargs):
            events.append(("warm", command))
            return 0

        class FakeProcess:
            def __init__(self, command, **kwargs):
                nonlocal running, peak
                with guard:
                    running += 1
                    peak = max(peak, running)
                    self.wait_for_peer = (running == 1 and not second_started.is_set())
                    if running == 2:
                        second_started.set()
                popen_kwargs.append(kwargs)
                events.append(("run", command))
                self.stdout = io.StringIO("")
                self.returncode = 0

            def poll(self):
                return self.returncode

            def wait(self, timeout=None):
                nonlocal running
                if self.wait_for_peer:
                    second_started.wait(timeout=2)
                with guard:
                    running -= 1
                return self.returncode

        with mock.patch.object(sys, "argv", ["server-shards.py", "other", "--database-file", db, "--race", "--max-procs", "2"]), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server.go_partitions, "usable_cpus", return_value=64), \
                mock.patch.object(server, "run_grouped", side_effect=fake_warm), \
                mock.patch.object(server.subprocess, "Popen", side_effect=FakeProcess), \
                mock.patch.object(sys, "stdout", io.StringIO()):
            self.assertEqual(server.main(), 0)
        warm_calls = [cmd for kind, cmd in events if kind == "warm"]
        list_calls = [cmd for kind, cmd in events if kind == "list"]
        run_calls = [cmd for kind, cmd in events if kind == "run"]
        self.assertEqual(len(warm_calls), 1)
        self.assertIn("-race", warm_calls[0])
        self.assertEqual(len(list_calls), 1)
        self.assertIn("-race", list_calls[0])
        # 4 rest batches + ceil(1200/280)=5 db partitions
        self.assertEqual(len(run_calls), server.REST_BATCHES + 5)
        for cmd in run_calls:
            self.assertIn("-race", cmd)
        self.assertLessEqual(peak, 2)
        if server.os.name == "posix":
            self.assertTrue(all(kw.get("start_new_session") is True for kw in popen_kwargs))


class ServerShardVetTests(unittest.TestCase):
    """--vetted (scripts/ci/affected.sh; scripts/ci/server.sh with every lane): the caller's job runs a full go vet over
    the packages, so their go test commands pass -vet=off; --race and PERSONA_GO_TEST_VET keep go test's vet."""

    db = "/tmp/db.json"
    # Enough packages besides the root to be warmed; under internal/assistant/, so that they are the managers shard's.
    rest = [f"example/server/internal/assistant/sub{i:02d}" for i in range(server.REST_BATCH_MIN)]

    def run_shard(self, *flags, env=None):
        """main() over a managers shard of internal/assistant, internal/hub and the packages above: the warm, listing
        and test commands it started, by kind."""
        events = {"warm": [], "list": [], "run": []}

        def fake_capture(command, **kwargs):
            if command[:2] == ["go", "list"]:
                listed = ["example/server/internal/assistant", "example/server/internal/hub", *self.rest]
                return "\n".join(listed) + "\n"
            events["list"].append(command)
            return "TestOne\nTestTwo\nok  \texample/server/internal/assistant\t0.1s\n"

        def fake_warm(command, **kwargs):
            events["warm"].append(command)
            return 0

        class FakeProcess:
            def __init__(self, command, **kwargs):
                events["run"].append(command)
                self.stdout = io.StringIO("")
                self.returncode = 0

            def poll(self):
                return self.returncode

            def wait(self, timeout=None):
                return self.returncode

        with mock.patch.object(sys, "argv", ["server-shards.py", "managers", "--database-file", self.db, *flags]), \
                mock.patch.dict(os.environ, {"GOFLAGS": ""}), \
                mock.patch.object(server, "capture_grouped", side_effect=fake_capture), \
                mock.patch.object(server, "run_grouped", side_effect=fake_warm), \
                mock.patch.object(server.go_partitions, "usable_cpus", return_value=8), \
                mock.patch.object(server.subprocess, "Popen", side_effect=FakeProcess), \
                mock.patch.object(sys, "stdout", io.StringIO()):
            os.environ.pop(server.GO_TEST_VET_ENV, None)  # the switch only as the case sets it
            os.environ.update(env or {})
            self.assertEqual(server.main(), 0)
        # One warm of the other packages, the root's six tag-group listings and the hub's, then the test processes.
        self.assertEqual([len(events["warm"]), len(events["list"])], [1, 7])
        self.assertEqual(events["list"][-1][-1], "./internal/hub")
        self.assertTrue(events["run"])
        return events

    def test_a_vetted_shard_passes_vet_off_to_its_warm_listing_and_test_commands(self):
        events = self.run_shard("--vetted")
        for kind, commands in events.items():
            for command in commands:
                with self.subTest(kind=kind, command=command):
                    self.assertEqual(command.count("-vet=off"), 1)
                    # A go test flag: after "go test", before the first package.
                    packages = [i for i, word in enumerate(command) if word.startswith(("example/", "./internal/"))]
                    self.assertLess(command.index("test"), command.index("-vet=off"))
                    self.assertLess(command.index("-vet=off"), min(packages))
        self.assertTrue([command for command in events["run"] if "-tags" in command])  # the root's tag groups too
        self.assertTrue([command for command in events["run"] if command[-1] == "./internal/hub"])

    def test_go_tests_vet_stays_without_vetted_with_the_switch_or_under_race(self):
        cases = {"no --vetted": ((), {}),
                 "PERSONA_GO_TEST_VET=1": (("--vetted",), {"PERSONA_GO_TEST_VET": "1"}),
                 "PERSONA_GO_TEST_VET=yes": (("--vetted",), {"PERSONA_GO_TEST_VET": "yes"}),
                 "--race": (("--vetted", "--race"), {})}
        for name, (flags, env) in cases.items():
            with self.subTest(name):
                events = self.run_shard(*flags, env=env)
                for commands in events.values():
                    for command in commands:
                        self.assertNotIn("-vet=off", command)

    def test_an_empty_or_zero_switch_leaves_vet_off(self):
        for value in ("", "0"):
            with self.subTest(value=value):
                events = self.run_shard("--vetted", env={"PERSONA_GO_TEST_VET": value})
                self.assertTrue(all("-vet=off" in command for commands in events.values() for command in commands))

    def test_the_command_helpers_add_vet_off_only_when_asked(self):
        self.assertNotIn("-vet=off", server.go_test("managers", self.db))
        self.assertEqual(server.go_test("managers", self.db, vet_off=True)[-1], "-vet=off")
        self.assertEqual(server.go_test("other", self.db, race=True, vet_off=True)[-2:], ["-race", "-vet=off"])
        with mock.patch.dict(os.environ):
            os.environ.pop(server.GO_TEST_VET_ENV, None)
            self.assertTrue(server.go_test_vet_off(True))
            self.assertFalse(server.go_test_vet_off(False))
            self.assertFalse(server.go_test_vet_off(True, race=True))


def output(test, *lines, package="example/server/internal/node"):
    return [{"Action": "output", "Package": package, "Test": test, "Output": line} for line in lines]


def ended(action, test, elapsed=0.01, package="example/server/internal/node"):
    return {"Action": action, "Package": package, "Test": test, "Elapsed": elapsed}


class ServerShardResultsTests(unittest.TestCase):
    def take(self, events):
        results = server.Results()
        printed = "".join(text for text in map(results.take, events) if text is not None)
        return results, printed

    def test_a_failed_subtest_among_passing_tests_is_repeated_with_its_first_lines(self):
        events = [*output("TestA", "=== RUN   TestA\n", "    a_test.go:3: fine\n", "--- PASS: TestA (0.00s)\n"), ended("pass", "TestA"),
                  *output("TestC", "=== RUN   TestC\n", "--- SKIP: TestC (0.00s)\n"), ended("skip", "TestC"),
                  *output("TestB", "=== RUN   TestB\n"),
                  *output("TestB/case", "=== RUN   TestB/case\n", "    b_test.go:12: got 1, want 2\n", "--- FAIL: TestB/case (0.01s)\n"),
                  ended("fail", "TestB/case"), *output("TestB", "--- FAIL: TestB (0.02s)\n"), ended("fail", "TestB", 0.02),
                  *output(None, "FAIL\n", "FAIL\texample/server/internal/node\t1.000s\n"),
                  {"Action": "fail", "Package": "example/server/internal/node", "Elapsed": 1.0}]
        results, printed = self.take(events)
        self.assertEqual(printed, "".join(e["Output"] for e in events if e["Action"] == "output"))  # the stream is unchanged
        # The parent failed only by its subtest, and the package by its tests: neither is repeated.
        self.assertEqual(results.failures(), ["--- FAIL: TestB/case (example/server/internal/node, 0.01s)",
                                              "    b_test.go:12: got 1, want 2"])
        self.assertEqual([test for _, _, test in results.slow], ["TestA", "TestB/case", "TestB"])

    def test_a_package_that_fails_outside_its_tests_shows_its_last_output(self):
        events = [*output("TestFast", "=== RUN   TestFast\n", "--- PASS: TestFast (0.00s)\n"), ended("pass", "TestFast"),
                  *output(None, *["noise %d\n" % i for i in range(30)], "panic: test timed out after 10m0s\n",
                          "\trunning tests:\n", "\t\tTestSlow (10m0s)\n", "FAIL\texample/server/internal/node\t600.100s\n"),
                  {"Action": "fail", "Package": "example/server/internal/node", "Elapsed": 600.1}]
        results, _ = self.take(events)
        self.assertEqual(results.failures(), [
            "--- FAIL: example/server/internal/node (600.10s), outside any test; its last output:",
            "noise 29", "panic: test timed out after 10m0s", "\trunning tests:", "\t\tTestSlow (10m0s)",
            "FAIL\texample/server/internal/node\t600.100s"])
        self.assertLessEqual(len(results.package_output[0, "example/server/internal/node"]), server.Results.PACKAGE_LINES)

    def test_a_timeout_or_panic_names_the_tests_still_running_with_the_panic(self):
        # go test -json files a timeout's panic under the test running then, which never gets an end event of its own.
        events = [*output("TestFast", "=== RUN   TestFast\n", "--- PASS: TestFast (0.00s)\n"), ended("pass", "TestFast"),
                  *output("TestSleepy", "=== RUN   TestSleepy\n", "    s_test.go:4: waiting\n",
                          "panic: test timed out after 3s\n", "\trunning tests:\n", "\t\tTestSleepy (3s)\n", "\n",
                          "goroutine 1 [chan receive]:\n", "testing.(*T).Run(...)\n"),
                  *output(None, "FAIL\texample/server/internal/node\t3.433s\n"),
                  {"Action": "fail", "Package": "example/server/internal/node", "Elapsed": 3.433}]
        results, _ = self.take(events)
        self.assertEqual(results.failures(), [
            "--- FAIL: TestSleepy (example/server/internal/node, did not finish)",
            "panic: test timed out after 3s", "\trunning tests:", "\t\tTestSleepy (3s)", "goroutine 1 [chan receive]:",
            "testing.(*T).Run(...)"])
        self.assertEqual(results.output, {})

    def test_a_package_that_does_not_compile_prints_and_repeats_its_build_errors(self):
        # Go 1.24+ reports compile and vet errors only as build-output events; a shard that dropped them exited in
        # seconds with no error text (internal/node's redeclared test fake, #12890).
        build = "example/server/internal/node [example/server/internal/node.test]"
        events = [{"Action": "build-output", "ImportPath": build, "Output": "# " + build + "\n"},
                  {"Action": "build-output", "ImportPath": build,
                   "Output": "internal/node/a_test.go:24:6: fakeDirEntry redeclared in this block\n"},
                  {"Action": "build-fail", "ImportPath": build},
                  {"Action": "start", "Package": "example/server/internal/node"},
                  *output(None, "FAIL\texample/server/internal/node [build failed]\n"),
                  {"Action": "fail", "Package": "example/server/internal/node", "Elapsed": 0, "FailedBuild": build}]
        results, printed = self.take(events)
        self.assertIn("fakeDirEntry redeclared in this block", printed)
        self.assertEqual(results.failures(), [
            "--- FAIL: example/server/internal/node (0.00s), outside any test; its last output:",
            "# " + build, "internal/node/a_test.go:24:6: fakeDirEntry redeclared in this block",
            "FAIL\texample/server/internal/node [build failed]"])
        self.assertEqual(results.build_output, {})

    def test_one_partition_ending_leaves_the_tests_another_is_running(self):
        # The node shard runs internal/node in several processes: the first to fail ends only its own tests.
        results = server.Results()
        for process, event in [(1, output("TestElsewhere", "=== RUN   TestElsewhere\n")[0]),
                               *[(0, e) for e in output("TestBroken", "=== RUN   TestBroken\n", "    d_test.go:2: no\n")],
                               (0, ended("fail", "TestBroken")),
                               (0, {"Action": "fail", "Package": "example/server/internal/node", "Elapsed": 1.0}),
                               (1, ended("pass", "TestElsewhere"))]:
            results.take(event, process)
        self.assertEqual(results.failures(), ["--- FAIL: TestBroken (example/server/internal/node, 0.01s)", "    d_test.go:2: no"])
        self.assertEqual(results.output, {})

    def test_failures_are_bounded_in_number_lines_and_width(self):
        events = []
        for i in range(7):
            name = "TestFail%d" % i
            events += [*output(name, "=== RUN   %s\n" % name, *["    x_test.go:%d: line %d\n" % (i, j) for j in range(8)],
                              "    x_test.go:99: " + "y" * 500 + "\n"),
                       ended("fail", name)]
        results, _ = self.take(events)
        summary = results.failures(lines=9)
        self.assertEqual(summary[0], "--- FAIL: TestFail0 (example/server/internal/node, 0.01s)")
        self.assertEqual(len(summary), 5 * 10 + 1)
        self.assertEqual(summary[-1], "... and 2 more failed")
        self.assertEqual(len(summary[9]), 300)
        self.assertEqual(len(results.failures()), 5 * 6 + 1)

    def test_the_report_ends_with_the_failures_where_a_head_and_tail_excerpt_keeps_them(self):
        events = [*output("TestSlow", "=== RUN   TestSlow\n"), ended("pass", "TestSlow", 9.5),
                  *output("TestBroken", "=== RUN   TestBroken\n", "    c_test.go:7: profile retained? no\n"),
                  ended("fail", "TestBroken", 0.2)]
        results, _ = self.take(events)
        report = results.report("node", 1, 2, 1)
        self.assertEqual(report[:3], ["Server shard node: 1 packages in 2 go test processes; exit 1",
                                      "Slowest test events (parent/subtest durations may overlap):",
                                      "SLOW 9.500s example/server/internal/node TestSlow"])
        self.assertEqual(report[-3:], ["Failed tests (repeated from above with their first lines):",
                                       "--- FAIL: TestBroken (example/server/internal/node, 0.20s)",
                                       "    c_test.go:7: profile retained? no"])
        passing, _ = self.take(events[:2])
        self.assertFalse(any(line.startswith("Failed tests") for line in passing.report("node", 1, 2, 0)))


class ShardTests(unittest.TestCase):
    def test_tagged_assistant_test_files_declare_no_init_or_test_main(self):
        problems = tagged_assistant_files_with_init_or_test_main()
        self.assertEqual(problems, [], "shard-tagged files cannot carry per-binary setup that other groups miss")

    def test_the_init_test_main_guard_recognizes_only_tagged_top_level_functions(self):
        tagged = "//go:build !assistant_shard || assistant_todo\n\npackage assistant\n\n%s"
        combined = "//go:build unix && (!assistant_shard || assistant_todo)\n\npackage assistant\n\n%s"
        self.assertEqual(forbidden_init_or_test_main(tagged % "func init() {}\n"), "init")
        self.assertEqual(forbidden_init_or_test_main(tagged % "func TestMain(m *testing.M) {}\n"), "TestMain")
        self.assertEqual(forbidden_init_or_test_main(combined % "func TestMain(m *testing.M) {}\n"), "TestMain")
        self.assertIsNone(forbidden_init_or_test_main(tagged % "func (e *env) init() {}\n"))
        self.assertIsNone(forbidden_init_or_test_main("package assistant\n\nfunc init() {}\n"))
        self.assertIsNone(forbidden_init_or_test_main("//go:build !assistant_shard || assistant_todo\n\n"
                                                      "package assistant\n\n// func init() {} in a comment\n"))

    def test_every_server_package_is_selected_once(self):
        packages = ["example/server/internal/" + name for name in
                    ("node", "hub", "voice", "assistant", "devices", "extmgr", "newpackage", "nodecmd", "hubedge")]
        packages += ["example/server/internal/node/newpackage", "example/server/internal/assistant/newpackage", "example/server/cmd/personad"]
        selected = [package for shard in server.SHARDS for package in server.select_packages(packages, shard)]
        self.assertCountEqual(selected, packages)
        self.assertEqual(len(selected), len(set(selected)))
        self.assertEqual(server.select_packages(packages, "node"), [packages[0], packages[-3]])
        self.assertIn("example/server/internal/hubedge", server.select_packages(packages, "other"))
        self.assertIn("example/server/internal/modules/voice", server.select_packages(packages + ["example/server/internal/modules/voice"], "managers"))
        with self.assertRaises(ValueError):
            server.select_packages(packages, "typo")

    def test_python_shards_cover_current_and_new_suites_once(self):
        suites = list(ROOT.joinpath("scripts").rglob("test_*.py"))
        suites = [suite for suite in suites if "node_modules" not in suite.parts]
        suites.append(ROOT / "scripts/test/test_new_suite.py")
        for count in (1, 2, 3):
            selected = [suite for index in range(count) for suite in python.select_suites(suites, index, count)]
            self.assertCountEqual(selected, suites)
            self.assertEqual(len(selected), len(set(selected)))
        for index, count in ((-1, 2), (2, 2), (0, 0)):
            with self.assertRaises(ValueError):
                python.select_suites(suites, index, count)

    def test_only_unittest_suites_run(self):
        # Verification scripts named test_*.py take arguments and have no tests: unittest exits 5 on them from Python 3.12.
        found = [suite for suite in ROOT.joinpath("scripts").rglob("test_*.py") if "node_modules" not in suite.parts]
        skipped = {suite.relative_to(ROOT).as_posix() for suite in found if not python.is_suite(suite)}
        self.assertTrue({"scripts/test/test_rolling_compatibility.py", "scripts/test/test_source_development_resources.py"} <= skipped)
        self.assertTrue(python.is_suite(Path(__file__)))
        self.assertTrue(python.is_suite(ROOT / "scripts/test/test_doc_paths.py"))

    def test_source_server_shard_installs_the_pinned_bundler(self):
        workflow = (ROOT / ".github/workflows/server-test.yml").read_text()
        setup = """      - uses: oven-sh/setup-bun@v2
        if: matrix.shard == 'other' || matrix.shard == 'core-other'
        with:
          bun-version: '1.4.2'
"""
        self.assertIn(setup, workflow)
        self.assertLess(workflow.index(setup), workflow.index("      - name: Server checks"))
        workflow = (ROOT / ".github/workflows/runtimes-test.yml").read_text()
        setup = """      - uses: oven-sh/setup-bun@v2
        with:
          bun-version: '1.4.2'
"""
        self.assertIn(setup, workflow)
        self.assertLess(workflow.index(setup), workflow.index("      - name: Runtime and SDK checks"))
        source_packages = ["example/server/internal/extension/denohost", "example/server/internal/extmgr"]
        self.assertEqual(server.select_packages(source_packages, "other"), source_packages)

    def test_server_workflow_covers_build_and_every_test_shard(self):
        workflow = (ROOT / ".github/workflows/server-test.yml").read_text()
        self.assertIn("shard: [node, managers, other, build, core-node, core-managers, core-other]", workflow)
        self.assertIn("fail-fast: false", workflow)
        self.assertIn('scripts/ci/server.sh "$CI_SERVER_SHARD"', workflow)
        script = (ROOT / "scripts/ci/server.sh").read_text()
        for label in ("Go formatting", "Server vet", "Server build", "Windows node build and vet", "Go SDK tests",
                      "Server programs with build-tags.txt", "Tunnel tests with build-tags.txt", "Core-only hub smoke",
                      "Core-only install from packages", "Builds without each module", "Server $shard tests with Postgres, core only"):
            self.assertIn(label, script)
        self.assertIn('lane="${1:-all}"', script)

    def test_managers_outer_budget_lets_the_inner_go_timeout_report(self):
        script = (ROOT / "scripts/ci/server.sh").read_text()
        self.assertIn("shard_budget=600", script)
        self.assertIn('if [ "$shard" = managers ]; then shard_budget=3300; fi', script)
        self.assertIn('ci_run "Server $shard tests with Postgres" "$shard_budget"', script)
        self.assertIn('GOFLAGS="$GOFLAGS -tags=persona_core_only" ci_run "Server $shard tests with Postgres, core only" "$shard_budget"', script)
        workflow = (ROOT / ".github/workflows/server-test.yml").read_text()
        # The hosted job limit: 60 minutes for managers and core-managers, 20 for the other shards (#28119).
        self.assertIn("timeout-minutes: ${{ (matrix.shard == 'managers' || matrix.shard == 'core-managers') && 60 || 20 }}", workflow)
        # The inner Go timeout, test selection and assertions stay unchanged: a genuinely stuck test still gets 10m.
        shards = (ROOT / "scripts/ci/server-shards.py").read_text()
        self.assertIn('"--", "go", "test", "-json", "-p", str(workers), "-count=1", "-timeout=10m"]', shards)
        # The managers outer bound (3300s) stays above the inner per-process 10m Go timeout (600s) and inside the
        # hosted 60-minute job limit (#28119).
        self.assertGreater(3300, 600)
        self.assertLess(3300, 60 * 60)

    def test_warm_and_listing_defaults_are_raised_and_env_overridable(self):
        self.assertEqual(server.DEFAULT_WARM_TIMEOUT_SECONDS, 1200)
        self.assertEqual(server.DEFAULT_LISTING_TIMEOUT_SECONDS, 900)
        self.assertEqual(server.WARM_TIMEOUT_SECONDS, 1200)
        self.assertEqual(server.LISTING_TIMEOUT_SECONDS, 900)
        with mock.patch.dict(os.environ):
            os.environ.pop(server.WARM_TIMEOUT_ENV, None)
            os.environ.pop(server.LISTING_TIMEOUT_ENV, None)
            self.assertEqual(server.warm_timeout_seconds(), 1200)
            self.assertEqual(server.listing_timeout_seconds(), 900)
        with mock.patch.dict(os.environ, {server.WARM_TIMEOUT_ENV: "42",
                                          server.LISTING_TIMEOUT_ENV: "77"}):
            self.assertEqual(server.warm_timeout_seconds(), 42)
            self.assertEqual(server.listing_timeout_seconds(), 77)
        for bad in ("0", "-5", "abc", "12.5"):
            with self.subTest(bad=bad), mock.patch.dict(os.environ, {server.WARM_TIMEOUT_ENV: bad}):
                with self.assertRaises(ValueError):
                    server.warm_timeout_seconds()
            with self.subTest(bad=bad), mock.patch.dict(os.environ, {server.LISTING_TIMEOUT_ENV: bad}):
                with self.assertRaises(ValueError):
                    server.listing_timeout_seconds()
        # A blank/whitespace-only override is treated as unset and keeps the default.
        with mock.patch.dict(os.environ, {server.WARM_TIMEOUT_ENV: "   "}):
            self.assertEqual(server.warm_timeout_seconds(), 1200)

    def test_list_patterns_and_warm_packages_resolve_the_env_timeout_per_call(self):
        db = "/tmp/db.json"
        listing = "TestA\nok  \texample/server/internal/assistant\t0.1s\n"
        with mock.patch.dict(os.environ, {server.LISTING_TIMEOUT_ENV: "333"}), \
                mock.patch.object(server, "capture_grouped", return_value=listing) as captured:
            server.list_patterns("./internal/assistant", db)
        self.assertEqual(captured.call_args.kwargs["timeout"], 333)

        with mock.patch.dict(os.environ, {server.WARM_TIMEOUT_ENV: "222"}), \
                mock.patch.object(server, "run_grouped", return_value=0) as run_grouped:
            self.assertEqual(server.warm_packages(["example/server/internal/pkg"], "other", db), 0)
        self.assertEqual(run_grouped.call_args.kwargs["timeout"], 222)
        # An explicit timeout still wins over the environment.
        with mock.patch.dict(os.environ, {server.WARM_TIMEOUT_ENV: "222"}), \
                mock.patch.object(server, "run_grouped", return_value=0) as run_grouped:
            server.warm_packages(["example/server/internal/pkg"], "other", db, timeout=9.0)
        self.assertEqual(run_grouped.call_args.kwargs["timeout"], 9.0)

    def test_diagnostic_tail_keeps_last_lines_and_redacts_paths_and_secrets(self):
        text = "\n".join([f"compile progress line {i} /home/user/checkout/server/pkg{i}" for i in range(100)])
        tail = server.diagnostic_tail(text, max_lines=10, max_chars=4000)
        self.assertIn("compile progress line 99", tail)
        self.assertIn("compile progress line 90", tail)
        self.assertNotIn("compile progress line 0", tail)
        self.assertNotIn("/home/user", tail)
        self.assertIn("/home/<user>", tail)
        secret = server.diagnostic_tail("token=abc123secret-value\npassword: hunter2\nnormal line", max_lines=10)
        self.assertNotIn("abc123secret-value", secret)
        self.assertNotIn("hunter2", secret)
        self.assertIn("<redacted>", secret)
        self.assertIn("normal line", secret)
        # The character cap bounds a very long last line block.
        bounded = server.diagnostic_tail("x" * 10000, max_lines=40, max_chars=500)
        self.assertLessEqual(len(bounded), 500 + len("…[earlier output truncated]…\n"))

    def test_server_go_cache_is_saved_only_by_main_dispatches(self):
        # actions/cache saves on every ref; branch entries pushed main's out of the 10 GB repository cache.
        # One save per cache key, each job under its own key (#28091: the compile-only job saves server-go-build-v1-…,
        # the test shards server-go-v1-…), so two jobs never write one key and crowd the other out.
        workflow = (ROOT / ".github/workflows/server-test.yml").read_text()
        self.assertNotIn("actions/cache@", workflow)
        jobs = workflow.split("\njobs:\n", 1)[1].split("\n  build:\n")
        keys = []
        for job in jobs:
            self.assertEqual(job.count("actions/cache/save@v4"), 1)
            save = job.split("- name: Save shard Go caches", 1)[1]
            self.assertIn("if: success() && github.event_name == 'workflow_dispatch' && github.ref == 'refs/heads/main'", save)
            self.assertIn("key: ${{ steps.go-cache.outputs.cache-primary-key }}", save)
            restore = job.split("- name: Restore shard Go caches", 1)[1].split("- name: Save shard Go caches", 1)[0]
            keys.append(restore.split("          key: ", 1)[1].split("-${{", 1)[0])
        self.assertEqual(workflow.count("actions/cache/save@v4"), len(jobs))
        self.assertEqual(len(set(keys)), len(keys), keys)


# Synthetic go -> compile process tree for the group-reaping tests. The driver stands in for the `go test` wrapper
# child: it records its own pid/pgid and spawns a `python3 -c` grandchild standing in for the compile worker, which
# writes its pid/pgid and a ready marker, then sleeps in short increments so signals are handled promptly. Nothing
# here touches the real Go toolchain.
SYNTH_GRANDCHILD_CODE = """\
import json, os, time
marker = os.environ["REAP_TEST_MARKER_DIR"]
with open(os.path.join(marker, "grandchild.json"), "w") as handle:
    json.dump({"pid": os.getpid(), "pgid": os.getpgid(os.getpid())}, handle)
with open(os.path.join(marker, "grandchild-ready"), "w") as handle:
    handle.write("ready")
deadline = time.monotonic() + 120
while time.monotonic() < deadline:
    time.sleep(0.05)
"""

# Late-orphan regression variant: the grandchild installs SIG_IGN for SIGTERM before signalling ready, so it
# outlives the direct driver (which keeps the default SIGTERM disposition and dies at once). The reaper must keep
# polling the whole group, escalate to SIGKILL after the grace and confirm the group is empty.
SYNTH_GRANDCHILD_IGNORE_TERM_CODE = """\
import json, os, signal, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
marker = os.environ["REAP_TEST_MARKER_DIR"]
with open(os.path.join(marker, "grandchild.json"), "w") as handle:
    json.dump({"pid": os.getpid(), "pgid": os.getpgid(os.getpid())}, handle)
with open(os.path.join(marker, "grandchild-ready"), "w") as handle:
    handle.write("ready")
deadline = time.monotonic() + 120
while time.monotonic() < deadline:
    time.sleep(0.05)
"""

SYNTH_DRIVER_SOURCE = """\
import json, os, signal, subprocess, sys
marker = os.environ["REAP_TEST_MARKER_DIR"]
os.makedirs(marker, exist_ok=True)
if os.environ.get("REAP_TEST_IGNORE_TERM") == "1":
    # The whole tree ignores SIGTERM (the grandchild inherits the ignored disposition across exec), forcing SIGKILL.
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
with open(os.path.join(marker, "tree.json"), "w") as handle:
    json.dump({"driver_pid": os.getpid(), "driver_pgid": os.getpgid(os.getpid()),
               "home": os.environ.get("HOME")}, handle)
child = subprocess.Popen([sys.executable, "-c", os.environ["REAP_TEST_GRANDCHILD_CODE"]])
with open(os.path.join(marker, "grandchild.pid"), "w") as handle:
    handle.write(str(child.pid))
try:
    child.wait()
except BaseException:
    pass
"""

# A warm-command stand-in that prints distinctive (and path-bearing) progress lines before sleeping, so the timeout
# diagnostic path can be asserted end to end: the captured tail is printed redacted and bounded to the shard stderr.
WARM_TAIL_DRIVER_SOURCE = """\
import sys, time
for i in range(6):
    print(f"warm compile marker {i} /home/user/build/pkg{i}.go", flush=True)
print("warm stderr marker", file=sys.stderr, flush=True)
time.sleep(30)
"""


def wait_for_file(path, timeout=10.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if path.exists():
            return True
        time.sleep(0.02)
    return False


def pid_is_gone(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    except PermissionError:
        return False
    return False


def wait_pid_gone(pid, timeout=10.0):
    """Wait until a pid no longer exists (a reaped zombie counts as gone once init reparents/reaps it)."""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if pid_is_gone(pid):
            return True
        time.sleep(0.05)
    return False


def write_synth_tree(root, grandchild_code=SYNTH_GRANDCHILD_CODE):
    """Write the synthetic driver under root and return (driver path, marker dir, base env for the tree)."""
    root = Path(root)
    marker = root / "markers"
    marker.mkdir(parents=True, exist_ok=True)
    driver = root / "tree_driver.py"
    driver.write_text(SYNTH_DRIVER_SOURCE)
    env = dict(os.environ, REAP_TEST_MARKER_DIR=str(marker), REAP_TEST_GRANDCHILD_CODE=grandchild_code)
    return driver, marker, env


def synth_tree_pids(marker):
    tree = json.loads((marker / "tree.json").read_text())
    grandchild = json.loads((marker / "grandchild.json").read_text())
    return tree["driver_pid"], tree["driver_pgid"], grandchild["pid"], grandchild["pgid"]


class ServerProcessGroupReapTests(unittest.TestCase):
    def test_group_runners_unregister_processes_on_normal_completion(self):
        # Finding 3: a process that exits normally must still leave ACTIVE_GROUPS (the finally reap/discard path).
        before = set(server.ACTIVE_GROUPS)
        self.assertEqual(server.run_grouped([sys.executable, "-c", "import sys; sys.exit(0)"], timeout=10), 0)
        captured = server.capture_grouped([sys.executable, "-c", "print('synthetic-ok')"], timeout=10)
        self.assertEqual(captured.strip(), "synthetic-ok")
        self.assertEqual(set(server.ACTIVE_GROUPS) - before, set())

    def test_reap_group_kills_a_grandchild_that_outlives_the_terminated_direct_child(self):
        # Finding 1 regression: the direct driver dies on SIGTERM at once (default disposition) while the
        # grandchild ignores SIGTERM. reap_group must keep polling the whole group, escalate to SIGKILL after the
        # grace and confirm the group is empty instead of returning when the direct child is reaped.
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-late-orphan-") as directory:
            driver, marker, env = write_synth_tree(directory, grandchild_code=SYNTH_GRANDCHILD_IGNORE_TERM_CODE)
            process = server.spawn_group([sys.executable, str(driver)], cwd=directory, env=env,
                                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                self.assertTrue(wait_for_file(marker / "grandchild-ready", timeout=15))
                driver_pid, driver_pgid, child_pid, child_pgid = synth_tree_pids(marker)
                self.assertEqual(driver_pgid, driver_pid)
                self.assertEqual(child_pgid, driver_pid)
                exit_code = server.reap_group(process, grace=0.6)
                self.assertEqual(exit_code, -signal.SIGTERM)  # the direct driver was terminated by SIGTERM
                self.assertTrue(wait_pid_gone(driver_pid))
                self.assertTrue(wait_pid_gone(child_pid),
                                "the SIGTERM-ignoring grandchild must be SIGKILLed with the whole group")
                self.assertFalse(server.group_has_members(driver_pgid))
                self.assertNotIn(process, server.ACTIVE_GROUPS)
            finally:
                if process.poll() is None:
                    server.reap_group(process)

    def test_signal_context_reap_does_not_block_on_a_held_registry_lock(self):
        # Finding 2 regression: simulate the signal handler interrupting the main thread while it owns the plain,
        # non-reentrant ACTIVE_GROUPS_LOCK. The signal-context snapshot and discard must use non-blocking lock
        # attempts (or an unlocked copy) and still reap every group instead of deadlocking.
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-signal-lock-") as directory:
            driver, marker, env = write_synth_tree(directory)
            process = server.spawn_group([sys.executable, str(driver)], cwd=directory, env=env,
                                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                self.assertTrue(wait_for_file(marker / "grandchild-ready", timeout=15))
                server.ACTIVE_GROUPS_LOCK.acquire()  # the interrupted critical section's lock, owned by this thread
                try:
                    server.reap_all_active_groups(signal_context=True)
                finally:
                    server.ACTIVE_GROUPS_LOCK.release()
                driver_pid, _driver_pgid, child_pid, _child_pgid = synth_tree_pids(marker)
                self.assertTrue(wait_pid_gone(driver_pid))
                self.assertTrue(wait_pid_gone(child_pid))
                self.assertNotIn(process, server.ACTIVE_GROUPS)
            finally:
                if process.poll() is None:
                    server.reap_group(process)

    def test_reap_all_active_groups_collects_a_registered_tree(self):
        # The top-level signal handler reaps every spawn_group-tracked group, including a tree still running when
        # the shard itself is signaled by an outer lane timeout.
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-reap-all-") as directory:
            driver, marker, env = write_synth_tree(directory)
            process = server.spawn_group([sys.executable, str(driver)], cwd=directory, env=env,
                                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                self.assertIn(process, server.ACTIVE_GROUPS)
                self.assertTrue(wait_for_file(marker / "grandchild-ready"))
                server.reap_all_active_groups()
                driver_pid, _driver_pgid, child_pid, _child_pgid = synth_tree_pids(marker)
                self.assertTrue(wait_pid_gone(driver_pid))
                self.assertTrue(wait_pid_gone(child_pid))
                self.assertNotIn(process, server.ACTIVE_GROUPS)
            finally:
                if process.poll() is None:
                    server.reap_group(process)

    def test_run_grouped_timeout_reaps_the_driver_and_its_grandchild(self):
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-group-reap-") as directory:
            driver, marker, env = write_synth_tree(directory)
            code = server.run_grouped([sys.executable, str(driver)], label="synthetic warm",
                                      timeout=2.0, cwd=directory, env=env)
            self.assertEqual(code, server.GROUP_TIMEOUT_EXIT)
            self.assertTrue(wait_for_file(marker / "grandchild-ready"))
            driver_pid, driver_pgid, child_pid, child_pgid = synth_tree_pids(marker)
            # start_new_session made the driver a group leader; the grandchild stays in that group.
            self.assertEqual(driver_pgid, driver_pid)
            self.assertEqual(child_pgid, driver_pid)
            self.assertTrue(wait_pid_gone(driver_pid), "timed-out driver survived")
            self.assertTrue(wait_pid_gone(child_pid), "grandchild compile stand-in survived as an orphan")

    def test_reap_group_uses_sigkill_after_the_term_grace_when_signals_are_ignored(self):
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-group-kill-") as directory:
            driver, marker, env = write_synth_tree(directory)
            env["REAP_TEST_IGNORE_TERM"] = "1"
            code = server.run_grouped([sys.executable, str(driver)], label="synthetic unkillable tree",
                                      timeout=1.0, grace=0.5, cwd=directory, env=env)
            self.assertEqual(code, server.GROUP_TIMEOUT_EXIT)
            self.assertTrue(wait_for_file(marker / "grandchild-ready"))
            driver_pid, _, child_pid, _ = synth_tree_pids(marker)
            self.assertTrue(wait_pid_gone(driver_pid))
            self.assertTrue(wait_pid_gone(child_pid))

    def test_warm_packages_timeout_reaps_the_full_synthetic_tree_and_returns_124(self):
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-warm-reap-") as directory:
            driver, marker, env = write_synth_tree(directory)
            # warm_packages builds its command through server_test_env(); substitute the synthetic driver as that prefix.
            with mock.patch.object(server, "server_test_env", return_value=[sys.executable, str(driver)]), \
                    mock.patch.dict(os.environ, {key: value for key, value in env.items()
                                                 if key.startswith("REAP_TEST_")}):
                code = server.warm_packages(["example/server/internal/pkg"], "other", "/tmp/db.json", timeout=2.0)
            self.assertEqual(code, server.GROUP_TIMEOUT_EXIT)
            self.assertTrue(wait_for_file(marker / "grandchild-ready"))
            driver_pid, driver_pgid, child_pid, child_pgid = synth_tree_pids(marker)
            self.assertEqual(driver_pgid, driver_pid)
            self.assertEqual(child_pgid, driver_pid)
            self.assertTrue(wait_pid_gone(driver_pid))
            self.assertTrue(wait_pid_gone(child_pid))

    def test_warm_packages_timeout_prints_a_redacted_bounded_tail(self):
        if server.os.name != "posix":
            self.skipTest("process-group behavior is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-warm-tail-") as directory:
            driver = Path(directory) / "warm_tail_driver.py"
            driver.write_text(WARM_TAIL_DRIVER_SOURCE)
            stderr = io.StringIO()
            with mock.patch.object(server, "server_test_env", return_value=[sys.executable, str(driver)]), \
                    mock.patch.object(sys, "stderr", stderr):
                code = server.warm_packages(["example/server/internal/pkg"], "other", "/tmp/db.json", timeout=1.0)
            self.assertEqual(code, server.GROUP_TIMEOUT_EXIT)
            text = stderr.getvalue()
            self.assertIn("warm compile marker 5", text)
            self.assertIn("warm stderr marker", text)
            self.assertIn("redacted, bounded", text)
            self.assertNotIn("/home/user", text)
            self.assertIn("/home/<user>", text)

    def test_run_commands_reaps_a_worker_group_when_result_handling_raises(self):
        if server.os.name != "posix":
            self.skipTest("process-group reaping is POSIX-only")
        with tempfile.TemporaryDirectory(prefix="shard-run-reap-") as directory:
            marker_pid = Path(directory) / "worker.pid"
            code = (
                "import os, time\n"
                f"open({str(marker_pid)!r}, 'w').write(str(os.getpid()))\n"
                "print('{\"Action\": \"output\", \"Package\": \"example/x\"}', flush=True)\n"
                "time.sleep(60)\n"
            )
            results = mock.Mock()
            results.take.side_effect = RuntimeError("synthetic result-handling failure")
            with self.assertRaises(RuntimeError):
                server.run_commands([[sys.executable, "-c", code]], results)
            self.assertTrue(wait_for_file(marker_pid))
            worker_pid = int(marker_pid.read_text())
            self.assertTrue(wait_pid_gone(worker_pid), "a worker left alive after run_commands failed")


class ServerShardPanicContinuationTests(unittest.TestCase):
    """Scheduled server shards continue running remaining tests after any panic, for partitioned and rest packages."""

    def _fake_process(self, lines, code):
        class FakeProc:
            def __init__(self):
                self.stdout = io.StringIO("".join(line + "\n" for line in lines))
                self.returncode = None

            def wait(self, timeout=None):
                self.returncode = code
                return code

            def poll(self):
                return self.returncode

        return FakeProc()

    def test_partitioned_goroutine_panic_reruns_remaining_tests_and_keeps_failure(self):
        spawned = []
        first_events = [
            '{"Action":"run","Package":"example/server/internal/assistant","Test":"TestA"}',
            '{"Action":"pass","Package":"example/server/internal/assistant","Test":"TestA","Elapsed":0.1}',
            '{"Action":"run","Package":"example/server/internal/assistant","Test":"TestB"}',
            '{"Action":"pass","Package":"example/server/internal/assistant","Test":"TestB","Elapsed":0.1}',
            '{"Action":"output","Package":"example/server/internal/assistant","Output":"panic: Fail in goroutine after TestB has completed\\n"}',
            '{"Action":"fail","Package":"example/server/internal/assistant","Elapsed":0.2}',
        ]
        second_events = [
            '{"Action":"run","Package":"example/server/internal/assistant","Test":"TestC"}',
            '{"Action":"pass","Package":"example/server/internal/assistant","Test":"TestC","Elapsed":0.1}',
            '{"Action":"run","Package":"example/server/internal/assistant","Test":"TestD"}',
            '{"Action":"fail","Package":"example/server/internal/assistant","Test":"TestD","Elapsed":0.1}',
            '{"Action":"fail","Package":"example/server/internal/assistant","Elapsed":0.2}',
        ]

        def fake_spawn(command, **kwargs):
            spawned.append(command)
            return self._fake_process(first_events if len(spawned) == 1 else second_events, 1)

        cmd = ["python3", "server_test_env.py", "--", "go", "test", "-json", "-p", "3", "-count=1",
               "-tags", "assistant_shard,assistant_inbox", "-run", "^(TestA|TestB|TestC|TestD)$", "./internal/assistant"]
        results = server.Results()
        with mock.patch.object(server, "spawn_group", side_effect=fake_spawn), \
                mock.patch.object(server, "reap_group"), \
                mock.patch("sys.stdout", new_callable=io.StringIO) as out:
            status = server.run_commands([cmd], results)
        self.assertEqual(status, 1)
        self.assertEqual(len(spawned), 2)
        self.assertEqual(spawned[1], [
            "python3", "server_test_env.py", "--", "go", "test", "-json", "-p", "3", "-count=1",
            "-tags", "assistant_shard,assistant_inbox", "-run", "^(TestC|TestD)$",
            "example/server/internal/assistant",
        ])
        self.assertIn("running their 2 test(s) that never ran", out.getvalue())
        self.assertTrue(any(test == "TestD" for _, test, _, _ in results.failed))

    def test_rest_batch_package_panic_lists_and_reruns_only_panicked_package(self):
        spawned = []
        first_events = [
            '{"Action":"run","Package":"example/server/internal/kb","Test":"TestOne"}',
            '{"Action":"pass","Package":"example/server/internal/kb","Test":"TestOne","Elapsed":0.1}',
            '{"Action":"run","Package":"example/server/internal/kb","Test":"TestTwo"}',
            '{"Action":"output","Package":"example/server/internal/kb","Test":"TestTwo","Output":"panic: runtime error: nil pointer\\n"}',
            '{"Action":"fail","Package":"example/server/internal/kb","Elapsed":0.2}',
            '{"Action":"run","Package":"example/server/internal/quota","Test":"TestQuota"}',
            '{"Action":"pass","Package":"example/server/internal/quota","Test":"TestQuota","Elapsed":0.1}',
            '{"Action":"pass","Package":"example/server/internal/quota","Elapsed":0.1}',
        ]
        second_events = [
            '{"Action":"run","Package":"example/server/internal/kb","Test":"TestThree"}',
            '{"Action":"pass","Package":"example/server/internal/kb","Test":"TestThree","Elapsed":0.1}',
            '{"Action":"pass","Package":"example/server/internal/kb","Elapsed":0.1}',
        ]

        def fake_spawn(command, **kwargs):
            spawned.append(command)
            return self._fake_process(first_events if len(spawned) == 1 else second_events, 1 if len(spawned) == 1 else 0)

        batch = ["python3", "server_test_env.py", "--", "go", "test", "-json", "-p", "4", "-count=1",
                 "example/server/internal/kb", "example/server/internal/quota"]
        lister = mock.Mock(return_value=["TestOne", "TestTwo", "TestThree"])
        results = server.Results()
        with mock.patch.object(server, "spawn_group", side_effect=fake_spawn), \
                mock.patch.object(server, "reap_group"), \
                mock.patch("sys.stdout", new_callable=io.StringIO):
            status = server.run_commands([batch], results, list_tests=lister)
        self.assertEqual(status, 1)
        lister.assert_called_once_with(batch, "example/server/internal/kb")
        self.assertEqual(len(spawned), 2)
        self.assertEqual(spawned[1], [
            "python3", "server_test_env.py", "--", "go", "test", "-json", "-p", "4", "-count=1",
            "-run", "^(TestThree)$", "example/server/internal/kb",
        ])

    def test_build_failure_does_not_trigger_panic_follow_up(self):
        spawned = []
        events = [
            '{"Action":"build-output","ImportPath":"example/server/internal/kb","Output":"compile error\\n"}',
            '{"Action":"fail","Package":"example/server/internal/kb","FailedBuild":"example/server/internal/kb","Elapsed":0.1}',
        ]

        def fake_spawn(command, **kwargs):
            spawned.append(command)
            return self._fake_process(events, 1)

        batch = ["python3", "server_test_env.py", "--", "go", "test", "-json", "-count=1", "example/server/internal/kb"]
        lister = mock.Mock(return_value=["TestOne"])
        results = server.Results()
        with mock.patch.object(server, "spawn_group", side_effect=fake_spawn), \
                mock.patch.object(server, "reap_group"), \
                mock.patch("sys.stdout", new_callable=io.StringIO):
            status = server.run_commands([batch], results, list_tests=lister)
        self.assertEqual(status, 1)
        self.assertEqual(len(spawned), 1)
        lister.assert_not_called()

    def test_panic_follow_ups_stop_at_round_cap(self):
        spawned = []
        names = ["TestA", "TestB", "TestC", "TestD", "TestE", "TestF"]

        def fake_spawn(command, **kwargs):
            spawned.append(command)
            parts = server._split_go_test_command(command)
            cur = server._exact_list_tests(parts[2])
            events = [
                f'{{"Action":"run","Package":"example/p","Test":"{cur[0]}"}}',
                f'{{"Action":"output","Package":"example/p","Test":"{cur[0]}","Output":"panic: boom\\n"}}',
                '{"Action":"fail","Package":"example/p","Elapsed":0.1}',
            ]
            return self._fake_process(events, 1)

        cmd = ["python3", "server_test_env.py", "--", "go", "test", "-json", "-run",
               "^(" + "|".join(names) + ")$", "example/p"]
        results = server.Results()
        with mock.patch.object(server, "spawn_group", side_effect=fake_spawn), \
                mock.patch.object(server, "reap_group"), \
                mock.patch("sys.stdout", new_callable=io.StringIO):
            status = server.run_commands([cmd], results)
        self.assertEqual(status, 1)
        self.assertEqual(len(spawned), 1 + server.PANIC_FOLLOW_UPS)
        last_names = server._exact_list_tests(server._split_go_test_command(spawned[-1])[2])
        self.assertEqual(last_names, names[server.PANIC_FOLLOW_UPS:])


if __name__ == "__main__":
    unittest.main()
