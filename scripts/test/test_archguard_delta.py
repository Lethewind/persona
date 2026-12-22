"""Count regressions in the first error lines reported by Go's archguard tests."""
from collections import Counter
from contextlib import redirect_stdout
from io import StringIO
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "ci"))
import archguard_delta as delta  # noqa: E402


def lines(actual, limit=307727):
    return (f"Violated: RULE assistant-root-src-lines internal/assistant has {actual} source lines, "
            f"above its limit {limit}: baseline {limit} + 0 allowances in the tree; 308824 at the merge base\n")


class CountDeltaTests(unittest.TestCase):
    def gate(self, before, head, test="TestAssistantRootOnlyShrinks"):
        def result(errors):
            return {("archguard", test): (Counter(errors), "")}

        with patch.object(delta, "failures", side_effect=[result(head), result(before)]), \
                patch.object(delta.subprocess, "run"), redirect_stdout(StringIO()):
            return delta.check(Path.cwd(), "base")

    def test_guard_diagnostic_only_matches_the_first_error_line(self):
        # Go 1.27 -json events from #32544, with the continuation text shortened.
        test = "TestAssistantRootOnlyShrinks"
        events = [
            dict(Action="output", Test=test, OutputType="error",
                 Output="    assistant_root_test.go:654: Violated: RULE assistant-root-src-lines internal/assistant "
                        "has 308812 source lines, above its limit 307727: baseline 307727 + 0 allowances in the "
                        "tree; 308824 at the merge base\n"),
            dict(Action="output", Test=test, OutputType="error-continue", Output="        Fix: Move code. GOOD example\n"),
            dict(Action="output", Test=test, OutputType="error-continue", Output="        Verify: go test\n"),
            dict(Action="fail", Test=test), dict(Action="fail"),
        ]
        with patch.object(delta, "run_command") as run:
            run.return_value.returncode = 1
            run.return_value.stdout = "\n".join(json.dumps(dict(event, Package="archguard")) for event in events)
            errors, _ = delta.failures(Path.cwd(), "base")["archguard", test]
        self.assertEqual(errors, Counter([lines(308812)]))
        self.assertTrue(delta.inherited(test, Counter([lines(308824)]), errors))
        self.assertIsNone(delta.over_limit(test, lines(308812).rstrip() + ". WHY reason. FIX advice. GOOD example\n"))

    def test_existing_excess_can_shrink_or_stay_flat(self):
        for actual in (308812, 308824):
            with self.subTest(actual=actual):
                self.assertEqual(0, self.gate([lines(308824)], [lines(actual)]))

    def test_one_more_line_fails_even_with_a_tighter_limit(self):
        self.assertEqual(1, self.gate([lines(308824)], [lines(308825)]))
        self.assertEqual(1, self.gate([lines(308824)], [lines(308825, 307726)]))

    def test_limit_can_only_tighten(self):
        self.assertEqual(0, self.gate([lines(308824)], [lines(308812, 307726)]))
        self.assertEqual(1, self.gate([lines(308824)], [lines(308812, 307728)]))

    def test_hub_and_node_counts(self):
        for pkg in ("hub", "node"):
            with self.subTest(pkg=pkg):
                test = "TestRootPackageSizeOnlyShrinks/" + pkg
                old = f"Violated: RULE {pkg}-root internal/{pkg} test_files is 1454, above its limit 1445\n"
                new = old.replace("1454", "1453")
                self.assertEqual(0, self.gate([old], [new], test))
                self.assertEqual(1, self.gate([old], [new.replace("1445", "1446")], test))
                self.assertEqual(1, self.gate([old], [new.replace("test_files", "src_files")], test))

    def test_host_width_cannot_hide_a_gained_method(self):
        test = "TestAssistantHostWidthOnlyShrinks"
        old = ("Violated: RULE assistant-host-width internal/assistant/alpha's Host declares 5 methods, "
               "above the 3 it may (baseline 3; 5 at the merge base)\n")
        new = old.replace("5 methods", "4 methods")
        self.assertEqual(0, self.gate([old], [new], test))
        self.assertEqual(1, self.gate([old], [new.replace("base)", "base; gained Four)")], test))

    def test_new_assistant_metric_or_non_excess_fails(self):
        fields = ("Violated: RULE assistant-root-fields internal/assistant has 283 Service fields, "
                  "above its limit 282: baseline 282 + 0 allowances in the tree; 283 at the merge base\n")
        self.assertEqual(1, self.gate([lines(308824)], [fields]))
        self.assertEqual(1, self.gate([lines(308824)], [lines(307727)]))

    def test_improvement_cannot_cover_a_new_error_or_another_occurrence(self):
        for extra in ("new failure\n", lines(308812), lines(308811)):
            with self.subTest(extra=extra):
                self.assertEqual(1, self.gate([lines(308824)], [lines(308812), extra]))
        self.assertEqual(1, self.gate([lines(308824)], [lines(308824), lines(308812)]))

    def test_matches_each_occurrence_once_regardless_of_order(self):
        before = [lines(308824, 307726), lines(308820, 307727)]
        self.assertEqual(0, self.gate(before, [lines(308819), lines(308823, 307726)]))
        self.assertEqual(1, self.gate(before, [lines(308823, 307726)] * 2))

    def test_other_diagnostics_still_require_exact_matches(self):
        for old in ("gained 308824 lines\n", lines(308824).replace("limit", "budget"),
                    lines(308824).rstrip() + " with an extra finding\n"):
            with self.subTest(old=old):
                self.assertEqual(0, self.gate([old], [old]))
                self.assertEqual(1, self.gate([old], [old.replace("308824", "308812", 1)]))
                self.assertEqual(1, self.gate([old], [old, old]))
        self.assertEqual(1, self.gate([lines(308824)], [lines(308812)], "TestOther"))
