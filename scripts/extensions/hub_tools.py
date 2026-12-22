#!/usr/bin/env python3
"""The hub's own assistant tool names, and the install rules an extension's mcp_tools must pass because of them.

  scripts/hub_tools.py check            every extension's mcp_tools pass the rules below (scripts/manifest.py check
                                        runs the same check)
  scripts/hub_tools.py families         the reserved tool families, one per line, with the hub tool that reserves it
  scripts/hub_tools.py update <dir>     rewrite scripts/hub-tools.json from a checkout of nwverse/persona at <dir>

scripts/hub-tools.json is the one place the hub's tool names are kept. They come from nwverse/persona (server/):

- internal/prompts/mcp.go ToolNames(): every built-in assistant tool is a file internal/prompts/mcp/<scene>/<name>.md,
  and its name is the file's name. `update` reads exactly those file names and records the checkout's commit.
- internal/extmgr/extensions.go reserves them for the hub: reg.Reserve("mcp_tools", prompts.ToolNames()...).
- internal/extension/mcp_tools.go holds the two rules a hub applies when it installs (or dry-runs) an extension:
  - MCPToolPrefix / Manifest.checkMCPTools: every tool name starts with the extension id without "-" plus "_"
    (persona-cards -> personacards_) and has at least one more character.
  - MCPToolFamily / Registry.mcpToolFamilyClashes: a name's family is the name up to and including its first "_"
    (kb_search -> kb_; a name without "_" is its own family, page -> page_). A tool in the family of any reserved
    name is refused with `mcp_tools: "<tool>" starts like the hub's own tools (<reserved name>)`, HTTP 400.

The two rules together mean an extension id whose prefix is itself a reserved family (persona -> persona_, beside the
hub's persona_settings) can declare no tool at all: the id has to change. A hub that adds tools adds families, so run
`update` against a current nwverse/persona main when it does; the check cannot see a hub newer than the list.
"""
import json
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
PATH = os.path.join(ROOT, "scripts", "extensions", "hub-tools.json")
SOURCE = "nwverse/persona server/internal/prompts/mcp/<scene>/<name>.md (prompts.ToolNames), reserved under " \
         "mcp_tools by server/internal/extmgr/extensions.go"
# What the hub takes as a tool name (server/internal/extension/mcp_tools.go mcpToolID); its own names follow it too,
# except that a built-in may lack the "_" an extension's prefix always gives.
TOOL_NAME = re.compile(r"[a-z][a-z0-9_]{0,63}")
PROMPTS_MCP = os.path.join("server", "internal", "prompts", "mcp")


def family(name):
    """The hub's MCPToolFamily: the name up to and including its first "_", or the name plus "_" without one."""
    before, sep, _ = name.partition("_")
    return before + "_" if sep else name + "_"


def prefix(extension_id):
    """The hub's MCPToolPrefix: what each of an extension's tool names starts with."""
    return extension_id.replace("-", "") + "_"


def load(path=None):
    """The hub's tool names from scripts/hub-tools.json, checked: sorted, unique, each a name the hub could have."""
    with open(path or PATH, encoding="utf-8") as f:
        data = json.load(f)
    if not isinstance(data, dict) or set(data) != {"source", "revision", "tools"}:
        raise ValueError("hub-tools.json: want exactly source, revision and tools")
    if not isinstance(data["revision"], str) or not re.fullmatch(r"[0-9a-f]{40}", data["revision"]):
        raise ValueError("hub-tools.json: revision is the nwverse/persona commit the names were read at")
    tools = data["tools"]
    if not isinstance(tools, list) or not tools or any(not isinstance(t, str) or not TOOL_NAME.fullmatch(t) for t in tools):
        raise ValueError("hub-tools.json: tools is a nonempty list of tool names")
    if tools != sorted(set(tools)):
        raise ValueError("hub-tools.json: tools must be sorted and unique (scripts/hub_tools.py update writes them so)")
    return tools


def reserved(tools):
    """{family: the first reserved name in it}, as the hub names the clash (the smallest name of the family)."""
    out = {}
    for name in sorted(tools):
        out.setdefault(family(name), name)
    return out


def check_manifest(extension_id, m, tools):
    """What a hub refuses in this manifest's mcp_tools because of its own tools or the id-derived prefix, as
    "extensions/<id>: …" lines; empty when a hub takes every tool."""
    contributes = m.get("contributes") if isinstance(m, dict) else None
    items = contributes.get("mcp_tools") if isinstance(contributes, dict) else None
    if not isinstance(items, list):
        return []
    families, want = reserved(tools), prefix(extension_id)
    where = "extensions/%s: mcp_tools" % extension_id
    bad = []
    if want in families:
        bad.append("%s: the id %r gives the tool prefix %s, a family the hub reserves (%s): no tool name can pass both "
                   "rules, so the extension id must change" % (where, extension_id, want, families[want]))
    for item in items:
        name = item.get("id") if isinstance(item, dict) else None
        if not isinstance(name, str):
            continue  # the schema check names a missing or mistyped id
        if not name.startswith(want) or name == want:
            bad.append("%s: %r must start with the extension prefix %s and have at least one more character"
                       % (where, name, want))
        clash = families.get(family(name))
        if clash:
            bad.append("%s: %r starts like the hub's own tools (%s): the hub refuses the %s family at install"
                       % (where, name, clash, family(name)))
    return bad


def scan(persona):
    """The hub's tool names in a checkout of nwverse/persona: every internal/prompts/mcp/**/<name>.md, as loadMCP walks
    them. A name defined twice is refused, as the hub refuses it."""
    top = os.path.join(persona, PROMPTS_MCP)
    if not os.path.isdir(top):
        raise ValueError("%s is not a checkout of nwverse/persona (no %s)" % (persona, PROMPTS_MCP))
    names = {}
    for dirpath, _, files in os.walk(top):
        for f in files:
            if not f.endswith(".md"):
                continue
            name, rel = f[:-3], os.path.relpath(os.path.join(dirpath, f), persona)
            if name in names:
                raise ValueError("%s: tool %s defined twice (also %s)" % (rel, name, names[name]))
            names[name] = rel
    if not names:
        raise ValueError("no tool files under %s" % top)
    for name in names:
        if not TOOL_NAME.fullmatch(name):
            raise ValueError("%s: %r is not a tool name" % (names[name], name))
    return sorted(names)


def dumps(revision, tools):
    return json.dumps({"source": SOURCE, "revision": revision, "tools": tools}, indent=2) + "\n"


def update(persona):
    tools = scan(persona)
    r = subprocess.run(["git", "-C", persona, "rev-parse", "HEAD"], capture_output=True, text=True)
    if r.returncode != 0:
        raise ValueError("git could not read the checkout's commit: %s" % (r.stderr.strip() or "git gave no error"))
    try:
        before = load()
    except (OSError, ValueError):
        before = []
    with open(PATH, "w", encoding="utf-8") as f:
        f.write(dumps(r.stdout.strip(), tools))
    added, gone = sorted(set(tools) - set(before)), sorted(set(before) - set(tools))
    print("hub-tools.json: %d tools at %s (+%d, -%d)" % (len(tools), r.stdout.strip(), len(added), len(gone)))


def check_all():
    """Every extensions/<id>/persona-extension.json, for scripts/hub_tools.py check (manifest.py check runs
    check_manifest itself, next to its other per-extension checks)."""
    import manifest as manifests

    tools, bad = load(), []
    for extension_id in manifests.ids():
        bad += check_manifest(extension_id, manifests.load(extension_id), tools)
    for b in bad:
        print(b, file=sys.stderr)
    return not bad


def main(argv):
    try:
        if argv == ["check"]:
            return 0 if check_all() else 1
        if argv == ["families"]:
            for fam, name in sorted(reserved(load()).items()):
                print("%s\t%s" % (fam, name))
            return 0
        if len(argv) == 2 and argv[0] == "update":
            update(argv[1])
            return 0
    except (OSError, ValueError) as e:
        print("hub-tools: %s" % e, file=sys.stderr)
        return 1
    print(__doc__.strip(), file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    sys.exit(main(sys.argv[1:]))
