"""Cross-client parity, slot and legacy-default guards for issue #28869."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
import ui_placement_parity as parity
import ui_placement_ratchet as ratchet
from ui_governance import budgets, discovery, gates, pages, policy, registry, slots
from ui_governance.parity import Default, Key

ROOT = Path(__file__).resolve().parents[2]
HOST = "web/src/views/ConversationActions.tsx"
PUBLISHER = "server/internal/extmgr/builtin_ui.go"
MANIFEST = "integrations/example/persona-extension.json"
CACHE_MONITOR = "server/extensions/cache-monitor/manifest.json"
CATALOG = parity.CATALOG


def catalog_sources(root):
    return {path: ratchet.source_without_comments((root / path).read_text(encoding="utf-8"))
            for path in ratchet.parity_paths(root) if path.startswith(CATALOG)}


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

    def replace_catalog(self, before, after):
        path, = [path for path, text in catalog_sources(self.root).items() if before in text]
        self.replace(path, before, after)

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
            (lambda data: data["web"]["entry_choices"][-1]["variants"].reverse(), "wrong Web variants or default"),
            (lambda data: data["web"]["entry_choices"][-2]["visibilities"].insert(1, "more"), "unsupported Web visibility"),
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

    def test_effective_defaults_and_form_factor_drift(self):
        sources = {path: (self.root / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(self.root)}
        chat = CATALOG + "recommendation_chat.go"
        for path, old, new, scope, entry in (
            (chat, "conversationShare, more", "conversationShare, pinned", "android:compact", "conversation.share"),
            (CATALOG + "recommendation.go", "Visibility: visibility, Binding:", "Visibility: pinned, Binding:",
             "android:compact", "conversation.share"),
            (chat, '"harmony:compact", RegionID: ConversationHeader', '"harmony:regular", RegionID: ConversationHeader',
             "harmony:compact", "conversation.files"),
            (parity.HARMONY_CHAT, "formFactor === 'compact'", "formFactor === 'regular'", "harmony:regular", "conversation.files"),
            (parity.ANDROID_HEADER, "UIPlacementVisibility.More", "UIPlacementVisibility.Pinned", "android:regular", "conversation.share"),
            (parity.APPLE_HEADER, "self != .newChat", "true", "ios:regular", "conversation.new-chat"),
            (parity.APPLE_HEADER, ".mac ? .pinned", ".mac ? .more", "macos:regular", "conversation.terminal"),
            ("web/src/views/chat/conversation-header-placements.ts", 'return "hidden";', 'return "more";',
             "web:regular", "conversation.chat-width"),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                problems = ratchet.parity_failures({**sources, path: sources[path].replace(old, new, 1)})
                self.assertTrue(any(scope in problem and entry in problem for problem in problems), problems)

    def test_scoped_model_binding_must_match_the_behavior_matrix(self):
        self.replace_catalog('"core/composer.model", pinned, "web", "android", "harmony", "ios"',
                             '"core/composer.model", pinned, "web", "android", "harmony"')
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", output)
        self.assertIn("ios: no server binding for core/composer.actions: core/composer.model", output)

    def test_voice_call_promotion_fails_even_with_matching_go_projections(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep voice calls hidden by default")
        chat = CATALOG + "recommendation_chat.go"
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                for path, old, new in (
                    (chat, '"module/voice/call", hidden', f'"module/voice/call", {value}'),
                    (registry.PROJECTIONS, "module/voice/call=hidden", f"module/voice/call={value}"),
                ):
                    self.write(path, (ROOT / path).read_text(encoding="utf-8").replace(old, new))
                head = self.commit(f"Promote voice calls to {value}")
                failures, _, _ = changed_ratchets.check(self.root, base, head)
                self.assertNotIn("scoped Core defaults", "\n".join(failures))
                for host, region in (("web", "trailing-actions"), ("ios", "actions")):
                    for size in parity.SIZES:
                        key = parity.Key(f"core/composer.{region}", "module/voice/call", host, size)
                        self.assertIn(f"{key} increases exposure: hidden -> {value}", failures)
                        # A shipped position for older hubs does not change the registered default.
                        self.assertIn(f"{key} recommends {value} but the client defaults to hidden", failures)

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
        self.replace_catalog('hostedPlacement(conversationFiles, more, "harmony")',
                             'hostedPlacement(conversationFiles, more, "ios")')
        self.replace_catalog('web(ConversationTasks, pinned)',
                             'hostedPlacement(ConversationTasks, pinned, "web", "macos")')
        head = self.commit("Change a scoped and a global binding")
        self.assertEqual(self.run_guard()[0], 1)
        self.git("restore", "--source", base, "--", CATALOG)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertEqual(len(failures), 4, failures)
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
                      "recommends pinned but the client defaults to hidden", drift)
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
        for declaration, before, after, entry in (
            (override, "pinned", "hidden", "agents.directory-search"),
            ("var defaultVisibility: UIPlacementVisibility { .hidden }", "hidden", "pinned", "conversation-row-direction-badge"),
        ):
            with self.subTest(entry=entry):
                drift = problems(swift.replace(declaration, declaration.replace(before, after), 1))
                message = f"{entry} recommends {before} but the client defaults to {after}"
                self.assertTrue(any("macos:regular" in p and message in p for p in drift), drift)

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
        self.replace_catalog('"core/message.work-steps", pinned, "web", "ios"',
                             'workStepsID, pinned, "web", "ios", "macos"')
        self.write(CATALOG + "recommendation_steps.go", 'package uiplacementshttp\nconst workStepsID = "core/message.work-steps"\n')
        base = self.commit("Bind work steps on Mac")
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])
        (self.root / parity.ANDROID_HEADER).unlink()
        removed = self.commit("Remove a registry")
        failures, _, _ = changed_ratchets.check(self.root, base, removed)
        self.assertIn(parity.ANDROID_HEADER, "\n".join(failures))
        self.assertNotEqual(self.run_guard()[0], 0)

    def test_split_catalog_changes_trigger_both_gates_on_every_host(self):
        self.git("init", "-qb", "main")
        initial = self.commit("Register the current public placements")
        self.replace_catalog('"core/message.answer-body"', 'answerID')
        self.replace_catalog('"core/message.use-as-context"', 'contextID')
        identifiers = CATALOG + "recommendation_ids.go"
        self.write(identifiers, 'package uiplacementshttp\nconst answerID = "core/message.answer-body"\n'
                                'const contextID = "core/message.use-as-context"\n')
        self.write(CATALOG + "recommendation_ids_test.go", 'package uiplacementshttp_test\nconst answerID = "ignored"\n')
        base = self.commit("Move a binding ID into another file")
        self.assertEqual(changed_ratchets.check(self.root, initial, base)[0], [])
        self.assertEqual(self.run_guard()[0], 0)
        self.replace(identifiers, "answer-body", "answer-typo")
        self.replace(identifiers, "use-as-context", "context-typo")
        head = self.commit("Misspell server IDs in the new file")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.git("restore", "--source", base, "--", identifiers)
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
        path = CATALOG + "recommendation_chat.go"
        files[path] = files[path].replace('"harmony"', '"watchos"')
        with self.assertRaisesRegex(parity.PlacementError, 'watchos'):
            parity.snapshot(files)
        key = parity.Key("core/watch", "core/watch.shortcuts", "watchos", "compact")

        def watch(sources, host, size):
            yield key.region, sources["watch"], parity.Default(True, "hidden")

        with patch.dict(impl.SCOPES, {("watchos", "compact"): watch}):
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
        before = parity.snapshot(sources).defaults
        for path, old, new, entry, count in (
            (parity.WEB_SIDEBAR, '["settings"]', '[]', 'settings', 2),
            (parity.NAV_PREFS, 'key != "settings" && ', '', 'settings', 2),
            (parity.WEB, 'protectedSurface("core/composer.input-and-delivery")', 'surface("core/composer.input-and-delivery")',
             'core/composer.input-and-delivery', 2),
            ("web/src/views/chat/message-process-blocks-placements.ts", "nonHideable: true", "nonHideable: false", "answer-body", 2),
            (parity.APPLE_PROCESS, "self != .answer", "true", "answer-body", 3),
            (CATALOG + "recommendation_chat.go", '"core/message.answer-body", pinned', '"core/message.answer-body", more', 'answer-body', 5),
            (CATALOG + "recommendation_chat.go", 'hostedPlacement("core/message.answer-body", pinned, "web", "ios", "macos"),',
             '', 'answer-body', 5),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                after = parity.snapshot({**sources, path: sources[path].replace(old, new, 1)}).defaults
                failures = policy.failures(before, after)
                self.assertEqual(len(failures), count, failures)
                self.assertTrue(all(entry in problem and "protected" in problem for problem in failures))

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
        sources = catalog_sources(ROOT)
        for path, source in sources.items():
            source = source.replace('{ID: ConversationTasks, Visibility: more}',
                                    '{ID: ConversationTasks, Visibility: more, '
                                    'Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios"}}}')
            sources[path] = source.replace('{ID: messageCopy, Visibility: more}', 'hostedPlacement(messageCopy, more, "ios")')
        scopes = dict(parity.server_scopes(sources))
        tasks = ("core/conversation.header", "core/conversation.tasks")
        copy = ("core/message.footer", "core/message.copy")
        self.assertNotIn(tasks, scopes["web:compact"])
        self.assertIn(tasks, scopes["web:regular"])
        self.assertIn(tasks, scopes["ios:compact"])
        self.assertNotIn(tasks, scopes["ios:regular"])
        self.assertIn(copy, scopes["ios:regular"])
        self.assertNotIn(copy, scopes["harmony:regular"])
        self.assertNotIn(copy, scopes["harmony:compact"])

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
        table = budgets.parse((ROOT / budgets.PATH).read_bytes())
        self.assertEqual(len(table.regions), 66)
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


if __name__ == "__main__":
    unittest.main()
