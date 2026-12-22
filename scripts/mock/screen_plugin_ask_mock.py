"""Claude Code's question about a plugin installed while the session was open, on the review agent (#38023), a domain
of scripts/mock/mock_domains.py.

MOCK_SCREEN_PLUGIN=before|after, from server/internal/screen/testdata/claude-2.1.353-plugin-ask-63.txt. Claude Code asks
it with AskUserQuestion's picker and no free-text field. "before": as a hub before #38023 reads it, taking "Turn it on"
(the choice above "Chat about this") for the free-text field with typed text in it; "after": its two choices as choices.
"""
import copy
import os

HELP = ("MOCK_SCREEN_PLUGIN=before|after  Claude Code's question about turning on a plugin on the review agent: as an "
        "older hub reads it (Turn it on as a free-text row), or with its two choices (#38023)")
MODE = os.environ.get("MOCK_SCREEN_PLUGIN", "")
MODES = ("before", "after")

SCREEN = ("⏺ The checks passed and the branch is ready to merge.\n\n✻ Worked for 17s\n\n" + "─" * 63 + "\n ☐ Plugins\n\n"
          "│ Turn on the plugin persona@persona?\n│ It was installed while this session was open. Turning it on\n"
          "│ also updates helper@example-plugins. This reloads your\n│ plugins, as /reload-plugins does.\n\n"
          "❯ 1. Not now\n  2. Turn it on\n" + "─" * 63 + "\n  3. Chat about this\n\n"
          "Enter to select · ↑/↓ to navigate · Esc to cancel\n")
QUESTION = ("Turn on the plugin persona@persona? It was installed while this session was open. Turning it on also "
            "updates helper@example-plugins. This reloads your plugins, as /reload-plugins does.")
# What the hub's parser makes of SCREEN (server/internal/screen ParseDialog), before and after #38023, revisions included.
DIALOGS = {
    "before": {"header": "Plugins", "question": QUESTION, "rev": "2dd85bcc3168", "options": [
        {"key": "1", "label": "Not now", "keys": ["1"]},
        {"key": "2", "label": "Type something.", "kind": "type_something", "keys": ["2"], "text": "Turn it on"},
        {"key": "3", "label": "Chat about this", "kind": "chat", "keys": ["3"]}]},
    "after": {"header": "Plugins", "question": QUESTION, "rev": "719128951b1c", "options": [
        {"key": "1", "label": "Not now", "keys": ["1"]},
        {"key": "2", "label": "Turn it on", "keys": ["2"]},
        {"key": "3", "label": "Chat about this", "kind": "chat", "keys": ["3"]}]},
}


def card(hub, mode):
    """The question's screen card as the hub sends it in `mode` (one of MODES)."""
    d = copy.deepcopy(DIALOGS[mode])
    return {"id": "scr_macbook_review_" + d["rev"], "machine_id": "macbook", "session_id": hub.REVIEW,
            "session_title": "检查 PR #42 的改动", "cwd": "/Users/me/code/weather", "kind": "screen",
            "created_at": hub.ago(minutes=1), "expires_at": hub.later(hours=24), "screen": SCREEN, "dialog": d}


def register(d):
    d.help(HELP)
    if MODE not in MODES:
        return
    d.hub.INTERACTIONS.append(card(d.hub, MODE))

    def again():
        """GET /mock/reset: the card back, unanswered."""
        ix = card(d.hub, MODE)
        for name in ("INTERACTIONS", "INTERACTION_HISTORY", "RESOLVED"):
            rows = getattr(d.hub, name)
            rows[:] = [x for x in rows if x["id"] != ix["id"]]
        d.hub.INTERACTIONS.append(ix)

    d.on_reset(again)
