"""The plugin protocol around the connector: the handshake and the methods' namespaces (docs/plugins.md)."""
import json
import os
import sys
import tempfile

from .agent_trusted import normalize_agent_trusted_rules
from .command_routes import normalize_command_threads
from .connector import (AGENT_SUFFIX, AGENT_SUFFIX_LEAST, AGENT_SUFFIX_MOST, ID, Connector, inbox_chat_hints,
                        normalize_agent_prefix, normalize_auto_react_emoji, normalize_exclude_chats,
                        normalize_guest_ids, normalize_locale, normalize_quoted_reply_target,
                        normalize_retention_days)
from .guest_pace import (COOLDOWN_MOST, COOLDOWN_SECONDS, DEBOUNCE_MOST, DELAY_MOST, IDLE_HOURS, QUESTION_CHARS,
                         bounded)
from .guest_rules import GuestRules
from .hooks import Hooks
from .perspective import normalize_perspective_config
from .reaction_triggers import (
    ReactionTriggerLoadResult,
    invalid_reaction_trigger_hint,
    legacy_reaction_trigger_hint,
    load_reaction_triggers,
)
from .routes import load_route_config, route_file_signature, routes_path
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
        if method == "drain":
            return self.connector.drain(params)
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

    def handle_event(self, event, params):
        if event == "extension.contributions_changed":
            self.connector.set_outbound_contributions(params.get("contributions_to_me"))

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
            raw_suffix = (config.get("agent_reply_suffix") or "").strip()[:AGENT_SUFFIX_MOST].strip()
            effective_suffix = raw_suffix if len(raw_suffix) >= AGENT_SUFFIX_LEAST else AGENT_SUFFIX
            try:
                command_threads = normalize_command_threads(config.get("agent_command_threads"), prefix)
                trusted_rules = normalize_agent_trusted_rules(config.get("agent_trusted_rules"), suffix=effective_suffix)
                routes_signature = route_file_signature(routes_path(data_dir))
                routes, chat_filters = load_route_config(data_dir, prefix)
            except ValueError as error:
                raise RpcError(str(error), "invalid_params") from error
            if "reaction_triggers" in config:
                loaded_reactions = load_reaction_triggers(config["reaction_triggers"], allow_none=False)
            else:
                loaded_reactions = ReactionTriggerLoadResult()
            backend = self.make_backend(data_dir, config.get("region") or "feishu")
            hub = Hub(self.peer)
            hub_info = params.get("hub")
            hub_timezone = hub_info.get("timezone") if isinstance(hub_info, dict) else None
            locale = normalize_locale(hub_info.get("locale") if isinstance(hub_info, dict) else None)
            self.connector = Connector(backend, Store(os.path.join(data_dir, "larkx.db")), hub,
                                       config.get("triage_rules") or "", config.get("agent_reply_suffix") or "",
                                       prefix, command_threads=command_threads,
                                       guest_suffix=config.get("guest_dm_reply_suffix") or "",
                                       tz=hub_timezone, locale=locale)
            self.connector.trusted_rules = trusted_rules
            self.connector.chat_filters = chat_filters
            if routes:
                self.connector.configure_routes(routes)
            self.connector.inbox_triage_chats = frozenset(config.get("inbox_triage_chats") or ())
            self.connector.inbox_exclude_chats = normalize_exclude_chats(config.get("inbox_exclude_chats"))
            self.connector.inbox_chat_hints = inbox_chat_hints(
                config, self.connector.inbox_triage_chats, self.connector.inbox_exclude_chats)
            self.connector.inbox_exclude_direct_chats = config.get("inbox_exclude_direct_chats", False) is True
            self.connector.auto_react_enabled = config.get("auto_react_enabled", False) is True
            self.connector.auto_react_emoji = normalize_auto_react_emoji(config.get("auto_react_emoji"))
            self.connector.keep_recalled_messages = config.get("keep_recalled_messages", False) is True
            self.connector.mention = config.get("agent_mention", True) is not False
            self.connector.bot_mention_wake = config.get("bot_mention_wake", False) is True
            self.connector.guest_rules = GuestRules(config)
            self.connector.guest_dm_progress = config.get("guest_dm_progress") is True
            self.connector.guest_dm_plain = config.get("guest_dm_plain") is True
            self.connector.guest_group_scope = config.get("guest_group_scope", "allowlist")
            self.connector.guest_groups = normalize_guest_ids(config.get("guest_groups"))
            excluded = config.get("guest_excluded_groups", [])
            self.connector.guest_excluded_groups = normalize_guest_ids(excluded)
            if self.connector.guest_group_scope == "all_except" and (
                    not isinstance(excluded, list) or len(self.connector.guest_excluded_groups) != len(excluded)):
                self.connector.guest_group_scope = "invalid"
            self.connector.guest_topic_filter = any(config.get(k) for k in
                                                     ("guest_topic_allow", "guest_topic_deny", "guest_topic_overrides"))
            self.connector.guest_dm_enabled = config.get("guest_dm_enabled", False) is True
            self.connector.guest_dm_allowed_senders = normalize_guest_ids(config.get("guest_dm_allowed_senders"))
            self.connector.guest_dm_allowed_chats = normalize_guest_ids(config.get("guest_dm_allowed_chats"))
            delay = bounded(config.get("guest_reply_delay_seconds"), 0, DELAY_MOST)
            if delay:
                self.connector.configure_guest_pace(
                    delay,
                    bounded(config.get("guest_owner_takeover_cooldown_seconds"), COOLDOWN_SECONDS, COOLDOWN_MOST),
                    bounded(config.get("guest_followup_debounce_seconds"), 0, DEBOUNCE_MOST),
                    bounded(config.get("guest_dm_conversation_idle_hours"), IDLE_HOURS, 168) or IDLE_HOURS,
                    bounded(config.get("guest_dm_question_max_chars"), QUESTION_CHARS, 4000) or QUESTION_CHARS)
            if loaded_reactions.rules:
                self.connector.configure_reaction_triggers(loaded_reactions.rules)
            reaction_hints = []
            if loaded_reactions.legacy_count:
                hub.log(
                    "reaction triggers: %d legacy or unconfirmed rule(s) paused after unifying with /agent; "
                    "set reply_target to 'source_chat' to enable replies in the original chat"
                    % loaded_reactions.legacy_count
                )
                reaction_hints.append(legacy_reaction_trigger_hint(loaded_reactions.legacy_count, locale=locale))
            if loaded_reactions.has_problems:
                hub.log(
                    "reaction triggers: degraded startup config (list_invalid=%s invalid=%d excess=%d): %s" % (
                        loaded_reactions.list_invalid,
                        loaded_reactions.invalid_count,
                        loaded_reactions.excess_count,
                        "; ".join(loaded_reactions.problems),
                    )
                )
                reaction_hints.append(invalid_reaction_trigger_hint(loaded_reactions, locale=locale))
            if reaction_hints:
                self.connector.reaction_trigger_hints = reaction_hints
            self.connector.topics = config.get("agent_group_topics", True) is not False
            self.connector.reply_in_thread = config.get("agent_reply_in_thread", True) is not False
            self.connector.quoted_reply_target = normalize_quoted_reply_target(config.get("agent_quoted_reply_target"))
            self.connector.retention_days = normalize_retention_days(config.get("message_retention_days"))
            self.connector.perspective = normalize_perspective_config(config, allowed_roots=(data_dir,))
            self.connector.hooks = Hooks.from_config(config, params.get("secrets"), hub.log)
            if self.connector.hooks.replies:
                self.connector.store.index_sent_messages()
            self.connector.private_dirs = (data_dir,)
            if hasattr(self.connector, "_remember_routes_stat"):
                self.connector._remember_routes_stat(routes_signature)
            self.connector.messaging = bool(os.environ.get("PERSONA_EXTENSION_SOCKET"))
            self.connector.set_outbound_contributions(params.get("contributions_to_me"))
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
    plugin.peer = Peer(stdin, stdout, plugin.handle, plugin.handle_event)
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
