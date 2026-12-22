"""Downloads of hundreds of megabytes, streamed from disk, with the faults a phone meets on the way (#37542).

MOCK_BIG_DOWNLOAD=<video>[,<video>]: videos sent from another device in the widget chat, one message with nine
<persona-file kind="video"> cards ("大视频 1.mp4" … "大视频 9.mp4", at /tmp/bigdl/<n>/; as MOCK_SENT_VIDEO), each the
same file on disk under a path of its own so that one test's download never finds another's copy, and the file in ~/Movies
on the MacBook under its name and as another-<name> (Files page, Save to Files). Its bytes are read from disk as they go out, so it can be any size;
`…/file/download` answers as the hub's http.ServeContent does (hub/download.go): Content-Length, a strong ETag,
Accept-Ranges, `Range: bytes=N-` with If-Range (206, or the whole file when the ETag no longer matches), 416 past the
end. A second file is what the first one "changes" into.
MOCK_BIG_DOWNLOAD=gen:<MB>: two made-up files (random bytes, not playable videos) of about that many MB, the second a MB
larger, for tests that only watch the bytes go.

GET /mock/bigdl answers with the file's size and ETag and every answer so far (range asked, status, bytes sent, ms);
its parameters change what the next answers do:
  rate=<bytes/s>   send at most that fast, answers on their way too (0: as fast as possible)
  cut=<bytes>      the next answer stops after that many body bytes: the connection is dropped, not ended
  change=1         the file becomes the next one in the list (another ETag)
  down=<s>         a hub restart: answers on the way are dropped and new connections refused for that long
  reset=1          the first file, full speed, no faults, an empty log
"""
import hashlib
import os
import socket
import tempfile
import threading
import time

SPEC = os.environ.get("MOCK_BIG_DOWNLOAD", "")
HELP = ("MOCK_BIG_DOWNLOAD=<video>[,<video>]|gen:<MB>  a video of any size streamed from disk with Range / If-Range, "
        "in the widget chat and ~/Movies; GET /mock/bigdl?rate=&cut=&change=1&down=&reset=1 (#37542)")

WIDGET = "a1f3c2d4-0000-4000-8000-000000000001"
FOLDER = "Movies"
CARDS = 9
CHUNK = 64 << 10

STATE = {"index": 0, "rate": 0, "cut": None, "reads": []}
LOCK = threading.Lock()
LIVE = set()  # connections of answers on the way, dropped by down=


def files():
    """The files on disk, made once for gen:<MB>."""
    if SPEC.startswith("gen:"):
        made = []
        for extra in (0, 1):
            size = int((float(SPEC[4:]) + extra) * (1 << 20))
            path = os.path.join(tempfile.gettempdir(), "persona-mock-big-%d.mp4" % size)
            if not os.path.exists(path) or os.path.getsize(path) != size:
                with open(path + ".tmp", "wb") as out:
                    left = size
                    while left:
                        n = min(left, 4 << 20)
                        out.write(os.urandom(n))
                        left -= n
                os.replace(path + ".tmp", path)
            made.append(path)
        return made
    return [p for p in SPEC.split(",") if p]


def etag(path):
    """The ETag a node gives a file: its size and modification time (workspace.FileRevision), here with its name."""
    st = os.stat(path)
    return '"%x-%x-%s"' % (st.st_size, int(st.st_mtime_ns), hashlib.sha256(path.encode()).hexdigest()[:8])


def register(d):
    d.help(HELP)
    if not SPEC:
        return
    hub = d.hub
    paths = files()
    name = os.path.basename(paths[0])
    first_size = os.path.getsize(paths[0])
    home = hub.mock_abs("macbook", "", "")[0]
    cards = ["/tmp/bigdl/%d/%s" % (n, name) for n in range(1, CARDS + 1)]  # where the chat's cards say the videos are
    listed = [home + "/" + FOLDER + "/" + n for n in (name, "another-" + name)]  # two names: two tests, no shared bytes
    tags = "\n".join('<persona-file kind="video" path="%s" name="大视频 %d.mp4" size="%d" duration="60.0"/>'  # i18n-ignore
                     % (path, n, first_size) for n, path in enumerate(cards, 1))
    hub.ITEMS[WIDGET].append(hub.it("user", "text", 0, text="这几个录屏有点大，你先下下来看看\n\n" + tags))  # i18n-ignore
    # ~/Movies lists the file at its size (the tree's pictures carry their bytes; this one is only on disk).
    hub.MOCK_TREE[FOLDER + "/"] = None
    for n in (name, "another-" + name):
        hub.MOCK_TREE[FOLDER + "/" + n] = ("video/mp4", "")
    size_of = hub.mock_size
    hub.mock_size = lambda v: os.path.getsize(current()) if v == ("video/mp4", "") else size_of(v)

    def current():
        with LOCK:
            return paths[STATE["index"] % len(paths)]

    def asked_path(req):
        return hub.mock_abs(req.match["mid"], (req.query.get("path") or [""])[0], (req.query.get("cwd") or [""])[0])[1]

    def ours(req):
        return asked_path(req) in cards or asked_path(req) in listed

    def describe(h, req):
        """GET …/file?stream=1 for the file: described, its bytes left to …/file/download (the viewer's video)."""
        if not ours(req):
            return False
        path = current()
        full = asked_path(req)
        h.send_json({"path": full, "name": os.path.basename(full), "size": os.path.getsize(path), "mime": "video/mp4", "stream": True,
                     "revision": etag(path).strip('"'), "truncated": False, "is_dir": False})

    def download(h, req):
        if not ours(req):
            return False
        path, which = current(), asked_path(req)
        size, tag = os.path.getsize(path), etag(path)
        asked, if_range = h.headers.get("Range", ""), h.headers.get("If-Range")
        start, status = 0, 200
        if asked.startswith("bytes=") and asked.endswith("-") and asked[6:-1].isdigit() and (if_range is None or if_range == tag):
            start, status = int(asked[6:-1]), 206
            if start >= size:
                log(which, asked, if_range, 416, 0, 0)
                h.send_response(416)
                h.send_header("Content-Range", "bytes */%d" % size)
                h.send_header("Content-Length", "0")
                h.end_headers()
                return
        with LOCK:
            cut = STATE["cut"]
            STATE["cut"] = None
        h.send_response(status)
        h.send_header("Content-Type", "video/mp4")
        h.send_header("Content-Length", str(size - start))
        h.send_header("Accept-Ranges", "bytes")
        h.send_header("ETag", tag)
        if status == 206:
            h.send_header("Content-Range", "bytes %d-%d/%d" % (start, size - 1, size))
        h.end_headers()
        opened = began = time.monotonic()
        sent, dropped, paced, rate = 0, False, 0, 0
        with LOCK:
            LIVE.add(h.connection)
        try:
            with open(path, "rb") as f:
                f.seek(start)
                while start + sent < size:
                    n = CHUNK if cut is None else min(CHUNK, cut - sent)
                    if n <= 0:
                        dropped = True
                        break
                    data = f.read(n)
                    if not data:
                        break
                    h.wfile.write(data)
                    sent += len(data)
                    with LOCK:
                        now_rate = STATE["rate"]
                    if now_rate != rate:  # a new rate counts from here
                        rate, began, paced = now_rate, time.monotonic(), sent
                    if rate:
                        time.sleep(max(0.0, began + (sent - paced) / rate - time.monotonic()))
            h.wfile.flush()
        except (BrokenPipeError, ConnectionResetError, OSError):
            dropped = True
        finally:
            with LOCK:
                LIVE.discard(h.connection)
        log(which, asked, if_range, status, sent, int((time.monotonic() - opened) * 1000), start=start, dropped=dropped)
        if dropped:
            h.close_connection = True
            try:
                h.connection.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

    def log(which, asked, if_range, status, sent, ms, start=0, dropped=False):
        with LOCK:
            STATE["reads"].append({"path": which, "range": asked or None, "if_range": if_range, "status": status, "start": start,
                                   "sent": sent, "ms": ms, "dropped": dropped, "at": time.time()})

    def control(h, req):
        q = {k: v[0] for k, v in req.query.items()}
        with LOCK:
            if q.get("reset"):
                STATE.update(index=0, rate=0, cut=None, reads=[])
            if "rate" in q:
                STATE["rate"] = int(float(q["rate"]))
            if "cut" in q:
                STATE["cut"] = int(q["cut"])
            if q.get("change"):
                STATE["index"] += 1
            live = list(LIVE) if "down" in q else []
        if "down" in q:
            hub.NET["down_until"] = time.time() + float(q["down"])
            for connection in live:
                try:
                    connection.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass
        path = current()
        with LOCK:
            out = {"path": path, "size": os.path.getsize(path), "etag": etag(path), "rate": STATE["rate"],
                   "cut": STATE["cut"], "reads": list(STATE["reads"])}
        h.send_json(out)

    d.route("GET", r"/api/v1/machines/(?P<mid>[^/]+)/file/download", download)
    d.route("GET", r"/api/v1/machines/(?P<mid>[^/]+)/file", describe)
    d.route("GET", r"/mock/bigdl", control)
    d.on_reset(lambda: STATE.update(index=0, rate=0, cut=None, reads=[]))
