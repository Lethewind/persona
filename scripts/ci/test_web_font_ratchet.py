"""Hard-coded pixel font sizes in web/src can stay or fall, never rise.

Only a rise fails: a file under its baseline passes with a notice, and with a base a changed file is
also held to its count at the merge base. The cases build throwaway trees; one case checks this
checkout's committed baseline.
"""
import atexit
import contextlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import web_font_ratchet as ratchet

ROOT = Path(__file__).resolve().parents[2]


_temp_dirs = []


def _cleanup_temp_dirs():
    for path in _temp_dirs:
        shutil.rmtree(path, ignore_errors=True)


atexit.register(_cleanup_temp_dirs)


def tree(files, baseline=None):
    root = Path(tempfile.mkdtemp(prefix="font-ratchet-"))
    _temp_dirs.append(root)
    for rel, text in files.items():
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
    if baseline is not None:
        path = root / ratchet.BASELINE_REL
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(baseline), encoding="utf-8")
    return root


class CountTests(unittest.TestCase):
    def test_arbitrary_sizes_count_and_named_ones_do_not(self):
        text = '<p className="text-[13px] sm:text-[12.5px] text-xs text-sm text-[length:11px] text-[var(--x)] text-ink">'
        self.assertEqual(ratchet.count_sizes(text), 3)

    def test_inline_and_css_sizes_count(self):
        self.assertEqual(ratchet.count_sizes("style={{ fontSize: 13 }} {{ fontSize: '12px' }} {{ fontSize: size }}"), 2)
        self.assertEqual(ratchet.count_sizes("a { font-size: 13px; line-height: 14px } b { max-font-size: 9px }"), 1)

    def test_tests_and_other_files_are_not_scanned(self):
        root = tree({
            "web/src/a.tsx": "text-[13px]",
            "web/src/a.test.tsx": "text-[13px] text-[13px]",
            "web/src/b.json": "text-[13px]",
            "web/other/c.tsx": "text-[13px]",
        })
        self.assertEqual(ratchet.scan(root), {"web/src/a.tsx": 1})


class CheckTests(unittest.TestCase):
    def test_at_the_baseline_passes(self):
        root = tree({"web/src/a.tsx": "text-[13px] text-[12px]"}, {"web/src/a.tsx": 2})
        self.assertEqual(ratchet.check(root), [])

    def test_a_rise_fails(self):
        root = tree({"web/src/a.tsx": "text-[13px] text-[12px] text-[11px]"}, {"web/src/a.tsx": 2})
        self.assertEqual(len(ratchet.check(root)), 1)
        self.assertIn("baseline 2", ratchet.check(root)[0])

    def test_a_new_file_fails(self):
        root = tree({"web/src/a.tsx": "text-[13px]", "web/src/new.tsx": "text-[13px]"}, {"web/src/a.tsx": 1})
        found = ratchet.check(root)
        self.assertEqual(len(found), 1)
        self.assertIn("new.tsx", found[0])

    def test_a_fall_passes_with_a_notice(self):
        root = tree({"web/src/a.tsx": "text-[13px]"}, {"web/src/a.tsx": 2})
        notes = []
        self.assertEqual(ratchet.check(root, notes=notes), [])
        self.assertEqual(notes, ["web/src/a.tsx: 1 hard-coded px font size(s), baseline 2"])
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(ratchet.main(["--root", str(root)]), 0)
        self.assertIn("1 file(s) under the baseline", out.getvalue())
        self.assertIn("python3 scripts/ci/lower_baselines.py", out.getvalue())
        self.assertIn("python3 scripts/ci/web_font_ratchet.py --update", out.getvalue())

    def test_a_missing_baseline_is_not_invented(self):
        self.assertIn("baseline missing", ratchet.check(tree({"web/src/a.tsx": "text-[13px]"}))[0])


class UpdateTests(unittest.TestCase):
    def test_update_lowers_and_drops_files_without_sizes(self):
        root = tree({"web/src/a.tsx": "text-[13px]", "web/src/b.tsx": "text-xs"}, {"web/src/a.tsx": 3, "web/src/b.tsx": 1})
        self.assertEqual(ratchet.update(root), [])
        self.assertEqual(json.loads((root / ratchet.BASELINE_REL).read_text(encoding="utf-8")), {"web/src/a.tsx": 1})

    def test_update_refuses_to_raise_or_add(self):
        root = tree({"web/src/a.tsx": "text-[13px] text-[12px]", "web/src/n.tsx": "text-[13px]"}, {"web/src/a.tsx": 1})
        refusals = ratchet.update(root)
        self.assertEqual(len(refusals), 2)
        self.assertEqual(json.loads((root / ratchet.BASELINE_REL).read_text(encoding="utf-8")), {"web/src/a.tsx": 1})

    def test_update_lets_a_split_file_take_what_the_old_one_lost(self):
        root = tree({"web/src/a.tsx": "text-[13px]", "web/src/n.tsx": "text-[13px] text-[12px]"}, {"web/src/a.tsx": 3})
        self.assertEqual(ratchet.update(root), [])
        self.assertEqual(json.loads((root / ratchet.BASELINE_REL).read_text(encoding="utf-8")), {"web/src/a.tsx": 1, "web/src/n.tsx": 2})

    def test_update_refuses_a_new_file_that_takes_more_than_was_lost(self):
        root = tree({"web/src/a.tsx": "text-[13px]", "web/src/n.tsx": "text-[13px] text-[12px] text-[11px]"}, {"web/src/a.tsx": 3})
        self.assertEqual(len(ratchet.update(root)), 1)
        self.assertEqual(json.loads((root / ratchet.BASELINE_REL).read_text(encoding="utf-8")), {"web/src/a.tsx": 3})

    def test_update_does_not_create_a_baseline(self):
        with self.assertRaises(ratchet.FontError):
            ratchet.update(tree({"web/src/a.tsx": "text-[13px]"}))

    def test_a_broken_baseline_is_an_error(self):
        root = tree({"web/src/a.tsx": ""})
        (root / ratchet.BASELINE_REL).parent.mkdir(parents=True, exist_ok=True)
        (root / ratchet.BASELINE_REL).write_text("[1]", encoding="utf-8")
        with self.assertRaises(ratchet.FontError):
            ratchet.check(root)


class MergeBaseTests(unittest.TestCase):
    """With a given base, a file the change touches is held to the lower of its baseline and its merge-base count."""

    def setUp(self):
        self._saved_base = os.environ.pop("CI_BASE_SHA", None)
        self.addCleanup(self._restore_base)
        temp = tempfile.TemporaryDirectory(prefix="font-ratchet-git-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "t@example.com")
        self.git("config", "user.name", "t")
        self.git("config", "commit.gpgSign", "false")
        # main has a.tsx under its baseline (3 recorded, 1 left): allowed now, and room a change may not refill.
        self.write("web/src/a.tsx", "text-[13px]")
        self.write(ratchet.BASELINE_REL, ratchet.render({"web/src/a.tsx": 3}))
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "main")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("checkout", "-q", "-b", "change")
        self.label = self.git("rev-parse", "HEAD")[:12]

    def _restore_base(self):
        if self._saved_base is not None:
            os.environ["CI_BASE_SHA"] = self._saved_base

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.root), *args], check=True, capture_output=True, encoding="utf-8",
                              timeout=30).stdout.strip()

    def write(self, rel, text):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")

    def test_main_under_its_baseline_passes(self):
        self.assertEqual(ratchet.check(self.root, base="origin/main"), [])

    def test_a_change_cannot_add_back_into_room_under_the_baseline(self):
        self.write("web/src/a.tsx", "text-[13px] text-[12px]")
        found = ratchet.check(self.root, base="origin/main")
        self.assertEqual(len(found), 1)
        self.assertIn("web/src/a.tsx: 2 hard-coded px font size(s), 1 at the merge base " + self.label, found[0])
        self.assertIn("(baseline 3)", found[0])
        self.assertEqual(len(ratchet.check(self.root, env={"CI_BASE_SHA": "origin/main"})), 1)
        self.git("commit", "-q", "-am", "one back")
        self.assertEqual(len(ratchet.check(self.root, base="origin/main")), 1)
        self.assertEqual(len(ratchet.check(self.root, base="main")), 1)

    def test_the_default_branch_alone_is_no_base(self):
        # Main verification's checkout: HEAD is the commit just merged, and origin/main still names its parent,
        # because the verifier pins HEAD by SHA. merge-pr.sh let the re-add in (changed_ratchets.py), so main must
        # not fail it either: without --base or CI_BASE_SHA only the baseline holds.
        self.write("web/src/a.tsx", "text-[13px] text-[12px]")
        self.git("commit", "-q", "-am", "one back")
        self.assertEqual(ratchet.check(self.root, env={}), [])
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(ratchet.main(["--root", str(self.root)]), 0)
        self.assertEqual(ratchet.check(self.root, env={"CI_BASE_SHA": "HEAD"}), [])  # hosted CI on main
        self.assertEqual(len(ratchet.check(self.root, env={"CI_BASE_SHA": "origin/main"})), 1)

    def test_a_hand_raised_entry_does_not_lift_the_limit(self):
        self.write("web/src/a.tsx", "text-[13px] text-[12px] text-[11px] text-[14px]")
        self.write(ratchet.BASELINE_REL, ratchet.render({"web/src/a.tsx": 4}))
        self.assertIn("1 at the merge base", ratchet.check(self.root, base="origin/main")[0])

    def test_sizes_that_move_to_a_new_file_with_its_entry_pass(self):
        self.write("web/src/a.tsx", "")
        self.write("web/src/part.tsx", "text-[13px]")
        self.assertEqual(len(ratchet.check(self.root, base="origin/main")), 1)  # no entry yet: it starts at zero
        self.assertEqual(ratchet.update(self.root), [])
        self.assertEqual(json.loads((self.root / ratchet.BASELINE_REL).read_text(encoding="utf-8")), {"web/src/part.tsx": 1})
        self.assertEqual(ratchet.check(self.root, base="origin/main"), [])

    def test_without_a_base_only_the_baseline_holds(self):
        self.write("web/src/a.tsx", "text-[13px] text-[12px]")
        self.git("update-ref", "-d", "refs/remotes/origin/main")
        self.assertEqual(ratchet.check(self.root), [])
        self.write("web/src/a.tsx", "text-[13px] text-[12px] text-[11px] text-[14px]")
        self.assertIn("4 hard-coded px font size(s), baseline 3", ratchet.check(self.root)[0])

    def test_an_explicit_base_that_does_not_resolve_is_an_error(self):
        with self.assertRaises(ratchet.FontError) as caught:
            ratchet.check(self.root, base="no-such-ref")
        self.assertIn("does not resolve", str(caught.exception))
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            self.assertEqual(ratchet.main(["--root", str(self.root), "--base", "no-such-ref"]), 2)


THEME = """@theme {
  --text-card-title: 15px;
  --text-card-title--line-height: calc(22 / 15);
  --text-meta: 13px;
  --text-label: 12px;
  --text-submeta: 11px;
}
@theme inline { --color-ink: var(--ink); --color-status-needs: var(--status-needs); }
.text-legacy { color: red; }
@utility text-shine { color: gold; }
"""


def strict_tree(files, strict=None, baseline=None):
    root = tree({"web/src/styles.css": THEME, **files}, baseline if baseline is not None else {})
    if strict is not None:
        (root / ratchet.STRICT_BASELINE_REL).write_text(json.dumps(strict), encoding="utf-8")
    return root


class StrictCountTests(unittest.TestCase):
    """#51485: sizes under the 11 px floor, rem font sizes and text-* classes nothing defines."""

    def test_sizes_under_the_floor_count_and_the_floor_does_not(self):
        text = ('className="text-[10px] text-[10.5px] text-[11px] text-[length:9px]" style={{ fontSize: 10 }} '
                '{{ fontSize: "8px" }} {{ fontSize: 12 }} a { font-size: 9.5px } b { font-size: 11px }')
        self.assertEqual(ratchet.small_sizes(text), 6)

    def test_rem_font_sizes_count(self):
        text = ('className="text-[0.8rem] text-[length:1rem]" {{ fontSize: "0.75rem" }} a { font-size: .8rem } '
                'b { padding: 1rem } c { font-size: 1em }')
        self.assertEqual(ratchet.rem_sizes(text), 4)
        self.assertEqual(ratchet.count_sizes(text), 0)  # the px count does not see them

    def test_theme_sizes_are_read_in_size_order(self):
        root = strict_tree({})
        self.assertEqual(ratchet.theme_sizes(root), [("submeta", "11px"), ("label", "12px"), ("meta", "13px"),
                                                     ("card-title", "15px")])
        hint = ratchet.token_hint(root)
        self.assertIn("text-submeta 11px, text-label 12px, text-meta 13px, text-card-title 15px", hint)

    def test_phantom_classes_are_the_undefined_ones_in_class_strings(self):
        defined = ratchet.defined_text_names(strict_tree({}))
        text = ('<p className="text-danger">a</p> <p className="mt-2 text-meta text-ink sm:text-sm text-red-500 '
                'text-center hover:text-shine text-legacy text-ink/60 text-caption dark:text-tiny!">b</p>'
                ' const ids = ["text-size", "chat-width"]; <div data-testid="text-lookup" />'
                ' cx("flex", ok ? "text-status-needs gap-1" : "text-ghost gap-1")')
        self.assertEqual(ratchet.phantom_classes(text, defined), ["text-danger", "text-caption", "text-tiny", "text-ghost"])

    def test_strict_counts_skip_phantoms_in_css(self):
        defined = ratchet.defined_text_names(strict_tree({}))
        self.assertEqual(ratchet.strict_counts(".a { font-size: 10px }", "web/src/a.css", defined), {"small": 1})
        self.assertEqual(ratchet.strict_counts('<p className="text-nope text-[10px]" />', "web/src/a.tsx", defined),
                         {"small": 1, "phantom": 1})


class StrictCheckTests(unittest.TestCase):
    def test_a_new_size_under_the_floor_fails_with_the_tokens(self):
        root = strict_tree({"web/src/a.tsx": 'className="text-[10px]"'}, strict={}, baseline={"web/src/a.tsx": 1})
        found = ratchet.check(root)
        self.assertEqual(len(found), 1)
        self.assertIn("web/src/a.tsx: 1 font size(s) under the 11 px floor, baseline 0", found[0])
        self.assertIn("text-submeta 11px", found[0])

    def test_a_new_rem_size_fails(self):
        found = ratchet.check(strict_tree({"web/src/a.css": "a { font-size: 0.8rem }"}, strict={}))
        self.assertEqual(len(found), 1)
        self.assertIn("1 rem font size(s), baseline 0", found[0])

    def test_a_phantom_class_fails_and_names_itself(self):
        found = ratchet.check(strict_tree({"web/src/a.tsx": '<p className="text-danger">x</p>'}, strict={}))
        self.assertEqual(len(found), 1)
        self.assertIn("undefined text-* class(es)", found[0])
        self.assertIn("(text-danger)", found[0])

    def test_counts_at_their_strict_baseline_pass_and_a_fall_is_a_notice(self):
        files = {"web/src/a.tsx": 'className="text-[10px]"', "web/src/b.css": "a { font-size: 1rem }"}
        strict = {"small:web/src/a.tsx": 1, "rem:web/src/b.css": 2}
        root = strict_tree(files, strict=strict, baseline={"web/src/a.tsx": 1})
        notes = []
        self.assertEqual(ratchet.check(root, notes=notes), [])
        self.assertEqual(notes, ["web/src/b.css: 1 rem font size(s), baseline 2"])

    def test_no_strict_baseline_allows_nothing(self):
        root = strict_tree({"web/src/a.tsx": 'className="text-[10px]"'}, baseline={"web/src/a.tsx": 1})
        self.assertEqual(len(ratchet.check(root)), 1)

    def test_the_strict_baseline_takes_no_phantom_allowance(self):
        root = strict_tree({}, strict={"phantom:web/src/a.tsx": 1})
        with self.assertRaises(ratchet.FontError) as caught:
            ratchet.check(root)
        self.assertIn("may not allow phantom classes", str(caught.exception))
        for bad in ({"wide:web/src/a.tsx": 1}, {"small:server/a.go": 1}, {"small:web/src/a.tsx": -1}):
            with self.assertRaises(ratchet.FontError):
                ratchet.parse_strict_baseline(json.dumps(bad), "x")

    def test_update_lowers_the_strict_baseline_and_refuses_a_rise(self):
        root = strict_tree({"web/src/a.tsx": 'className="text-[10px]"'},
                           strict={"small:web/src/a.tsx": 2, "rem:web/src/gone.css": 1}, baseline={"web/src/a.tsx": 1})
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(ratchet.update(root), [])
        self.assertEqual(json.loads((root / ratchet.STRICT_BASELINE_REL).read_text(encoding="utf-8")), {"small:web/src/a.tsx": 1})
        (root / "web/src/a.tsx").write_text('className="text-[10px] text-[9px]"', encoding="utf-8")
        refused = ratchet.update(root)
        self.assertTrue(any("refusing to raise small:web/src/a.tsx from 1 to 2" in line for line in refused), refused)


class CheckoutTests(unittest.TestCase):
    def test_session_insights_and_extension_view_stay_within_baseline(self):
        targets = (
            "web/src/views/chat/SessionInsightsPopover.tsx:",
            "web/src/views/settings/ExtensionView.tsx:",
        )
        found = [violation for violation in ratchet.check(ROOT) if violation.startswith(targets)]
        self.assertEqual(found, [])

    def test_usage_bars_and_popover_use_named_font_tokens(self):
        targets = (
            "web/src/views/UsageBars.tsx",
            "web/src/views/UsagePopover.tsx",
        )
        counts = ratchet.scan(ROOT)
        self.assertEqual({path: counts.get(path, 0) for path in targets}, {path: 0 for path in targets})
        prefixes = tuple(path + ":" for path in targets)
        found = [violation for violation in ratchet.check(ROOT) if violation.startswith(prefixes)]
        self.assertEqual(found, [])

    def test_task_editor_inbox_links_and_context_chips_use_named_font_tokens(self):
        targets = (
            "web/src/views/assistant/TaskPromptEditor.tsx",
            "web/src/views/inbox/InboxTaskLinks.tsx",
            "web/src/views/link/ContextChipList.tsx",
        )
        counts = ratchet.scan(ROOT)
        self.assertEqual({path: counts.get(path, 0) for path in targets}, {path: 0 for path in targets})
        for path in targets:
            text = (ROOT / path).read_text(encoding="utf-8")
            self.assertNotIn("text-[11px]", text)
            self.assertNotIn("text-[11.5px]", text)
            self.assertNotIn("text-[12px]", text)

    def test_this_checkout_is_at_its_baseline(self):
        self.assertEqual(ratchet.check(ROOT), [])

    def test_the_core_primitives_and_the_palette_are_on_the_integer_ladder(self):
        # #51485: no half-pixel, sub-11 px or arbitrary px sizes left in the shared primitives and the command palette
        for rel in ("web/src/ui/atoms.tsx", "web/src/ui/CountBadge.tsx", "web/src/ui/SecondLine.tsx",
                    "web/src/ui/SearchField.tsx", "web/src/ui/Empty.tsx", "web/src/ui/Segmented.tsx",
                    "web/src/views/shell/overlays/Palette.tsx", "web/src/views/palette/AiSearchSection.tsx"):
            text = (ROOT / rel).read_text(encoding="utf-8")
            self.assertEqual(ratchet.count_sizes(text), 0, rel)
            self.assertEqual(ratchet.small_sizes(text), 0, rel)

    def test_this_checkout_has_no_phantom_text_class(self):
        self.assertEqual([key for key in ratchet.scan_strict(ROOT) if key.startswith("phantom:")], [])


if __name__ == "__main__":
    unittest.main()
