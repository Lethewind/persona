"""R3 appendix A, items 1-25: attachment parsing/privacy, v2 storage, download safety/cache and deeplinks.

All upstream data is synthetic.  The CDN is a loopback server started by the test; only explicitly added loopback
origins are allowed by the downloader, mirroring the separate explicit base_url/mock configuration.
"""
import base64
import hashlib
import http.server
import json
import os
import re
import shutil
import socket
import sqlite3
import tempfile
import threading
import time
import unittest
import urllib.parse
from concurrent.futures import ThreadPoolExecutor

from helpers import Case, fast_client, mock_server
from mock_server import card, human, reply
from traelite_persona import attachments as att
from traelite_persona import normalizer as norm
from traelite_persona.store import Store
from traelite_persona.trae_http import UpstreamError
from traelite_persona.wire import RpcError

DM = "7300000000000000000"
MAIN = "7200000000000000011"
AGENT = "6100000000000000001"
GET_URL = "/api/coze_claw/resource/get_url"
MSG_LIST = "/api/coze_claw/message/list"
ORG = "https://lite.trae.cn"
PNG = b"\x89PNG\r\n\x1a\n" + b"r3-png-body" * 8


class _CdnHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_GET(self):
        parsed = urllib.parse.urlsplit(self.path)
        with self.server.lock:
            self.server.requests.append({"path": self.path, "headers": {k.lower(): v for k, v in self.headers.items()}})
            spec = self.server.routes.get(parsed.path)
        if spec is None:
            spec = {"status": 404, "body": b"missing"}
        if callable(spec):
            spec = spec()
        if spec.get("delay"):
            time.sleep(spec["delay"])
        status = int(spec.get("status", 200))
        body = spec.get("body", b"")
        headers = spec.get("headers") or {}
        self.send_response(status)
        for k, v in headers.items():
            self.send_header(k, v)
        location = spec.get("location")
        if location:
            self.send_header("Location", location)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if spec.get("chunked"):
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()
            for i in range(0, len(body), 97):
                chunk = body[i:i + 97]
                try:
                    self.wfile.write(("%x\r\n" % len(chunk)).encode() + chunk + b"\r\n")
                    self.wfile.flush()
                except (BrokenPipeError, ConnectionResetError):
                    return
            try:
                self.wfile.write(b"0\r\n\r\n")
                self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError):
                pass
            return
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        try:
            self.wfile.write(body)
            self.wfile.flush()
        except (BrokenPipeError, ConnectionResetError):
            pass


class Cdn:
    def __init__(self):
        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _CdnHandler)
        self.httpd.daemon_threads = True
        self.httpd.lock = threading.Lock()
        self.httpd.requests = []
        self.httpd.routes = {}
        self.port = self.httpd.server_address[1]
        self.origin = "http://127.0.0.1:%d" % self.port
        self.thread = None

    def start(self):
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()
        return self

    def stop(self):
        self.httpd.shutdown()
        self.httpd.server_close()

    def set(self, path, body=b"", status=200, headers=None, chunked=False, location=None, delay=0):
        self.httpd.routes[path] = {"body": body, "status": status, "headers": headers or {}, "chunked": chunked,
                                   "location": location, "delay": delay}

    def calls(self, path=None):
        with self.httpd.lock:
            return [r for r in self.httpd.requests if path is None
                    or urllib.parse.urlsplit(r["path"]).path == path]

    @property
    def requests(self):
        return self.httpd.requests

    def url(self, path, sign="SIGNED-CDN"):
        return self.origin + path + ("?sign=" + sign if sign else "")


class R3Matrix(Case):
    def setUp(self):
        super().setUp()
        self.cdn = Cdn().start()
        self.addCleanup(self.cdn.stop)
        self.login()
        self.round()
        self.w = self.mock.world
        self.conn.attachments.allow_origins.add(self.cdn.origin)
        self.url_map = {}
        self.get_url_bodies = []

        def get_url(body, org, headers):
            self.get_url_bodies.append(body)
            uri = (body.get("uris") or [""])[0]
            path = self.url_map.get(uri, "/file.png")
            return 0, {"urls": [self.cdn.url(path)]}

        self.mock.routes[GET_URL] = get_url

    # helpers

    def raw_file(self, mid=None, name="报告.png", uri="u/1", size=None, extra=None, signed=True):
        f = {"file_name": name, "file_url": "https://files.example.invalid/%s?sign=FILESECRET&x-expires=9" % name,
             "thumb_url": "https://files.example.invalid/thumb?X-Tos-Signature=THUMBSECRET", "is_reference": 0}
        if uri is not None:
            f["file_uri"] = uri
        if size is not None:
            f["size"] = size
        if extra:
            f.update(extra)
        return reply(self.w.tick(), AGENT, "示例助手A", "附件说明", files=[f], mid=mid)

    def ingest(self, raw, gid=DM):
        g = dict(self.conn.store.group(self.conn.account, gid))
        rows, _, _ = self.conn.syncer._store_page(g, [raw], "live")
        with self.conn.store.tx() as db:
            self.conn.store.insert_messages(db, self.conn.account, gid, rows, "live", self.clock())
        return norm.parse_message(raw)

    def add_and_ingest(self, raw, gid=DM):
        self.w.add(gid, raw)
        return self.ingest(raw, gid)

    def one_attachment(self, parsed):
        rows = [a for a in parsed["attachments"] if a["source"] == "file"]
        self.assertEqual(len(rows), 1)
        return rows[0]

    def cdn_png(self, path="/file.png", body=PNG, status=200):
        self.cdn.set(path, body, status=status, headers={"Content-Type": "image/png"})

    def call(self, name, **args):
        return self.conn.tools_call({"name": name, "args": args})

    def assert_no_signed_bytes(self, blob):
        low = blob.lower()
        for marker in (b"sign=", b"x-tos-signature", b"x-amz-credential"):
            self.assertNotIn(marker, low)
        for secret in (b"FILESECRET", b"THUMBSECRET", b"MARKDOWNSECRET", b"HTMLSECRET", b"AMZCRED"):
            self.assertNotIn(secret, blob)

    # 1 parsing and privacy

    def test_a01_names_null_long_paths_controls_and_duplicates(self):
        raw = reply(101, AGENT, "A", "files", files=[
            None, {}, {"file_name": "x" * 220 + ".png"}, {"file_name": "C:\\Drive\\a.png"},
            {"file_name": "/unix/path/b.pdf"}, {"file_name": "bad\x00name.txt"},
            {"file_name": "same.png", "file_uri": "u/same"}, {"file_name": "same.png", "file_uri": "u/same"}])
        m = norm.parse_message(raw)
        self.assertIsNotNone(m)
        names = [a["name"] for a in m["attachments"]]
        self.assertIn("附件", names)
        self.assertIn("a.png", names)
        self.assertIn("b.pdf", names)
        self.assertIn("badname.txt", names)
        self.assertTrue(all(len(n) <= 120 for n in names))
        self.assertTrue(all("/" not in n and "\\" not in n and "\x00" not in n for n in names))
        # The duplicate URI has one stable key; the store collapses it to one row.
        same = [a for a in m["attachments"] if a["name"] == "same.png"]
        self.assertEqual(len({a["key"] for a in same}), 1)

    def test_a02_classification_ignores_review_and_cvs_keeps_artifacts_metadata(self):
        files = [
            {"file_name": "a.png"}, {"file_name": "b.jpg"}, {"file_name": "c.webp"}, {"file_name": "d.pdf"},
            {"file_name": "e.mp4"}, {"file_name": "f.mp3"}, {"file_name": "g.html"}, {"file_name": "h.cvp"},
            {"file_name": "i.cvs"}, {"file_name": "review.png", "file_extra_type": "video_review_screenshot"},
            {"file_name": "coze_video_review_x.png"}]
        m = norm.parse_message(reply(102, AGENT, "A", "kinds", files=files))
        by_name = {a["name"]: a for a in m["attachments"]}
        self.assertEqual(by_name["a.png"]["kind"], "image")
        self.assertTrue(by_name["a.png"]["downloadable"])
        self.assertTrue(by_name["d.pdf"]["downloadable"])
        self.assertEqual(by_name["e.mp4"]["kind"], "video")
        self.assertFalse(by_name["e.mp4"]["downloadable"])
        self.assertEqual(by_name["f.mp3"]["kind"], "audio")
        self.assertFalse(by_name["f.mp3"]["downloadable"])
        self.assertEqual(by_name["g.html"]["kind"], "artifact")
        self.assertFalse(by_name["g.html"]["downloadable"])
        self.assertEqual(by_name["h.cvp"]["kind"], "artifact")
        self.assertNotIn("i.cvs", by_name)
        self.assertNotIn("review.png", by_name)
        self.assertNotIn("coze_video_review_x.png", by_name)

    def test_a03_only_file_uri_is_persisted_and_output_never_reads_locator(self):
        raw = self.raw_file(mid="msg-a03", uri="internal/object/a03")
        parsed = self.add_and_ingest(raw)
        a = self.one_attachment(parsed)
        self.assertNotIn("file_uri", a)
        self.assertNotIn("file_url", a)
        cols = {r[1] for r in self.conn.store.db.execute("PRAGMA table_info(attachments)")}
        self.assertFalse({"file_url", "thumb_url", "file_uri"} & cols)
        self.assertEqual(self.conn.store.locator(self.conn.account, DM, a["message_id"], a["key"]),
                         "internal/object/a03")
        out = json.dumps(self.conn._message_item(
            dict(self.conn.store.one("SELECT * FROM messages WHERE message_id='msg-a03'")),
            self.conn.store.group(self.conn.account, DM),
            self.conn.store.attachments_for_owners(self.conn.account, ["msg-a03"])), ensure_ascii=False)
        self.assertNotIn("internal/object/a03", out)
        self.assertNotIn("FILESECRET", out)

    def test_a04_reference_files_expand_one_layer_and_dedupe_by_original_id_and_key(self):
        ref = {"id": "orig:message:1", "create_time": "1797000000001", "conversation_id": "conv:ref",
               "files": [{"file_name": "ref.png", "file_uri": "u/ref"},
                         {"file_name": "ref.png", "file_uri": "u/ref"},
                         {"file_name": "nested.png", "file_uri": "u/nested",
                          "reference_message": {"id": "deep", "files": [{"file_name": "deep.png"}]}}]}
        raw = reply(104, AGENT, "A", "quoted")
        raw["reference_message"] = ref
        m = norm.parse_message(raw)
        refs = [a for a in m["attachments"] if a["is_reference"]]
        self.assertEqual(len(refs), 2)
        self.assertTrue(all(a["message_id"] == "orig:message:1" for a in refs))
        self.assertTrue(all(a["ref"].startswith("m:orig:message:1:") for a in refs))
        self.assertFalse(any(a["name"] == "deep.png" for a in m["attachments"]))

    def test_a05_signed_markdown_and_html_urls_are_stripped(self):
        md = ("看 ![图](https://cdn.example.invalid/a.png?sign=MARKDOWNSECRET) 和 "
              "[链接](https://x.example/y?X-Amz-Credential=AMZCRED&z=1) "
              "[普通](https://lite.trae.cn/project/1?x=1) javascript:alert(1) "
              "data:text/html,bad file:///etc/passwd https://x.example/raw?sign=MARKDOWNSECRET")
        m = norm.parse_message(reply(105, AGENT, "A", md))
        encoded = json.dumps(m, ensure_ascii=False)
        for bad in ("MARKDOWNSECRET", "AMZCRED", "sign=", "X-Amz-Credential", "javascript:", "data:text/html",
                    "file:///etc/passwd"):
            self.assertNotIn(bad, encoded)
        self.assertIn("[图片：图]", m["text"])
        self.assertEqual(len([a for a in m["attachments"] if a["source"] == "inline"]), 1)
        human_html = ('<p>人类 <a href="https://x.example/?sign=HTMLSECRET">链接</a>'
                      '<img src="https://cdn.example.invalid/h.png?X-Tos-Signature=HTMLSECRET" alt="h"></p>')
        h = norm.parse_message(human(106, human_html))
        self.assertNotIn("HTMLSECRET", json.dumps(h, ensure_ascii=False))
        self.assertNotIn("sign=", h["text"].lower())
        self.assertIn("[图片：h]", h["text"])

    def test_a06_pending_ids_and_at_never_borrows_interrupt_id(self):
        raw = card(107, AGENT, "A", "int-a06", "确认", "执行吗？")
        raw["conversation_id"] = "conv:a06"
        raw["task_id"] = "task-a06"
        m = norm.parse_message(raw)
        p = m["pending"][0]
        self.assertEqual((p["interrupt_id"], p["question_id"], p["conversation_id"], p["task_id"]),
                         ("int-a06", "q-int-a06", "conv:a06", "task-a06"))
        self.assertEqual(p["turn_id"], "turn-1")
        self.add_and_ingest(raw)
        self.w.set_at(DM, raw["id"])
        self.clock.advance(61)
        self.conn.syncer.index(projects=False)
        self.conn.syncer.update_pending({DM})
        row = self.conn.store.one("SELECT * FROM agent_pending WHERE message_id=?", (raw["id"],))
        self.assertIsNotNone(row)
        self.assertEqual(row["source"], "at")
        self.assertEqual(row["interrupt_id"], "")
        self.assertEqual(row["question_id"], "")

    # storage

    def test_a07_v1_migration_preserves_rows_and_is_repeatable(self):
        directory = tempfile.mkdtemp(prefix="traelite-v1-")
        self.addCleanup(shutil.rmtree, directory, True)
        path = os.path.join(directory, "v1.db")
        s = Store(path)
        now = self.clock()
        s.db.execute("INSERT INTO groups(account_id,group_id,title,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?)",
                     ("acct", "g1", "保留群", now, now))
        s.db.execute("INSERT INTO messages(account_id,scope,group_id,message_id,text,sent_at_ms,created_at_ms) "
                     "VALUES('acct','group','g1','m1','旧消息',?,?)", (now, now))
        s.db.execute("INSERT INTO messages(account_id,scope,group_id,message_id,text,sent_at_ms,created_at_ms) "
                     "VALUES('acct','group','g1','m2','旧图 ![x](https://cdn.example/?sign=LEGACYSIGN)',?,?)",
                     (now + 1, now + 1))
        s.db.execute("INSERT INTO agents(account_id,agent_id,created_at_ms,updated_at_ms) VALUES('acct','a1',?,?)",
                     (now, now))
        s.db.execute("INSERT INTO agent_pending(account_id,agent_id,request_id,requested_at_ms,first_seen_at_ms,"
                     "last_seen_at_ms) VALUES('acct','a1','r1',?,?,?)", (now, now, now))
        s.set_cursor(s.db, "acct", "group:g1:live", "live", now, cursor="123", watermark_at_ms=123)
        s.close()
        con = sqlite3.connect(path)
        # Rebuild the 0.1.0 pending table instead of DROP COLUMN: older SQLite versions lack it.
        con.executescript("""
ALTER TABLE agent_pending RENAME TO agent_pending_v2;
CREATE TABLE agent_pending (
  account_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  request_id TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT 'at' CHECK (source IN ('at', 'card')),
  group_id TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  requested_at_ms INTEGER NOT NULL,
  expires_at_ms INTEGER NOT NULL DEFAULT 0,
  url TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending', 'resolved', 'expired', 'dismissed')),
  missing_rounds INTEGER NOT NULL DEFAULT 0,
  first_seen_at_ms INTEGER NOT NULL,
  last_seen_at_ms INTEGER NOT NULL,
  resolved_at_ms INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (account_id, agent_id, request_id),
  FOREIGN KEY (account_id, agent_id) REFERENCES agents (account_id, agent_id) ON DELETE CASCADE
);
INSERT INTO agent_pending(account_id,agent_id,request_id,source,group_id,message_id,kind,title,detail,
  requested_at_ms,expires_at_ms,url,status,missing_rounds,first_seen_at_ms,last_seen_at_ms,resolved_at_ms)
SELECT account_id,agent_id,request_id,source,group_id,message_id,kind,title,detail,requested_at_ms,
  expires_at_ms,url,status,missing_rounds,first_seen_at_ms,last_seen_at_ms,resolved_at_ms
FROM agent_pending_v2;
DROP TABLE agent_pending_v2;
PRAGMA user_version=1;
""")
        con.commit()
        con.close()
        s2 = Store(path)
        self.assertEqual(s2.one("PRAGMA user_version")[0], 2)
        self.assertEqual(s2.one("SELECT title FROM groups WHERE group_id='g1'")[0], "保留群")
        self.assertEqual(s2.one("SELECT text FROM messages WHERE message_id='m1'")[0], "旧消息")
        self.assertNotIn("LEGACYSIGN", s2.one("SELECT text FROM messages WHERE message_id='m2'")[0])
        self.assertNotIn("sign=", s2.one("SELECT text FROM messages WHERE message_id='m2'")[0].lower())
        self.assertEqual(s2.one("SELECT COUNT(*) FROM agent_pending")[0], 1)
        self.assertEqual(s2.one("SELECT interrupt_id FROM agent_pending WHERE request_id='r1'")[0], "")
        self.assertEqual(s2.cursor("acct", "group:g1:live")["cursor"], "123")
        s2.db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        legacy_bytes = b""
        for suffix in ("", "-wal"):
            if os.path.exists(path + suffix):
                with open(path + suffix, "rb") as f:
                    legacy_bytes += f.read()
        self.assertNotIn(b"LEGACYSIGN", legacy_bytes)
        self.assertNotIn(b"sign=", legacy_bytes.lower())
        s2.close()
        s3 = Store(path)
        self.assertEqual(s3.one("PRAGMA user_version")[0], 2)
        self.assertEqual(s3.one("SELECT COUNT(*) FROM messages")[0], 2)
        s3.close()

    def test_a08_replay_keeps_message_and_ordinal_but_updates_name_size_and_uri(self):
        raw = self.raw_file(mid="msg-a08", name="old.png", uri=None, size=11)
        first = self.add_and_ingest(raw)
        a1 = self.one_attachment(first)
        raw["files"][0].update({"file_uri": "u/a08", "file_name": "new.png", "size": 22})
        self.ingest(raw)
        self.ingest(raw)
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM messages WHERE message_id='msg-a08'")[0], 1)
        rows = self.conn.store.all("SELECT * FROM attachments WHERE owner_message_id='msg-a08'")
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["key"], a1["key"])
        self.assertEqual(rows[0]["name"], "new.png")
        self.assertEqual(rows[0]["size"], 22)
        self.assertEqual(self.conn.store.locator(self.conn.account, DM, "msg-a08", a1["key"]), "u/a08")
        raw["files"][0].pop("file_uri")
        self.ingest(raw)
        self.assertEqual(self.conn.store.locator(self.conn.account, DM, "msg-a08", a1["key"]), "u/a08")

    def test_a09_retention_deletes_attachment_rows_and_startup_sweeps_orphan_cache(self):
        raw = self.add_and_ingest(self.raw_file(mid="msg-a09", uri="u/a09"))
        a = self.one_attachment(raw)
        ack = self.conn.store.max_seq(self.conn.account)
        self.conn.store.set_meta("archive_ack_seq:" + self.conn.account, str(ack))
        self.clock.advance(40 * 86400)
        self.conn.syncer.cleanup()
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM attachments WHERE message_id=?",
                                             (a["message_id"],))[0], 0)
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM attachment_locators WHERE message_id=?",
                                             (a["message_id"],))[0], 0)
        directory = att._ensure_cache_dir(self.conn.store.path)
        orphan = os.path.join(directory, hashlib.sha256(b"orphan").hexdigest() + ".bin")
        with open(orphan, "wb") as f:
            f.write(b"orphan")
        part = os.path.join(directory, ".part-crash")
        with open(part, "wb") as f:
            f.write(b"x")
        att.cleanup_cache(self.conn.store, self.clock())
        self.assertFalse(os.path.exists(orphan))
        self.assertFalse(os.path.exists(part))

    def test_a10_new_database_and_wal_and_outputs_have_no_signature_bytes(self):
        md = "![m](https://cdn.example.invalid/m.png?sign=MARKDOWNSECRET&X-Tos-Signature=TOSSECRET)"
        self.add_and_ingest(reply(110, AGENT, "A", md))
        html = '<a href="https://x.example/?X-Amz-Credential=AMZCRED">x</a><img src="https://x/?sign=HTMLSECRET">'
        self.add_and_ingest(human(111, html))
        self.conn.store.db.execute("PRAGMA wal_checkpoint(FULL)")
        disk = b""
        for root, _, names in os.walk(self.dir):
            for name in names:
                with open(os.path.join(root, name), "rb") as f:
                    disk += f.read()
        self.assert_no_signed_bytes(disk)
        outputs = [json.dumps(self.conn.inbox_collect({}), ensure_ascii=False),
                   json.dumps(self.conn.archive_changes({"cursor": "", "limit": 500}), ensure_ascii=False),
                   json.dumps(self.conn.status({}), ensure_ascii=False),
                   self.call("traelite_messages", group_id=DM)["text"],
                   self.call("traelite_pending")["text"],
                   json.dumps(self.conn.thread_page({"thread": "u:%s:g:%s" % (self.conn.hash, DM)}),
                              ensure_ascii=False), "\n".join(self.hub.lines)]
        self.assert_no_signed_bytes("\n".join(outputs).encode())

    # download and cache

    def test_a11_get_url_body_response_business_error_and_empty_url(self):
        client = self.conn.syncer.client
        self.url_map["u/a11"] = "/a11.png"
        self.assertEqual(client.get_url("u/a11"), self.cdn.url("/a11.png"))
        self.assertEqual(self.get_url_bodies[-1], {"uris": ["u/a11"]})
        self.mock.faults.append((GET_URL, {"body": {"code": 12345, "msg": "x"}}))
        with self.assertRaises(UpstreamError) as cm:
            client.get_url("u/a11")
        self.assertEqual(cm.exception.kind, "api")
        self.mock.routes[GET_URL] = lambda body, org, h: (0, {"urls": [""]})
        with self.assertRaises(UpstreamError) as cm:
            client.get_url("u/a11")
        self.assertEqual(cm.exception.kind, "changed")

    def test_a12_403_resigns_once_then_expired(self):
        raw = self.add_and_ingest(self.raw_file(mid="msg-a12", uri="u/a12"))
        ref = self.one_attachment(raw)["ref"]
        self.cdn.set("/one.png", b"no", status=403)
        self.cdn_png("/two.png")
        calls = {"n": 0}

        def rotate(body, org, h):
            self.get_url_bodies.append(body)
            calls["n"] += 1
            path = "/one.png" if calls["n"] == 1 else "/two.png"
            return 0, {"urls": [self.cdn.url(path, "SIG%d" % calls["n"])]}

        self.mock.routes[GET_URL] = rotate
        out = self.conn.thread_media({"ref": ref})
        self.assertEqual(base64.b64decode(out["data"]), PNG)
        self.assertEqual(calls["n"], 2)
        self.assertEqual([urllib.parse.urlsplit(x["path"]).path for x in self.cdn.calls()], ["/one.png", "/two.png"])
        raw2 = self.add_and_ingest(self.raw_file(mid="msg-a12b", uri="u/a12b"))
        ref2 = self.one_attachment(raw2)["ref"]
        self.cdn.set("/bad.png", b"no", status=403)

        def always_bad(body, org, h):
            self.get_url_bodies.append(body)
            return 0, {"urls": [self.cdn.url("/bad.png")]}

        self.mock.routes[GET_URL] = always_bad
        before = len(self.get_url_bodies)
        with self.assertRaises(att.AttachmentError) as cm:
            self.conn.attachments.media(ref2, att.THREAD_MEDIA_BYTES)
        self.assertEqual(cm.exception.code, "expired")
        self.assertEqual(len(self.get_url_bodies) - before, 2)
        for req in self.cdn.requests:
            self.assertNotIn("cookie", req["headers"])
            self.assertNotIn("x-coze-account", req["headers"])
            self.assertNotIn("referer", req["headers"])

    def test_a13_missing_uri_backchecks_cursor_plus_minus_1000_exact_id_and_rate_limits(self):
        raw = self.raw_file(mid="msg-a13", uri=None)
        parsed = self.add_and_ingest(raw)
        a = self.one_attachment(parsed)
        raw["files"][0]["file_uri"] = "u/a13-found"
        self.url_map["u/a13-found"] = "/found.png"
        self.cdn_png("/found.png")
        at = int(raw["create_time"])
        self.mock.reset_log()
        out = self.conn.archive_media({"ref": a["ref"]})
        self.assertEqual(base64.b64decode(out["data"]), PNG)
        bodies = [b for _, _, b in self.mock.calls(MSG_LIST)]
        mine = [b for b in bodies if b.get("session_id") == DM and b.get("cursor") in (str(at + 1000), str(at - 1000))]
        self.assertEqual({(b["cursor"], b["asc_mode"]) for b in mine},
                         {(str(at + 1000), False), (str(at - 1000), True)})
        self.assertEqual(self.conn.store.locator(self.conn.account, DM, a["message_id"], a["key"]), "u/a13-found")
        missing = self.raw_file(mid="msg-a13-missing", uri=None)
        missing_parsed = self.ingest(missing)  # stored but deliberately absent from the mock message pages
        ref = self.one_attachment(missing_parsed)["ref"]
        with self.assertRaises(att.AttachmentError) as cm:
            self.conn.attachments.media(ref, att.THREAD_MEDIA_BYTES)
        self.assertEqual(cm.exception.code, "message_not_found")
        count = len([b for _, _, b in self.mock.calls(MSG_LIST) if b.get("session_id") == DM])
        with self.assertRaises(att.AttachmentError):
            self.conn.attachments.media(ref, att.THREAD_MEDIA_BYTES)
        self.assertEqual(len([b for _, _, b in self.mock.calls(MSG_LIST) if b.get("session_id") == DM]), count)

    def test_a14_content_length_and_chunked_oversize_stop_without_temp_files(self):
        pdf = b"%PDF-1.4\n" + b"x" * 4096
        for i, (name, chunked) in enumerate((("len.pdf", False), ("chunk.pdf", True))):
            mid = "msg-a14-%d" % i
            uri = "u/a14-%d" % i
            parsed = self.add_and_ingest(self.raw_file(mid=mid, name=name, uri=uri))
            a = self.one_attachment(parsed)
            path = "/%s" % name
            self.url_map[uri] = path
            self.cdn.set(path, pdf, chunked=chunked, headers={"Content-Type": "application/pdf"})
            with self.assertRaises(att.AttachmentError) as cm:
                self.conn.attachments.ensure(a["ref"], most=1024)
            self.assertEqual(cm.exception.code, "too_large")
        directory = att.cache_dir_for(self.conn.store.path)
        self.assertEqual([n for n in os.listdir(directory) if n.startswith(".part-")], [])
        self.assertEqual(self.conn.store.one("SELECT COUNT(*) FROM attachment_cache")[0], 0)

    def test_a15_extension_magic_active_content_executables_and_ooxml(self):
        cases = [
            ("fake.png", b"%PDF-1.4\nnot png", "image/png", "unsupported_type"),
            ("fake.pdf", PNG, "application/pdf", "unsupported_type"),
            ("evil.png", b"<html><script>alert(1)</script></html>", "text/html", "unsupported_type"),
            ("evil.svg", b"<svg/>", "image/svg+xml", "not_downloadable"),
            ("evil.js", b"alert(1)", "text/javascript", "not_downloadable"),
            ("evil.exe", b"MZ" + b"x" * 64, "application/octet-stream", "not_downloadable"),
            ("pseudo.png", b"not an image", "image/png", "unsupported_type"),
        ]
        for i, (name, body, ctype, want) in enumerate(cases):
            mid = "msg-a15-%d" % i
            uri = "u/a15-%d" % i
            parsed = self.add_and_ingest(self.raw_file(mid=mid, name=name, uri=uri))
            a = self.one_attachment(parsed)
            self.url_map[uri] = "/a15-%d" % i
            self.cdn.set("/a15-%d" % i, body, headers={"Content-Type": ctype})
            with self.assertRaises(att.AttachmentError) as cm:
                self.conn.attachments.ensure(a["ref"], att.MAX_FILE_BYTES)
            self.assertEqual(cm.exception.code, want, name)
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a15-ooxml", name="ok.xlsx", uri="u/a15-xlsx"))
        a = self.one_attachment(parsed)
        self.url_map["u/a15-xlsx"] = "/ok.xlsx"
        self.cdn.set("/ok.xlsx", b"PK\x03\x04" + b"not-unzipped",
                     headers={"Content-Type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"})
        out = self.conn.attachments.ensure(a["ref"], att.MAX_FILE_BYTES)
        self.assertEqual(out["size"], len(b"PK\x03\x04" + b"not-unzipped"))

    def test_a16_host_validation_redirect_recheck_and_no_cookie(self):
        api = "https://lite.trae.cn"
        for url in ("https://evil.example/x", "http://127.0.0.1:9/x", "http://localhost/x",
                    "https://10.0.0.1/x", "https://user:pass@static.traecn.site/x", "file:///etc/passwd"):
            with self.assertRaises(att.AttachmentError, msg=url) as cm:
                att.validate_download_url(url, api)
            self.assertEqual(cm.exception.code, "host_not_allowed")
        att.validate_download_url("https://static.traecn.site/a.png", api, resolve=False)
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a16", uri="u/a16"))
        ref = self.one_attachment(parsed)["ref"]
        self.url_map["u/a16"] = "/redir.png"
        self.cdn.set("/redir.png", status=302, location="https://evil.example/final.png")
        with self.assertRaises(att.AttachmentError) as cm:
            self.conn.attachments.media(ref, att.THREAD_MEDIA_BYTES)
        self.assertEqual(cm.exception.code, "host_not_allowed")
        other = Cdn().start()
        self.addCleanup(other.stop)
        self.conn.attachments.allow_origins.add(other.origin)
        self.cdn.set("/cross.png", status=302, location=other.origin + "/final.png")
        self.url_map["u/a16"] = "/cross.png"
        with self.assertRaises(att.AttachmentError) as cm:
            self.conn.attachments.media(ref, att.THREAD_MEDIA_BYTES)
        self.assertEqual(cm.exception.code, "redirect_cross_origin")
        self.cdn_png("/ok.png")
        self.url_map["u/a16"] = "/ok.png"
        self.conn.attachments.media(ref, att.THREAD_MEDIA_BYTES)
        req = self.cdn.calls("/ok.png")[0]["headers"]
        self.assertNotIn("cookie", req)
        self.assertNotIn("x-coze-account", req)
        self.assertNotIn("referer", req)

    def test_a17_private_dirs_path_traversal_symlink_and_sha256(self):
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a17", name="ok.png", uri="u/a17"))
        a = self.one_attachment(parsed)
        self.cdn_png("/a17.png")
        self.url_map["u/a17"] = "/a17.png"
        directory = att._ensure_cache_dir(self.conn.store.path)
        self.assertEqual(os.stat(directory).st_mode & 0o777, 0o700)
        ref_hash = hashlib.sha256(a["ref"].encode()).hexdigest()
        final = os.path.join(directory, ref_hash + ".bin")
        victim = os.path.join(self.dir, "victim.txt")
        with open(victim, "wb") as f:
            f.write(b"do-not-follow")
        os.symlink(victim, final)
        out = self.conn.attachments.ensure(a["ref"], att.MAX_FILE_BYTES)
        st = os.lstat(final)
        self.assertFalse(os.path.islink(final))
        self.assertEqual(st.st_mode & 0o777, 0o600)
        self.assertEqual(out["sha256"], hashlib.sha256(PNG).hexdigest())
        with open(victim, "rb") as f:
            self.assertEqual(f.read(), b"do-not-follow")
        with self.assertRaises(att.AttachmentError) as cm:
            att.parse_ref("m:msg:../../x")
        self.assertEqual(cm.exception.code, "invalid_ref")
        self.assertEqual([n for n in os.listdir(directory) if n.startswith(".part-")], [])

    def test_a18_single_flight_rate_limit_ttl_lru_and_restart_sweep(self):
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a18", name="slow.png", uri="u/a18"))
        ref = self.one_attachment(parsed)["ref"]
        self.cdn.set("/slow.png", PNG, delay=0.2)
        self.url_map["u/a18"] = "/slow.png"
        with ThreadPoolExecutor(max_workers=8) as pool:
            results = list(pool.map(lambda _: self.conn.attachments.media(ref, att.THREAD_MEDIA_BYTES), range(8)))
        self.assertTrue(all(base64.b64decode(r[1]) == PNG for r in results))
        self.assertEqual(len(self.cdn.calls("/slow.png")), 1)
        self.assertEqual(len(self.get_url_bodies), 1)
        self.conn.attachments._downloads = []
        for _ in range(60):
            self.conn.attachments._take_download_slot()
        with self.assertRaises(att.AttachmentError) as cm:
            self.conn.attachments._take_download_slot()
        self.assertEqual(cm.exception.code, "rate_limited")
        # TTL and LRU use sparse files: sizes are real to stat, disk use is not 130 MiB of writes.
        for r in self.conn.store.cache_rows():
            try:
                os.unlink(os.path.join(att.cache_dir_for(self.conn.store.path), r["path"]))
            except OSError:
                pass
        self.conn.store.db.execute("DELETE FROM attachment_cache")
        directory = att._ensure_cache_dir(self.conn.store.path)
        now = self.clock()

        def cache_file(label, size, used):
            rh = hashlib.sha256(label.encode()).hexdigest()
            name = rh + ".bin"
            with open(os.path.join(directory, name), "wb") as f:
                f.truncate(size)
            self.conn.store.upsert_cache(rh, name, size, "application/octet-stream", "", now)
            self.conn.store.db.execute("UPDATE attachment_cache SET last_used_at_ms=? WHERE ref_hash=?", (used, rh))
            return rh, os.path.join(directory, name)

        ttl_rh, ttl_path = cache_file("ttl", 10, now - 25 * 3600 * 1000)
        old_rh, old_path = cache_file("old", 65 << 20, now - 2 * 3600 * 1000)
        new_rh, new_path = cache_file("new", 65 << 20, now - 3600 * 1000)
        att.cleanup_cache(self.conn.store, now)
        self.assertFalse(os.path.exists(ttl_path))
        self.assertFalse(os.path.exists(old_path))
        self.assertTrue(os.path.exists(new_path))
        # A second pass is the restart/orphan sweep: no error and no resurrection.
        att.cleanup_cache(self.conn.store, now)
        self.assertFalse(os.path.exists(old_path))

    # protocol and deeplinks

    def test_a19_colon_message_id_stable_ref_and_4_20_mib_limits(self):
        mid = "msg:with:colons"
        parsed = self.add_and_ingest(self.raw_file(mid=mid, name="four.png", uri="u/four"))
        a = self.one_attachment(parsed)
        self.assertEqual(att.parse_ref(a["ref"]), (mid, a["key"]))
        self.assertNotIn("u/four", a["ref"])
        self.assertNotIn("four.png", a["ref"])
        four = PNG[:8] + b"x" * ((4 << 20) - 8)
        self.cdn.set("/four.png", four, headers={"Content-Type": "image/png"})
        self.url_map["u/four"] = "/four.png"
        out = self.conn.thread_media({"ref": a["ref"]})
        self.assertEqual(len(base64.b64decode(out["data"])), 4 << 20)
        self.assertEqual(len(base64.b64decode(self.conn.archive_media({"ref": a["ref"]})["data"])), 4 << 20)
        parsed20 = self.add_and_ingest(self.raw_file(mid="msg-a19-20", name="twenty.png", uri="u/twenty"))
        ref20 = self.one_attachment(parsed20)["ref"]
        twenty = PNG[:8] + b"y" * ((20 << 20) - 8)
        self.cdn.set("/twenty.png", twenty, headers={"Content-Type": "image/png"})
        self.url_map["u/twenty"] = "/twenty.png"
        with self.assertRaises(RpcError) as cm:
            self.conn.thread_media({"ref": ref20})
        self.assertEqual(cm.exception.code, "too_large")
        out20 = self.conn.archive_media({"ref": ref20})
        self.assertEqual(len(base64.b64decode(out20["data"])), 20 << 20)

    def test_a20_get_attachment_text_excerpt_image_limits_and_strict_params(self):
        text = ("附件正文内容 1234567890\n" * 2000)
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a20-text", name="notes.txt", uri="u/text"))
        ref_text = self.one_attachment(parsed)["ref"]
        self.url_map["u/text"] = "/notes.txt"
        self.cdn.set("/notes.txt", text.encode(), headers={"Content-Type": "text/plain"})
        result = self.call("traelite_get_attachment", ref=ref_text)
        payload = json.loads(result["text"])
        self.assertIn(att.TEXT_NOTICE, payload["excerpt"])
        self.assertLessEqual(len(payload["excerpt"]), len(att.TEXT_NOTICE) + 1 + att.TEXT_EXCERPT_MOST)
        self.assertTrue(payload["excerpt_truncated"])
        self.assertNotIn("file_uri", json.dumps(payload))
        one_image = PNG[:8] + b"z" * ((1 << 20) - 8)
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a20-img1", name="one.png", uri="u/img1"))
        ref1 = self.one_attachment(parsed)["ref"]
        self.url_map["u/img1"] = "/one.png"
        self.cdn.set("/one.png", one_image, headers={"Content-Type": "image/png"})
        result = self.call("traelite_get_attachment", ref=ref1)
        self.assertEqual(len(result["images"]), 1)
        self.assertEqual(len(base64.b64decode(result["images"][0]["data"])), 1 << 20)
        big = PNG[:8] + b"q" * (1 << 20)
        parsed = self.add_and_ingest(self.raw_file(mid="msg-a20-img2", name="two.png", uri="u/img2"))
        ref2 = self.one_attachment(parsed)["ref"]
        self.url_map["u/img2"] = "/two.png"
        self.cdn.set("/two.png", big, headers={"Content-Type": "image/png"})
        result = self.call("traelite_get_attachment", ref=ref2)
        self.assertNotIn("images", result)
        payload = json.loads(result["text"])
        self.assertFalse(payload["image_inline"])
        self.assertTrue(payload["path"].endswith(".bin"))
        with self.assertRaises(RpcError) as cm:
            self.call("traelite_get_attachment", ref="https://evil.example/a.png")
        self.assertEqual(cm.exception.code, "invalid_ref")
        with self.assertRaises(RpcError) as cm:
            self.call("traelite_get_attachment", ref=ref1, file_uri="u/img1")
        self.assertEqual(cm.exception.code, "invalid_params")

    def test_a21_default_conversation_urls_for_four_kinds_and_unknown_project(self):
        expected = {1: "/session/73", 2: "/project/72", 3: "/project-video/72", 4: "/p/72", 9: "/project/72"}
        for kind, path in expected.items():
            sid = "73" if kind == 1 else "72"
            self.assertEqual(norm.link_conversation(ORG, kind, sid), ORG + path)
        self.add_and_ingest(self.raw_file(mid="msg-a21"))
        out = json.loads(self.call("traelite_messages", group_id=DM)["text"])
        for m in out["messages"]:
            self.assertEqual(m["url_precision"], "conversation")
            self.assertTrue(m["url"].startswith(self.mock.base_url + "/session/" + DM))
        link = norm.deeplink(ORG, {"deeplink_mode": "conversation"}, ORG + "/session/73", {"message_id": "m"})
        self.assertEqual(link, {"url": ORG + "/session/73", "url_precision": "conversation"})

    def test_a22_all_ids_are_encoded_sep_query_and_hash_template(self):
        base = ORG + "/project/72?conversationId=conv%3A1"
        ids = {"session_id": "s/1", "conversation_id": "c:1", "message_id": "m/1:2", "interrupt_id": "i/1",
               "question_id": "q 1", "turn_id": "t/1", "task_id": "task/1", "agent_id": "a/1",
               "workspace_id": "w/1"}
        template = (base and "{conversation_url}{sep}s={session_id}&c={conversation_id}&m={message_id}"
                    "&i={interrupt_id}&q={question_id}&t={turn_id}&task={task_id}&a={agent_id}&w={workspace_id}")
        url, reason = norm.render_deeplink(ORG, template, base, ids)
        self.assertEqual(reason, "")
        for encoded in ("s%2F1", "c%3A1", "m%2F1%3A2", "i%2F1", "q%201", "t%2F1", "task%2F1", "a%2F1", "w%2F1"):
            self.assertIn(encoded, url)
        self.assertIn("?conversationId=conv%3A1&s=", url)
        url2, _ = norm.render_deeplink(ORG, "{conversation_url}{sep}m={message_id}", ORG + "/session/1", ids)
        self.assertIn("/session/1?m=m%2F1%3A2", url2)
        hash_url, reason = norm.render_deeplink(ORG, "{conversation_url}#m-{message_id}", ORG + "/session/1", ids)
        self.assertEqual(reason, "")
        self.assertTrue(hash_url.endswith("#m-m%2F1%3A2"))

    def test_a23_mode_gating_and_missing_interrupt_falls_back_to_message(self):
        base = ORG + "/session/1"
        mt = "{conversation_url}{sep}messageId={message_id}"
        ct = "{conversation_url}{sep}messageId={message_id}&interruptId={interrupt_id}"
        ids = {"message_id": "m1"}
        disabled = norm.deeplink(ORG, {"deeplink_mode": "conversation", "deeplink_message_template": mt,
                                       "deeplink_card_template": ct}, base, ids)
        self.assertEqual((disabled["url_precision"], disabled["url"], disabled.get("reason")),
                         ("conversation", base, None))
        self.assertEqual(disabled.get("url_precision_reason"), "disabled")
        message = norm.deeplink(ORG, {"deeplink_mode": "message", "deeplink_message_template": mt,
                                      "deeplink_card_template": ct}, base, dict(ids, interrupt_id="i1"))
        self.assertEqual(message["url_precision"], "message")
        self.assertNotIn("interruptId", message["url"])
        fallen = norm.deeplink(ORG, {"deeplink_mode": "card", "deeplink_message_template": mt,
                                     "deeplink_card_template": ct}, base, ids)
        self.assertEqual(fallen["url_precision"], "message")
        self.assertEqual(fallen["url_precision_reason"], "missing_ids")
        card_out = norm.deeplink(ORG, {"deeplink_mode": "card", "deeplink_message_template": mt,
                                       "deeplink_card_template": ct}, base, dict(ids, interrupt_id="i1"))
        self.assertEqual(card_out["url_precision"], "card")
        self.assertIn("interruptId=i1", card_out["url"])

    def test_a24_empty_unknown_cross_origin_userinfo_and_bad_scheme_fall_back(self):
        base = ORG + "/project/1"
        ids = {"message_id": "m1"}
        cases = [
            ({}, "template_empty"),
            ({"deeplink_message_template": "{conversation_url}{sep}x={unknown}"}, "invalid_template"),
            ({"deeplink_message_template": "https://evil.example/{message_id}"}, "invalid_template"),
            ({"deeplink_message_template": "https://u:p@lite.trae.cn/{message_id}"}, "invalid_template"),
            ({"deeplink_message_template": "javascript:alert(1)"}, "invalid_template"),
            ({"deeplink_message_template": "{conversation_url}{sep}x={message_id"}, "invalid_template"),
        ]
        for extra, reason in cases:
            cfg = {"deeplink_mode": "message", "deeplink_message_template": ""}
            cfg.update(extra)
            out = norm.deeplink(ORG, cfg, base, ids)
            self.assertEqual(out["url"], base, extra)
            self.assertEqual(out["url_precision"], "conversation", extra)
            self.assertEqual(out.get("url_precision_reason"), reason, extra)

    def test_a26_sensitive_query_and_fragment_keys_fall_back_without_rendering_secret(self):
        base = ORG + "/project/1"
        ids = {"message_id": "m1"}
        secret = "SYNTHETIC-SIGNATURE-VALUE"
        templates = (
            "{conversation_url}{sep}signature=" + secret,
            "{conversation_url}{sep}token=" + secret,
            "{conversation_url}{sep}X-Tos-Signature=" + secret,
            "{conversation_url}{sep}x-amz-credential=" + secret,
            "{conversation_url}{sep}sig%6Eature=" + secret,
            "{conversation_url}#?signature=" + secret,
            "{conversation_url}#token=" + secret,
        )
        for template in templates:
            with self.subTest(template=template):
                url, reason = norm.render_deeplink(ORG, template, base, ids)
                self.assertEqual((url, reason), ("", "invalid_template"))
                out = norm.deeplink(ORG, {"deeplink_mode": "message", "deeplink_message_template": template},
                                    base, ids)
                self.assertEqual(out["url"], base)
                self.assertEqual(out["url_precision"], "conversation")
                self.assertEqual(out["url_precision_reason"], "invalid_template")
                self.assertNotIn(secret, json.dumps(out, ensure_ascii=False))

    def test_a25_pending_messages_thread_and_inbox_share_precision_without_locator_leak(self):
        raw = card(self.w.tick(), AGENT, "示例助手A", "int-a25", "确认执行", "允许吗？")
        raw["conversation_id"] = "conv:a25"
        raw["task_id"] = "task:a25"
        self.add_and_ingest(raw)
        self.conn.syncer.update_pending({DM})
        mt = "{conversation_url}{sep}messageId={message_id}"
        ct = "{conversation_url}{sep}messageId={message_id}&interruptId={interrupt_id}"
        self.conn.config.update({"deeplink_mode": "card", "deeplink_message_template": mt,
                                 "deeplink_card_template": ct})
        pending = self.call("traelite_pending")
        p_out = json.loads(pending["text"])["items"][0]
        self.assertEqual(p_out["url_precision"], "card")
        self.assertEqual(p_out["interrupt_id"], "int-a25")
        self.assertIsNone(p_out["open_url"])
        messages = json.loads(self.call("traelite_messages", group_id=DM)["text"])["messages"]
        m_out = next(m for m in messages if m["message_id"] == raw["id"])
        self.assertEqual(m_out["url_precision"], "card")
        self.assertEqual(m_out["url"], p_out["url"])
        thread = self.conn.thread_page({"thread": "u:%s:g:%s" % (self.conn.hash, DM)})
        t_out = next(m for m in thread["messages"] if m["id"] == raw["id"])
        self.assertEqual(t_out["url_precision"], "card")
        self.assertEqual(t_out["url"], p_out["url"])
        things = self.conn.inbox_collect({})["things"]
        thing = next(t for t in things if t["kind"] == "approval" and t["thread"].endswith(AGENT))
        self.assertNotIn("url_precision", thing)
        self.assertIn({"key": "traelite.url_precision", "value": "card"}, thing["tags"])
        self.assertEqual(thing["url"], p_out["url"])
        self.assertIn("卡片级", thing["context"])
        self.assertIn(p_out["url"], thing["context"])
        blob = json.dumps([p_out, m_out, t_out, thing], ensure_ascii=False)
        self.assertNotIn("file_uri", blob)
        self.assert_no_signed_bytes(blob.encode())


if __name__ == "__main__":
    unittest.main()
