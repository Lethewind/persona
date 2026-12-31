"""Offline Lark group sync, from decoder inputs through the SQLite cache to archive batches."""
import json
import os
import sys
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_feed_history import _FakeHub
from test_ws_receive import (
    FakeMessage, _backend, _decode_message_content, _fake_modules, _field_bytes, _field_varint,
    _message_raw, _parse_wire, _post_content, _rich_element, _text_content,
)
from larkx_persona import cards, forwards, real
from larkx_persona.connector import Connector, _archive_message
from larkx_persona.fixture import FixtureBackend, ME
from larkx_persona.store import Store


def card(data):
    return _field_bytes(20, json.dumps(data))


def forward(*children):
    return b"".join(_field_bytes(1, child) for child in children)


class MergeForwardContent:
    """The pinned full schema's messages field, plus embedded sender metadata."""
    def ParseFromString(self, raw):
        self.messages = []
        self.chatters = {"writer": SimpleNamespace(name="Reporter", isAnonymous=False),
                         "private": SimpleNamespace(name="Hidden name", isAnonymous=True)}
        for number, wire, value in _parse_wire(raw):
            if (number, wire) == (1, 2):
                child = FakeMessage()
                child.ParseFromString(value)
                for field, _, item in _parse_wire(value):
                    if field == 44:
                        child.isVisibleV2 = bool(item)
                    elif field == 54:
                        child.anonymousInfo = item
                child.HasField = lambda name, m=child: hasattr(m, name)
                self.messages.append(child)


def decode(kind, raw):
    if kind == 14:
        for number, wire, value in _parse_wire(raw):
            if (number, wire) == (20, 2):
                return "Preview", {"jsonCard": value.decode()}
    if kind == 11:
        envelope = MergeForwardContent()
        envelope.ParseFromString(raw)
        return "\n".join(decode(m.type, m.content)[0] for m in envelope.messages[:20]), {}
    return _decode_message_content(kind, raw)


class ArchiveContentTest(unittest.TestCase):
    def setUp(self):
        modules, _, full = _fake_modules()
        full.entities.MergeForwardContent = MergeForwardContent
        self.decoder = mock.Mock(side_effect=decode)
        modules["larkx.proto.decoders"].decode_message_content = self.decoder
        patch = mock.patch.dict(sys.modules, modules)
        patch.start()
        self.addCleanup(patch.stop)
        self.reader = _backend()

    def message(self, position, kind, content, **flags):
        return self.reader._decode_raw_message({
            "id": "item%d" % position, "chatId": "c_group", "chatType": 2, "position": position,
            "fromId": "u_b", "fromType": 2 if kind == 14 else 1, "type": kind,
            "content": content, "createTime": int(time.time()) - 60 + position, **flags,
        }, "c_group", False)

    def test_group_sync_extracts_substantive_text_and_urls(self):
        alert = {"header": {"title": {"tag": "plain_text", "content": "Queue alert"}},
                 "body": {"elements": [
                     {"tag": "div", "text": {"tag": "lark_md", "content": "Worker unavailable"},
                      "fields": [{"text": {"tag": "plain_text", "content": "Backlog 342"}},
                                 {"text": {"tag": "markdown", "content": "Retries 19"}}],
                      "extra": {"tag": "button", "text": "Inspect", "url": "https://example.org/log"}},
                     {"tag": "note", "elements": [{"tag": "plain_text", "content": "Check capacity"}]},
                     {"tag": "div", "visible": False, "text": "Hidden field"},
                 ]}}
        approval = {"header": {"title": "Approval pending"}, "elements": [
            {"tag": "column_set", "columns": [{"elements": [
                {"tag": "markdown", "content": "Release candidate"},
                {"tag": "button", "text": {"tag": "plain_text", "content": "Review"},
                 "behaviors": [{"type": "callback", "value": {"text": "Callback data"}},
                               {"type": "open_url", "default_url": "https://example.org/review"}]}]}]}]}
        post = _post_content("Recovery notes", {
            "p": _rich_element(3, children=["first", "at", "link", "image"]),
            "first": _rich_element(1, _field_bytes(1, "Drain tasks ")),
            "at": _rich_element(5, _field_bytes(1, "42") + _field_bytes(2, "@team")),
            "link": _rich_element(6, _field_bytes(1, "https://example.org/doc") + _field_bytes(2, "Guide")),
            "image": _rich_element(2, _field_bytes(4, "sample_image")),
            "quote": _rich_element(29, _field_bytes(1, "Retry later")),
            "code": _rich_element(31, _field_varint(1, 2) + _field_bytes(2, "run --safe")),
            "v2": _rich_element(37, _field_bytes(2, _field_bytes(1, _field_bytes(1, "check()")))),
        })
        thread = forward(
            _message_raw(msg_type=11, create_time=120, content=forward(
                _message_raw(create_time=140, content=_text_content("Queue recovered")),
                _message_raw(create_time_ms=130000, content=_text_content("Resumed workers")))),
            _message_raw(from_id="writer", create_time=100, content=_text_content("Found cause")),
            _message_raw(msg_type=14, create_time=110, content=card({
                "elements": [{"tag": "button", "text": "Trace", "url": "https://example.org/trace"}]})))
        messages = [self.message(1, 14, card(alert)),
                    self.message(2, 14, card(approval)),
                    self.message(3, 2, post), self.message(4, 11, thread)]
        backend = FixtureBackend()
        backend._history_messages = lambda: messages
        backend._feed_items = lambda: [{"id": "c_group", "name": "Test group", "kind": "group",
                                        "mute": "normal", "done": False, "last_position": 4, "unread": 4}]
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        connector = Connector(backend, Store(os.path.join(tmp.name, "test.db")), _FakeHub())
        self.addCleanup(connector.store.close)
        self.addCleanup(connector.close)
        connector._signed_in = connector._link_up = True
        connector._account_id = ME
        connector.catch_up()
        batch, = connector.archive_changes({})["batches"]
        rows = batch["messages"]
        self.assertEqual([row["id"] for row in rows], [m["id"] for m in messages])
        self.assertEqual(rows, connector.archive_history({"chat": "c_group"})["messages"])
        self.assertEqual(rows[0]["sender_type"], "bot")
        self.assertEqual(rows[3]["sender_id"], "u_b")
        self.assertFalse(any(call.args[0] == 11 for call in self.decoder.call_args_list))
        expected = [
            ["Queue alert", "Worker unavailable", "Backlog 342", "Retries 19", "Inspect", "Check capacity"],
            ["Approval pending", "Release candidate", "Review"],
            ["Recovery notes", "Drain tasks", "@team", "Guide", "Retry later", "run --safe", "check()"],
            ["Found cause", "Trace", "Resumed workers", "Queue recovered"],
        ]
        urls = ["https://example.org/" + path for path in ("log", "review", "doc", "trace")]
        for group in (expected, [[url] for url in urls]):
            missing = [part for row, parts in zip(rows, group) for part in parts if part not in row["text"]]
            self.assertGreater(1 - len(missing) / sum(map(len, group)), 0.95, missing)
        self.assertIn("[Guide](https://example.org/doc)", rows[2]["text"])
        self.assertIn("> Retry later", rows[2]["text"])
        self.assertIn("```", rows[2]["text"])
        text = rows[3]["text"]
        self.assertIn("Reporter", text)
        self.assertLess(text.index("Found cause"), text.index("Trace"))
        self.assertLess(text.index("Resumed workers"), text.index("Queue recovered"))
        self.assertIn("  - 1970-01-01 00:02:10 UTC", text)
        self.assertNotIn("mentioned", rows[3])
        for noise in ("Hidden field", "Callback data", "behaviors", "sample_image", "property", "elements"):
            self.assertNotIn(noise, "\n".join(row["text"] for row in rows))

    def test_removed_cached_records_never_export_rich_bodies_or_media(self):
        for kind in ("CARD", "POST", "MERGE_FORWARD"):
            for flag in ("deleted", "recalled"):
                row = {"id": "gone", "position": 1, "type": kind, "at": 120, "sender": "u_b",
                       "sender_name": "Author", "mine": False, "text": "Retained", "markdown": "Private",
                       "media": [{"key": "hidden"}], flag: True}
                archived = _archive_message(row)
                self.assertFalse(archived["text"])
                self.assertNotIn("media", archived)

    def test_alternate_post_and_card_rich_text_fields(self):
        rich = {"elementIds": ["link"], "elements": {"dictionary": {
            "link": {"tag": 17, "property": _field_bytes(1, "https://example.org/page"), "childIds": ["label"]},
            "label": {"tag": 1, "property": _field_bytes(1, "Details")},
        }}}
        for kind, field, output in (("POST", "richTextWithMd", "markdown"), ("CARD", "richtext", "text")):
            row = real.normalize({"msg_type_name": kind, "content_data": {field: rich}}, lambda *_: "")
            self.assertIn("[Details](https://example.org/page)", row[output])

    def test_hidden_children_are_not_decoded_and_anonymous_senders_stay_hidden(self):
        payload = forward(
            _message_raw(content=_text_content("Removed"), is_removed=True),
            _message_raw(content=_text_content("Deleted"), is_no_trace_removed=True),
            _message_raw(content=_text_content("Invisible")) + _field_varint(44, 0),
            _message_raw(from_id="private", content=_text_content("Visible message")),
            _message_raw(from_id="writer", content=_text_content("Anonymous")) + _field_bytes(54, b""),
            _message_raw(from_id="unknown", content=_text_content("No name")))
        row = self.message(1, 11, payload + _field_bytes(4, "Private title"))
        self.assertEqual(row["text"], "- Visible message\n- Anonymous\n- No name")
        self.assertEqual(self.decoder.call_count, 3)
        for flag in ("isRemoved", "isDeleted", "isNoTraceRemoved"):
            self.assertFalse(self.message(1, 11, payload, **{flag: True})["text"])
        self.assertEqual(self.decoder.call_count, 3)
        legacy = real.normalize({"msg_type_name": "MERGE_FORWARD", "content": "Private preview",
                                 "content_data": {"messages": [{"isDeleted": True, "type": 4,
                                                                "content": _text_content("Hidden")}]}},
                                lambda *_: "")
        self.assertEqual(legacy["text"], "…")
        self.assertEqual(self.decoder.call_count, 3)

    def test_nested_and_wide_forwards_share_one_budget(self):
        raw = forward(_message_raw(content=_text_content("Too deep")))
        for _ in range(forwards.MAX_DEPTH):
            raw = forward(_message_raw(msg_type=11, content=raw))
        self.assertTrue(self.message(1, 11, raw)["text"].endswith("…"))
        self.decoder.assert_not_called()
        wide = forward(*[_message_raw(content=_text_content("entry"))] * forwards.MAX_MESSAGES)
        raw = forward(_message_raw(msg_type=11, content=wide), _message_raw(content=_text_content("Too late")))
        text = self.message(2, 11, raw)["text"]
        self.assertEqual(text.count("entry"), forwards.MAX_MESSAGES - 1)
        self.assertTrue(text.endswith("…"))
        self.assertNotIn("Too late", text)
        self.assertEqual(self.decoder.call_count, forwards.MAX_MESSAGES - 1)
        self.assertEqual(self.message(3, 11, b"x" * (forwards.MAX_BYTES + 1))["text"], "…")
        long = forward(_message_raw(content=_text_content("x" * forwards.MAX_TEXT)))
        self.assertEqual(len(self.message(4, 11, long)["text"]), forwards.MAX_TEXT)

    def test_broken_child_does_not_lose_a_later_post_or_promote_its_mentions(self):
        post = _post_content("Follow up", {
            "user": _rich_element(5, _field_bytes(1, "7001") + _field_bytes(2, "@reader")),
            "link": _rich_element(6, _field_bytes(1, "https://example.org/note") + _field_bytes(2, "Note")),
        })
        row = self.message(1, 11, forward(_message_raw(msg_type=11, content=b"\x0a\xff"),
                                          _message_raw(msg_type=2, content=post)))
        self.assertIn("…", row["text"])
        self.assertIn("@reader", row["text"])
        self.assertIn("[Note](https://example.org/note)", row["text"])
        self.assertFalse(row["at_me"])
        self.assertEqual(row["mentions"], [])

    def test_card_limits_and_fallbacks_never_copy_layout_or_callbacks(self):
        raw = json.dumps({"elements": [
            {"tag": "button", "text": "Rejected", "url": "javascript:bad"},
            {"tag": "button", "text": "Hidden", "visible": False, "property": {"content": "Secret"}},
            {"tag": "plain_text", "content": "A" * cards.CARD_TEXT_MOST},
        ]})
        text = cards.summary({"jsonCard": raw}, "")
        self.assertEqual(len(text), cards.CARD_TEXT_MOST)
        self.assertTrue(text.endswith("…"))
        self.assertIn("Rejected", text)
        self.assertNotIn("javascript", text)
        self.assertNotIn("Secret", text)
        for bad in ('{"body":', "{" + "x" * 1_000_000, "[" * 1100):
            text = cards.summary({"jsonCard": bad, "cardHeader": {"title": "Build"},
                                  "cardDesc": "Failed", "actionUrl": "https://example.org/build"}, bad)
            self.assertTrue(text.endswith("Build\nFailed\nhttps://example.org/build"))


if __name__ == "__main__":
    unittest.main()
