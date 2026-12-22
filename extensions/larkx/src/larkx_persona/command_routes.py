"""Configuration and routing keys for custom slash commands."""
import json
import re
from dataclasses import dataclass

COMMAND_RE = re.compile(r"/[A-Za-z0-9][A-Za-z0-9_-]{0,31}")
GROUP_RE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,31}")
RESET_RE = re.compile(r"--[A-Za-z0-9][A-Za-z0-9_-]{0,31}")
RESERVED = {"/agent", "/help", "/new", "/main", "/stop", "/status"}
MAX_COMMANDS = 20
DEFAULT_TTL_HOURS = 72


@dataclass(frozen=True)
class CommandRoute:
    command: str
    mode: str = "global"
    group: str = ""
    ttl_hours: int = DEFAULT_TTL_HOURS
    reset_flag: str = ""
    ack_text: str = ""

    def request(self, text):
        if not self.reset_flag:
            return text, False
        cleaned, count = re.subn(r"(?<!\S)" + re.escape(self.reset_flag) + r"(?!\S)[ \t]*", "", text)
        return cleaned.strip(), bool(count)

    def thread(self, store, chat, msg_id, now, reset):
        prefix = "cmd:" + (self.group or self.command[1:])
        if self.mode == "global":
            return prefix
        if not chat or not msg_id:
            raise ValueError("custom command routing requires a chat and message id")
        thread = f"{prefix}:{chat}:{msg_id}"
        if self.mode == "per_message":
            return thread
        return store.command_thread(prefix, chat, thread, now, self.ttl_hours * 3600, reset)


def _rule_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError("duplicate rule field")
    return fields


def _parse_route(item):
    rule = json.loads(item, object_pairs_hook=_rule_fields)
    if not isinstance(rule, dict) or rule.keys() - {"command", "mode", "group", "ttl_hours", "reset_flag", "ack_text"}:
        raise ValueError("expected an object with recognized rule fields")
    command = rule.get("command")
    if not isinstance(command, str) or not COMMAND_RE.fullmatch(command):
        raise ValueError("invalid command")
    mode = rule.get("mode", "global")
    if mode not in ("global", "per_chat_ttl", "per_message"):
        raise ValueError("invalid mode")
    if mode != "per_chat_ttl" and rule.keys() & {"ttl_hours", "reset_flag"}:
        raise ValueError("ttl_hours and reset_flag require per_chat_ttl")
    if "group" in rule and (mode == "per_message" or not isinstance(rule["group"], str)
                            or not GROUP_RE.fullmatch(rule["group"])):
        raise ValueError("invalid group for mode")
    ttl = rule.get("ttl_hours", DEFAULT_TTL_HOURS)
    if type(ttl) is not int or not 1 <= ttl <= 8760:
        raise ValueError("ttl_hours must be an integer between 1 and 8760")
    if "reset_flag" in rule and (not isinstance(rule["reset_flag"], str) or not RESET_RE.fullmatch(rule["reset_flag"])):
        raise ValueError("reset_flag must be a single --flag")
    ack = rule.get("ack_text", "")
    if (not isinstance(ack, str) or len(ack) > 80 or len(ack.splitlines()) > 1
            or ack.strip().startswith("/") or any(ord(char) < 32 for char in ack)):
        raise ValueError("ack_text must be a single line of up to 80 characters without a slash command")
    return CommandRoute(command.lower(), mode, rule.get("group", "").lower(), ttl, rule.get("reset_flag", ""), ack.strip())


def normalize_command_threads(values, agent_prefix):
    if isinstance(values, str):
        values = [values] if values.lstrip().startswith("{") else re.split(r"[,，\r\n]", values)
    if not isinstance(values, (list, tuple)):
        return ()
    reserved = RESERVED | {agent_prefix.lower()} if COMMAND_RE.fullmatch(agent_prefix) else RESERVED
    routes = {}
    structured = set()
    group_ttls = {}
    for index, item in enumerate(values, 1):
        if not isinstance(item, str):
            continue
        raw = item.strip()
        if COMMAND_RE.fullmatch(raw):
            command = raw.lower()
            if command not in reserved and command not in routes and len(routes) < MAX_COMMANDS:
                routes[command] = CommandRoute(command)
            continue
        if not raw.startswith("{"):
            continue
        try:
            route = _parse_route(raw)
            if route.command in reserved:
                raise ValueError("reserved command")
            if route.command in structured:
                raise ValueError("duplicate structured command")
            if route.command not in routes and len(routes) >= MAX_COMMANDS:
                raise ValueError("a maximum of 20 custom commands is supported")
            if route.mode == "per_chat_ttl":
                group = route.group or route.command[1:]
                if group_ttls.setdefault(group, route.ttl_hours) != route.ttl_hours:
                    raise ValueError("per_chat_ttl aliases in the same group must use the same ttl_hours")
        except ValueError as error:
            raise ValueError(f"agent_command_threads item {index}: {error}") from error
        routes[route.command] = route
        structured.add(route.command)
    return tuple(sorted(routes.values(), key=lambda route: len(route.command), reverse=True))
