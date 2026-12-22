#!/usr/bin/env python3
"""The feature channels mock (scripts/mock/feature_channels_mock.py, #35374): a choice of the owner's own wins, then a
feature kept on its previous version (on Stable only), then the channel; each other channel lists what it would turn on
and off; PUT writes the channel and choices against their expected values and hands every other field on.

    python3 scripts/mock/test_feature_channels_mock.py
"""
import json
from pathlib import Path
import sys
import unittest

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import feature_channels_mock as fc  # noqa: E402


class Handler:
    def __init__(self, manager=None):
        self.headers, self.sent = ({"X-Persona-Manager": manager} if manager else {}), []

    def send_json(self, obj, status=200, headers=None):
        self.sent.append((status, obj))
        return True


class Hub:
    MANAGERS = {"default": "assistant"}

    @staticmethod
    def assistant_state(space="", archived=False):
        return {"manager": "assistant", **fc.fields()}


class Domain:
    hub = Hub


class Request:
    def __init__(self, body):
        self.body = json.dumps(body).encode()

    def json(self):
        return json.loads(self.body)


def decided(fid):
    return next(d for d in fc.fields()["features"] if d["id"] == fid)


def put(body, manager=None):
    h = Handler(manager)
    handled = fc.put(Domain, h, Request(body))
    return handled, h.sent


class FeatureChannelsMock(unittest.TestCase):
    def setUp(self):
        fc.seed()

    def test_the_channel_turns_on_its_stages(self):
        self.assertEqual(fc.fields()["feature_channel"], "stable")
        self.assertEqual(decided("verify_drawer"), {"id": "verify_drawer", "stage": "beta", "effective": False, "source": "channel", "cost": "none"})
        fc.STATE["stages"]["graph_narrow"] = "stable"  # no registered feature is stable now (#36568)
        self.assertTrue(decided("graph_narrow")["effective"])
        fc.STATE["stages"].clear()
        self.assertNotIn("terminal_webgl", [f["id"] for f in fc.fields()["features"]])
        self.assertIn("verify_drawer", fc.fields()["feature_channel_changes"]["beta"]["on"])
        self.assertIn("visual_answers_lane2b", fc.fields()["feature_channel_changes"]["dev"]["on"])
        self.assertEqual(decided("timeline_highlights")["cost"], "model")
        self.assertIsNone(fc.fields()["verify_drawer"])
        self.assertFalse(fc.fields()["timeline_highlights"])

    def test_a_choice_wins_and_kept_holds_only_on_stable(self):
        fc.STATE.update(channel="beta", choices={"review_report": False}, kept={"verify_drawer"})
        self.assertEqual((decided("review_report")["effective"], decided("review_report")["source"]), (False, "override"))
        self.assertEqual(decided("verify_drawer")["source"], "channel")
        fc.STATE["channel"] = "stable"
        self.assertEqual(decided("verify_drawer")["source"], "kept_previous")

    def test_put_writes_against_the_expected_values(self):
        handled, sent = put({"feature_channel": "beta", "expected_feature_channel": "stable"})
        self.assertTrue(handled)
        self.assertEqual((sent[0][0], sent[0][1]["feature_channel"]), (200, "beta"))
        _, sent = put({"feature_channel": "dev", "expected_feature_channel": "stable"})
        self.assertEqual(sent, [(409, {"code": "configuration_conflict"})])
        put({"feature_overrides": {"review_report": True}, "expected_feature_overrides": {"review_report": None}})
        self.assertEqual(decided("review_report")["source"], "override")
        put({"feature_overrides": {"review_report": None}, "expected_feature_overrides": {"review_report": True}})
        self.assertEqual(decided("review_report")["source"], "channel")
        put({"verify_drawer": False, "expected_ui_labs": {"verify_drawer": None}})
        self.assertIs(fc.fields()["verify_drawer"], False)

    def test_other_fields_and_managers_are_handed_on(self):
        self.assertFalse(put({"timezone": "UTC"})[0])
        self.assertFalse(put({"feature_channel": "beta"}, manager="other")[0])
        self.assertEqual(put({"feature_overrides": {"graph_narrow": True}})[1], [(400, {"code": "unknown_feature"})])


if __name__ == "__main__":
    unittest.main()
