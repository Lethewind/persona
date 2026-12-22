"""Extension protocol transport: one JSON message per line on stdin and stdout."""
from __future__ import annotations

from concurrent.futures import ThreadPoolExecutor
import json
import threading

# Answered on the reader thread, so requests sent right behind the handshake never overtake it.
INLINE = frozenset(("manifest", "initialize", "ping"))


class RpcError(Exception):
    """An error answer. The message is shown to people and must never carry a secret or message body."""

    def __init__(self, message, code=""):
        super().__init__(message)
        self.message = message
        self.code = code


class Peer:
    def __init__(self, reader, writer, handle):
        self._reader = reader
        self._writer = writer
        self._handle = handle
        self._lock = threading.Lock()

    def serve(self):
        """Answer requests until the hub closes the stream, then let running ones finish."""
        with ThreadPoolExecutor(max_workers=4) as pool:
            for line in self._reader:
                try:
                    msg = json.loads(line)
                except (ValueError, RecursionError):
                    continue
                if not isinstance(msg, dict) or not isinstance(msg.get("method"), str):
                    continue
                if msg["method"] in INLINE:
                    self._answer(msg)
                else:
                    pool.submit(self._answer, msg)

    def _answer(self, msg):
        out = {"id": msg.get("id")}
        params = msg.get("params")
        try:
            out["result"] = self._handle(msg["method"], params if isinstance(params, dict) else {})
        except RpcError as exc:
            out["error"] = {"message": exc.message}
            if exc.code:
                out["error"]["code"] = exc.code
        except Exception as exc:  # the hub must always get an answer; the type alone reveals nothing private
            out["error"] = {"message": f"Internal error ({type(exc).__name__})", "code": "internal"}
        line = json.dumps(out, ensure_ascii=False, separators=(",", ":")) + "\n"
        with self._lock:
            self._writer.write(line)
            self._writer.flush()
