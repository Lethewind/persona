"""Stable Inbox thread keys for a group's main conversation and its topics.

Group and topic ids are URL-quoted because the hub splits a thread on colons.  An empty topic means the group's main
conversation; it is different from "all topics" when reading a page.
"""
from urllib.parse import quote, unquote


def group_thread(account_hash, group_id, topic=""):
    thread = "u:%s:g:%s" % (account_hash, quote(group_id, safe=""))
    if topic:
        thread += ":t:" + quote(topic, safe="")
    return thread


def parse_group_thread(thread, account_hash=""):
    """(group_id, topic) for a well-formed group thread, or None.  An empty topic is the main conversation."""
    parts = (thread or "").split(":")
    if len(parts) not in (4, 6) or parts[0] != "u" or parts[2] != "g" or not parts[3]:
        return None
    if account_hash and parts[1] != account_hash:
        return None
    if len(parts) == 6 and (parts[4] != "t" or not parts[5]):
        return None
    return unquote(parts[3]), unquote(parts[5]) if len(parts) == 6 else ""
