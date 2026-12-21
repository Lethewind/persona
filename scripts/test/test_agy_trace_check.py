"""Tests for the dependency-free AGY TLA<->Go edge / JSONL trace checker.

The checker lives in scripts/ci (not a package); load it by path. These tests
also act as the checker's own mutation proof: every invariant rule has a trace
that must fail, and the canonical exported scenario must pass.
"""

import importlib.util
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CHECKER_PATH = ROOT / "scripts" / "ci" / "agy_trace_check.py"

spec = importlib.util.spec_from_file_location("agy_trace_check", CHECKER_PATH)
checker = importlib.util.module_from_spec(spec)
sys.modules["agy_trace_check"] = checker
spec.loader.exec_module(checker)


def event(**overrides):
    """A minimal legal Enqueue event; tests override one field at a time."""
    base = {
        "seq": 1,
        "seed": 35511,
        "edge": "Enqueue",
        "gen_before": 0,
        "gen_after": 0,
        "marker_before": 0,
        "marker_after": 0,
        "queue_len_before": 0,
        "queue_len_after": 1,
        "applied_before": 0,
        "applied_after": 0,
    }
    base.update(overrides)
    return base


class EdgeAlignmentTests(unittest.TestCase):
    def test_tla_and_go_edge_sets_match(self):
        tla = checker.parse_tla_edges()
        go = checker.parse_go_edges()
        self.assertEqual(tla, go)
        # The frozen model and kernel enumerate exactly these 20 transitions.
        self.assertEqual(len(tla), 20)
        for name in (
            "Enqueue", "AdmitFresh", "Steer", "TsSettle", "GoApply",
            "SendNowDeliver", "SendNowReject", "CrashTs", "ReconcileGo",
        ):
            self.assertIn(name, tla)

    def test_edge_set_problems_empty(self):
        self.assertEqual(checker.edge_set_problems(), [])


class TraceRuleTests(unittest.TestCase):
    def setUp(self):
        self.allowed = checker.parse_tla_edges()

    def violations(self, *events):
        return checker.validate_events(list(events), self.allowed)

    def test_legal_enqueue_passes(self):
        self.assertEqual(self.violations(event()), [])

    def test_unknown_edge_rejected(self):
        v = self.violations(event(edge="BogusEdge"))
        self.assertTrue(any(x.rule == "edge.allowed" for x in v))

    def test_steer_requires_generation_step_and_marker_reset(self):
        # Correct Steer: gen 1->2, marker 1->0, queue 1->0.
        good = event(
            edge="Steer", gen_before=1, gen_after=2,
            marker_before=1, marker_after=0,
            queue_len_before=1, queue_len_after=0,
        )
        self.assertEqual(self.violations(good), [])
        # M1 mutation: Steer leaves the stale marker behind.
        stale = dict(good, marker_after=1)
        rules = {x.rule for x in self.violations(stale)}
        self.assertIn("guard.marker_reset", rules)
        self.assertIn("I3Fence", rules)
        # Wrong generation delta.
        bad_gen = dict(good, gen_after=3)
        self.assertTrue(any(x.rule == "guard.gen" for x in self.violations(bad_gen)))
        # Wrong queue delta.
        bad_q = dict(good, queue_len_after=1)
        self.assertTrue(any(x.rule == "guard.queue" for x in self.violations(bad_q)))

    def test_i3_stale_marker_detected_without_steer_context(self):
        v = self.violations(event(
            edge="FgWork", gen_before=2, gen_after=2,
            marker_after=1, queue_len_after=0,
        ))
        self.assertTrue(any(x.rule == "I3Fence" for x in v))

    def test_i5_future_applied_and_completion_detected(self):
        v = self.violations(event(
            edge="GoApply", gen_before=1, gen_after=1,
            applied_before=0, applied_after=2,
            queue_len_after=0, decision="applied",
        ))
        self.assertTrue(any(x.rule == "I5Align" and "applied" in x.detail for x in v))
        v = self.violations(event(
            edge="TsSettle", gen_before=1, gen_after=1,
            completion_gen=2, queue_len_after=0,
        ))
        self.assertTrue(any(x.rule == "I5Align" and "completion" in x.detail for x in v))

    def test_i1_negative_queue_detected(self):
        v = self.violations(event(queue_len_before=-1, queue_len_after=-1))
        self.assertTrue(any(x.rule == "I1Conserve" for x in v))

    def test_i2_stuck_and_i4_rejected_projections(self):
        v = self.violations(event(edge="FgWork", fg="stuck", queue_len_after=0))
        self.assertTrue(any(x.rule == "I2NoStuck" for x in v))
        v = self.violations(event(edge="FgWork", fg="rejected", queue_len_after=0))
        self.assertTrue(any(x.rule == "I4NoReject" for x in v))

    def test_unsafe_cancel_reject_is_the_one_allowed_rejection(self):
        good = event(
            edge="SendNowReject", gen_before=3, gen_after=3,
            queue_len_before=0, queue_len_after=0,
            reason="cancel_unavailable",
        )
        self.assertEqual(self.violations(good), [])
        # A blanket busy rejection with any other reason violates I4/guard.
        bad = dict(good, reason="background_tasks", fg="rejected")
        v = self.violations(bad)
        self.assertTrue(any(x.rule == "I4NoReject" for x in v))
        self.assertTrue(any(x.rule == "guard.reject" for x in v))

    def test_reject_must_not_change_state(self):
        v = self.violations(event(
            edge="SendNowReject", reason="cancel_unavailable",
            gen_before=2, gen_after=3, queue_len_before=0, queue_len_after=0,
        ))
        self.assertTrue(any(x.rule == "guard.reject" for x in v))

    def test_seq_must_increase(self):
        a = event(seq=1)
        b = event(seq=1, edge="Enqueue", queue_len_before=1, queue_len_after=2)
        v = self.violations(a, b)
        self.assertTrue(any(x.rule == "seq.order" for x in v))

    def test_violation_carries_seed_and_repro(self):
        v = self.violations(event(edge="Bogus"))
        self.assertEqual(v[0].seed, 35511)
        rendered = v[0].render()
        self.assertIn("RAPID_SEED=35511", rendered)


class PathTriggerTests(unittest.TestCase):
    def test_trigger_paths(self):
        should, hit = checker.should_run([
            "server/internal/agentexec/agy/turnfsm/queue.go",
            "server/internal/node/agy_stop.go",
            "server/internal/node/steerrest/agy_stop.go",
            "integrations/antigravity/src/turn-machine.ts",
            "integrations/antigravity/src/work-progress.ts",
            "server/internal/agentexec/agy/turnfsm/tla/AgyTurnRecon.tla",
        ])
        self.assertTrue(should)
        self.assertEqual(len(hit), 6)

    def test_unrelated_paths_skip(self):
        should, hit = checker.should_run([
            "web/src/pages/Home.tsx",
            "apple/Shared/Views/Foo.swift",
            "server/internal/hub/routes.go",
            "docs/design/README.md",
        ])
        self.assertFalse(should)
        self.assertEqual(hit, [])

    def test_agy_node_wildcard(self):
        self.assertTrue(checker.path_matches_trigger("server/internal/node/agyfoo_bar.go"))
        self.assertFalse(checker.path_matches_trigger("server/internal/node/agysubagent/x.go"))


if __name__ == "__main__":
    unittest.main()
