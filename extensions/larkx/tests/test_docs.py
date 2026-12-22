"""Tests for Feishu cloud document reading (docs.py, RealBackend, messaging/lark HTTP routes, larkx_read_doc)."""
import http.client
import json
import os
import socket
import sys
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(__file__)), "src"))

from larkx_persona import docs
from larkx_persona.connector import Connector, RpcError
from larkx_persona.fixture import FixtureBackend, ME
from larkx_persona.messaging import LARK_PREFIX, PREFIX, start
from larkx_persona.real import RealBackend
from larkx_persona.store import Store


def _sample_raw_doc(authority=None, partial=False):
    root = "doxcnSample123456"
    return {
        "kind": "docx",
        "token": root,
        "root_id": root,
        "url": "https://team.feishu.cn/docx/" + root,
        "origin": "https://team.feishu.cn",
        "title": "Architecture Plan",
        "owner_name": "Alice",
        "authority": authority if authority is not None else {"copy": True, "export": True},
        "partial": partial,
        "users": {"42": {"name": "Bob"}},
        "blocks": {
            root: {"id": root, "data": {"type": "page", "children": [
                "h1", "p1", "b1", "b2", "o1", "t1", "q1", "cal1", "code1", "div1", "bm1", "img1", "tbl1",
            ]}},
            "h1": {"id": "h1", "data": {"type": "heading2", "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Overview"}, "attribs": {"0": "+8"}},
            }, "children": []}},
            "p1": {"id": "p1", "data": {"type": "text", "text": {
                "apool": {"numToAttrib": {
                    "0": ["bold", "true"],
                    "1": ["link", "https%3A%2F%2Fexample.com%2Fspec"],
                    "2": ["inline-component", json.dumps({"type": "user", "data": {"uid": "42"}})],
                }},
                "initialAttributedTexts": {
                    "text": {"0": "Hi  spec https://example.org/a(1)."},
                    "attribs": {"0": "*0+2+1*2+1*1+4+26"},
                },
            }, "children": []}},
            "b1": {"id": "b1", "data": {"type": "bullet", "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Item A"}, "attribs": {"0": "+6"}},
            }, "children": []}},
            "b2": {"id": "b2", "data": {"type": "bullet", "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Item B"}, "attribs": {"0": "+6"}},
            }, "children": []}},
            "o1": {"id": "o1", "data": {"type": "ordered", "seq": 1, "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Step 1"}, "attribs": {"0": "+6"}},
            }, "children": []}},
            "t1": {"id": "t1", "data": {"type": "todo", "done": True, "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Done item"}, "attribs": {"0": "+9"}},
            }, "children": []}},
            "q1": {"id": "q1", "data": {"type": "quote", "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Quoted note"}, "attribs": {"0": "+b"}},
            }, "children": []}},
            "cal1": {"id": "cal1", "data": {"type": "callout", "emoji_id": "bulb", "children": ["cal1_p"]}},
            "cal1_p": {"id": "cal1_p", "data": {"type": "text", "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "Tip inside callout"}, "attribs": {"0": "+i"}},
            }, "children": []}},
            "code1": {"id": "code1", "data": {"type": "code", "language": "python", "text": {
                "apool": {"numToAttrib": {}},
                "initialAttributedTexts": {"text": {"0": "x = 1\ny = 2"}, "attribs": {"0": "+b"}},
            }, "children": []}},
            "div1": {"id": "div1", "data": {"type": "divider", "children": []}},
            "bm1": {"id": "bm1", "data": {"type": "bookmark", "bookmark": {
                "url": "https://example.com/ref", "title": "Reference", "summary": "Summary",
            }, "children": []}},
            "img1": {"id": "img1", "data": {"type": "image", "image": {
                "token": "imgtok999999", "width": 640, "height": 360, "name": "diagram.png", "caption": "Flow",
            }, "children": []}},
            "tbl1": {"id": "tbl1", "data": {
                "type": "table", "header_row": True, "rows_id": ["r1", "r2"], "columns_id": ["c1", "c2"],
                "cell_set": {
                    "r1c1": {"block_id": "tc11"}, "r1c2": {"block_id": "tc12"},
                    "r2c1": {"block_id": "tc21"}, "r2c2": {"block_id": "tc22"},
                }, "children": ["tc11", "tc12", "tc21", "tc22"],
            }},
            "tc11": {"id": "tc11", "data": {"type": "table_cell", "children": ["tc11_p"]}},
            "tc12": {"id": "tc12", "data": {"type": "table_cell", "children": ["tc12_p"]}},
            "tc21": {"id": "tc21", "data": {"type": "table_cell", "children": ["tc21_p"]}},
            "tc22": {"id": "tc22", "data": {"type": "table_cell", "children": ["tc22_p"]}},
            "tc11_p": {"id": "tc11_p", "data": {"type": "text", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "Key"}, "attribs": {"0": "+3"}}}, "children": []}},
            "tc12_p": {"id": "tc12_p", "data": {"type": "text", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "Val"}, "attribs": {"0": "+3"}}}, "children": []}},
            "tc21_p": {"id": "tc21_p", "data": {"type": "text", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "A"}, "attribs": {"0": "+1"}}}, "children": []}},
            "tc22_p": {"id": "tc22_p", "data": {"type": "text", "text": {"apool": {"numToAttrib": {}}, "initialAttributedTexts": {"text": {"0": "B"}, "attribs": {"0": "+1"}}}, "children": []}},
        },
    }


class DocsParserAndRendererTest(unittest.TestCase):
    def test_parse_doc_url_accepts_trusted_and_rejects_untrusted_or_unsupported(self):
        p = docs.parse_doc_url("http://team.feishu.cn/docx/AbCdEf123456/?from=chat#frag")
        self.assertEqual(p["kind"], "docx")
        self.assertEqual(p["token"], "AbCdEf123456")
        self.assertEqual(p["origin"], "https://team.feishu.cn")
        self.assertEqual(p["url"], "https://team.feishu.cn/docx/AbCdEf123456")

        w = docs.parse_doc_url("https://acme.larkoffice.com/wiki/WikiTok123456")
        self.assertEqual(w["kind"], "wiki")
        d = docs.parse_doc_url("https://acme.larksuite.com/doc/DocTok123456")
        self.assertEqual(d["kind"], "docs")

        for bad in (
            "",
            "javascript:alert(1)",
            "https://evil.example/docx/AbCdEf123456",
            "https://feishu.cn.evil.example/docx/AbCdEf123456",
            "https://user@team.feishu.cn/docx/AbCdEf123456",
            "https://team.feishu.cn:8443/docx/AbCdEf123456",
            "https://team.feishu.cn/docx/short",
            "https://team.feishu.cn/docx/AbCdEf123456/extra",
        ):
            with self.subTest(bad=bad):
                with self.assertRaises(docs.DocError) as ctx:
                    docs.parse_doc_url(bad)
                self.assertEqual(ctx.exception.status, 400)
                self.assertEqual(ctx.exception.code, "DOCUMENT_INVALID_URL")

        for unsup in (
            "https://team.feishu.cn/sheets/SheetTok123456",
            "https://team.feishu.cn/base/BaseTok123456",
            "https://team.feishu.cn/slides/SlideTok123456",
        ):
            with self.subTest(unsup=unsup):
                with self.assertRaises(docs.DocError) as ctx:
                    docs.parse_doc_url(unsup)
                self.assertEqual(ctx.exception.status, 422)
                self.assertEqual(ctx.exception.code, "DOCUMENT_FORMAT_UNSUPPORTED")

    def test_allowed_download_url(self):
        self.assertTrue(docs.is_allowed_download_url("https://internal-api-drive-stream.feishu.cn/space/api/box/x"))
        self.assertTrue(docs.is_allowed_download_url("https://p1-cdn.feishucdn.com/img.png"))
        self.assertTrue(docs.is_allowed_download_url("https://cdn.larksuitecdn.com/img.png"))
        self.assertFalse(docs.is_allowed_download_url("http://p1-cdn.feishucdn.com/img.png"))
        self.assertFalse(docs.is_allowed_download_url("https://feishucdn.com.evil.example/img.png"))
        self.assertFalse(docs.is_allowed_download_url("https://team.feishu.cn:8443/img.png"))

    def test_changeset_ops_and_renderers(self):
        ops = docs.parse_changeset_ops("*0*1|1+a+2")
        self.assertEqual(ops, [(["0", "1"], 10), ([], 2)])

        raw = _sample_raw_doc()
        pm = docs.to_prosemirror_doc(raw)
        self.assertEqual(pm["title"], "Architecture Plan")
        self.assertEqual(pm["outline"], [{"id": "doc-block-h1", "title": "Overview", "level": 2}])
        self.assertEqual(pm["authority"], {"copy": True, "export": True})
        types = [n["type"] for n in pm["content"]["content"]]
        self.assertIn("heading", types)
        self.assertIn("paragraph", types)
        self.assertIn("bulletList", types)
        self.assertIn("orderedList", types)
        self.assertIn("blockquote", types)
        self.assertIn("callout", types)
        self.assertIn("codeBlock", types)
        self.assertIn("horizontalRule", types)
        self.assertIn("bookmark", types)
        self.assertIn("image", types)
        self.assertIn("table", types)
        img = next(n for n in pm["content"]["content"] if n["type"] == "image")
        self.assertTrue(img["attrs"]["src"].startswith("/api/v1/lark/raw/documents/media/imgtok999999?"))

        msg_doc = docs.to_messaging_document(raw)
        self.assertEqual(msg_doc["title"], "Architecture Plan")
        self.assertEqual(msg_doc["permission"], {"copy": True, "export": True})
        kinds = [b["kind"] for b in msg_doc["blocks"]]
        for expected in ("heading", "paragraph", "list", "quote", "callout", "code", "divider", "embed", "image", "table"):
            self.assertIn(expected, kinds)
        msg_img = next(b for b in msg_doc["blocks"] if b["kind"] == "image")
        self.assertTrue(msg_img["image"]["media"].startswith("media/doc/imgtok999999?"))

        md = docs.to_markdown(raw)
        self.assertIn("# Architecture Plan", md)
        self.assertIn("## Overview", md)
        self.assertIn("**Hi**", md)
        self.assertIn("@Bob", md)
        self.assertIn("[spec](<https://example.com/spec>)", md)
        self.assertIn("```python", md)
        self.assertIn("| Key | Val |", md)

    def test_legacy_etherpad_doc_decoder(self):
        cv = {
            "title": "Legacy Notes",
            "apool": {"numToAttrib": {
                "0": ["lmkr", "1"],
                "1": ["heading", "h2"],
                "2": ["bold", "true"],
                "3": ["list", "bullet1"],
            }},
            "initialAttributedText": {
                "text": {"0": "*Heading\nHello world\n*Bullet item"},
                "attribs": {"0": "*0*1+1+8*2+5+7*0*3+1+b"},
            },
        }
        raw = docs.decode_legacy_doc_blocks(cv, "https://team.feishu.cn/docs/doccnLegacy12345", "doccnLegacy12345")
        md = docs.to_markdown(raw, include_title=False)
        self.assertIn("## Heading", md)
        self.assertIn("**Hello** world", md)
        self.assertIn("- Bullet item", md)


@unittest.skipUnless(hasattr(socket, "AF_UNIX"), "Unix socket")
class DocsHttpAndToolTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = os.path.join(self.tmp.name, "api")
        self.backend = FixtureBackend()
        self.c = Connector(self.backend, Store(os.path.join(self.tmp.name, "db")), Mock())
        self.addCleanup(self.c.close)
        self.c.messaging = True
        self.c._begin({"id": ME, "name": "Test"})
        server = start(SimpleNamespace(connector=self.c), self.path)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)

    def _raw(self, full_path, method="GET", status=200):
        conn = http.client.HTTPConnection("local")
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.path)
        with conn.sock:
            conn.request(method, full_path, None, {"X-Persona-Role": "full", "X-Persona-Device": "test"})
            res = conn.getresponse()
            body = res.read()
            self.assertEqual(res.status, status, (full_path, body))
            return res.getheader("Content-Type"), body

    def test_lark_api_and_messaging_document_routes(self):
        doc_url = "https://team.feishu.cn/docx/doxcnExample12345"
        _, body = self._raw(LARK_PREFIX + "raw/documents/read?url=" + doc_url + "&format=json")
        tree = json.loads(body)
        self.assertEqual(tree["title"], "示例设计文档")
        self.assertEqual(tree["content"]["type"], "doc")

        _, body = self._raw(LARK_PREFIX + "raw/documents/read?url=" + doc_url + "&format=markdown")
        md_res = json.loads(body)
        self.assertIn("# 示例设计文档", md_res["markdown"])

        _, body = self._raw(LARK_PREFIX + "raw/documents/reader/info?url=" + doc_url)
        self.assertEqual(json.loads(body)["owner"]["name"], "示例账号")

        ct, img_bytes = self._raw(
            LARK_PREFIX + "raw/documents/media/imgtok123456?document=doxcnExample12345&block=b_img&origin=https%3A%2F%2Fteam.feishu.cn"
        )
        self.assertEqual(ct, "image/png")
        self.assertTrue(img_bytes.startswith(b"\x89PNG"))

        # Export-forbidden blocks format=markdown with 403 DOCUMENT_EXPORT_FORBIDDEN while format=json still works.
        self.backend.read_document = lambda u: _sample_raw_doc(authority={"copy": False, "export": False})
        _, err_body = self._raw(LARK_PREFIX + "raw/documents/read?url=" + doc_url + "&format=markdown", status=403)
        self.assertEqual(json.loads(err_body)["error"]["code"], "DOCUMENT_EXPORT_FORBIDDEN")
        _, ok_body = self._raw(LARK_PREFIX + "raw/documents/read?url=" + doc_url + "&format=json", status=200)
        self.assertFalse(json.loads(ok_body)["authority"]["copy"])

        # Messaging protocol route (/api/v1/messaging/larkx/documents + media/doc/...).
        _, mbody = self._raw(PREFIX + "documents?url=" + doc_url)
        mdoc = json.loads(mbody)
        self.assertEqual(mdoc["title"], "Architecture Plan")
        self.assertEqual(mdoc["permission"], {"copy": False, "export": False})
        ct2, img2 = self._raw(
            PREFIX + "media/doc/imgtok999999?document=doxcnSample123456&block=img1&origin=https%3A%2F%2Fteam.feishu.cn"
        )
        self.assertEqual(ct2, "image/png")
        self.assertTrue(img2.startswith(b"\x89PNG"))

        # POST to /api/v1/lark/* is refused.
        self._raw(LARK_PREFIX + "raw/documents/comments", method="POST", status=404)

        # Signed-out returns 401.
        self.c._signed_in = False
        _, body401 = self._raw(LARK_PREFIX + "raw/documents/read?url=" + doc_url, status=401)
        self.assertEqual(json.loads(body401)["error"]["code"], "AUTH_NOT_SIGNED_IN")

    def test_larkx_read_doc_tool(self):
        doc_url = "https://team.feishu.cn/docx/doxcnExample12345"
        res = self.c.tools_call({"name": "larkx_read_doc", "args": {"url": doc_url, "max_chars": 500}})
        parsed = json.loads(res["text"])
        self.assertEqual(parsed["title"], "示例设计文档")
        self.assertEqual(parsed["kind"], "docx")
        self.assertIn("背景目标", parsed["markdown"])
        self.assertFalse(parsed["truncated"])

        with self.assertRaises(RpcError) as ctx:
            self.c.tools_call({"name": "larkx_read_doc", "args": {"url": "https://evil.example/docx/abc123456789"}})
        self.assertEqual(ctx.exception.code, "document_invalid_url")


class RealBackendDocsTest(unittest.TestCase):
    def _backend(self):
        b = RealBackend.__new__(RealBackend)
        b._auth = SimpleNamespace(cookies={"session": "s1", "csrf_token": "tok1"}, csrf_token="tok1")
        return b

    def test_read_wiki_document_paginates_and_checks_authority(self):
        b = self._backend()
        calls = []

        def fake_get(url, **kwargs):
            calls.append(("GET", url, kwargs))
            r = Mock(status_code=200, headers={})
            if "/space/api/wiki/v2/tree/get_node/" in url:
                r.json.return_value = {"code": 0, "data": {
                    "obj_type": 22, "obj_token": "doxcnReal123456", "space_id": "sp1", "title": "Wiki Doc",
                }}
            elif "cursor=c2" in url:
                r.json.return_value = {"code": 0, "data": {
                    "has_more": False,
                    "block_map": {"b2": {"version": 1, "data": {"type": "text", "text": {
                        "apool": {"numToAttrib": {}},
                        "initialAttributedTexts": {"text": {"0": "Page 2"}, "attribs": {"0": "+6"}},
                    }, "children": []}}},
                }}
            else:
                r.json.return_value = {"code": 0, "data": {
                    "has_more": True, "cursor": "c2",
                    "user_map": {"7": {"name": "Owner"}},
                    "meta_map": {"doxcnReal123456": {"owner_id": "7"}},
                    "block_map": {
                        "doxcnReal123456": {"version": 1, "data": {"type": "page", "children": ["b1", "b2"]}},
                        "b1": {"version": 1, "data": {"type": "text", "text": {
                            "apool": {"numToAttrib": {}},
                            "initialAttributedTexts": {"text": {"0": "Page 1"}, "attribs": {"0": "+6"}},
                        }, "children": []}},
                    },
                }}
            return r

        def fake_post(url, **kwargs):
            calls.append(("POST", url, kwargs))
            r = Mock(status_code=200, headers={})
            r.json.return_value = {"code": 0, "data": {"actions": {"copy": 1, "print": 2, "export": 2}}}
            return r

        fake_requests = SimpleNamespace(
            get=fake_get, post=fake_post, Timeout=TimeoutError, RequestException=OSError,
        )
        with patch.dict(sys.modules, {"requests": fake_requests}):
            raw = b.read_document("https://team.feishu.cn/wiki/WikiTok123456")

        self.assertEqual(raw["title"], "Wiki Doc")
        self.assertEqual(raw["kind"], "wiki")
        self.assertEqual(raw["authority"], {"copy": True, "export": False})
        self.assertEqual(raw["owner_name"], "Owner")
        md = docs.to_markdown(raw, include_title=False)
        self.assertIn("Page 1", md)
        self.assertIn("Page 2", md)
        post_call = next(c for c in calls if c[0] == "POST")
        self.assertEqual(post_call[2]["headers"]["x-csrftoken"], "tok1")

    def test_download_doc_image_strips_cookies_on_cdn_redirect(self):
        b = self._backend()
        seen = []

        def fake_get(url, **kwargs):
            seen.append((url, kwargs.get("cookies")))
            if "team.feishu.cn" in url:
                r = Mock(status_code=302, headers={"location": "https://p1.feishucdn.com/obj/pic.png"})
                return r
            r = Mock(status_code=200, headers={"content-type": "image/png"})
            r.iter_content.return_value = [b"\x89PNG\r\n\x1a\n" + b"\x00" * 16]
            return r

        fake_requests = SimpleNamespace(get=fake_get, RequestException=OSError)
        with patch.dict(sys.modules, {"requests": fake_requests}):
            mime, data = b.download_doc_image("imgtok1234", "doxcn12345678", "blk1", "https://team.feishu.cn")

        self.assertEqual(mime, "image/png")
        self.assertTrue(data.startswith(b"\x89PNG"))
        self.assertEqual(seen[0][1], {"session": "s1", "csrf_token": "tok1"})
        self.assertIsNone(seen[1][1])


if __name__ == "__main__":
    unittest.main()
