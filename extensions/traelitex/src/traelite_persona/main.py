"""The extension protocol around the connector: the handshake and the connector namespace."""
import json
import os
import sys
import tempfile

from .connector import ID, Connector
from .store import Store
from .wire import Peer, RpcError

PROTOCOL = 1
# The package's root: the manifest is there, this program in src/traelite_persona/.
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
NAMESPACE = "connector."
CHANNEL_NAMESPACE = "channel."


class Hub:
    """What the connector needs of the hub: calls, events and a log with no body or secret in it."""

    def __init__(self, peer):
        self._peer = peer

    def call(self, method, params):
        return self._peer.call(method, params)

    def emit(self, event, params):
        self._peer.emit(event, params)

    def log(self, line):
        print("traelite: " + line, file=sys.stderr, flush=True)


SOURCE_ONLY_MANIFEST_KEYS = ("icon", "tags", "replaces")


def runtime_manifest(manifest):
    return {k: v for k, v in manifest.items() if k not in SOURCE_ONLY_MANIFEST_KEYS}


class Plugin:
    def __init__(self, manifest):
        self.manifest = runtime_manifest(manifest)
        self.peer = None
        self.connector = None
        self.store = None

    def handle(self, method, params):
        if method == "manifest":
            return self.manifest
        if method == "initialize":
            return self.initialize(params)
        if self.connector is None:
            raise RpcError("initialize first", "not_initialized")
        if method == "ping":
            return {}
        for namespace, methods in ((NAMESPACE, self.connector.methods),
                                   (CHANNEL_NAMESPACE, self.connector.channel_methods)):
            if not method.startswith(namespace):
                continue
            fn = methods.get(method[len(namespace):])
            if fn is None:
                raise RpcError("unknown method " + method, "unknown_method")
            if (params.get("contribution") or ID) != ID:
                raise RpcError("no contribution " + str(params.get("contribution"))[:60], "no_contribution")
            return fn(params)
        raise RpcError("unknown method " + method, "unknown_method")

    def initialize(self, params):
        if params.get("protocol") != PROTOCOL:
            raise RpcError("this program speaks extension protocol %d" % PROTOCOL, "wrong_protocol")
        if self.connector is None:
            info = params.get("extension") or params.get("plugin") or {}
            data_dir = (info.get("data_dir") or os.environ.get("PERSONA_EXTENSION_DATA")
                        or tempfile.mkdtemp(prefix="traelite-"))
            os.makedirs(data_dir, mode=0o700, exist_ok=True)
            os.chmod(data_dir, 0o700)
            self.store = Store(os.path.join(data_dir, "traelite.db"))
            self.connector = Connector(self.store, Hub(self.peer), params.get("config") or {})
            self.connector.start()
        return {"protocol": PROTOCOL, "id": self.manifest["id"], "version": self.manifest["version"],
                "contributes": self.manifest["contributes"]}


def main():
    os.umask(0o077)
    name = "persona-extension.json" if os.path.exists(os.path.join(ROOT, "persona-extension.json")) else "persona-plugin.json"
    with open(os.path.join(ROOT, name), encoding="utf-8") as f:
        manifest = json.load(f)
    stdin = open(sys.stdin.fileno(), encoding="utf-8", closefd=False)
    stdout = open(sys.stdout.fileno(), "w", encoding="utf-8", closefd=False)
    # stdout is the protocol: anything a library prints goes to the log instead.
    sys.stdout = sys.stderr
    plugin = Plugin(manifest)
    plugin.peer = Peer(stdin, stdout, plugin.handle)
    plugin.peer.serve()
    # The hub closed stdin: stop the sync thread, commit and close the database, and leave.
    if plugin.connector is not None:
        plugin.connector.stop()
    if plugin.store is not None:
        try:
            plugin.store.close()
        except Exception:
            pass
    os._exit(0)
