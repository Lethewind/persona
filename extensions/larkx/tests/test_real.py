"""The backend on the real LarkAgentX, with no network and no account: a push in LarkAgentX's own wire format through its
decoders, and credentials restored from the hub's store. It needs what the program downloads on first start, from the
data directory of an installed extension or a run of its own:
  LARKX_UPSTREAM=<its larkagentx-… directory> LARKX_DEPS=<its deps-… directory> python3 tests/test_real.py"""
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
sys.path.insert(0, os.path.join(ROOT, "src"))

UPSTREAM = os.environ.get("LARKX_UPSTREAM", "")
DEPS = os.environ.get("LARKX_DEPS", "")

from larkx_persona.real import RealBackend, SendPreparationError, SendRejectedError, mute_state, parse_markdown_rich_text


class OutboundMarkdownTest(unittest.TestCase):
    def test_nested_styles_and_mentions_inside_links(self):
        targets = [{"id": "7001", "name": "Alice"}]
        url = "https://example.com"
        body = f"**outer _inner_ [docs]({url})** [**@Alice**]({url})"
        with self.assertRaises(ValueError):
            parse_markdown_rich_text(body, targets)
        blocks, inner, _, _ = parse_markdown_rich_text(body + " @Alice", targets)
        nodes = blocks[0][1]
        self.assertIn(("bold_italic", "inner"), nodes)
        self.assertIn(("link", "docs", url, "bold"), nodes)
        self.assertIn(("link", "@Alice", url, "bold"), nodes)
        self.assertEqual(sum(node[0] == "at" for node in nodes), 1)
        self.assertEqual(inner, "outer inner docs @Alice @Alice")

    def test_plain_text_without_mentions_stays_non_rich(self):
        blocks, inner, has_rich, has_md = parse_markdown_rich_text("@Example hi\n普通换行 2 * 3 * 4")
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, "@Example hi\n普通换行 2 * 3 * 4")
        self.assertEqual([b[0] for b in blocks], ["line", "line"])

    def test_inline_markdown_and_mentions_parse_together(self):
        text = "@Alice **Root cause**: call `fetch_report` and check [docs](https://example.com/doc) *italic* `not @Alice`"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(text, mentions=[{"id": "7001", "name": "Alice"}])
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual(blocks[0][0], "line")
        nodes = blocks[0][1]
        self.assertEqual(nodes[0], ("at", {"id": "7001", "name": "Alice"}))
        self.assertIn(("bold", "Root cause"), nodes)
        self.assertIn(("code", "fetch_report"), nodes)
        self.assertIn(("link", "docs", "https://example.com/doc"), nodes)
        self.assertIn(("italic", "italic"), nodes)
        # @Alice inside inline code stays literal code, not an AT element
        self.assertIn(("code", "not @Alice"), nodes)
        self.assertEqual(inner, "@Alice Root cause: call fetch_report and check docs italic not @Alice")

    def test_blocks_code_quote_lists_and_headings_parse(self):
        text = "\n".join([
            "## Summary",
            "1. Step one **check**",
            "2. Step two @Alice",
            "- Item A",
            "- Item B",
            "> Quoted line",
            "```python",
            "print(1)",
            "```",
        ])
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(text, mentions=[{"id": "7001", "name": "Alice"}])
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual([b[0] for b in blocks], ["line", "ol", "ul", "quote", "code_block"])
        self.assertEqual(blocks[0][1], [("bold", "Summary")])
        self.assertEqual(blocks[1][1], 1)
        self.assertEqual(blocks[1][2][1], [("text", "Step two "), ("at", {"id": "7001", "name": "Alice"})])
        self.assertEqual(blocks[4], ("code_block", "python", "print(1)"))
        self.assertIn("1. Step one check", inner)

    def test_unsafe_link_scheme_degrades_to_plain_text(self):
        blocks, inner, has_rich, has_md = parse_markdown_rich_text("Click [bad](javascript:alert(1))")
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, "Click [bad](javascript:alert(1))")
        self.assertEqual(blocks, [("line", [("text", "Click [bad](javascript:alert(1))")])])

    def test_unwritten_mention_raises(self):
        with self.assertRaises(ValueError):
            parse_markdown_rich_text("**bold** without mention", mentions=[{"id": "7001", "name": "Alice"}])

    def test_overlong_ordered_list_marker_and_nested_fence_info_string(self):
        # CommonMark limits ordered-list markers to 1-9 digits so protobuf int32 start never overflows.
        blocks, inner, has_rich, has_md = parse_markdown_rich_text("202611270001. note")
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(blocks, [("line", [("text", "202611270001. note")])])
        self.assertEqual(inner, "202611270001. note")

        # A line like ```python inside a fenced code block is content, not a closing fence.
        nested = "```markdown\nExample:\n```python\nprint(1)\n```"
        blocks, _, has_rich, has_md = parse_markdown_rich_text(nested)
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual(blocks, [("code_block", "markdown", "Example:\n```python\nprint(1)")])

    def test_underscore_identifiers_stay_plain_while_word_bounded_underscores_format(self):
        plain = "snake_case foo_bar_baz _leading_only trailing_only_ 1_2_3"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(plain)
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, plain)
        self.assertEqual(blocks, [("line", [("text", plain)])])

        styled = "_italic_ __bold__ ___both___ ~~strike~~ ***tri***"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(styled)
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        nodes = blocks[0][1]
        for expected in (("italic", "italic"), ("bold", "bold"), ("bold_italic", "both"),
                         ("strike", "strike"), ("bold_italic", "tri")):
            self.assertIn(expected, nodes)
        self.assertEqual(inner, "italic bold both strike tri")

    def test_bare_urls_stay_plain_and_do_not_split_mentions(self):
        bare = "See https://example.com/@Alice for details"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(bare)
        self.assertFalse(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(inner, bare)

        with self.assertRaises(ValueError):
            parse_markdown_rich_text(bare, mentions=[{"id": "7001", "name": "Alice"}])

        blocks, inner, has_rich, has_md = parse_markdown_rich_text(
            "@Alice check https://example.com/@Alice",
            mentions=[{"id": "7001", "name": "Alice"}],
        )
        self.assertTrue(has_rich)
        self.assertFalse(has_md)
        self.assertEqual(blocks[0][1], [("at", {"id": "7001", "name": "Alice"}), ("text", " check https://example.com/@Alice")])

    def test_hr_and_gfm_tables_parse_as_markdown_while_pipes_without_sep_stay_plain(self):
        md = "---\n\n| Col | Val |\n| --- | :---: |\n| a | b |"
        blocks, inner, has_rich, has_md = parse_markdown_rich_text(md)
        self.assertTrue(has_rich)
        self.assertTrue(has_md)
        self.assertEqual([b[0] for b in blocks], ["hr", "line", "table"])
        self.assertIn("---", inner)
        self.assertIn("Col | Val", inner)
        self.assertIn("a | b", inner)

        _, plain_inner, plain_rich, plain_md = parse_markdown_rich_text("plain | pipes | only")
        self.assertFalse(plain_rich)
        self.assertFalse(plain_md)
        self.assertEqual(plain_inner, "plain | pipes | only")


class MuteStateTest(unittest.TestCase):
    def test_reminder_fields_preserve_presence_and_never_use_mute_at_all(self):
        cases = [
            (None, "unknown"),
            ({}, "unknown"),
            ({"isRemind": False}, "muted"),
            ({"isRemind": True}, "normal"),
            ({"userSetting": {"isRemind": False}}, "muted"),
            ({"userSetting": {"isRemind": True}}, "normal"),
            ({"userSetting": {}}, "unknown"),
            ({"userSetting": {"isMuteAtAll": True}}, "unknown"),
            ({"userSetting": {"isMuteAtAll": False}}, "unknown"),
            ({"isRemind": False, "userSetting": {"isRemind": True}}, "unknown"),
            ({"isRemind": 0}, "unknown"),
            ({"isRemind": 1}, "unknown"),
            ({"isRemind": "false"}, "unknown"),
            ({"userSetting": {"isRemind": "false"}}, "unknown"),
        ]
        for info, expected in cases:
            with self.subTest(info=info):
                self.assertEqual(mute_state(info), expected)

    def test_chat_info_keeps_existing_fields_and_returns_the_mute_state(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        info = {"name": "项目群", "lastMessagePosition": 42, "userSetting": {"isRemind": False}}
        backend._client.get_chat_info.return_value = info
        self.assertEqual(backend.chat_info("6001"), {"name": "项目群", "last_position": 42, "mute": "muted"})
        for empty in (None, {}, {"userSetting": {}}, []):
            with self.subTest(empty=empty):
                backend._client.get_chat_info.return_value = empty
                self.assertEqual(backend.chat_info("6001"), {"name": "", "last_position": 0, "mute": "unknown"})

    def test_chat_infos_batches_pull_chats_by_ids_and_handles_missing_entries(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        self.assertEqual(backend.chat_infos([]), {})
        backend._client.api.assert_not_called()

        backend._client.api.return_value = {
            "chats": {
                "6001": {"id": "6001", "name": "安静群", "lastMessagePosition": 12, "userSetting": {"isRemind": False}},
                "6002": {"id": "6002", "name": "项目群", "lastMessagePosition": 34, "userSetting": {"isRemind": True}},
                "6003": {"id": "6003", "name": "未返回提醒状态", "lastMessagePosition": 5},
            },
            "unauthorizedChatIds": ["6004"],
        }
        got = backend.chat_infos(["6001", "6002", "6003", "6004", "6001"])
        backend._client.api.assert_called_once_with(
            "chats.PullChatsByIdsRequest", {"chatIds": ["6001", "6002", "6003", "6004"]})
        self.assertEqual(got, {
            "6001": {"name": "安静群", "last_position": 12, "mute": "muted"},
            "6002": {"name": "项目群", "last_position": 34, "mute": "normal"},
            "6003": {"name": "未返回提醒状态", "last_position": 5, "mute": "unknown"},
            "6004": {"name": "", "last_position": 0, "mute": "unknown"},
        })

        backend._client.api.return_value = None
        self.assertEqual(backend.chat_infos(["6001"]), {"6001": {"name": "", "last_position": 0, "mute": "unknown"}})

    def test_chat_info_says_a_member_count_only_when_feishu_does(self):
        # memberCount (Chat field 12 of the pinned proto) becomes members; anything but a positive whole number is no
        # count at all, so the connector leaves chat_members out instead of guessing.
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        for count, want in ((6, 6), ("12", 12), (" 3 ", 3), (0, None), (-2, None), (True, None), (2.5, None),
                            ("6人", None), ("²", None), ("", None), (None, None)):
            with self.subTest(memberCount=count):
                backend._client.get_chat_info.return_value = {"name": "项目群", "lastMessagePosition": 4, "memberCount": count}
                got = backend.chat_info("6001")
                self.assertEqual(got.get("members"), want)
                self.assertEqual((got["name"], got["last_position"]), ("项目群", 4))
        backend._client.api.return_value = {"chats": {"6001": {"id": "6001", "memberCount": 40}, "6002": {"id": "6002"}}}
        got = backend.chat_infos(["6001", "6002"])
        self.assertEqual(got["6001"]["members"], 40)
        self.assertNotIn("members", got["6002"])


class OwnerReactionsTest(unittest.TestCase):
    def test_reaction_counts_omit_people_deleted_and_unrequested_reactions(self):
        backend = RealBackend(ROOT, "", "test")
        backend._client = mock.Mock()
        backend._client.api.return_value = {"messageReactions": [
            {"messageId": "m1", "reactions": [{"type": "OK", "count": 2, "userIds": ["u"]},
                                              {"type": "DONE", "count": 0}]},
            {"messageId": "other", "reactions": [{"type": "OK", "count": 1}]}]}
        self.assertEqual(backend.reaction_counts(["m1"]), {"m1": {"OK": 2}})
        backend._client.api.assert_called_once_with(
            "reactions.PullReactionsRequest", {"messageIds": ["m1"], "fetchUsers": False})

        backend._auth = mock.Mock(user_id="u")
        mine = {}
        self.assertEqual(backend.reaction_counts(["m1"], mine), {"m1": {"OK": 2}})
        self.assertEqual(mine, {"m1": ["OK"]})

    def test_only_the_users_current_reactions_count(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id=7001)
        backend._client = mock.Mock()
        backend._client.api.return_value = {"messageReactions": [
            {"messageId": "m1", "reactions": [{"type": "OK", "userIds": ["7001", "7002"]},
                                              {"type": "SMILE", "userIds": ["7002"]}]},
            {"messageId": "m2", "reactions": [{"type": "DONE", "userIds": ["7002"]}]},
            {"messageId": "m9", "reactions": [{"type": "OK", "userIds": ["7001"]}]},
        ]}
        self.assertEqual(backend.owner_reactions(["m1", "m2", "m3"]), {"m1": ["OK"], "m2": [], "m3": []})
        backend._client.api.assert_called_once_with(
            "reactions.PullReactionsRequest", {"messageIds": ["m1", "m2", "m3"], "fetchUsers": True})

    def test_an_empty_answer_is_no_reactions(self):
        backend = RealBackend(ROOT, "", "test")
        backend._auth = mock.Mock(user_id="7001")
        backend._client = mock.Mock()
        backend._client.api.return_value = None
        self.assertEqual(backend.owner_reactions(["m1"]), {"m1": []})


@unittest.skipUnless(UPSTREAM and DEPS, "needs LARKX_UPSTREAM and LARKX_DEPS")
class RealTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        sys.path[:0] = [UPSTREAM, DEPS]
        cls.home = tempfile.TemporaryDirectory()
        os.environ["LARKX_HOME"] = cls.home.name
        import larkx
        from larkx import media
        from larkx.proto import decoders
        from larkx.proto import gateway
        from larkx.proto import lark_all_pb2 as lark
        from larkx.proto import proto_pb2 as P
        cls.larkx, cls.media, cls.decoders, cls.P = larkx, media, decoders, P
        cls.gateway, cls.full_lark = gateway, lark
        cls.anchor = lark.entities.RichTextElement.AnchorProperty
        cls.image = lark.entities.RichTextElement.ImageProperty

    @classmethod
    def tearDownClass(cls):
        cls.home.cleanup()

    def frame(self, messages, at_me=()):
        P = self.P
        push = P.PushMessagesRequest()
        for m in messages:
            push.messages[m.id].CopyFrom(m)
        for key in at_me:
            push.messagesAtMe[key] = True
        packet = P.Packet()
        packet.cmd = 6
        packet.payload = push.SerializeToString()
        frame = P.Frame()
        frame.payload = packet.SerializeToString()
        return frame.SerializeToString()

    def message(self, msg_id, msg_type, content, chat_type=2, root=""):
        m = self.P.entities.Message()
        m.id, m.fromId, m.chatId = msg_id, "7001", "6001"
        m.type = msg_type
        m.chatType = chat_type
        m.createTime = 1793000000
        m.position = 42
        m.content = content
        if root:
            m.rootId = root
        return m

    def text(self, value):
        tc = self.P.TextContent()
        tc.text = value
        return tc.SerializeToString()

    def normalized(self, raw):
        from larkx_persona.real import normalize
        return [normalize(m, self.media.extract_resource_key) for m in self.decoders.decode_push_messages(raw)]

    def forward_reply(self, message_id="new-message"):
        response = self.full_lark.messages.PutTransmitMessageResponse()
        response.messages["6002"].id = message_id
        packet = self.P.Packet(status=0, payload=response.SerializeToString())
        return packet.SerializeToString()

    def test_forward_message_builds_cmd_51_for_a_group(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.forward_reply()

        result = backend.forward_message("9001", "6002", cid="cid-fixed")

        packet = self.P.Packet.FromString(backend._client._gateway_post.call_args.args[0].SerializeToString())
        request = self.full_lark.messages.PutTransmitMessageRequest.FromString(packet.payload)
        self.assertEqual(packet.cmd, 51)
        self.assertEqual((list(request.chatIds), request.messageId, request.version), (["6002"], "9001", 1))
        self.assertEqual(dict(request.cids), {"6002": "cid-fixed"})
        self.assertEqual((result["message_id"], result["status"]), ("new-message", 0))

    def test_forward_message_builds_topic_target(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.forward_reply()

        backend.forward_message("9001", "6002", thread_id="7001", cid="cid-topic")

        packet = self.P.Packet.FromString(backend._client._gateway_post.call_args.args[0].SerializeToString())
        request = self.full_lark.messages.PutTransmitMessageRequest.FromString(packet.payload)
        self.assertEqual(list(request.chatIds), [])
        self.assertEqual(request.targets["6002"].targetType, self.full_lark.messages.TOPIC_ONLY)
        self.assertEqual(dict(request.targets["6002"].threadIdsCidsMap), {"7001": "cid-topic"})

    def test_forward_message_rejects_invalid_ids_before_gateway(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        for args in (("", "6002"), ("9x", "6002"), ("9001", ""), ("9001", "0"), ("9001", "6002", "bad")):
            with self.subTest(args=args), self.assertRaises(ValueError):
                if len(args) == 3:
                    backend.forward_message(args[0], args[1], thread_id=args[2])
                else:
                    backend.forward_message(args[0], args[1])
        backend._client._gateway_post.assert_not_called()

    def test_forward_message_transmits_gateway_exception(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        error = RuntimeError("gateway unavailable")
        backend._client._gateway_post.side_effect = error

        with self.assertRaises(RuntimeError) as raised:
            backend.forward_message("9001", "6002", cid="cid-fixed")
        self.assertIs(raised.exception, error)

    def test_forward_message_generates_a_cid_when_omitted(self):
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client._gateway_post.return_value = self.forward_reply()

        backend.forward_message("9001", "6002")

        packet = self.P.Packet.FromString(backend._client._gateway_post.call_args.args[0].SerializeToString())
        request = self.full_lark.messages.PutTransmitMessageRequest.FromString(packet.payload)
        self.assertRegex(request.cids["6002"], r"^[A-Za-z0-9]{10}$")

    def test_calendar_card_on_push_and_position_history(self):
        from larkx_persona import calendar_card
        from larkx.client import LarkClient
        with mock.patch.object(self.decoders, "decode_message_content", self.decoders.decode_message_content):
            calendar_card.install()
            calendar_card.install()
            card = self.full_lark.entities.GeneralCalendarContent()
            card.calendarType = card.RSVP_CARD
            info = card.rsvpCardInfo
            info.cardStatus = info.UPDATED
            event = info.basicEventInfo
            event.summary = "Team sync"
            event.description = "hidden"
            event.startTime, event.endTime = 1704067200, 1704070800
            event.startTimezone = "Asia/Shanghai"
            event.meetingRooms.extend(["Room A", "Room A"])
            wire = card.SerializeToString()
            raw = self.frame([self.message("1", 18, wire), self.message("2", 18, b"\xff"),
                              self.message("3", 4, self.text("hello"))])
            rows = {m["id"]: m["text"] for m in self.normalized(raw)}
            expected = "[日程已更新] Team sync\n2024-01-01 08:00–09:00 Asia/Shanghai\nRoom A"
            self.assertEqual(rows, {"1": expected, "2": calendar_card.FALLBACK, "3": "hello"})
            client = mock.Mock()
            client.api.return_value = {"messages": {"42": {"type": 18, "content": wire, "id": "1"}}}
            client.is_thread_chat.return_value = False
            self.assertEqual(LarkClient.pull_history(client, "6001", [42])[0]["content"], expected)
            info.cardStatus = info.INVALID
            self.assertEqual(calendar_card._summary(card), "[日程卡片已失效] Team sync")
            card.ClearField("rsvpCardInfo")
            card.eventCard.CopyFrom(event)
            card.eventCard.isAllDay = True
            card.eventCard.endTime = 1704240000
            self.assertIn("2024-01-01 至 2024-01-02 全天", calendar_card._summary(card))

    def test_topic_card_read_uses_the_pinned_thread_and_card_decoders(self):
        L = self.full_lark
        thread = L.thread.PullThreadsByIDsResponse()
        thread.threads["7001"].channelId = "6001"
        thread.threads["7001"].rootMessageId = "8001"
        content = L.entities.CardContent()
        content.cardId = "example-card"
        wire = self.message("8002", 14, content.SerializeToString(), root="8001")
        thread.threadMessages["7001"].lastMessages.add().ParseFromString(wire.SerializeToString())
        response = L.entities.BatchPullUniversalCardsByBizResponse()
        card = response.bizResults["8002"].card
        card.bizId, card.hostCardId = "8002", "example-card"
        card.content.card = json.dumps({"body": {"elements": [{"tag": "plain_text", "content": "Example card"}]}})
        backend = RealBackend(ROOT, self.home.name, "test")
        backend._client = mock.Mock()
        backend._client.api.side_effect = [
            self.gateway.response_to_dict(type(value), value.SerializeToString()) for value in (thread, response)
        ]
        rows = backend.topic_cards("6001", "8001", "7001", "8003", wire.createTime + 1, 40)
        self.assertEqual([(r["id"], r["text"]) for r in rows], [("8002", "[卡片] 消息卡片\nExample card")])
        self.assertEqual(backend._client.api.call_count, 2)

    def test_chat_info_uses_the_pinned_chat_setting_presence(self):
        L = self.full_lark
        chat_fields = L.entities.Chat.DESCRIPTOR.fields_by_name
        setting_fields = chat_fields["userSetting"].message_type.fields_by_name
        self.assertEqual((chat_fields["isRemind"].number, chat_fields["userSetting"].number), (27, 29))
        self.assertEqual((setting_fields["isRemind"].number, setting_fields["isMuteAtAll"].number), (1, 8))
        for remind, expected in ((None, "unknown"), (False, "muted"), (True, "normal")):
            with self.subTest(remind=remind):
                response = L.chats.PullChatsByIdsResponse()
                response.chats["6001"].name = "项目群"
                response.chats["6001"].lastMessagePosition = 42
                if remind is not None:
                    response.chats["6001"].userSetting.isRemind = remind
                decoded = self.gateway.response_to_dict(type(response), response.SerializeToString())
                info = decoded["chats"]["6001"]
                self.assertEqual("isRemind" in info.get("userSetting", {}), remind is not None)
                backend = RealBackend(ROOT, self.home.name, "test")
                backend._client = mock.Mock()
                backend._client.get_chat_info.return_value = info
                self.assertEqual(backend.chat_info("6001"),
                                 {"name": "项目群", "last_position": 42, "mute": expected})
        response = L.chats.PullChatsByIdsResponse()
        response.chats["6001"].userSetting.isMuteAtAll = True
        info = self.gateway.response_to_dict(type(response), response.SerializeToString())["chats"]["6001"]
        self.assertEqual(mute_state(info), "unknown")

    def test_a_text_in_a_group_that_mentions_the_user(self):
        m = self.normalized(self.frame([self.message("9001", 4, self.text("周五开会"))], at_me=["9001"]))[0]
        self.assertEqual(m["id"], "9001")
        self.assertEqual(m["chat"], "6001")
        self.assertEqual(m["chat_kind"], "group")
        self.assertEqual(m["sender"], "7001")
        self.assertEqual(m["position"], 42)
        self.assertEqual(m["type"], "TEXT")
        self.assertEqual(m["text"], "周五开会")
        self.assertEqual(m["at"], 1793000000.0)
        self.assertTrue(m["at_me"])

    def test_a_direct_message(self):
        m = self.normalized(self.frame([self.message("9002", 4, self.text("在吗"), chat_type=1)]))[0]
        self.assertEqual(m["chat_kind"], "dm")
        self.assertFalse(m["at_me"])

    def test_reply_normalization_distinguishes_main_chat_quotes_from_topic_replies(self):
        for chat_type, position, thread_id, in_topic, topic_id in (
            (2, 42, "", False, "9000"),  # Regular group main stream.
            (2, 42, "9003", False, "9003"),  # The request's own ID is also used as a thread ID in the main stream.
            (2, -3, "", True, "9000"),  # Regular group topic reply.
            (2, 42, "9002", True, "9002"),  # A distinct thread ID is folded into the decoder's anchor.
            (3, 42, "", True, "9000"),  # Native topic group.
            (1, 42, "", False, ""),  # Direct chat main-stream quote.
            (1, -3, "", True, ""),  # Direct chat topic reply: in the topic, but no group topic routing.
        ):
            with self.subTest(chat_type=chat_type, position=position, thread_id=thread_id):
                reply = self.message("9003", 4, self.text("好"), chat_type=chat_type, root="9000")
                reply.position = position
                reply.parentId = "9001"
                if thread_id:
                    reply.threadId = thread_id
                m = self.normalized(self.frame([reply]))[0]
                self.assertIs(m["in_topic"], in_topic)
                self.assertEqual((m["root"], m["parent"], m["topic_id"]), ("9000", "9001", topic_id))

    def test_a_picture_has_its_key(self):
        content = self.P.ImageContent()
        content.imageV2.imageKey = "img_key"
        m = self.normalized(self.frame([self.message("9004", 5, content.SerializeToString())]))[0]
        self.assertEqual(m["type"], "IMAGE")
        self.assertEqual(m["media"], [{"kind": "image", "key": "img_key"}])

    def test_a_post_keeps_paragraph_children_and_inline_images_in_order(self):
        P = self.P
        content = P.PostContent()
        rich = content.richText
        rich.elementIds.extend(["10", "20", "30"])
        for key in ("31", "10", "21", "11", "30", "20"):
            rich.elements.dictionary[key].tag = 3 if key in ("10", "20", "30") else 1
        rich.elements.dictionary["10"].childIds.append("11")
        rich.elements.dictionary["20"].childIds.append("21")
        rich.elements.dictionary["30"].childIds.append("31")
        rich.elements.dictionary["11"].property = P.TextProperty(content="/agent\n").SerializeToString()
        rich.elements.dictionary["21"].tag = 2
        rich.elements.dictionary["21"].property = self.image(token="img_inline").SerializeToString()
        rich.elements.dictionary["31"].property = P.TextProperty(content="\ncheck this issue").SerializeToString()
        rich.imageIds.append("21")
        m = self.normalized(self.frame([self.message("9010", 2, content.SerializeToString())]))[0]
        self.assertEqual((m["text"], m["media"]),
                         ("[富文本] \n/agent\n[图片]\ncheck this issue", [{"kind": "image", "key": "img_inline"}]))

    def test_a_pasted_doc_link_keeps_its_title_and_address(self):
        # LarkAgentX's own text drops an A element whole; normalize rebuilds the text from the decoded rich text.
        P, url = self.P, "https://example.feishu.cn/docx/AbC123"
        words = P.TextProperty()
        words.content = "请看一下 "
        anchor = self.anchor()  # LarkAgentX's own schema for the A element
        anchor.href, anchor.content = url, "示例文档"
        anchor = anchor.SerializeToString()
        tc = P.TextContent()
        tc.text = "请看一下 "
        for key, tag, prop in (("1", 1, words.SerializeToString()), ("2", 6, anchor)):
            tc.richText.elementIds.append(key)
            element = tc.richText.elements.dictionary[key]
            element.tag, element.property = tag, prop
        m = self.normalized(self.frame([self.message("9005", 4, tc.SerializeToString())]))[0]
        self.assertEqual(m["text"], "请看一下 示例文档 " + url)
        self.assertEqual(m["markdown"], "请看一下 [示例文档](%s)" % url)

    def test_real_style_link_and_formatting_tag_descriptors(self):
        P = self.P
        content = P.TextContent()
        rich = content.richText
        rich.elementIds.extend(["bold", "space", "link"])
        rich.elements.dictionary["bold"].tag = 7
        rich.elements.dictionary["bold"].property = P.TextProperty(content="粗体").SerializeToString()
        rich.elements.dictionary["space"].tag = 1
        rich.elements.dictionary["space"].property = P.TextProperty(content=" ").SerializeToString()
        rich.elements.dictionary["link"].tag = 6
        rich.elements.dictionary["link"].property = self.anchor(
            href="https://example.com/docs", content="文档").SerializeToString()
        m = self.normalized(self.frame([self.message("9006", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["markdown"], "**粗体** [文档](https://example.com/docs)")
        tags = P.RichTextElement.DESCRIPTOR.enum_types_by_name["Tag"].values_by_name
        self.assertEqual({name: tags[name].number for name in ("B", "I", "U", "UL", "OL", "LI", "CODE", "CODE_BLOCK")},
                         {"B": 7, "I": 8, "U": 9, "UL": 26, "OL": 27, "LI": 28, "CODE": 30, "CODE_BLOCK": 31})
        self.assertEqual(P.TextProperty.DESCRIPTOR.fields_by_name["content"].number, 1)

    def test_emotions_survive_the_wire_and_shift_mentions(self):
        element = self.full_lark.entities.RichTextElement
        self.assertEqual(element.Tag.EMOTION, 10)
        self.assertEqual(element.EmotionProperty.DESCRIPTOR.fields_by_name["key"].number, 1)
        rich = self.P.RichText()
        rich.elementIds.extend(["face", "at", "bad"])
        for name, key in (("face", "THUMBSUP"), ("bad", "bad]\\n")):
            rich.elements.dictionary[name].tag = 10
            rich.elements.dictionary[name].property = element.EmotionProperty(key=key).SerializeToString()
        rich.elements.dictionary["at"].tag = 5
        rich.elements.dictionary["at"].property = self.P.AtProperty(userId="7001", content="@Example").SerializeToString()
        content = self.P.TextContent(richText=rich)
        m = self.normalized(self.frame([self.message("9070", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["text"], "[表情:THUMBSUP]@Example[表情]")
        self.assertIn("THUMBSUP", m["markdown"])
        at, = m["mentions"]
        self.assertEqual(m["text"][at["start"]:at["end"]], "@Example")

    def test_the_link_fields_real_py_reads_are_larkagentxs(self):
        # real.py reads an A element's href, content and textContent by number. LarkAgentX's proto.proto has no
        # AnchorProperty; its lark_all_pb2 has entities.RichTextElement.AnchorProperty. A pin bump that moves them
        # fails here.
        fields = {f.name: f.number for f in self.anchor.DESCRIPTOR.fields}
        self.assertEqual((fields["href"], fields["content"], fields["textContent"]), (1, 2, 3))

    def test_a_rich_text_self_mention_keeps_the_real_account_and_span(self):
        rich = self.P.RichText()
        rich.elementIds.extend(["1", "2", "3", "4", "5"])
        rich.elements.dictionary["1"].tag = 1
        rich.elements.dictionary["1"].property = self.P.TextProperty(content="请 ").SerializeToString()
        rich.elements.dictionary["2"].tag = 1
        rich.elements.dictionary["2"].property = self.P.TextProperty(content="@Example").SerializeToString()
        rich.elements.dictionary["3"].tag = 1
        rich.elements.dictionary["3"].property = self.P.TextProperty(content=" ").SerializeToString()
        rich.elements.dictionary["4"].tag = 5
        rich.elements.dictionary["4"].property = self.P.AtProperty(userId="7001", content="@Example").SerializeToString()
        rich.elements.dictionary["5"].tag = 1
        rich.elements.dictionary["5"].property = self.P.TextProperty(content=" 总结一下").SerializeToString()
        content = self.P.TextContent(richText=rich)
        m = self.normalized(self.frame([self.message("9005", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["text"], "请 @Example @Example 总结一下")
        self.assertEqual(m["mentions"], [{"id": "7001", "start": 11, "end": 19, "label": "@Example"}])
        self.assertEqual(m["text"][m["mentions"][0]["start"]:m["mentions"][0]["end"]], "@Example")

    def test_an_at_without_a_target_does_not_invoke_an_account(self):
        rich = self.P.RichText()
        rich.elementIds.append("1")
        rich.elements.dictionary["1"].tag = 5
        rich.elements.dictionary["1"].property = self.P.AtProperty(content="@Example").SerializeToString()
        content = self.P.TextContent(richText=rich)
        m = self.normalized(self.frame([self.message("9006", 4, content.SerializeToString())]))[0]
        self.assertEqual(m["mentions"], [])

    def test_owner_reactions_ask_pull_reactions_and_read_its_answer(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._auth = mock.Mock(user_id=7001)
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        answer = self.full_lark.reactions.PullReactionsResponse()
        mine = answer.messageReactions.add(messageId="9001")
        mine.reactions.add(type="OK", userIds=["7001", "7002"])
        mine.reactions.add(type="SMILE", userIds=["7002"])
        answer.messageReactions.add(messageId="9002").reactions.add(type="DONE", userIds=["7002"])
        # A cancelled reaction is listed in the user's status but no longer among the reaction's users.
        answer.selfReactionStatus.add(userId="7001", messageId="9002", reactionType="DONE", isCancelled=True)
        response = self.P.Packet()
        response.payload = answer.SerializeToString()
        sent = []
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
        self.assertEqual(backend.owner_reactions(["9001", "9002"]), {"9001": ["OK"], "9002": []})
        self.assertEqual(sent[0].cmd, 24)
        req = self.full_lark.reactions.PullReactionsRequest()
        req.ParseFromString(sent[0].payload)
        self.assertEqual((list(req.messageIds), req.fetchUsers), (["9001", "9002"], True))

    def test_an_explicit_mention_builds_an_at_element_and_notification_list(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
        response = self.P.Packet()
        response.payload = self.P.PutMessageResponse().SerializeToString()
        self.assertFalse(backend.send("6001", "@Example @Example hi", None,
                                      mentions=[{"id": "7001", "name": "Example"}]))
        req = self.P.PutMessageRequest()
        req.ParseFromString(sent[0].payload)
        from larkx.proto import lark_all_pb2 as L
        full = L.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual(full.atUserIdList, [7001])
        self.assertEqual(req.content.richText.innerText, "@Example @Example hi")
        self.assertEqual(len(req.content.richText.atIds), 2)
        for key in req.content.richText.elementIds:
            element = req.content.richText.elements.dictionary[key]
            if element.tag != 5:
                continue
            at = self.P.AtProperty()
            at.ParseFromString(element.property)
            self.assertEqual((at.userId, at.content), ("7001", "@Example"))
        self.assertEqual(req.content.richText.elements.dictionary[req.content.richText.elementIds[-1]].tag, 1)

    def test_an_unwritten_or_unknown_mention_never_posts(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock_client = unittest.mock.Mock()
        with self.assertRaises(SendPreparationError):
            backend.send("6001", "hello", None, mentions=[{"id": "7001", "name": "Example"}])
        with self.assertRaises(SendPreparationError):
            backend.send("6001", "@Example hi", None, mentions=[{"id": "ou_not_numeric", "name": "Example"}])
        mock_client.send_msg.assert_not_called()
        mock_client._gateway_post.assert_not_called()

    def test_bold_link_packet_does_not_notify_label(self):
        from larkx.proto import ids
        from larkx_persona.real import _populate_rich_text

        req = self.full_lark.messages.PutMessageRequest(type=2)
        blocks, inner, _, _ = parse_markdown_rich_text("**[@Alice](https://example.com)**")
        _populate_rich_text(req, blocks, inner, self.full_lark, self.P, ids, as_post=True)
        rich = req.content.richText
        anchor, = rich.anchorIds
        self.assertEqual(rich.elements.dictionary[anchor].style["fontWeight"], "bold")
        self.assertFalse(req.atUserIdList)

    def test_populate_rich_text_round_trips_banner_and_markdown(self):
        from larkx.proto import ids
        from larkx_persona.real import _populate_rich_text

        request = self.full_lark.messages.PutMessageRequest
        req = request(type=2)
        blocks = [("banner_img", "sample-image", 640, 320), ("markdown", "**Summary**")]
        _populate_rich_text(req, blocks, "Summary", self.full_lark, self.P, ids, as_post=True)

        rich = request.FromString(req.SerializeToString()).content.richText
        self.assertEqual(rich.innerText, "Summary")
        paragraph_id, markdown_id = rich.elementIds
        image_id, = rich.imageIds
        self.assertEqual(list(rich.markdownIds), [markdown_id])
        elements = rich.elements.dictionary
        self.assertEqual(set(elements), {paragraph_id, image_id, markdown_id})
        self.assertEqual(elements[paragraph_id].tag, 3)
        self.assertEqual(list(elements[paragraph_id].childIds), [image_id])
        self.assertEqual(elements[image_id].tag, 2)
        image = self.image.FromString(elements[image_id].property)
        self.assertEqual((image.token, image.originKey), ("sample-image", "sample-image"))
        self.assertEqual((image.width, image.height), (640, 320))
        self.assertEqual((image.originWidth, image.originHeight), (640, 320))
        self.assertTrue(image.imgCanPreview)
        self.assertEqual(elements[markdown_id].tag, 49)
        markdown = self.full_lark.entities.RichTextElement.MarkdownProperty.FromString(elements[markdown_id].property)
        self.assertEqual(markdown.content, "**Summary**")

    def test_markdown_and_mentions_build_post_rich_text_and_fallback_on_reject(self):
        from larkx_persona.real import RealBackend
        rte_desc = self.full_lark.entities.RichTextElement
        tags = rte_desc.Tag.DESCRIPTOR.values_by_name
        self.assertEqual(tags["MARKDOWN"].number, 49)
        self.assertEqual(rte_desc.MarkdownProperty.DESCRIPTOR.fields_by_name["content"].number, 1)
        self.assertEqual(self.full_lark.entities.RichText.DESCRIPTOR.fields_by_name["markdownIds"].number, 15)

        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "m_rich"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt.SerializeToString()

        # Pure Markdown without @mentions goes in a single native MARKDOWN(49) POST(type=2) element.
        pure_md = "# Heading\n\n`snake_case` **bold** ~~old~~\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n\n```python\nprint(1)\n```"
        self.assertEqual(backend.send("6001", pure_md, None), "m_rich")
        pure_req = self.full_lark.messages.PutMessageRequest()
        pure_req.ParseFromString(sent[0].payload)
        self.assertEqual(pure_req.type, 2)
        self.assertEqual(pure_req.content.title, "")
        self.assertTrue(pure_req.content.HasField("title"))
        pure_rich = pure_req.content.richText
        self.assertEqual(pure_rich.version, 1)
        self.assertEqual([pure_rich.elements.dictionary[eid].tag for eid in pure_rich.elementIds], [49])
        self.assertEqual(list(pure_rich.markdownIds), list(pure_rich.elementIds))
        md_prop = rte_desc.MarkdownProperty()
        md_prop.ParseFromString(pure_rich.elements.dictionary[pure_rich.elementIds[0]].property)
        self.assertEqual(md_prop.content, pure_md)

        # Markdown with explicit @mentions mixes MARKDOWN(49) for non-mention blocks with P(3)+AT(5) on mention lines.
        sent.clear()
        mixed = "\n".join([
            "## Summary",
            "@Example **重要** `cmd` [文档](https://example.com/a)",
            "- @Example follow up",
            "```python",
            'print("@Example")',
            "```",
            "| Owner | Task |",
            "| --- | --- |",
            "| @Example | ship |",
        ])
        self.assertEqual(backend.send("6001", mixed, None, mentions=[{"id": "7001", "name": "Example"}]), "m_rich")
        full = self.full_lark.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual(full.type, 2)
        self.assertEqual(full.content.title, "")
        self.assertEqual(list(full.atUserIdList), [7001])
        rich = full.content.richText
        for eid, el in rich.elements.dictionary.items():
            self.assertTrue(el.HasField("property"), f"element {eid} (tag={el.tag}) missing property field")
        top_tags = [rich.elements.dictionary[eid].tag for eid in rich.elementIds]
        # ## Summary stays MARKDOWN(49), then two mention lines become P(3), closed fence stays MARKDOWN(49),
        # and the mention-bearing table emits P(3) header + P(3) row.
        self.assertEqual(top_tags, [49, 3, 3, 49, 3, 3])
        self.assertEqual(len(rich.markdownIds), 2)
        self.assertEqual(len(rich.atIds), 3)
        self.assertEqual(len(rich.anchorIds), 1)
        p_el = rich.elements.dictionary[rich.elementIds[1]]
        child_tags = [rich.elements.dictionary[cid].tag for cid in p_el.childIds]
        self.assertEqual(child_tags, [5, 1, 1, 1, 1, 1, 6, 1])
        self.assertEqual(dict(rich.elements.dictionary[p_el.childIds[2]].style), {"fontWeight": "bold"})
        self.assertEqual(dict(rich.elements.dictionary[p_el.childIds[4]].style), {"backgroundColor": "#eff0f1", "color": "#1f2329"})
        fenced_prop = rte_desc.MarkdownProperty()
        fenced_prop.ParseFromString(rich.elements.dictionary[rich.elementIds[3]].property)
        self.assertIn('print("@Example")', fenced_prop.content)

        # Explicit gateway rejection (non-zero Packet.status, negative msg_id, or 4xx) falls back to inline TEXT(4),
        # and if still rejected, to plain TEXT(4) preserving @mentions.
        sent.clear()
        err_pkt = self.P.Packet(status=500)
        neg_resp = self.P.PutMessageResponse()
        neg_resp.message.id = "-1"
        neg_pkt = self.P.Packet(status=0, payload=neg_resp.SerializeToString())
        responses = iter([err_pkt.SerializeToString(), neg_pkt.SerializeToString(), ok_pkt.SerializeToString()])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(responses)
        self.assertEqual(backend.send("6001", "@Example **重要** ~~x~~", None, mentions=[{"id": "7001", "name": "Example"}]), "m_rich")
        self.assertEqual(len(sent), 3)
        inline_fb = self.full_lark.messages.PutMessageRequest()
        inline_fb.ParseFromString(sent[1].payload)
        self.assertEqual(inline_fb.type, 4)
        self.assertEqual([inline_fb.content.richText.elements.dictionary[e].tag for e in inline_fb.content.richText.elementIds], [5, 1, 1, 1, 1])
        self.assertEqual(dict(inline_fb.content.richText.elements.dictionary[inline_fb.content.richText.elementIds[2]].style), {"fontWeight": "bold"})
        self.assertEqual(dict(inline_fb.content.richText.elements.dictionary[inline_fb.content.richText.elementIds[4]].style), {"textDecoration": "lineThrough"})
        plain_fb = self.full_lark.messages.PutMessageRequest()
        plain_fb.ParseFromString(sent[2].payload)
        self.assertEqual(plain_fb.type, 4)
        self.assertEqual([plain_fb.content.richText.elements.dictionary[e].tag for e in plain_fb.content.richText.elementIds], [5, 1])
        self.assertEqual(list(plain_fb.atUserIdList), [7001])

        # HTTP 5xx responses may already have delivered the message: never retry with new cids.
        class HttpErr(Exception):
            def __init__(self, code):
                self.response = mock.Mock(status_code=code, content=b"")

        for code in (500, 502, 503, 504):
            sent.clear()
            def fail_5xx(packet, status=code):
                sent.append(packet)
                raise HttpErr(status)
            backend._client._gateway_post = fail_5xx
            self.assertIsNone(backend.send("6001", "**uncertain**", None))
            self.assertEqual(len(sent), 1)

        # HTTP 400 is an explicit rejection before delivery and does fall back.
        sent.clear()
        calls = iter([HttpErr(400), ok_pkt.SerializeToString()])
        def fail_400_then_ok(packet):
            sent.append(packet)
            nxt = next(calls)
            if isinstance(nxt, Exception):
                raise nxt
            return nxt
        backend._client._gateway_post = fail_400_then_ok
        self.assertEqual(backend.send("6001", "**bold**", None), "m_rich")
        self.assertEqual(len(sent), 2)

    def test_markdown_post_roundtrip_decodes_tag49_and_blocks_agent_loop(self):
        from larkx_persona.connector import AGENT_SUFFIX, Connector
        from larkx_persona.real import RealBackend
        from larkx_persona.store import Store
        backend = RealBackend(ROOT, self.home.name, "feishu")
        connector = Connector(backend, mock.Mock(spec=Store), None)
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        sent = []
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "m_rt"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt.SerializeToString()

        pure_reply = "## Done\n- checked `snake_case`\n\n" + AGENT_SUFFIX
        mixed_reply = "## Update\n@Example please review [PR](https://example.com/1)\n\n" + AGENT_SUFFIX
        mixed_blanks = "## Header\n\n@Example line 1\n\n@Example line 2\n\n" + AGENT_SUFFIX
        cases = [
            (pure_reply, (), "pure"),
            (mixed_reply, ({"id": "7001", "name": "Example"},), "mixed"),
            (mixed_blanks, ({"id": "7001", "name": "Example"},), "mixed_blanks"),
        ]
        for body, mentions, label in cases:
            with self.subTest(case=label):
                sent.clear()
                self.assertEqual(backend.send("6001", body, None, mentions=mentions), "m_rt")
                req = self.full_lark.messages.PutMessageRequest()
                req.ParseFromString(sent[0].payload)
                self.assertEqual(req.type, 2)
                pc = self.full_lark.entities.PostContent(title=req.content.title, richText=req.content.richText)
                if label == "mixed_blanks":
                    rich = req.content.richText
                    markdown = self.full_lark.entities.RichTextElement.MarkdownProperty
                    parts = [markdown.FromString(rich.elements.dictionary[key].property).content
                             for key in rich.markdownIds]
                    self.assertEqual(parts, ["## Header\n", "\n" + AGENT_SUFFIX])
                raw = self.frame([self.message("9099", 2, pc.SerializeToString())])
                m = self.normalized(raw)[0]
                self.assertTrue(m["text"].rstrip().endswith(AGENT_SUFFIX), f"missing suffix in {m['text']!r}")
                self.assertNotIn("\n\n\n", m["markdown"])
                self.assertIsNone(connector._agent_request(m, "7001"))
                expected_spans = body.count("@Example") if mentions else 0
                self.assertEqual(len(m["mentions"]), expected_spans)
                for sp in m["mentions"]:
                    self.assertEqual(m["text"][sp["start"]:sp["end"]], "@Example")
        connector.store.claimed.assert_not_called()

    def test_plain_override_preserves_literal_markdown(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        backend._client.send_msg.return_value = "sent"
        self.assertEqual(backend.send("6001", "**literal**", "9001", plain=True), "sent")
        backend._client.send_msg.assert_called_once_with("**literal**", "6001", root_id="9001")

    def test_no_mentions_keeps_the_original_send_path(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock_client = unittest.mock.Mock()
        mock_client.is_thread_chat.return_value = False
        mock_client.send_msg.return_value = "m1"
        self.assertEqual(backend.send("6001", "@Example hi", None), "m1")
        mock_client.send_msg.assert_called_once_with("@Example hi", "6001", root_id=None)
        mock_client.send_msg.reset_mock()
        mock_client.send_msg.return_value = "m2"
        self.assertEqual(backend.send("6001", "thread reply", "9001", reply_in_thread=True), "m2")
        mock_client.send_msg.assert_called_once_with("thread reply", "6001", root_id="9001")
        mock_client.send_msg.return_value = "-1"
        with self.assertRaises(SendRejectedError):
            backend.send("6001", "rejected plain", None)
        for method in ("create_chat", "search", "history", "chat_info", "user_name", "chat_members", "download"):
            self.assertTrue(callable(getattr(backend, method)), method)

    def test_topic_group_new_topic_sets_is_thread_group_topic_across_all_send_paths(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "9100"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString()).SerializeToString()

        # 1) Plain text (no @mentions, no Markdown) starting a new topic in a topic group must bypass send_msg
        #    and set PutMessageRequest.isThreadGroupTopic=True.
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: True
        backend._client.send_msg = mock.Mock(side_effect=AssertionError("send_msg must not be used for new topic in topic group"))
        sent = []
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt
        self.assertEqual(backend.send("6001", "plain topic body\nline 2", None), "9100")
        self.assertEqual(len(sent), 1)
        req = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertEqual((req.type, req.chatId, req.rootId, req.parentId), (4, "6001", "", ""))
        self.assertTrue(req.HasField("isThreadGroupTopic"))
        self.assertTrue(req.isThreadGroupTopic)
        self.assertFalse(req.HasField("isReplyInThread"))
        self.assertEqual(req.content.richText.innerText, "plain topic body\nline 2")

        # 2) Explicit @mention starting a new topic in a topic group sets isThreadGroupTopic=True and atUserIdList.
        sent.clear()
        self.assertEqual(
            backend.send("6001", "@Bot hello topic", None, mentions=[{"id": "7002", "name": "Bot"}]),
            "9100",
        )
        req = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertEqual((req.type, list(req.atUserIdList)), (4, [7002]))
        self.assertTrue(req.HasField("isThreadGroupTopic") and req.isThreadGroupTopic)
        self.assertFalse(req.HasField("isReplyInThread"))

        # 3) Markdown starting a new topic in a topic group sets isThreadGroupTopic=True on POST(2) and both fallbacks.
        sent.clear()
        rejected_pkt = self.P.Packet(status=1, payload=b"").SerializeToString()
        replies = iter([rejected_pkt, rejected_pkt, ok_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)
        self.assertEqual(backend.send("6001", "**bold** topic", None), "9100")
        self.assertEqual(len(sent), 3)
        self.assertEqual([L.messages.PutMessageRequest.FromString(p.payload).type for p in sent], [2, 4, 4])
        for pkt in sent:
            r = L.messages.PutMessageRequest.FromString(pkt.payload)
            self.assertTrue(r.HasField("isThreadGroupTopic") and r.isThreadGroupTopic)
            self.assertFalse(r.HasField("isReplyInThread"))
            self.assertEqual((r.rootId, r.parentId), ("", ""))

        # 4) Replying inside a topic group (root set) must NOT set isThreadGroupTopic or isReplyInThread.
        sent.clear()
        backend._client._gateway_post = lambda packet: sent.append(packet) or ok_pkt
        self.assertEqual(backend.send("6001", "**bold** reply", "9001", reply_in_thread=True), "9100")
        r = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertEqual((r.rootId, r.parentId), ("9001", "9001"))
        self.assertFalse(r.HasField("isThreadGroupTopic"))
        self.assertFalse(r.HasField("isReplyInThread"))

        # 5) Regular group (is_thread_chat=False) top-level rich message must NOT set isThreadGroupTopic.
        sent.clear()
        backend._client.is_thread_chat = lambda chat: False
        self.assertEqual(backend.send("6001", "@Bot regular", None, mentions=[{"id": "7002", "name": "Bot"}]), "9100")
        r = L.messages.PutMessageRequest.FromString(sent[0].payload)
        self.assertFalse(r.HasField("isThreadGroupTopic"))

    def test_preparation_and_gateway_timeouts_have_distinct_outcomes(self):
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        backend._client.is_thread_chat.side_effect = TimeoutError()
        with self.assertRaises(SendPreparationError):
            backend.send("6001", "plain", None)
        backend._client._gateway_post.assert_not_called()
        backend._client.send_msg.assert_not_called()
        backend._client.is_thread_chat.side_effect = None
        backend._client.is_thread_chat.return_value = False
        timeout = TimeoutError()
        timeout.response = mock.Mock(status_code=408, content=b"")
        backend._client._gateway_post.side_effect = timeout
        self.assertIsNone(backend.send("6001", "**message**", None))
        backend._client._gateway_post.assert_called_once()

    def test_explicit_gateway_rejection_raises_send_rejected_error_while_uncertain_stays_none(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L

        class HttpErr(Exception):
            def __init__(self, code, content=b""):
                self.response = mock.Mock(status_code=code, content=content)

        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False

        # 1) Packet.status != 0 with LarkError payload must NOT crash with DecodeError; raises SendRejectedError.
        lark_err = L.errors.LarkError(code=230001, type=1, message="topic flag required\nsecret-line")
        err_pkt = self.P.Packet(status=1, payload=lark_err.SerializeToString()).SerializeToString()
        backend._client._gateway_post = lambda packet: err_pkt
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "@Bot hi", None, mentions=[{"id": "7002", "name": "Bot"}])
        self.assertEqual(ctx.exception.code, 230001)
        self.assertEqual(ctx.exception.err_msg, "topic flag required secret-line")
        self.assertIn("code=230001", str(ctx.exception))
        self.assertNotIn("@Bot hi", str(ctx.exception))

        # 2) HTTP 400 with JSON error extracts code/msg and never leaks unrelated JSON fields.
        backend._client._gateway_post = mock.Mock(
            side_effect=HttpErr(400, b'{"code": 99991663, "msg": "no permission", "token": "super-secret"}')
        )
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "@Bot hi", None, mentions=[{"id": "7002", "name": "Bot"}])
        self.assertEqual(ctx.exception.code, 99991663)
        self.assertEqual(ctx.exception.err_msg, "no permission")
        self.assertNotIn("super-secret", str(ctx.exception))

        # 3) Negative message id with status=0 is an explicit refusal and never parses PutMessageResponse as LarkError.
        neg_resp = self.P.PutMessageResponse()
        neg_resp.message.id = "-1"
        neg_pkt = self.P.Packet(status=0, payload=neg_resp.SerializeToString()).SerializeToString()
        backend._client._gateway_post = lambda packet: neg_pkt
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "@Bot hi", None, mentions=[{"id": "7002", "name": "Bot"}])
        self.assertIsNone(ctx.exception.code)
        self.assertEqual(ctx.exception.err_msg, "")

        # 4) Markdown where all 3 attempts are explicitly rejected raises SendRejectedError.
        sent = []
        replies = iter([err_pkt, err_pkt, err_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send("6001", "**bold** body", None)
        self.assertEqual(len(sent), 3)
        self.assertEqual(ctx.exception.code, 230001)
        self.assertNotIn("bold", str(ctx.exception))

        # 5) Markdown where attempt 1 is rejected (400) and attempt 2 fails with 502 (uncertain) returns None
        #    without attempting fallback 3 or raising SendRejectedError.
        sent.clear()
        calls = iter([HttpErr(400, b'{"code": 4001, "msg": "bad"}'), HttpErr(502, b"")])
        def step_400_then_502(packet):
            sent.append(packet)
            raise next(calls)
        backend._client._gateway_post = step_400_then_502
        self.assertIsNone(backend.send("6001", "**bold**", None))
        self.assertEqual(len(sent), 2)

        # 6) Markdown where attempts 1 and 2 are rejected and attempt 3 returns empty msg_id (uncertain) returns None.
        sent.clear()
        empty_pkt = self.P.Packet(status=0, payload=self.P.PutMessageResponse().SerializeToString()).SerializeToString()
        replies = iter([err_pkt, err_pkt, empty_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)
        self.assertIsNone(backend.send("6001", "**bold**", None))
        self.assertEqual(len(sent), 3)

        # 7) Network/timeout exception propagates directly without fallback or SendRejectedError.
        sent.clear()
        def raise_timeout(packet):
            sent.append(packet)
            raise TimeoutError("gateway timed out")
        backend._client._gateway_post = raise_timeout
        with self.assertRaises(TimeoutError):
            backend.send("6001", "**bold**", None)
        self.assertEqual(len(sent), 1)

    def test_plain_ack_uses_exact_parent_and_native_topic_reply(self):
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = True
        response = self.P.PutMessageResponse()
        response.message.id = "9003"
        backend._client._gateway_post.return_value = self.P.Packet(
            payload=response.SerializeToString()).SerializeToString()

        self.assertEqual(backend.send("6001", "**收到**", "9001", plain_reply_to="9002"), "9003")
        backend._client.send_msg.assert_not_called()
        packet = backend._client._gateway_post.call_args.args[0]
        request = self.P.PutMessageRequest.FromString(packet.payload)
        self.assertEqual((request.type, request.rootId, request.parentId), (4, "9001", "9002"))
        self.assertFalse(request.HasField("isReplyInThread"))
        self.assertEqual(request.content.richText.innerText, "**收到**")
        self.assertEqual(list(request.content.richText.atIds), [])

    def test_reply_in_thread_false_without_mentions_sends_quoted_reply_in_main_chat(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.send_msg = mock.Mock(side_effect=AssertionError("send_msg must not be used for quote-only replies"))
        backend._client.is_thread_chat = mock.Mock(side_effect=AssertionError("is_thread_chat is unnecessary when reply_in_thread is False"))
        sent = []
        resp = self.P.PutMessageResponse()
        resp.message.id = "9002"
        response = self.P.Packet(payload=resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()

        self.assertEqual(backend.send("6001", "quoted answer", "9001", reply_in_thread=False), "9002")
        self.assertEqual(len(sent), 1)
        self.assertEqual(sent[0].cmd, 5)
        req = self.P.PutMessageRequest()
        req.ParseFromString(sent[0].payload)
        full = L.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual((req.type, req.chatId, req.rootId, req.parentId), (4, "6001", "9001", "9001"))
        self.assertFalse(req.isReplyInThread)
        self.assertFalse(req.HasField("isReplyInThread"))
        self.assertFalse(full.isReplyInThread)
        self.assertFalse(full.HasField("isReplyInThread"))
        self.assertEqual(list(full.atUserIdList), [])
        self.assertEqual(list(req.content.richText.atIds), [])
        self.assertEqual(req.content.richText.innerText, "quoted answer")
        self.assertEqual(len(req.content.richText.elementIds), 1)
        el = req.content.richText.elements.dictionary[req.content.richText.elementIds[0]]
        self.assertEqual(el.tag, 1)
        tp = self.P.TextProperty()
        tp.ParseFromString(el.property)
        self.assertEqual(tp.content, "quoted answer")

    def test_reply_in_thread_false_with_mentions_omits_thread_flag_and_keeps_mentions(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = mock.Mock(side_effect=AssertionError("is_thread_chat is unnecessary when reply_in_thread is False"))
        sent = []
        resp = self.P.PutMessageResponse()
        resp.message.id = "9003"
        response = self.P.Packet(payload=resp.SerializeToString())
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()

        msg_id = backend.send(
            "6001", "@Example quoted answer", "9001",
            mentions=[{"id": "7001", "name": "Example"}], reply_in_thread=False,
        )
        self.assertEqual(msg_id, "9003")
        full = L.messages.PutMessageRequest()
        full.ParseFromString(sent[0].payload)
        self.assertEqual((full.chatId, full.rootId, full.parentId), ("6001", "9001", "9001"))
        self.assertFalse(full.isReplyInThread)
        self.assertFalse(full.HasField("isReplyInThread"))
        self.assertEqual(list(full.atUserIdList), [7001])
        self.assertEqual(len(full.content.richText.atIds), 1)
        self.assertEqual(full.content.richText.innerText, "@Example quoted answer")

    def test_reply_in_thread_true_with_mentions_respects_regular_and_topic_chats(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        for is_topic_chat, expect_thread in ((False, True), (True, False)):
            with self.subTest(is_topic_chat=is_topic_chat):
                backend = RealBackend(ROOT, self.home.name, "feishu")
                backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
                backend._client.is_thread_chat = lambda chat, flag=is_topic_chat: flag
                sent = []
                resp = self.P.PutMessageResponse()
                resp.message.id = "9004"
                response = self.P.Packet(payload=resp.SerializeToString())
                backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
                msg_id = backend.send(
                    "6001", "@Example in thread", "9001",
                    mentions=[{"id": "7001", "name": "Example"}], reply_in_thread=True,
                )
                self.assertEqual(msg_id, "9004")
                full = L.messages.PutMessageRequest()
                full.ParseFromString(sent[0].payload)
                self.assertEqual((full.rootId, full.parentId), ("9001", "9001"))
                self.assertIs(full.isReplyInThread, expect_thread)
                self.assertIs(full.HasField("isReplyInThread"), expect_thread)

    def test_reply_in_thread_false_with_markdown_and_plain_fallback_omits_thread_flag(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import lark_all_pb2 as L
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.send_msg = mock.Mock(side_effect=AssertionError("send_msg must not be used when reply_in_thread is False"))
        backend._client.is_thread_chat = mock.Mock(side_effect=AssertionError("is_thread_chat is unnecessary when reply_in_thread is False"))
        sent = []
        rejected_pkt = self.P.Packet(status=1, payload=b"").SerializeToString()
        ok_resp = self.P.PutMessageResponse()
        ok_resp.message.id = "9005"
        ok_pkt = self.P.Packet(status=0, payload=ok_resp.SerializeToString()).SerializeToString()
        # Reject POST MARKDOWN(49) and inline TEXT(4) fallback so the final plain fallback runs too.
        replies = iter([rejected_pkt, rejected_pkt, ok_pkt])
        backend._client._gateway_post = lambda packet: sent.append(packet) or next(replies)

        self.assertEqual(backend.send("6001", "**bold** answer", "9001", reply_in_thread=False), "9005")
        self.assertEqual(len(sent), 3)
        for pkt in sent:
            full = L.messages.PutMessageRequest()
            full.ParseFromString(pkt.payload)
            self.assertEqual((full.chatId, full.rootId, full.parentId), ("6001", "9001", "9001"))
            self.assertFalse(full.isReplyInThread)
            self.assertFalse(full.HasField("isReplyInThread"))
        first = L.messages.PutMessageRequest()
        first.ParseFromString(sent[0].payload)
        self.assertEqual(first.type, 2)
        last = L.messages.PutMessageRequest()
        last.ParseFromString(sent[-1].payload)
        self.assertEqual(last.type, 4)
        self.assertEqual(last.content.richText.innerText, "**bold** answer")

    def test_chat_members_parses_humans_bots_nicknames_and_pagination(self):
        from larkx_persona.real import RealBackend
        from larkx.proto import gateway
        cmd, req_cls, resp_cls = gateway.resolve_cmd("chats.PullChatChattersRequest")
        self.assertEqual(cmd, 44)
        self.assertIsNotNone(req_cls)
        self.assertIsNotNone(resp_cls)

        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock_client = unittest.mock.Mock()
        mock_client.api.side_effect = [
            {
                "chatters": {
                    "7001": {"id": "7001", "name": "Alice", "type": 1},
                    "7002": {"id": "7002", "name": "Bot One", "type": "BOT"},
                    "bad": {"id": "not-numeric", "name": "Ignored", "type": 1},
                },
                "groupNicknames": {"7001": "Alice (Group)"},
                "nextCursor": 100,
            },
            {
                "chatters": {
                    "7003": {"id": "7003", "enUsName": "Bot Two", "type": 1, "botConfig": {"appId": "cli_1"}},
                },
                "nextCursor": 0,
            },
        ]
        members = backend.chat_members("6001", limit=50)
        self.assertEqual(
            members,
            [
                {"id": "7001", "name": "Alice (Group)", "real_name": "Alice", "kind": "user"},
                {"id": "7002", "name": "Bot One", "real_name": "Bot One", "kind": "bot"},
                {"id": "7003", "name": "Bot Two", "real_name": "Bot Two", "kind": "bot"},
            ],
        )
        self.assertEqual(mock_client.api.call_count, 2)
        self.assertEqual(mock_client.api.call_args_list[0].args[0], "chats.PullChatChattersRequest")
        self.assertEqual(mock_client.api.call_args_list[1].args[1]["cursor"], 100)

    def media_backend(self):
        from larkx.region import get_region
        from larkx_persona.real import RealBackend
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._auth = mock.Mock(region=get_region("feishu"), cookies={"session": "example"})
        return backend

    @staticmethod
    def answer(body, status=200):
        return mock.Mock(status_code=status, content=body)

    def test_a_picture_uploads_to_the_regions_file_host_as_the_web_client_does(self):
        from larkx.proto import lark_all_pb2 as L
        backend = self.media_backend()
        item = {"kind": "image", "name": "shot.png", "data": b"\x89PNG example", "mime": "image/png"}
        with mock.patch("requests.post", return_value=self.answer(L.pan.PutFileResponse(key="img_v3_example").SerializeToString())) as post:
            self.assertEqual(backend.upload(item), {"kind": "image", "key": "img_v3_example"})
        url = post.call_args.args[0]
        self.assertEqual(url, backend._auth.region.file_host + "/api/image")
        self.assertTrue(url.startswith("https://") and url.split("/")[2].endswith(".feishu.cn"))
        kwargs = post.call_args.kwargs
        self.assertEqual(kwargs["files"], {"image": ("shot.png", b"\x89PNG example", "image/png")})
        self.assertEqual(kwargs["cookies"], {"session": "example"})
        self.assertFalse(kwargs["allow_redirects"])
        self.assertEqual(kwargs["headers"]["origin"], backend._auth.region.web_origin)

    def test_a_file_uploads_in_parts_checked_by_crc32(self):
        import zlib
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona import real
        pan = L.pan
        backend = self.media_backend()
        data = b"0123456789"
        item = {"kind": "file", "name": "report.pdf", "data": data, "mime": "application/pdf"}
        parts = [data[0:4], data[4:8], data[8:10]]
        answers = [self.answer(pan.CreateFileUploadResponse(uploadId="file_v3_example").SerializeToString())]
        answers += [self.answer(pan.UploadFilePartResponse(partId=i, crc32=zlib.crc32(p)).SerializeToString()) for i, p in enumerate(parts, 1)]
        answers.append(self.answer(pan.CompleteFileUploadResponse(code=0).SerializeToString()))
        with mock.patch.object(real, "UPLOAD_PART", 4), mock.patch("requests.post", side_effect=answers) as post:
            self.assertEqual(backend.upload(item), {"kind": "file", "key": "file_v3_example", "name": "report.pdf",
                                                    "size": 10, "mime": "application/pdf"})
        calls = post.call_args_list
        host = backend._auth.region.file_host
        self.assertEqual([c.args[0] for c in calls], [host + "/upload/create"] + [host + "/upload/part"] * 3 + [host + "/upload/complete"])
        created = pan.CreateFileUploadRequest.FromString(calls[0].kwargs["data"])
        self.assertEqual((created.fileType, created.fileName, created.fileSize), (1, "report.pdf", 10))
        for i, (c, p) in enumerate(zip(calls[1:4], parts), 1):
            self.assertEqual(c.kwargs["params"], {"upload_id": "file_v3_example", "part_id": i})
            self.assertEqual(c.kwargs["data"], p)
            self.assertEqual(c.kwargs["headers"]["content-type"], "application/octet-stream")
        complete = pan.CompleteFileUploadRequest.FromString(calls[4].kwargs["data"])
        self.assertEqual((complete.uploadId, complete.fileName, complete.mime), ("file_v3_example", "report.pdf", "application/pdf"))
        self.assertEqual(dict(complete.partToCrc32), {i: zlib.crc32(p) for i, p in enumerate(parts, 1)})

    def test_an_upload_that_fails_says_where_without_content_or_address(self):
        import requests
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona.real import UploadError
        pan = L.pan
        backend = self.media_backend()
        image = {"kind": "image", "name": "a.png", "data": b"png", "mime": "image/png"}
        file = {"kind": "file", "name": "a.txt", "data": b"abc", "mime": "text/plain"}
        created = self.answer(pan.CreateFileUploadResponse(uploadId="file_v3_example").SerializeToString())
        cases = [
            (image, [self.answer(b"", 500)], "上传图片失败：HTTP 500"),
            (image, [requests.ConnectionError("https://secret.example/")], "上传图片失败：ConnectionError"),
            (image, [self.answer(pan.PutFileResponse().SerializeToString())], "没有返回图片 key"),
            (image, [self.answer(b"\xff\xff\xff")], "看不懂"),
            (file, [self.answer(pan.CreateFileUploadResponse(uploadId="../x").SerializeToString())], "没有返回 uploadId"),
            (file, [created, self.answer(pan.UploadFilePartResponse(partId=1, crc32=1).SerializeToString())], "校验和不一致"),
            (file, [created, self.answer(b"", 302)], "上传第 1 块失败：HTTP 302"),
        ]
        for item, answers, words in cases:
            with self.subTest(words=words), mock.patch("requests.post", side_effect=answers):
                with self.assertRaises(UploadError) as e:
                    backend.upload(item)
                self.assertIn(words, str(e.exception))
                self.assertNotIn("secret.example", str(e.exception))
        import zlib
        bad_finish = [created, self.answer(pan.UploadFilePartResponse(partId=1, crc32=zlib.crc32(b"abc")).SerializeToString()),
                      self.answer(pan.CompleteFileUploadResponse(code=1).SerializeToString())]
        with mock.patch("requests.post", side_effect=bad_finish), self.assertRaises(UploadError) as e:
            backend.upload(file)
        self.assertIn("完成上传失败：code=1", str(e.exception))

    def sent_media(self, uploaded, root=None, thread_chat=False, message_id="m_media"):
        from larkx.proto import lark_all_pb2 as L
        backend = self.media_backend()
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: thread_chat
        sent = []
        response = self.P.Packet()
        reply = self.P.PutMessageResponse()
        reply.message.id = message_id
        response.payload = reply.SerializeToString()
        backend._client._gateway_post = lambda packet: sent.append(packet) or response.SerializeToString()
        result = backend.send_media("6001", uploaded, root)
        self.assertEqual(sent[0].cmd, 5)
        return result, L.messages.PutMessageRequest.FromString(sent[0].payload)

    def test_rendered_post_and_image_use_native_message_packets(self):
        from larkx.proto import lark_all_pb2 as L
        backend = self.media_backend()
        reply = self.P.PutMessageResponse()
        reply.message.id = "confirmed"
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = False
        gateway = backend._client._gateway_post
        gateway.return_value = self.P.Packet(payload=reply.SerializeToString()).SerializeToString()
        post = {"title": "Report", "content": [
            [{"tag": "text", "text": "First", "style": ["bold"]}],
            [{"tag": "a", "text": "More", "href": "https://example.org"}],
        ]}
        self.assertEqual(backend.send_post("6001", post, "root"), "confirmed")
        req = L.messages.PutMessageRequest.FromString(gateway.call_args.args[0].payload)
        self.assertEqual((req.type, req.content.title, req.rootId, req.isReplyInThread), (2, "Report", "root", True))
        rich = req.content.richText
        self.assertEqual(rich.innerText, "First\nMore")
        elements = rich.elements.dictionary
        first, second = [elements[key] for key in rich.elementIds]
        self.assertEqual(elements[first.childIds[0]].style["fontWeight"], "bold")
        anchor = L.entities.RichTextElement.AnchorProperty.FromString(elements[second.childIds[0]].property)
        self.assertEqual(anchor.href, "https://example.org")
        with mock.patch.object(backend, "upload", return_value={"kind": "image", "key": "picture"}):
            self.assertEqual(backend.send_image("6001", {"kind": "image"}, "root", False), "confirmed")
        req = L.messages.PutMessageRequest.FromString(gateway.call_args.args[0].payload)
        self.assertEqual((req.type, req.content.imageKey, req.parentId, req.isReplyInThread), (5, "picture", "root", False))
        post["content"][1][0]["href"] = "file:///invalid"
        with self.assertRaises(SendPreparationError):
            backend.send_post("6001", post, "root")
        post["content"][1][0]["href"] = 1
        with self.assertRaises(SendPreparationError):
            backend.send_post("6001", post, "root")
        with mock.patch.object(backend, "upload", side_effect=TimeoutError), self.assertRaises(SendPreparationError):
            backend.send_image("6001", {"kind": "image"}, "root")
        self.assertEqual(gateway.call_count, 2)

    def test_post_echo_texts_match_decoded_send_post_wire_output(self):
        from larkx.proto import lark_all_pb2 as L
        from larkx_persona.connector import _post_echo_texts
        from larkx_persona.real import _linked

        backend = self.media_backend()
        reply = self.P.PutMessageResponse()
        reply.message.id = "confirmed"
        backend._client = mock.Mock()
        backend._client.is_thread_chat.return_value = False
        gateway = backend._client._gateway_post
        gateway.return_value = self.P.Packet(payload=reply.SerializeToString()).SerializeToString()

        posts = [
            {
                "title": "Forecast",
                "content": [
                    [{"tag": "text", "text": "/weather"}, {"tag": "a", "text": "details", "href": "https://example.com"},
                     {"tag": "text", "text": "now"}],
                    [{"tag": "badge", "text": "Base", "tone": "green"}, {"tag": "text", "text": " 80%", "style": ["bold"]}],
                    {"tag": "quote", "content": [{"tag": "text", "text": "quoted"}]},
                    {"tag": "markdown", "text": "**bold**"},
                    [{"tag": "text", "text": "after-md"}],
                ],
            },
            {
                "title": "",
                "content": [
                    [{"tag": "text", "text": "line1"}],
                    [{"tag": "text", "text": "line2"}],
                ],
            },
        ]
        for post in posts:
            with self.subTest(title=post["title"]):
                self.assertEqual(backend.send_post("6001", post, "root"), "confirmed")
                req = L.messages.PutMessageRequest.FromString(gateway.call_args.args[0].payload)
                rich = req.content.richText
                rich_dict = {
                    "elementIds": list(rich.elementIds),
                    "elements": {
                        "dictionary": {
                            eid: {"tag": el.tag, "property": el.property, "childIds": list(el.childIds)}
                            for eid, el in rich.elements.dictionary.items()
                        }
                    },
                }
                decoded, _ = _linked(rich_dict, always=True)
                candidates = _post_echo_texts(post)
                self.assertIn(decoded.rstrip(), candidates)
                self.assertIn(("[富文本] %s\n%s" % (post["title"], decoded)).rstrip(), candidates)

    def test_a_picture_message_carries_its_key_as_image_key_and_crypto_token(self):
        result, req = self.sent_media({"kind": "image", "key": "img_v3_example"})
        self.assertEqual(result, "m_media")
        self.assertEqual((req.type, req.chatId, req.content.imageKey, req.content.cryptoToken), (5, "6001", "img_v3_example", "img_v3_example"))
        self.assertTrue(req.isNotified)
        self.assertFalse(req.rootId or req.isReplyInThread)

    def test_a_file_message_carries_its_key_name_size_and_type(self):
        result, req = self.sent_media({"kind": "file", "key": "file_v3_example", "name": "report.pdf", "size": 10, "mime": "application/pdf"})
        self.assertEqual(result, "m_media")
        content = req.content
        self.assertEqual((req.type, content.fileKey, content.fileName, content.fileSize, content.fileMime),
                         (3, "file_v3_example", "report.pdf", 10, "application/pdf"))
        _, req = self.sent_media({"kind": "file", "key": "file_v3_example", "name": "blob", "size": 1, "mime": ""})
        self.assertFalse(req.content.HasField("fileMime"))

    def test_media_goes_into_a_topic_and_a_refused_one_is_not_sent(self):
        _, req = self.sent_media({"kind": "image", "key": "img_v3_example"}, root="m_root")
        self.assertEqual((req.rootId, req.parentId, req.isReplyInThread), ("m_root", "m_root", True))
        self.assertFalse(req.HasField("isThreadGroupTopic"))
        _, req = self.sent_media({"kind": "image", "key": "img_v3_example"}, root="m_root", thread_chat=True)
        self.assertEqual((req.rootId, req.isReplyInThread), ("m_root", False))
        self.assertFalse(req.HasField("isThreadGroupTopic"))
        # Starting a new topic in a topic group with a picture or file sets isThreadGroupTopic=True.
        for item in (
            {"kind": "image", "key": "img_v3_example"},
            {"kind": "file", "key": "file_v3_example", "name": "report.pdf", "size": 10, "mime": "application/pdf"},
        ):
            with self.subTest(kind=item["kind"]):
                _, req = self.sent_media(item, root=None, thread_chat=True)
                self.assertTrue(req.HasField("isThreadGroupTopic") and req.isThreadGroupTopic)
                self.assertFalse(req.HasField("isReplyInThread"))
                self.assertEqual((req.rootId, req.parentId), ("", ""))
        # Regular chat without root leaves isThreadGroupTopic unset.
        _, req = self.sent_media({"kind": "image", "key": "img_v3_example"}, root=None, thread_chat=False)
        self.assertFalse(req.HasField("isThreadGroupTopic"))
        # Negative message id is an explicit rejection; empty id with status=0 stays uncertain (None).
        with self.assertRaises(SendRejectedError):
            self.sent_media({"kind": "image", "key": "img_v3_example"}, message_id="-1")
        result, _ = self.sent_media({"kind": "image", "key": "img_v3_example"}, message_id="")
        self.assertIsNone(result)

        # Non-zero Packet.status and HTTP 4xx raise SendRejectedError; HTTP 5xx stays uncertain (None).
        from larkx.proto import lark_all_pb2 as L
        class HttpErr(Exception):
            def __init__(self, code, content=b""):
                self.response = mock.Mock(status_code=code, content=content)

        backend = self.media_backend()
        backend._client = self.larkx.LarkClient.__new__(self.larkx.LarkClient)
        backend._client.is_thread_chat = lambda chat: False
        err_pkt = self.P.Packet(
            status=1,
            payload=L.errors.LarkError(code=230002, message="media refused").SerializeToString(),
        ).SerializeToString()
        backend._client._gateway_post = lambda packet: err_pkt
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send_media("6001", {"kind": "image", "key": "img_v3_example"}, None)
        self.assertEqual((ctx.exception.code, ctx.exception.err_msg), (230002, "media refused"))
        backend._client._gateway_post = mock.Mock(side_effect=HttpErr(403, b'{"code": 4031, "msg": "forbidden"}'))
        with self.assertRaises(SendRejectedError) as ctx:
            backend.send_media("6001", {"kind": "image", "key": "img_v3_example"}, None)
        self.assertEqual((ctx.exception.code, ctx.exception.err_msg), (4031, "forbidden"))
        backend._client._gateway_post = mock.Mock(side_effect=HttpErr(502, b""))
        self.assertIsNone(backend.send_media("6001", {"kind": "image", "key": "img_v3_example"}, None))

    def test_credentials_go_through_the_hub_and_never_a_file(self):
        from larkx_persona.real import RealBackend
        saved = []
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._lark = self.larkx
        backend.on_credentials(saved.append)
        creds = {"region": "feishu", "cookies": {"session": "s"}, "device_id": "d", "app_key": "a", "user_id": "u", "csrf_token": "c", "web_app_id": "w"}
        backend._auth = backend._hub_auth(creds)
        self.assertEqual(backend._auth.cookies, {"session": "s"})
        self.assertEqual(backend._auth.user_id, "u")
        backend._auth.save()
        self.assertEqual(saved[0]["cookies"], {"session": "s"})
        self.assertEqual(saved[0]["user_id"], "u")
        self.assertFalse(os.path.exists(os.path.join(self.home.name, "credentials.json")))

    def test_v050_v060_gateway_payloads_strict_protobuf_roundtrip(self):
        """Every gateway request added in 0.5.0–0.6.0 parses with ignore_unknown_fields=False against pinned lark_all_pb2."""
        from google.protobuf import json_format
        from larkx.proto import gateway, lark_all_pb2 as L
        from larkx_persona import feed

        payloads = [
            ("feed.PullFeedCardsRequest", {"type": 1, "pullType": 1, "count": 100, "withMessageEntity": True}),
            ("feed.PullFeedCardsRequest", {"type": 1, "pullType": 2, "count": 50, "parentCardId": 77, "withMessageEntity": True}),
            ("feed.PullFeedCardsByIdsRequest", {"cardIds": ["100", "200"]}),
            ("chats.PullChatsByIdsRequest", {"chatIds": ["100"]}),
            ("messages.PullMessagesByPositionsRequest", {"chatId": "100", "positions": [1, 2, 3]}),
            ("usearch.UniversalSearchRequest",
             feed.build_message_search_request("deploy", chat="100", sender="200", at_user="300", since=100, until=200, limit=15)),
            ("usearch.UniversalSearchRequest",
             feed.build_doc_search_request("design", owner="200", chat="100", only_title=True, limit=10)),
            ("messages.DeleteMessageRequest", {"id": "99999"}),
            ("messages.PullMessageReadStateRequest", {"pairs": [{"chatId": "100", "messageId": "99999"}], "needUsers": True}),
            ("thread.PullThreadsByIDsRequest", {"threadIds": ["888"], "lastMessageCount": 10}),
            ("thread.PullThreadMessagesByPositionsRequest",
             {"threadId": "888", "channelId": "100", "channelType": 1, "positions": [1, 2], "onlyVisibleMessages": True}),
        ]
        for req_name, data in payloads:
            with self.subTest(req_name=req_name):
                cmd, req_cls, _ = gateway.resolve_cmd(req_name)
                msg = req_cls()
                json_format.ParseDict(data, msg, ignore_unknown_fields=False)
                self.assertGreater(cmd, 0)
                self.assertGreater(len(msg.SerializeToString()), 0)

        # Verify EditMessageRequest packet built by RealBackend.edit_message parses cleanly
        backend = RealBackend(ROOT, self.home.name, "feishu")
        backend._client = mock.Mock()
        captured = []
        ok_pkt = self.P.Packet(status=0, payload=b"").SerializeToString()
        def capture(packet):
            captured.append(packet)
            return ok_pkt
        backend._client._gateway_post = capture
        self.assertTrue(backend.edit_message("100", "70001", "**updated** text"))
        self.assertEqual(len(captured), 1)
        self.assertEqual(captured[0].cmd, 900010)
        edit_req = L.messages.EditMessageRequest()
        edit_req.ParseFromString(captured[0].payload)
        self.assertEqual(edit_req.msgId, 70001)
        self.assertEqual(edit_req.type, 2)
        self.assertGreater(len(edit_req.content.richText.markdownIds), 0)


if __name__ == "__main__":
    unittest.main()
