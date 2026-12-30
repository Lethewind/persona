"""Structured Persona Message Parts for Feishu POST rich text: parser, store and messaging output, offline."""
import os
import sqlite3
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(__file__)), "src"))

from larkx_persona import store as store_mod  # noqa: E402
from larkx_persona.messaging import message  # noqa: E402
from larkx_persona.real import normalize, post_parts  # noqa: E402
from larkx_persona.store import Store  # noqa: E402


def _varint(value):
    out = bytearray()
    while value >= 0x80:
        out.append((value & 0x7F) | 0x80)
        value >>= 7
    out.append(value)
    return bytes(out)


def prop(*fields):
    """A rich text element's property: (field number, int|str|bytes) pairs as protobuf writes them."""
    out = b""
    for number, value in fields:
        if isinstance(value, int) and not isinstance(value, bool):
            out += bytes([number << 3]) + _varint(value)
        else:
            raw = value.encode() if isinstance(value, str) else value
            out += bytes([number << 3 | 2]) + _varint(len(raw)) + raw
    return out


def node(tag, text=None, children=(), fields=None, style=None):
    if fields is None:
        fields = ((1, text),) if text is not None else ()
    element = {"tag": tag, "property": prop(*fields), "childIds": list(children)}
    if style:
        element["style"] = style
    return element


def tree(roots, nodes):
    return {"elementIds": list(roots), "elements": {"dictionary": dict(nodes)}}


def content_data(rich, title=None):
    data = {"richText": rich}
    if title is not None:
        data["title"] = title
    return data


class PostPartsTest(unittest.TestCase):
    def test_blocks_marks_links_mentions_emoji_and_inline_image(self):
        nodes = {
            "p": node(3, children=("t1", "bold", "italic", "under", "strike", "ic", "link", "at", "emo", "img", "t2")),
            "t1": node(1, "Hello "),
            "bold": node(7, "bold"),
            "italic": node(1, "italic", style={"fontStyle": "italic"}),
            "under": node(9, "underline"),
            "strike": node(1, "strike", style={"textDecoration": "lineThrough"}),
            "ic": node(30, "x=1"),
            "link": node(6, fields=((1, "https://example.com/a"), (2, "Docs"))),
            "at": node(5, fields=((1, "7001"), (2, "@Alice"))),
            "emo": node(10, fields=((1, "THUMBSUP"),)),
            "img": node(2, fields=((4, "img_key"), (7, 640), (8, 320))),
            "t2": node(1, " done"),
        }
        parts = post_parts(tree(["p"], nodes), "Weekly")
        self.assertEqual(parts[0], {"kind": "text", "text": "Weekly", "marks": ["bold"],
                                    "block": "paragraph", "block_id": "1"})
        paragraph = parts[1]
        self.assertEqual((paragraph["block"], paragraph["block_id"]), ("paragraph", "2"))
        by_text = {part.get("text"): part for part in parts if part.get("kind") == "text"}
        self.assertEqual(by_text["bold"]["marks"], ["bold"])
        self.assertEqual(by_text["italic"]["marks"], ["italic"])
        self.assertEqual(by_text["underline"]["marks"], ["underline"])
        self.assertEqual(by_text["strike"]["marks"], ["strike"])
        self.assertEqual(by_text["x=1"]["marks"], ["code"])
        self.assertEqual(by_text["Hello "]["block_id"], "2")
        link = next(part for part in parts if part.get("kind") == "link")
        self.assertEqual((link["text"], link["url"], link["block_id"]), ("Docs", "https://example.com/a", "2"))
        mention = next(part for part in parts if part.get("kind") == "mention")
        self.assertEqual((mention["text"], mention["user_id"], mention["block_id"]), ("@Alice", "7001", "2"))
        emoji = next(part for part in parts if part.get("kind") == "emoji")
        self.assertEqual((emoji["key"], emoji["text"], emoji["block_id"]), ("THUMBSUP", "👍", "2"))
        image = next(part for part in parts if part.get("kind") == "image")
        self.assertEqual(image, {"kind": "image", "media_index": 0, "width": 640, "height": 320})
        # Consecutive plain text around inline elements stays in the same paragraph block; no block fields on images.
        self.assertEqual(by_text[" done"]["block_id"], "2")
        self.assertNotIn("block", image)

    def test_headings_lists_quote_code_and_divider(self):
        nodes = {
            "h1": node(23, "Heading"),
            "ul": node(26, children=("li1", "li2")),
            "li1": node(28, children=("li1p", "nested")),
            "li1p": node(3, children=("lit1",)),
            "lit1": node(1, "first"),
            "nested": node(27, fields=((2, 3),), children=("nested_li",)),
            "nested_li": node(28, children=("nested_text",)),
            "nested_text": node(1, "nested"),
            "li2": node(28, "second"),
            "quote": node(29, children=("qp",)),
            "qp": node(3, children=("qt",)),
            "qt": node(1, "quoted"),
            "code": node(31, fields=((1, 17), (2, "print(1)\n"))),
            "string_lang": node(31, fields=((1, "python"), (2, "print(2)"))),
            "legacy": node(31, fields=((1, "old code"),)),
            "hr": node(32),
            "md": node(49, fields=((1, "**md**"),)),
        }
        parts = post_parts(tree(["h1", "ul", "quote", "code", "string_lang", "legacy", "hr", "md"], nodes))
        self.assertEqual(parts[0]["block"], "heading1")
        self.assertEqual(parts[0]["text"], "Heading")
        first = next(part for part in parts if part.get("text") == "first")
        self.assertEqual(first["block"], "list_item")
        self.assertEqual(first["list"], {"ordered": False, "level": 0})
        second = next(part for part in parts if part.get("text") == "second")
        self.assertNotEqual(second["block_id"], first["block_id"])
        self.assertEqual(second["list"], {"ordered": False, "level": 0})
        nested = next(part for part in parts if part.get("text") == "nested")
        self.assertEqual(nested["list"], {"ordered": True, "level": 1, "start": 3})
        self.assertNotEqual(nested["block_id"], first["block_id"])
        quoted = next(part for part in parts if part.get("text") == "quoted")
        self.assertEqual(quoted["block"], "quote")
        code = next(part for part in parts if part.get("kind") == "code" and "print" in part["text"])
        self.assertEqual((code["text"], code["language"]), ("print(1)\n", "python"))
        string_lang = next(part for part in parts if part.get("text") == "print(2)")
        self.assertEqual((string_lang["text"], string_lang["language"]), ("print(2)", "python"))
        legacy = next(part for part in parts if part.get("text") == "old code")
        self.assertEqual(legacy, {"kind": "code", "text": "old code"})
        self.assertIn({"kind": "divider"}, parts)
        self.assertTrue(any(part.get("text") == "**md**" and part.get("block") == "paragraph" for part in parts))

    def test_list_item_paragraphs_keep_their_break(self):
        nodes = {
            "ol": node(27, children=("li",)),
            "li": node(28, children=("p1", "p2")),
            "p1": node(3, children=("t1",)),
            "t1": node(1, "first"),
            "p2": node(3, children=("t2",)),
            "t2": node(1, "second"),
        }
        parts = post_parts(tree(["ol"], nodes))
        items = [part for part in parts if part.get("block") == "list_item"]
        self.assertEqual(len({part["block_id"] for part in items}), 1)
        self.assertEqual("".join(part["text"] for part in items), "first\nsecond")
        self.assertEqual(items[0]["list"], {"ordered": True, "level": 0})

    def test_sibling_nested_list_belongs_to_preceding_item(self):
        nodes = {
            "ol": node(27, children=("li1", "sub", "li2")),
            "li1": node(28, "one"),
            "sub": node(27, fields=((2, 2),), children=("sub_li",)),
            "sub_li": node(28, "nested"),
            "li2": node(28, "two"),
        }
        parts = post_parts(tree(["ol"], nodes))
        one = next(part for part in parts if part.get("text") == "one")
        nested = next(part for part in parts if part.get("text") == "nested")
        two = next(part for part in parts if part.get("text") == "two")
        self.assertEqual(one["list"], {"ordered": True, "level": 0})
        self.assertEqual(nested["list"], {"ordered": True, "level": 1, "start": 2})
        self.assertEqual(two["list"], {"ordered": True, "level": 0})
        self.assertNotEqual(nested["block_id"], one["block_id"])

    def test_mentions_all_unknown_and_unsafe_links_degrade_safely(self):
        nodes = {
            "p": node(3, children=("all", "bad", "v")),
            "all": node(5, fields=((1, "all"), (2, "@all"))),
            "bad": node(999, children=("kept",)),
            "kept": node(1, "kept"),
            "v": node(18, fields=((2, "movie.mp4"),)),
        }
        parts = post_parts(tree(["p", "anchor", "link"], {
            **nodes,
            "anchor": node(6, fields=((1, "javascript:alert(1)"), (2, "Click"))),
            "link": node(17, fields=((1, "javascript:alert(2)"),), children=("label",)),
            "label": node(1, "Label"),
        }))
        mention = next(part for part in parts if part.get("kind") == "mention")
        self.assertIs(mention["all"], True)
        self.assertNotIn("user_id", mention)
        self.assertTrue(any(part.get("text") == "kept[视频]" for part in parts))
        self.assertFalse(any(part.get("kind") == "link" for part in parts))
        self.assertTrue(any(part.get("text") == "ClickLabel" for part in parts))

    def test_realistic_child_text_and_current_content_bearing_tags(self):
        content_a = prop((1, "def f():"))
        content_b = prop((1, "    "))
        content_c = prop((1, "return 1"))
        v2_property = prop((1, 50), (2, prop((1, content_a))), (2, prop((1, content_b), (1, content_c))))
        nodes = {
            "h1": node(23, children=("h1t",)),
            "h1t": node(1, "Title"),
            "ul": node(26, children=("li",)),
            "li": node(28, children=("lit",)),
            "lit": node(1, "item"),
            "quote": node(29, children=("qp",)),
            "qp": node(3, children=("qt",)),
            "qt": node(1, "quoted"),
            "code": {"tag": 37, "property": v2_property, "childIds": []},
            "mention": node(36, fields=((2, "#topic"),)),
            "group": node(47, fields=((1, 42), (2, "@devs"))),
            "tool": node(38, fields=((5, "web_search"), (6, "Searching"))),
            "time": node(16, fields=((2, "2026-12-29 10:00"),)),
        }
        rich = tree(["h1", "ul", "quote", "code", "mention", "group", "tool", "time"], nodes)
        parts = post_parts(rich)
        heading = next(part for part in parts if part.get("text") == "Title")
        self.assertEqual(heading["block"], "heading1")
        item = next(part for part in parts if part.get("text") == "item")
        self.assertEqual((item["block"], item["list"]), ("list_item", {"ordered": False, "level": 0}))
        quoted = next(part for part in parts if part.get("text") == "quoted")
        self.assertEqual(quoted["block"], "quote")
        code = next(part for part in parts if part.get("kind") == "code")
        self.assertEqual(code, {"kind": "code", "text": "def f():\n    return 1", "language": "python"})
        mention = next(part for part in parts if part.get("kind") == "mention" and part.get("text") == "#topic")
        self.assertNotIn("user_id", mention)
        self.assertTrue(any(part.get("kind") == "mention" and part.get("text") == "@devs" for part in parts))
        tool = next(part for part in parts if "web_search" in part.get("text", ""))
        self.assertIn("Searching", tool["text"])
        self.assertTrue(any("2026-12-29 10:00" in part.get("text", "") for part in parts))

    def test_unknown_leaf_with_content_falls_back_to_plain_parts(self):
        for unknown in (node(999, fields=((1, "unknown content"),)),
                        node(999, fields=((1, "unknown content"),), children=("t",))):
            rich = tree(["p"], {
                "p": node(3, children=("t", "u")),
                "t": node(1, "visible"),
                "u": unknown,
            })
            with self.subTest(unknown=unknown):
                self.assertEqual(post_parts(rich), [])

    def test_malformed_deep_and_too_long_rich_text_falls_back_to_no_parts(self):
        bad = node(1, "x")
        bad["tag"] = []
        for rich in (None, [], {}, {"elements": {"dictionary": []}},
                     tree(["1"], {"1": bad}),
                     tree(["1"], {"1": {"tag": 1, "property": b"\x0a\x05ab"}})):
            with self.subTest(rich=rich):
                self.assertEqual(post_parts(rich), [])

        too_many = tree([str(i) for i in range(401)],
                        {str(i): node(3, children=(str(i) + "t",)) for i in range(401)}
                        | {str(i) + "t": node(1, "x") for i in range(401)})
        self.assertEqual(post_parts(too_many), [])
        self.assertEqual(post_parts(tree(["p"], {"p": node(3, "x" * 20001)})), [])

        deep_nodes = {"leaf": node(1, "x")}
        parent = "leaf"
        for i in range(35):
            key = "d%d" % i
            deep_nodes[key] = node(13, children=(parent,))
            parent = key
        self.assertEqual(post_parts(tree([parent], deep_nodes)), [])

    def test_normalize_parses_post_parts_and_keeps_plain_text(self):
        nodes = {"p": node(3, "hello"), "emo": node(10, fields=((1, "OK"),))}
        msg = {"msg_id": "m_post", "chat_id": "c1", "chat_type": 2, "position": 1, "msg_type": 2,
               "msg_type_name": "POST", "content": "[富文本] Title\nhello[表情:OK]",
               "content_data": content_data(tree(["p", "emo"], nodes), "Title")}
        normalized = normalize(msg, lambda *_: "")
        self.assertEqual(normalized["text"], "[富文本] Title\nhello\n[表情:OK]")
        self.assertEqual([part["kind"] for part in normalized["parts"]], ["text", "text", "emoji"])
        self.assertEqual(normalized["parts"][0]["text"], "Title")
        self.assertEqual(normalized["parts"][-1]["key"], "OK")
        text_message = normalize(dict(msg, msg_type=4, msg_type_name="TEXT"), lambda *_: "")
        self.assertEqual(text_message["parts"], [])


class StorePartsTest(unittest.TestCase):
    def test_old_database_migration_defaults_parts_and_new_rows_round_trip(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "larkx.db")
            old_schema = store_mod.SCHEMA.replace("  parts TEXT NOT NULL DEFAULT '[]', ", "  ")
            self.assertNotIn("parts TEXT", old_schema)
            db = sqlite3.connect(path)
            db.executescript(old_schema)
            db.execute("INSERT INTO messages (id, chat, sender, text) VALUES ('old', 'c1', 'u1', 'old row')")
            db.commit()
            db.close()
            store = Store(path)
            self.addCleanup(store.close)
            old = store.message("old")
            self.assertEqual(old["parts"], [])
            parts = [{"kind": "text", "text": "hello", "block": "paragraph", "block_id": "1"}]
            self.assertTrue(store.add_message({
                "id": "new", "chat": "c1", "position": 2, "type": "POST", "text": "hello",
                "sender": "u2", "at": 1.0, "parts": parts,
            }, "Alice", False))
            self.assertEqual(store.message("new")["parts"], parts)
            self.assertEqual(store.message("old")["parts"], [])

    def test_editing_a_post_clears_stale_parts_and_markdown(self):
        with tempfile.TemporaryDirectory() as tmp:
            store = Store(os.path.join(tmp, "larkx.db"))
            self.addCleanup(store.close)
            stale = [{"kind": "text", "text": "old body", "block": "paragraph", "block_id": "1"}]
            self.assertTrue(store.add_message({
                "id": "ed1", "chat": "c1", "position": 1, "type": "POST", "text": "old body [表情:OK]",
                "sender": "u1", "at": 1.0, "markdown": "**old**", "parts": stale,
            }, "Bob", False))
            self.assertEqual(store.message("ed1")["parts"], stale)
            store.update_message_text("ed1", "new body [表情:OK]")
            row = store.message("ed1")
            self.assertEqual((row["markdown"], row["parts"]), ("", []))
            result = message(FakeConnector(), row, {})
            self.assertEqual(result["text"], "new body 👌")
            self.assertEqual(result["parts"], [
                {"kind": "text", "text": "new body "},
                {"kind": "emoji", "key": "OK", "text": "👌"},
            ])

    def test_add_and_upsert_message_updates_edited_post_content_and_parts(self):
        with tempfile.TemporaryDirectory() as tmp:
            store = Store(os.path.join(tmp, "larkx.db"))
            self.addCleanup(store.close)
            initial = {
                "id": "m_edit", "chat": "c1", "position": 5, "type": "POST",
                "text": "[富文本] Working", "markdown": "[富文本] Working",
                "sender": "u_bot", "at": 100.0, "at_me": False, "at_all": False,
                "media": [], "mentions": [],
                "parts": [{"kind": "text", "text": "Working", "block": "paragraph", "block_id": "1"}],
            }
            self.assertEqual(store.upsert_message(initial, "Bot", False), (True, False))
            first_seq = store.message("m_edit")["seq"]

            # Identical duplicate leaves the row untouched and reports updated=False.
            self.assertEqual(store.upsert_message(dict(initial), "Bot", False), (False, False))

            # In-place edit updates text, markdown, media, mentions, parts, and at_me while keeping seq.
            edited_parts = [
                {"kind": "text", "text": "Done", "marks": ["bold"], "block": "paragraph", "block_id": "1"},
                {"kind": "text", "text": "Final answer for ", "block": "paragraph", "block_id": "2"},
                {"kind": "mention", "text": "@Alice", "user_id": "7001", "block": "paragraph", "block_id": "2"},
            ]
            edited = dict(
                initial,
                text="[富文本] Done\nFinal answer for @Alice",
                markdown="[富文本] Done\n**Final answer** for @Alice",
                media=[{"kind": "image", "key": "img_final"}],
                mentions=[{"id": "7001", "label": "@Alice", "start": 29, "end": 35}],
                parts=edited_parts,
                at_me=True,
            )
            self.assertEqual(store.upsert_message(edited, "Bot", False), (False, True))
            row = store.message("m_edit")
            self.assertEqual(row["seq"], first_seq)
            self.assertEqual(row["text"], edited["text"])
            self.assertEqual(row["markdown"], edited["markdown"])
            self.assertEqual(row["media"], edited["media"])
            self.assertEqual(row["mentions"], edited["mentions"])
            self.assertEqual(row["parts"], edited_parts)
            self.assertTrue(row["at_me"])
            self.assertEqual(len(store.after(0, 10)), 1)
            rendered = message(FakeConnector(), row, {})
            self.assertEqual(rendered["text"], edited["text"])
            self.assertEqual([p["text"] for p in rendered["parts"] if "text" in p],
                             ["Done", "Final answer for ", "@Alice"])

            # add_message preserves its boolean return contract (False on existing row) while updating type/content.
            plain_edit = dict(
                edited, type="TEXT", text="Plain replacement", markdown="",
                media=[], mentions=[], parts=[], at_me=False,
            )
            self.assertFalse(store.add_message(plain_edit, "Bot", False))
            row = store.message("m_edit")
            self.assertEqual(
                (row["type"], row["text"], row["markdown"], row["media"], row["mentions"], row["parts"], row["at_me"]),
                ("TEXT", "Plain replacement", "", [], [], [], False),
            )

            # Cross-chat id collision must not overwrite the stored message.
            self.assertEqual(
                store.upsert_message(dict(plain_edit, chat="c_other", text="Tampered"), "Bot", False),
                (False, False),
            )
            self.assertEqual(store.message("m_edit")["text"], "Plain replacement")

            # Recall updates the flag without erasing retained content, and later edits cannot un-recall it.
            self.assertEqual(
                store.upsert_message(dict(plain_edit, text="", recalled=True), "Bot", False),
                (False, True),
            )
            row = store.message("m_edit")
            self.assertTrue(row["recalled"])
            self.assertEqual(row["text"], "Plain replacement")
            self.assertEqual(
                store.upsert_message(dict(plain_edit, text="After recall", recalled=False), "Bot", False),
                (False, False),
            )
            self.assertEqual(store.message("m_edit")["text"], "Plain replacement")


class FakeConnector:
    def _same_chat_message(self, chat, mid):
        return None


class MessagingPartsTest(unittest.TestCase):
    def row(self, **overrides):
        row = {"id": "m1", "chat": "c1", "position": 5, "at": 1700000000.0, "sender": "u1", "sender_name": "Bob",
               "mine": False, "type": "POST", "text": "[富文本] Weekly\nHello", "media": [], "parts": [],
               "parent": "", "root": ""}
        row.update(overrides)
        return row

    def test_post_structured_parts_translate_images_and_keep_plain_text(self):
        rich = tree(["p"], {
            "p": node(3, children=("t", "emo", "img")),
            "t": node(1, "Hello "),
            "emo": node(10, fields=((1, "THUMBSUP"),)),
            "img": node(2, fields=((4, "img_key"), (7, 640), (8, 320))),
        })
        parts = post_parts(rich, "Weekly")
        text = "[富文本] Weekly\nHello [表情:THUMBSUP]"
        result = message(FakeConnector(), self.row(text=text, media=[{"kind": "image", "key": "img_key"}],
                                                   parts=parts), {})
        self.assertEqual(result["text"], "[富文本] Weekly\nHello 👍")
        image = next(part for part in result["parts"] if part["kind"] == "image")
        self.assertEqual(image, {"kind": "image", "media": "messages/m1/media/0", "width": 640, "height": 320})
        self.assertEqual(next(part for part in result["parts"] if part["kind"] == "emoji"),
                         {"kind": "emoji", "key": "THUMBSUP", "text": "👍", "block": "paragraph", "block_id": "2"})

    def test_old_post_rows_keep_marker_parts_and_media_order(self):
        result = message(FakeConnector(), self.row(
            text="hi [表情:OK] there", media=[{"kind": "image", "key": "k0"}]), {})
        self.assertEqual(result["parts"], [
            {"kind": "text", "text": "hi "},
            {"kind": "emoji", "key": "OK", "text": "👌"},
            {"kind": "text", "text": " there"},
            {"kind": "image", "media": "messages/m1/media/0"},
        ])

    def test_stored_parts_only_apply_to_posts_and_are_bounded_and_validated(self):
        stored = [{"kind": "text", "text": "x", "marks": ["bold", "unknown"], "block": "paragraph", "block_id": "1"}]
        text_row = message(FakeConnector(), self.row(type="TEXT", text="hello", parts=stored), {})
        self.assertEqual(text_row["parts"], [{"kind": "text", "text": "hello"}])
        many = self.row(parts=[{"kind": "text", "text": "x"}] * 450)
        self.assertEqual(len(message(FakeConnector(), many, {})["parts"]), 400)
        invalid = self.row(parts=[
            {"kind": "image", "media_index": 9},
            {"kind": "text", "text": "kept", "block": "nonsense", "list": {"ordered": True, "level": 99}},
            {"kind": "link", "text": "bad", "url": ""},
            {"kind": "emoji", "key": "", "text": "x"},
        ], media=[{"kind": "image", "key": "k0"}])
        parts = message(FakeConnector(), invalid, {})["parts"]
        self.assertEqual(parts[0], {"kind": "text", "text": "kept"})
        self.assertEqual(parts[1], {"kind": "text", "text": "bad"})
        self.assertEqual(parts[-1], {"kind": "image", "media": "messages/m1/media/0"})

    def test_stored_urls_are_validated_as_http(self):
        row = self.row(parts=[
            {"kind": "text", "text": "label", "url": "javascript:alert(1)"},
            {"kind": "link", "text": "click", "url": "javascript:alert(2)"},
            {"kind": "link", "text": "ok", "url": "https://example.com/x"},
        ])
        self.assertEqual(message(FakeConnector(), row, {})["parts"], [
            {"kind": "text", "text": "label"},
            {"kind": "text", "text": "click"},
            {"kind": "link", "text": "ok", "url": "https://example.com/x"},
        ])


if __name__ == "__main__":
    unittest.main()
