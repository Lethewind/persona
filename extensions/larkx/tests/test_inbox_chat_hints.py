"""Inbox chat settings through the plugin protocol, with no live backend or store."""
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))

from larkx_persona import hooks, main  # noqa: E402


class InboxChatHintsTest(unittest.TestCase):
    def plugin(self, **config):
        plugin = main.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
        store = mock.Mock(spec=["get_meta", "close", "chats_since", "chat", "inbox_topics"])
        store.get_meta.return_value = None
        with tempfile.TemporaryDirectory() as data_dir, mock.patch.object(main, "Store", return_value=store), \
                mock.patch.object(main.Connector, "start"):
            plugin.handle("initialize", {"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir},
                                         "config": config})
        self.addCleanup(plugin.connector.close)
        plugin.connector._ready.set()
        plugin.connector._signed_in = True
        plugin.connector._link_up = True
        store.reset_mock()
        return plugin

    def test_defaults_and_opaque_ids_keep_normal_status(self):
        for config in ({}, {"inbox_triage_chats": ["123", "g1", "oc_test", "Mixed.case:alpha-2"],
                            "inbox_exclude_chats": ["0123", "group", "c_group", "mixed.case:alpha-2"]}):
            with self.subTest(config=config):
                status = self.plugin(**config).handle("connector.status", {})
                self.assertEqual(status["state"], "ok")
                self.assertNotIn("guide", status)

    def test_each_field_explains_suspicious_entries_and_how_to_fix_them(self):
        for field in ("inbox_triage_chats", "inbox_exclude_chats"):
            for entry, issue in (("示例项目群", "名称"), ("Example Team", "名称"), ("", "空白"),
                                 ("  ", "空白"), (" g42 ", "空白"), ("room*", "通配符"), ("c?", "通配符"),
                                 ("12,34", "分隔符"), ("g1、g2", "分隔符"), ("g1；g2", "分隔符")):
                with self.subTest(field=field, entry=entry):
                    plugin = self.plugin(**{field: [entry]})
                    status = plugin.handle("connector.status", {})
                    self.assertEqual(status["state"], "ok")
                    hint, = status["guide"]
                    for text in (field, issue, "larkx_chats", "精确", "ID"):
                        self.assertIn(text, hint)
                    if entry.strip():
                        self.assertNotIn(entry.strip(), hint)
                    self.assertEqual(plugin.connector.store.mock_calls, [])

    def test_exact_overlap_alone_warns_once_without_showing_ids(self):
        ids = ["opaque.X", "987654321"]
        plugin = self.plugin(inbox_triage_chats=ids, inbox_exclude_chats=ids)
        hint, = plugin.handle("connector.status", {})["guide"]
        for text in ("inbox_triage_chats", "inbox_exclude_chats", "排除优先", "larkx_chats", "ID"):
            self.assertIn(text, hint)
        for value in ids:
            self.assertNotIn(value, hint)

    def test_untrimmed_triage_and_exclusions_past_the_limit_do_not_conflict(self):
        plugin = self.plugin(inbox_triage_chats=[" padded ", "past-limit"],
                             inbox_exclude_chats=["padded"] + ["g%d" % i for i in range(99)] + ["past-limit"])
        hint, = plugin.handle("connector.status", {})["guide"]
        self.assertIn("inbox_triage_chats", hint)
        self.assertNotIn("inbox_exclude_chats", hint)
        self.assertNotIn("排除优先", hint)

    def test_hints_are_bounded_redacted_and_appended_to_existing_guides(self):
        plugin = self.plugin(inbox_triage_chats=["合成群名", "triage*", "shared-id"] * 30,
                             inbox_exclude_chats=["exclude,other", " shared-id "] * 50,
                             command_hooks=["/example"])
        plugin.connector._link_up = False
        status = plugin.handle("connector.status", {})
        guide = status["guide"]
        self.assertEqual(guide[:2], ["长连接断了，正在重连。", hooks.NO_URL])
        self.assertEqual(len(guide), 5)
        self.assertIn("排除优先", guide[-1])
        for fragment in ("合成群名", "triage*", "exclude,other", "shared-id"):
            self.assertNotIn(fragment, str(status))
        self.assertEqual(plugin.handle("connector.status", {}), status)

    def test_inbox_matches_only_exact_ids_and_exclusion_wins(self):
        plugin = self.plugin(inbox_triage_chats=["示例群", "room*", "one,two", " padded ", "exact", "both"],
                             inbox_exclude_chats=[" both ", "exa*", "other,exact"])
        self.assertIn("排除优先", " ".join(plugin.handle("connector.status", {})["guide"]))
        store = plugin.connector.store
        store.chats_since.return_value = [
            {"id": cid, "name": "示例群", "kind": "group", "mute": "muted"}
            for cid in ("by-name", "room1", "one", "padded", "exact", "both")
        ]
        store.chat.return_value = None
        store.inbox_topics.return_value = {"": [{"position": 1, "mine": False, "at_me": False, "at": 1,
                                                 "sender": "u1", "sender_name": "Sender", "text": "Hello"}]}
        things = plugin.handle("connector.inbox.collect", {})["things"]
        self.assertEqual([thing["thread"] for thing in things], ["exact"])
