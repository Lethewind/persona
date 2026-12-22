"""The extension protocol's transport: one JSON message a line (Persona docs/protocol/connector-protocol.md)."""
import json
import threading
from concurrent.futures import ThreadPoolExecutor


class RpcError(Exception):
    """An error answer. message is for people and never carries a secret, a cookie or a message body."""

    def __init__(self, message, code="", data=None):
        super().__init__(message)
        self.message = message
        self.code = code
        self.data = data


class Peer:
    """Reads requests and answers from reader, writes to writer. A request runs on a worker of its own, so a handler
    can call the hub and wait while the reader goes on."""

    def __init__(self, reader, writer, handle, workers=8):
        self._reader = reader
        self._writer = writer
        self._handle = handle
        self._write_lock = threading.Lock()
        self._calls_lock = threading.Lock()
        self._calls = {}
        self._next = 0
        self._pool = ThreadPoolExecutor(max_workers=workers)

    def serve(self):
        """Runs until the hub closes the stream; answers still in flight are dropped with it."""
        for line in self._reader:
            line = line.strip()
            if not line:
                continue
            try:
                msg = json.loads(line)
            except ValueError:
                continue
            if not isinstance(msg, dict):
                continue
            if msg.get("method"):
                self._pool.submit(self._answer, msg)
            elif msg.get("id") and not msg.get("event"):
                self._resolve(msg)
        self._pool.shutdown(wait=False, cancel_futures=True)

    def _answer(self, msg):
        out = {"id": msg.get("id")}
        params = msg.get("params")
        try:
            out["result"] = self._handle(msg["method"], params if isinstance(params, dict) else {})
        except RpcError as e:
            out["error"] = {"message": e.message}
            if e.code:
                out["error"]["code"] = e.code
            if e.data is not None:
                out["error"]["data"] = e.data
        except Exception as e:  # a bug must not leave the hub waiting; the type alone says nothing private
            out["error"] = {"message": "内部错误（%s）" % type(e).__name__}
        if out.get("id") is not None:
            self._write(out)

    def _resolve(self, msg):
        with self._calls_lock:
            call = self._calls.pop(msg["id"], None)
        if call is not None:
            call["answer"] = msg
            call["done"].set()

    def _write(self, msg):
        line = json.dumps(msg, ensure_ascii=False, separators=(",", ":")) + "\n"
        with self._write_lock:
            try:
                self._writer.write(line)
                self._writer.flush()
            except (OSError, ValueError):
                pass  # the hub went away; serve() ends on its own

    def call(self, method, params, timeout=30):
        """Asks the hub and waits for its answer."""
        with self._calls_lock:
            self._next += 1
            key = "p%d" % self._next
            call = {"done": threading.Event(), "answer": None}
            self._calls[key] = call
        self._write({"id": key, "method": method, "params": params})
        if not call["done"].wait(timeout):
            with self._calls_lock:
                self._calls.pop(key, None)
            raise RpcError("hub 没有回应 %s" % method, "timeout")
        answer = call["answer"]
        if answer.get("error"):
            err = answer["error"] if isinstance(answer["error"], dict) else {}
            raise RpcError(str(err.get("message", "")), str(err.get("code", "")))
        result = answer.get("result")
        return result if isinstance(result, dict) else {}

    def emit(self, event, params):
        """Tells the hub something, without an answer."""
        self._write({"event": event, "params": params})
