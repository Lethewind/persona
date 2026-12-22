"""Tests for scripts/ci/merge_verify.py and scripts/ci/go_failure_compare.py."""
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import merge_verify as mv  # noqa: E402
import go_failure_compare as gfc  # noqa: E402
import check_fast_map  # noqa: E402
sys.path.insert(0, str(ROOT / "scripts/test"))
import fake_exe  # noqa: E402
sys.path.insert(0, str(ROOT / "scripts/operations"))
import pr_watch_common  # noqa: E402


def _json_event(package, test, action, output):
    """One `go test -json` event line."""
    event = {"Action": action, "Package": package}
    if test:
        event["Test"] = test
    if output is not None:
        event["Output"] = output
    return json.dumps(event) + "\n"


def _wait_for_processes_with_home_under(path, timeout):
    """Wait until no live process has HOME inside path (Linux pidfds, no sleeps); return the pids still running."""
    import select
    deadline = time.monotonic() + timeout
    prefix = f"HOME={path}".encode()
    while True:
        pids = []
        for entry in os.listdir("/proc"):
            if entry.isdigit():
                try:
                    environ = Path(f"/proc/{entry}/environ").read_bytes().split(b"\0")
                except OSError:
                    continue
                if any(item.startswith(prefix) for item in environ):
                    pids.append(int(entry))
        remaining = deadline - time.monotonic()
        if not pids or remaining <= 0:
            return pids
        poller = select.poll()
        fds = []
        for pid in pids:
            try:
                fd = os.pidfd_open(pid)
            except OSError:
                continue
            fds.append(fd)
            poller.register(fd, select.POLLIN)
        try:
            if fds:
                poller.poll(remaining * 1000)
        finally:
            for fd in fds:
                os.close(fd)


def _json_run_of_text(text, package="example.com/m/pkg"):
    """GoTestJSONRun of standard non-verbose output with one `--- FAIL: Top` block per failed top-level test."""
    lines = []
    top = None
    for line in text.splitlines(keepends=True):
        if line.startswith("--- FAIL: "):
            top = line.split()[2]
            lines.append(_json_event(package, top, "output", line))
            lines.append(_json_event(package, top, "fail", None))
        elif top and line.startswith((" ", "\t")):
            lines.append(_json_event(package, top, "output", line))
    return gfc.GoTestJSONRun("".join(lines))


class SelectionRuleTests(unittest.TestCase):
    """Reverse-importer selection, heavy-package exclusion, formatting, and guard rules."""

    def test_test_only_edit_does_not_pull_in_reverse_importers(self):
        dir_to_import = {"./pkg/a": "example.com/m/pkg/a", "./pkg/b": "example.com/m/pkg/b"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {"example.com/m/pkg/a": {"example.com/m/pkg/b"}}
        selected, heavy_direct, notes = mv.select_packages_to_test(
            {"./pkg/a"}, set(), set(), dir_to_import, import_to_rel, reverse, frozenset(), 15, 25
        )
        self.assertEqual(selected, ["./pkg/a"])
        self.assertEqual(heavy_direct, [])
        self.assertEqual(notes, [])

    def test_api_edit_adds_light_direct_importers_and_skips_heavy_importers(self):
        dir_to_import = {
            "./internal/a": "example.com/s/internal/a",
            "./internal/b": "example.com/s/internal/b",
            "./internal/assistant": "example.com/s/internal/assistant",
        }
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {
            "example.com/s/internal/a": {
                "example.com/s/internal/b",
                "example.com/s/internal/assistant",
            }
        }
        selected, heavy_direct, notes = mv.select_packages_to_test(
            {"./internal/a"},
            {"./internal/a"},
            set(),
            dir_to_import,
            import_to_rel,
            reverse,
            mv.DEFAULT_HEAVY_PACKAGES,
            15,
            25,
        )
        self.assertEqual(selected, ["./internal/a", "./internal/b"])
        self.assertEqual(heavy_direct, [])
        self.assertTrue(any("heavy reverse importer ./internal/assistant" in n for n in notes), notes)

    def test_direct_change_to_heavy_package_is_compile_only_under_lock(self):
        dir_to_import = {"./internal/assistant": "example.com/s/internal/assistant"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, heavy_direct, notes = mv.select_packages_to_test(
            {"./internal/assistant"},
            {"./internal/assistant"},
            set(),
            dir_to_import,
            import_to_rel,
            {},
            mv.DEFAULT_HEAVY_PACKAGES,
            15,
            25,
        )
        self.assertEqual(selected, [])
        self.assertEqual(heavy_direct, ["./internal/assistant"])
        self.assertTrue(any("compiled and test-compiled only under merge lock" in n for n in notes), notes)

    def test_fan_out_cap_bounds_executed_reverse_importers(self):
        dir_to_import = {"./internal/core": "example.com/s/internal/core"}
        reverse_set = set()
        for idx in range(20):
            rel = f"./internal/u{idx}"
            imp = f"example.com/s/internal/u{idx}"
            dir_to_import[rel] = imp
            reverse_set.add(imp)
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, _, notes = mv.select_packages_to_test(
            {"./internal/core"},
            {"./internal/core"},
            set(),
            dir_to_import,
            import_to_rel,
            {"example.com/s/internal/core": reverse_set},
            frozenset(),
            max_per_pkg=15,
            max_total=25,
        )
        self.assertEqual(selected, ["./internal/core"])
        self.assertTrue(any("20 reverse importers" in n for n in notes), notes)

    def test_total_reverse_importer_cap_bounds_executed_packages(self):
        dir_to_import = {"./a": "m/a", "./b": "m/b"}
        reverse = {"m/a": set(), "m/b": set()}
        for idx in range(4):
            dir_to_import[f"./ca{idx}"] = f"m/ca{idx}"
            reverse["m/a"].add(f"m/ca{idx}")
            dir_to_import[f"./cb{idx}"] = f"m/cb{idx}"
            reverse["m/b"].add(f"m/cb{idx}")
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, _, notes = mv.select_packages_to_test(
            {"./a", "./b"}, {"./a", "./b"}, set(), dir_to_import, import_to_rel, reverse,
            frozenset(), max_per_pkg=10, max_total=5
        )
        self.assertEqual(len(selected), 7)
        self.assertTrue(any("total reverse-importer cap" in n for n in notes), notes)

    def test_format_go_test_failure_extracts_indented_subtests(self):
        out = (
            "--- FAIL: TestOuter (0.01s)\n"
            "    --- FAIL: TestOuter/sub_case (0.00s)\n"
            "        x_test.go:10: boom\n"
            "FAIL\texample.com/m/pkg\t0.02s\n"
        )
        formatted = mv.format_go_test_failure("server", out)
        self.assertIn("TestOuter", formatted)
        self.assertIn("TestOuter/sub_case", formatted)
        self.assertIn("example.com/m/pkg", formatted)

    def test_parse_local_replaces_accepts_block_without_space(self):
        with tempfile.TemporaryDirectory(prefix="test-replace-") as tmp:
            mod = Path(tmp) / "sub/go.mod"
            mod.parent.mkdir(parents=True)
            mod.write_text("module m/sub\n\nreplace(\n\tm/sdk => ../sdk\n)\n", encoding="utf-8")
            parsed = mv.parse_local_replaces(mod)
            self.assertEqual(parsed, {"m/sdk": (Path(tmp) / "sdk").resolve()})

    def test_sandbox_env_matches_server_test_env_guard(self):
        """N-P1-2 guard: merge_verify env matches server_test_env.py (XDG_* deleted, proxies/runtime stripped, trimpath)."""
        ste = mv._load_server_test_env()
        self.assertIsNotNone(ste, "scripts/test/server_test_env.py must load")
        with tempfile.TemporaryDirectory(prefix="test-env-guard-") as tmp:
            base_env = {
                "PATH": "/usr/bin:/bin",
                "HOME": "/home/real-user",
                "XDG_CONFIG_HOME": "/home/real-user/.config",
                "XDG_CACHE_HOME": "/home/real-user/.cache",
                "XDG_DATA_HOME": "/home/real-user/.local/share",
                "XDG_STATE_HOME": "/home/real-user/.local/state",
                "CLAUDE_CONFIG_DIR": "/home/real-user/.claude",
                "CODEX_HOME": "/home/real-user/.codex",
                "HTTP_PROXY": "http://127.0.0.1:9",
                "HTTPS_PROXY": "http://127.0.0.1:9",
                "NO_PROXY": "example.com",
                "PERSONA_HOME": "/home/real-user/.persona",
                "PGHOST": "prod-db",
                "GH_TOKEN": "ghp_secret",
                "GITHUB_TOKEN": "ghs_secret",
                "ANTHROPIC_API_KEY": "sk-secret",
                "LANG": "C.UTF-8",
            }
            built = mv.build_sandbox_env(base_env, Path(tmp), Path(tmp) / "gocache", {}, allow_proxy=False)
            for key in ste.PROFILE_VARIABLES:
                self.assertNotIn(key, built, f"PROFILE_VARIABLES key {key} must be deleted, not set")
            for key in ste.PROXY_VARIABLES:
                self.assertNotIn(key, built, f"PROXY_VARIABLES key {key} must be absent")
            for key in built:
                self.assertFalse(any(key.startswith(pref) for pref in ste.RUNTIME_PREFIXES),
                                 f"RUNTIME_PREFIXES key {key} leaked")
            for secret in ("GH_TOKEN", "GITHUB_TOKEN", "ANTHROPIC_API_KEY"):
                self.assertNotIn(secret, built)
            self.assertEqual(built["GOFLAGS"], ste.with_trimpath("-gcflags=all=-dwarf=false -ldflags=-w -p=2"))
            self.assertEqual(built["GOWORK"], "off")
            self.assertEqual(built["LANG"], "C.UTF-8")

    def test_deleting_subpackage_does_not_mark_parent_package_as_directly_changed(self):
        """Nit 1: deleting server/internal/node/sub/x.go does not climb into server/internal/node."""
        with tempfile.TemporaryDirectory(prefix="test-del-subpkg-") as tmp:
            tree = Path(tmp)
            (tree / "server/internal/node").mkdir(parents=True)
            (tree / "server/internal/node/node.go").write_text("package node\n", encoding="utf-8")
            self.assertIsNone(mv.find_owning_go_pkg_dir(tree, "server", "server/internal/node/sub/x.go"))

    def test_go_test_json_run_positive_evidence_unfinished_and_failed_lines(self):
        """P2-H1 / P3-SUBABORT: `go test -json` parsing gives per-test pass/fail/skip, tests that never finished,
        the readable text, and failure lines of failed tests only."""
        events = [
            {"Action": "run", "Test": "TestRed"},
            {"Action": "run", "Test": "TestRed/Det"},
            {"Action": "output", "Test": "TestRed/Det", "Output": "    red_test.go:6: base red\n"},
            {"Action": "output", "Test": "TestRed/Det", "Output": "--- FAIL: TestRed/Det (0.00s)\n"},
            {"Action": "fail", "Test": "TestRed/Det"},
            {"Action": "run", "Test": "TestRed/Pass"},
            {"Action": "output", "Test": "TestRed/Pass", "Output": "    red_test.go:7: passing log\n"},
            {"Action": "pass", "Test": "TestRed/Pass"},
            {"Action": "output", "Test": "TestRed", "Output": "--- FAIL: TestRed (0.00s)\n"},
            {"Action": "fail", "Test": "TestRed"},
            {"Action": "run", "Test": "TestSkip"},
            {"Action": "skip", "Test": "TestSkip"},
            {"Action": "run", "Test": "TestCrash"},
            {"Action": "output", "Test": "TestCrash", "Output": "panic: boom\n"},
            {"Action": "output", "Output": "FAIL\texample.com/m/a\t0.01s\n"},
            {"Action": "fail"},
        ]
        raw = "# build note\n" + "".join(json.dumps(e) + "\n" for e in events)
        run = gfc.GoTestJSONRun(raw)
        self.assertEqual(run.status["TestRed/Det"], "fail")
        self.assertEqual(run.status["TestRed/Pass"], "pass")
        self.assertEqual(run.status["TestSkip"], "skip")
        self.assertEqual(run.unfinished(), ["TestCrash"])
        self.assertEqual(run.failed(), {"TestRed", "TestRed/Det"})
        self.assertIn("--- FAIL: TestRed/Det", run.text)
        self.assertIn("# build note", run.text)
        self.assertEqual(gfc.failed_test_names(run.text), ["TestRed"])
        counts = run.line_counts("TestRed")
        self.assertEqual(sum(counts.values()), 1)
        self.assertEqual(sum(run.line_counts("TestRed", exclude={"TestRed/Det"}).values()), 0)

    def test_failure_line_counts_normalize_positions_and_count_repeats(self):
        """P2-2b: failure lines compare without positions, counters, temp paths or timestamps; repeats are counted."""
        merged = (
            "--- FAIL: TestRed (0.00s)\n"
            "    red_test.go:12: checked at 1734300000123\n"
            "    red_test.go:13: calls:\n"
            "        internal/x/x.go:3:5\n"
            "        internal/x/x.go:40:2\n"
            "    red_test.go:14: tmp /tmp/v/merge-verify-ab_1/t7/TestRed123/001 addr 0xc000a1b2\n"
            "FAIL\n"
        )
        base = (
            "--- FAIL: TestRed (0.01s)\n"
            "    red_test.go:10: checked at 1734399999999\n"
            "    red_test.go:11: calls:\n"
            "        internal/x/x.go:9:1\n"
            "    red_test.go:12: tmp /tmp/v/merge-verify-zz_9/t2/TestRed999/002 addr 0xc000ffee\n"
            "FAIL\n"
        )
        merged_counts, samples = _json_run_of_text(merged).failure_lines()
        base_counts, _ = _json_run_of_text(base).failure_lines()
        extra = {k: c for k, c in merged_counts["TestRed"].items() if c > base_counts["TestRed"].get(k, 0)}
        self.assertEqual(len(extra), 1)
        self.assertIn("internal/x/x.go:", samples["TestRed"][next(iter(extra))])
        self.assertEqual(gfc.normalize_failure_line("--- FAIL: TestRed/sub (0.00s)"), "")
        self.assertEqual(gfc.max_line_counts({"a": 1, "b": 2}, {"a": 3}), {"a": 3, "b": 2})

    def test_failure_lines_normalize_windows_worktree_paths(self):
        """P2-2b on Windows hosts: the same path printed from the merged tree and from the base tree compares equal
        with backslash separators, mixed separators, and the doubled backslashes of a %q-quoted path."""
        pairs = (
            (r"    a_test.go:5: open C:\Users\u\AppData\Local\Temp\merge-verify-k2j_xq\tree\server\x.txt",
             r"    a_test.go:7: open C:\Users\u\AppData\Local\Temp\merge-verify-pw8_ab\base-tree\server\x.txt"),
            ('    a_test.go:5: dir "C:\\\\T\\\\merge-verify-k2j_xq\\\\t3\\\\TestA1\\\\001"',
             '    a_test.go:5: dir "C:\\\\T\\\\merge-verify-pw8_ab\\\\t8\\\\TestA2\\\\001"'),
            (r"    a_test.go:5: home C:\T\merge-verify-k2j_xq/h2\cfg",
             r"    a_test.go:5: home C:\T\merge-verify-pw8_ab\h5\cfg"),
        )
        for merged, base in pairs:
            self.assertEqual(gfc.normalize_failure_line(merged), gfc.normalize_failure_line(base), merged)
        self.assertNotEqual(
            gfc.normalize_failure_line(r"    a_test.go:5: open C:\T\merge-verify-k2j_xq\tree\server\x.txt"),
            gfc.normalize_failure_line(r"    a_test.go:5: open C:\T\merge-verify-pw8_ab\base-tree\server\y.txt"),
        )

    def test_json_run_attributes_by_package_and_test_not_by_printed_lines_u2_u5(self):
        """#33612 U2/U5: in `go test -json` output, lines a test prints that look like package summaries or framing stay
        that (passing) test's output: they neither end another test's failure lines nor create a test; and a package's
        signature and lines come from its own events even when a same-named test elsewhere printed other lines."""
        sa, sb = "example.com/demo/server/internal/sa", "example.com/demo/server/internal/sb"
        events = [
            (sa, "TestGuard", "run", None),
            (sa, "TestGuard", "output", "    guard_test.go:9: base violation\n"),
            (sa, "TestGuard", "output", "    guard_test.go:11: NEW PR VIOLATION\n"),
            (sa, "TestGuard", "output", "    guard_test.go:12: guard_test.go:10: base err\n"),
            (sa, "TestGuard", "output", "--- FAIL: TestGuard (0.00s)\n"),
            (sa, "TestGuard", "fail", None),
            (sa, "TestZNested", "run", None),
            (sa, "TestZNested", "output", "ok  \texample.com/tmp/nested\t0.001s\n"),
            (sa, "TestZNested", "output", "ok \trow1\n"),
            (sa, "TestZNested", "output", "ok  \t" + sb + "\t0.001s\n"),
            (sa, "TestZNested", "output", "--- FAIL: TestFake (0.00s)\n"),
            (sa, "TestZNested", "output", "FAIL\t" + sb + "\t0.01s\n"),
            (sa, "TestZNested", "pass", None),
            (sb, "TestGuard", "run", None),
            (sb, "TestGuard", "output", "--- FAIL: TestGuard (0.00s)\n"),
            (sb, "TestGuard", "fail", None),
            (sa, None, "output", "FAIL\t" + sa + "\t0.01s\n"),
            (sa, None, "fail", None),
            (sb, None, "output", "FAIL\t" + sb + "\t0.01s\n"),
            (sb, None, "fail", None),
        ]
        run = gfc.GoTestJSONRun("".join(_json_event(*event) for event in events))
        self.assertEqual(run.failed_packages(), [sa, sb])
        run_a, run_b = run.for_package(sa), run.for_package(sb)
        self.assertEqual(run_a.failed_tops(), ["TestGuard"])
        counts_a, samples_a = run_a.failure_lines()
        self.assertEqual(sum(counts_a["TestGuard"].values()), 3)
        self.assertIn("guard_test.go:11: NEW PR VIOLATION", samples_a["TestGuard"].values())
        self.assertNotIn("row1", run.failure_text())
        self.assertNotIn("TestFake", run.failure_text())
        # U5: sb's TestGuard fails without a line; its signature is its own, not the one base recorded for
        # `guard_test.go:10: base err` (which sa's same-named test happened to print).
        alone = gfc.GoTestJSONRun("".join(_json_event(*event) for event in events if event[0] == sb))
        base_sb = gfc.GoTestJSONRun("".join(_json_event(*event) for event in (
            (sb, "TestGuard", "output", "    guard_test.go:10: base err\n"),
            (sb, "TestGuard", "output", "--- FAIL: TestGuard (0.00s)\n"),
            (sb, "TestGuard", "fail", None),
        )))
        self.assertEqual(run_b.signatures(), alone.signatures())
        self.assertNotEqual(run_b.signatures()["TestGuard"], base_sb.signatures()["TestGuard"])
        self.assertEqual(sum(run_b.failure_lines()[0]["TestGuard"].values()), 0)

    def test_text_parsers_take_only_real_summary_lines_of_module_packages_u3_u4(self):
        """#33612 F2 (U3, U4): the text parsers that remain (the -skip run's message, pr_watch_repair) end a package
        block only at a real `go test` summary line (`ok  \t`, `?   \t`, `FAIL\t<pkg>\t` or `FAIL\t<pkg> [`) of a
        package of the module, so a `--- FAIL:` line a passing package logged does not move to the next package, and
        `ok\tfoo` / `ok \trow1` printed by a test (root module, where every path is below `/`) end nothing."""
        with tempfile.TemporaryDirectory() as tmp:
            tree = Path(tmp)
            for rel in ("server/internal/sb", "server/internal/sc", "sa"):
                (tree / rel).mkdir(parents=True)
                (tree / rel / "x.go").write_text(f"package {Path(rel).name}\n", encoding="utf-8")
            u4 = (
                "=== RUN   TestLogger\n--- FAIL: FakeTest (0.00s)\nPASS\n"
                "ok  \texample.com/demo/server/internal/sc\t0.01s\n"
                "--- FAIL: TestReal (0.00s)\n    sb_test.go:5: boom\nFAIL\n"
                "FAIL\texample.com/demo/server/internal/sb\t0.01s\n"
            )
            imports = {
                "example.com/demo/server/internal/sc": "./internal/sc",
                "example.com/demo/server/internal/sb": "./internal/sb",
            }
            self.assertEqual(gfc.failed_go_tests(tree, u4, mod_dir="server", import_to_rel=imports),
                             {"./internal/sb": ["TestReal"]})
            self.assertEqual(gfc.failed_go_full_tests(tree, u4, mod_dir="server", import_to_rel=imports),
                             {"./internal/sb": {"TestReal": ["TestReal"]}})
            u3 = (
                "--- FAIL: TestGuard (0.00s)\n    guard_test.go:10: NEW PR VIOLATION\n"
                "ok\tfoo\nok \trow1\nok  \texample.com/elsewhere\t0.1s\nFAIL\n"
                "FAIL\texample.com/demo/sa\t0.01s\n"
            )
            root_imports = {"example.com/demo/sa": "./sa"}
            self.assertEqual(gfc.failed_go_tests(tree, u3, mod_dir=".", import_to_rel=root_imports),
                             {"./sa": ["TestGuard"]})
        self.assertEqual(gfc.package_summary("ok  \tex.com/a\t0.1s"), ("ok", "ex.com/a"))
        self.assertEqual(gfc.package_summary("?   \tex.com/a\t[no test files]"), ("?", "ex.com/a"))
        self.assertEqual(gfc.package_summary("FAIL\tex.com/a\t0.1s"), ("FAIL", "ex.com/a"))
        self.assertEqual(gfc.package_summary("FAIL\tex.com/a [build failed]"), ("FAIL", "ex.com/a"))
        for printed in ("ok\tfoo", "ok \trow1", "?\tfoo", "FAIL foo", "FAIL\n", "okay  \tfoo\t1"):
            self.assertIsNone(gfc.package_summary(printed), printed)

    def test_json_run_counts_cut_off_and_unfinished_packages_as_failed_r2_u1(self):
        """R2-F2 (R2-U1): a package whose stream was cut off before its package-level result still counts as failed
        when it has a failed test, a test that never finished, or no package-level result at all."""
        sa, sb, sc, sd = (f"example.com/demo/server/internal/{name}" for name in ("sa", "sb", "sc", "sd"))
        raw = "".join(_json_event(*event) for event in (
            (sa, None, "start", None),
            (sa, "TestGuard", "run", None),
            (sa, "TestGuard", "output", "    a_test.go:1: base\n"),
            (sa, "TestGuard", "fail", None),
            (sa, None, "fail", None),
            (sb, None, "start", None),
            (sb, "TestNew", "run", None),
            (sb, "TestNew", "output", "    b_test.go:1: boom\n"),
            (sb, "TestNew", "fail", None),
            (sc, None, "start", None),
            (sc, "TestHang", "run", None),
            (sd, None, "start", None),
            (sd, "TestOK", "run", None),
            (sd, "TestOK", "pass", None),
        )) + '{"Action":"fail","Package":"' + sb + "\n"
        run = gfc.GoTestJSONRun(raw)
        self.assertEqual(run.failed_packages(), [sa, sb, sc, sd])
        self.assertEqual(run.for_package(sc).unfinished(), ["TestHang"])
        self.assertIn('{"Action":"fail","Package":"' + sb, run.failure_text())

    def test_json_run_keeps_non_event_lines_and_flags_build_failures_r2_u2_f3_f4(self):
        """R2-U2, R2-F3, R2-F4: a package whose only event is a package-level fail is failed with no failed test; JSON
        objects without a string Action (and other lines) stay text; a build failure is flagged from the events
        (build-fail, FailedBuild) even without `[build failed]` text; a bare `FAIL\\t<pkg>` is not a summary line."""
        sb = "example.com/demo/server/internal/sb"
        raw = "go: warning: some non-json line\ntruncated { not json\n" + '{"error": "not an event"}\n' + "".join(
            _json_event(*event) for event in (
                (sb, None, "output", "init message before any test\n"),
                (sb, None, "fail", None),
            ))
        run = gfc.GoTestJSONRun(raw)
        self.assertEqual(run.failed_packages(), [sb])
        self.assertEqual(run.for_package(sb).failed_tops(), [])
        for text in ("go: warning: some non-json line", "truncated { not json", '{"error": "not an event"}'):
            self.assertIn(text, run.text)
            self.assertIn(text, run.failure_text())
        self.assertFalse(run.build_failed())
        build = gfc.GoTestJSONRun(
            json.dumps({"ImportPath": sb + " [" + sb + ".test]", "Action": "build-fail"}) + "\n"
            + json.dumps({"Action": "fail", "Package": sb, "FailedBuild": sb + " [" + sb + ".test]"}) + "\n"
        )
        self.assertTrue(build.build_failed())
        self.assertIsNone(gfc.package_summary("FAIL\t" + sb))
        self.assertIsNone(gfc.package_summary("FAIL\tfoo"))

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_sandbox_homes_turn_go_telemetry_off(self):
        """Every sandbox HOME the gate gives go (the shared one and each `go test` run's own) has Go telemetry off,
        where os.UserConfigDir() puts it on each platform, so go starts no detached telemetry child and writes no
        counters there."""
        with tempfile.TemporaryDirectory() as tmp:
            env = mv.build_sandbox_env({"PATH": os.environ["PATH"], "HOME": str(Path(tmp) / "host")}, tmp,
                                       str(Path(tmp) / "gocache"), {})
            fresh = mv.fresh_test_env(env, tmp)
            for sandbox in (env, fresh):
                home = Path(sandbox["HOME"])
                self.assertTrue(home.is_relative_to(Path(tmp)))
                mode = mv.go_user_config_dir(home, sandbox) / "go" / "telemetry" / "mode"
                self.assertEqual(mode.read_text(encoding="utf-8").strip(), "off")
                result = subprocess.run(["go", "env", "GOTELEMETRY"], env=sandbox, capture_output=True,
                                        encoding="utf-8", errors="replace", timeout=60)
                self.assertEqual(result.stdout.strip(), "off", result.stderr)
                self.assertEqual([p.name for p in (home / ".config/go/telemetry").iterdir()], ["mode"])
        home = Path("/sandbox/home")
        self.assertEqual(mv.go_user_config_dir(home, {}, platform="linux"), home / ".config")
        self.assertEqual(mv.go_user_config_dir(home, {}, platform="darwin"), home / "Library" / "Application Support")
        self.assertEqual(mv.go_user_config_dir(home, {"APPDATA": "C:/sandbox/home/AppData/Roaming"}, platform="win32"),
                         Path("C:/sandbox/home/AppData/Roaming"))

    def test_base_failure_cache_v4_round_trip_and_ignores_v3(self):
        """P3-a (F2c): cache entries keep the signature, base subtests and failure-line counts. Version 4 entries come
        from `go test -json` events (#33612); v3 files, computed from text output, are ignored."""
        with tempfile.TemporaryDirectory() as tmp:
            entry = {"sig": "abc", "full": ["TestRed/Flaky", "TestRed"], "lines": {"k1": 2}}
            gfc.save_base_failures_cache(tmp, "f" * 40, {"server:./a": {"TestRed": entry}})
            loaded = gfc.load_base_failures_cache(tmp, "f" * 40)
            self.assertEqual(loaded["server:./a"]["TestRed"]["full"], ["TestRed", "TestRed/Flaky"])
            self.assertEqual(loaded["server:./a"]["TestRed"]["lines"], {"k1": 2})
            Path(tmp, "e" * 40 + ".json").write_text(json.dumps({
                "base_sha": "e" * 40, "version": 3, "failures": {"server:./a": {"TestRed": entry}},
            }), encoding="utf-8")
            self.assertEqual(gfc.load_base_failures_cache(tmp, "e" * 40), {})

    def test_go_failure_compare_detects_fatal_errors_multiline_panics_and_uses_unique_cache_temp_files(self):
        with self.subTest("has_test_panic_fatal_error"):
            self.assertTrue(gfc.has_test_panic("fatal error: concurrent map writes\n"))

        with self.subTest("panicked_outside_tests_fatal_and_multiline"):
            for output in (
                "fatal error: all goroutines are asleep - deadlock!\n",
                "setup log\npanic: TestMain boom\n",
                "setup log\nfatal error: runtime: out of memory\n",
            ):
                payload = "\n".join([
                    json.dumps({"Action": "output", "Package": "ex/p", "Output": output}),
                    json.dumps({"Action": "fail", "Package": "ex/p"}),
                ]) + "\n"
                self.assertTrue(gfc.GoTestJSONRun(payload).panicked_outside_tests(), output)
            benign = "\n".join([
                json.dumps({"Action": "output", "Package": "ex/p", "Output": "note: not a panic: ok\n"}),
                json.dumps({"Action": "fail", "Package": "ex/p"}),
            ]) + "\n"
            self.assertFalse(gfc.GoTestJSONRun(benign).panicked_outside_tests())

        with self.subTest("unique_temp_file_per_cache_save"), tempfile.TemporaryDirectory() as tmp:
            from unittest.mock import patch
            entry = {"sig": "abc", "full": ["TestRed"], "lines": {"k1": 1}}
            seen_temps = []
            orig_replace = Path.replace

            def record_replace(self_path, target):
                seen_temps.append(self_path.name)
                return orig_replace(self_path, target)

            with patch.object(Path, "replace", record_replace):
                gfc.save_base_failures_cache(tmp, "f" * 40, {"server:./a": {"TestRed": entry}})
                gfc.save_base_failures_cache(tmp, "f" * 40, {"server:./a": {"TestRed": entry}})
            self.assertEqual(len(seen_temps), 2)
            self.assertNotEqual(seen_temps[0], seen_temps[1])
            self.assertEqual([p.name for p in Path(tmp).iterdir()], ["f" * 40 + ".json"])
            self.assertEqual(gfc.load_base_failures_cache(tmp, "f" * 40)["server:./a"]["TestRed"]["sig"], "abc")


class MergeVerifyRepoTests(unittest.TestCase):
    """End-to-end tests of scripts/ci/merge_verify.py on temporary Git repositories."""

    @classmethod
    def setUpClass(cls):
        cls._shared_cache_tmp = tempfile.TemporaryDirectory(prefix="test-merge-verify-gocache-")
        cls.shared_gocache = str(Path(cls._shared_cache_tmp.name) / "gocache")

    @classmethod
    def tearDownClass(cls):
        cls._shared_cache_tmp.cleanup()

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="test-merge-verify-")
        self.addCleanup(temp.cleanup)
        self.root_tmp = Path(temp.name)
        self.repo = self.root_tmp / "repo"
        self.work_tmp = self.root_tmp / "work-tmp"
        self.bin_dir = self.root_tmp / "bin"
        self.host_home = self.root_tmp / "host-home"
        for d in (self.repo, self.work_tmp, self.bin_dir, self.host_home):
            d.mkdir()
        self.env = {k: v for k, v in os.environ.items()
                    if not k.startswith(("GIT_", "PERSONA_MERGE_")) and k not in ("GOCACHE", "GOTMPDIR")}
        self.env.update({
            "HOME": str(self.host_home),
            "GOCACHE": self.shared_gocache,
            "PERSONA_MERGE_VERIFY_TMPDIR": str(self.work_tmp),
            "TMPDIR": str(self.work_tmp),
            "TMP": str(self.work_tmp),
            "TEMP": str(self.work_tmp),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_AUTHOR_NAME": "Test User",
            "GIT_AUTHOR_EMAIL": "test@example.com",
            "GIT_COMMITTER_NAME": "Test User",
            "GIT_COMMITTER_EMAIL": "test@example.com",
            "PERSONA_CI_HOST": "",
            "PERSONA_CI_HOST_MARKER": str(self.root_tmp / "absent-ci-host-marker"),
            "PERSONA_CI_SLOT": "",
            "PERSONA_CI_TICKET": "",
        })
        self.git("init", "-q", "-b", "main")
        self.git("config", "commit.gpgSign", "false")
        self.write_files({
            "server/go.mod": "module example.com/demo/server\n\ngo 1.22\n",
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 1 }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) {\n\tif Value() != 1 {\n\t\tt.Fatalf(\"got %d\", Value())\n\t}\n}\n"
            ),
            "server/pkg/consumer/consumer.go": (
                "package consumer\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Double() int { return api.Value() * 2 }\n"
            ),
            "server/pkg/consumer/consumer_test.go": (
                "package consumer\n\nimport \"testing\"\n\n"
                "func TestDouble(t *testing.T) {\n\tif Double() != 2 {\n\t\tt.Fatalf(\"got %d\", Double())\n\t}\n}\n"
            ),
        })
        self.base = self.commit("Initial Go module")

    def git(self, *args):
        result = subprocess.run(["git", "-C", str(self.repo), *args], env=self.env,
                                capture_output=True, encoding="utf-8", errors="replace", timeout=30)
        if result.returncode != 0:
            self.fail(f"git {' '.join(args)} failed:\n{result.stdout}\n{result.stderr}")
        return result.stdout.strip()

    def write_files(self, files):
        for rel, content in files.items():
            path = self.repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf-8", newline="\n")

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def run_verify(self, base, head, extra_env=None, drop_env=()):
        env = dict(self.env)
        for key in drop_env:
            env.pop(key, None)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            [sys.executable, "-B", str(ROOT / "scripts/ci/merge_verify.py"),
             "--root", str(self.repo), "--base", base, "--head", head],
            cwd=str(self.repo),
            env=env,
            capture_output=True,
            encoding="utf-8",
            errors="replace",
            timeout=120,
        )

    def assert_cleaned_up(self):
        worktrees = [ln for ln in self.git("worktree", "list", "--porcelain").splitlines() if ln.startswith("worktree ")]
        self.assertEqual(len(worktrees), 1, f"leaked worktree: {worktrees}")
        leftovers = list(self.work_tmp.glob("merge-verify-*"))
        self.assertEqual(leftovers, [], f"leaked temp/cache dirs: {leftovers}")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_default_persistent_gocache_is_reused_and_ephemeral_mode_deletes_cache(self):
        self.git("checkout", "-q", "-b", "pr", self.base)
        self.write_files({
            "server/pkg/consumer/extra.go": "package consumer\n\nfunc Triple() int { return Double() + 1 }\n",
        })
        head = self.commit("Add Triple")
        result = self.run_verify(self.base, head, drop_env=("GOCACHE",))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("go build ./... in server passed", result.stdout)
        self.assertIn("go test (1 pkg(s)) in server passed", result.stdout)
        persistent_cache = self.repo / ".git/persona-merge-verify/gocache"
        self.assertTrue(persistent_cache.is_dir())
        self.assertGreater(len(list(persistent_cache.iterdir())), 0)
        self.assertFalse((self.host_home / ".cache/go-build").exists())
        self.assert_cleaned_up()

        shutil.rmtree(persistent_cache)
        res_eph = self.run_verify(self.base, head, drop_env=("GOCACHE",),
                                  extra_env={"PERSONA_MERGE_VERIFY_EPHEMERAL_CACHE": "1"})
        self.assertEqual(res_eph.returncode, 0, res_eph.stdout + res_eph.stderr)
        self.assertFalse(persistent_cache.exists())
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_heavy_package_compiled_and_test_compiled_only_under_lock(self):
        """N-P0-1: heavy packages are compiled + test-compiled only under lock; failing tests are not run under lock,
        while broken *_test.go compilation IS refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/hub/hub.go": "package hub\n\nfunc Ping() int { return 1 }\n",
            "server/internal/hub/hub_test.go": (
                "package hub\n\nimport \"testing\"\n\nfunc TestPreexistingRed(t *testing.T) { t.Fatal(\"red on main\") }\n"
            ),
        })
        base = self.commit("Add heavy internal/hub with pre-existing red test")
        self.git("checkout", "-q", "-b", "pr-hub-ok", base)
        self.write_files({"server/internal/hub/hub.go": "package hub\n\n// comment\nfunc Ping() int { return 1 }\n"})
        head_ok = self.commit("Touch heavy internal/hub")
        res_ok = self.run_verify(base, head_ok)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        self.assertIn("compiled and test-compiled only under merge lock", res_ok.stdout)
        self.assert_cleaned_up()

        # Broken test compilation in heavy package MUST still be refused.
        self.git("checkout", "-q", "-b", "pr-hub-bad-test", base)
        self.write_files({
            "server/internal/hub/hub_test.go": (
                "package hub\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { undefinedSymbol() }\n"
            ),
        })
        head_bad = self.commit("Break hub_test.go compilation")
        res_bad = self.run_verify(base, head_bad)
        self.assertEqual(res_bad.returncode, 1, res_bad.stdout + res_bad.stderr)
        self.assertIn("undefinedSymbol", res_bad.stderr)
        self.assertIn("full log:", res_bad.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_light_package_base_existing_failure_is_allowed_while_new_failure_is_refused(self):
        """N-P0-1: light-package failures that reproduce on base are allowed and prominently reported; new ones refuse."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/light/light.go": "package light\n\nfunc Add(a, b int) int { return a + b }\n",
            "server/pkg/light/light_test.go": (
                "package light\n\nimport \"testing\"\n\n"
                "func TestBaseRed(t *testing.T) { t.Fatal(\"pre-existing base failure\") }\n"
                "func TestAdd(t *testing.T) { if Add(1, 2) != 3 { t.Fatal(\"bad add\") } }\n"
            ),
        })
        base = self.commit("Add light package with one pre-existing red test")

        # Empty change in light package: TestBaseRed fails on both merged and base -> exit 0 + prominent base notice.
        self.git("checkout", "-q", "-b", "pr-light-noop", base)
        self.write_files({"server/pkg/light/light.go": "package light\n\n// comment\nfunc Add(a, b int) int { return a + b }\n"})
        head_noop = self.commit("No-op change in light package")
        res_noop = self.run_verify(base, head_noop)
        self.assertEqual(res_noop.returncode, 0, res_noop.stdout + res_noop.stderr)
        self.assertIn("BASE-EXISTING FAILURES in server", res_noop.stdout)
        self.assertIn("TestBaseRed", res_noop.stdout)
        cache_file = self.repo / ".git/persona-merge-verify/base-failures" / f"{base}.json"
        self.assertTrue(cache_file.is_file(), "base failures cache should be stored outside worktree")
        self.assertEqual(json.loads(cache_file.read_text(encoding="utf-8"))["base_sha"], base)
        self.assert_cleaned_up()

        # PR introduces a NEW failure (TestAdd) alongside TestBaseRed -> refused!
        self.git("checkout", "-q", "-b", "pr-light-new-fail", base)
        self.write_files({"server/pkg/light/light.go": "package light\n\nfunc Add(a, b int) int { return a - b }\n"})
        head_fail = self.commit("Break Add in light package")
        res_fail = self.run_verify(base, head_fail)
        self.assertEqual(res_fail.returncode, 1, res_fail.stdout + res_fail.stderr)
        self.assertIn("TestAdd", res_fail.stderr)
        self.assertIn("full log:", res_fail.stderr)
        log_line = [ln for ln in res_fail.stderr.splitlines() if ln.startswith("full log:")][0]
        log_path = Path(log_line.split("full log:", 1)[1].strip())
        self.assertTrue(log_path.is_file(), f"full log missing: {log_path}")
        self.assertIn("bad add", log_path.read_text(encoding="utf-8"))
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_transitive_importer_test_compile_break_is_refused(self):
        """N-P1-4 (A1): transitive importer top_test.go broken by base.T.X -> Y is refused by full-module test compile."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/base/base.go": "package base\n\ntype T struct { X int }\n",
            "server/pkg/mid/mid.go": "package mid\n\nimport \"example.com/demo/server/pkg/base\"\n\nfunc Get() base.T { return base.T{} }\n",
            "server/pkg/top/top.go": "package top\n\nimport \"example.com/demo/server/pkg/mid\"\n\nfunc Use() { _ = mid.Get() }\n",
            "server/pkg/top/top_test.go": (
                "package top\n\nimport (\"testing\"; \"example.com/demo/server/pkg/mid\")\n\n"
                "func TestTop(t *testing.T) { _ = mid.Get().X }\n"
            ),
        })
        base = self.commit("Add base -> mid -> top chain")
        self.git("checkout", "-q", "-b", "pr-a1", base)
        self.write_files({"server/pkg/base/base.go": "package base\n\ntype T struct { Y int }\n"})
        head = self.commit("Rename base.T.X to Y")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("top_test.go", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_go_mod_only_change_breaking_tests_is_refused(self):
        """N-P1-4 (A11): PR changing only app/go.mod replace to incompatible local lib is refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "libv1/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "libv1/lib.go": "package lib\n\nfunc V() int { return 1 }\n",
            "libv2/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "libv2/lib.go": "package lib\n\nfunc V(scale int) int { return scale }\n",
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../libv1\n"
            ),
            "app/app.go": "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.V\n",
            "app/app_test.go": (
                "package app\n\nimport (\"testing\"; \"example.com/lib\")\n\n"
                "func TestApp(t *testing.T) { _ = lib.V() }\n"
            ),
        })
        base = self.commit("Add app using libv1")
        self.git("checkout", "-q", "-b", "pr-a11", base)
        self.write_files({
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../libv2\n"
            ),
        })
        head = self.commit("Point app/go.mod to incompatible libv2")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("app_test.go", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go") and sys.platform.startswith("linux"), "requires go on Linux (pidfds)")
    def test_go_telemetry_child_cannot_recreate_the_gate_temp_dir(self):
        """With Go telemetry on (its default local mode) every go command starts a detached telemetry child that
        nothing waits for; when it ran after the gate's cleanup it created HOME/.config/go/telemetry again inside the
        removed merge-verify-* directory (the leak this test guards). Every go command the gate runs in a sandbox HOME
        must see telemetry off, and once every process using a sandbox HOME has exited, nothing is left behind."""
        real_go = shutil.which("go", path=self.env["PATH"])
        log = self.root_tmp / "go-telemetry-modes.txt"
        wrapper = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + (
                "import os, subprocess, sys\n"
                f"real = {real_go!r}\n"
                "mode = subprocess.run([real, 'env', 'GOTELEMETRY'], capture_output=True, text=True).stdout.strip()\n"
                f"with open({str(log)!r}, 'a', encoding='utf-8') as f:\n"
                "    f.write(os.environ.get('HOME', '') + '\\t' + mode + '\\n')\n"
                "os.execv(real, [real] + sys.argv[1:])\n"
            ),
        )
        self.addCleanup(lambda: wrapper.unlink(missing_ok=True))
        extra_env = {"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]}

        self.git("checkout", "-q", "main")
        self.write_files({
            "lib/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "lib/lib.go": "package lib\n\nfunc V() int { return 1 }\n",
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n"
            ),
            "app/app.go": "package app\n\nimport \"example.com/lib\"\n\nfunc Use() int { return lib.V() }\n",
        })
        base = self.commit("Telemetry base: lib and app")
        self.git("checkout", "-q", "-b", "pr-telemetry-build", base)
        (self.repo / "libs").mkdir()
        self.git("mv", "lib", "libs/lib")
        head_build = self.commit("go build fails at once (stale replace)")
        self.git("checkout", "-q", "-b", "pr-telemetry-test", base)
        self.write_files({
            "server/pkg/api/new_test.go": (
                "package api\n\nimport \"testing\"\n\nfunc TestNewFails(t *testing.T) { t.Fatal(\"new failure\") }\n"
            ),
        })
        head_test = self.commit("go test runs and fails")
        for head, expected in ((head_build, "go build ./... failed in app"), (head_test, "TestNewFails")):
            res = self.run_verify(base, head, extra_env=extra_env)
            self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
            self.assertIn(expected, res.stderr)
            self.assertEqual(_wait_for_processes_with_home_under(self.work_tmp, timeout=60), [])
            self.assert_cleaned_up()

        sandbox = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()
                   if line.startswith(str(self.work_tmp))]
        homes = {Path(home).name for home, _ in sandbox}
        self.assertIn("home", homes)
        self.assertTrue(any(name.startswith("h") and name[1:].isdigit() for name in homes), homes)
        self.assertEqual({mode for _, mode in sandbox}, {"off"}, sandbox)

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_moved_module_leaving_stale_replace_is_refused(self):
        """N-P2-1 (A2): moving lib/ to libs/lib/ without updating app/go.mod replace is refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "lib/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "lib/lib.go": "package lib\n\nfunc V() int { return 1 }\n",
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n"
            ),
            "app/app.go": "package app\n\nimport \"example.com/lib\"\n\nfunc Use() int { return lib.V() }\n",
        })
        base = self.commit("Add lib and app")
        self.git("checkout", "-q", "-b", "pr-a2", base)
        (self.repo / "libs").mkdir()
        self.git("mv", "lib", "libs/lib")
        head = self.commit("Move lib to libs/lib without updating app/go.mod")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("go build ./... failed in app", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go") and mv._host_goos() != "windows", "requires non-Windows host with go")
    def test_windows_file_compile_error_caught_via_cross_goos_vet(self):
        """N-P2-2 (A3): compile error in *_windows.go is caught via GOOS=windows go vet."""
        self.git("checkout", "-q", "-b", "pr-a3", self.base)
        self.write_files({
            "server/pkg/api/plat_windows.go": "package api\n\nfunc WinOnly() int { return undefinedWinCall() }\n",
        })
        head = self.commit("Add broken Windows file")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("GOOS=windows go vet", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_deleted_package_imported_by_test_fails_closed(self):
        """P0-4: go list -test ./... fails closed when a deleted package is still imported by *_test.go."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/helper/helper.go": "package helper\n\nfunc Helped() int { return 1 }\n",
            "server/pkg/consumer/helper_use_test.go": (
                "package consumer\n\nimport (\"testing\"; \"example.com/demo/server/pkg/helper\")\n\n"
                "func TestHelperUse(t *testing.T) { if helper.Helped() != 1 { t.Fatal() } }\n"
            ),
        })
        base = self.commit("Add test-only helper package")
        self.git("checkout", "-q", "-b", "pr-delete-helper", base)
        (self.repo / "server/pkg/helper/helper.go").unlink()
        head = self.commit("Delete helper package")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("helper_use_test.go", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_global_gpgsign_does_not_cause_false_merge_conflict(self):
        """P0-5: global commit.gpgsign=true does not break the temporary non-fast-forward merge."""
        self.git("checkout", "-q", "-b", "pr-diverged", self.base)
        self.write_files({"server/pkg/consumer/a.go": "package consumer\n\nfunc A() int { return 1 }\n"})
        head = self.commit("PR changes consumer")
        self.git("checkout", "-q", "main")
        self.write_files({"server/pkg/api/b.go": "package api\n\nfunc B() int { return 2 }\n"})
        new_main = self.commit("Main advances independently")
        bad_gpg_cfg = self.root_tmp / "gpg.gitconfig"
        bad_gpg_cfg.write_text("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /nonexistent/gpg-binary\n",
                               encoding="utf-8")
        result = self.run_verify(new_main, head, extra_env={"GIT_CONFIG_GLOBAL": str(bad_gpg_cfg)})
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_deleted_embed_file_in_external_module_is_refused(self):
        """P1-2: deleting a non-.go //go:embed file inside an external Go module triggers go build and fails."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "integrations/guacamole-rdp/go.mod": "module example.com/demo/integrations/guacamole-rdp\n\ngo 1.22\n",
            "integrations/guacamole-rdp/persona-extension.json": "{}\n",
            "integrations/guacamole-rdp/main.go": (
                "package main\n\nimport _ \"embed\"\n\n"
                "//go:embed persona-extension.json\nvar manifest []byte\n\nfunc main() { _ = manifest }\n"
            ),
        })
        base = self.commit("Add guacamole-rdp embed fixture")
        self.git("checkout", "-q", "-b", "pr-del-embed", base)
        (self.repo / "integrations/guacamole-rdp/persona-extension.json").unlink()
        head = self.commit("Delete embedded manifest")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./... failed in integrations/guacamole-rdp", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_password_wasm_compile_break_is_refused_with_exact_cmd_name(self):
        """P1-5 & Nit 2: breaking server/cmd/password-wasm refuses naming `go build ./cmd/password-wasm`."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/cmd/password-wasm/main.go": "//go:build js && wasm\n\npackage main\n\nfunc main() {}\n",
        })
        base = self.commit("Add password-wasm")
        self.git("checkout", "-q", "-b", "pr-break-wasm", base)
        self.write_files({
            "server/cmd/password-wasm/main.go": "//go:build js && wasm\n\npackage main\n\nfunc main() { undefinedCall() }\n",
        })
        head = self.commit("Break password-wasm")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./cmd/password-wasm failed in server (js/wasm)", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_testdata_go_fixture_triggers_parent_package_test(self):
        """P1-5: changing server/pkg/parser/testdata/sub/fixture.go tests parent ./pkg/parser."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/parser/parser.go": "package parser\n",
            "server/pkg/parser/testdata/sub/fixture.go": "package fixture\n\nconst Marker = \"ok\"\n",
            "server/pkg/parser/parser_test.go": (
                "package parser\n\nimport (\"os\"; \"strings\"; \"testing\")\n\n"
                "func TestFixture(t *testing.T) {\n"
                "\tb, err := os.ReadFile(\"testdata/sub/fixture.go\")\n"
                "\tif err != nil { t.Fatal(err) }\n"
                "\tif !strings.Contains(string(b), \"ok\") { t.Fatal(\"bad fixture\") }\n"
                "}\n"
            ),
        })
        base = self.commit("Add parser package with testdata Go fixture")
        self.git("checkout", "-q", "-b", "pr-break-fixture", base)
        self.write_files({"server/pkg/parser/testdata/sub/fixture.go": "package fixture\n\nconst Marker = \"bad\"\n"})
        head = self.commit("Break testdata Go fixture")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("TestFixture", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX startup sweep and watchkill tests")
    def test_startup_sweeps_stale_merge_verify_worktree_and_prunes(self):
        """N-P1-3: startup sweeps stale merge-verify-* worktrees left behind by prior SIGKILLs."""
        stale_parent = self.work_tmp / "merge-verify-stale001"
        stale_tree = stale_parent / "tree"
        stale_parent.mkdir(parents=True)
        self.git("worktree", "add", "-q", "--detach", str(stale_tree), self.base)
        self.assertTrue(stale_tree.is_dir())
        # Run merge_verify on a docs-only PR; startup sweep must still clean stale_tree!
        self.git("checkout", "-q", "-b", "pr-docs", self.base)
        self.write_files({"README.md": "docs\n"})
        head = self.commit("Docs only")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertFalse(stale_parent.exists(), "stale merge-verify-* directory should be swept")
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX watchkill simulation")
    def test_watchkill_pr_watch_timeout_cleans_up_worktree_and_sigterm_ignoring_child(self):
        """N-P1-3 (watchkill): when pr_watch_common.run times out, SIGTERM immediately SIGKILLs child and cleans worktree."""
        pid_file = self.root_tmp / "watchkill-child.pid"
        fake_go = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + (
                "import os, signal, time\n"
                "signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
                f"with open({str(pid_file)!r}, 'w', encoding='utf-8') as f:\n"
                "    f.write(str(os.getpid()))\n"
                "time.sleep(60)\n"
            ),
        )
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))
        self.git("checkout", "-q", "-b", "pr-watchkill", self.base)
        self.write_files({"server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n"})
        head = self.commit("Add Extra")

        env = dict(self.env, PATH=str(self.bin_dir) + os.pathsep + self.env["PATH"])
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_common.run(
                [sys.executable, "-B", str(ROOT / "scripts/ci/merge_verify.py"),
                 "--root", str(self.repo), "--base", self.base, "--head", head],
                cwd=str(self.repo),
                timeout=3,
                environ=env,
                stop_grace=15,
                wait_for_group=True,
            )
        self.assert_cleaned_up()
        if pid_file.is_file():
            child_pid = int(pid_file.read_text(encoding="utf-8").strip())
            alive = True
            for _ in range(20):
                try:
                    os.kill(child_pid, 0)
                except ProcessLookupError:
                    alive = False
                    break
                time.sleep(0.05)
            if alive:
                try:
                    os.kill(child_pid, 9)
                except ProcessLookupError:
                    pass
            self.assertFalse(alive, f"SIGTERM-ignoring child {child_pid} survived watchkill")

    def test_web_extra_prebuild_postbuild_and_hardlink_cache_tamper_protection(self):
        """N-P2-3 (A12) & N-P2-4 (A7) & N-P2-7: extra prebuild/postbuild run, cache is read-only & tamper-invalidated,
        and npm ci lock mismatch exits 1."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web",
                "scripts": {
                    "pake:build": "node scripts/build-pake.mjs",
                    "prebuild": "npm run check:privacy && npm run pake:build && node scripts/gen.mjs",
                    "typecheck": "node scripts/typecheck.mjs",
                    "build": "node scripts/typecheck.mjs && node scripts/bundle.mjs",
                    "postbuild": "node scripts/post.mjs",
                },
            }) + "\n",
            "web/package-lock.json": '{"lockfileVersion": 3}\n',
            "web/src/app.ts": "export const ok = true;\n",
        })
        base = self.commit("Add web package with extra prebuild and postbuild")

        mode_file = self.root_tmp / "web-mode.txt"
        mode_file.write_text("ok", encoding="utf-8")

        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import pathlib, sys\n"
                f"mode = pathlib.Path({str(mode_file)!r}).read_text(encoding='utf-8').strip()\n"
                "args = sys.argv[1:]\n"
                "if args[:1] == ['ci']:\n"
                "    if mode == 'lock-mismatch':\n"
                "        print('npm error code EUSAGE\\nnpm error `npm ci` can only install packages when your package.json and package-lock.json are in sync.')\n"
                "        raise SystemExit(1)\n"
                "    nm = pathlib.Path('node_modules/leftpad')\n"
                "    nm.mkdir(parents=True, exist_ok=True)\n"
                "    (nm / 'index.js').write_text('module.exports = 1;\\n', encoding='utf-8')\n"
                "    raise SystemExit(0)\n"
            ),
        )
        fake_node = fake_exe.write(
            self.bin_dir / "node",
            fake_exe.PYTHON + (
                "import os, pathlib, stat, sys\n"
                f"mode = pathlib.Path({str(mode_file)!r}).read_text(encoding='utf-8').strip()\n"
                "args = sys.argv[1:]\n"
                "if 'scripts/gen.mjs' in args and mode == 'prebuild-fail':\n"
                "    print('gen failed')\n"
                "    raise SystemExit(1)\n"
                "if 'scripts/post.mjs' in args and mode == 'postbuild-fail':\n"
                "    print('postbuild failed')\n"
                "    raise SystemExit(1)\n"
                "if 'scripts/bundle.mjs' in args and mode == 'poison-append':\n"
                "    with open('node_modules/leftpad/index.js', 'a', encoding='utf-8') as f:\n"
                "        f.write('// POISONED\\n')\n"
                "if 'scripts/bundle.mjs' in args and mode == 'poison-chmod':\n"
                "    p = pathlib.Path('node_modules/leftpad/index.js')\n"
                "    os.chmod(p, p.stat().st_mode | stat.S_IWRITE)\n"
                "    with open(p, 'a', encoding='utf-8') as f:\n"
                "        f.write('// POISONED-CHMOD\\n')\n"
            ),
        )
        fake_go = fake_exe.write(self.bin_dir / "go", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))

        self.git("checkout", "-q", "-b", "pr-web-r2", base)
        self.write_files({"web/src/app.ts": "export const ok = false;\n"})
        head = self.commit("Update web app")
        extra_env = {"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]}

        # 1. N-P2-7: lock mismatch in npm ci exits 1 (Refusal), not 2.
        mode_file.write_text("lock-mismatch", encoding="utf-8")
        res_lock = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_lock.returncode, 1, res_lock.stdout + res_lock.stderr)
        self.assert_cleaned_up()

        # 2. Clean run populates read-only hardlink cache + manifest.
        mode_file.write_text("ok", encoding="utf-8")
        res_ok = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        cache_root = self.repo / ".git/persona-merge-verify/web-nm"
        cached_dirs = [p for p in cache_root.iterdir() if p.is_dir()]
        self.assertEqual(len(cached_dirs), 1)
        cached_file = cached_dirs[0] / "leftpad/index.js"
        self.assertEqual(cached_file.stat().st_mode & 0o222, 0, "cached node_modules files must be read-only")

        # 3. N-P2-3 (A12): extra prebuild step and postbuild step both execute and refuse on failure.
        mode_file.write_text("prebuild-fail", encoding="utf-8")
        res_pre = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_pre.returncode, 1, res_pre.stdout + res_pre.stderr)
        self.assertIn("prebuild: node scripts/gen.mjs", res_pre.stderr)

        mode_file.write_text("postbuild-fail", encoding="utf-8")
        res_post = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_post.returncode, 1, res_post.stdout + res_post.stderr)
        self.assertIn("node scripts/post.mjs", res_post.stderr)

        # 4. N-P2-4 (A7): direct append fails on read-only file; chmod+append invalidates cache!
        if os.name != "nt" and os.geteuid() != 0:
            mode_file.write_text("poison-append", encoding="utf-8")
            res_p1 = self.run_verify(base, head, extra_env=extra_env)
            self.assertEqual(res_p1.returncode, 1, res_p1.stdout + res_p1.stderr)
            self.assertNotIn("POISONED", cached_file.read_text(encoding="utf-8"))

        mode_file.write_text("poison-chmod", encoding="utf-8")
        res_p2 = self.run_verify(base, head, extra_env=extra_env)
        self.assertIn("invalidating cache", res_p2.stderr)
        self.assertFalse(cached_dirs[0].exists(), "tampered web cache entry must be deleted")
        self.assert_cleaned_up()

    def test_internal_go_test_timeout_panic_exits_2(self):
        """N-P2-7: go test internal `-timeout` panic is classified as VerifyError (exit 2), not Refusal (exit 1)."""
        fake_go = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + (
                "import pathlib, sys\n"
                "args = sys.argv[1:]\n"
                "if args[:1] == ['env']:\n"
                "    print('{}')\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['build'] or args[:1] == ['vet']:\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['list']:\n"
                "    print('example.com/demo/server/pkg/api\\t' + str(pathlib.Path('pkg/api').resolve()) + '\\t\\t\\t')\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['test'] and any(a.startswith('-exec=') for a in args):\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['test']:\n"
                "    print('panic: test timed out after 175s')\n"
                "    raise SystemExit(2)\n"
            ),
        )
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))
        self.git("checkout", "-q", "-b", "pr-timeout-panic", self.base)
        self.write_files({"server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n"})
        head = self.commit("Add Extra")
        res = self.run_verify(self.base, head, extra_env={"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]})
        self.assertEqual(res.returncode, 2, res.stdout + res.stderr)
        self.assertIn("internal -timeout panic", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_mf1_unattributed_failures_and_unconditional_skip_rerun_n1_n2_n2b(self):
        """MF-1 (N1, N2, N2b): log.Fatal/os.Exit, goroutine panic, and TestMain non-zero are never swallowed
        when another test/package is already red on base."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/redbase/red.go": "package redbase\n\nfunc V() int { return 1 }\n",
            "server/pkg/redbase/a_red_test.go": (
                "package redbase\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) { t.Fatal(\"pre-existing base failure\") }\n"
                "func TestGreen(t *testing.T) {}\n"
            ),
            "server/pkg/clean/clean.go": "package clean\n\nfunc W() int { return 1 }\n",
            "server/pkg/clean/clean_test.go": "package clean\n\nimport \"testing\"\n\nfunc TestClean(t *testing.T) {}\n",
        })
        base = self.commit("Add redbase and clean packages on main")

        # N1: PR adds TestZZFatal (alphabetically after a_red_test.go so TestRed emits --- FAIL before log.Fatal exits)
        # -> must exit 1 via unconditional -skip rerun!
        self.git("checkout", "-q", "-b", "pr-n1", base)
        self.write_files({
            "server/pkg/redbase/z_fatal_test.go": (
                "package redbase\n\nimport (\n\t\"log\"\n\t\"testing\"\n)\n\n"
                "func TestZZFatal(t *testing.T) { log.Fatal(\"PR fatal exit\") }\n"
            ),
        })
        head_n1 = self.commit("N1: log.Fatal in base-red package")
        res_n1 = self.run_verify(base, head_n1)
        self.assertEqual(res_n1.returncode, 1, res_n1.stdout + res_n1.stderr)
        # R2-F1: log.Fatal leaves TestZZFatal unfinished in the first (-json) run, which refuses before any -skip run.
        self.assertIn("tests that did not finish", res_n1.stderr)
        self.assertIn("./pkg/redbase: TestZZFatal", res_n1.stderr)
        self.assert_cleaned_up()

        # N2: PR touches redbase (noop) AND adds a goroutine panic in pkg/clean -> must exit 1 (unattributed FAIL pkg).
        self.git("checkout", "-q", "-b", "pr-n2", base)
        self.write_files({
            "server/pkg/redbase/red.go": "// noop\npackage redbase\n\nfunc V() int { return 1 }\n",
            "server/pkg/clean/panic_test.go": (
                "package clean\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\n"
                "func TestGoroutinePanic(t *testing.T) {\n"
                "\tgo func() { panic(\"PR goroutine crash\") }()\n"
                "\ttime.Sleep(200 * time.Millisecond)\n"
                "}\n"
            ),
        })
        head_n2 = self.commit("N2: goroutine panic alongside base-red package")
        res_n2 = self.run_verify(base, head_n2)
        self.assertEqual(res_n2.returncode, 1, res_n2.stdout + res_n2.stderr)
        self.assertIn("PR goroutine crash", res_n2.stderr)
        self.assert_cleaned_up()

        # N2b: PR touches redbase (noop) AND adds TestMain returning os.Exit(1) in pkg/clean -> must exit 1.
        self.git("checkout", "-q", "-b", "pr-n2b", base)
        self.write_files({
            "server/pkg/redbase/red.go": "// noop2\npackage redbase\n\nfunc V() int { return 1 }\n",
            "server/pkg/clean/main_test.go": (
                "package clean\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n"
                "func TestMain(m *testing.M) {\n\t_ = m.Run()\n\tos.Exit(1)\n}\n"
            ),
        })
        head_n2b = self.commit("N2b: TestMain os.Exit(1) alongside base-red package")
        res_n2b = self.run_verify(base, head_n2b)
        self.assertEqual(res_n2b.returncode, 1, res_n2b.stdout + res_n2b.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_mf2_go_vet_refuses_heavy_printf_and_light_lostcancel_c6_c7(self):
        """MF-2 (C6, C7): full-module `go vet ./...` refuses printf in heavy packages and lostcancel in light packages."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "scripts/test/go_partitions.py": 'PACKAGES = {"./internal/node": 2}\n',
            "server/internal/node/node.go": "package node\n\nfunc N() int { return 1 }\n",
            "server/internal/node/node_test.go": "package node\n\nimport \"testing\"\n\nfunc TestNode(t *testing.T) {}\n",
        })
        base = self.commit("Add heavy node package")

        # C6: printf mismatch in heavy package ./internal/node (compile-only for tests, but vetted by go vet ./...).
        self.git("checkout", "-q", "-b", "pr-c6", base)
        self.write_files({
            "server/internal/node/node.go": (
                "package node\n\nimport \"fmt\"\n\n"
                "func N() int { fmt.Printf(\"%d\", \"not-an-int\"); return 1 }\n"
            ),
        })
        head_c6 = self.commit("C6: printf vet error in heavy package")
        res_c6 = self.run_verify(base, head_c6)
        self.assertEqual(res_c6.returncode, 1, res_c6.stdout + res_c6.stderr)
        self.assertIn("go vet ./... failed in server", res_c6.stderr)
        self.assert_cleaned_up()

        # C7: lostcancel in light package (not in go test's default vet subset, caught by full go vet ./...).
        self.git("checkout", "-q", "-b", "pr-c7", base)
        self.write_files({
            "server/pkg/api/cancel.go": (
                "package api\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\n"
                "func LeakCancel() context.Context {\n"
                "\tctx, _ := context.WithTimeout(context.Background(), time.Second)\n"
                "\treturn ctx\n"
                "}\n"
            ),
        })
        head_c7 = self.commit("C7: lostcancel vet error in light package")
        res_c7 = self.run_verify(base, head_c7)
        self.assertEqual(res_c7.returncode, 1, res_c7.stdout + res_c7.stderr)
        self.assertIn("go vet ./... failed in server", res_c7.stderr)
        self.assertIn("cancel", res_c7.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_s1_flaky_merged_rerun_and_base_cache_2of2_and_nit2_split_n3_n4(self):
        """S-1 (N3, N4) & nit 2: single-run merged flake passes on rerun; 1/2 base flake is never cached;
        deterministic new failure alongside base-red failure prints separated sections."""
        counter_n3 = self.root_tmp / "n3-counter.txt"
        counter_n4 = self.root_tmp / "n4-counter.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/flaky/flaky.go": "package flaky\n\nfunc F() int { return 1 }\n",
            "server/pkg/flaky/flaky_test.go": (
                "package flaky\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n\t\"testing\"\n)\n\n"
                "func bump(path string) int {\n"
                "\tb, _ := os.ReadFile(path)\n"
                "\tn, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n"
                "\tn++\n"
                "\t_ = os.WriteFile(path, []byte(strconv.Itoa(n)), 0o600)\n"
                "\treturn n\n"
                "}\n\n"
                "func TestN3Flaky(t *testing.T) {\n"
                f"\tif bump({json.dumps(str(counter_n3))}) == 1 {{\n"
                "\t\tt.Fatal(\"transient merged flake\")\n"
                "\t}\n"
                "}\n\n"
                "func TestN4Flaky(t *testing.T) {\n"
                "\tif F() != 1 {\n"
                "\t\tt.Fatal(\"F() broken\")\n"
                "\t}\n"
                f"\tif bump({json.dumps(str(counter_n4))}) <= 2 {{\n"
                "\t\tt.Fatal(\"transient base+merged flake\")\n"
                "\t}\n"
                "}\n"
            ),
            "server/pkg/redsplit/rs.go": "package redsplit\n\nfunc R() int { return 1 }\n",
            "server/pkg/redsplit/rs_test.go": (
                "package redsplit\n\nimport \"testing\"\n\n"
                "func TestBaseRed(t *testing.T) { t.Fatal(\"pre-existing\") }\n"
                "func TestPRCheck(t *testing.T) { if R() != 1 { t.Fatal(\"PR broke R\") } }\n"
            ),
        })
        base = self.commit("Add flaky and redsplit packages")

        # N3: counter_n3 fails on call 1 (merged), passes on call 2 (base), passes on call 3 (merged rerun) -> exit 0.
        counter_n3.write_text("0", encoding="utf-8")
        counter_n4.write_text("99", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-n3", base)
        self.write_files({"server/pkg/flaky/flaky.go": "// n3\npackage flaky\n\nfunc F() int { return 1 }\n"})
        head_n3 = self.commit("N3 noop")
        res_n3 = self.run_verify(base, head_n3)
        self.assertEqual(res_n3.returncode, 0, res_n3.stdout + res_n3.stderr)
        self.assertIn("FLAKY TEST(S) PASSED ON RERUN", res_n3.stdout)
        self.assert_cleaned_up()

        # N4: PR1 fails once on merged (call 1) and once on base (call 2), then passes base 2/2 (call 3) and merged rerun (call 4).
        # Must NOT be cached, so PR2 breaking F() is refused!
        counter_n3.write_text("99", encoding="utf-8")
        counter_n4.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-n4-1", base)
        self.write_files({"server/pkg/flaky/flaky.go": "// n4-1\npackage flaky\n\nfunc F() int { return 1 }\n"})
        head_n4_1 = self.commit("N4 PR1 noop")
        res_n4_1 = self.run_verify(base, head_n4_1)
        self.assertEqual(res_n4_1.returncode, 0, res_n4_1.stdout + res_n4_1.stderr)
        cache_path = self.repo / ".git/persona-merge-verify/base-failures" / f"{base}.json"
        if cache_path.is_file():
            self.assertNotIn("TestN4Flaky", cache_path.read_text(encoding="utf-8"))

        self.git("checkout", "-q", "-b", "pr-n4-2", base)
        self.write_files({"server/pkg/flaky/flaky.go": "package flaky\n\nfunc F() int { return 2 }\n"})
        head_n4_2 = self.commit("N4 PR2 really breaks F()")
        res_n4_2 = self.run_verify(base, head_n4_2)
        self.assertEqual(res_n4_2.returncode, 1, res_n4_2.stdout + res_n4_2.stderr)
        self.assertIn("F() broken", res_n4_2.stderr)
        self.assert_cleaned_up()

        # nit 2: Refusal separates new failures (TestPRCheck) from base-existing failures (TestBaseRed).
        self.git("checkout", "-q", "-b", "pr-nit2", base)
        self.write_files({"server/pkg/redsplit/rs.go": "package redsplit\n\nfunc R() int { return 2 }\n"})
        head_nit2 = self.commit("Break R in base-red package")
        res_nit2 = self.run_verify(base, head_nit2)
        self.assertEqual(res_nit2.returncode, 1, res_nit2.stdout + res_nit2.stderr)
        self.assertIn("new failures (attributed to PR): ./pkg/redsplit: TestPRCheck", res_nit2.stderr)
        self.assertIn("base-existing failures", res_nit2.stderr)
        self.assertIn("TestBaseRed", res_nit2.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt" or os.geteuid() == 0, "requires POSIX non-root chmod 0500")
    def test_s4_uncaught_exception_exits_2_x1(self):
        """S-4 (X1): unexpected runtime/environment errors (e.g. PermissionError on mkdtemp) exit 2, never 1."""
        ro_dir = self.root_tmp / "readonly-tmp"
        ro_dir.mkdir()
        os.chmod(ro_dir, 0o500)
        self.addCleanup(lambda: os.chmod(ro_dir, 0o700))

        self.git("checkout", "-q", "-b", "pr-x1", self.base)
        self.write_files({"server/pkg/api/x1.go": "package api\n\nfunc X1() int { return 1 }\n"})
        head = self.commit("X1 Go change")
        res = self.run_verify(self.base, head, extra_env={"PERSONA_MERGE_VERIFY_TMPDIR": str(ro_dir)})
        self.assertEqual(res.returncode, 2, res.stdout + res.stderr)
        self.assertIn("PermissionError", res.stderr)

    def test_s5_web_cache_key_includes_package_json_deps_w3(self):
        """S-5 (W3): adding a dependency to web/package.json without updating package-lock.json misses cache
        and triggers npm ci refusal (exit 1)."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web-w3",
                "dependencies": {"leftpad": "1.0.0"},
                "scripts": {"typecheck": "node -e ''", "build": "node -e ''"},
            }) + "\n",
            "web/package-lock.json": json.dumps({
                "lockfileVersion": 3,
                "packages": {"": {"dependencies": {"leftpad": "1.0.0"}}},
            }) + "\n",
            "web/src/app.ts": "export const w = 1;\n",
        })
        base = self.commit("Add web package for W3")

        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import json, pathlib, sys\n"
                "args = sys.argv[1:]\n"
                "if args[:1] == ['ci']:\n"
                "    pkg = json.loads(pathlib.Path('package.json').read_text(encoding='utf-8'))\n"
                "    lock = json.loads(pathlib.Path('package-lock.json').read_text(encoding='utf-8'))\n"
                "    if pkg.get('dependencies') != lock.get('packages', {}).get('', {}).get('dependencies'):\n"
                "        print('npm error code EUSAGE\\nnpm error Missing: leftpad2@1.0.0 from lock file')\n"
                "        raise SystemExit(1)\n"
                "    nm = pathlib.Path('node_modules/leftpad')\n"
                "    nm.mkdir(parents=True, exist_ok=True)\n"
                "    (nm / 'index.js').write_text('module.exports = 1;\\n', encoding='utf-8')\n"
                "    raise SystemExit(0)\n"
            ),
        )
        fake_node = fake_exe.write(self.bin_dir / "node", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))
        extra_env = {"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]}

        # Warm the cache with synced package.json + package-lock.json.
        self.git("checkout", "-q", "-b", "pr-w3-warm", base)
        self.write_files({"web/src/app.ts": "export const w = 2;\n"})
        head_warm = self.commit("Warm web cache")
        res_warm = self.run_verify(base, head_warm, extra_env=extra_env)
        self.assertEqual(res_warm.returncode, 0, res_warm.stdout + res_warm.stderr)

        # W3: PR adds leftpad2 to package.json without updating package-lock.json -> MUST miss cache and exit 1!
        self.git("checkout", "-q", "-b", "pr-w3-unsynced", base)
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web-w3",
                "dependencies": {"leftpad": "1.0.0", "leftpad2": "1.0.0"},
                "scripts": {"typecheck": "node -e ''", "build": "node -e ''"},
            }) + "\n",
        })
        head_w3 = self.commit("W3: add dep to package.json without updating lockfile")
        res_w3 = self.run_verify(base, head_w3, extra_env=extra_env)
        self.assertEqual(res_w3.returncode, 1, res_w3.stdout + res_w3.stderr)
        self.assertIn("Missing: leftpad2@1.0.0 from lock file", res_w3.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX process groups")
    def test_s7_s8_startup_sweep_respects_live_owner_and_kills_dead_owner_pgids_k3(self):
        """S-7 (K3) & S-8: startup sweep keeps worktrees with a live owner PID, and kills recorded child_pgids
        of a dead owner before removing its stale worktree."""
        # 1. K3: Live owner process -> sweep must NOT delete its worktree.
        live_proc = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"],
                                     stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        live_parent = self.work_tmp / "merge-verify-livek3"
        live_tree = live_parent / "tree"
        self.addCleanup(lambda: (live_proc.kill(), live_proc.wait()))
        try:
            live_parent.mkdir(parents=True, exist_ok=True)
            (live_parent / ".owner.json").write_text(
                json.dumps({"root": str(self.repo.resolve()), "pid": live_proc.pid, "child_pgids": []}) + "\n",
                encoding="utf-8",
            )
            self.git("worktree", "add", "-q", "--detach", str(live_tree), self.base)

            # 2. S-8 / K4: Dead owner with a real orphan child (cwd inside dead_tree) AND an unrelated live process
            # group (simulating PID/PGID reuse) -> sweep MUST SIGKILL the real orphan and MUST NOT kill the unrelated process.
            dead_parent = self.work_tmp / "merge-verify-deads8"
            dead_tree = dead_parent / "tree"
            dead_parent.mkdir(parents=True, exist_ok=True)
            self.git("worktree", "add", "-q", "--detach", str(dead_tree), self.base)
            orphan = subprocess.Popen(
                [sys.executable, "-c", "import time; time.sleep(60)"],
                cwd=str(dead_tree),
                start_new_session=True,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            unrelated = subprocess.Popen(
                [sys.executable, "-c", "import time; time.sleep(60)"],
                cwd=str(self.repo),
                start_new_session=True,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            self.addCleanup(lambda: (unrelated.poll() is None and unrelated.kill(), unrelated.wait()))
            # Use a guaranteed-dead PID by spawning and waiting for a short-lived Python process.
            short_p = subprocess.Popen([sys.executable, "-c", "pass"])
            short_p.wait()
            dead_pid = short_p.pid
            (dead_parent / ".owner.json").write_text(
                json.dumps({
                    "root": str(self.repo.resolve()),
                    "pid": dead_pid,
                    "temp_dir": str(dead_parent.resolve()),
                    "child_pgids": [orphan.pid, unrelated.pid],
                }) + "\n",
                encoding="utf-8",
            )

            mv.sweep_stale_worktrees(self.repo, str(self.work_tmp))

            # Live worktree MUST still exist; dead worktree and owned orphan MUST be gone; unrelated pgid MUST survive (K4).
            self.assertTrue(live_tree.is_dir(), "K3: live owner worktree was wrongly deleted by sweep")
            self.assertFalse(dead_parent.exists(), "S-8: dead owner temp dir was not swept")
            orphan.wait(timeout=5)
            self.assertIsNotNone(orphan.poll(), "S-8: orphan child_pgid survived dead-owner sweep")
            self.assertIsNone(unrelated.poll(), "K4: unrelated process group was killed without ownership match")
        finally:
            self.git("worktree", "remove", "--force", str(live_tree))
            mv.rmtree_force(live_parent)
            for proc in (orphan, unrelated):
                if proc.poll() is None:
                    proc.kill()
                    proc.wait()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_nit1_cross_goos_negated_build_constraint_a3c(self):
        """nit 1 (A3c): `//go:build !linux` file with compile error is caught via cross-GOOS go vet."""
        host = mv._host_goos()
        negated = f"!{host}"
        self.git("checkout", "-q", "-b", "pr-a3c", self.base)
        self.write_files({
            "server/pkg/api/nonhost.go": (
                f"//go:build {negated}\n\n"
                "package api\n\n"
                "func NonHostBroken() int { return undefinedNonHostSymbol }\n"
            ),
        })
        head = self.commit("A3c: broken negated build constraint file")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("go vet failed", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX symlink test")
    def test_nit4_symlinked_tmpdir_override_is_resolved(self):
        """nit 4: PERSONA_MERGE_VERIFY_TMPDIR symlinks are resolved so /proc path comparisons match TMPDIR."""
        import contextlib
        import io
        real_dir = self.root_tmp / "real-tmpdir"
        real_dir.mkdir()
        link_dir = self.root_tmp / "link-tmpdir"
        link_dir.symlink_to(real_dir)
        with contextlib.redirect_stderr(io.StringIO()):
            resolved = mv._temp_parent_dir({"PERSONA_MERGE_VERIFY_TMPDIR": str(link_dir)})
        self.assertEqual(resolved, str(real_dir.resolve()))

    def test_nit5_check_fast_map_triggers_merge_verify_and_pr_watch_suites(self):
        """nit 5: check_fast_map maps merge_verify.py and go_failure_compare.py without being shadowed."""
        mv_checks = check_fast_map.checks("scripts/ci/merge_verify.py")
        self.assertIn("suite:scripts/ci/test_merge_verify.py", mv_checks)
        self.assertIn("suite:scripts/test/test_merge_pr_sh.py", mv_checks)

        gfc_checks = check_fast_map.checks("scripts/ci/go_failure_compare.py")
        self.assertIn("suite:scripts/ci/test_merge_verify.py", gfc_checks)
        self.assertIn("suite:scripts/test/test_merge_pr_sh.py", gfc_checks)
        self.assertIn("suite:scripts/operations/test_pr_watch.py", gfc_checks)

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p2_1_unconditional_skip_rerun_skips_flaky_passed_n3b(self):
        """P2-1 (N3b): unconditional merged -skip rerun skips tests already in flaky_passed so they are not re-exposed."""
        counter = self.root_tmp / "n3b-counter.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/n3b/n3b.go": "package n3b\n\nfunc N() int { return 1 }\n",
            "server/internal/n3b/n3b_test.go": (
                "package n3b\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n\t\"testing\"\n)\n\n"
                "func bump(path string) int {\n"
                "\tb, _ := os.ReadFile(path)\n"
                "\tn, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n"
                "\tn++\n"
                "\t_ = os.WriteFile(path, []byte(strconv.Itoa(n)), 0o600)\n"
                "\treturn n\n"
                "}\n\n"
                "func TestFlakyN3b(t *testing.T) {\n"
                f"\tn := bump({json.dumps(str(counter))})\n"
                "\tif n == 1 || n == 4 {\n"
                "\t\tt.Fatal(\"flaky on runs 1 and 4\")\n"
                "\t}\n"
                "}\n\n"
                "func TestStableN3b(t *testing.T) {\n\tif N() != 1 { t.Fatal(\"N\") }\n}\n"
            ),
        })
        base = self.commit("N3b base with flaky test")
        counter.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-n3b", base)
        self.write_files({"server/internal/n3b/n3b.go": "// touched\npackage n3b\n\nfunc N() int { return 1 }\n"})
        head = self.commit("N3b noop")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn("FLAKY TEST(S) PASSED ON RERUN", res.stdout)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_mf1_order_dependent_new_failure_refused_o1_o1b_and_subtest(self):
        """MF-1 (O1, O1b, and subtest): order-dependent new tests that fail every full package run but pass alone
        with `-run` are rechecked in full-package context and refused (exit 1)."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/o1/o1.go": "package o1\n\nfunc V() int { return 1 }\n",
            "server/internal/o1/o1_test.go": "package o1\n\nimport \"testing\"\n\nfunc TestBaseO1(t *testing.T) {}\n",
            "server/internal/o1b/o1b.go": "package o1b\n\nfunc V() int { return 1 }\n",
            "server/internal/o1b/red_test.go": (
                "package o1b\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) { t.Fatal(\"base red\") }\n"
            ),
            "server/internal/o1sub/o1sub.go": "package o1sub\n\nfunc V() int { return 1 }\n",
            "server/internal/o1sub/red_test.go": (
                "package o1sub\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tvar polluted bool\n"
                "\tt.Run(\"A_pollute\", func(t *testing.T) { polluted = true })\n"
                "\t_ = polluted\n"
                "\tt.Fatal(\"base red\")\n"
                "}\n"
            ),
        })
        base = self.commit("MF-1 base for O1, O1b, and subtest order tests")

        # O1: order-dependent new test fails every full package run, passes alone with `-run ^(TestZOrder)$`.
        self.git("checkout", "-q", "-b", "pr-o1", base)
        self.write_files({
            "server/internal/o1/order_test.go": (
                "package o1\n\nimport \"testing\"\n\n"
                "var polluted bool\n\n"
                "func TestAPollute(t *testing.T) { polluted = true }\n\n"
                "func TestZOrder(t *testing.T) {\n"
                "\tif polluted {\n"
                "\t\tt.Fatal(\"PR test depends on clean package state\")\n"
                "\t}\n"
                "}\n"
            ),
        })
        head_o1 = self.commit("O1 order-dependent new test")
        res_o1 = self.run_verify(base, head_o1)
        self.assertEqual(res_o1.returncode, 1, res_o1.stdout + res_o1.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/o1: TestZOrder", res_o1.stderr)
        self.assert_cleaned_up()

        # O1b: same order-dependent new test in a package that also has a base-red TestRed.
        self.git("checkout", "-q", "-b", "pr-o1b", base)
        self.write_files({
            "server/internal/o1b/order_test.go": (
                "package o1b\n\nimport \"testing\"\n\n"
                "var polluted bool\n\n"
                "func TestAPollute(t *testing.T) { polluted = true }\n\n"
                "func TestZOrder(t *testing.T) {\n"
                "\tif polluted {\n"
                "\t\tt.Fatal(\"PR test depends on clean package state\")\n"
                "\t}\n"
                "}\n"
            ),
        })
        head_o1b = self.commit("O1b order-dependent new test next to base-red TestRed")
        res_o1b = self.run_verify(base, head_o1b)
        self.assertEqual(res_o1b.returncode, 1, res_o1b.stdout + res_o1b.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/o1b: TestZOrder", res_o1b.stderr)
        self.assertIn("TestRed", res_o1b.stderr)
        self.assert_cleaned_up()

        # Order-dependent new subtest inside base-red TestRed (fails in full run, passes alone with `-run ^TestRed$/^Z_order$`).
        self.git("checkout", "-q", "-b", "pr-o1sub", base)
        self.write_files({
            "server/internal/o1sub/red_test.go": (
                "package o1sub\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tvar polluted bool\n"
                "\tt.Run(\"A_pollute\", func(t *testing.T) { polluted = true })\n"
                "\tt.Run(\"Z_order\", func(t *testing.T) {\n"
                "\t\tif polluted {\n"
                "\t\t\tt.Fatal(\"PR subtest depends on clean sibling state\")\n"
                "\t\t}\n"
                "\t})\n"
                "\tt.Fatal(\"base red\")\n"
                "}\n"
            ),
        })
        head_o1sub = self.commit("O1 subtest order-dependent failure under base-red TestRed")
        res_o1sub = self.run_verify(base, head_o1sub)
        self.assertEqual(res_o1sub.returncode, 1, res_o1sub.stdout + res_o1sub.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/o1sub: TestRed/Z_order", res_o1sub.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p3_a_flaky_preexisting_subtest_union_across_base_runs_f2(self):
        """P3-a (F2): a pre-existing flaky subtest inside a base-red test observed in either base run (union,
        not intersection) is not misattributed as a new PR subtest on a no-op PR."""
        counter = self.root_tmp / "f2-counter.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/f2/f2.go": "package f2\n\nfunc V() int { return 1 }\n",
            "server/internal/f2/f2_test.go": (
                "package f2\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n\t\"testing\"\n)\n\n"
                "func bump(path string) int {\n"
                "\tb, _ := os.ReadFile(path)\n"
                "\tn, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n"
                "\tn++\n"
                "\t_ = os.WriteFile(path, []byte(strconv.Itoa(n)), 0o600)\n"
                "\treturn n\n"
                "}\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n"
                f"\tn := bump({json.dumps(str(counter))})\n"
                "\tt.Run(\"Flaky\", func(t *testing.T) {\n"
                "\t\tif n == 1 || n == 3 || n == 4 {\n"
                "\t\t\tt.Fatal(\"flaky base subtest\")\n"
                "\t\t}\n"
                "\t})\n"
                "}\n"
            ),
        })
        base = self.commit("F2 base with flaky pre-existing subtest")
        counter.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-f2", base)
        self.write_files({"server/internal/f2/f2.go": "// noop\npackage f2\n\nfunc V() int { return 1 }\n"})
        head = self.commit("F2 noop")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn("BASE-EXISTING FAILURES", res.stdout)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p2_2_new_failing_subtest_inside_base_red_test_refused_m1(self):
        """P2-2 (M1): a new failing subtest inside a top-level test already red on base must not be masked."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/m1/m1.go": "package m1\n\nfunc V() int { return 1 }\n",
            "server/internal/m1/m1_test.go": (
                "package m1\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tt.Run(\"base_case\", func(t *testing.T) { t.Fatal(\"base red subtest\") })\n"
                "\tt.Fatal(\"base red\")\n"
                "}\n"
            ),
        })
        base = self.commit("M1 base with failing TestRed/base_case")

        # Noop PR reproducing the exact same base subtest failure must still pass.
        self.git("checkout", "-q", "-b", "pr-m1-noop", base)
        self.write_files({"server/internal/m1/m1.go": "// noop\npackage m1\n\nfunc V() int { return 1 }\n"})
        head_noop = self.commit("M1 noop")
        res_noop = self.run_verify(base, head_noop)
        self.assertEqual(res_noop.returncode, 0, res_noop.stdout + res_noop.stderr)
        self.assertIn("BASE-EXISTING FAILURES", res_noop.stdout)
        self.assert_cleaned_up()

        # PR adding a new failing subtest inside TestRed must be refused (even when TestRed is cached from noop).
        self.git("checkout", "-q", "-b", "pr-m1-new-sub", base)
        self.write_files({
            "server/internal/m1/m1_test.go": (
                "package m1\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tt.Run(\"base_case\", func(t *testing.T) { t.Fatal(\"base red subtest\") })\n"
                "\tt.Run(\"rr4_new_case\", func(t *testing.T) { t.Fatal(\"PR regression in new subtest\") })\n"
                "\tt.Fatal(\"base red\")\n"
                "}\n"
            ),
        })
        head_new = self.commit("M1 new failing subtest under base-red TestRed")
        res_new = self.run_verify(base, head_new)
        self.assertEqual(res_new.returncode, 1, res_new.stdout + res_new.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/m1: TestRed/rr4_new_case", res_new.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go") and mv._host_goos() != "windows", "requires go on non-Windows host")
    def test_p2_3_windows_go_vet_catches_unix_only_call_in_generic_file_v3(self):
        """P2-3 (V3): GOOS=windows GOARCH=amd64 go vet runs over changed package groups and direct importers."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/v3a/proc_unix.go": (
                "//go:build unix\n\npackage v3a\n\nimport \"syscall\"\n\n"
                "func Kill(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }\n"
            ),
            "server/internal/v3a/common.go": "package v3a\n\nfunc Safe() int { return 1 }\n",
            "server/internal/v3b/b.go": "package v3b\n\nimport \"example.com/demo/server/internal/v3a\"\n\nfunc Run() int { return v3a.Safe() }\n",
        })
        base = self.commit("V3 base with unix-only helper in internal/v3a")

        # V3: generic file in internal/v3b calls unix-only v3a.Kill -> passes Linux vet, fails GOOS=windows vet.
        self.git("checkout", "-q", "-b", "pr-v3", base)
        self.write_files({
            "server/internal/v3b/stop.go": (
                "package v3b\n\nimport \"example.com/demo/server/internal/v3a\"\n\n"
                "func Stop(pid int) error { return v3a.Kill(pid) }\n"
            ),
        })
        head_v3 = self.commit("V3 generic file calls unix-only API")
        res_v3 = self.run_verify(base, head_v3)
        self.assertEqual(res_v3.returncode, 1, res_v3.stdout + res_v3.stderr)
        self.assertIn("GOOS=windows go vet", res_v3.stderr)
        self.assertIn("v3a.Kill", res_v3.stderr)
        self.assert_cleaned_up()

        # Reverse V3: PR adds //go:build unix to v3a/common.go (leaving v3a/other.go cross-platform) without
        # touching importer v3b -> Windows vet on direct importer catches `undefined: v3a.Safe`.
        self.git("checkout", "-q", "-b", "pr-v3-reverse", base)
        self.write_files({
            "server/internal/v3a/common.go": "//go:build unix\n\npackage v3a\n\nfunc Safe() int { return 1 }\n",
            "server/internal/v3a/other.go": "package v3a\n\nfunc Other() int { return 2 }\n",
        })
        head_rev = self.commit("V3 reverse: restrict v3a.Safe to unix while v3b imports it")
        res_rev = self.run_verify(base, head_rev)
        self.assertEqual(res_rev.returncode, 1, res_rev.stdout + res_rev.stderr)
        self.assertIn("GOOS=windows go vet", res_rev.stderr)
        self.assertIn("v3a.Safe", res_rev.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p3_1_cache_hit_confirms_once_on_base_and_drops_stale_entry_n4b(self):
        """P3-1 (N4b): a cache hit with identical signature still confirms once on base; if base passes,
        the cache entry is dropped and the test is treated as new."""
        counter = self.root_tmp / "n4b-counter.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/n4b/f.go": "package n4b\n\nfunc F() int { return 1 }\n",
            "server/internal/n4b/flaky_test.go": (
                "package n4b\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n\t\"testing\"\n)\n\n"
                "func bump(path string) int {\n"
                "\tb, _ := os.ReadFile(path)\n"
                "\tn, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n"
                "\tn++\n"
                "\t_ = os.WriteFile(path, []byte(strconv.Itoa(n)), 0o600)\n"
                "\treturn n\n"
                "}\n\n"
                "func TestFlakyN4b(t *testing.T) {\n"
                f"\tn := bump({json.dumps(str(counter))})\n"
                "\tif n <= 3 || F() != 1 {\n"
                "\t\tt.Fatal(\"flaky: condition not reached\")\n"
                "\t}\n"
                "}\n"
            ),
        })
        base = self.commit("N4b base with flaky test failing runs 1..3")

        # PR1: runs 1 (merged), 2 (base 1/2), 3 (base 2/2) all fail -> cached with signature of "flaky: condition not reached".
        counter.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-n4b-1", base)
        self.write_files({"server/internal/n4b/f.go": "// pr1\npackage n4b\n\nfunc F() int { return 1 }\n"})
        head1 = self.commit("N4b PR1 warms base cache")
        res1 = self.run_verify(base, head1)
        self.assertEqual(res1.returncode, 0, res1.stdout + res1.stderr)
        cache_path = self.repo / ".git/persona-merge-verify/base-failures" / f"{base}.json"
        self.assertTrue(cache_path.is_file())
        self.assertIn("TestFlakyN4b", cache_path.read_text(encoding="utf-8"))

        # PR2: breaks F() so TestFlakyN4b deterministically fails with the EXACT same line & message (matching cached sig).
        # Gate must confirm once on base (run 5 passes), drop cache entry, rerun merged (run 6 fails) -> exit 1!
        self.git("checkout", "-q", "-b", "pr-n4b-2", base)
        self.write_files({"server/internal/n4b/f.go": "package n4b\n\nfunc F() int { return 2 }\n"})
        head2 = self.commit("N4b PR2 breaks F() with identical failure signature")
        res2 = self.run_verify(base, head2)
        self.assertEqual(res2.returncode, 1, res2.stdout + res2.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/n4b: TestFlakyN4b", res2.stderr)
        # Cache entry for TestFlakyN4b must have been dropped.
        self.assertNotIn("TestFlakyN4b", cache_path.read_text(encoding="utf-8"))
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("npm") and shutil.which("node"), "requires npm and node on PATH")
    def test_p3_2_web_cache_key_install_scripts_npmrc_and_file_tarballs_w5_w6(self):
        """P3-2 (W5, W6, W6b): web cache key includes install-lifecycle scripts, web/.npmrc, and `file:` tarball
        contents; tampered `file:` tarballs with stale lockfile SRI are refused even with a warm npm cache."""
        npm_cache = self.root_tmp / "npm-cache-p32"
        npm_cache.mkdir()
        pkg_src = self.root_tmp / "leftpad-src"
        pkg_src.mkdir()
        (pkg_src / "package.json").write_text(json.dumps({"name": "leftpad", "version": "1.0.0", "main": "index.js"}), encoding="utf-8")
        (pkg_src / "index.js").write_text("module.exports = (s) => ' ' + s;\n", encoding="utf-8")
        vendor_dir = self.repo / "web/vendor"
        vendor_dir.mkdir(parents=True, exist_ok=True)
        pack_env = dict(os.environ, npm_config_cache=str(npm_cache))
        pack = subprocess.run(["npm", "pack", "--pack-destination", str(vendor_dir)],
                              cwd=pkg_src, env=pack_env, capture_output=True, encoding="utf-8", errors="replace", check=True)
        self.assertEqual(pack.returncode, 0)

        self.git("checkout", "-q", "main")
        base_pkg = {
            "name": "p32-web",
            "version": "1.0.0",
            "private": True,
            "scripts": {
                "typecheck": "node -e \"require('leftpad')\"",
                "build": "node -e 0",
            },
            "dependencies": {"leftpad": "file:vendor/leftpad-1.0.0.tgz"},
        }
        self.write_files({
            ".gitignore": "node_modules/\n",
            "web/package.json": json.dumps(base_pkg, indent=2) + "\n",
        })
        subprocess.run(["npm", "install", "--prefer-offline", "--no-audit", "--no-fund"],
                       cwd=self.repo / "web", env=pack_env, capture_output=True, encoding="utf-8", errors="replace", check=True)
        mv.rmtree_force(self.repo / "web/node_modules")
        base = self.commit("P3-2 web base with vendored file: tarball")

        # Unit check: cache key reacts to install-lifecycle scripts, .npmrc, and file: tarball bytes.
        web_dir = self.repo / "web"
        lock_file = web_dir / "package-lock.json"
        k_base = mv._web_dep_cache_key(web_dir, lock_file)
        (web_dir / ".npmrc").write_text("legacy-peer-deps=true\n", encoding="utf-8")
        k_npmrc = mv._web_dep_cache_key(web_dir, lock_file)
        self.assertNotEqual(k_base, k_npmrc, "web/.npmrc must affect cache key")
        (web_dir / ".npmrc").unlink()

        # Warm the web-nm cache and npm_config_cache with a noop web PR.
        self.git("checkout", "-q", "-b", "pr-p32-warm", base)
        self.write_files({"web/note.txt": "warm\n"})
        head_warm = self.commit("P3-2 warm cache")
        res_warm = self.run_verify(base, head_warm, extra_env={"npm_config_cache": str(npm_cache)})
        self.assertEqual(res_warm.returncode, 0, res_warm.stdout + res_warm.stderr)

        # W5: PR adds failing postinstall script while lock is unchanged -> cache misses, npm ci runs and refuses (exit 1).
        self.git("checkout", "-q", "-b", "pr-w5", base)
        w5_pkg = json.loads(json.dumps(base_pkg))
        w5_pkg["scripts"]["postinstall"] = "node -e \"process.exit(7)\""
        self.write_files({"web/package.json": json.dumps(w5_pkg, indent=2) + "\n"})
        head_w5 = self.commit("W5 failing postinstall with unchanged lock")
        res_w5 = self.run_verify(base, head_w5, extra_env={"npm_config_cache": str(npm_cache)})
        self.assertEqual(res_w5.returncode, 1, res_w5.stdout + res_w5.stderr)
        self.assertIn("npm ci in web failed", res_w5.stderr)
        self.assert_cleaned_up()

        # W6/W6b: PR replaces vendored file: tarball with broken content without updating package-lock.json -> refused (exit 1).
        self.git("checkout", "-q", "-b", "pr-w6b", base)
        pkg_src_bad = self.root_tmp / "leftpad-src-bad"
        pkg_src_bad.mkdir()
        (pkg_src_bad / "package.json").write_text(json.dumps({"name": "leftpad", "version": "1.0.0", "main": "index.js"}), encoding="utf-8")
        (pkg_src_bad / "index.js").write_text("throw new Error('broken vendored tarball');\n", encoding="utf-8")
        bad_out = self.root_tmp / "bad-pack"
        bad_out.mkdir()
        subprocess.run(["npm", "pack", "--pack-destination", str(bad_out)],
                       cwd=pkg_src_bad, env=pack_env, capture_output=True, encoding="utf-8", errors="replace", check=True)
        shutil.copy(bad_out / "leftpad-1.0.0.tgz", self.repo / "web/vendor/leftpad-1.0.0.tgz")
        head_w6b = self.commit("W6b replaced vendored tarball without updating lock")
        res_w6b = self.run_verify(base, head_w6b, extra_env={"npm_config_cache": str(npm_cache)})
        self.assertEqual(res_w6b.returncode, 1, res_w6b.stdout + res_w6b.stderr)
        self.assertIn("EINTEGRITY", res_w6b.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX unix socket path limit warning")
    def test_p3_5_long_tmpdir_override_prints_warning(self):
        """P3-5: PERSONA_MERGE_VERIFY_TMPDIR resolving to > 40 bytes prints a unix-socket warning to stderr."""
        import contextlib
        import io
        long_dir = self.root_tmp / ("a" * 45)
        buf = io.StringIO()
        with contextlib.redirect_stderr(buf):
            resolved = mv._temp_parent_dir({"PERSONA_MERGE_VERIFY_TMPDIR": str(long_dir)})
        self.assertEqual(resolved, str(long_dir.resolve()))
        self.assertIn("exceeds 40 bytes", buf.getvalue())
        self.assertIn("unix socket", buf.getvalue())

        short_buf = io.StringIO()
        with contextlib.redirect_stderr(short_buf):
            mv._temp_parent_dir({"PERSONA_MERGE_VERIFY_TMPDIR": "/tmp"})
        self.assertEqual(short_buf.getvalue(), "")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_nits_unicode_unattributed_base_vet_and_test_compile_label(self):
        """Nits 2-5 (M3, M4, N2 message, V4, C4): non-ASCII test names, clearer unattributed failure message,
        base-reproduced vet note, and accurate test-compilation label for vet compile errors."""
        # Nit 2 (M3 & M4): Unicode test names.
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/uni/uni.go": "package uni\n\nfunc U() int { return 1 }\n",
            "server/internal/uni/uni_test.go": (
                "package uni\n\nimport \"testing\"\n\n"
                "func TestRedΩ(t *testing.T) { t.Fatal(\"base red unicode\") }\n"
                "func TestRed(t *testing.T) { t.Fatal(\"base red ascii\") }\n"
            ),
            "server/internal/clean2/clean2.go": "package clean2\n\nfunc C() int { return 1 }\n",
            "server/internal/clean2/clean2_test.go": "package clean2\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {}\n",
        })
        base = self.commit("Nits 2-5 base")

        # M3: noop PR with base-red Unicode test TestRedΩ passes as BASE-EXISTING.
        self.git("checkout", "-q", "-b", "pr-m3", base)
        self.write_files({"server/internal/uni/uni.go": "// m3\npackage uni\n\nfunc U() int { return 1 }\n"})
        head_m3 = self.commit("M3 noop with base-red unicode test")
        res_m3 = self.run_verify(base, head_m3)
        self.assertEqual(res_m3.returncode, 0, res_m3.stdout + res_m3.stderr)
        self.assertIn("TestRedΩ", res_m3.stdout)
        self.assert_cleaned_up()

        # M4: new failing Unicode test TestRedΣ is refused with full Unicode name.
        self.git("checkout", "-q", "-b", "pr-m4", base)
        self.write_files({
            "server/internal/uni/new_test.go": (
                "package uni\n\nimport \"testing\"\n\n"
                "func TestRedΣ(t *testing.T) { t.Fatal(\"new unicode failure\") }\n"
            ),
        })
        head_m4 = self.commit("M4 new failing unicode test")
        res_m4 = self.run_verify(base, head_m4)
        self.assertEqual(res_m4.returncode, 1, res_m4.stdout + res_m4.stderr)
        self.assertIn("TestRedΣ", res_m4.stderr)
        self.assert_cleaned_up()

        # Nit 3: unattributed package failure alongside base-red package prints explicit message.
        self.git("checkout", "-q", "-b", "pr-nit3", base)
        self.write_files({
            "server/internal/uni/uni.go": "// nit3\npackage uni\n\nfunc U() int { return 1 }\n",
            "server/internal/clean2/main_test.go": (
                "package clean2\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n"
                "func TestMain(m *testing.M) {\n\t_ = m.Run()\n\tos.Exit(1)\n}\n"
            ),
        })
        head_nit3 = self.commit("Nit 3 TestMain os.Exit(1) alongside base-red pkg")
        res_nit3 = self.run_verify(base, head_nit3)
        self.assertEqual(res_nit3.returncode, 1, res_nit3.stdout + res_nit3.stderr)
        self.assertIn("package failure(s) without a failing test name (TestMain, os.Exit, or panic): ./internal/clean2",
                      res_nit3.stderr)
        self.assert_cleaned_up()

        # Nit 5 (C4): test-compile error caught by go vet is labeled "(test compilation)".
        self.git("checkout", "-q", "-b", "pr-c4", base)
        self.write_files({"server/internal/clean2/bad_test.go": "package clean2\n\nvar badInt int = \"s\"\n"})
        head_c4 = self.commit("C4 test compile error in _test.go")
        res_c4 = self.run_verify(base, head_c4)
        self.assertEqual(res_c4.returncode, 1, res_c4.stdout + res_c4.stderr)
        self.assertIn("go vet ./... (test compilation) failed", res_c4.stderr)
        self.assertNotIn("also reproduces on base", res_c4.stderr)
        self.assert_cleaned_up()

        # Nit 4 (V4): vet failure already on base still refuses (exit 1) AND notes it reproduces on base.
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/uni/bad_vet.go": (
                "package uni\n\nimport \"fmt\"\n\n"
                "func badVet() { fmt.Printf(\"%d\\n\", \"not-an-int\") }\n"
            ),
        })
        base_v4 = self.commit("V4 base already has vet error")
        self.git("checkout", "-q", "-b", "pr-v4", base_v4)
        self.write_files({"server/internal/clean2/clean2.go": "// unrelated PR\npackage clean2\n\nfunc C() int { return 1 }\n"})
        head_v4 = self.commit("V4 unrelated PR when base has vet error")
        res_v4 = self.run_verify(base_v4, head_v4)
        self.assertEqual(res_v4.returncode, 1, res_v4.stdout + res_v4.stderr)
        self.assertIn(f"also reproduces on base {base_v4[:10]}", res_v4.stderr)
        self.assert_cleaned_up()


    # ---- Follow-ups: positive-evidence recheck, base-red context, and attribution precision ----

    def _counter_go(self, pkg, counter, func="bump", imports=True):
        """Go source for package pkg defining func(), which increments a counter file outside the repository."""
        header = f"package {pkg}\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n)\n\n" if imports else ""
        return header + (
            f"func {func}() int {{\n"
            f"\tb, _ := os.ReadFile({json.dumps(str(counter))})\n"
            "\tn, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n"
            "\tn++\n"
            f"\t_ = os.WriteFile({json.dumps(str(counter))}, []byte(strconv.Itoa(n)), 0o600)\n"
            "\treturn n\n"
            "}\n"
        )

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p2_h1_order_dependent_failure_with_base_red_polluter_refused_h1_h1sub(self):
        """P2-H1 (H1, H1sub): a new order-dependent test or subtest whose polluter is itself red on base is rechecked
        with no -skip (the polluter still runs first) and refused; the -skip backstop still runs when base-owned
        tests exist."""
        polluter = (
            "package h1\n\nimport \"testing\"\n\n"
            "var polluted bool\n\n"
            "func TestAPollute(t *testing.T) {\n\tpolluted = true\n\tt.Fatal(\"base red: TestAPollute\")\n}\n"
        )
        red = (
            "package h1\n\nimport \"testing\"\n\n"
            "func TestRed(t *testing.T) {\n\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n}\n"
        )
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/h1/h1.go": "package h1\n\nfunc V() int { return 1 }\n",
            "server/internal/h1/pollute_test.go": polluter,
            "server/internal/h1/red_test.go": red,
        })
        base = self.commit("H1 base: base-red polluter and base-red TestRed")

        # H1: new top-level TestZOrder fails whenever the base-red TestAPollute ran before it.
        self.git("checkout", "-q", "-b", "pr-h1", base)
        self.write_files({
            "server/internal/h1/zorder_test.go": (
                "package h1\n\nimport \"testing\"\n\n"
                "func TestZOrder(t *testing.T) {\n"
                "\tif polluted {\n\t\tt.Fatal(\"PR test depends on clean package state\")\n\t}\n}\n"
            ),
        })
        head_h1 = self.commit("H1 order-dependent new test behind a base-red polluter")
        res_h1 = self.run_verify(base, head_h1)
        self.assertEqual(res_h1.returncode, 1, res_h1.stdout + res_h1.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/h1: TestZOrder", res_h1.stderr)
        self.assertIn("failed again: TestZOrder", res_h1.stderr)
        self.assert_cleaned_up()

        # H1sub: new subtest TestRed/ZOrder inside base-red TestRed, polluted by base-red TestAPollute.
        self.git("checkout", "-q", "-b", "pr-h1sub", base)
        self.write_files({
            "server/internal/h1/red_test.go": (
                "package h1\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n"
                "\tt.Run(\"ZOrder\", func(t *testing.T) {\n"
                "\t\tif polluted {\n\t\t\tt.Fatal(\"PR subtest depends on clean package state\")\n\t\t}\n\t})\n}\n"
            ),
        })
        head_sub = self.commit("H1sub order-dependent new subtest behind a base-red polluter")
        res_sub = self.run_verify(base, head_sub)
        self.assertEqual(res_sub.returncode, 1, res_sub.stdout + res_sub.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/h1: TestRed/ZOrder", res_sub.stderr)
        self.assert_cleaned_up()

        # Backstop guard: a one-off flake passes the no-skip recheck, but base-red tests made that recheck exit 1,
        # so the -skip base-owned run must still run and catch a TestMain exit hidden behind them.
        counter = self.root_tmp / "h1-backstop-counter.txt"
        counter.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-h1-backstop", base)
        self.write_files({
            "server/internal/h1/counter.go": self._counter_go("h1", counter),
            "server/internal/h1/flake_test.go": (
                "package h1\n\nimport \"testing\"\n\n"
                "func TestOnce(t *testing.T) {\n\tif bump() == 1 {\n\t\tt.Fatal(\"first run only\")\n\t}\n}\n"
            ),
            "server/internal/h1/main_test.go": (
                "package h1\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n"
                "func TestMain(m *testing.M) {\n\t_ = m.Run()\n\tos.Exit(1)\n}\n"
            ),
        })
        head_bs = self.commit("Backstop: flake plus TestMain exit behind base-red tests")
        res_bs = self.run_verify(base, head_bs)
        self.assertEqual(res_bs.returncode, 1, res_bs.stdout + res_bs.stderr)
        self.assertIn("after skipping base-existing failures", res_bs.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p3_subabort_recheck_that_aborts_before_new_subtest_refuses(self):
        """P3-SUBABORT: a deterministic new subtest inside a base-red test must not be called flaky when the recheck
        aborts (a panic in an earlier PR test, in its own goroutine or another one) before the subtest runs."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/sa/sa.go": "package sa\n\nfunc V() int { return 1 }\n",
            "server/internal/sa/red_test.go": (
                "package sa\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n}\n"
            ),
        })
        base = self.commit("SUBABORT base with base-red TestRed")
        new_red = (
            "package sa\n\nimport \"testing\"\n\n"
            "func TestRed(t *testing.T) {\n"
            "\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n"
            "\tt.Run(\"New\", func(t *testing.T) { t.Fatal(\"deterministic new subtest failure\") })\n}\n"
        )
        for variant, body in (
            ("panic", "\tif bump() == 2 {\n\t\tpanic(\"flaky panic on the 2nd run only\")\n\t}\n"),
            ("goroutine", "\tif bump() == 2 {\n\t\tgo func() { panic(\"flaky background panic\") }()\n"
                          "\t\ttime.Sleep(2 * time.Second)\n\t}\n"),
        ):
            counter = self.root_tmp / f"subabort-{variant}.txt"
            counter.write_text("0", encoding="utf-8")
            self.git("checkout", "-q", "-b", f"pr-subabort-{variant}", base)
            imports = "import (\n\t\"testing\"\n\t\"time\"\n)\n\nvar _ = time.Second\n\n"
            self.write_files({
                "server/internal/sa/counter.go": self._counter_go("sa", counter),
                "server/internal/sa/aa_test.go": f"package sa\n\n{imports}func TestAAA(t *testing.T) {{\n{body}}}\n",
                "server/internal/sa/red_test.go": new_red,
            })
            head = self.commit(f"SUBABORT ({variant}) new deterministic subtest")
            res = self.run_verify(base, head)
            self.assertEqual(res.returncode, 1, variant + "\n" + res.stdout + res.stderr)
            self.assertIn("TestRed/New", res.stderr.split("new failures (attributed to PR):", 1)[1].splitlines()[0])
            self.assertIn("did not run in the recheck: TestRed/New", res.stderr)
            self.assertIn("TestAAA", res.stderr)
            self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p3_a_cache_hit_unions_flaky_base_subtests_f2c(self):
        """P3-a remainder (F2c): on a base-failure cache hit, subtests that failed in ANY base run (stored in the
        cache entry) stay base-observed, so a flaky base subtest does not refuse a second no-op PR."""
        counter = self.root_tmp / "f2c-counter.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/f2c/f2c.go": "package f2c\n\nfunc V() int { return 1 }\n",
            "server/internal/f2c/counter.go": self._counter_go("f2c", counter),
            "server/internal/f2c/red_test.go": (
                "package f2c\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n"
                "\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n"
                "\tn := bump()\n"
                "\tt.Run(\"Flaky\", func(t *testing.T) {\n"
                "\t\tif n == 1 || n == 3 || n == 4 || n == 6 {\n\t\t\tt.Fatal(\"flaky base subtest\")\n\t\t}\n\t})\n}\n"
            ),
        })
        base = self.commit("F2c base with a flaky subtest in base-red TestRed")
        counter.write_text("0", encoding="utf-8")
        heads = []
        for idx in (1, 2):
            self.git("checkout", "-q", "-b", f"pr-f2c-{idx}", base)
            self.write_files({"server/internal/f2c/f2c.go": f"// noop {idx}\npackage f2c\n\nfunc V() int {{ return 1 }}\n"})
            heads.append(self.commit(f"F2c no-op PR {idx}"))
        res1 = self.run_verify(base, heads[0])
        self.assertEqual(res1.returncode, 0, res1.stdout + res1.stderr)
        res2 = self.run_verify(base, heads[1])
        self.assertEqual(res2.returncode, 0, res2.stdout + res2.stderr)
        self.assertIn("BASE-EXISTING FAILURES", res2.stdout)
        # Gate 1: merged, base 1/2, base 2/2 (Flaky fails in runs 1 and 3); gate 2: merged (run 4, fails) and ONE
        # cache-confirm run on base (run 5, Flaky passes). Five runs prove gate 2 took the cache-hit path.
        self.assertEqual(counter.read_text(encoding="utf-8").strip(), "5")
        cache_path = self.repo / ".git/persona-merge-verify/base-failures" / f"{base}.json"
        entry = json.loads(cache_path.read_text(encoding="utf-8"))["failures"]["server:./internal/f2c"]["TestRed"]
        self.assertIn("TestRed/Flaky", entry["full"])
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_same_named_base_red_tests_in_two_packages_keep_their_own_failure_lines(self):
        """Two changed packages both have a base-red TestGuard printing the same line. The merged run tests both in one
        `go test` call; each package's signature and line counts must come from its own output. Mixed counts made
        ./internal/sa look like it printed the line twice, so a recheck in which its own output varied refused a no-op
        PR, and the mixed signature turned base-failure cache hits into misses."""
        counter_a = self.root_tmp / "same-name-a.txt"
        counter_b = self.root_tmp / "same-name-b.txt"
        guard_a = (
            "package sa\n\nimport \"testing\"\n\n"
            "func TestGuard(t *testing.T) {\n"
            "\tn := bump()\n"
            "\tt.Error(\"guard: violation\")\n"
            "\tif n == 4 {\n\t\tt.Error(\"guard: violation\")\n\t}\n"
            "}\n"
        )
        guard_b = (
            "package sb\n\nimport \"testing\"\n\n"
            "func TestGuard(t *testing.T) {\n"
            "\tbump()\n"
            "\tt.Error(\"guard: violation\")\n"
            "}\n"
        )
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/sa/sa.go": "package sa\n\nfunc V() int { return 1 }\n",
            "server/internal/sa/counter.go": self._counter_go("sa", counter_a),
            "server/internal/sa/guard_test.go": guard_a,
            "server/internal/sb/sb.go": "package sb\n\nfunc V() int { return 1 }\n",
            "server/internal/sb/counter.go": self._counter_go("sb", counter_b),
            "server/internal/sb/guard_test.go": guard_b,
        })
        base = self.commit("Two packages with a base-red TestGuard printing the same line")
        heads = []
        for idx in (1, 2):
            self.git("checkout", "-q", "-b", f"pr-same-name-{idx}", base)
            self.write_files({
                "server/internal/sa/sa.go": f"// noop {idx}\npackage sa\n\nfunc V() int {{ return 1 }}\n",
                "server/internal/sb/sb.go": f"// noop {idx}\npackage sb\n\nfunc V() int {{ return 1 }}\n",
            })
            heads.append(self.commit(f"No-op change in both packages {idx}"))

        counter_a.write_text("0", encoding="utf-8")
        counter_b.write_text("0", encoding="utf-8")
        res1 = self.run_verify(base, heads[0])
        self.assertEqual(res1.returncode, 0, res1.stdout + res1.stderr)
        self.assertNotIn("new failure output", res1.stdout + res1.stderr)
        self.assertIn("BASE-EXISTING FAILURES", res1.stdout)
        self.assertIn("./internal/sa: TestGuard", res1.stdout)
        self.assertIn("./internal/sb: TestGuard", res1.stdout)
        # ./internal/sa ran TestGuard in the merged run and the 2/2 base runs only: no recheck (whose run 4 prints the
        # line twice) and no base full-package run.
        self.assertEqual(counter_a.read_text(encoding="utf-8").strip(), "3")
        self.assertEqual(counter_b.read_text(encoding="utf-8").strip(), "3")

        # Second no-op PR: both packages take the cache-hit path (merged run plus one confirming base run each),
        # because each package's merged signature matches the one recorded from its own base runs.
        counter_a.write_text("10", encoding="utf-8")
        res2 = self.run_verify(base, heads[1])
        self.assertEqual(res2.returncode, 0, res2.stdout + res2.stderr)
        self.assertIn("BASE-EXISTING FAILURES", res2.stdout)
        self.assertEqual(counter_a.read_text(encoding="utf-8").strip(), "12")
        self.assertEqual(counter_b.read_text(encoding="utf-8").strip(), "5")
        self.assert_cleaned_up()

    def _guard_pair(self, pkg, printed_lines, new_line):
        """Base-red TestGuard in pkg that prints new_line once Bad() returns true, and a passing TestZPrinted that
        prints printed_lines (unindented, as a nested `go test` or a table would)."""
        prints = "".join(f"\tfmt.Println({json.dumps(line)})\n" for line in printed_lines)
        return (
            f"package {pkg}\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n"
            "func TestGuard(t *testing.T) {\n"
            "\tt.Error(\"base violation\")\n"
            f"\tif Bad() {{\n\t\tt.Error({json.dumps(new_line)})\n\t}}\n"
            "}\n\n"
            f"func TestZPrinted(t *testing.T) {{\n{prints}}}\n"
        )

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_printed_summary_lines_do_not_hide_new_failure_in_base_red_test_e4a(self):
        """#33612 F1 (E4a): a test that prints `ok  \\t<pkg>\\t0.001s` (a nested `go test`) after a base-red test failed
        must not hide that test's new failure line. Variant: the printed lines name sibling packages (`ok` for
        ./pkg/api, `FAIL` for ./pkg/consumer) and a `--- FAIL:` line; the new line is still the PR's, in
        ./internal/sa."""
        cases = (
            ("nested", ["ok  \texample.com/tmp/nestedpkg\t0.001s"]),
            ("sibling", [
                "ok  \texample.com/demo/server/pkg/api\t0.001s",
                "--- FAIL: TestFake (0.00s)",
                "FAIL\texample.com/demo/server/pkg/consumer\t0.01s",
            ]),
        )
        for name, printed in cases:
            with self.subTest(case=name):
                self.git("checkout", "-q", "main")
                self.write_files({
                    "server/internal/sa/sa.go": "package sa\n\nfunc Bad() bool { return false }\n",
                    "server/internal/sa/guard_test.go": self._guard_pair("sa", printed, "NEW CRITICAL PR VIOLATION"),
                })
                base = self.commit(f"E4a base ({name})")
                self.git("checkout", "-q", "-b", f"pr-e4a-{name}", base)
                self.write_files({"server/internal/sa/sa.go": "package sa\n\nfunc Bad() bool { return true }\n"})
                head = self.commit(f"E4a new violation inside base-red TestGuard ({name})")
                res = self.run_verify(base, head)
                self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
                self.assertIn("new failures (attributed to PR): ./internal/sa: TestGuard (new failure output)",
                              res.stderr)
                self.assertIn("NEW CRITICAL PR VIOLATION", res.stderr)
                self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_printed_tab_lines_in_root_module_do_not_hide_new_failure_e4b(self):
        """#33612 F1 (E4b): in a module at the repository root, a test printing `ok \\trow1` (or `ok\\tfoo`) after a
        base-red test failed must not hide that test's new failure line."""
        for name, printed in (("one-space", ["ok \trow1"]), ("no-space", ["ok\tfoo"])):
            with self.subTest(case=name):
                self.git("checkout", "-q", "main")
                self.write_files({
                    "go.mod": "module example.com/rootmod\n\ngo 1.22\n",
                    "sa/sa.go": "package sa\n\nfunc Bad() bool { return false }\n",
                    "sa/guard_test.go": self._guard_pair("sa", printed, "NEW ROOT VIOLATION"),
                })
                base = self.commit(f"E4b root module base ({name})")
                self.git("checkout", "-q", "-b", f"pr-e4b-{name}", base)
                self.write_files({"sa/sa.go": "package sa\n\nfunc Bad() bool { return true }\n"})
                head = self.commit(f"E4b new violation in the root module ({name})")
                res = self.run_verify(base, head)
                self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
                self.assertIn("new failures (attributed to PR): ./sa: TestGuard (new failure output)", res.stderr)
                self.assertIn("NEW ROOT VIOLATION", res.stderr)
                self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_panic_inside_base_red_test_is_new_failure_output_e9b(self):
        """#33612 F4 (E9b): a PR that makes a base-red test panic after its old failure is refused: the panic is that
        test's output (`go test -json` attributes it to the test), a line base never prints."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/sa/sa.go": "package sa\n\nfunc DoPanic() bool { return false }\n",
            "server/internal/sa/guard_test.go": (
                "package sa\n\nimport \"testing\"\n\n"
                "func TestGuard(t *testing.T) {\n"
                "\tt.Error(\"base error\")\n"
                "\tif DoPanic() {\n\t\tpanic(\"new panic in base-red test\")\n\t}\n"
                "}\n\n"
                "func TestZOther(t *testing.T) {}\n"
            ),
        })
        base = self.commit("E9b base-red TestGuard")
        self.git("checkout", "-q", "-b", "pr-e9b", base)
        self.write_files({"server/internal/sa/sa.go": "package sa\n\nfunc DoPanic() bool { return true }\n"})
        head = self.commit("E9b TestGuard now also panics")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/sa: TestGuard (new failure output)", res.stderr)
        self.assertIn("panic: new panic in base-red test", res.stderr)
        self.assert_cleaned_up()

    def _assert_crash_refused(self, name, guard_test, crashed_summary):
        """Base: ./internal/sa with guard_test, its crash switched off by Crash() false; the PR switches it on."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/sa/sa.go": "package sa\n\nfunc Crash() bool { return false }\n",
            "server/internal/sa/guard_test.go": guard_test,
        })
        base = self.commit(f"{name} base with a base-red test")
        self.git("checkout", "-q", "-b", f"pr-{name}", base)
        self.write_files({"server/internal/sa/sa.go": "package sa\n\nfunc Crash() bool { return true }\n"})
        head = self.commit(f"{name} the test binary now dies")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("tests that did not finish (the test binary exited mid-run", res.stderr)
        self.assertIn(crashed_summary, res.stderr)
        self.assertNotIn("BASE-EXISTING", res.stdout)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_subtest_os_exit_after_base_red_subtest_refused_r2_e1a(self):
        """R2-F1 (R2-E1a): base-red TestGuard/sub1 fails, then the PR makes TestGuard/sub2 call os.Exit(1). In the
        first `go test -json` run sub1 has its `fail` but TestGuard and sub2 never finish; that is a crash."""
        self._assert_crash_refused("r2-e1a", (
            "package sa\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n"
            "func TestGuard(t *testing.T) {\n"
            "\tt.Run(\"sub1\", func(t *testing.T) { t.Error(\"base sub1 fail\") })\n"
            "\tt.Run(\"sub2\", func(t *testing.T) {\n\t\tif Crash() {\n\t\t\tos.Exit(1)\n\t\t}\n\t})\n"
            "}\n\n"
            "func TestZOther(t *testing.T) {}\n"
        ), "./internal/sa: TestGuard, TestGuard/sub2")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_subtest_goroutine_panic_after_base_red_subtest_refused_r2_e1b(self):
        """R2-F1 (R2-E1b): like R2-E1a, with sub2 panicking in a goroutine it started."""
        self._assert_crash_refused("r2-e1b", (
            "package sa\n\nimport \"testing\"\n\n"
            "func TestGuard(t *testing.T) {\n"
            "\tt.Run(\"sub1\", func(t *testing.T) { t.Error(\"base sub1 fail\") })\n"
            "\tt.Run(\"sub2\", func(t *testing.T) {\n"
            "\t\tif Crash() {\n\t\t\tdone := make(chan struct{})\n"
            "\t\t\tgo func() { panic(\"new goroutine panic in sub2\") }()\n\t\t\t<-done\n\t\t}\n"
            "\t})\n"
            "}\n\n"
            "func TestZOther(t *testing.T) {}\n"
        ), "./internal/sa: TestGuard, TestGuard/sub2")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_leaked_goroutine_panic_in_next_test_refused_r2_e2(self):
        """R2-F1 (R2-E2): a base-red test leaks a goroutine that panics while the next test runs; that test never
        finishes. The -skip run skips the base-red test (so nothing leaks) and used to pass."""
        self._assert_crash_refused("r2-e2", (
            "package sa\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\n"
            "func TestGuard(t *testing.T) {\n"
            "\tt.Error(\"base violation\")\n"
            "\tif Crash() {\n"
            "\t\tgo func() { time.Sleep(25 * time.Millisecond); panic(\"leaked goroutine panic\") }()\n"
            "\t}\n"
            "}\n\n"
            "func TestZPass(t *testing.T) { time.Sleep(500 * time.Millisecond) }\n"
        ), "./internal/sa: TestZPass")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_testmain_panic_after_run_behind_base_red_test_refused_r2_f1(self):
        """R2-F1 (abnormal exit): TestMain panics after m.Run only when tests failed, so the -skip run (which skips
        the base-red test) passes; the panic printed outside any test refuses."""
        self._assert_crash_refused("r2-testmain", (
            "package sa\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n"
            "func TestMain(m *testing.M) {\n"
            "\tcode := m.Run()\n"
            "\tif code != 0 && Crash() {\n\t\tpanic(\"teardown panic after m.Run\")\n\t}\n"
            "\tos.Exit(code)\n"
            "}\n\n"
            "func TestGuard(t *testing.T) { t.Error(\"base violation\") }\n"
        ), "./internal/sa: (panic outside any test)")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p3_l1_each_go_test_run_gets_fresh_tmpdir_and_home(self):
        """P3-L1 (L1): a new test that only passes when an earlier run left a file in os.TempDir() or HOME fails in
        every fresh CI run, so the gate's reruns must not share TMPDIR/HOME and must refuse it."""
        self.git("checkout", "-q", "-b", "pr-l1", self.base)
        self.write_files({
            "server/pkg/api/marker_test.go": (
                "package api\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\n"
                "func needMarker(t *testing.T, dir string) {\n"
                "\tp := filepath.Join(dir, \"l1-marker\")\n"
                "\t_, err := os.Stat(p)\n"
                "\t_ = os.WriteFile(p, nil, 0o600)\n"
                "\tif err != nil {\n\t\tt.Fatalf(\"marker missing in %s: depends on a previous run\", dir)\n\t}\n"
                "}\n\n"
                "func TestMarkerTmp(t *testing.T) { needMarker(t, os.TempDir()) }\n\n"
                "func TestMarkerHome(t *testing.T) { needMarker(t, os.Getenv(\"HOME\")) }\n"
            ),
        })
        head = self.commit("L1 test depending on files left by an earlier run")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("new failures (attributed to PR): ./pkg/api: TestMarkerHome, TestMarkerTmp", res.stderr)
        self.assert_cleaned_up()

        with tempfile.TemporaryDirectory() as tmp:
            env = {"HOME": "/h", "TMPDIR": "/t", "PATH": "/bin"}
            first = mv.fresh_test_env(env, tmp)
            second = mv.fresh_test_env(env, tmp)
            self.assertNotEqual(first["TMPDIR"], second["TMPDIR"])
            self.assertNotEqual(first["HOME"], second["HOME"])
            for fresh in (first, second):
                self.assertTrue(Path(fresh["TMPDIR"]).is_dir() and Path(fresh["HOME"]).is_dir())
                self.assertEqual(fresh["TMP"], fresh["TMPDIR"])
            self.assertEqual(env["HOME"], "/h")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p3_l1_t_tempdir_root_is_fresh_per_go_test_run_gotmpdir(self):
        """P3-L1 (L1): t.TempDir() creates its directories under GOTMPDIR when it is set, so each `go test` run also
        gets a fresh GOTMPDIR; a new test that only passes when an earlier run left a file beside its t.TempDir()
        directory is refused."""
        self.git("checkout", "-q", "-b", "pr-l1-gotmp", self.base)
        self.write_files({
            "server/pkg/api/gotmp_test.go": (
                "package api\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\n"
                "func TestMarkerGoTmp(t *testing.T) {\n"
                "\tp := filepath.Join(filepath.Dir(filepath.Dir(t.TempDir())), \"l1-gotmp-marker\")\n"
                "\t_, err := os.Stat(p)\n"
                "\t_ = os.WriteFile(p, nil, 0o600)\n"
                "\tif err != nil {\n"
                "\t\tt.Fatalf(\"marker missing beside t.TempDir(): depends on a previous run\")\n"
                "\t}\n"
                "}\n"
            ),
        })
        head = self.commit("L1 test depending on a file left beside t.TempDir() by an earlier run")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("new failures (attributed to PR): ./pkg/api: TestMarkerGoTmp", res.stderr)
        self.assert_cleaned_up()

        with tempfile.TemporaryDirectory() as tmp:
            env = {"GOTMPDIR": "/shared/gotmp", "TMPDIR": "/t", "PATH": "/bin"}
            first = mv.fresh_test_env(env, tmp)
            second = mv.fresh_test_env(env, tmp)
            self.assertEqual(first["GOTMPDIR"], first["TMPDIR"])
            self.assertNotEqual(first["GOTMPDIR"], second["GOTMPDIR"])
            self.assertEqual(env["GOTMPDIR"], "/shared/gotmp")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_p2_2b_new_failure_lines_inside_base_red_test_refused_m1b(self):
        """P2-2b (M1b): a new failing assertion printed in the body of a test already red on base (no new subtest) is
        refused, while moved lines, changed counters, and timestamps in the same base failure still pass."""
        red_base = (
            "package m1b\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\n"
            "func TestRed(t *testing.T) {\n"
            "\tt.Logf(\"checked at %d\", time.Now().UnixNano())\n"
            "\tt.Error(\"baseline violation: old.go\")\n"
            "\tt.Errorf(\"package-level calls:\\n%s\", \"internal/x/x.go:3:5\")\n"
            "}\n"
        )
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/m1b/m1b.go": "package m1b\n\nfunc V() int { return 1 }\n",
            "server/internal/m1b/red_test.go": red_base,
        })
        base = self.commit("M1b base: TestRed reports one baseline violation")

        # No-op: lines move and the timestamp changes; nothing new -> BASE-EXISTING, exit 0.
        self.git("checkout", "-q", "-b", "pr-m1b-noop", base)
        self.write_files({"server/internal/m1b/red_test.go": "// moved lines\n\n" + red_base})
        head_noop = self.commit("M1b no-op that shifts line numbers")
        res_noop = self.run_verify(base, head_noop)
        self.assertEqual(res_noop.returncode, 0, res_noop.stdout + res_noop.stderr)
        self.assertIn("BASE-EXISTING FAILURES", res_noop.stdout)
        self.assert_cleaned_up()

        # New distinct assertion in the same base-red test -> refused, naming the new line.
        self.git("checkout", "-q", "-b", "pr-m1b-new", base)
        self.write_files({"server/internal/m1b/red_test.go": red_base.replace(
            "\tt.Error(\"baseline violation: old.go\")\n",
            "\tt.Error(\"baseline violation: old.go\")\n\tt.Error(\"baseline violation: new.go (added by PR)\")\n",
        )})
        head_new = self.commit("M1b new assertion in base-red TestRed")
        res_new = self.run_verify(base, head_new)
        self.assertEqual(res_new.returncode, 1, res_new.stdout + res_new.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/m1b: TestRed (new failure output)", res_new.stderr)
        self.assertIn("baseline violation: new.go (added by PR)", res_new.stderr)
        self.assert_cleaned_up()

        # Second violation with the same shape (differs only in numbers) -> more occurrences than base -> refused.
        self.git("checkout", "-q", "-b", "pr-m1b-count", base)
        self.write_files({"server/internal/m1b/red_test.go": red_base.replace(
            "\"internal/x/x.go:3:5\"", "\"internal/x/x.go:3:5\\ninternal/x/x.go:40:2\"",
        )})
        head_count = self.commit("M1b second package-level call in the same file")
        res_count = self.run_verify(base, head_count)
        self.assertEqual(res_count.returncode, 1, res_count.stdout + res_count.stderr)
        self.assertIn("TestRed (new failure output)", res_count.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_nit_f_all_new_subtests_classified_without_truncation_maxsub(self):
        """nit-f (MAXSUB): every new failing subtest is classified; 20 one-off flakes sorted first cannot push a
        deterministic new subtest out of the check."""
        counter = self.root_tmp / "maxsub-counter.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/maxsub/maxsub.go": "package maxsub\n\nfunc V() int { return 1 }\n",
            "server/internal/maxsub/counter.go": self._counter_go("maxsub", counter),
            "server/internal/maxsub/red_test.go": (
                "package maxsub\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n\t_ = bump()\n"
                "\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n}\n"
            ),
        })
        base = self.commit("MAXSUB base with base-red TestRed")
        counter.write_text("0", encoding="utf-8")
        subs = "".join(
            f"\tt.Run(\"S{i:02d}\", func(t *testing.T) {{\n\t\tif n == 1 {{\n\t\t\tt.Fatal(\"first run\")\n\t\t}}\n\t}})\n"
            for i in range(mv.MAX_BASE_COMPARE_TESTS)
        )
        self.git("checkout", "-q", "-b", "pr-maxsub", base)
        self.write_files({
            "server/internal/maxsub/red_test.go": (
                "package maxsub\n\nimport \"testing\"\n\n"
                "func TestRed(t *testing.T) {\n\tn := bump()\n"
                "\tt.Run(\"Det\", func(t *testing.T) { t.Fatal(\"base red\") })\n" + subs +
                "\tt.Run(\"ZZ\", func(t *testing.T) { t.Fatal(\"deterministic new subtest\") })\n}\n"
            ),
        })
        head = self.commit("MAXSUB 20 one-off subtests plus deterministic ZZ")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/maxsub: TestRed/ZZ", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_nit_g_recheck_output_saved_and_cited_in_refusal_f5(self):
        """nit-g (F5): when the refusal comes from the recheck (here another test failing only there), the recheck
        output is saved as a log, cited, and the failing test is labelled as failing only in the recheck."""
        counter_a = self.root_tmp / "f5-a.txt"
        counter_b = self.root_tmp / "f5-b.txt"
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/f5/f5.go": "package f5\n\nfunc V() int { return 1 }\n",
            "server/internal/f5/counter.go": (
                self._counter_go("f5", counter_a, func="bumpA") + "\n" +
                self._counter_go("f5", counter_b, func="bumpB", imports=False)
            ),
            "server/internal/f5/f5_test.go": (
                "package f5\n\nimport \"testing\"\n\n"
                "func TestFlaky(t *testing.T) {\n\tif bumpA() == 1 {\n\t\tt.Fatal(\"flaky\")\n\t}\n}\n\n"
                "func TestOther(t *testing.T) {\n\tif bumpB() == 2 {\n\t\tt.Fatal(\"other fails only in the recheck\")\n\t}\n}\n"
            ),
        })
        base = self.commit("F5 base")
        counter_a.write_text("0", encoding="utf-8")
        counter_b.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-f5", base)
        self.write_files({"server/internal/f5/f5.go": "// touched\npackage f5\n\nfunc V() int { return 1 }\n"})
        head = self.commit("F5 no-op")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("new failures (attributed to PR): ./internal/f5: TestOther", res.stderr)
        self.assertIn("failed only in the recheck: TestOther", res.stderr)
        log_lines = [ln for ln in res.stderr.splitlines() if "recheck log (./internal/f5):" in ln]
        self.assertEqual(len(log_lines), 1, res.stderr)
        log_path = Path(log_lines[0].split("recheck log (./internal/f5):", 1)[1].strip())
        self.assertIn("other fails only in the recheck", log_path.read_text(encoding="utf-8"))
        self.assertIn("first merged run output", res.stderr)
        self.assert_cleaned_up()

    def test_nit_h_compare_docstring_describes_no_skip_recheck(self):
        """nit-h: the comparison docstring describes the current recheck (no -skip, positive evidence), not the old
        `-run` rerun or a `-skip` of flaky tests."""
        doc = " ".join(mv._compare_light_failures_on_base.__doc__.split())
        self.assertNotIn("Reruns merged-only failures once", doc)
        self.assertNotIn("base_and_flaky_tests", doc)
        self.assertIn("no `-skip`", doc)
        self.assertIn("positive evidence", doc)
        module_doc = " ".join(mv.__doc__.split())
        self.assertNotIn("(skipping only confirmed base-owned tests) so order-dependent", module_doc)
        self.assertIn("no `-skip`", module_doc)

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_nit_i_flaky_notice_does_not_claim_passed_on_base(self):
        """nit-i: the flaky notice never says a test passed on base; it names packages absent on base."""
        counter = self.root_tmp / "nit-i.txt"
        counter.write_text("0", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-nit-i", self.base)
        self.write_files({
            "server/pkg/fresh/fresh.go": "package fresh\n\nfunc V() int { return 1 }\n",
            "server/pkg/fresh/counter.go": self._counter_go("fresh", counter),
            "server/pkg/fresh/fresh_test.go": (
                "package fresh\n\nimport \"testing\"\n\n"
                "func TestOnce(t *testing.T) {\n\tif bump() == 1 {\n\t\tt.Fatal(\"one-off\")\n\t}\n}\n"
            ),
        })
        head = self.commit("New package with a one-off flaky test")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn("FLAKY TEST(S) PASSED ON RERUN", res.stdout)
        self.assertIn("./pkg/fresh (package absent on base): TestOnce", res.stdout)
        self.assertNotIn("passed on base", res.stdout)
        self.assert_cleaned_up()
        line = mv.format_flaky_summary("server", "0123456789abcdef", {"./a": ["TestX"], "./b": ["TestY"]},
                                       {"./a": "build-failed"})
        self.assertIn("./a (package does not build on base): TestX", line)
        self.assertIn("./b: TestY", line)
        self.assertIn("not reproduced on base 0123456789", line)

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_nit_c_vet_base_note_only_when_every_diagnostic_is_on_base(self):
        """nit-c: "also reproduces on base" is printed only when base's vet reports every merged diagnostic, not
        merely when base's vet exits non-zero."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/vc/old_vet.go": (
                "package vc\n\nimport \"fmt\"\n\nfunc oldVet() { fmt.Printf(\"%d\\n\", \"old\") }\n"
            ),
        })
        base = self.commit("nit-c base already has one vet error")
        self.git("checkout", "-q", "-b", "pr-nit-c", base)
        self.write_files({
            "server/internal/vc/new_vet.go": (
                "package vc\n\nimport \"fmt\"\n\nfunc newVet() { fmt.Printf(\"%s %s\\n\", \"only-one-arg\") }\n"
            ),
        })
        head = self.commit("nit-c PR adds a second, different vet error")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("go vet ./... failed in server", res.stderr)
        self.assertNotIn("also reproduces on base", res.stderr)
        self.assert_cleaned_up()

        # Go replays cached vet results for identical files, so base's vet may name the merged tree's copy.
        with tempfile.TemporaryDirectory() as tmp:
            merged_root = Path(tmp) / "tree/server"
            base_root = Path(tmp) / "base-tree/server"
            for d in (merged_root, base_root):
                d.mkdir(parents=True)
            msg = "fmt.Printf format %d has arg \"s\" of wrong type string"
            merged = mv._go_diagnostic_counts(f"# example.com/x\ninternal/b/b.go:10:2: {msg}\n",
                                              cwd=merged_root, roots=(merged_root, base_root))
            base = mv._go_diagnostic_counts(f"../../tree/server/internal/b/b.go:12:2: {msg}\n"
                                            f"vet: internal/c/c.go:3:5: undefined: y\n",
                                            cwd=base_root, roots=(merged_root, base_root))
            self.assertEqual(merged[("internal/b/b.go", msg)], 1)
            self.assertEqual(base[("internal/b/b.go", msg)], 1)
            self.assertEqual(base[("internal/c/c.go", "undefined: y")], 1)

    def test_nit_b_npm_lifecycle_failure_without_install_input_change_is_infra(self):
        """nit-b: an install-script failure (ELIFECYCLE) blocks the PR only when it changed web/package.json,
        web/package-lock.json, web/.npmrc, or a vendored dependency; otherwise it exits 2 (retry)."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web-nitb",
                "scripts": {"postinstall": "node fetch.js", "typecheck": "node -e ''", "build": "node -e ''"},
            }) + "\n",
            "web/package-lock.json": json.dumps({"lockfileVersion": 3, "packages": {"": {}}}) + "\n",
            "web/src/app.ts": "export const w = 1;\n",
        })
        base = self.commit("Add web package with a postinstall script")
        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import sys\n"
                "if sys.argv[1:2] == ['ci']:\n"
                "    print('npm error code ELIFECYCLE\\nnpm error command failed\\nnpm error command sh -c node fetch.js')\n"
                "    raise SystemExit(1)\n"
            ),
        )
        fake_node = fake_exe.write(self.bin_dir / "node", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))
        extra_env = {"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]}

        self.git("checkout", "-q", "-b", "pr-nitb-src", base)
        self.write_files({"web/src/app.ts": "export const w = 2;\n"})
        head_src = self.commit("Source-only web change")
        res_src = self.run_verify(base, head_src, extra_env=extra_env)
        self.assertEqual(res_src.returncode, 2, res_src.stdout + res_src.stderr)
        self.assertIn("treated as an infrastructure failure", res_src.stderr)
        self.assert_cleaned_up()

        self.git("checkout", "-q", "-b", "pr-nitb-pkg", base)
        self.write_files({"web/package.json": json.dumps({
            "name": "demo-web-nitb",
            "scripts": {"postinstall": "node fetch.js --strict", "typecheck": "node -e ''", "build": "node -e ''"},
        }) + "\n"})
        head_pkg = self.commit("Change the postinstall script")
        res_pkg = self.run_verify(base, head_pkg, extra_env=extra_env)
        self.assertEqual(res_pkg.returncode, 1, res_pkg.stdout + res_pkg.stderr)
        self.assertIn("npm ci in web failed", res_pkg.stderr)
        self.assert_cleaned_up()

    def test_nit_b_npm_lifecycle_failure_with_changed_local_dependency_outside_web_refuses(self):
        """nit-b: a local `file:` directory dependency can live outside web/ (npm locks it as a link). A PR that
        changes it owns an install-script failure and is refused (exit 1); a source-only web change still exits 2."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web-nitb-link",
                "dependencies": {"demo-dep": "file:../libs/demo-dep"},
                "scripts": {"typecheck": "node -e ''", "build": "node -e ''"},
            }) + "\n",
            "web/package-lock.json": json.dumps({"lockfileVersion": 3, "packages": {
                "": {"dependencies": {"demo-dep": "file:../libs/demo-dep"}},
                "../libs/demo-dep": {"version": "1.0.0"},
                "node_modules/demo-dep": {"resolved": "../libs/demo-dep", "link": True},
            }}) + "\n",
            "web/src/app.ts": "export const w = 1;\n",
            "libs/demo-dep/package.json": json.dumps({
                "name": "demo-dep", "version": "1.0.0", "scripts": {"postinstall": "node setup.js"},
            }) + "\n",
            "libs/demo-dep/setup.js": "process.exit(0);\n",
        })
        base = self.commit("Add web package with a local directory dependency outside web/")
        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import sys\n"
                "if sys.argv[1:2] == ['ci']:\n"
                "    print('npm error code ELIFECYCLE\\nnpm error path ../libs/demo-dep\\nnpm error command failed')\n"
                "    raise SystemExit(1)\n"
            ),
        )
        fake_node = fake_exe.write(self.bin_dir / "node", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))
        extra_env = {"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]}

        self.git("checkout", "-q", "-b", "pr-nitb-link", base)
        self.write_files({
            "libs/demo-dep/setup.js": "process.exit(1);\n",
            "web/src/app.ts": "export const w = 2;\n",
        })
        head_dep = self.commit("Change the local dependency's install script and a web source file")
        res_dep = self.run_verify(base, head_dep, extra_env=extra_env)
        self.assertEqual(res_dep.returncode, 1, res_dep.stdout + res_dep.stderr)
        self.assertIn("npm ci in web failed", res_dep.stderr)
        self.assertNotIn("treated as an infrastructure failure", res_dep.stderr)
        self.assert_cleaned_up()

        self.git("checkout", "-q", "-b", "pr-nitb-link-src", base)
        self.write_files({"web/src/app.ts": "export const w = 3;\n"})
        head_src = self.commit("Source-only web change next to a local dependency")
        res_src = self.run_verify(base, head_src, extra_env=extra_env)
        self.assertEqual(res_src.returncode, 2, res_src.stdout + res_src.stderr)
        self.assertIn("treated as an infrastructure failure", res_src.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go") and mv._host_goos() != "windows", "requires go on non-Windows host")
    def test_p3_b_windows_vet_covers_windows_only_importers_v3c(self):
        """P3-b (V3c): Windows vet also covers packages that import a changed package only from `_windows.go` files
        (reverse importers resolved with GOOS=windows go list, invisible to the host's go list)."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/wa/wa.go": "package wa\n\nfunc A() int { return 1 }\n",
            "server/internal/wa/x_windows.go": "package wa\n\nfunc WinOnly() int { return 1 }\n",
            "server/internal/wc/wc.go": "package wc\n\nfunc C() int { return 0 }\n",
            "server/internal/wc/c_windows.go": (
                "package wc\n\nimport \"example.com/demo/server/internal/wa\"\n\nfunc W() int { return wa.WinOnly() }\n"
            ),
        })
        base = self.commit("V3c base: wc uses wa.WinOnly only on Windows")
        self.git("checkout", "-q", "-b", "pr-v3c", base)
        self.write_files({"server/internal/wa/x_windows.go": "package wa\n\nfunc WinOnly2() int { return 1 }\n"})
        head = self.commit("V3c rename the Windows-only API")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("GOOS=windows go vet", res.stderr)
        self.assertIn("WinOnly", res.stderr)
        self.assert_cleaned_up()


if __name__ == "__main__":
    unittest.main()
