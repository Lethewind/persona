"""Owner-defined routes kept outside the installed extension."""
import json
import logging
import os
import re
from dataclasses import dataclass

from .command_routes import COMMAND_RE, GROUP_RE, RESERVED, _rule_fields
from .render import RenderHook

TRACE = re.compile(r"(?i)(?<!\S)--?trace-on(?!\S)")
TIER = re.compile(r"(?i)(?<!\S)--(?:tier(?:=|\s+)(@?[\w.-]+)|([\w.-]+))(?!\S)")
MODES = ("thread", "dedicated", "global_ttl", "per_chat_ttl", "new_each", "scoped")
DIRECT_KINDS = ("dm", "direct", "p2p")
CHAT_FILTERS = ("group_chat_filters", "dm_chat_filters")


@dataclass(frozen=True)
class Route:
    command: str
    key: str
    options: dict
    aliases: dict
    machines: dict
    hook: RenderHook

    def parse(self, text):
        reset = False
        if self.options.get("allow_trace_flag"):
            text, count = TRACE.subn("", text)
            reset = bool(count)
        tier = ""

        def override(match):
            nonlocal tier
            name = (match[1] or match[2]).lower()
            if not match[1] and name not in self.aliases:
                return match[0]
            tier = tier or self.aliases.get(name, name)
            return ""

        original = text
        if self.options.get("allow_tier_override"):
            text = TIER.sub(override, text)
        if reset or text != original:
            text = re.sub(r"[ \t]{2,}", " ", text).strip()
        fields = {}
        tier = tier or self.options.get("tier")
        if tier:
            fields["tier"] = tier
            if tier in self.machines:
                fields["candidate_machines"] = self.machines[tier]
        if self.options.get("tags"):
            fields["default_tags"] = self.options["tags"]
        return text, reset, fields

    def scoped_dm(self, message):
        return (self.options.get("session_mode") == "scoped"
                and str(message.get("chat_kind") or "").strip().lower() in DIRECT_KINDS)

    def session(self, store, message, now, reset, own_chat=False):
        chat, ident = message["chat"], message["id"]
        root = message.get("root")
        followup = root not in (None, "", "0", ident) and not reset
        ack = self.options.get("ack_text", "")
        if followup:
            ack = self.options.get("followup_ack_text", ack)
        if not self.key:
            return "", ack
        mode = self.options.get("session_mode", "thread")
        if mode == "dedicated":
            key = self.key if message.get("chat_kind") in DIRECT_KINDS else f"{self.key}:{chat}"
            return (f"{key}:{ident}" if reset else key), ack
        if self.scoped_dm(message):
            key = self.key if own_chat is True else f"{self.key}:{chat}"
            return (f"{key}:{ident}" if reset else key), ack
        if mode in ("thread", "scoped"):
            topic = root if root and root != "0" else ident
            return f"{self.key}:{chat}:{topic}" + (f"_{ident}" if reset else ""), ack
        if mode == "new_each":
            return f"{self.key}:{chat}:{ident}", ack
        scope = "global" if mode == "global_ttl" else chat
        thread = store.command_thread(self.key, scope, f"{self.key}:{scope}:{ident}", now,
                                      self.options["ttl_seconds"], reset)
        if self.options.get("reset_on_reply"):
            store.set_meta("route:" + ident, thread)
        return thread, ack

    def invalidate(self, store, request, text):
        mode = self.options.get("session_mode")
        if mode in ("global_ttl", "per_chat_ttl") and any(
                marker in text for marker in self.options.get("reset_on_reply", [])):
            scope = "global" if mode == "global_ttl" else request["chat"]
            store.forget_thread(self.key, scope, store.get_meta("route:" + request["id"]))


def _strings(values, limit):
    return isinstance(values, list) and len(values) <= limit and all(
        isinstance(value, str) and value.strip() for value in values)


def _validate(rule):
    switches = {"direct", "allow_tier_override", "allow_trace_flag", "include_context"}
    texts = {"ack_text", "followup_ack_text", "suffix", "tier", "session_key"}
    other = {"prefix", "prefixes", "session_mode", "ttl_seconds", "tags", "outbound_hook", "reset_on_reply"}
    if not isinstance(rule, dict) or rule.keys() - switches - texts - other:
        raise ValueError("unknown route field")
    if any(type(rule[key]) is not bool for key in switches & rule.keys()):
        raise ValueError("invalid route switch")
    if any(not isinstance(rule[key], str) or len(rule[key].splitlines()) > 1 for key in texts & rule.keys()):
        raise ValueError("invalid route text")
    mode = rule.get("session_mode", "thread")
    if mode not in MODES or not GROUP_RE.fullmatch(rule.get("session_key", "default")):
        raise ValueError("invalid session")
    ttl = rule.get("ttl_seconds")
    if mode.endswith("_ttl") and (type(ttl) is not int or not 1 <= ttl <= 31536000):
        raise ValueError("invalid ttl_seconds")
    tags = rule.get("tags", [])
    if not _strings(tags, 10) or any(len(tag) > 32 for tag in tags) or not _strings(rule.get("reset_on_reply", []), 32):
        raise ValueError("invalid tags or reset markers")


def _route_fields(value, in_filter=False, root=False):
    """Keep duplicate fields outside filters fatal and isolate duplicates inside filters."""
    if isinstance(value, list):
        return [_route_fields(item, in_filter) for item in value]
    if not isinstance(value, tuple):
        return value
    if not root and not in_filter:
        return _rule_fields([(key, _route_fields(item)) for key, item in value])
    fields = {}
    for key, item in value:
        filtered = in_filter or key in CHAT_FILTERS
        if key in fields:
            if not filtered:
                raise ValueError("duplicate rule field")
            fields[key] = False
        else:
            fields[key] = _route_fields(item, filtered)
    return fields


def _chat_filter(path, rule):
    if (isinstance(rule, dict) and rule.keys() == {"mode", "chat_ids"}
            and rule["mode"] in ("allowlist", "denylist")
            and isinstance(rule["chat_ids"], list)
            and all(isinstance(chat, str) and chat.strip() for chat in rule["chat_ids"])):
        return rule["mode"], frozenset(chat.strip() for chat in rule["chat_ids"])
    logging.getLogger(__name__).warning(
        "Invalid %s: expected allowlist or denylist mode and nonblank string chat_ids; denying all", path)
    return "allowlist", frozenset()


def _chat_filters(config):
    filters = {}
    for name in CHAT_FILTERS:
        section = config.get(name)
        if section is None:
            continue
        entries = ("agent", "routes")
        if not isinstance(section, dict) or section.keys() - set(entries):
            logging.getLogger(__name__).warning(
                "Invalid %s: expected an object with agent or routes entries; denying both", name)
            for entry in entries:
                filters[name, entry] = ("allowlist", frozenset())
            continue
        for entry in entries:
            if entry in section:
                filters[name, entry] = _chat_filter(f"{name}.{entry}", section[entry])
    return filters


def load_routes(data_dir, prefix):
    return load_route_config(data_dir, prefix)[0]


def load_route_config(data_dir, prefix):
    path = os.environ.get("LARKX_ROUTES_FILE") or os.path.join(data_dir, "routes.json")
    try:
        with open(path, encoding="utf-8") as source:
            config = _route_fields(json.load(source, object_pairs_hook=tuple), root=True)
            metadata = os.fstat(source.fileno())
    except FileNotFoundError:
        return {}, {}
    allowed = {"routes", "tier_aliases", "tier_machines", "agent_defaults", *CHAT_FILTERS}
    if not isinstance(config, dict) or config.keys() - allowed:
        raise ValueError("invalid routes file")
    return _parse_routes(config, prefix, path, metadata), _chat_filters(config)


def _parse_routes(config, prefix, path, metadata):
    aliases = config.get("tier_aliases", {})
    machines = config.get("tier_machines", {})
    if not isinstance(aliases, dict) or not _strings(list(aliases.values()), 128):
        raise ValueError("invalid tier aliases")
    if not isinstance(machines, dict) or not all(_strings(values, 32) for values in machines.values()):
        raise ValueError("invalid tier machines")
    routes = {}
    if "agent_defaults" in config:
        defaults = config["agent_defaults"]
        _validate(defaults)
        if defaults.keys() - {"allow_tier_override", "suffix"}:
            raise ValueError("invalid agent defaults")
        routes[prefix.lower()] = Route(prefix, "", defaults, aliases, machines, None)
    if "routes" not in config and any(name in config for name in CHAT_FILTERS):
        config["routes"] = []
    if not isinstance(config.get("routes"), list):
        raise ValueError("expected routes array")
    for rule in config["routes"]:
        if not isinstance(rule, dict):
            raise ValueError("invalid route")
        acknowledgements = rule.get("ack_text", "")
        if isinstance(acknowledgements, dict):
            rule = dict(rule, ack_text="")
        _validate(rule)
        commands = rule.get("prefixes", [rule.get("prefix")])
        if not commands or not _strings(commands, 64) or {"prefix", "prefixes"} <= rule.keys():
            raise ValueError("invalid prefixes")
        if isinstance(acknowledgements, dict) and (
                acknowledgements.keys() - {command.lower() for command in commands}
                or any(not isinstance(value, str) or len(value.splitlines()) > 1 for value in acknowledgements.values())):
            raise ValueError("invalid prefix acknowledgements")
        key = "route:" + rule.get("session_key", commands[0][1:]).lower()
        hook = RenderHook.parse(rule.get("outbound_hook"), path, metadata)
        for command in commands:
            command = command.lower()
            if not COMMAND_RE.fullmatch(command) or command in RESERVED | {prefix.lower()} or command in routes:
                raise ValueError("invalid or duplicate prefix")
            options = rule
            if isinstance(acknowledgements, dict):
                options = dict(rule, ack_text=acknowledgements.get(command, ""))
            routes[command] = Route(command, key, options, aliases, machines, hook)
    return routes
