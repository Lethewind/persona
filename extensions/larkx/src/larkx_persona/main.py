"""The plugin protocol around the connector: the handshake and the methods' namespaces (docs/plugins.md)."""
import json
import os
import sys
import tempfile

from .command_routes import normalize_command_threads
from .connector import (ID, Connector, normalize_agent_prefix, normalize_auto_react_emoji, normalize_exclude_chats,
                        normalize_guest_ids, normalize_quoted_reply_target, normalize_retention_days)
from .hooks import Hooks
from .routes import load_route_config
from .store import Store
from .wire import Peer, RpcError

PROTOCOL = 1
# The package's root: the manifest and requirements.txt are there, this program in src/larkx_persona/.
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
        print("larkx: " + line, file=sys.stderr, flush=True)


class Plugin:
    def __init__(self, manifest, make_backend):
        self.manifest = manifest
        self.make_backend = make_backend
        self.peer = None
        self.connector = None

    def handle(self, method, params):
        if method == "manifest":
            return self.manifest
        if method == "initialize":
            return self.initialize(params)
        if self.connector is None:
            raise RpcError("initialize first", "not_initialized")
        if method == "ping":
            return {}
        for namespace, methods in ((NAMESPACE, self.connector.methods), (CHANNEL_NAMESPACE, self.connector.channel_methods)):
            if not method.startswith(namespace):
                continue
            name = method[len(namespace):]
            fn = methods.get(name)
            if fn is None:
                raise RpcError("unknown method " + method, "unknown_method")
            if (params.get("contribution") or ID) != ID:
                raise RpcError("no contribution " + str(params.get("contribution")), "no_contribution")
            return fn(params)
        raise RpcError("unknown method " + method, "unknown_method")

    def initialize(self, params):
        if params.get("protocol") != PROTOCOL:
            raise RpcError("this program speaks plugin protocol %d" % PROTOCOL, "wrong_protocol")
        if self.connector is None:
            info = params.get("extension") or params.get("plugin") or {}
            data_dir = (info.get("data_dir") or os.environ.get("PERSONA_EXTENSION_DATA") or os.environ.get("PERSONA_PLUGIN_DATA")
                        or tempfile.mkdtemp(prefix="larkx-"))
            os.makedirs(data_dir, mode=0o700, exist_ok=True)
            config = params.get("config") or {}
            prefix = normalize_agent_prefix(config.get("agent_prefix"))
            try:
                command_threads = normalize_command_threads(config.get("agent_command_threads"), prefix)
                routes, chat_filters = load_route_config(data_dir, prefix)
            except ValueError as error:
                raise RpcError(str(error), "invalid_params") from error
            backend = self.make_backend(data_dir, config.get("region") or "feishu")
            hub = Hub(self.peer)
            self.connector = Connector(backend, Store(os.path.join(data_dir, "larkx.db")), hub,
                                       config.get("triage_rules") or "", config.get("agent_reply_suffix") or "",
                                       prefix, command_threads=command_threads)
            self.connector.chat_filters = chat_filters
            if routes:
                self.connector.configure_routes(routes)
            self.connector.inbox_triage_chats = frozenset(config.get("inbox_triage_chats") or ())
            self.connector.inbox_exclude_chats = normalize_exclude_chats(config.get("inbox_exclude_chats"))
            self.connector.inbox_exclude_direct_chats = config.get("inbox_exclude_direct_chats", False) is True
            self.connector.auto_react_enabled = config.get("auto_react_enabled", False) is True
            self.connector.auto_react_emoji = normalize_auto_react_emoji(config.get("auto_react_emoji"))
            self.connector.mention = config.get("agent_mention", True) is not False
            self.connector.guest_dm_enabled = config.get("guest_dm_enabled", False) is True
            self.connector.guest_dm_allowed_senders = normalize_guest_ids(config.get("guest_dm_allowed_senders"))
            self.connector.guest_dm_allowed_chats = normalize_guest_ids(config.get("guest_dm_allowed_chats"))
            self.connector.topics = config.get("agent_group_topics", True) is not False
            self.connector.reply_in_thread = config.get("agent_reply_in_thread", True) is not False
            self.connector.quoted_reply_target = normalize_quoted_reply_target(config.get("agent_quoted_reply_target"))
            self.connector.retention_days = normalize_retention_days(config.get("message_retention_days"))
            self.connector.hooks = Hooks.from_config(config, params.get("secrets"), hub.log)
            if self.connector.hooks.replies:
                self.connector.store.index_sent_messages()
            self.connector.private_dirs = (data_dir,)
            self.connector.messaging = bool(os.environ.get("PERSONA_EXTENSION_SOCKET"))
            self.connector.start()
        return {"protocol": PROTOCOL, "id": self.manifest["id"], "version": self.manifest["version"], "contributes": self.manifest["contributes"]}


def make_backend(data_dir, region):
    # Only a test sets this: an installed plugin gets a short list of the hub's variables, and this is not on it.
    if os.environ.get("LARKX_PERSONA_BACKEND") == "fixture":
        from .fixture import FixtureBackend
        return FixtureBackend()
    from .real import RealBackend
    return RealBackend(ROOT, data_dir, region)


def main():
    name = "persona-extension.json" if os.path.exists(os.path.join(ROOT, "persona-extension.json")) else "persona-plugin.json"
    with open(os.path.join(ROOT, name), encoding="utf-8") as f:
        manifest = json.load(f)
    stdin = open(sys.stdin.fileno(), encoding="utf-8", closefd=False)
    stdout = open(sys.stdout.fileno(), "w", encoding="utf-8", closefd=False)
    # stdout is the protocol: anything a library prints goes to the log instead.
    sys.stdout = sys.stderr
    plugin = Plugin(manifest, make_backend)
    plugin.peer = Peer(stdin, stdout, plugin.handle)
    # Connector-only hosts need no socket. Persona supplies its own private
    # Unix socket, never a TCP listener or an address from extension settings.
    path = os.environ.get("PERSONA_EXTENSION_SOCKET")
    if path:
        from .messaging import start
        server = start(plugin, path)
    try:
        plugin.peer.serve()
    finally:
        if path:
            server.shutdown()
            server.server_close()
    # The hub closed stdin: let history writes finish before the data directory is cleaned up.
    if plugin.connector is not None:
        plugin.connector.close()
