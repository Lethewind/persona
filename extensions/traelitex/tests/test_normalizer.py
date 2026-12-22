"""DTOs to rows: list_v35's two object types, readable messages out of the raw event stream, pending cards and
questions, and the links the plugin may hand out."""
import json
import unittest

from helpers import mock_server
from mock_server import card, human, noise, reply, system
from traelite_persona import normalizer as norm
from traelite_persona import redact

ORG = "https://lite.trae.cn"


class ListTest(unittest.TestCase):
    def test_workspaces_and_conversations_merge_by_session(self):
        mock = mock_server.Mock()
        mock.server.server_close()
        w = mock.world
        w.page_cap = 100
        _, pinned = mock.list_v35({"is_pin": True, "limit": 50}, True, {})
        _, projects = mock.list_v35({"is_pin": False, "is_project": True, "limit": 50}, True, {})
        ws1, cs1, more, _ = norm.parse_list_page(pinned)
        ws2, cs2, _, _ = norm.parse_list_page(projects)
        self.assertFalse(more)
        self.assertEqual({x["workspace_id"] for x in ws1}, {"7100000000000000001"})
        self.assertEqual(len(ws1[0]["conversations"]), 2)  # two of three embedded: the rest needs workspace paging
        self.assertEqual(ws1[0]["conversation_count"], 3)
        rows = cs1 + [c for x in ws1 + ws2 for c in x["conversations"]] + cs2
        merged = {c["group_id"]: c for c in norm.merge_conversations(rows)}
        alone = merged["7200000000000000100"]  # pinned by itself and listed in its workspace: one, pinned
        self.assertTrue(alone["is_pinned"])
        self.assertEqual(alone["workspace_id"], "7100000000000000100")
        self.assertEqual(len([c for c in rows if c["group_id"] == "7200000000000000100"]), 2)
        self.assertTrue(merged["7200000000000000011"]["is_pinned"])  # inherits its pinned workspace

    def test_conversation_fields(self):
        c = norm.parse_conversation({
            "session_id": "7300000000000000009", "workspace_id": None, "kind": 1, "type": 1, "name": "示例助手",
            "claw_id": "6100000000000000009", "claw_name": "示例助手", "last_msg_time": "1797000000123",
            "unread_cnt": 1500, "at": {"message_id": "7700000000000000001.1", "create_time": "1797000000100"},
            "last_msg": {"message_id": "7700000000000000001.1", "content_preview": "[主人](at://owner) 要继续吗？",
                         "sender_claw_id": "6100000000000000009", "sender_claw_name": "示例助手",
                         "create_time": "1797000000100"}})
        self.assertTrue(c["is_agent_dm"])
        self.assertEqual(c["at"], {"message_id": "7700000000000000001.1", "at_ms": 1797000000100})
        self.assertEqual(c["last_msg"]["preview"], "要继续吗？")
        self.assertEqual(c["unread"], 1500)
        self.assertIsNone(norm.parse_conversation({"session_id": "1", "status": 0}))  # deleted
        self.assertIsNone(norm.parse_conversation({"session_id": "javascript:x()"}))
        with self.assertRaises(ValueError):
            norm.parse_list_page({"items": {}})


class MessageTest(unittest.TestCase):
    def test_only_readable_messages_are_kept(self):
        raw = [human(1, '<p>请 <span class="at-mention-wrapper" data-type="agent" data-name="示例助手A">'
                        '<i>@示例助手A</i></span> 看下</p>'),
               reply(2, "61", "示例助手A", "[主人](at://owner) 已完成，请确认"),
               system(3, "示例用户 邀请 示例助手B 加入项目"),
               card(4, "61", "示例助手A", "int-1", "确认执行测试命令", "要运行 make test 吗？")]
        for kind in ("agent.thinking", "agent.tool_use", "agent.tool_result", "agent.context_compact_start",
                     "agent.context_compact_end", "session.status_idle", "something.new"):
            raw.append(noise(5, "61", kind))
        rows = [norm.parse_message(r) for r in raw]
        kept = [r for r in rows if r]
        self.assertEqual(len(kept), 4)
        h, rp, sy, cd = kept
        self.assertEqual(h["text"], "请 @示例助手A 看下")
        self.assertTrue(h["is_human"])
        self.assertEqual(rp["text"], "已完成，请确认")
        self.assertTrue(rp["mentioned"])
        self.assertEqual((rp["sender_kind"], rp["sender_id"]), ("agent", "61"))
        self.assertEqual(sy["type"], "SYSTEM")
        self.assertEqual(cd["type"], "CARD")
        # the question inside the card is the card's, not a second request
        self.assertEqual([p["key"] for p in cd["pending"]], ["card:int-1"])
        self.assertEqual(cd["pending"][0]["kind"], "execute")
        self.assertIn("make test", cd["pending"][0]["detail"])
        loose = reply(5, "61", "示例助手A", "选一个")
        loose["content_v2"] = json.dumps({"questions": [
            {"id": "q-loose", "header": "选择方案", "question": "A 还是 B？", "optionType": "select",
             "options": [{"optionId": "a", "label": "A"}, {"optionId": "b", "label": "B"}]}]})
        self.assertEqual([p["key"] for p in norm.parse_message(loose)["pending"]], ["q:q-loose"])

    def test_files_keep_names_never_signed_links(self):
        m = norm.parse_message(reply(9, "61", "A", "报表好了", files=[
            {"file_name": "/Drive/示例/结果.xlsx", "file_uri": "u/1", "file_url": "https://files.example/x?sign=SECRET1"}]))
        self.assertIn("[文件：结果.xlsx]", m["text"])
        self.assertNotIn("SECRET1", json.dumps(m, ensure_ascii=False))

    def test_questions_are_held_to_the_web_apps_rules(self):
        ok = {"id": "q1", "header": "选择", "question": "用哪个？", "optionType": "select",
              "options": [{"optionId": "a", "label": "A"}, {"optionId": "b", "label": "B"}]}
        self.assertTrue(norm._question(ok))
        for broken in ({"optionType": "free_text"}, {"options": ok["options"][:1]},
                       {"options": [{"optionId": "a", "label": "A"}, {"optionId": "a", "label": "B"}]},
                       {"optionType": "permission_request", "kind": "root"}, {"status": "answered"},
                       {"selected": "a"}):
            q = dict(ok)
            q.update(broken)
            self.assertIsNone(norm._question(q), broken)
        done_card = card(1, "61", "A", "int-2", "t", "q")
        v2 = json.loads(done_card["content_v2"])
        v2["session"]["final"]["agent_card_event"]["cards"][0]["status"] = "approved"
        v2["session"]["final"]["agent_card_event"]["cards"][0]["questions"][0]["status"] = "approved"
        done_card["content_v2"] = json.dumps(v2)
        self.assertEqual(norm.parse_message(done_card)["pending"], [])

    def test_times(self):
        self.assertEqual(norm.to_ms("1797000000123"), 1797000000123)
        self.assertEqual(norm.to_ms(1797000000), 1797000000000)
        self.assertEqual(norm.to_ms("x"), 0)
        self.assertEqual(norm.rfc3339(1797000000000), "2026-12-11T14:40:00Z")


class LinkTest(unittest.TestCase):
    def test_route_templates(self):
        self.assertEqual(norm.link_conversation(ORG, 1, "73"), ORG + "/session/73")
        self.assertEqual(norm.link_conversation(ORG, 2, "72"), ORG + "/project/72")
        self.assertEqual(norm.link_conversation(ORG, 3, "72"), ORG + "/project-video/72")
        self.assertEqual(norm.link_conversation(ORG, 4, "72"), ORG + "/p/72")
        self.assertEqual(norm.link_conversation(ORG, 9, "72"), ORG + "/project/72")
        self.assertEqual(norm.link_workspace(ORG, "71"), ORG + "/new-task?workspaceId=71")
        self.assertEqual(norm.link_agent(ORG, "61", "73"), ORG + "/session/73")
        self.assertEqual(norm.link_agent(ORG, "61"), ORG + "/agent/61")
        self.assertEqual(norm.link_conversation(ORG, 1, "../../x"), "")

    def test_only_safe_links_go_out(self):
        self.assertEqual(norm.safe_link(ORG + "/project/1", ORG), ORG + "/project/1")
        for bad in ("javascript:alert(1)", "file:///etc/passwd", "https://u:p@lite.trae.cn/x",
                    ORG + "/x?token=abc", ORG + "/x?sign=1", ORG + "/x#frag", "https://evil.example/project/1",
                    "data:text/html,x"):
            self.assertEqual(norm.safe_link(bad, ORG), "", bad)
        self.assertEqual(norm.strip_signed("https://f.example/a.png?sign=S&x-signature=X&msToken=M&a_bogus=B&w=1"),
                         "https://f.example/a.png?w=1")
        self.assertEqual(norm.strip_signed("javascript:alert(1)"), "")

    def test_redaction(self):
        s = redact.text("Cookie: sessionid=abc123; uid_tt=uidval url https://x.example/a?sign=sigval&ok=1 token=tokval")
        for secret in ("abc123", "uidval", "sigval", "tokval"):
            self.assertNotIn(secret, s)


class MalformedPortTest(unittest.TestCase):
    """0.2.2 follow-up to ma-review P2 on #38049: ``SplitResult.port`` raises ValueError for non-numeric or
    out-of-range ports. One hostile URL in a message must never abort scrub_text/parse_message/redact."""

    BAD_URLS = ("http://host:99999/x", "https://host:abc/x", "http://host:65536/x")

    def test_origin_bad_port_raises_bad_base_url(self):
        for bad in ("https://host:99999", "https://host:abc", "https://host:65536"):
            with self.assertRaises(norm.BadBaseURL, msg=bad):
                norm.origin(bad)
        # Valid explicit ports and IPv6 literals keep working (IPv6 must stay bracketed).
        self.assertEqual(norm.origin("https://lite.trae.cn:8443"), "https://lite.trae.cn:8443")
        self.assertEqual(norm.origin("http://[::1]:8080"), "http://[::1]:8080")
        self.assertEqual(norm.origin("https://lite.trae.cn"), "https://lite.trae.cn")

    def test_strip_signed_bad_port_is_invalid_and_ipv6_is_bracketed(self):
        for bad in self.BAD_URLS:
            self.assertEqual(norm.strip_signed(bad), "", bad)
        self.assertEqual(norm.strip_signed("http://[::1]:8080/x?w=1"), "http://[::1]:8080/x?w=1")
        self.assertEqual(norm.strip_signed("https://host.example/a?sign=S&w=1"), "https://host.example/a?w=1")

    def test_scrub_text_survives_and_drops_bad_port_urls(self):
        for bad, secret in (("http://host:99999/x?token=TOPSECRET", "TOPSECRET"),
                            ("https://host:abc/x?sign=SIGVAL", "SIGVAL"),
                            ("http://host:65536/y?access_key=AK", "AK")):
            out = norm.scrub_text("see %s please" % bad)
            self.assertNotIn(secret, out)
            self.assertNotIn("99999", out)
            self.assertNotIn("65536", out)
            self.assertNotIn(":abc", out)
            self.assertNotIn("host:99999", out)
            self.assertNotIn("host:abc", out)

    def test_parse_message_survives_bad_port_in_agent_reply_and_human_html(self):
        for text in ("见 http://host:99999/x?token=TOPSECRET 谢谢",
                     "文档 https://host:abc/a?sign=SIGVAL 看这里",
                     "端口越界 http://host:65536/z?access_key=AK 结束"):
            row = norm.parse_message(reply(7, "61", "示例助手A", text))
            self.assertIsNotNone(row, text)
            blob = json.dumps(row, ensure_ascii=False)
            for secret in ("TOPSECRET", "SIGVAL", "AK"):
                self.assertNotIn(secret, blob)
            self.assertNotIn("99999", row["text"])
            self.assertNotIn("65536", row["text"])
        human_row = norm.parse_message(human(8, '<p>open <a href="http://host:abc/x">x</a> and http://host:99999/y</p>'))
        self.assertIsNotNone(human_row)
        self.assertNotIn("99999", human_row["text"])
        # A legal IPv6 port is preserved correctly inside a reply.
        v6 = norm.parse_message(reply(9, "61", "A", "listen on http://[::1]:8080/x"))
        self.assertIn("http://[::1]:8080/x", v6["text"])

    def test_redact_url_bad_port_is_stripped_but_host_path_kept(self):
        self.assertEqual(redact.url("http://host:99999/x"), "http://host/x")
        self.assertEqual(redact.url("https://host:abc/x"), "https://host/x")
        self.assertEqual(redact.url("http://host:65536/x?token=S"), "http://host/x")
        self.assertEqual(redact.url("http://[::1]:8080/x"), "http://[::1]:8080/x")
        self.assertEqual(redact.url("http://[::1]/x"), "http://[::1]/x")
        self.assertEqual(redact.url("not a url"), "not a url")

    def test_redact_text_survives_bad_port_and_masks_credentials(self):
        for raw, secret in (("cmd http://host:99999/x?token=TOPSECRET", "TOPSECRET"),
                            ("run https://host:abc/y?sign=SIGVAL now", "SIGVAL"),
                            ("card command http://host:65536/z Cookie: sessionid=SESSID", "SESSID")):
            out = redact.text(raw)
            self.assertNotIn(secret, out)
            self.assertNotIn("99999", out)
            self.assertNotIn("65536", out)
            self.assertNotIn(":abc", out)

    def test_frontier_connect_classifies_bad_port_instead_of_raising_valueerror(self):
        # The reconnect loop only catches FrontierError; a bare ValueError from .port would kill the thread.
        from traelite_persona import frontier
        for bad in ("ws://host:99999/", "wss://host:abc/", "ws://host:65536/"):
            with self.assertRaises(frontier.FrontierError, msg=bad):
                frontier.WebSocket.connect(bad)


if __name__ == "__main__":
    unittest.main()
