"""External command routing, scoped sessions, chat filters, and claimed delivery through a local process."""
import json
import os
import sys
import tempfile
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_agent
from larkx_persona.real import SendPreparationError, SendRejectedError
from larkx_persona.routes import load_route_config, load_routes
from larkx_persona.wire import RpcError
from test_connector import ME, message


class RoutesTest(unittest.TestCase):
    receive = test_agent.CommandThreadTest.receive

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.config = self.root / "routes.json"
        self.script = self.root / "render.py"
        self.calls = self.root / "calls"
        self.params = {"ref": "answer", "reply_to": "request", "text": "body"}

    def start(self, *rules, **settings):
        self.config.write_text(json.dumps(dict(routes=rules, **settings)), encoding="utf-8")
        self.config.chmod(0o600)
        test_agent.CommandThreadTest.initialize(self, data_dir=str(self.root))

    def request(self, text="/quick check", ident="request", chat="direct", kind="dm", **kwargs):
        return message(ident, chat, 1, sender=ME, kind=kind, text=text, **kwargs)

    def adapter(self, body, **options):
        self.script.write_text(
            "#!/usr/bin/env python3\n"
            "import json, sys, time\n"
            "payload = json.load(sys.stdin)\n"
            f"with open({str(self.calls)!r}, 'a') as output:\n"
            "    print(json.dumps(payload), file=output)\n" + body, encoding="utf-8")
        self.script.chmod(0o700)
        return {"command": [str(self.script)], "timeout_seconds": 2, **options}

    def delivery(self, body, **options):
        hook = self.adapter(body, allow_dm=True, **options)
        self.start({"prefix": "/quick", "direct": True, "suffix": "", "outbound_hook": hook})
        self.receive(self.request())
    def test_file_override_missing_and_validation(self):
        self.assertEqual(load_routes(self.root, "/agent"), {})
        with mock.patch.dict(os.environ, LARKX_ROUTES_FILE=str(self.config)):
            for rule in ({"prefix": "/agent"}, {"prefixes": ["/Quick", "/quick"]},
                         {"prefix": "/quick", "direct": "false"},
                         {"prefix": "/quick", "session_mode": "global_ttl", "ttl_seconds": 0},
                         {"prefix": "/quick", "outbound_hook": {"command": "bad"}},
                         {"prefix": "/quick", "unexpected": "bad"}):
                self.config.write_text(json.dumps({"routes": [rule]}))
                with self.assertRaises(ValueError):
                    load_routes("/", "/agent")
            self.config.write_text('{"routes":[{"prefix":"/quick"}]}')
            self.assertIn("/quick", load_routes("/", "/agent"))

    def test_scoped_direct_sessions_and_trace(self):
        self.start({"prefix": "/quick", "direct": True, "session_mode": "scoped", "allow_trace_flag": True})
        for kind in ("dm", "direct", "p2p"):
            with self.subTest(kind=kind):
                own = self.receive(self.request(ident=kind, chat="c_me", kind=kind))
                self.assertEqual(own["thread"], "route:quick")
                for chat in ("one", "two"):
                    other = self.receive(self.request(ident=kind + chat, chat=chat, kind=kind))
                    self.assertEqual(other["thread"], "route:quick:" + chat)
        own_reset = self.receive(self.request("/quick --trace-on", "fresh", "c_me"))
        other_reset = self.receive(self.request("/quick --trace-on", "again", "one"))
        self.assertEqual(own_reset["thread"], "route:quick:fresh")
        self.assertEqual(other_reset["thread"], "route:quick:one:again")

    def test_scoped_unknown_self_chat_uses_chat_id(self):
        self.start({"prefix": "/quick", "direct": True, "session_mode": "scoped"})
        route = self.c.routes["/quick"]
        self.assertEqual(route.session(self.c.store, self.request(), 100, False)[0], "route:quick:direct")
        with mock.patch.object(self.backend, "own_chat", side_effect=[TimeoutError(), None, "c_me"]):
            first = self.receive(self.request(ident="first", chat="c_me"))
            second = self.receive(self.request(ident="second", chat="other"))
            recovered = self.receive(self.request(ident="third", chat="c_me"))
        self.assertEqual(first["thread"], "route:quick:c_me")
        self.assertEqual(second["thread"], "route:quick:other")
        self.assertEqual(recovered["thread"], "route:quick")
        with mock.patch.object(self.c, "_own_chat", return_value="") as lookup:
            self.assertEqual(self.receive(self.request())["thread"], "route:quick:direct")
            lookup.assert_called_once_with(ME)

    def test_scoped_group_topics_and_trace(self):
        self.start({"prefix": "/quick", "direct": True, "session_mode": "scoped", "allow_trace_flag": True})
        with mock.patch.object(self.c, "_own_chat") as lookup:
            first = self.receive(self.request(ident="first", chat="team", kind="group", root="0"))
            second = self.receive(self.request(ident="second", chat="team", kind="group"))
            reply = self.receive(self.request(ident="reply", chat="team", kind="group", root="first"))
            other = self.receive(self.request(ident="other", chat="club", kind="topic", root="first"))
            reset = self.receive(self.request("/quick --trace-on", "reset", "team", "group", root="first"))
            lookup.assert_not_called()
        self.assertEqual(first["thread"], "route:quick:team:first")
        self.assertEqual(second["thread"], "route:quick:team:second")
        self.assertEqual(reply["thread"], first["thread"])
        self.assertEqual(other["thread"], "route:quick:club:first")
        self.assertEqual(reset["thread"], "route:quick:team:first_reset")

    def test_existing_session_modes_skip_self_chat_lookup(self):
        modes = ("thread", "dedicated", "global_ttl", "per_chat_ttl", "new_each")
        self.start(*({"prefix": "/" + mode, "direct": True, "session_mode": mode, "ttl_seconds": 60}
                     for mode in modes))
        with mock.patch.object(self.c, "_own_chat") as lookup:
            for mode in modes:
                self.receive(self.request("/" + mode, ident=mode, chat="c_me"))
            lookup.assert_not_called()

    def test_chat_filters_omitted_null_and_empty_sections(self):
        self.start({"prefix": "/quick", "direct": True}, group_chat_filters=None, dm_chat_filters={})
        for kind in ("group", "dm"):
            for command in ("/agent", "/quick"):
                self.receive(self.request(command, kind + command, kind=kind))

    def test_chat_filters_by_kind_and_resolved_command(self):
        allow = {"mode": "allowlist", "chat_ids": [" team ", "team"]}
        deny = {"mode": "denylist", "chat_ids": ["\tteam\n"]}
        self.start({"prefix": "/quick", "direct": True}, agent_defaults={"suffix": "Signed"},
                   group_chat_filters={"agent": allow, "routes": deny},
                   dm_chat_filters={"agent": deny, "routes": allow})
        for kind in ("group", "topic", "dm", "direct", "p2p"):
            for chat in ("team", "other"):
                for command in ("/agent check", "/quick check", "/agent /quick check", "/work check"):
                    with self.subTest(kind=kind, chat=chat, command=command):
                        agent_allowed = (kind in ("group", "topic")) == (chat == "team")
                        request = self.request(command, chat=chat, kind=kind)
                        self.assertEqual(self.c._agent_request(request, ME) is not None,
                                         agent_allowed == (command == "/agent check"))

    def test_empty_chat_lists_skip_before_session_ack_reaction_and_receive(self):
        allow = {"mode": "allowlist", "chat_ids": []}
        deny = {"mode": "denylist", "chat_ids": []}
        self.start({"prefix": "/quick", "direct": True, "ack_text": "Starting",
                    "session_mode": "global_ttl", "ttl_seconds": 60},
                   group_chat_filters={"agent": deny, "routes": allow},
                   dm_chat_filters={"agent": allow, "routes": deny})
        with mock.patch.object(self.c.store, "claim_send") as claim, \
                mock.patch.object(self.c.store, "command_thread") as session, \
                mock.patch("larkx_persona.connector.threading.Thread") as worker:
            self.c._on_live(self.request("/agent check", "blocked", kind="dm"))
            self.c._on_live(self.request("/quick check", "excluded", kind="group"))
            worker.assert_not_called()
            session.assert_not_called()
            claim.assert_not_called()
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.backend.reactions, [])
        self.assertEqual(self.hub.received, [])
        self.receive(self.request("/quick check", "accepted", kind="dm"))
        self.receive(self.request("/agent check", "allowed", kind="group"))
        self.assertEqual([sent[1] for sent in self.backend.sent], ["Starting"])

    def test_reply_uses_stored_direct_chat_kind(self):
        self.start({"prefix": "/quick", "direct": True, "suffix": ""},
                   group_chat_filters={"routes": {"mode": "allowlist", "chat_ids": []}})
        self.receive(self.request())
        self.c.channel_send(self.params)
        self.assertEqual(self.backend.sent, [("direct", "body", "request")])

    def test_filters_without_routes(self):
        self.config.write_text(json.dumps({"dm_chat_filters": {"agent": {"mode": "denylist", "chat_ids": ["direct"]}}}))
        test_agent.CommandThreadTest.initialize(self, data_dir=str(self.root))
        self.assertIsNone(self.c._agent_request(self.request("/agent check"), ME))
        self.receive(self.request("/agent check", kind="group"))

    def test_invalid_filters_isolate_entries_and_hide_values(self):
        self.start({"prefix": "/quick", "direct": True})
        for invalid in (None, [], {}, {"mode": "invalid", "chat_ids": ["hidden"]},
                        {"mode": "denylist"}, {"mode": "denylist", "chat_ids": "hidden"},
                        {"mode": "denylist", "chat_ids": ["hidden", 1]},
                        {"mode": "denylist", "chat_ids": ["  "]},
                        {"mode": "denylist", "chat_ids": [], "extra": True}):
            with self.subTest(invalid=invalid):
                self.config.write_text(json.dumps({"group_chat_filters": {"routes": invalid},
                                                   "dm_chat_filters": {"agent": invalid}}))
                with self.assertLogs("larkx_persona.routes", level="WARNING") as logs:
                    _, self.c.chat_filters = load_route_config(self.root, "/agent")
                self.assertIn("group_chat_filters.routes", logs.output[0])
                self.assertIn("dm_chat_filters.agent", logs.output[1])
                self.assertNotIn("hidden", str(logs.output))
                self.assertIsNone(self.c._agent_request(self.request(kind="group"), ME))
                self.assertIsNone(self.c._agent_request(self.request("/agent check"), ME))
                self.assertIsNotNone(self.c._agent_request(self.request(), ME))
                self.assertIsNotNone(self.c._agent_request(self.request("/agent check", kind="group"), ME))

    def test_duplicate_filter_fields_do_not_relax_other_validation(self):
        self.config.write_text('{"dm_chat_filters":{"agent":{"mode":"allowlist","mode":"denylist","chat_ids":[]}}}')
        with self.assertLogs("larkx_persona.routes", level="WARNING"):
            test_agent.CommandThreadTest.initialize(self, data_dir=str(self.root))
        self.assertIsNone(self.c._agent_request(self.request("/agent check"), ME))
        self.receive(self.request("/work check"))
        self.config.write_text('{"routes":[{"prefix":"/one","prefix":"/two"}]}')
        with self.assertRaisesRegex(ValueError, "duplicate"):
            load_routes(self.root, "/agent")

    def test_invalid_section_closes_only_that_kind_at_startup(self):
        with self.assertLogs("larkx_persona.routes", level="WARNING") as logs:
            self.start({"prefix": "/quick", "direct": True}, dm_chat_filters=False)
        self.assertIn("dm_chat_filters", logs.output[0])
        for command in ("/agent check", "/quick check"):
            self.assertIsNone(self.c._agent_request(self.request(command), ME))
            self.receive(self.request(command, command, kind="group"))

    def test_alias_flags_context_and_acknowledgements(self):
        self.start({"prefixes": ["/quick", "/review"], "direct": True, "tier": "standard",
                    "tags": ["work"], "allow_trace_flag": True, "allow_tier_override": True,
                    "ack_text": "Starting", "followup_ack_text": "Continuing", "include_context": False},
                   tier_aliases={"brief": "short"}, tier_machines={"short": ["worker"]})
        first = self.receive(self.request("/AGENT /Quick：check --tier BRIEF"))
        self.assertEqual(first["text"], "/Quick：check")
        self.assertEqual(first["tier"], "short")
        self.assertEqual(first["candidate_machines"], ["worker"])
        self.assertEqual(first["default_tags"], ["work"])
        self.assertNotIn("forward", first)
        second = self.receive(self.request("/review --brief", "next", root="request"))
        self.assertEqual(first["thread"], second["thread"])
        self.assertEqual(second["tier"], "short")
        reset = self.receive(self.request("/review --trace-on", "reset", root="request"))
        self.assertNotEqual(first["thread"], reset["thread"])
        self.assertEqual(reset["tier"], "standard")
        self.assertEqual([sent[1] for sent in self.backend.sent], ["Starting", "Continuing", "Starting"])
        self.assertIsNone(self.c._agent_request(self.request("/quickly"), ME))

    def test_scopes_fixed_ttl_and_stale_invalidation(self):
        self.start({"prefix": "/review", "session_mode": "per_chat_ttl", "ttl_seconds": 60,
                    "reset_on_reply": ["expired"]},
                   {"prefix": "/archive", "session_mode": "global_ttl", "ttl_seconds": 60})
        self.assertIsNone(self.c._agent_request(self.request("/review"), ME))
        first = self.receive(self.request("/agent /review --tier=brief"))
        self.assertEqual(first["text"], "/review --tier=brief")
        for rule in self.c.routes.values():
            def session(ident, chat, now, reset=False):
                return rule.session(self.c.store, self.request(ident=ident, chat=chat), now, reset)[0]

            start = session("first", "one", 100)
            self.assertEqual(start, session("second", "one", 159))
            self.assertEqual(start == session("third", "two", 159), rule.command == "/archive")
            fresh = session("fresh", "one", 160)
            self.assertNotEqual(start, fresh)
            rule.invalidate(self.c.store, self.request(ident="first", chat="one"), "expired")
            self.assertEqual(fresh, session("again", "one", 161))
            self.assertNotEqual(fresh, session("reset", "one", 162, True))
        self.c.channel_send(dict(self.params, text="expired"))
        self.assertNotEqual(first["thread"], self.receive(self.request("/agent /review", "new"))["thread"])

    def test_dedicated_groups_new_each_and_suffix(self):
        self.start({"prefix": "/quick", "direct": True, "session_mode": "dedicated", "suffix": "Signed"},
                   {"prefix": "/archive", "direct": True, "session_mode": "new_each", "suffix": ""})
        first = self.receive(self.request())
        self.assertEqual(first["thread"], self.receive(self.request(ident="next", chat="other"))["thread"])
        self.assertNotEqual(first["thread"], self.receive(self.request(ident="group", kind="group", chat="team"))["thread"])
        self.c.channel_send(self.params)
        self.assertEqual(self.backend.sent[-1][1], "body\n\nSigned")
        self.assertIsNone(self.c._agent_request(self.request("/quick\n\nSigned"), ME))
        self.assertNotEqual(self.receive(self.request("/archive", "one"))["thread"],
                            self.receive(self.request("/archive", "two"))["thread"])

    def test_native_post_once_and_safe_fallback(self):
        post = {"title": "Result", "content": [[{"tag": "text", "text": "body"}]]}
        self.delivery(f"print(json.dumps(dict(handled=True, post={post!r})))")
        with mock.patch.object(self.backend, "send_post", create=True, return_value="confirmed") as send:
            for attempt in range(2):
                self.assertEqual(self.c.channel_send(self.params), {"message_id": "confirmed"})
            send.assert_called_once_with("direct", post, "request", reply_in_thread=self.c.reply_in_thread)
            for failure in (SendPreparationError(), SendRejectedError()):
                send.side_effect = failure
                self.c.channel_send(dict(self.params, ref=type(failure).__name__))
        self.assertEqual(self.backend.sent, [("direct", "body", "request")] * 2)

    def test_outbound_hook_suppress_is_terminal_and_skips_backend(self):
        self.delivery('print(json.dumps(dict(handled=True, suppress=True)))')
        with mock.patch.object(self.backend, "send") as send, \
                mock.patch.object(self.backend, "send_post", create=True) as send_post:
            for attempt in range(2):
                self.assertEqual(self.c.channel_send(self.params), {"suppressed": True})
            send.assert_not_called()
            send_post.assert_not_called()
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(len(self.calls.read_text().splitlines()), 1)

    def test_outbound_hook_suppress_cannot_be_combined_with_a_delivery(self):
        self.delivery('print(json.dumps(dict(handled=True, suppress=True, post={})))')
        with mock.patch.object(self.backend, "send") as send:
            self.c.channel_send(self.params)
            send.assert_called_once_with("direct", "body", "request", mentions=[])

    def test_post_inner_fallback_guards_both_echoes_and_clears_pending(self):
        post = {"content": [[{"tag": "text", "text": "/quick **inner**"}]], "fallback_to_inner": True}
        self.delivery(f"print(json.dumps(dict(handled=True, post={post!r}, plain=True)))")

        def echo(chat, text, root, **options):
            self.assertEqual(text, "/quick **inner**")
            self.assertEqual(options, {"plain": True, "reply_in_thread": self.c.reply_in_thread})
            for body in (text, "/quick original"):
                self.assertIsNone(self.c._agent_request(self.request(body, "echo"), ME))
            return "confirmed"

        with mock.patch.object(self.backend, "send_post", create=True, side_effect=SendRejectedError()), \
                mock.patch.object(self.backend, "send", side_effect=echo) as send:
            for attempt in range(2):
                self.c.channel_send(dict(self.params, text="/quick original"))
            send.assert_called_once()
        self.assertFalse(self.c._sending)

    def test_plain_decline_and_invalid_inner(self):
        self.delivery('print(json.dumps(dict(handled=False, plain=True, fallback_text="**literal**")))')
        with mock.patch.object(self.backend, "send", return_value="sent") as send:
            self.c.channel_send(self.params)
            send.assert_called_once_with("direct", "**literal**", "request",
                                         reply_in_thread=self.c.reply_in_thread, plain=True)
        self.adapter('print(json.dumps(dict(handled=True, post=dict(fallback_to_inner=True))))')
        self.c.channel_send(dict(self.params, ref="invalid"))
        self.assertEqual(self.backend.sent, [("direct", "body", "request")])
        self.assertFalse(self.c._sending)

    def test_declined_and_ambiguous_render_keep_original_body_and_suffix(self):
        hook = self.adapter("pass", allow_dm=True)
        self.start({"prefix": "/quick", "direct": True, "suffix": "Signature", "outbound_hook": hook})
        self.receive(self.request())
        for index, result in enumerate(({"handled": False}, {"handled": True, "post": {}, "image_path": "/invalid"})):
            self.adapter(f"print(json.dumps({result!r}))")
            self.c.channel_send(dict(self.params, ref=str(index)))
        self.assertEqual(self.backend.sent, [("direct", "body\n\nSignature", "request")] * 2)

    def test_native_unknown_delivery_retains_claim(self):
        self.delivery('print(json.dumps(dict(handled=True, post={"content": []})))')
        with mock.patch.object(self.backend, "send_post", create=True, return_value=None) as send:
            for failure in (None, TimeoutError()):
                send.side_effect = failure
                for attempt in range(2):
                    with self.assertRaises(RpcError):
                        self.c.channel_send(dict(self.params, ref=str(type(failure))))
            self.assertEqual(send.call_count, 2)
        self.assertEqual(self.backend.sent, [])

    def test_native_image_uses_checked_bytes_only(self):
        self.delivery("pass")
        with tempfile.TemporaryDirectory() as directory:
            image = Path(directory) / "card.png"
            image.write_bytes(b"\x89PNG\r\n\x1a\nsample")
            image.chmod(0o600)
            link = image.with_suffix(".link")
            link.symlink_to(image)
            private = self.root / "card.png"
            private.write_bytes(image.read_bytes())
            with mock.patch.object(self.backend, "send_image", create=True, return_value="picture") as send:
                for index, path in enumerate((image, link, private, "relative", image, image, image)):
                    if index == 4:
                        os.link(image, image.with_suffix(".copy"))
                    if index == 5:
                        image.with_suffix(".copy").unlink()
                        image.chmod(0o666)
                    if index == 6:
                        image.chmod(0o600)
                        image.write_bytes(b"invalid")
                    self.adapter(f"print(json.dumps(dict(handled=True, image_path={str(path)!r})))")
                    result = self.c.channel_send(dict(self.params, ref=str(index)))
                    if not index:
                        self.assertEqual(result, {"message_id": "picture"})
                        self.assertEqual(send.call_args.args[1]["data"], image.read_bytes())
                self.assertEqual(send.call_count, 1)
        self.assertEqual(self.backend.sent, [("direct", "body", "request")] * 6)

    def test_confirm_receipt_and_retry(self):
        self.delivery('print(json.dumps(dict(handled=True, message_id="external", receipt_text="/quick received")))')
        answer = self.plugin.handle("channel.reply", self.params)
        self.assertEqual(answer, {"message_id": "external"})
        self.assertEqual(answer, self.c.channel_send(self.params))
        self.assertEqual(self.backend.sent, [("direct", "/quick received", "request")])
        self.assertIsNone(self.c._agent_request(self.request("/quick received", "m_sent_1"), ME))
        payload = json.loads(self.calls.read_text())
        self.assertEqual(payload, dict(ref="answer", route_prefix="/quick", command_text="/quick check",
                                       reply_text="body", chat_id="direct", chat_kind="dm", chat_name="示例联系人",
                                       is_own_chat=False, reply_to="request", root="request", is_async_reply=True))

    def test_failure_after_external_delivery_never_releases(self):
        self.delivery('print(json.dumps(dict(handled=True, message_id="external")))')
        with mock.patch.object(self.c.store, "finish_send", side_effect=RuntimeError):
            with self.assertRaises(RuntimeError):
                self.c.channel_send(self.params)
        with self.assertRaises(RpcError):
            self.c.channel_send(self.params)
        self.assertEqual(len(self.calls.read_text().splitlines()), 1)
        self.assertEqual(self.backend.sent, [])

    def test_receipt_failure_is_final(self):
        self.delivery('print(json.dumps(dict(handled=True, message_id="external", receipt_text="sent")))')
        with mock.patch.object(self.backend, "send", side_effect=SendRejectedError()) as send:
            for attempt in range(2):
                self.assertEqual(self.c.channel_send(self.params), {"message_id": "external"})
            self.assertEqual(send.call_count, 1)

    def test_replacement_rejection_retry_and_echo(self):
        self.delivery('print(json.dumps(dict(handled=False, fallback_text="/quick safe")))')
        with mock.patch.object(self.backend, "send", side_effect=SendRejectedError()):
            with self.assertRaises(RpcError):
                self.c.channel_send(self.params)
        self.c.channel_send(self.params)
        self.assertEqual(self.backend.sent, [("direct", "/quick safe", "request")])
        self.assertIsNone(self.c._agent_request(self.request("/quick safe", "m_sent_1"), ME))

    def test_invalid_output_exit_and_timeout(self):
        self.delivery("pass")
        for index, body in enumerate(("print('invalid')", "sys.exit(3)", "print('{\"handled\":true}')",
                                      "print('[]')", "time.sleep(10)")):
            self.adapter(body)
            started = time.monotonic()
            self.c.channel_send(dict(self.params, ref=str(index)))
            self.assertLess(time.monotonic() - started, 5)
            self.assertEqual(self.backend.sent[-1], ("direct", "body", "request"))
        self.assertEqual(len(self.backend.sent), 5)

    def test_permissions_and_scope(self):
        hook = self.adapter("pass", allow_group=True)
        self.start({"prefix": "/quick", "direct": True, "outbound_hook": hook})
        for ident, chat, kind in (("own", "c_me", "dm"), ("dm", "direct", "dm"), ("group", "team", "group")):
            self.receive(self.request(ident=ident, chat=chat, kind=kind))
            self.c.channel_send(dict(self.params, ref=ident, reply_to=ident))
        self.script.chmod(0o777)
        self.c.channel_send(dict(self.params, ref="unsafe", reply_to="group"))
        self.script.chmod(0o700)
        self.config.chmod(0o660)
        self.c.channel_send(dict(self.params, ref="writable", reply_to="group"))
        self.assertEqual(json.loads(self.calls.read_text())["chat_kind"], "group")
        self.assertEqual(len(self.backend.sent), 5)

    def test_self_chat_and_alias_ack_with_plain_text_elsewhere(self):
        hook = self.adapter('print(json.dumps(dict(handled=True, message_id="external")))', allow_own_chat=True)
        self.start({"prefixes": ["/review", "/quick"], "direct": True, "outbound_hook": hook,
                    "ack_text": {"/review": "Checking", "/quick": "Starting"}})
        self.receive(self.request(chat="c_me"))
        self.assertEqual(self.backend.sent[-1][1], "Starting")
        self.assertEqual(self.c.channel_send(self.params), {"message_id": "external"})
        self.receive(self.request("/review plan", "other"))
        self.assertEqual(self.backend.sent[-1][1], "Checking")
        self.c.channel_send(dict(self.params, reply_to="other", ref="other"))
        self.assertEqual(self.backend.sent[-1][1], "body\n\n" + self.c.suffix)
        self.c.on_message(dict(self.request("/review", "foreign"), sender="other"))
        with self.assertRaises(RpcError):
            self.c.channel_send(dict(self.params, reply_to="foreign", ref="foreign"))
        self.c.channel_send({"kind": "push", "ref": "push", "text": "note"})
        self.assertTrue(json.loads(self.calls.read_text())["is_own_chat"])

    def test_inflight_echo_and_account_bound_retry(self):
        self.delivery('print(json.dumps(dict(handled=False)))')

        def echo(chat, text, root, **options):
            self.c._on_live(self.request(text, "echo", chat))
            return "echo"

        with mock.patch.object(self.backend, "send", side_effect=echo), mock.patch.object(self.c, "_hand_over") as hand:
            self.c.channel_send(dict(self.params, text="/quick check"))
            hand.assert_not_called()
        self.assertEqual(len(self.hub.received), 1)
        with self.assertRaises(RpcError):
            self.c._channel_out("channel:answer", "direct", "body", "request", account="other")
        self.assertEqual(len(self.calls.read_text().splitlines()), 1)

    def test_concurrent_retry_while_hook_runs(self):
        self.delivery('time.sleep(0.4)\nprint(json.dumps(dict(handled=True, message_id="external")))')
        with ThreadPoolExecutor() as pool:
            pending = pool.submit(self.c.channel_send, self.params)
            for attempt in range(100):
                if self.calls.exists():
                    break
                time.sleep(0.01)
            self.assertTrue(self.calls.exists())
            with self.assertRaises(RpcError):
                self.c.channel_send(self.params)
            self.assertEqual(pending.result(), {"message_id": "external"})
        self.assertEqual(len(self.calls.read_text().splitlines()), 1)
        self.assertEqual(self.backend.sent, [])
