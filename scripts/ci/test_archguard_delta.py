"""Exercise the delta gate against a real Go package and detached Git worktree."""
import contextlib
import io
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import archguard_delta as delta  # noqa: E402


@unittest.skipUnless(shutil.which("go"), "requires Go")
class DeltaTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.git("init", "-q")
        package = self.root / "server/internal/archguard"
        package.mkdir(parents=True)
        (self.root / "server/go.mod").write_text("module example.com/server\n\ngo 1.27.1\n")
        self.file = package / "guard_test.go"
        self.write('t.Error("Violated: existing")')
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base")
        self.base = self.git("rev-parse", "HEAD").strip()

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.root), *args], text=True)

    def write(self, body):
        self.file.write_text('package archguard\nimport "testing"\n'
                             'func TestSize(t *testing.T) { t.Run("hub.go", func(t *testing.T) { ' + body + ' }) }\n'
                             'func TestOther(t *testing.T) {}\n')

    def run_gate(self, expected):
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(expected, delta.check(self.root, self.base), out.getvalue())
        self.assertEqual(1, self.git("worktree", "list", "--porcelain").count("worktree "))
        return out.getvalue()

    def test_pass_runs_once_without_worktree(self):
        self.write("")
        with mock.patch.object(delta, "run_command", wraps=delta.run_command) as run:
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(0, delta.check(self.root, self.base))
            self.assertEqual(1, run.call_count)
            self.assertEqual(["go", "test", "-json"], run.call_args.args[0][:3])

    def test_identical_failure_warns_and_reruns_only_the_failed_subtest(self):
        self.write('t.Log("new context"); t.Error("Violated: existing")')
        self.file.write_text("\n" + self.file.read_text())  # Move the failing line.
        with mock.patch.object(delta, "run_command", wraps=delta.run_command) as run:
            output = self.run_gate(0)
        commands = [call.args[0] for call in run.call_args_list if call.args[0][0] == "go"]
        self.assertEqual(2, len(commands))
        self.assertEqual(["-run", r"^TestSize$/^hub\.go$"], commands[1][-2:])
        self.assertIn("::warning::", output)
        self.assertIn("TestSize/hub.go", output)

    def test_new_failure_blocks_even_with_an_inherited_failure(self):
        with self.file.open("a") as f:
            f.write('func TestNew(t *testing.T) { t.Fatal("new") }\n')
        output = self.run_gate(1)
        self.assertIn("::warning::", output)
        self.assertRegex(output, r"::error::.*TestNew")

    def test_an_extra_violation_in_the_same_test_blocks(self):
        self.write('t.Error("Violated: existing"); t.Error("Violated: new")')
        self.assertIn("Violated: new", self.run_gate(1))

    def test_same_test_with_a_different_error_blocks(self):
        self.write('t.Error("different failure")')
        self.assertIn("different failure", self.run_gate(1))

    def test_build_error_is_not_an_inherited_test_failure(self):
        self.write("undefined()")
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaisesRegex(RuntimeError, "named test"):
            delta.check(self.root, self.base)

    def test_multiline_error_continuation_catches_extra_violation_on_base_red_test(self):
        target = delta.Target(
            name="multiline",
            packages=("./internal/archguard",),
            include_continuations=True,
        )
        self.write('t.Errorf("more Chinese written into the code:\\n%s", "a.go: 2 (baseline 1)")')
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-multiline")
        base_multi = self.git("rev-parse", "HEAD").strip()

        # Identical multiline failure passes with warning.
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(0, delta.check(self.root, base_multi, suite="cross-cutting", targets=(target,)), out.getvalue())
        self.assertIn("::warning::", out.getvalue())

        # Adding a second offending line inside the same static-header t.Errorf must block.
        self.write('t.Errorf("more Chinese written into the code:\\n%s\\n%s", "a.go: 2 (baseline 1)", "b.go: 1 (baseline 0)")')
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(1, delta.check(self.root, base_multi, suite="cross-cutting", targets=(target,)), out.getvalue())
        self.assertIn("::error::", out.getvalue())
        self.assertIn("b.go: 1 (baseline 0)", out.getvalue())

    def test_prompt_size_ratchet_shrinking_warns_and_growing_fails(self):
        old = "fixed_prefix.main grew from 83742 to 84668 bytes; shorten the text\n"
        shrunk = "fixed_prefix.main grew from 83742 to 84600 bytes; shorten the text\n"
        grew = "fixed_prefix.main grew from 83742 to 84700 bytes; shorten the text\n"
        self.assertTrue(delta.inherited("TestPromptSizeRatchet", delta.Counter([old]), delta.Counter([shrunk])))
        self.assertFalse(delta.inherited("TestPromptSizeRatchet", delta.Counter([old]), delta.Counter([grew])))

    def test_panic_on_base_does_not_hide_new_failure_in_later_test(self):
        target = delta.Target(name="panic-base", packages=("./internal/archguard",), include_continuations=True)
        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestA(t *testing.T) { var m map[string]int; m["x"] = 1 }\n'
            'func TestB(t *testing.T) {}\n'
        )
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-panic")
        base_panic = self.git("rev-parse", "HEAD").strip()

        # Even with TestB passing, a test ending in panic on HEAD is never inherited.
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(1, delta.check(self.root, base_panic, suite="cross-cutting", targets=(target,)))
        self.assertRegex(out.getvalue(), r"::error::.*TestA")

        # When TestB also fails on HEAD, panic follow-up runs TestB and reports both failures.
        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestA(t *testing.T) { var m map[string]int; m["x"] = 1 }\n'
            'func TestB(t *testing.T) { t.Error("Violated: NEW violation in TestB") }\n'
        )
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(1, delta.check(self.root, base_panic, suite="cross-cutting", targets=(target,)))
        self.assertRegex(out.getvalue(), r"::error::.*TestA")
        self.assertRegex(out.getvalue(), r"::error::.*TestB")
        self.assertIn("NEW violation in TestB", out.getvalue())

    def test_new_panic_replacing_old_error_is_not_inherited(self):
        target = delta.Target(name="panic-replace", packages=("./internal/archguard",), include_continuations=True)
        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestA(t *testing.T) { t.Error("Violated: old") }\n'
            'func TestB(t *testing.T) {}\n'
        )
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-old-err")
        base_err = self.git("rev-parse", "HEAD").strip()

        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestA(t *testing.T) { var p *int; _ = *p; t.Error("Violated: old") }\n'
            'func TestB(t *testing.T) { t.Error("Violated: NEW in TestB") }\n'
        )
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(1, delta.check(self.root, base_err, suite="cross-cutting", targets=(target,)))
        self.assertRegex(out.getvalue(), r"::error::.*TestA")
        self.assertRegex(out.getvalue(), r"::error::.*TestB")
        self.assertIn("NEW in TestB", out.getvalue())

    def test_report_all_walk_catches_second_violation_when_first_source_errors(self):
        target = delta.Target(name="walk-all", packages=("./internal/archguard",), include_continuations=True)
        walk = (
            'package archguard\nimport "testing"\n'
            'func TestWalk(t *testing.T) {\n'
            '  for _, src := range []string{"gone.go", "cli.go"} {\n'
            '    if src == "gone.go" { t.Errorf("%s: lstat %s: no such file or directory", src, src); continue }\n'
            '    if VIOLATIONS > 0 { t.Errorf("%s: %d hard-coded strings (baseline 0)", src, VIOLATIONS) }\n'
            '  }\n'
            '}\n'
        )
        self.file.write_text(walk.replace("VIOLATIONS", "0"))
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-walk")
        base_walk = self.git("rev-parse", "HEAD").strip()

        self.file.write_text(walk.replace("VIOLATIONS", "1"))
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(1, delta.check(self.root, base_walk, suite="cross-cutting", targets=(target,)))
        self.assertRegex(out.getvalue(), r"::error::.*TestWalk")
        self.assertIn("cli.go: 1 hard-coded strings", out.getvalue())

    def test_stale_run_filter_and_empty_whole_package_fail_closed(self):
        filtered = delta.Target(
            name="filtered",
            packages=("./internal/archguard",),
            run="^(TestGuard|TestMissing)$",
            include_continuations=True,
        )
        self.file.write_text('package archguard\nimport "testing"\nfunc TestGuard(t *testing.T) {}\n')
        with self.assertRaisesRegex(RuntimeError, r"TestMissing"):
            delta.check(self.root, self.base, suite="cross-cutting", targets=(filtered,))

        # Whole-package target with no top-level Test* functions also fails closed.
        whole = delta.Target(name="empty-pkg", packages=("./internal/archguard",), include_continuations=True)
        self.file.write_text('package archguard\n')
        with self.assertRaisesRegex(RuntimeError, r"ran no top-level tests"):
            delta.check(self.root, self.base, suite="cross-cutting", targets=(whole,))

    def test_per_alternative_anchored_and_subtest_run_filters(self):
        # Per-alternative anchored ^A$|^B$ must check each alternative separately.
        per_alt = delta.Target(
            name="per-alt",
            packages=("./internal/archguard",),
            run="^TestKeep$|^TestMissing$",
            include_continuations=True,
        )
        self.file.write_text('package archguard\nimport "testing"\nfunc TestKeep(t *testing.T) {}\n')
        with self.assertRaisesRegex(RuntimeError, r"TestMissing"):
            delta.check(self.root, self.base, suite="cross-cutting", targets=(per_alt,))

        # Legitimate Go -run subtest filter ^Parent$/^Sub$ passes when Parent/Sub runs, fails when missing.
        sub_ok = delta.Target(
            name="sub-ok",
            packages=("./internal/archguard",),
            run="^TestParent$/^RealSub$",
            include_continuations=True,
        )
        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestParent(t *testing.T) { t.Run("RealSub", func(t *testing.T) {}) }\n'
        )
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(0, delta.check(self.root, self.base, suite="cross-cutting", targets=(sub_ok,)))

        sub_missing = delta.Target(
            name="sub-missing",
            packages=("./internal/archguard",),
            run="^TestParent$/^MissingSub$",
            include_continuations=True,
        )
        with self.assertRaisesRegex(RuntimeError, r"MissingSub"):
            delta.check(self.root, self.base, suite="cross-cutting", targets=(sub_missing,))

        # Unrecognised / half-anchored -run shapes fail closed.
        for bad_run in ("^TestA|TestB$", "^Test(A|B)$"):
            bad_target = delta.Target(name="bad-shape", packages=("./internal/archguard",), run=bad_run)
            with self.assertRaises(RuntimeError):
                delta.check(self.root, self.base, suite="cross-cutting", targets=(bad_target,))

    def test_multiline_log_with_panic_literal_stays_inherited(self):
        target = delta.Target(name="log-panic", packages=("./internal/archguard",), include_continuations=True)
        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestA(t *testing.T) {\n'
            '  t.Log("context line\\npanic: sample literal in log")\n'
            '  t.Error("Violated: pre-existing")\n'
            '}\n'
        )
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-log-panic")
        base_log = self.git("rev-parse", "HEAD").strip()

        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(0, delta.check(self.root, base_log, suite="cross-cutting", targets=(target,)))
        self.assertIn("::warning::", out.getvalue())

    def test_signal_terminated_or_unfinished_multi_package_run_fails_closed(self):
        import json
        target = delta.Target(
            name="multi-incomplete",
            packages=("./internal/p1", "./internal/p2"),
            include_continuations=True,
        )
        events = [
            dict(Action="start", Package="example.com/server/internal/p1"),
            dict(Action="run", Package="example.com/server/internal/p1", Test="TestP1"),
            dict(Action="output", Package="example.com/server/internal/p1", Test="TestP1",
                 OutputType="error", Output="    p1_test.go:1: Violated: base red\n"),
            dict(Action="fail", Package="example.com/server/internal/p1", Test="TestP1"),
            dict(Action="fail", Package="example.com/server/internal/p1"),
            dict(Action="start", Package="example.com/server/internal/p2"),
            dict(Action="run", Package="example.com/server/internal/p2", Test="TestP2"),
        ]
        stdout = "\n".join(json.dumps(e) for e in events) + "\n"

        # Killed by signal (returncode < 0) must fail closed.
        with mock.patch.object(delta, "run_command") as run, contextlib.redirect_stderr(io.StringIO()):
            run.return_value = subprocess.CompletedProcess(["go", "test"], -signal.SIGTERM, stdout, "")
            with self.assertRaisesRegex(RuntimeError, r"terminated by signal"):
                delta.failures(self.root, self.base, target=target)

        # Even if a wrapper turned signal termination into exit 1, unfinished package/test must fail closed.
        with mock.patch.object(delta, "run_command") as run, contextlib.redirect_stderr(io.StringIO()):
            run.return_value = subprocess.CompletedProcess(["go", "test"], 1, stdout, "")
            with self.assertRaisesRegex(RuntimeError, r"internal/p2.*TestP2"):
                delta.failures(self.root, self.base, target=target)

    def test_package_level_testmain_panic_and_fatal_error_fail_closed_on_base_red_pkg(self):
        import json
        target = delta.Target(name="pkg-crash", packages=("./internal/archguard",), include_continuations=True)
        self.file.write_text(
            'package archguard\nimport (\n"os"\n"testing"\n)\n'
            'func TestMain(m *testing.M) { os.Exit(m.Run()) }\n'
            'func TestA(t *testing.T) { t.Error("Violated: old") }\n'
        )
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-tm")
        base_tm = self.git("rev-parse", "HEAD").strip()

        # Real Go TestMain teardown panic after base-red TestA completes must fail closed.
        self.file.write_text(
            'package archguard\nimport (\n"os"\n"testing"\n)\n'
            'var ran bool\n'
            'func TestMain(m *testing.M) { code := m.Run(); if ran { panic("teardown boom") }; os.Exit(code) }\n'
            'func TestA(t *testing.T) { ran = true; t.Error("Violated: old") }\n'
        )
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaisesRegex(RuntimeError, r"outside any test"):
            delta.check(self.root, base_tm, suite="cross-cutting", targets=(target,))

        # Fatal runtime throw (`fatal error: concurrent map writes`) outside any test must fail closed.
        events = [
            dict(Action="start", Package="example.com/server/internal/archguard"),
            dict(Action="run", Package="example.com/server/internal/archguard", Test="TestA"),
            dict(Action="output", Package="example.com/server/internal/archguard", Test="TestA",
                 OutputType="error", Output="    guard_test.go:1: Violated: old\n"),
            dict(Action="fail", Package="example.com/server/internal/archguard", Test="TestA"),
            dict(Action="output", Package="example.com/server/internal/archguard",
                 Output="fatal error: concurrent map writes\n"),
            dict(Action="fail", Package="example.com/server/internal/archguard"),
        ]
        stdout = "\n".join(json.dumps(e) for e in events) + "\n"
        def fake_fatal(cmd, *args, **kwargs):
            if "-list" in cmd:
                return subprocess.CompletedProcess(cmd, 0, "TestA\n", "")
            return subprocess.CompletedProcess(cmd, 2, stdout, "")

        with mock.patch.object(delta, "run_command", side_effect=fake_fatal), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaisesRegex(RuntimeError, r"outside any test"):
                delta.failures(self.root, base_tm, target=target)

    def test_passing_package_printing_panic_or_fatal_text_at_col0_stays_green(self):
        # A passing package printing column-0 "panic:" or "fatal error:" text must not be misclassified as a crash.
        target_one = delta.Target(name="pass-print", packages=("./internal/archguard",), include_continuations=True)
        self.file.write_text(
            'package archguard\nimport (\n"fmt"\n"os"\n"testing"\n)\n'
            'func TestA(t *testing.T) {}\n'
            'func TestMain(m *testing.M) { c := m.Run(); fmt.Println("panic: summary text, not a crash"); os.Exit(c) }\n'
        )
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(0, delta.check(self.root, self.base, suite="cross-cutting", targets=(target_one,)))

        # In a multi-package target with a base-red package, a passing sibling printing "fatal error:"/"panic:" stays green.
        p2_dir = self.root / "server/internal/p2"
        p2_dir.mkdir(parents=True, exist_ok=True)
        self.file.write_text('package archguard\nimport "testing"\nfunc TestA(t *testing.T) { t.Error("Violated: old") }\n')
        (p2_dir / "p2_test.go").write_text(
            'package p2\nimport (\n"fmt"\n"testing"\n)\n'
            'func TestB(t *testing.T) { fmt.Println("fatal error: harmless"); fmt.Println("panic: recovered") }\n'
        )
        self.git("add", ".")
        self.git("-c", "user.name=test", "-c", "user.email=me@example.com", "commit", "-qm", "base-two-pkg")
        base_two = self.git("rev-parse", "HEAD").strip()
        target_two = delta.Target(
            name="two-pkg-print",
            packages=("./internal/archguard", "./internal/p2"),
            include_continuations=True,
        )
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(0, delta.check(self.root, base_two, suite="cross-cutting", targets=(target_two,)))
        self.assertIn("::warning::", out.getvalue())

    def test_top_level_union_mixing_subtests_and_followup_preserves_subtest_suffix(self):
        self.file.write_text(
            'package archguard\nimport "testing"\n'
            'func TestP(t *testing.T) { t.Run("SubA", func(t *testing.T) {}) }\n'
            'func TestQ(t *testing.T) {}\n'
            'func TestR(t *testing.T) { t.Run("SubB", func(t *testing.T) {}) }\n'
        )
        for pat in ("^TestP$/^SubA$|^TestQ$", "^TestP$/^SubA$|^TestR$/^SubB$"):
            t_ok = delta.Target(name="sub-union", packages=("./internal/archguard",), run=pat, include_continuations=True)
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(0, delta.check(self.root, self.base, suite="cross-cutting", targets=(t_ok,)))

        t_miss = delta.Target(
            name="sub-union-miss",
            packages=("./internal/archguard",),
            run="^TestP$/^SubA$|^TestMissing$",
            include_continuations=True,
        )
        with self.assertRaisesRegex(RuntimeError, r"TestMissing"):
            delta.check(self.root, self.base, suite="cross-cutting", targets=(t_miss,))

        # Follow-up pattern helper preserves subtest suffixes for remaining top-level tests.
        t_sub = delta.Target(
            name="sub-follow",
            packages=("./internal/archguard",),
            run="^TestP$/^SubA$|^TestR$/^SubB$",
            include_continuations=True,
        )
        self.assertEqual("^TestR$/^SubB$", delta._follow_up_run_pattern(t_sub, ["TestR"]))

    def test_cross_cutting_suite_targets_and_explicit_tests_exist_in_server(self):
        import re
        server = Path(__file__).resolve().parents[2] / "server"
        func_re = re.compile(r"^func (Test\w*)\(\w+ \*testing\.T\)", re.M)
        for target in delta.SUITES["cross-cutting"]:
            defined = set()
            for pkg in target.packages:
                pkg_dir = server / pkg
                test_files = sorted(pkg_dir.glob("*_test.go"))
                self.assertTrue(test_files, f"{target.name}: {pkg} has no *_test.go files")
                for tf in test_files:
                    defined.update(func_re.findall(tf.read_text(encoding="utf-8")))
            if target.run:
                m = re.fullmatch(r"\^\(?(.+?)\)?\$", target.run)
                self.assertIsNotNone(m, f"{target.name}: unexpected -run pattern {target.run}")
                for entry in m.group(1).split("|"):
                    self.assertTrue(
                        any(re.fullmatch(entry, name) for name in defined),
                        f"{target.name}: -run entry {entry!r} matches no top-level func Test* in {target.packages}",
                    )
