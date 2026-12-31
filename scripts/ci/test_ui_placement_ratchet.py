"""Cross-client parity, slot and legacy-default guards for issue #28869."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
import ui_placement_parity as parity
import ui_placement_ratchet as ratchet
from ui_governance import budgets, discovery, gates, pages, policy, registry, slots
from ui_governance.parity import Default, Key, check_behavior, server_scopes

ROOT = Path(__file__).resolve().parents[2]
HOST = "web/src/views/ConversationActions.tsx"
PUBLISHER = "server/internal/extmgr/builtin_ui.go"
MANIFEST = "integrations/example/persona-extension.json"
CACHE_MONITOR = "server/extensions/cache-monitor/manifest.json"
CATALOG = parity.CATALOG


def catalog_sources(root):
    sources = {path: ratchet.source_without_comments((root / path).read_text(encoding="utf-8"))
               for path in ratchet.parity_paths(root) if path.startswith(CATALOG)}
    generated = root / parity.CATALOG_GEN
    if generated.is_file():
        sources[parity.CATALOG_GEN] = generated.read_text(encoding="utf-8")
    return sources


def mutate_catalog_json(text, fn):
    doc = json.loads(text)
    fn(doc)
    return json.dumps(doc, indent=2) + "\n"


def find_catalog_entry(doc, region_id, entry_id):
    for region in doc["regions"]:
        if region["region_id"] == region_id:
            for entry in region["entries"]:
                if entry["id"] == entry_id:
                    return region, entry
    raise KeyError((region_id, entry_id))


def pin_sidebar_badge(swift):
    badge = "core/navigation.conversation-row-direction-badge"
    enums = parity.blocks(r"\benum\s+\w+[^{]*\{", ratchet.source_without_comments(swift))
    # Count declarations before swift_cases merges duplicate case names.
    case = re.compile(r'\bcase\s+\w+\s*=\s*"' + re.escape(badge) + '"')
    owners = [(match, body) for match, body in enums for _ in case.finditer(body)]
    if len(owners) != 1:
        raise ValueError(f"Expected one case for {badge}, found {len(owners)}")
    match, body = owners[0]
    default = "var defaultVisibility: UIPlacementVisibility { .hidden }"
    if body.count(default) != 1:
        raise ValueError(f"Expected one hidden default for {badge}")
    start = match.end() + body.index(default)
    return swift[:start] + default.replace(".hidden", ".pinned") + swift[start + len(default):]


class GuardTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ui-placement-ratchet-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for path in (slots.PATH, registry.PROJECTIONS):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        # The production page policy lists real per-file pages and directory roots whose source
        # files do not exist in this synthetic repository (e.g. the HarmonyOS pages seeded by
        # #34465). This suite exercises the slot/parity/legacy gates, so own an empty neutral
        # contract here, matching test_changed_ratchets.RepositoryCase, rather than copying the
        # growing production manifest and tripping its missing-source audit.
        self.write(pages.PATH, json.dumps({"pages": []}))
        for path in ratchet.parity_paths(ROOT):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.write(HOST, "export const view = <PlacementActions ids={ids} />;\n")
        self.write(ratchet.SIDEBAR, 'export const TOP_PAGES: ReadonlySet<string> = new Set(["home", "inbox"]);\n')
        self.write(ratchet.OVERVIEW, 'export const SECTIONS = ["computers"] as const;\n'
                                    'export const ALWAYS_SHOWN: readonly string[] = [];\n')
        self.write(ratchet.SIDEBAR_CATALOG, 'const selected = { k: "tasks", top: true };\n')
        for path, name in ratchet.LEGACY_CONSTANTS.items():
            self.write(path, f'const {name} = "original";\n')
        self.write(CACHE_MONITOR, (ROOT / CACHE_MONITOR).read_text(encoding="utf-8"))
        self.write(PUBLISHER, 'var entries = []UIPlace{{ID: "original", Placement: "overview_card"}}\n')
        self.baseline = {
            ratchet.SIDEBAR: {"TOP_PAGES/home": 1, "TOP_PAGES/inbox": 1},
            ratchet.OVERVIEW: {"SECTIONS/computers": 1},
            ratchet.SIDEBAR_CATALOG: {"top/tasks/true": 1},
            PUBLISHER: {"overview_card/original": 1},
            **{path: {f"{name}/original": 1} for path, name in ratchet.LEGACY_CONSTANTS.items()},
        }
        self.save_baseline()

    def write(self, path, text):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text, encoding="utf-8")

    def save_baseline(self):
        self.write(ratchet.BASELINE_REL, json.dumps(self.baseline))

    def run_guard(self, *args):
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            status = ratchet.main(["--root", str(self.root), *args])
        return status, stdout.getvalue() + stderr.getvalue()

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.root), *args], encoding="utf-8").strip()

    def commit(self, title):
        self.git("add", "-A")
        self.git("-c", "user.name=CI", "-c", "user.email=ci@example.com", "commit", "-qm", title)
        return self.git("rev-parse", "HEAD")

    def replace(self, path, before, after):
        source = (self.root / path).read_text(encoding="utf-8")
        self.assertIn(before, source)
        self.write(path, source.replace(before, after, 1))

    def mutate_catalog(self, fn):
        raw = (self.root / parity.CATALOG_GEN).read_text(encoding="utf-8")
        self.write(parity.CATALOG_GEN, mutate_catalog_json(raw, fn))

    def test_catalog_move_requires_live_bindings_against_the_merge_base(self):
        old, new = "apple/PersonaWatch/Panel.swift", "apple/PersonaWatch/Shell/Panel.swift"
        source = "struct Panel {}"
        self.write(old, source)
        data = json.loads((self.root / slots.PATH).read_bytes())
        data["slots"].append(dict(client="watchos", surface="tools", adapter="swiftui",
                                  binding={old: {"containers": ["Panel"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.git("init", "-qb", "main")
        base = self.commit("Register the watch host")
        self.git("switch", "-qc", "change")
        binding = data["slots"][-1]["binding"]
        binding[new] = binding.pop(old)
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        (self.root / old).unlink()
        self.assertIn("requires both live sources", self.run_guard("--base", base)[1])
        self.write(new, source)
        self.assertEqual(self.run_guard("--base", base)[0], 0)

    def retire_a_host(self):
        """A registered host whose slot is dropped with a retirement record, its file still there; the base commit."""
        path = "apple/PersonaWatch/OldPanel.swift"
        self.write(path, "struct OldPanel {}")
        data = json.loads((self.root / slots.PATH).read_bytes())
        row = dict(client="watchos", surface="tools", adapter="swiftui", binding={path: {"containers": ["OldPanel"]}})
        data["slots"].append(row)
        self.write(slots.PATH, json.dumps(data))
        self.git("init", "-qb", "main")
        base = self.commit("Register the watch host")
        self.git("switch", "-qc", "change")
        data["slots"].remove(row)
        data.setdefault("retirements", []).append(dict(
            path=path, issue="#1", reason="The old panel was removed with its page.",
            slots=[dict(client="watchos", surface="tools", adapter="swiftui", role="containers", symbol="OldPanel")]))
        self.write(slots.PATH, json.dumps(data))
        return path, base

    def test_a_retirement_passes_once_its_file_is_gone_from_the_merge_base(self):
        path, base = self.retire_a_host()
        (self.root / path).unlink()
        self.assertEqual(self.run_guard("--base", base)[0], 0, self.run_guard("--base", base)[1])

    def test_a_retirement_is_refused_while_its_file_is_there(self):
        _, base = self.retire_a_host()
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1)
        self.assertIn("source still exists in the merge", output)
        self.assertIn("removed managed slot watchos / tools", output)

    def _register_watch_slots(self, path, names):
        data = json.loads((self.root / slots.PATH).read_bytes())
        row = dict(client="watchos", surface="tools", adapter="swiftui",
                   binding={path: {"builders": list(names)}})
        data["slots"].append(row)
        self.write(slots.PATH, json.dumps(data))
        return data, row

    def test_stale_name_cleanup_requires_ordinary_files_on_both_sides(self):
        target = "apple/PersonaWatch/RealTools.swift"
        path = "apple/PersonaWatch/Tools.swift"
        self.write(target, "struct OtherView {}\n")
        self.write(path, "struct Tools { func liveTool() {} }\n")
        data, row = self._register_watch_slots(path, ["liveTool", "goneTool"])
        self.git("init", "-qb", "main")
        base = self.commit("Register live and stale watch tools")
        self.git("switch", "-qc", "change")

        # Stale name dropped while live name stays -> allowed when both sides are ordinary files.
        row["binding"][path]["builders"] = ["liveTool"]
        self.write(slots.PATH, json.dumps(data))
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 0, output)

        # Dropping a live name is refused.
        row["binding"][path]["builders"] = ["goneTool"]
        self.write(slots.PATH, json.dumps(data))
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1)
        self.assertIn("removed managed slot watchos / tools / swiftui / apple/PersonaWatch/Tools.swift / builders / liveTool",
                      output)

        # Working-tree missing file cannot prove a symbol is stale.
        row["binding"][path]["builders"] = ["liveTool"]
        self.write(slots.PATH, json.dumps(data))
        (self.root / path).unlink()
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1)
        self.assertIn("removed managed slot watchos / tools / swiftui / apple/PersonaWatch/Tools.swift / builders / goneTool",
                      output)

        # Working-tree symbolic link cannot prove a symbol is stale.
        (self.root / path).symlink_to("RealTools.swift")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1)
        self.assertIn("removed managed slot watchos / tools / swiftui / apple/PersonaWatch/Tools.swift / builders / goneTool",
                      output)

    def test_apple_conversation_tools_and_header_registrations_stay_intact(self):
        from ui_governance import native_host_guard
        catalog = slots.Catalog((ROOT / slots.PATH).read_bytes())
        host_path = "apple/Persona/Views/Chat/ChatComposerHost.swift"
        expected_tool_entries = {
            ("apple", "conversation-tools", "swiftui", host_path, "builders", "moduleMenuItems"),
            ("apple", "conversation-tools", "swiftui", host_path, "builders", "extensionPrompts"),
            ("apple", "conversation-tools", "swiftui", host_path, "builders", "quickCommands"),
            ("apple", "conversation-tools", "swiftui", host_path, "builders", "phoneEffort"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "voiceMenuItem"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "mentionMenuItem"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "composerNotes"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "StarterPhoneEffort"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "PhoneEffortMenu"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "PhoneEffortSource"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "phoneEffortSource"),
            ("apple", "conversation-tools", "swiftui", host_path, "bindings", "applyPhoneEffort"),
        }
        actual_tool_entries = {e for e in catalog.entries if len(e) == 6 and e[3] == host_path}
        self.assertEqual(actual_tool_entries, expected_tool_entries)
        # Helper files hold 0 actions / 0 display_edges and stay unregistered as independent hosts.
        for helper in (
            "apple/Persona/Views/Chat/ComposerSupportingViews.swift",
            "apple/Persona/Views/Chat/ComposerMenusAndPrompts.swift",
        ):
            self.assertNotIn(helper, catalog.roles)
        # All 12 symbols are live in ChatComposerHost.swift and native action count stays 14.
        host_bytes = (ROOT / host_path).read_bytes()
        host_text = host_bytes.decode("utf-8")
        src = native_host_guard.Source(host_text, "swift")
        regs = list(native_host_guard.regions(host_path, src, catalog.builders[host_path]))
        found_actions = [a for start, end, scope in regs
                         for a in native_host_guard.actions(host_path, src, start, end, scope, strict=True)]
        self.assertEqual(len(found_actions), 14)
        # Dropping any of the 3 reference bindings while still live in ChatComposerHost.swift is caught.
        raw_catalog = (ROOT / slots.PATH).read_text(encoding="utf-8")
        for ref_symbol in ("PhoneEffortSource", "phoneEffortSource", "applyPhoneEffort"):
            dropped = raw_catalog.replace(f', "{ref_symbol}"', "")
            self.assertNotEqual(dropped, raw_catalog)
            candidate = slots.Catalog(dropped.encode("utf-8"))
            losses = catalog.losses(candidate, before={host_path: host_bytes}, after={host_path: host_bytes})
            self.assertIn(f"{slots.PATH}: removed managed slot apple / conversation-tools / swiftui / {host_path} / bindings / {ref_symbol}", losses)
        header_path = "apple/Persona/Views/Chat/ChatView.swift"
        expected_header_entries = {
            ("apple", "conversation-header", "swiftui", header_path, "containers", "devChrome"),
            ("apple", "conversation-header", "swiftui", header_path, "containers", "headerRowOne"),
            ("apple", "conversation-header", "swiftui", header_path, "containers", "sideHeader"),
            ("apple", "conversation-header", "swiftui", header_path, "containers", "sideHeaderRows"),
            ("apple", "conversation-header", "swiftui", header_path, "containers", "toolbar"),
            ("apple", "conversation-header", "swiftui", header_path, "builders", "hostedMenuActions"),
            ("apple", "conversation-header", "swiftui", header_path, "builders", "legacyMoreMenuItems"),
            ("apple", "conversation-header", "swiftui", header_path, "builders", "moreMenuItems"),
            ("apple", "conversation-header", "swiftui", header_path, "builders", "sideButtons"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "headerBack"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "headerBackButton"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "hostedMenuItems"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "infoTitleButton"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "moreMenu"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "pinnedAgentShortcut"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "sessionTitleControl"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "sideBarItems"),
            ("apple", "conversation-header", "swiftui", header_path, "bindings", "workspaceShortcuts"),
        }
        actual_header_entries = {e for e in catalog.entries if len(e) == 6 and e[3] == header_path}
        self.assertEqual(actual_header_entries, expected_header_entries)

    def test_base_symlink_is_rejected_as_stale_move_and_retirement_evidence(self):
        real = "apple/PersonaWatch/Target.swift"
        old = "apple/PersonaWatch/LinkedTools.swift"
        new = "apple/PersonaWatch/MovedTools.swift"
        self.write(real, "struct Target {}\n")
        (self.root / old).symlink_to("Target.swift")
        data, row = self._register_watch_slots(old, ["goneTool"])
        self.git("init", "-qb", "main")
        base = self.commit("Register symlinked watch host")
        self.git("switch", "-qc", "change")

        # Replace worktree symlink with an ordinary file so only base is a symlink.
        (self.root / old).unlink()
        self.write(old, "struct LinkedTools {}\n")
        data["slots"].remove(row)
        self.write(slots.PATH, json.dumps(data))
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("removed managed slot watchos / tools / swiftui / apple/PersonaWatch/LinkedTools.swift / builders / goneTool",
                      output)

        # Retirement: base symlink must not prove an ordinary source existed at base.
        data["retirements"] = [dict(
            path=old, issue="#1", reason="Attempt to retire a symlink.",
            slots=[dict(client="watchos", surface="tools", adapter="swiftui", role="builders", symbol="goneTool")])]
        self.write(slots.PATH, json.dumps(data))
        (self.root / old).unlink()
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("requires a non-empty source in the base tree", output)

        # Move: base symlink must not prove a live source existed at base.
        data.pop("retirements")
        data["slots"].append(dict(client="watchos", surface="tools", adapter="swiftui",
                                  binding={new: {"builders": ["goneTool"]}}))
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        self.write(new, "func goneTool() {}\n")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("requires both live sources", output)

    def test_move_rejects_preexisting_base_symlink_destination(self):
        real = "apple/PersonaWatch/RealDest.swift"
        old = "apple/PersonaWatch/Panel.swift"
        new = "apple/PersonaWatch/Shell/Panel.swift"
        source = "struct Panel {}\n"
        self.write(old, source)
        self.write(real, "struct RealDest {}\n")
        (self.root / new).parent.mkdir(parents=True, exist_ok=True)
        (self.root / new).symlink_to("../RealDest.swift")
        data, _ = self._register_watch_slots(old, ["Panel"])
        self.git("init", "-qb", "main")
        base = self.commit("Register watch host and pre-existing symlink destination")
        self.git("switch", "-qc", "change")
        binding = data["slots"][-1]["binding"]
        binding[new] = binding.pop(old)
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        (self.root / old).unlink()
        (self.root / new).unlink()
        self.write(new, source)
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("expected a source move to a new file", output)

    def test_move_rejects_worktree_symlink_destination(self):
        old, new = "apple/PersonaWatch/Panel.swift", "apple/PersonaWatch/Shell/Panel.swift"
        real = "apple/PersonaWatch/Shell/RealPanel.swift"
        source = "struct Panel {}\n"
        self.write(old, source)
        data = json.loads((self.root / slots.PATH).read_bytes())
        data["slots"].append(dict(client="watchos", surface="tools", adapter="swiftui",
                                  binding={old: {"containers": ["Panel"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.git("init", "-qb", "main")
        base = self.commit("Register the watch host")
        self.git("switch", "-qc", "change")
        binding = data["slots"][-1]["binding"]
        binding[new] = binding.pop(old)
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        (self.root / old).unlink()
        self.write(real, source)
        (self.root / new).symlink_to("RealPanel.swift")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("requires both live sources", output)

    def test_move_rejects_worktree_symlink_left_at_old_path(self):
        old, new = "apple/PersonaWatch/Panel.swift", "apple/PersonaWatch/Shell/Panel.swift"
        source = "struct Panel {}\n"
        self.write(old, source)
        data = json.loads((self.root / slots.PATH).read_bytes())
        data["slots"].append(dict(client="watchos", surface="tools", adapter="swiftui",
                                  binding={old: {"containers": ["Panel"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.git("init", "-qb", "main")
        base = self.commit("Register the watch host")
        self.git("switch", "-qc", "change")
        binding = data["slots"][-1]["binding"]
        binding[new] = binding.pop(old)
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        (self.root / old).unlink()
        self.write(new, source)
        (self.root / old).symlink_to("Shell/Panel.swift")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("expected a source move to a new file", output)

        # Dangling symlink left at old path must also be rejected.
        (self.root / old).unlink()
        (self.root / old).symlink_to("Missing.swift")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("expected a source move to a new file", output)

    def test_retirement_rejects_directory_symlink_parent_and_unreadable_path(self):
        path, base = self.retire_a_host()
        target = self.root / path
        target.unlink()
        target.mkdir()
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("source still exists in the merge", output)

        # Symlinked parent directory must also block retirement.
        target.rmdir()
        real_dir = self.root / "apple/RealWatch"
        real_dir.mkdir(parents=True)
        link_path = self.root / "apple/PersonaWatch"
        backup_dir = self.root / "apple/PersonaWatchBackup"
        link_path.rename(backup_dir)
        link_path.symlink_to("RealWatch")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("source still exists in the merge", output)
        link_path.unlink()
        backup_dir.rename(link_path)

        # Non-ENOENT OSError (e.g. EACCES) must fail closed (exit 2), never prove deletion.
        import os
        from unittest import mock
        real_lstat = os.lstat

        def deny_target(p, *args, **kwargs):
            if Path(p) == target:
                raise PermissionError(13, "Permission denied", str(p))
            return real_lstat(p, *args, **kwargs)

        with mock.patch("os.lstat", side_effect=deny_target):
            with self.assertRaises(PermissionError):
                ratchet.check(self.root, base)

    def test_stale_name_cleanup_rejects_symlinked_parent_directory(self):
        path = "apple/PersonaWatch/Dir/Tools.swift"
        self.write(path, "struct Tools { func liveTool() {} }\n")
        data, row = self._register_watch_slots(path, ["liveTool", "goneTool"])
        self.git("init", "-qb", "main")
        base = self.commit("Register host under ordinary directory")
        self.git("switch", "-qc", "change")
        # Replace ONLY the worktree parent directory with a symlink.
        real_dir = self.root / "apple/PersonaWatch/RealDir"
        real_dir.mkdir(parents=True)
        (real_dir / "Tools.swift").write_text("struct Tools { func liveTool() {} }\n", encoding="utf-8")
        link_dir = self.root / "apple/PersonaWatch/Dir"
        (link_dir / "Tools.swift").unlink()
        link_dir.rmdir()
        link_dir.symlink_to("RealDir")
        row["binding"][path]["builders"] = ["liveTool"]
        self.write(slots.PATH, json.dumps(data))
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("removed managed slot watchos / tools / swiftui / apple/PersonaWatch/Dir/Tools.swift / builders / goneTool",
                      output)

    def test_directory_with_managed_child_and_file_parent_blocker_are_occupied(self):
        old = "apple/PersonaWatch/Host.swift"
        new = "apple/PersonaWatch/Shell/Host.swift"
        self.write(old, "struct Host {}\n")
        # Pre-existing directory containing a .swift file at base migration destination.
        self.write(f"{new}/Child.swift", "struct Child {}\n")
        data, row = self._register_watch_slots(old, ["Host"])
        # Also register a path beneath an ordinary file at base.
        blocker = "apple/PersonaWatch/Blocker.swift"
        self.write(blocker, "struct Blocker {}\n")
        self.git("init", "-qb", "main")
        base = self.commit("Register watch host, dir destination, and file blocker")
        self.git("switch", "-qc", "change")

        # Move to pre-existing directory containing a child .swift file must fail.
        move_data = json.loads(json.dumps(data))
        move_data["slots"][-1]["binding"] = {new: {"builders": ["Host"]}}
        move_data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(move_data))
        (self.root / old).unlink()
        (self.root / f"{new}/Child.swift").unlink()
        (self.root / new).rmdir()
        self.write(new, "struct Host {}\n")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("expected a source move to a new file", output)

        # Move to a path blocked by an ordinary parent file at base must fail.
        blocked_dest = f"{blocker}/Sub.swift"
        move_data["slots"][-1]["binding"] = {blocked_dest: {"builders": ["Host"]}}
        move_data["migrations"] = [{"from": old, "to": blocked_dest}]
        self.write(slots.PATH, json.dumps(move_data))
        (self.root / new).unlink()
        (self.root / blocker).unlink()
        self.write(blocked_dest, "struct Host {}\n")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("expected a source move to a new file", output)

        # Retirement blocked by a directory containing a .swift child must fail.
        ret_data = json.loads(json.dumps(data))
        ret_data["slots"] = [s for s in ret_data["slots"] if old not in s.get("binding", {})]
        ret_data["retirements"] = [dict(
            path=old, issue="#1", reason="Remove host.",
            slots=[dict(client="watchos", surface="tools", adapter="swiftui", role="builders", symbol="Host")])]
        self.write(slots.PATH, json.dumps(ret_data))
        (self.root / blocked_dest).unlink()
        self.write(f"{old}/Child.swift", "struct Child {}\n")
        status, output = self.run_guard("--base", base)
        self.assertEqual(status, 1, output)
        self.assertIn("source still exists in the merge", output)

    def test_page_controls_are_incremental_only(self):
        self.write("web/package-lock.json", (ROOT / "web/package-lock.json").read_text(encoding="utf-8"))
        self.git("init", "-qb", "main")
        base = self.commit("Register the current placements")
        self.write(HOST, "export const view = <><button /><IconButton /></>;")
        self.assertEqual(self.run_guard("--base", base)[0], 0)
        head = self.commit("Add page-local controls")
        if (ROOT / "web/node_modules/typescript/lib/typescript.js").is_file():
            self.assertIn("IconButton", str(changed_ratchets.check(self.root, base, head)[0]))
        else:
            with self.assertRaisesRegex(changed_ratchets.CheckError, "Missing TypeScript"):
                changed_ratchets.check(self.root, base, head)

    def test_copy_and_style_edits_leave_both_core_and_module_actions_unchanged(self):
        for path in ("web/package-lock.json", discovery.CLASSIFICATION):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.write(HOST, '<button className="plain" onClick={openCall}>Call</button>')
        self.git("init", "-qb", "main")
        self.write("web/src/modules/voice/Audio.tsx", '<button onClick={selectDevice}>Device</button>')
        base = self.commit("Show a call button and device picker")
        self.write(HOST, '<button className="accent" onClick={openCall}>Start call</button>')
        self.write("web/src/modules/voice/Audio.tsx", '<button onClick={selectDevice}>Microphone</button>')
        head = self.commit("Restyle the same action and edit module copy")
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])

    def test_fixture_only_change_checks_the_candidate_not_the_checkout(self):
        self.git("init", "-qb", "main")
        base = self.commit("Cover every placement scope")
        self.replace(parity.BEHAVIOR, '"ios:compact"', '"macos:regular"')
        head = self.commit("Offer mobile choices on the wrong platform")
        self.assertIn("mobile scopes", self.run_guard()[1])
        self.git("restore", "--source", base, "--", parity.BEHAVIOR)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", "\n".join(failures))

    def test_incomplete_or_inconsistent_behavior_cannot_pass(self):
        original = (self.root / parity.BEHAVIOR).read_text(encoding="utf-8")
        for change, diagnostic in (
            (lambda data: data["web"]["choices"].pop(), "six distinct"),
            (lambda data: data["web"]["entry_choices"].pop(), "Web entry choices"),
            (lambda data: data["web"]["entry_choices"][1].update(id="core/conversation.share"), "Web entry choices"),
            (lambda data: data["web"]["entry_choices"][0].update(slots=["bottom-bar"]), "unexpected Web entry fields"),
            (lambda data: data["web"]["entry_choices"][0].update(scope="ios:regular"), "unexpected Web entry fields"),
            (lambda data: next(c for c in data["web"]["entry_choices"]
                               if c["id"] == "core/navigation.sidebar-usage")["variants"].reverse(),
             "wrong Web variants or default"),
            (lambda data: next(c for c in data["web"]["entry_choices"]
                               if c["id"] == "core/navigation.sidebar-usage")["visibilities"].insert(1, "more"),
             "unsupported Web visibility"),
            (lambda data: data["web"]["slots"].append("in-composer-left"), "missing Web composer docks"),
            (lambda data: data["web"]["composer_slots"].update(capability="other"), "composer_slots capability"),
            (lambda data: data["web"]["composer_slots"].update(query="view=1"), "composer_slots capability"),
            (lambda data: data["web"]["composer_slots"]["slots"].pop(), "composer_slots capability"),
            (lambda data: data["web"]["composer_slots"]["defaults"].pop(), "fifteen distinct defaults"),
            (lambda data: data["web"]["composer_slots"]["defaults"][0].update(slot="in-composer-right"), "wrong leading composer default"),
            (lambda data: data["web"]["composer_slots"]["defaults"][3].update(slot="in-composer-right"), "wrong status or meter"),
            (lambda data: data["web"]["composer_slots"]["defaults"][1].update(slot="in-composer-left"), "wrong trailing composer default"),
            (lambda data: data["web"].update(slot_defaults=[]), "slot_defaults moved"),
            (lambda data: data["cases"].pop(), "four distinct"),
            (lambda data: data["cases"][0]["after"].clear(), "non-minimal"),
            (lambda data: data["cases"][0]["inComposer"].remove("module/voice/dictation"), "incomplete Web plan"),
            (lambda data: data["mixed"]["after"].pop(), "status reorder"),
            (lambda data: data["mixed"]["steps"][0].update(legacy="hidden"), "V1 fallback"),
            (lambda data: data["sidebar"]["expected"]["sidebar_omitted"].clear(), "sidebar mask"),
        ):
            with self.subTest(diagnostic=diagnostic):
                data = json.loads(original)
                change(data)
                self.write(parity.BEHAVIOR, json.dumps(data))
                status, output = self.run_guard()
                self.assertEqual(status, 1, output)
                self.assertIn(diagnostic, output)

    def test_composer_slot_views_keep_legacy_and_incremental_lists(self):
        original = (ROOT / parity.BEHAVIOR).read_text(encoding="utf-8")
        scopes = dict(server_scopes(catalog_sources(ROOT)))
        data = json.loads(original)
        self.assertEqual(data["web"]["slots"], ["in-composer", "bottom-bar"])
        self.assertEqual(data["web"]["composer_slots"]["slots"],
                         ["in-composer-left", "in-composer-right", "bottom-bar"])
        check_behavior(data, scopes)

    def test_effective_defaults_and_form_factor_drift(self):
        sources = {path: (self.root / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(self.root)}

        def promote_share(doc):
            _, entry = find_catalog_entry(doc, "core/conversation.header", "core/conversation.share")
            entry["scopes"]["android:compact"]["released"]["visibility"] = "pinned"

        def promote_all_released(doc):
            for region in doc["regions"]:
                for entry in region["entries"]:
                    for scope_state in entry["scopes"].values():
                        scope_state["released"]["visibility"] = "pinned"

        def move_harmony_files_scope(doc):
            region, entry = find_catalog_entry(doc, "core/conversation.header", "core/conversation.files")
            entry["scopes"]["harmony:regular"] = entry["scopes"].pop("harmony:compact")
            region["scopes"]["harmony:compact"]["released"]["order"].remove("core/conversation.files")
            region["scopes"]["harmony:compact"]["recommended"]["order"].remove("core/conversation.files")
            region["scopes"]["harmony:regular"]["released"]["order"].append("core/conversation.files")
            region["scopes"]["harmony:regular"]["recommended"]["order"].append("core/conversation.files")

        for label, mutate, scope, entry in (
            ("share_released_pinned", promote_share, "android:compact", "conversation.share"),
            ("all_released_pinned", promote_all_released, "android:compact", "conversation.share"),
            ("harmony_files_form_factor", move_harmony_files_scope, "harmony:compact", "conversation.files"),
        ):
            with self.subTest(label=label):
                mutated = mutate_catalog_json(sources[parity.CATALOG_GEN], mutate)
                problems = ratchet.parity_failures({**sources, parity.CATALOG_GEN: mutated})
                self.assertTrue(any(scope in problem and entry in problem for problem in problems), problems)

        for path, old, new, scope, entry in (
            (parity.HARMONY_CHAT, "formFactor === 'compact'", "formFactor === 'regular'", "harmony:regular", "conversation.files"),
            (parity.ANDROID_HEADER, "UIPlacementVisibility.More", "UIPlacementVisibility.Pinned", "android:regular", "conversation.share"),
            (parity.APPLE_HEADER, "self == .overview || self == .files", "self == .overview || self == .newChat || self == .files", "ios:regular", "conversation.new-chat"),
            (parity.APPLE_HEADER, ".mac ? .pinned", ".mac ? .more", "macos:regular", "conversation.terminal"),
            ("web/src/views/chat/conversation-header-placements.ts", 'return "hidden";', 'return "more";',
             "web:regular", "conversation.chat-width"),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                problems = ratchet.parity_failures({**sources, path: sources[path].replace(old, new, 1)})
                self.assertTrue(any(scope in problem and entry in problem for problem in problems), problems)

    def test_web_entry_comments_do_not_hide_the_next_declaration(self):
        # The direction-okr collection entry was retired with PR A; exercise the same
        # comment-before-declaration parse guard on another hidden Web entry (panorama).
        path = "web/src/views/tasks/tasks-board-toolbar-placements.ts"
        source = (ROOT / path).read_text(encoding="utf-8")
        entry = "module/task-workspace/panorama"
        target = "    [TASKS_PANORAMA]:"
        self.assertEqual(source.count(target), 1)
        commented = source.replace(
            target,
            "    // Comment inside an entries block must not break raw web_runtime parsing (#41902).\n" + target,
            1,
        )
        declarations = list(parity.web_runtime({path: commented}, "regular"))
        self.assertIn((entry, "hidden"),
                      [(entry_id, default.default_visibility)
                       for region, entry_id, default in declarations
                       if region == "core/tasks.board-toolbar"])

        changed = commented.replace(
            '[TASKS_PANORAMA]: { defaultVisibility: "hidden" as UIPlacementVisibility }',
            '[TASKS_PANORAMA]: { defaultVisibility: "pinned" as UIPlacementVisibility }',
            1,
        )
        sources = {p: (ROOT / p).read_text(encoding="utf-8") for p in ratchet.parity_paths(ROOT)}
        problems = ratchet.parity_failures({**sources, path: changed})
        self.assertTrue(any(entry in problem and "pinned" in problem for problem in problems), problems)

    def test_scoped_model_binding_must_match_the_behavior_matrix(self):
        def drop_ios_model(doc):
            region, entry = find_catalog_entry(doc, "core/composer.actions", "core/composer.model")
            for scope in ("ios:compact", "ios:regular"):
                entry["scopes"].pop(scope, None)
                for bucket in ("released", "recommended"):
                    if "core/composer.model" in region["scopes"][scope][bucket]["order"]:
                        region["scopes"][scope][bucket]["order"].remove("core/composer.model")

        self.mutate_catalog(drop_ios_model)
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", output)
        self.assertIn("ios: no server binding for core/composer.actions: core/composer.model", output)

    def test_voice_call_promotion_fails_even_with_matching_go_projections(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep voice calls hidden by default")
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                def promote_voice_call(doc, target=value):
                    for region_id in ("core/composer.trailing-actions", "core/composer.actions"):
                        _, entry = find_catalog_entry(doc, region_id, "module/voice/call")
                        for state in entry["scopes"].values():
                            state["recommended"]["visibility"] = target
                            state["released"]["visibility"] = target

                self.write(parity.CATALOG_GEN,
                           mutate_catalog_json((ROOT / parity.CATALOG_GEN).read_text(encoding="utf-8"), promote_voice_call))
                self.write(registry.PROJECTIONS,
                           (ROOT / registry.PROJECTIONS).read_text(encoding="utf-8").replace(
                               "module/voice/call=hidden", f"module/voice/call={value}"))
                head = self.commit(f"Promote voice calls to {value}")
                failures, _, _ = changed_ratchets.check(self.root, base, head)
                self.assertNotIn("scoped Core defaults", "\n".join(failures))
                for host, region in (("web", "trailing-actions"), ("ios", "actions")):
                    for size in parity.SIZES:
                        key = parity.Key(f"core/composer.{region}", "module/voice/call", host, size)
                        self.assertIn(f"{key} increases exposure: hidden -> {value}", failures)
                        # A shipped position for older hubs does not change the registered default.
                        self.assertIn(f"{key} releases {value} but the client defaults to hidden", failures)

    def test_both_gates_require_dictation_on_all_four_clients(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register dictation")
        for path in (parity.WEB, parity.APPLE_ACTIONS, parity.ANDROID_ACTIONS, parity.HARMONY_CHAT):
            self.replace(path, "module/voice/dictation", "module/voice/typo")
        head = self.commit("Misspell dictation registrations")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for host in ("web", "ios", "android", "harmony"):
            for size in parity.SIZES:
                diagnostic = (f"{host}: missing registration for core/composer.actions: "
                              f"module/voice/dictation ({host}:{size})")
                self.assertIn(diagnostic, output)
                self.assertIn(diagnostic, failures)

    def test_both_gates_reject_missing_extra_and_misspelled_registrations(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")
        self.replace(parity.WEB, '"core/conversation.nav-rail",', '/* "core/conversation.nav-rail", */')
        self.replace(parity.APPLE_PROCESS, '[.backgroundActivity, .answer]', '[.backgroundActivity, .answer, .workSteps]')
        self.replace(parity.APPLE_ACTIONS, 'entries: [messages]', 'entries: []')
        self.replace(parity.ANDROID_HEADER, 'Find("find",', 'Find("findd",')
        self.replace(parity.HARMONY_CHAT, "{ id: TOPICS_PLACEMENT,", "{ id: 'core/conversation.extra',")
        head = self.commit("Change registrations without updating the recommendation")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for diagnostic in (
            "web: missing registration for core/conversation.chrome: core/conversation.nav-rail",
            "macos: no server binding for core/message.process-blocks: core/message.work-steps",
            "ios: missing registration for core/navigation.mobile-tab-bar: core/navigation.phone-messages",
            "android: missing registration for core/conversation.header: core/conversation.find",
            "android: no server binding for core/conversation.header: core/conversation.findd",
            "harmony: missing registration for core/conversation.header: core/conversation.topics",
            "harmony: no server binding for core/conversation.header: core/conversation.extra",
        ):
            with self.subTest(diagnostic=diagnostic):
                self.assertIn(diagnostic, output)
                self.assertIn(diagnostic, "\n".join(failures))

    def test_server_only_change_uses_scoped_bindings_not_visibility_overrides(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")

        def mutate_bindings(doc):
            region, files = find_catalog_entry(doc, "core/conversation.header", "core/conversation.files")
            files["scopes"].pop("harmony:compact", None)
            for bucket in ("released", "recommended"):
                region["scopes"]["harmony:compact"][bucket]["order"].remove("core/conversation.files")
            _, tasks = find_catalog_entry(doc, "core/conversation.header", "core/conversation.tasks")
            tasks["scopes"]["macos:regular"] = {
                "released": {"visibility": "pinned"},
                "recommended": {"visibility": "pinned"},
            }
            for bucket in ("released", "recommended"):
                region["scopes"]["macos:regular"][bucket]["order"].append("core/conversation.tasks")

        self.mutate_catalog(mutate_bindings)
        head = self.commit("Change a scoped and a global binding")
        self.assertEqual(self.run_guard()[0], 1)
        self.git("restore", "--source", base, "--", parity.CATALOG_GEN)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertIn("scoped Core defaults vs Go projections", "\n".join(failures))
        self.assertIn("macos:regular core/conversation.header: core/conversation.tasks is newly supported", "\n".join(failures))
        self.assertIn("harmony: no server binding for core/conversation.header: core/conversation.files", "\n".join(failures))
        self.assertIn("macos: missing registration for core/conversation.header: core/conversation.tasks", "\n".join(failures))

    def test_mac_secondary_defaults(self):
        sources = {path: (self.root / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(self.root)}
        legacy = "isHostedOnMac ? .pinned : defaultVisibility"
        per_action = "isHostedOnMac ? macDefaultVisibility : defaultVisibility"
        swift = sources[parity.APPLE_SECONDARY]
        override = "var macDefaultVisibility: UIPlacementVisibility { .pinned }"

        def problems(source):
            return ratchet.parity_failures({**sources, parity.APPLE_SECONDARY: source})

        self.assertEqual(problems(swift), [])
        old = swift.replace(per_action, legacy)
        drift = problems(old.replace(legacy, "isHostedOnMac ? .hidden : defaultVisibility"))
        self.assertIn("macos:regular core/agents.directory-actions: core/agents.directory-search "
                      "releases pinned but the client defaults to hidden", drift)
        with self.assertRaisesRegex(parity.PlacementError, "isHostedOnMac"):
            problems(old.replace(legacy, "defaultVisibility"))

        # Supply the incoming Apple and catalog declarations until they land together.
        if legacy in swift:
            agents = "var isHostedOnMac: Bool { self == .search || self == .filters }"
            swift = swift.replace(legacy, per_action).replace(agents, agents + "\n    public " + override)
            fallback = "var macDefaultVisibility: UIPlacementVisibility { defaultVisibility }"
            swift = swift.replace("var id:", fallback + "\n    var id:", 1)
            swift = swift.replace("case inboxList =", 'case sidebar = "core/navigation.sidebar-conversations"\n'
                                                     '    case inboxList =')
            swift = swift.replace("case .inboxList:", "case .sidebar: SidebarPlacement.allCases\n        case .inboxList:")
            swift += '''
                enum SidebarPlacement: String, SecondaryPlacementAction {
                    case badge = "core/navigation.conversation-row-direction-badge"
                    var defaultVisibility: UIPlacementVisibility { .hidden }
                    var isHostedOnMac: Bool { true }
                }'''
            catalog = CATALOG + "recommendation_navigation.go"
            sources[catalog] = sources[catalog].replace(
                'web("core/navigation.conversation-row-direction-badge", hidden)',
                'hostedPlacement("core/navigation.conversation-row-direction-badge", hidden, "web", "ios", "macos")')
        self.assertEqual(problems(swift), [])
        hidden_override = swift.replace(override, override.replace(".pinned", ".hidden"), 1)
        for mutated, before, after, entry in (
            (hidden_override, "pinned", "hidden", "agents.directory-search"),
            (pin_sidebar_badge(swift), "hidden", "pinned", "conversation-row-direction-badge"),
        ):
            with self.subTest(entry=entry):
                drift = problems(mutated)
                message = f"{entry} releases {before} but the client defaults to {after}"
                self.assertTrue(any("macos:regular" in p and message in p for p in drift), drift)

    def test_sidebar_badge_mutation_requires_one_target(self):
        badge = '''enum Sidebar: String, SecondaryPlacementAction {
    case directionBadge = "core/navigation.conversation-row-direction-badge"
    public var defaultVisibility: UIPlacementVisibility { .hidden }
    public var isHostedOnMac: Bool { true }
}
'''
        earlier = badge.replace("Sidebar", "Earlier").replace("conversation-row-direction-badge", "other")
        self.assertEqual(pin_sidebar_badge(earlier + badge), earlier + badge.replace(".hidden", ".pinned"))
        action = '    case directionBadge = "core/navigation.conversation-row-direction-badge"\n'
        duplicate = badge.replace(action, action * 2)
        for source in (earlier, badge + badge.replace("Sidebar", "Duplicate"), duplicate,
                       badge.replace(action, action + action.replace("directionBadge", "copy"))):
            with self.subTest(source=source), self.assertRaisesRegex(ValueError, "Expected one case"):
                pin_sidebar_badge(source)
        with self.assertRaisesRegex(ValueError, "Expected one hidden default"):
            pin_sidebar_badge(earlier + badge.replace(".hidden", ".more"))

    def test_native_secondary_registry_and_web_runtime_bindings_are_checked(self):
        self.replace(parity.APPLE_SECONDARY, 'self == .search || self == .filters', 'self == .search')
        self.replace(parity.ANDROID_SECONDARY, 'SecondaryPlacementRegion.InboxList, "filters"',
                     'SecondaryPlacementRegion.InboxDetail, "filters"')
        self.replace(parity.HARMONY_SECONDARY, "option('core/inbox.search'", "option('core/inbox.find'")
        self.replace("web/src/views/chat/conversation-chrome-placements.ts", '"core/conversation.nav-rail"',
                     '"core/conversation.nav-rail-typo"')
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn("macos: missing registration for core/agents.directory-actions: core/agents.directory-filters", output)
        self.assertNotIn("ios:", output)
        self.assertIn("android: no server binding for core/inbox.detail-toolbar: core/inbox.filters", output)
        self.assertIn("harmony: missing registration for core/inbox.list-toolbar: core/inbox.search", output)
        self.assertIn("core/conversation.nav-rail-typo", output)

    def test_merge_gate_uses_the_merged_catalog_and_requires_the_registry(self):
        self.git("init", "-qb", "main")
        self.commit("Register the current public placements")
        self.git("switch", "-qc", "change")
        self.replace(parity.APPLE_PROCESS, '[.backgroundActivity, .answer]', '[.backgroundActivity, .answer, .workSteps]')
        head = self.commit("Register work steps on Mac")
        self.git("switch", "-q", "main")

        def bind_work_steps_on_mac(doc):
            region, entry = find_catalog_entry(doc, "core/message.process-blocks", "core/message.work-steps")
            entry["scopes"]["macos:regular"] = {
                "released": {"visibility": "pinned"},
                "recommended": {"visibility": "pinned"},
            }
            for bucket in ("released", "recommended"):
                region["scopes"]["macos:regular"][bucket]["order"].append("core/message.work-steps")

        self.mutate_catalog(bind_work_steps_on_mac)
        base = self.commit("Bind work steps on Mac")
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])
        (self.root / parity.ANDROID_HEADER).unlink()
        removed = self.commit("Remove a registry")
        failures, _, _ = changed_ratchets.check(self.root, base, removed)
        self.assertIn(parity.ANDROID_HEADER, "\n".join(failures))
        self.assertNotEqual(self.run_guard()[0], 0)

    def test_split_catalog_changes_trigger_both_gates_on_every_host(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")

        def misspell_ids(doc):
            for region_id, old_id, new_id in (
                ("core/message.process-blocks", "core/message.answer-body", "core/message.answer-typo"),
                ("core/message.footer", "core/message.use-as-context", "core/message.context-typo"),
            ):
                region, entry = find_catalog_entry(doc, region_id, old_id)
                entry["id"] = new_id
                for sr in region["scopes"].values():
                    for bucket in ("released", "recommended"):
                        order = sr[bucket]["order"]
                        if old_id in order:
                            order[order.index(old_id)] = new_id

        self.mutate_catalog(misspell_ids)
        head = self.commit("Misspell server IDs in generated catalog")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.git("restore", "--source", base, "--", parity.CATALOG_GEN)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for hosts, region, old, new in (
            (("web", "ios", "macos"), "process-blocks", "answer-body", "answer-typo"),
            (("web", "android", "harmony"), "footer", "use-as-context", "context-typo"),
        ):
            for host in hosts:
                for finding in (f"missing registration for core/message.{region}: core/message.{new}",
                                f"no server binding for core/message.{region}: core/message.{old}"):
                    self.assertIn(f"{host}: {finding}", output)
                    for client, size in parity.SCOPES:
                        if client == host:
                            self.assertIn(f"{host}: {finding} ({client}:{size})", failures)

    def test_legacy_sidebar_blocks_a_same_size_substitution_and_dynamic_lists(self):
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set([/* old */ "home",\n "surprise",]);\n')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("TOP_PAGES/surprise", out)
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set(["home", ...newPages]);\n')
        self.assertIn("keep TOP_PAGES a static list", self.run_guard()[1])

    def test_legacy_sidebar_top_bypass_and_overview_sections(self):
        self.write(ratchet.SIDEBAR_CATALOG, 'const page = { k: "surprise", top: true };\n')
        self.write(ratchet.OVERVIEW, 'const SECTIONS = ["computers", "surprise"] as const;\n'
                                    'const ALWAYS_SHOWN = ["computers"];\n')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        for name in ("top/surprise/true", "SECTIONS/surprise", "ALWAYS_SHOWN/computers"):
            self.assertIn(name, out)

    def test_hub_catches_new_card_id_and_ignores_consumers_and_test_fixtures(self):
        self.write(PUBLISHER, """
            // var fake = UIPlace{ID: "comment", Placement: "overview_card"}
            var keep = []UIPlace{
                {Placement: "overview_card", Title: i18n.T(locale, "title"), ID: "surprise"},
                {ID: "ordinary-page", Placement: "nav_page"},
            }
            func read(place string) bool { return place == "overview_card" }
        """)
        self.write(PUBLISHER.replace(".go", "_test.go"), 'var fixture = UIPlace{ID: "test", Placement: "overview_card"}')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("overview_card/surprise", out)
        self.assertNotIn("comment", out)
        self.assertNotIn("ordinary-page", out)
        self.assertNotIn("_test.go", out)

    def test_both_gates_report_removed_declared_sources(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep the declared placement sources")
        for path in ("web/src/lib/personal-todos-address.ts", CACHE_MONITOR):
            with self.subTest(path=path):
                (self.root / path).unlink()
                code, out = self.run_guard("--update")
                self.assertEqual(code, 2, out)
                self.assertIn(path, out)
                failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Remove a required source"))
                self.assertTrue(any(path in line and "required" in line for line in failures), failures)
                self.git("restore", "--source", base, path)

    def test_cache_monitor_requires_one_summary_card(self):
        manifest = json.loads((self.root / CACHE_MONITOR).read_text(encoding="utf-8"))
        ui = manifest["contributes"]["ui"]
        card = next(entry for entry in ui if entry["placement"] == "overview_card")
        extra = dict(card, id="extra")
        for cards, expected in (([extra], "summary"), ([card, card], "summary"), ([card, extra], "extra")):
            with self.subTest(cards=cards):
                manifest["contributes"]["ui"] = cards
                self.write(CACHE_MONITOR, json.dumps(manifest))
                code, out = self.run_guard()
                self.assertNotEqual(code, 0)
                self.assertIn(f"overview_card/cache-monitor/{expected}", out)

    def test_shipped_manifest_cards_and_grouped_navigation_are_visible(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep the shipped placements")
        data = json.dumps({"id": "example", "contributes": {"ui": [
            {"id": "summary", "placement": "overview_card"},
            {"id": "tools", "placement": "nav_page", "group": {"id": "example-tools"}},
            {"id": "discover", "placement": "nav_page"},
            {"id": "new-placement", "placement": "settings_panel"},
        ]}})
        paths = (MANIFEST, "server/extensions/example/manifest.json")
        for path in paths:
            self.write(path, data)
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Publish new defaults"))
        for output in (out, "\n".join(failures)):
            for path in paths:
                self.assertIn(f"{path}:1: overview_card/example/summary", output)
                self.assertIn(f"{path}:1: nav_page/example/tools", output)
            self.assertNotIn("discover", output)
            self.assertNotIn("new-placement", output)

    def test_update_drops_stale_allowances_and_legacy_removals(self):
        self.write(ratchet.OVERVIEW, 'const SECTIONS = [] as const;\nconst ALWAYS_SHOWN = [];\n')
        self.assertEqual(self.run_guard("--update")[0], 0)
        self.assertNotIn(ratchet.OVERVIEW, json.loads((self.root / ratchet.BASELINE_REL).read_text(encoding="utf-8")))

    def test_merge_gate_blocks_a_default_even_if_the_pr_edits_its_baseline(self):
        self.git("init", "-qb", "main")
        base = self.commit("Set up legacy placement guard")
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set(["home", "inbox", "surprise"]);\n')
        self.baseline[ratchet.SIDEBAR]["TOP_PAGES/surprise"] = 1
        self.save_baseline()
        head = self.commit("Expose a new legacy page and baseline it")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertTrue(any("baseline grows for TOP_PAGES/surprise" in line for line in failures))
        self.assertTrue(any("TOP_PAGES/surprise exceeds" in line for line in failures))
        self.assertEqual(self.run_guard("--base", base)[0], 1)

    def test_merge_gate_checks_new_hub_producer_files(self):
        self.git("init", "-qb", "main")
        base = self.commit("Set up legacy placement guard")
        producer = "server/internal/assistant/new_overview.go"
        self.write(producer, 'var extra = UIPlace{ID: "new", Placement: "overview_card"}\n')
        failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Add a visible legacy card"))
        self.assertTrue(any(producer in line and "overview_card/new" in line for line in failures))


class InventoryTests(unittest.TestCase):
    def test_rejects_client_maps_even_alongside_valid_slots(self):
        live = json.loads((ROOT / slots.PATH).read_bytes())
        client = {"watchos": {"menu.swift": {"builders": ["menuItems"]}}}
        for data in (client, {**live, **client}, {"slots": []}):
            with self.subTest(keys=list(data)), self.assertRaises(ValueError):
                slots.Catalog(json.dumps(data))

    def test_moving_a_binding_to_another_surface_or_adapter_loses_the_original_slot(self):
        row = dict(client="watchos", surface="quick", adapter="swift",
                   binding={"menu.swift": {"builders": ["menuItems"]}})
        base = slots.Catalog(json.dumps({"slots": [row]}))
        for change in ({"surface": "toolbar"}, {"adapter": "other"}):
            with self.subTest(change=change):
                candidate = slots.Catalog(json.dumps({"slots": [{**row, **change}]}))
                self.assertIn("watchos / quick / swift / menu.swift / builders / menuItems", str(base.losses(candidate)))

    def test_slot_roles_survive_client_specific_adapters(self):
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        self.assertIn("slots", data)
        self.assertLessEqual(set(data), {"slots", "migrations", "retirements"})
        catalog = slots.local()
        self.assertIsNotNone(catalog.web)
        for client in ("apple", "android", "harmony"):
            self.assertIn(client, catalog.placements)
        row = next(row for row in data["slots"] if row["client"] == "watchos")
        roles = row["binding"]["apple/PersonaWatch/PersonaWatchApp.swift"]
        roles["builders"] = roles.pop("bindings")
        self.assertIn("bindings / WatchSyncButton", str(catalog.losses(slots.Catalog(json.dumps(data)))))
        with self.assertRaises(ValueError):
            slots.Catalog('{"slots":[{"client":"watchos","surface":"quick","binding":{}}]}')

    def test_unknown_client_never_reads_harmony_declarations(self):
        from unittest.mock import patch
        from ui_governance import parity as impl
        files = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        files.update(catalog_sources(ROOT))

        def replace_harmony_with_watchos(doc):
            for region in doc["regions"]:
                if "harmony:compact" in region.get("scopes", {}):
                    region["scopes"]["watchos:compact"] = region["scopes"].pop("harmony:compact")
                for entry in region["entries"]:
                    if "harmony:compact" in entry["scopes"]:
                        entry["scopes"]["watchos:compact"] = entry["scopes"].pop("harmony:compact")

        files[parity.CATALOG_GEN] = mutate_catalog_json(files[parity.CATALOG_GEN], replace_harmony_with_watchos)
        with self.assertRaisesRegex(parity.PlacementError, 'watchos'):
            parity.snapshot(files)
        key = parity.Key("core/watch", "core/watch.shortcuts", "watchos", "compact")

        def watch(sources, host, size):
            yield key.region, sources["watch"], parity.Default(True, "hidden")

        from ui_governance import catalog as cat_impl
        with patch.dict(impl.SCOPES, {("watchos", "compact"): watch}), \
                patch.object(cat_impl, "VALID_SCOPES", cat_impl.VALID_SCOPES | {"watchos:compact"}):
            files["watch"] = key.entry_id
            clients = impl.client_projection(files, [])
            self.assertEqual([k for k in clients if k.host == "watchos"], [key])
            self.assertTrue(any(k.host == "watchos" and v.supported for k, v in impl.server_projection(files).items()))

    def test_public_catalog_matches_go_projection_in_every_scope(self):
        expected = {}
        for line in (ROOT / CATALOG / "testdata/public_projections.golden").read_text(encoding="utf-8").splitlines():
            scope, region, *entries = line.split()
            for item in entries:
                entry, visibility = item.split("=")
                if region.startswith("core/"):
                    expected[parity.Key(region, entry, *scope.split(":"))] = visibility
        actual = parity.server_projection(catalog_sources(ROOT))
        self.assertEqual({key: value.default_visibility for key, value in actual.items() if value.supported}, expected)
        scopes = set(parity.SCOPES)
        self.assertEqual({key[2:] for key in expected}, scopes)
        for region in ("core/conversation.header", "core/inbox.list-toolbar", "core/agents.directory-actions"):
            self.assertEqual({key[2:] for key in expected if key.region == region}, scopes, region)
        self.assertIn(parity.Key("core/conversation.header", "core/conversation.chat-width", "web", "regular"), expected)
        for size in ("compact", "regular"):
            handoff = parity.Key("core/conversation.header", "core/conversation.direction-handoff", "web", size)
            self.assertEqual(actual[handoff], parity.Default(True, "hidden"))

    def test_collaboration_is_opt_in_on_android_and_keeps_the_web_toolbar(self):
        defaults = parity.server_projection(catalog_sources(ROOT))
        for size in ("compact", "regular"):
            inbox = parity.Key("core/inbox.list-toolbar", "core/inbox.collaboration-groups", "android", size)
            self.assertEqual(defaults[inbox], parity.Default(True, "hidden"))
            for action in ("new-collaboration", "collaboration-mentions"):
                for host, visibility in (("android", "hidden"), ("web", "pinned")):
                    key = parity.Key("core/messages.workspace-toolbar", f"core/messages.{action}", host, size)
                    self.assertEqual(defaults[key], parity.Default(True, visibility), key)

    def test_new_module_shortcuts_must_start_hidden_only_in_core_regions(self):
        source = '''
            func publicRecommendation() assistantwire.UIPlacementRecommendation {
                return recommendation([]assistantwire.UIPlacementBucket{
                    {Scope: "web:regular", RegionID: "core/composer.actions", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("module/voice/example", pinned, "web"),
                    }},
                })
            }'''

        def additions(catalog):
            return policy.failures({}, parity.server_projection({CATALOG + "recommendation.go": catalog}))

        self.assertEqual(additions(source.replace("core/composer.actions", "module/voice/actions")), [])
        self.assertEqual(additions(source.replace("pinned", "hidden")), [])
        for value in ("more", "pinned"):
            problem, = additions(source.replace("pinned", value))
            self.assertIn(f"module/voice/example is newly supported: default must be hidden, not {value}", problem)

    def test_policy_uses_the_effective_scope_not_the_global_declaration(self):
        def project(global_default, compact_default, hosts='"web"'):
            return parity.server_projection({CATALOG + "recommendation.go": f'''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {{
                    return recommendation([]assistantwire.UIPlacementBucket{{
                        {{Scope: "global", RegionID: "core/chat.header", Entries: []assistantwire.UIPlacementEntry{{
                            hostedPlacement("core/chat.share", {global_default}, {hosts}),
                        }}}},
                        {{Scope: "compact", RegionID: "core/chat.header", Entries: []assistantwire.UIPlacementEntry{{
                            {{ID: "core/chat.share", Visibility: {compact_default}}},
                        }}}},
                    }})
                }}'''})

        for old, new in (("hidden", "more"), ("hidden", "pinned"), ("more", "pinned")):
            with self.subTest(old=old, new=new):
                before, after = project("pinned", old), project("pinned", new)
                self.assertEqual(policy.failures(before, before), [])
                self.assertEqual(policy.failures(after, before), [])
                problem, = policy.failures(before, after)
                self.assertIn("web:compact", problem)
                self.assertIn(f"{old} -> {new}", problem)
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                baseline = project(value, "hidden")
                added, = policy.failures({}, baseline)
                self.assertIn("web:regular", added)
                expanded, = policy.failures(baseline, project(value, "hidden", '"web", "android"'))
                self.assertIn("android:regular", expanded)
                self.assertIn(f"must be hidden, not {value}", expanded)
        self.assertEqual(policy.failures({}, project("hidden", "hidden")), [])
        self.assertEqual(policy.failures(project("hidden", "hidden"), project("hidden", "hidden", '"web", "ios"')), [])

    GATE_MANIFEST = {"gates": [
        {"region": "core/shell.gate-demo", "parent_gate": "feature:gate_lab"},
        {"region": "core/shell.entry-gate", "entry": "core/shell.entry-gate-new",
         "parent_gate": {"kind": "module", "id": "execution-pools"}},
    ]}

    def test_parent_gate_manifest_parses_strings_and_objects(self):
        bindings = gates.parse(json.dumps(self.GATE_MANIFEST))
        self.assertEqual([(b.region, b.entry, str(b.gate)) for b in bindings], [
            ("core/shell.gate-demo", None, "feature:gate_lab"),
            ("core/shell.entry-gate", "core/shell.entry-gate-new", "module:execution-pools"),
        ])
        for bad in ('{"gates": [{"region": "core/x", "parent_gate": "nope:id"}]}',
                    '{"gates": [{"region": "shell/x", "parent_gate": "feature:x"}]}',
                    '{"gates": [{"region": "core/x", "parent_gate": {"kind": "server", "id": "x"}}]}',
                    '{"gates": [{"region": "core/x", "parent_gate": "feature:Bad-Id"}]}'):
            with self.subTest(bad=bad[:40]), self.assertRaises(ValueError):
                gates.parse(bad)

    def test_feature_stages_come_from_the_registry_shape(self):
        stages = gates.feature_stages(
            "features:\n  - id: gate_lab\n    summary: x\n    stage: beta\n"
            "  - id: shipped\n    stage: stable\n")
        self.assertEqual(stages, {"gate_lab": "beta", "shipped": "stable"})
        self.assertEqual(gates.feature_stages(None), {})

    def test_removed_graduated_is_read_from_inline_and_block_shapes(self):
        text = (
            "features:\n"
            "  - id: graduated_feature\n"
            "    stage: removed\n"
            "    removed: {graduated: true, ledger: [a.b]}\n"
            "  - id: withdrawn_feature\n"
            "    stage: removed\n"
            "    removed: {graduated: false}\n"
            "  - id: block_feature\n"
            "    stage: removed\n"
            "    removed:\n"
            "      graduated: false\n"
            "  - id: no_flag\n"
            "    stage: removed\n"
            "    removed: {ledger: [a.b]}\n"
            "  - id: bad_flag\n"
            "    stage: removed\n"
            "    removed: {graduated: \"yes\"}\n"
        )
        self.assertEqual(gates.feature_removed_graduated(text),
                         {"graduated_feature": True, "withdrawn_feature": False, "block_feature": False})
        self.assertEqual(gates.feature_removed_graduated(None), {})

    def test_removed_graduated_ignores_trailing_comment_decoys(self):
        # A YAML '#' comment is not data: a decoy "graduated: false" after "removed:" must not hide the real nested
        # "graduated: true" (the ma-review P1 bypass). Quote-aware stripping keeps a '#' inside a quoted scalar.
        text = (
            "features:\n"
            "  - id: comment_attack\n"
            "    stage: removed\n"
            "    removed: # graduated: false\n"
            "      graduated: true\n"
            "  - id: inline_decoy\n"
            "    stage: removed\n"
            "    removed: {graduated: true} # graduated: false\n"
            "  - id: nested_decoy\n"
            "    stage: removed\n"
            "    removed:\n"
            "      graduated: true # graduated: false\n"
            "  - id: comment_only\n"
            "    stage: removed\n"
            "    removed: # graduated: false\n"
            "  - id: quoted_hash\n"
            "    stage: removed\n"
            '    removed: {graduated: true, ledger: ["a#b"]}\n'
        )
        flags = gates.feature_removed_graduated(text)
        self.assertEqual(flags["comment_attack"], True)
        self.assertEqual(flags["inline_decoy"], True)
        self.assertEqual(flags["nested_decoy"], True)
        self.assertEqual(flags["quoted_hash"], True)
        # A comment carrying a false is not a real flag: absent -> fail closed, not off.
        self.assertNotIn("comment_only", flags)
        self.assertEqual(
            gates.gate_state(gates.Gate("feature", "comment_only"),
                             {"comment_only": "removed"}, frozenset(), flags)[0], "unknown")
        # End-to-end through evaluate: the spoofed beta -> removed move still graduates.
        bindings = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.gate-demo", "parent_gate": "feature:comment_attack"}]}))
        evaluation = gates.evaluate(
            bindings, bindings, {"comment_attack": "beta"}, {"comment_attack": "removed"},
            frozenset(), frozenset(), {}, flags)
        self.assertEqual(len(evaluation.graduations), 1)

    def test_removed_gate_uses_graduated_flag_and_fails_closed_without_it(self):
        gate = gates.Gate("feature", "withdrawn")
        on_gate = gates.Gate("feature", "graduated")
        missing_gate = gates.Gate("feature", "unmarked")
        stages = {"withdrawn": "removed", "graduated": "removed", "unmarked": "removed"}
        removed = {"withdrawn": False, "graduated": True}
        self.assertEqual(gates.gate_state(gate, stages, frozenset(), removed)[0], "off")
        self.assertEqual(gates.gate_state(on_gate, stages, frozenset(), removed)[0], "on")
        state, detail = gates.gate_state(missing_gate, stages, frozenset(), removed)
        self.assertEqual(state, "unknown")
        self.assertIn("graduated", detail)
        # No removed map at all (older callers) cannot prove a removed gate off.
        self.assertEqual(gates.gate_state(gate, stages, frozenset())[0], "unknown")

    def test_beta_to_removed_graduated_false_does_not_graduate_but_true_does(self):
        bindings = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.gate-demo", "parent_gate": "feature:gate_lab"}]}))
        for graduated, expect_event in ((False, False), (True, True)):
            with self.subTest(graduated=graduated):
                evaluation = gates.evaluate(
                    bindings, bindings, {"gate_lab": "beta"}, {"gate_lab": "removed"},
                    frozenset(), frozenset(), {}, {"gate_lab": graduated})
                self.assertEqual(bool(evaluation.graduations), expect_event)
                if not expect_event:
                    # An explicitly withdrawn removal is still a provably off gate for the allow rule.
                    self.assertIn("core/shell.gate-demo", evaluation.regions)
                    self.assertEqual(evaluation.problems, [])

    def test_opt_in_modules_ignores_commented_out_signatures(self):
        forged_line_comment = (
            "package modapi\n"
            "// func OptInModules() []string { _ = \"execution-pools\" }\n"
            "func OptInModules() []string {\n"
            "\treturn []string{\"personal-todos\"}\n"
            "}\n")
        self.assertEqual(gates.opt_in_modules(forged_line_comment), frozenset({"personal-todos"}))
        forged_block_comment = (
            "package modapi\n"
            "/* func OptInModules() []string {\n"
            "   return []string{\"execution-pools\"}\n"
            "} */\n"
            "func OptInModules() []string { return []string{\"task-workspace\"} }\n")
        self.assertEqual(gates.opt_in_modules(forged_block_comment), frozenset({"task-workspace"}))
        # Comment markers inside quoted literals must not truncate the real function body.
        literal_markers = (
            "func OptInModules() []string {\n"
            '\treturn []string{"execution-pools", "a//b", "c/*d"}\n'
            "}\n")
        modules = gates.opt_in_modules(literal_markers)
        self.assertIn("execution-pools", modules)
        self.assertIn("a//b", modules)
        self.assertIn("c/*d", modules)

    def _eval(self, stages, after=None, before=None, opt_in=frozenset()):
        bindings = gates.parse(json.dumps(self.GATE_MANIFEST))
        return gates.evaluate(before or [], after or bindings, stages, stages, opt_in, opt_in)

    def test_trusted_off_parent_gate_allows_new_more_or_pinned_defaults(self):
        stages = {"gate_lab": "beta"}
        evaluation = self._eval(stages, opt_in=frozenset({"execution-pools"}))
        self.assertIn("core/shell.gate-demo", evaluation.regions)
        self.assertEqual(evaluation.problems, [])
        # policy.failures lets a newly supported entry under the region gate start at either non-hidden value.
        def keys(value):
            return {Key("core/shell.gate-demo", "core/shell.gate-demo-new", "web", size):
                    Default(True, value) for size in ("compact", "regular")}
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                self.assertEqual(policy.failures({}, keys(value), gated=evaluation), [])
        # The same entry without a gate still must start hidden.
        self.assertEqual(len(policy.failures({}, keys("pinned"))), 2)

    def test_entry_level_gate_covers_only_the_named_entry(self):
        evaluation = self._eval({"gate_lab": "beta"}, opt_in={"execution-pools"})
        self.assertIn(("core/shell.entry-gate", "core/shell.entry-gate-new"), evaluation.entries)
        self.assertEqual(evaluation.problems, [])
        gated_key = Key("core/shell.entry-gate", "core/shell.entry-gate-new", "web", "regular")
        other_key = Key("core/shell.entry-gate", "core/shell.entry-gate-other", "web", "regular")
        self.assertTrue(policy.failures({}, {gated_key: Default(True, "pinned")}, gated=evaluation) == [])
        self.assertEqual(len(policy.failures({}, {other_key: Default(True, "pinned")}, gated=evaluation)), 1)

    def test_parent_gate_fail_closed_for_fake_or_on_gates(self):
        bindings = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.fake", "parent_gate": "feature:fake_lab"}]}))
        # The head's own features.yaml cannot invent an off gate: the trusted base lacks the id.
        evaluation = gates.evaluate([], bindings, {}, {"fake_lab": "beta"}, frozenset(), frozenset())
        self.assertEqual(evaluation.regions, frozenset())
        self.assertEqual(len(evaluation.problems), 1)
        self.assertIn("absent from the trusted base", evaluation.problems[0])
        # A feature that is already stable (on by default) is refused even if the head says beta.
        on_bindings = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.on", "parent_gate": "feature:shipped"}]}))
        evaluation = gates.evaluate([], on_bindings, {"shipped": "stable"}, {"shipped": "beta"}, frozenset(), frozenset())
        self.assertEqual(evaluation.regions, frozenset())
        self.assertIn("on by default", evaluation.problems[0])
        # An unknown module with no readable opt-in authority is refused; a non-opt-in module is on.
        module_bindings = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.mod", "parent_gate": "module:unknown-module"}]}))
        evaluation = gates.evaluate([], module_bindings, {}, {}, frozenset(), frozenset())
        self.assertTrue(any("opt-in module list could not be read" in p for p in evaluation.problems))
        evaluation = gates.evaluate([], module_bindings, {}, {}, frozenset({"execution-pools"}),
                                     frozenset({"execution-pools"}))
        self.assertTrue(any("on by default" in p for p in evaluation.problems))

    def _default_map(self, entries):
        return {Key(region, entry, "web", "regular"): Default(True, value) for region, entry, value in entries}

    def test_graduation_gate_names_every_visible_entry_under_the_gate(self):
        before = gates.parse(json.dumps(self.GATE_MANIFEST))
        # Base: gate_lab beta/off. Merge: the feature moves to stable.
        evaluation = gates.evaluate(before, before, {"gate_lab": "beta"}, {"gate_lab": "stable"},
                                     frozenset({"execution-pools"}), frozenset({"execution-pools"}))
        # Only the feature gate graduated; the opt-in module binding stays off and produces no event.
        self.assertEqual([g.binding.gate.id for g in evaluation.graduations], ["gate_lab"])
        defaults = self._default_map([
            ("core/shell.gate-demo", "core/shell.gate-demo-a", "pinned"),
            ("core/shell.gate-demo", "core/shell.gate-demo-b", "more"),
            ("core/shell.gate-demo", "core/shell.gate-demo-hidden", "hidden"),
            ("core/shell.other", "core/shell.other-x", "pinned"),
        ])
        lines = gates.graduation_failures(evaluation.graduations, defaults)
        self.assertEqual(len(lines), 2, lines)
        self.assertTrue(all("graduation exposure gate" in line for line in lines))
        self.assertTrue(any("gate-demo-a" in line and "pinned" in line for line in lines))
        self.assertTrue(any("gate-demo-b" in line and "more" in line for line in lines))
        self.assertFalse(any("gate-demo-hidden" in line for line in lines))
        self.assertFalse(any("other-x" in line for line in lines))

    def test_removing_the_gate_binding_is_a_graduation(self):
        before = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.gate-demo", "parent_gate": "feature:gate_lab"}]}))
        evaluation = gates.evaluate(before, [], {"gate_lab": "beta"}, {"gate_lab": "beta"},
                                    frozenset(), frozenset())
        self.assertEqual(len(evaluation.graduations), 1)
        self.assertIn("binding was removed", evaluation.graduations[0].reason)
        defaults = self._default_map([("core/shell.gate-demo", "core/shell.gate-demo-a", "pinned")])
        lines = gates.graduation_failures(evaluation.graduations, defaults)
        self.assertEqual(len(lines), 1)
        self.assertIn("gate-demo-a", lines[0])

    def test_simultaneous_gate_add_and_graduation_is_still_caught(self):
        # The binding is new in the same change that flips beta -> stable; the base has no binding, so the stage
        # transition alone must still graduate every visible entry the after manifest binds.
        after = gates.parse(json.dumps({"gates": [
            {"region": "core/shell.gate-demo", "parent_gate": "feature:gate_lab"}]}))
        evaluation = gates.evaluate([], after, {"gate_lab": "beta"}, {"gate_lab": "stable"},
                                    frozenset(), frozenset())
        self.assertEqual(len(evaluation.graduations), 1)
        defaults = self._default_map([("core/shell.gate-demo", "core/shell.gate-demo-a", "pinned")])
        self.assertEqual(len(gates.graduation_failures(evaluation.graduations, defaults)), 1)

    def test_a_still_off_gate_has_no_graduation_findings(self):
        bindings = gates.parse(json.dumps(self.GATE_MANIFEST))
        evaluation = gates.evaluate(bindings, bindings, {"gate_lab": "beta"}, {"gate_lab": "beta"},
                                     frozenset({"execution-pools"}), frozenset({"execution-pools"}))
        self.assertEqual(evaluation.graduations, [])
        self.assertEqual(gates.graduation_failures(evaluation.graduations, {}), [])

    def test_policy_tracks_host_protection_and_removal_in_each_scope(self):
        sources = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        both_omittable = parity.snapshot(sources)
        self.assertEqual(both_omittable.problems, [])
        before = both_omittable.defaults
        for path, old, new, entry, count in (
            (parity.WEB, 'protectedSurface("core/composer.input-and-delivery")', 'surface("core/composer.input-and-delivery")',
             'core/composer.input-and-delivery', 2),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                after = parity.snapshot({**sources, path: sources[path].replace(old, new, 1)}).defaults
                failures = policy.failures(before, after)
                self.assertEqual(len(failures), count, failures)
                self.assertTrue(all(entry in problem and "protected" in problem for problem in failures))

        # Settings is now omittable (#44362). Restore the old protection on each side separately, then on both.
        protected_sources = sources.copy()
        for path, old, new in (
            (parity.WEB_SIDEBAR, 'new Set([])', 'new Set(["settings"])'),
            (parity.NAV_PREFS, 'return key != "" && ValidStartPage(key)',
             'return key != "settings" && key != "" && ValidStartPage(key)'),
        ):
            with self.subTest(mismatch_path=path):
                self.assertIn(old, sources[path])
                protected_sources[path] = sources[path].replace(old, new, 1)
                snap = parity.snapshot({**sources, path: protected_sources[path]})
                self.assertTrue(any("Sidebar settings protection must match" in p for p in snap.problems), snap.problems)
        both_protected = parity.snapshot(protected_sources)
        self.assertEqual(both_protected.problems, [])
        self.assertEqual(policy.failures(both_protected.defaults, both_omittable.defaults), [])

        for path, old, new, entry, count in (
            ("web/src/views/chat/message-process-blocks-placements.ts", "nonHideable: true", "nonHideable: false", "answer-body", 2),
            (parity.APPLE_PROCESS, "self != .answer", "true", "answer-body", 3),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                after_snap = parity.snapshot({**sources, path: sources[path].replace(old, new, 1)})
                mismatches = [p for p in after_snap.problems if entry in p and "protection mismatch" in p]
                self.assertEqual(len(mismatches), count, after_snap.problems)
                # Protection remains sticky (either side protected => protected).
                for k, v in after_snap.defaults.items():
                    if k.entry_id == "core/message.answer-body" and v.supported:
                        self.assertTrue(v.protected, k)

        def demote_answer_body(doc):
            _, entry = find_catalog_entry(doc, "core/message.process-blocks", "core/message.answer-body")
            for state in entry["scopes"].values():
                state["recommended"]["visibility"] = "more"

        def remove_answer_body(doc):
            region, entry = find_catalog_entry(doc, "core/message.process-blocks", "core/message.answer-body")
            region["entries"].remove(entry)
            for sr in region["scopes"].values():
                for bucket in ("released", "recommended"):
                    if "core/message.answer-body" in sr[bucket]["order"]:
                        sr[bucket]["order"].remove("core/message.answer-body")

        for label, mutate in (("demote_answer_body", demote_answer_body), ("remove_answer_body", remove_answer_body)):
            with self.subTest(label=label):
                mutated = mutate_catalog_json(sources[parity.CATALOG_GEN], mutate)
                after = parity.snapshot({**sources, parity.CATALOG_GEN: mutated}).defaults
                failures = policy.failures(before, after)
                self.assertEqual(len(failures), 5, failures)
                self.assertTrue(all("answer-body" in problem and "protected" in problem for problem in failures))

    def test_protection_parity_treats_either_side_as_protected_and_flags_mismatch(self):
        sources = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        base_snap = parity.snapshot(sources)
        self.assertEqual(base_snap.problems, [])

        # 1. Client-only protected (catalog protected=False, client protected=True):
        #    Must still be treated as protected, flag a mismatch, and fail policy if later removed.
        web_blocks = "web/src/views/chat/message-process-blocks-placements.ts"
        target = '[MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },'
        self.assertIn(target, sources[web_blocks])
        client_only_sources = {
            **sources,
            web_blocks: sources[web_blocks].replace(
                target, '[MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" as UIPlacementVisibility, nonHideable: true },', 1
            ),
        }
        client_only_snap = parity.snapshot(client_only_sources)
        for size in ("compact", "regular"):
            key = parity.Key("core/message.process-blocks", "core/message.work-steps", "web", size)
            self.assertTrue(client_only_snap.defaults[key].protected, key)
            self.assertIn(f"{key} protection mismatch: catalog protected=False but client protected=True",
                          client_only_snap.problems)
        removal_failures = policy.failures(client_only_snap.defaults, base_snap.defaults)
        self.assertEqual(len(removal_failures), 2, removal_failures)
        self.assertTrue(all("work-steps" in p and "loses a protected entry" in p for p in removal_failures))

        # 2. Catalog-only protected (catalog protected=True, client protected=False):
        #    Must still be treated as protected, flag a mismatch, and fail policy if later removed.
        def protect_work_steps(doc):
            _, entry = find_catalog_entry(doc, "core/message.process-blocks", "core/message.work-steps")
            entry["protected"] = True

        catalog_only_sources = {
            **sources,
            parity.CATALOG_GEN: mutate_catalog_json(sources[parity.CATALOG_GEN], protect_work_steps),
        }
        catalog_only_snap = parity.snapshot(catalog_only_sources)
        for host in ("web", "ios"):
            for size in ("compact", "regular"):
                key = parity.Key("core/message.process-blocks", "core/message.work-steps", host, size)
                self.assertTrue(catalog_only_snap.defaults[key].protected, key)
                self.assertIn(f"{key} protection mismatch: catalog protected=True but client protected=False",
                              catalog_only_snap.problems)
        removal_failures = policy.failures(catalog_only_snap.defaults, base_snap.defaults)
        self.assertEqual(len(removal_failures), 4, removal_failures)
        self.assertTrue(all("work-steps" in p and "loses a protected entry" in p for p in removal_failures))

    def test_split_helpers_resolve_only_public_buckets_and_local_defaults(self):
        monolith = {CATALOG + "recommendation.go": '''
            func publicRecommendation() assistantwire.UIPlacementRecommendation {
                return recommendation([]assistantwire.UIPlacementBucket{
                    {Scope: "global", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("core/conversation.tasks", pinned, "web"),
                        hostedPlacement("core/conversation.files", more, "android"),
                    }},
                    {Scope: "ios:compact", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        {ID: "core/conversation.tasks", Visibility: more},
                        hostedPlacement("core/conversation.files", more, "ios"),
                    }},
                })
            }'''}
        sources = {
            CATALOG + "recommendation.go": '''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {
                    var buckets []assistantwire.UIPlacementBucket
                    buckets = append(buckets, chatBuckets()...)
                    buckets = append(buckets, phoneDefaults()...)
                    return recommendation(buckets)
                }''',
            CATALOG + "recommendation_chat.go": '''
                func chatBuckets() []assistantwire.UIPlacementBucket {
                    return []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: header, Entries: actions()}}
                }
                var fileActions = []assistantwire.UIPlacementEntry{hostedPlacement(files, more, "android")}
                func actions() []assistantwire.UIPlacementEntry {
                    defaults := []assistantwire.UIPlacementEntry{web(tasks, pinned)}
                    return slices.Concat(defaults, fileActions)
                }
                func web(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementEntry {
                    return hostedPlacement(id, visibility, "web")
                }''',
            CATALOG + "recommendation_native.go": '''
                const header assistantwire.UIPlacementRegionID = "core/conversation.header"
                const tasks = "core/conversation.tasks"
                const files = "core/conversation.files"
                func phoneDefaults() []assistantwire.UIPlacementBucket {
                    defaults := []assistantwire.UIPlacementEntry{{ID: tasks, Visibility: more}, hostedPlacement(files, more, "ios")}
                    return []assistantwire.UIPlacementBucket{{Scope: "ios:compact", RegionID: header, Entries: defaults}}
                }
                func unused() []assistantwire.UIPlacementBucket {
                    return []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: header, Entries: unknown}}
                }''',
        }
        scopes = dict(parity.server_scopes(sources))
        self.assertEqual(scopes, dict(parity.server_scopes(monolith)))
        self.assertEqual(scopes["web:regular"], {("core/conversation.header", "core/conversation.tasks")})
        self.assertEqual(scopes["ios:compact"], scopes["android:regular"])
        self.assertEqual(scopes["ios:compact"], {("core/conversation.header", "core/conversation.files")})
        self.assertEqual(scopes["ios:regular"], set())
        del sources[CATALOG + "recommendation_chat.go"]
        with self.assertRaises(parity.PlacementError):
            dict(parity.server_scopes(sources))

    def test_scoped_bindings_replace_instead_of_extending_inherited_hosts(self):
        sources = {CATALOG + "recommendation.go": '''
            func publicRecommendation() assistantwire.UIPlacementRecommendation {
                return recommendation([]assistantwire.UIPlacementBucket{
                    {Scope: "global", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("core/conversation.tasks", pinned, "web"),
                    }},
                    {Scope: "compact", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        {ID: "core/conversation.tasks", Visibility: more,
                         Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios"}}},
                    }},
                    {Scope: "global", RegionID: "core/message.footer", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("core/message.copy", pinned, "web", "harmony"),
                    }},
                    {Scope: "regular", RegionID: "core/message.footer", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("core/message.copy", more, "ios"),
                    }},
                })
            }'''}
        scopes = dict(parity.server_scopes(sources))
        tasks = ("core/conversation.header", "core/conversation.tasks")
        copy = ("core/message.footer", "core/message.copy")
        self.assertNotIn(tasks, scopes["web:compact"])
        self.assertIn(tasks, scopes["web:regular"])
        self.assertIn(tasks, scopes["ios:compact"])
        self.assertNotIn(tasks, scopes["ios:regular"])
        self.assertIn(copy, scopes["ios:regular"])
        self.assertNotIn(copy, scopes["harmony:regular"])
        self.assertIn(copy, scopes["harmony:compact"])

    def test_real_tree_passes(self):
        with redirect_stdout(io.StringIO()):
            self.assertEqual(ratchet.check(ROOT), [])


def _k(region, entry, host="web", form="compact"):
    return Key(region, entry, host, form)


def _d(visibility, supported=True, protected=False):
    return Default(supported, visibility, protected)


class RegionBudgetTests(unittest.TestCase):
    """Objective pinned_budget capacity contract (#36134)."""

    REGION = "core/conversation.header"
    LOW_REGION = "core/shell.side-workspace"

    def _table(self, rows):
        return budgets.parse(json.dumps({"regions": rows}))

    def _row(self, region, tier, scopes):
        return {"region": region, "tier": tier, "pinned_budget": scopes}

    def test_the_real_manifest_covers_the_real_tree_without_slack_on_high_regions(self):
        table = budgets.parse((ROOT / budgets.PATH).read_bytes())
        sources = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        defaults = parity.snapshot(sources).defaults
        # Completeness + truthfulness: every pinned scope is declared and within budget.
        self.assertEqual(budgets.coverage_problems(table, defaults), [])
        totals = budgets.pinned_totals(defaults)
        high = 0
        for row in table.regions.values():
            for scope, limit in row.scopes.items():
                count = totals.get((row.region, scope), 0)
                self.assertLessEqual(count, limit, (row.region, scope))
                if row.tier == budgets.TIER_HIGH:
                    # A high-density budget is frozen at the baseline count: no free slot.
                    self.assertEqual(limit, count, (row.region, scope))
                    high += 1
        self.assertGreater(high, 50)  # the contract covers the whole managed tree
        # The named low-density standalone region keeps the bounded web capacity.
        low = table.regions[self.LOW_REGION]
        self.assertEqual(low.tier, budgets.TIER_LOW)
        self.assertEqual(low.scopes["web:compact"], 1)
        self.assertEqual(low.scopes["web:regular"], 1)

    def test_parse_accepts_the_repository_manifest(self):
        data = (ROOT / budgets.PATH).read_bytes()
        table = budgets.parse(data)
        # Compare every row and independently pin the current manifest size.
        self.assertEqual(len(table.regions), 72)
        self.assertEqual(sorted(table.regions), sorted(row["region"] for row in json.loads(data)["regions"]))
        self.assertIsNone(budgets.parse(None).budget_for("core/x", "web:compact"))

    def test_parse_rejects_malformed_and_illegal_manifests(self):
        good = self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 2})
        for name, data in (
            ("malformed json", "{not json"),
            ("not an object", "[]"),
            ("missing regions", json.dumps({"about": "x"})),
            ("regions not a list", json.dumps({"regions": {}})),
            ("row not object", json.dumps({"regions": ["x"]})),
            ("extra row field", json.dumps({"regions": [{**good, "note": "x"}]})),
            ("bad region id", json.dumps({"regions": [self._row("conversation.header", budgets.TIER_HIGH,
                                                            {"web:compact": 1})]})),
            ("bad tier", json.dumps({"regions": [self._row(self.REGION, "density", {"web:compact": 1})]})),
            ("bad scope", json.dumps({"regions": [self._row(self.REGION, budgets.TIER_HIGH, {"web": 1})]})),
            ("negative budget", json.dumps({"regions": [self._row(self.REGION, budgets.TIER_HIGH,
                                                                   {"web:compact": -1})]})),
            ("float budget", json.dumps({"regions": [self._row(self.REGION, budgets.TIER_HIGH,
                                                                {"web:compact": 1.5})]})),
            ("boolean budget", json.dumps({"regions": [self._row(self.REGION, budgets.TIER_HIGH,
                                                                  {"web:compact": True})]})),
            ("empty budgets", json.dumps({"regions": [self._row(self.REGION, budgets.TIER_HIGH, {})]})),
            ("duplicate region", json.dumps({"regions": [good, good]})),
            ("low over cap", json.dumps({"regions": [self._row(self.LOW_REGION, budgets.TIER_LOW,
                                                                {"web:compact": 3})]})),
        ):
            with self.subTest(name=name), self.assertRaises(ValueError):
                budgets.parse(data if isinstance(data, str) else json.dumps(data))
        # Duplicate JSON scope key is rejected even though json.loads would silently keep the last.
        with self.assertRaises(ValueError):
            budgets.parse('{"regions":[{"region":"core/x","tier":"core-high-density",'
                          '"pinned_budget":{"web:compact":1,"web:compact":2}}]}')

    def test_high_density_net_pinned_increase_is_blocked_with_the_capacity_line(self):
        table = self._table([self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 2})])
        before = {_k(self.REGION, "core/a"): _d("pinned"), _k(self.REGION, "core/b"): _d("pinned")}
        after = {**before, _k(self.REGION, "core/c"): _d("pinned")}
        problems = policy.failures(before, after, budget_table=table)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("exceed the trusted-base pinned_budget 2", problems[0])
        self.assertIn("web:compact", problems[0])
        self.assertIn("3 pinned entries", problems[0])
        self.assertIn("core/c", problems[0])

    def test_high_density_one_in_one_out_swap_is_allowed(self):
        table = self._table([self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 2})])
        before = {_k(self.REGION, "core/a"): _d("pinned"), _k(self.REGION, "core/b"): _d("pinned")}
        after = {
            _k(self.REGION, "core/a"): _d("pinned"),
            _k(self.REGION, "core/b"): _d("more"),       # one pinned slot freed
            _k(self.REGION, "core/c"): _d("pinned"),     # and filled
        }
        self.assertEqual(policy.failures(before, after, budget_table=table), [])

    def test_low_density_region_can_fill_a_free_slot(self):
        table = self._table([self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 1, "web:regular": 1})])
        before = {}
        after = {_k(self.LOW_REGION, "core/workspace-new-tab"): _d("pinned")}
        # A newly supported entry on the free compact slot is objectively admitted.
        self.assertEqual(policy.failures(before, after, budget_table=table), [])

    def test_low_density_promotion_within_cap_is_allowed_but_a_net_add_is_not(self):
        table = self._table([self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 2})])
        before = {_k(self.LOW_REGION, "core/a"): _d("pinned"),
                  _k(self.LOW_REGION, "core/b"): _d("more")}
        after = {_k(self.LOW_REGION, "core/a"): _d("pinned"),
                  _k(self.LOW_REGION, "core/b"): _d("pinned")}
        self.assertEqual(policy.failures(before, after, budget_table=table), [])
        # A third pinned would exceed the bounded cap even though the tier allows up to 2.
        over = {**after, _k(self.LOW_REGION, "core/c"): _d("pinned")}
        problems = policy.failures(before, over, budget_table=table)
        self.assertTrue(any("pinned_budget 2" in p for p in problems), problems)

    def test_budget_does_not_relax_the_conservative_more_rule(self):
        table = self._table([self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 5})])
        before = {_k(self.REGION, "core/a"): _d("hidden")}
        after = {_k(self.REGION, "core/a"): _d("more")}
        problems = policy.failures(before, after, budget_table=table)
        self.assertEqual(len(problems), 1)
        self.assertIn("increases exposure: hidden -> more", problems[0])

    def test_budget_never_relaxes_protected_defaults(self):
        table = self._table([self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 9})])
        key = _k(self.REGION, "core/answer-body")
        before = {key: _d("pinned", protected=True)}
        after = {key: _d("more", protected=True)}
        problems = policy.failures(before, after, budget_table=table)
        self.assertTrue(any("changes a protected default" in p for p in problems), problems)
        after_unprotected = {key: _d("pinned", protected=False)}
        problems = policy.failures(before, after_unprotected, budget_table=table)
        self.assertTrue(any("loses a protected entry or its protection" in p for p in problems), problems)

    def test_without_a_budget_table_legacy_policy_is_unchanged(self):
        before, after = {}, {_k(self.REGION, "core/a"): _d("pinned")}
        problems = policy.failures(before, after)
        self.assertEqual(len(problems), 1)
        self.assertIn("newly supported: default must be hidden, not pinned", problems[0])
        self.assertTrue(all("pinned_budget" not in p for p in problems))

    def test_change_problems_lock_high_regions_and_bound_low_ones(self):
        high = self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 2, "web:regular": 5})
        low = self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 1, "web:regular": 1})
        base = self._table([high, low])

        def diff(new_rows):
            return budgets.change_problems(base, self._table(new_rows))

        # High budget raise is rejected.
        raised = {**high, "pinned_budget": {"web:compact": 3, "web:regular": 5}}
        self.assertTrue(any("cannot rise 2 -> 3" in p for p in diff([raised, low])))
        # High tier downgrade is rejected even when the small budgets would pass the low cap: build the candidate
        # table directly so parse's low-cap rule is not the thing being tested here.
        small_high = budgets.RegionBudget("core/navigation.mobile-tab-bar", budgets.TIER_HIGH, {"web:compact": 1})
        small_base = budgets.BudgetTable({small_high.region: small_high})
        downgraded = budgets.BudgetTable({small_high.region: budgets.RegionBudget(
            small_high.region, budgets.TIER_LOW, {"web:compact": 1})})
        self.assertTrue(any("cannot be re-tiered" in p
                            for p in budgets.change_problems(small_base, downgraded)))
        # Removing a high row or scope is rejected.
        self.assertTrue(any("budget row cannot be removed" in p
                            for p in diff([low])))  # high row absent
        missing_scope = {**high, "pinned_budget": {"web:regular": 5}}
        self.assertTrue(any("scope budget cannot be removed" in p for p in diff([missing_scope, low])))
        # A low region may grow within the hard cap.
        grown_low = {**low, "pinned_budget": {"web:compact": 2, "web:regular": 1}}
        self.assertEqual(diff([high, grown_low]), [])
        # Promoting low -> high without raising is allowed; raising during promotion is rejected.
        promoted = {**low, "tier": budgets.TIER_HIGH}
        self.assertEqual(diff([high, promoted]), [])
        promoted_raise = {**low, "tier": budgets.TIER_HIGH,
                          "pinned_budget": {"web:compact": 2, "web:regular": 1}}
        self.assertTrue(any("cannot raise its pinned_budget" in p
                            for p in diff([high, promoted_raise])))

    def test_new_high_density_rows_and_scopes_cannot_reserve_headroom(self):
        region = "core/new.dense-surface"
        empty = self._table([])

        def problems(new_rows, defaults):
            return budgets.change_problems(empty, self._table(new_rows), defaults)

        # A brand-new high-density row may declare exactly the merged pinned count: zero or one both pass.
        self.assertEqual(problems([self._row(region, budgets.TIER_HIGH, {"web:compact": 0})], {}), [])
        one_pinned = {_k(region, "core/a"): _d("pinned")}
        self.assertEqual(problems([self._row(region, budgets.TIER_HIGH, {"web:compact": 1})], one_pinned), [])
        # Declaring more free slots than the merged tree actually has reserves unearned headroom and is blocked.
        for limit, defaults in ((1, {}), (2, one_pinned)):
            with self.subTest(limit=limit, count=len(defaults)):
                found = problems([self._row(region, budgets.TIER_HIGH, {"web:compact": limit})], defaults)
                self.assertEqual(len(found), 1, found)
                self.assertIn("zero free slots", found[0])
                self.assertIn(f"pinned_budget {limit}", found[0])

        # A scope newly added to an existing high-density row obeys the same rule.
        base = self._table([self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 1})])

        def scope_diff(regular_limit, regular_defaults=None):
            candidate = self._table([self._row(
                self.REGION, budgets.TIER_HIGH, {"web:compact": 1, "web:regular": regular_limit})])
            return budgets.change_problems(base, candidate, regular_defaults or {})

        self.assertEqual(scope_diff(0, {}), [])
        regular_one = {_k(self.REGION, "core/a", "web", "regular"): _d("pinned")}
        self.assertEqual(scope_diff(1, regular_one), [])
        for limit, defaults in ((1, {}), (2, regular_one)):
            with self.subTest(scope_limit=limit):
                found = scope_diff(limit, defaults)
                self.assertEqual(len(found), 1, found)
                self.assertIn("newly declared core-high-density capacity", found[0])

        # The low-density tier keeps its bounded growth freedom and is not held to zero headroom on a new row.
        low = self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 2})
        self.assertEqual(problems([low], {}), [])

    def test_promoting_low_density_to_high_holds_a_new_scope_to_zero_headroom(self):
        # P2 follow-up (#36134): promoting a standalone-low-density row to core-high-density and adding a scope that
        # was missing in the base in the same change must apply the zero-free-slot rule under the TARGET high tier,
        # not only when the row was already high-density in the base.
        region = self.LOW_REGION
        base = self._table([self._row(region, budgets.TIER_LOW, {"web:compact": 1})])
        regular_one = {_k(region, "core/workspace-new-tab", "web", "regular"): _d("pinned")}

        def diff(regular_limit, defaults):
            candidate = self._table([self._row(
                region, budgets.TIER_HIGH, {"web:compact": 1, "web:regular": regular_limit})])
            return budgets.change_problems(base, candidate, defaults)

        # A new scope declared at exactly the merged pinned count has zero free slots and passes.
        self.assertEqual(diff(1, regular_one), [])
        # A positive limit with no merged pin, or above the merged count, reserves headroom and is blocked.
        for limit, defaults in ((1, {}), (2, regular_one)):
            with self.subTest(limit=limit, count=len(defaults)):
                found = diff(limit, defaults)
                self.assertEqual(len(found), 1, found)
                self.assertIn("zero free slots", found[0])
                self.assertIn("web:regular", found[0])
                self.assertIn(f"pinned_budget {limit}", found[0])
        # A row that stays low-density still keeps its bounded growth freedom for a newly added scope.
        low_candidate = self._table([self._row(
            region, budgets.TIER_LOW, {"web:compact": 1, "web:regular": 2})])
        self.assertEqual(budgets.change_problems(base, low_candidate, {}), [])

    def test_zero_headroom_and_coverage_together_force_an_exact_count(self):
        region = "core/new.exact"
        before = self._table([])
        defaults = {_k(region, "core/a"): _d("pinned"), _k(region, "core/b"): _d("pinned")}
        # A limit below the merged count is caught by coverage (count > limit); the diff rule does not duplicate it.
        under = self._table([self._row(region, budgets.TIER_HIGH, {"web:compact": 1})])
        self.assertTrue(any("exceed the declared pinned_budget 1" in p
                            for p in budgets.coverage_problems(under, defaults)))
        self.assertEqual(budgets.change_problems(before, under, defaults), [])
        # A limit above the merged count is caught by the zero-headroom diff rule; coverage accepts it.
        over = self._table([self._row(region, budgets.TIER_HIGH, {"web:compact": 3})])
        self.assertEqual(budgets.coverage_problems(over, defaults), [])
        self.assertTrue(budgets.change_problems(before, over, defaults))
        # The truthful limit equals the count and both checks pass.
        exact = self._table([self._row(region, budgets.TIER_HIGH, {"web:compact": 2})])
        self.assertEqual(budgets.coverage_problems(exact, defaults), [])
        self.assertEqual(budgets.change_problems(before, exact, defaults), [])

    def test_coverage_flags_undeclared_and_under_budget_regions(self):
        table = self._table([self._row(self.REGION, budgets.TIER_LOW, {"web:compact": 1})])
        defaults = {_k("core/other.region", "core/x"): _d("pinned")}
        problems = budgets.coverage_problems(table, defaults)
        self.assertTrue(any("no region-budget entry" in p for p in problems))
        defaults = {_k(self.REGION, "core/a"): _d("pinned"), _k(self.REGION, "core/b"): _d("pinned")}
        problems = budgets.coverage_problems(table, defaults)
        self.assertTrue(any("exceed the declared pinned_budget 1" in p for p in problems))

    def test_graduation_budget_exempts_a_fitting_pinned_entry_but_not_more_or_over_cap(self):
        binding = gates.Binding(self.LOW_REGION, None, gates.Gate("feature", "side_workspace"))
        events = [gates.Graduation(binding, "feature side_workspace graduated")]
        key = _k(self.LOW_REGION, "core/workspace-new-tab")
        defaults = {key: _d("pinned")}
        fitting = self._table([self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 1})])
        self.assertEqual(gates.graduation_failures(events, defaults, budgets=fitting), [])
        # Over capacity still blocks with the graduation line.
        tight = self._table([self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 0})])
        problems = gates.graduation_failures(events, defaults, budgets=tight)
        self.assertEqual(len(problems), 1)
        self.assertIn("graduation exposure gate", problems[0])
        # A ``more`` default is outside the pinned budget and still needs an owner decision.
        more_defaults = {key: _d("more")}
        self.assertTrue(gates.graduation_failures(events, more_defaults, budgets=fitting))

    def test_graduation_budget_only_exempts_the_matching_scope(self):
        binding = gates.Binding(self.LOW_REGION, None, gates.Gate("feature", "side_workspace"))
        events = [gates.Graduation(binding, "feature side_workspace graduated")]
        regular_key = _k(self.LOW_REGION, "core/workspace-new-tab", "web", "regular")
        defaults = {regular_key: _d("pinned")}
        # A budget declared only for compact does not cover the regular key.
        compact_only = self._table([self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:compact": 1})])
        lines = gates.graduation_failures(events, defaults, budgets=compact_only)
        self.assertEqual(len(lines), 1, lines)
        self.assertIn("web:regular", lines[0])
        # The matching regular budget within capacity exempts it.
        matching = self._table([self._row(self.LOW_REGION, budgets.TIER_LOW, {"web:regular": 1})])
        self.assertEqual(gates.graduation_failures(events, defaults, budgets=matching), [])

    def test_covered_entries_marks_only_within_budget_web_pairs(self):
        table = self._table([self._row(self.REGION, budgets.TIER_HIGH, {"web:compact": 1, "web:regular": 1})])
        defaults = {
            _k(self.REGION, "core/a", "web", "compact"): _d("pinned"),
            _k(self.REGION, "core/a", "web", "regular"): _d("pinned"),
        }
        covered = budgets.covered_entries(table, defaults)
        self.assertIn((self.REGION, "core/a"), covered)
        # Two compact pinned against a budget of 1 withholds credit.
        over = dict(defaults)
        over[_k(self.REGION, "core/b", "web", "compact")] = _d("pinned")
        covered = budgets.covered_entries(table, over)
        self.assertNotIn((self.REGION, "core/a"), covered)


def _legacy_go_from_generated_catalog(doc):
    """Synthesize a legacy Go recommendation source from catalog.gen.json for dual-format transition tests."""
    by_scope = {}
    for region in doc["regions"]:
        rid = region["region_id"]
        for entry in region["entries"]:
            eid = entry["id"]
            for scope, state in sorted(entry["scopes"].items()):
                host, _ = scope.split(":", 1)
                by_scope.setdefault((scope, rid), []).append((eid, state["recommended"]["visibility"], host))
    lines = [
        "package uiplacementshttp",
        "func publicRecommendation() assistantwire.UIPlacementRecommendation {",
        "    return recommendation([]assistantwire.UIPlacementBucket{",
    ]
    for (scope, rid), items in sorted(by_scope.items()):
        lines.append(f'        {{Scope: "{scope}", RegionID: "{rid}", Entries: []assistantwire.UIPlacementEntry{{')
        for eid, vis, host in items:
            lines.append(f'            hostedPlacement("{eid}", {vis}, "{host}"),')
        lines.append("        }},")
    lines.extend(["    })", "}"])
    return "\n".join(lines) + "\n"


def _generated_catalog_from_legacy(root):
    """Load the live catalog.gen.json (or synthesize it from legacy Go sources when absent)."""
    gen = root / parity.CATALOG_GEN
    if gen.is_file():
        return json.loads(gen.read_text(encoding="utf-8"))
    sources = {p: (root / p).read_text(encoding="utf-8") for p in ratchet.parity_paths(root)}
    snap = parity.snapshot(sources, include_legacy=False)
    legacy_go = {p: ratchet.source_without_comments(t) for p, t in sources.items() if parity.catalog_source(p)}
    all_pairs = parity.catalog_pairs(legacy_go)
    regions = {}
    for region, entry in sorted(all_pairs):
        regions.setdefault(region, {})[entry] = {"id": entry, "scopes": {}}
    for key, rec in sorted(snap.defaults.items()):
        if not rec.supported or key.region not in regions or key.entry_id not in regions[key.region]:
            continue
        rel = snap.released[key]
        entry_obj = regions[key.region][key.entry_id]
        if rec.protected:
            entry_obj["protected"] = True
        entry_obj["scopes"][f"{key.host}:{key.form_factor}"] = {
            "released": {"visibility": rel.default_visibility},
            "recommended": {"visibility": rec.default_visibility},
        }
    return {
        "schema_version": 1,
        "generated_by": "test",
        "regions": [
            {
                "region_id": region_id,
                "domain": region_id.split("/", 1)[1].split(".", 1)[0],
                "count_rule": "overflow",
                "entries": [e for e in entries.values() if e["scopes"]],
            }
            for region_id, entries in sorted(regions.items())
            if any(e["scopes"] for e in entries.values())
        ],
    }


class DualFormatCatalogGuardTests(unittest.TestCase):
    setUp = GuardTests.setUp
    write = GuardTests.write
    save_baseline = GuardTests.save_baseline
    run_guard = GuardTests.run_guard
    git = GuardTests.git
    commit = GuardTests.commit
    def _find_entry(self, doc, region_id, entry_id):
        for region in doc["regions"]:
            if region["region_id"] == region_id:
                for entry in region["entries"]:
                    if entry["id"] == entry_id:
                        return region, entry
        raise KeyError((region_id, entry_id))

    def test_generated_catalog_parser_fails_closed_on_malformed_inputs(self):
        from ui_governance import catalog as cat
        valid = _generated_catalog_from_legacy(ROOT)
        parsed = cat.parse(
            json.dumps(valid),
            key_type=parity.Key,
            default_type=parity.Default,
            unsupported=parity.UNSUPPORTED,
            scopes=parity.SCOPES,
        )
        # Only Session overview still ships pinned despite the compact Web recommendation of "more".
        for name, released in (("locate-in-sidebar", "more"), ("session-overview", "pinned"), ("new-chat", "more")):
            key = parity.Key("core/conversation.header", f"core/conversation.{name}", "web", "compact")
            self.assertEqual(parsed.released[key].default_visibility, released)
            self.assertEqual(parsed.recommended[key].default_visibility, "more")

        for label, payload, pattern in (
            ("bad_json", "{not json", "malformed JSON"),
            ("dup_key", '{"schema_version":1,"schema_version":1,"regions":[]}', "duplicate JSON"),
            ("bad_version", json.dumps({**valid, "schema_version": 2}), "schema_version"),
            ("bad_count_rule", json.dumps({
                "schema_version": 1,
                "regions": [{**valid["regions"][0], "count_rule": "bogus"}],
            }), "count_rule"),
            ("unknown_order_entry", json.dumps({
                "schema_version": 1,
                "regions": [{
                    **valid["regions"][0],
                    "scopes": {"web:regular": {"released": {"order": ["core/unknown.entry"]}}},
                }],
            }), "unknown entry ID"),
        ):
            with self.subTest(label=label), self.assertRaisesRegex(ValueError, pattern):
                cat.parse(payload, key_type=parity.Key, default_type=parity.Default,
                          unsupported=parity.UNSUPPORTED, scopes=parity.SCOPES)

    def test_transition_from_legacy_go_catalog_to_generated_json_passes_both_gates(self):
        # Verify DualFormatCatalogGuardTests scenarios on GuardTests without re-running the whole base class twice.
        for path in (registry.SETTINGS, registry.COMPAT):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.write(budgets.PATH, (ROOT / budgets.PATH).read_text(encoding="utf-8"))
        doc = _generated_catalog_from_legacy(ROOT)
        gen_path = self.root / parity.CATALOG_GEN
        if gen_path.exists():
            gen_path.unlink()
        self.write(CATALOG + "recommendation.go", _legacy_go_from_generated_catalog(doc))
        self.git("init", "-qb", "main")
        base = self.commit("Legacy Go catalog on main")
        self.write(parity.CATALOG_GEN, json.dumps(doc, indent=2) + "\n")
        for go_file in list((self.root / CATALOG).glob("recommendation*.go")):
            go_file.unlink()
        head = self.commit("Switch to generated catalog.gen.json")
        status, output = self.run_guard()
        self.assertEqual(status, 0, output)
        registry.check(self.root)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertEqual(failures, [], failures)

    def test_generated_catalog_separates_recommended_drift_from_immutable_released_behavior(self):
        self.write(budgets.PATH, (ROOT / budgets.PATH).read_text(encoding="utf-8"))
        doc = _generated_catalog_from_legacy(ROOT)
        # Seed region order/limit metadata on core/conversation.header so released metadata immutability is tested too.
        header = next(r for r in doc["regions"] if r["region_id"] == "core/conversation.header")
        header["scopes"] = {
            "web:regular": {
                "released": {
                    "count_rule": "overflow",
                    "limit": 5,
                    "variant": "standard",
                    "order": ["core/conversation.tasks", "core/conversation.locate-in-sidebar"],
                }
            }
        }
        _, tasks_entry = self._find_entry(doc, "core/conversation.header", "core/conversation.tasks")
        tasks_entry["scopes"]["web:regular"]["released"]["slot"] = "primary"
        tasks_entry["scopes"]["web:regular"]["released"]["mounts"] = {"toolbar": {"visibility": "pinned"}}

        self.write(parity.CATALOG_GEN, json.dumps(doc, indent=2) + "\n")
        for go_file in list((self.root / CATALOG).glob("recommendation*.go")):
            go_file.unlink()
        self.git("init", "-qb", "main")
        base = self.commit("Generated catalog baseline")

        # 1. Lowering recommended visibility without touching released passes (unadopted users stay unchanged).
        doc_rec = json.loads(json.dumps(doc))
        _, tasks_rec = self._find_entry(doc_rec, "core/conversation.header", "core/conversation.tasks")
        tasks_rec["scopes"]["web:regular"]["recommended"]["visibility"] = "more"
        self.write(parity.CATALOG_GEN, json.dumps(doc_rec, indent=2) + "\n")
        golden = (self.root / registry.PROJECTIONS).read_text(encoding="utf-8").replace(
            "web:regular core/conversation.header core/conversation.tasks=pinned",
            "web:regular core/conversation.header core/conversation.tasks=more",
            1,
        )
        self.write(registry.PROJECTIONS, golden)
        head_rec = self.commit("Lower recommended visibility while keeping released pinned")
        status, output = self.run_guard()
        self.assertEqual(status, 0, output)
        failures, _, _ = changed_ratchets.check(self.root, base, head_rec)
        self.assertEqual(failures, [], failures)

        # 2. Mutating released visibility (down OR up) or released slot/order/limit/count_rule/mounts is refused.
        self.git("reset", "--hard", "-q", base)
        doc_rel = json.loads(json.dumps(doc))
        _, tasks_rel = self._find_entry(doc_rel, "core/conversation.header", "core/conversation.tasks")
        tasks_rel["scopes"]["web:regular"]["released"]["visibility"] = "more"
        tasks_rel["scopes"]["web:regular"]["released"]["slot"] = "secondary"
        tasks_rel["scopes"]["web:regular"]["released"]["mounts"] = {"toolbar": {"visibility": "more"}}
        header_rel = next(r for r in doc_rel["regions"] if r["region_id"] == "core/conversation.header")
        header_rel["scopes"]["web:regular"]["released"]["limit"] = 3
        header_rel["scopes"]["web:regular"]["released"]["count_rule"] = "none"
        header_rel["scopes"]["web:regular"]["released"]["order"] = [
            "core/conversation.locate-in-sidebar", "core/conversation.tasks",
        ]
        self.write(parity.CATALOG_GEN, json.dumps(doc_rel, indent=2) + "\n")
        head_rel = self.commit("Mutate immutable released behavior")
        failures, _, _ = changed_ratchets.check(self.root, base, head_rel)
        joined = "\n".join(failures)
        for expected in (
            "changes immutable released default: pinned -> more",
            "changes immutable released slot: primary -> secondary",
            "changes immutable released mounts",
            "changes immutable released count_rule: overflow -> none",
            "changes immutable released limit: 5 -> 3",
            "changes immutable released order",
            "releases more but the client defaults to pinned",
        ):
            self.assertIn(expected, joined)

        # 3. Removing catalog.gen.json once present in base is refused.
        self.git("reset", "--hard", "-q", base)
        (self.root / parity.CATALOG_GEN).unlink()
        head_del = self.commit("Delete generated catalog")
        failures, _, _ = changed_ratchets.check(self.root, base, head_del)
        self.assertTrue(any("removes the generated UI placement catalog" in f for f in failures), failures)

    def test_unverifiable_web_released_defaults_fail_closed(self):
        # P1 (#42216 follow-up): under catalog.gen.json, replacing a Web literal default with a runtime expression,
        # omitting defaultVisibility, or using a non-literal compactVisibility / *_COMPACT_DEFAULTS entry must fail
        # closed instead of yielding None and skipping released-default verification.
        sources = {p: (ROOT / p).read_text(encoding="utf-8") for p in ratchet.parity_paths(ROOT)}
        self.assertEqual(parity.snapshot(sources).problems, [])

        # 1. Non-literal / omitted defaultVisibility on a Web binding fails closed in both full and incremental gates.
        blocks_path = "web/src/views/chat/message-process-blocks-placements.ts"
        orig_line = '[MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },'
        self.assertIn(orig_line, sources[blocks_path])
        for label, mutated_line in (
            ("runtime_call", "[MESSAGE_WORK_STEPS]: { defaultVisibility: computeVisibility() },"),
            ("ternary_expr", '[MESSAGE_WORK_STEPS]: { defaultVisibility: isHidden ? "hidden" : "pinned" },'),
            ("logical_expr", '[MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" || "hidden" },'),
            ("omitted_default", "[MESSAGE_WORK_STEPS]: {},"),
        ):
            with self.subTest(case=label):
                problems = parity.snapshot({
                    **sources,
                    blocks_path: sources[blocks_path].replace(orig_line, mutated_line, 1),
                }).problems
                for size in ("compact", "regular"):
                    self.assertIn(
                        f"web:{size} core/message.process-blocks: core/message.work-steps "
                        "releases pinned but the client default cannot be verified",
                        problems,
                    )

        # 2. Non-literal compactVisibility fails closed on web:compact (never falls back to defaultVisibility).
        inbox_path = "web/src/views/inbox/inbox-detail-toolbar-placements.ts"
        compact_target = ('[INBOX_CREATE_TODO]: { defaultVisibility: "pinned" as UIPlacementVisibility, '
                          'compactVisibility: "more" as UIPlacementVisibility')
        self.assertIn(compact_target, sources[inbox_path])
        compact_problems = parity.snapshot({
            **sources,
            inbox_path: sources[inbox_path].replace(
                compact_target, compact_target.replace('"more" as UIPlacementVisibility', 'computeCompact()'), 1),
        }).problems
        self.assertIn(
            "web:compact core/inbox.detail-toolbar: core/inbox.create-todo "
            "releases more but the client default cannot be verified",
            compact_problems,
        )
        self.assertFalse(any("web:regular core/inbox.detail-toolbar: core/inbox.create-todo" in p for p in compact_problems))

        # 3. Non-literal entry in *_COMPACT_DEFAULTS fails closed on web:compact (never falls back to base defaults).
        dir_path = "web/src/views/agents/agents-directory-placements.ts"
        overlay_target = '[AGENTS_DIR_NEW_AGENT]: "more",'
        self.assertIn(overlay_target, sources[dir_path])
        overlay_problems = parity.snapshot({
            **sources,
            dir_path: sources[dir_path].replace(overlay_target, "[AGENTS_DIR_NEW_AGENT]: computeCompact(),", 1),
        }).problems
        self.assertIn(
            "web:compact core/agents.directory-actions: core/agents.directory-new-agent "
            "releases more but the client default cannot be verified",
            overlay_problems,
        )
        self.assertFalse(any("web:regular core/agents.directory-actions: core/agents.directory-new-agent" in p
                             for p in overlay_problems))

        # 4. Removing bundledHeaderVisibility on core/conversation.header fails closed.
        header_path = "web/src/views/chat/conversation-header-placements.ts"
        self.assertIn("function bundledHeaderVisibility", sources[header_path])
        header_problems = parity.snapshot({
            **sources,
            header_path: sources[header_path].replace("function bundledHeaderVisibility", "function removedHeaderHelper", 1),
        }).problems
        self.assertTrue(
            any("core/conversation.header:" in p and "client default cannot be verified" in p for p in header_problems),
            header_problems,
        )

        # 5. End-to-end incremental gate catches the Web runtime expression while valid literal changes stay clean.
        self.write(budgets.PATH, (ROOT / budgets.PATH).read_text(encoding="utf-8"))
        self.write("web/package-lock.json", (ROOT / "web/package-lock.json").read_text(encoding="utf-8"))
        self.git("init", "-qb", "main")
        base = self.commit("Generated catalog baseline")
        self.write(blocks_path, sources[blocks_path].replace(
            orig_line, "[MESSAGE_WORK_STEPS]: { defaultVisibility: computeVisibility() },", 1))
        head_bad = self.commit("Replace Web literal default with runtime expression")
        failures, _, _ = changed_ratchets.check(self.root, base, head_bad)
        for size in ("compact", "regular"):
            self.assertIn(
                f"web:{size} core/message.process-blocks: core/message.work-steps "
                "releases pinned but the client default cannot be verified",
                failures,
            )

        # Valid literal change (equivalent spelling with satisfies) passes both gates.
        self.git("reset", "--hard", "-q", base)
        self.write(blocks_path, sources[blocks_path].replace(
            orig_line, '[MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" satisfies UIPlacementVisibility },', 1))
        head_ok = self.commit("Keep literal pinned default with satisfies annotation")
        self.assertEqual(self.run_guard()[0], 0)
        self.assertEqual(changed_ratchets.check(self.root, base, head_ok)[0], [])

    def test_enum_dropping_default_declarations_fails_closed(self):
        # An enum that previously declared defaultVisibility must never silently stop declaring defaults.
        sources = {p: (ROOT / p).read_text(encoding="utf-8") for p in ratchet.parity_paths(ROOT)}
        # 1. Removing defaultVisibility from a declaring Apple enum fails single-tree parity.
        removed_prop = sources[parity.APPLE_ACTIONS].replace(
            "public var defaultVisibility: UIPlacementVisibility",
            "public var removedVisibility: UIPlacementVisibility",
            1,
        )
        with self.assertRaises(parity.PlacementError):
            parity.snapshot({**sources, parity.APPLE_ACTIONS: removed_prop})

        # 2. Direct policy check: declares_default True -> False fails; False -> True (tightening) passes.
        key = Key("core/composer.actions", "core/composer.model", "ios", "compact")
        declared = {key: Default(True, "pinned", False, True)}
        undeclared = {key: Default(True, "pinned", False, False)}
        drop_failures = policy.released_failures(declared, undeclared, before_meta=({}, {}), after_meta=({}, {}))
        self.assertEqual(
            drop_failures,
            [f"{key} stopped declaring a client default; released default cannot be verified"],
        )
        self.assertEqual(
            policy.released_failures(undeclared, declared, before_meta=({}, {}), after_meta=({}, {})),
            [],
        )

        # 3. End-to-end merge gate: renaming ComposerActionPlacement and dropping defaultVisibility so
        #    apple_registry flips declares_defaults from True to False is rejected for every entry.
        self.write(budgets.PATH, (ROOT / budgets.PATH).read_text(encoding="utf-8"))
        self.git("init", "-qb", "main")
        base = self.commit("Baseline with ComposerActionPlacement declaring defaults")
        renamed_actions = (
            sources[parity.APPLE_ACTIONS]
            .replace("ComposerActionPlacement", "RenamedComposerPlacement")
            .replace("public var defaultVisibility: UIPlacementVisibility",
                     "public var removedVisibility: UIPlacementVisibility", 1)
        )
        renamed_hub = sources[parity.APPLE_READERS["ios"]].replace("ComposerActionPlacement", "RenamedComposerPlacement")
        self.write(parity.APPLE_ACTIONS, renamed_actions)
        self.write(parity.APPLE_READERS["ios"], renamed_hub)
        head = self.commit("Drop defaultVisibility by renaming enum into non-declaring branch")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertIn(
            "ios:compact core/composer.actions: core/composer.model "
            "stopped declaring a client default; released default cannot be verified",
            failures,
        )
        self.assertIn(
            "ios:regular core/composer.actions: core/composer.model "
            "stopped declaring a client default; released default cannot be verified",
            failures,
        )

    def test_released_order_compares_effective_permuted_entries(self):
        # P2 (#42216 follow-up): deleting an ID from released order while it stays in entries changes the effective
        # permuted order (view.go:permute) and must be reported, rather than intersecting only order IDs.
        from ui_governance.catalog import RegionScopeState

        region, scope = "core/test.region", "web:regular"
        entries = ("core/test.a", "core/test.b", "core/test.c")

        def order_failures(old_state, new_state):
            return policy.released_failures(
                {}, {},
                before_meta=({}, {(region, scope): old_state}),
                after_meta=({}, {(region, scope): new_state}),
            )

        # 1. Removing 'c' from order [b, c, a] -> [b, a] while entries stay [a, b, c] changes permute output
        #    from [b, c, a] to [b, a, c] (previously missed because shared order IDs were [b, a] == [b, a]).
        old_bca = RegionScopeState("overflow", None, None, ("core/test.b", "core/test.c", "core/test.a"), entries)
        new_ba = RegionScopeState("overflow", None, None, ("core/test.b", "core/test.a"), entries)
        problems = order_failures(old_bca, new_ba)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("changes immutable released order", problems[0])
        self.assertIn("['core/test.b', 'core/test.c', 'core/test.a'] -> ['core/test.b', 'core/test.a', 'core/test.c']",
                      problems[0])

        # 2. Clearing order completely ([b, c, a] -> ()) falls back to entries [a, b, c] and must be reported.
        new_empty = RegionScopeState("overflow", None, None, (), entries)
        problems = order_failures(old_bca, new_empty)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("['core/test.b', 'core/test.c', 'core/test.a'] -> ['core/test.a', 'core/test.b', 'core/test.c']",
                      problems[0])

        # 3. Reordering entries directly when order is omitted must also be reported.
        old_plain = RegionScopeState("overflow", None, None, (), entries)
        new_plain_swapped = RegionScopeState("overflow", None, None, (), ("core/test.c", "core/test.b", "core/test.a"))
        problems = order_failures(old_plain, new_plain_swapped)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("['core/test.a', 'core/test.b', 'core/test.c'] -> ['core/test.c', 'core/test.b', 'core/test.a']",
                      problems[0])

        # 4. Valid changes still pass:
        #    - adding a brand-new entry 'd' (appended or omitted from order)
        entries_with_d = (*entries, "core/test.d")
        self.assertEqual(order_failures(
            old_bca, RegionScopeState("overflow", None, None, ("core/test.b", "core/test.c", "core/test.a", "core/test.d"), entries_with_d)
        ), [])
        self.assertEqual(order_failures(
            old_bca, RegionScopeState("overflow", None, None, ("core/test.b", "core/test.c", "core/test.a"), entries_with_d)
        ), [])
        #    - retiring an entry from both entries and order
        self.assertEqual(order_failures(
            old_bca, RegionScopeState("overflow", None, None, ("core/test.c", "core/test.a"), ("core/test.a", "core/test.c"))
        ), [])
        #    - omitting a trailing entry whose permute position is already unchanged ([b, a, c] -> [b, a] on [a, b, c])
        old_bac = RegionScopeState("overflow", None, None, ("core/test.b", "core/test.a", "core/test.c"), entries)
        self.assertEqual(order_failures(old_bac, new_ba), [])

        # 5. End-to-end through catalog.gen.json and changed_ratchets.check:
        #    removing a middle entry from released.order while keeping it in entries is caught.
        self.write(budgets.PATH, (ROOT / budgets.PATH).read_text(encoding="utf-8"))
        doc = json.loads((ROOT / parity.CATALOG_GEN).read_text(encoding="utf-8"))
        usage_region = next(r for r in doc["regions"] if r["region_id"] == "core/usage.popover")
        # Entries in catalog.gen.json start with [refresh, view-toggle, scale-toggle, ...]; put scale-toggle first in base.
        base_order = list(usage_region["scopes"]["web:regular"]["released"]["order"])
        target_id = base_order[1]
        reordered = [target_id] + [item for item in base_order if item != target_id]
        usage_region["scopes"]["web:regular"]["released"]["order"] = reordered
        self.write(parity.CATALOG_GEN, json.dumps(doc, indent=2) + "\n")
        self.git("init", "-qb", "main")
        base = self.commit("Baseline with explicit permuted order")

        # Drop target_id from order while keeping it in entries: permute moves it back to index 1.
        doc_dropped = json.loads(json.dumps(doc))
        usage_dropped = next(r for r in doc_dropped["regions"] if r["region_id"] == "core/usage.popover")
        usage_dropped["scopes"]["web:regular"]["released"]["order"] = [item for item in reordered if item != target_id]
        self.write(parity.CATALOG_GEN, json.dumps(doc_dropped, indent=2) + "\n")
        head = self.commit("Remove entry from released order while keeping it in entries")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertTrue(
            any("web:regular core/usage.popover changes immutable released order" in f for f in failures),
            failures,
        )

    def test_compact_defaults_spread_must_reference_binding_entries_table(self):
        # P2 (#42365 follow-up): spreading another table (or anything other than the exact identifier
        # referenced by the binding's entries table, or spreading after an explicit override) in
        # *_COMPACT_DEFAULTS must fail closed instead of silently falling back to base defaults.
        sources = {p: (ROOT / p).read_text(encoding="utf-8") for p in ratchet.parity_paths(ROOT)}
        dir_path = "web/src/views/agents/agents-directory-placements.ts"
        orig_spread = "...AGENTS_DIRECTORY_DEFAULTS,"
        self.assertIn(orig_spread, sources[dir_path])

        # 1. Existing syntax (spreading the binding's entries table first) passes.
        self.assertEqual(parity.snapshot(sources).problems, [])

        # 2. Spreading a different table, a call expression, or spreading after an override fails closed.
        orig_compact_block = (
            "export const AGENTS_DIRECTORY_COMPACT_DEFAULTS: Readonly<Record<AgentsDirectoryEntryID, UIPlacementVisibility>> = {\n"
            "  ...AGENTS_DIRECTORY_DEFAULTS,\n"
            '  [AGENTS_DIR_NEW_AGENT]: "more",\n'
            "};"
        )
        self.assertIn(orig_compact_block, sources[dir_path])
        other_table_block = (
            "const OTHER_DEFAULTS: Readonly<Record<AgentsDirectoryEntryID, UIPlacementVisibility>> = {\n"
            "  ...AGENTS_DIRECTORY_DEFAULTS,\n"
            '  [AGENTS_DIR_SEARCH]: "hidden",\n'
            "};\n\n"
            + orig_compact_block.replace(orig_spread, "...OTHER_DEFAULTS,", 1)
        )
        reordered_spread_block = (
            "export const AGENTS_DIRECTORY_COMPACT_DEFAULTS: Readonly<Record<AgentsDirectoryEntryID, UIPlacementVisibility>> = {\n"
            '  [AGENTS_DIR_NEW_AGENT]: "more",\n'
            "  ...AGENTS_DIRECTORY_DEFAULTS,\n"
            "};"
        )
        for label, mutated_text in (
            ("different_table", sources[dir_path].replace(orig_compact_block, other_table_block, 1)),
            ("call_expression", sources[dir_path].replace(orig_spread, "...getCompactDefaults(),", 1)),
            ("spread_after_override", sources[dir_path].replace(orig_compact_block, reordered_spread_block, 1)),
            ("inline_entries_binding", sources[dir_path].replace(
                "entries: AGENTS_DIRECTORY_DEFAULTS,",
                'entries: { [AGENTS_DIR_SEARCH]: "pinned" },',
                1,
            )),
        ):
            with self.subTest(case=label), self.assertRaisesRegex(
                parity.PlacementError, "unsupported compact defaults spread"
            ):
                parity.snapshot({**sources, dir_path: mutated_text})

        # 3. End-to-end full ratchet and incremental merge gate both fail closed on a different spread table,
        #    while the unmodified binding stays clean.
        self.write(budgets.PATH, (ROOT / budgets.PATH).read_text(encoding="utf-8"))
        self.write("web/package-lock.json", (ROOT / "web/package-lock.json").read_text(encoding="utf-8"))
        self.git("init", "-qb", "main")
        base = self.commit("Baseline with matching compact defaults spread")
        self.assertEqual(self.run_guard()[0], 0)
        self.assertEqual(changed_ratchets.check(self.root, base, base)[0], [])

        self.write(dir_path, sources[dir_path].replace(orig_compact_block, other_table_block, 1))
        head_bad = self.commit("Spread a different table in compact defaults")
        code, out = self.run_guard()
        self.assertNotEqual(code, 0, out)
        self.assertIn("unsupported compact defaults spread", out)
        with self.assertRaisesRegex(changed_ratchets.CheckError, "unsupported compact defaults spread"):
            changed_ratchets.check(self.root, base, head_bad)


if __name__ == "__main__":
    unittest.main()
