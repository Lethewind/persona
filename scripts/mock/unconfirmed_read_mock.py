"""A read-only command card its computer did not confirm, a domain of scripts/mock/mock_domains.py.

MOCK_UNCONFIRMED_READ=1: the widget task on the MacBook waits on a read-only command whose card carries
read_paths_unconfirmed (docs/protocol/protocol.md "Read-only commands"): web and iPhone add one plain line to it.
MOCK_UNCONFIRMED_READ=plain shows the same card without the field, as an older manager sends it. GET /mock/reset puts
it back unanswered.
"""
import copy
import os

HELP = ("MOCK_UNCONFIRMED_READ=1|plain  a read-only command card on the widget task, with read_paths_unconfirmed (1) or "
        "without it (plain), for the card's plain-language line; /mock/reset puts it back unanswered")
MODE = os.environ.get("MOCK_UNCONFIRMED_READ", "")


def card(hub):
    ix = {"id": "ix_unconfirmed_read", "machine_id": "macbook", "session_id": hub.WIDGET, "session_title": "修小组件横屏崩溃",
          "cwd": "/Users/me/code/weather", "kind": "permission", "created_at": hub.ago(minutes=3),
          "expires_at": hub.later(minutes=27), "tool_name": "Bash", "tool_use_id": "toolu_unconfirmed_read",
          "summary": "cat docs/widget-notes.md", "read_only_command": True,
          "tool_input": {"command": "cat docs/widget-notes.md", "description": "看小组件的排查记录"}}
    if MODE == "1":
        ix["read_paths_unconfirmed"] = True
    return ix


def register(d):
    d.help(HELP)
    if MODE not in ("1", "plain"):
        return
    hub = d.hub
    own = card(hub)
    hub.INTERACTIONS.append(copy.deepcopy(own))

    def reset():
        """After mock_hub.py's reset: the card back, unanswered."""
        hub.INTERACTIONS[:] = [x for x in hub.INTERACTIONS if x["id"] != own["id"]] + [copy.deepcopy(own)]
        hub.RESOLVED[:] = [r for r in hub.RESOLVED if r["id"] != own["id"]]
        hub.INTERACTION_HISTORY[:] = [x for x in hub.INTERACTION_HISTORY if x["id"] != own["id"]]
    d.on_reset(reset)
