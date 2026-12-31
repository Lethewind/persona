"""Conversation header entry ratchet, including the lazy mount from #31234."""
import json
import os
from collections import Counter
from contextlib import nullcontext
from pathlib import Path
from types import SimpleNamespace
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
from ui_governance import slots, web_host_guard as guard


ROOT = Path(__file__).resolve().parents[2]
CHAT = "web/src/views/chat/"
SHELL_CHAT = "web/src/views/shell/chat/"
# 6C-2B1 and 6C-2B2 relocated the composer/status and the remaining conversation/stream/export hosts under
# views/shell/chat; ordinary helpers and co-located tests stay in CHAT.
SHELL_CHAT_FILES = frozenset({
    "ForwardHost.tsx", "ReplyBar.tsx", "Composer.tsx", "ComposerPanel.tsx", "ComposerPinnedTool.tsx",
    "CollapsibleComposer.tsx", "AgentStatusLine.tsx", "RefinedAgentStatusLine.tsx", "RunningStatusBar.tsx",
    "StoppedAgentLine.tsx", "ReadOnlyAgentLine.tsx", "ContextRestartNotice.tsx", "QueueStrip.tsx", "QueuePanel.tsx",
    "ChatView.tsx", "ConversationFrame.tsx", "ChatHeaderActions.tsx", "Messages.tsx",
    "MessageStream.tsx", "message-action-model.ts", "message-display-mode.ts", "SelectionMenu.tsx", "Picking.tsx",
    "share-image.ts", "ExportDialog.tsx", "ExportImage.tsx", "MessageActions.tsx",
})


def chat_path(file):
    return (SHELL_CHAT if file in SHELL_CHAT_FILES else CHAT) + file


HOST = SHELL_CHAT + "ChatView.tsx"
# #40706 guard prep: the stopped-Agent surface is retiring ahead of the slots.json removal. The
# parser stops pinning these composer-essential names (in both snapshots) while the Phase-1 catalog
# still declares them; the product PR drops the declarations, migration and source together. Keep
# this list explicit and delete it when the retirement lands.
RETIRED_COMPOSER_ESSENTIALS = frozenset({
    (HOST, "stoppedLine"),
    (HOST, "StoppedAgentLine"),
    (SHELL_CHAT + "ReadOnlyAgentLine.tsx", "canResume"),
    (SHELL_CHAT + "ReadOnlyAgentLine.tsx", "resumeAgent"),
})
WEB = slots.local().web
BINDING = WEB["bindings"]["placements"]
ANCHOR = '<ChatHeaderActions actions={toolbar} />'
CHILD = SHELL_CHAT + "Shell.tsx"
TYPESCRIPT = ROOT / "web/node_modules/typescript/lib/typescript.js"


def header(slot="", declarations="", imports=""):
    return f'''{imports}
        function Header() {{
          {declarations}
          return <header><div>{ANCHOR}{slot}</div>
            {{menu.anchor && <Menu anchor={{menu.anchor}} items={{items}} />}}
          </header>;
        }}'''


class CounterTests(unittest.TestCase):
    def test_popup_only_allows_known_unchecked_preference_inputs(self):
        path = "browser-extension/popup.html"
        checkbox = '<input id="toggle-context-menus" class="toggle-input" type="checkbox" />'
        self.assertFalse(guard.discovery.system_entries(path, '<details id="page-tools">' + checkbox + '</details>'))
        self.assertTrue(guard.discovery.system_entries("browser-extension/other.html", checkbox))
        for html in (checkbox.replace('context-menus', 'export'), checkbox.replace('/>', 'checked />'),
                     checkbox.replace('/>', 'onchange="launch()" />'), '<button id="toggle-context-menus">Run</button>'):
            self.assertTrue(guard.discovery.system_entries(path, html))

    def test_production_excludes_vendored_render_min_bundles_only(self):
        excluded = (
            "android/core/designsystem/src/main/assets/render/mermaid.min.js",
            "android/core/designsystem/src/main/assets/render/katex.min.js",
            "apple/Persona/Resources/Render/mermaid.min.js",
            "apple/Persona/Resources/Render/katex.min.js",
            "harmony/entry/src/main/resources/rawfile/render/mermaid.min.js",
            "harmony/entry/src/main/resources/rawfile/render/katex.min.js",
            "apple/Persona/Resources/Render/diagram.min.mjs",
            "harmony/entry/src/main/resources/rawfile/render/diagram.min.cjs",
        )
        for path in excluded:
            with self.subTest(excluded=path):
                self.assertFalse(guard.discovery.production(path))

        governed = (
            "android/core/designsystem/src/main/assets/render/render.js",
            "android/core/designsystem/src/main/assets/render/render.html",
            "apple/Persona/Resources/Render/render.js",
            "apple/Persona/Resources/Render/preview_pick.js",
            "apple/Persona/Resources/Render/render.html",
            "harmony/entry/src/main/resources/rawfile/render/render.js",
            "harmony/entry/src/main/resources/rawfile/render/render.html",
            "web/src/lib/mermaid.min.js",
            "web/src/views/chat/custom.min.js",
            "apple/PersonaShare/SharePage.min.js",
            "android/feature/settings/src/main/res/raw/extension_web_bundle.min.js",
            "apple/Persona/Resources/Render/nested/mermaid.min.js",
        )
        for path in governed:
            with self.subTest(governed=path):
                self.assertTrue(guard.discovery.production(path))

    def test_tightening_cannot_pay_for_an_extra_copy_or_a_promotion(self):
        shown = guard.Entry("toolbar", "Foo", False, HOST, 3)
        gated = guard.Entry("toolbar", "Foo", True, HOST, 90)
        self.assertFalse(guard.violations([shown], [gated]))
        self.assertEqual(len(guard.violations([shown], [gated, gated])), 1)
        self.assertEqual(len(guard.violations([shown, gated], [shown, shown])), 1)

    def test_moved_helper_matches_unchanged_cross_file_entry_and_blocks_duplication_or_tier_crossing(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        key = (False, "normalizePath", "digest-a")
        old = guard.Entry(f"Core UI in {src}", "item out part", True, src, 228,
                          condition='part!==".."||!abs', moved_helper=key)
        moved = guard.Entry(f"Core UI in {dst}", "item out part", True, dst, 8,
                            condition='part!==".."||!abs', moved_helper=key)
        # Pure move is neutral.
        self.assertEqual(guard.violations([old], [moved]), [])
        # Duplication (kept in source and copied to destination) still fails.
        self.assertEqual(len(guard.violations([old], [old, moved])), 1)
        # Changed helper digest does not match.
        edited = guard.Entry(f"Core UI in {dst}", "item out part", True, dst, 8,
                             condition='part!==".."||!abs', moved_helper=(False, "normalizePath", "digest-b"))
        self.assertEqual(len(guard.violations([old], [edited])), 1)
        # Cross-tier move (internal -> core) does not match.
        other_tier = guard.Entry(f"Core UI in {dst}", "item out part", True, dst, 8,
                                 condition='part!==".."||!abs', moved_helper=(True, "normalizePath", "digest-a"))
        self.assertEqual(len(guard.violations([old], [other_tier])), 1)
        # Moving into or out of a managed host file does not match.
        managed_dst = guard.Entry(f"Core UI in {dst}", "item out part", True, dst, 8,
                                  condition='part!==".."||!abs', moved_helper=key, managed=True)
        self.assertEqual(len(guard.violations([old], [managed_dst])), 1)
        managed_src = guard.Entry(f"Core UI in {src}", "item out part", True, src, 228,
                                  condition='part!==".."||!abs', moved_helper=key, managed=True)
        self.assertEqual(len(guard.violations([managed_src], [moved])), 1)
        # Registered surfaces are never cross-file matched as moved helpers.
        reg_old = guard.Entry("page-toolbar", "item out part", True, src, 10, moved_helper=key)
        reg_new = guard.Entry("workspace-toolbar", "item out part", True, dst, 10, moved_helper=key)
        self.assertEqual(len(guard.violations([reg_old], [reg_new])), 1)


@unittest.skipUnless(TYPESCRIPT.is_file(), "requires the trusted Web TypeScript install")
class VerbatimSplitCreditTests(unittest.TestCase):
    """Run the filter comparison with the real parser and two isolated in-memory Git trees."""

    OLD, NEW, CALLER = "web/src/old.ts", "web/src/x.ts", "web/src/view.ts"
    KEPT = "export const kept = 1;\n"
    MOVED = "export function a() {\n  return actions.filter(Boolean);\n}\n"
    BEFORE = 'import { a } from "./old"; a();'
    AFTER = 'import { a } from "./x"; a();'
    LOSS = "web/src/old.ts: lost action visibility filter actions.filter:Boolean"
    ITEMS = 'import {actions} from "./items";\n'
    MODULES = {"web/src/items.ts": "export const actions = [], other = [1]; export default [2];",
               "web/src/other.ts": "export const actions = [3];",
               "web/src/sub/items.ts": "export const actions = [4];"}

    @classmethod
    def setUpClass(cls):
        cls.parse = staticmethod(cls.enterClassContext(guard.parser()))

    def split(self, code=MOVED, *, moved=None, before=BEFORE, after=AFTER, link="", caller=CALLER,
              destination=NEW, unchanged=None, expected=(), retained=KEPT, changes=None):
        base = {**(unchanged or {}), self.OLD: self.KEPT + code}
        head = {**(unchanged or {}), destination: code if moved is None else moved}
        if retained is not None:
            head[self.OLD] = retained + link
        for path, (prior, current) in {caller: (before, after), **(changes or {})}.items():
            if prior is not None:
                base[path] = prior
            head[path] = current
        touched = {p for p in base.keys() | head.keys() if base.get(p) != head.get(p)}

        def blobs(tree, paths):
            return {p: tree[p].encode() for p in paths if p in tree}

        repo = SimpleNamespace(blobs=blobs, run=lambda args: b"")
        change = SimpleNamespace(base=base, repo=repo, touched=touched, as_merged=lambda paths: blobs(head, paths))
        with patch.object(guard, "locked_parser", return_value=nullcontext(self.parse)):
            failures = guard.check(change, WEB, touched, guard.discovery.Ownership(""), slots.local(), exact=False)
        self.assertEqual(failures, list(expected))

    def test_strings_and_templates_are_not_edges(self):
        for text in ("""'import { a } from "./x"; a();'""", '`export * from "./x";`'):
            with self.subTest(text=text):
                self.split(link=text, after="", expected=[self.LOSS])
                self.split(after=text, expected=[self.LOSS])

    def test_comment_after_a_regex_containing_a_quote(self):
        self.split(after="""const pattern = /'/; // import { a } from "./x"; a();""", expected=[self.LOSS])

    def test_swapped_function_bodies(self):
        other = "export function b() {\n  return [];\n}\n"
        self.split(self.MOVED + other, moved=other.replace("b()", "a()") + self.MOVED.replace("a()", "b()"),
                   expected=[self.LOSS])

    def test_sibling_is_not_the_filter_owner(self):
        self.split(self.MOVED + "export const b = 1;", before='import {a,b} from "./old"; a(); use(b);',
                   after='import {a,b} from "./x"; use(b);', expected=[self.LOSS])

    def test_file_wins_over_index(self):
        for suffix in (".ts", ".tsx", ".mts", ".cts", ".js", ".jsx"):
            with self.subTest(suffix=suffix):
                self.split(destination="web/src/x/index.ts", unchanged={"web/src/x" + suffix: "export const a = 0;"},
                           expected=[self.LOSS])
        self.split(destination="web/src/x/index.ts", unchanged={"web/src/x.d.ts": "export declare const a: number;"})

    def test_explicit_extensions_and_index_resolution(self):
        self.split(after='import {a} from "./x.js"; a();')
        self.split(destination="web/src/x.mts", after='import {a} from "./x.mjs"; a();')
        self.split(destination="web/src/x/index.ts", after='import {a} from "./x/index"; a();',
                   unchanged={self.NEW: "export const a = 1;"})

    def test_declarations_are_neither_callers_nor_targets(self):
        self.split(caller="web/src/view.d.ts", expected=[self.LOSS])
        self.split(destination="web/src/x.d.ts", after='import {a} from "./x.d.ts"; a();', expected=[self.LOSS])

    def test_type_positions_unused_imports_and_shadowing(self):
        for link in ('import type {a} from "./x";', 'import {type a} from "./x";', 'export type {a} from "./x";',
                     'import {a} from "./x"; type T = typeof a;', 'import {a} from "./x"; let v: a;',
                     'import {a} from "./x"; export {type a};', 'import {a} from "./x";',
                     'import {a} from "./x"; function f(a) { a(); }', 'import {a} from "./x"; obj.a();'):
            with self.subTest(link=link):
                self.split(link=link, after="", expected=[self.LOSS])
                self.split(after=link, expected=[self.LOSS])

    def test_semicolon_free_dynamic_import_cannot_hide_extra_code(self):
        self.split(moved='import("./other")\nrunNewCode()\nimport {v} from "./values"\n' + self.MOVED,
                   expected=[self.LOSS])

    def test_local_type_export_is_not_a_value(self):
        self.split("class a { static run() { return actions.filter(Boolean); } } export {type a};",
                   expected=[self.LOSS])

    def test_export_in_a_string_is_not_a_definition(self):
        self.split(self.MOVED.removeprefix("export ") + 'const text = "export const a = 1";', expected=[self.LOSS])

    def test_default_function_imports(self):
        for form in ("x", "{default as x}"):
            with self.subTest(form=form):
                self.split(self.MOVED.replace("function", "default function"),
                           before=f'import {form} from "./old"; x();', after=f'import {form} from "./x"; x();')

    def test_default_forwarded_by_original_module(self):
        code = self.MOVED.replace("function", "default function")
        self.split(code, before="", after="", link='export {default} from "./x";')
        self.split(code, before="", after="", link='export * from "./x";', expected=[self.LOSS])

    def test_named_becomes_default(self):
        self.split(moved=self.MOVED.replace("function", "default function"), after='import run from "./x"; run();')

    def test_namespace_requires_the_right_member(self):
        self.split(before='import * as ns from "./old"; ns.a();')
        self.split(after='import * as ns from "./x"; ns["a"]();')
        self.split(after='import * as ns from "./x"; const {a} = ns; a();')
        for use in ("", "ns.b();", "type T = typeof ns.a;"):
            with self.subTest(use=use):
                self.split(after='import * as ns from "./x"; ' + use, expected=[self.LOSS])
                self.split(before='import * as ns from "./old"; ' + use, expected=[self.LOSS])

    def test_barrel_adds_star(self):
        self.split(before='export * from "./old";', after='export * from "./old"; export * from "./x";')
        self.split(after="", link='export * from "./x";')
        self.split(after="", link='export const a = 1; export * from "./x";', expected=[self.LOSS])

    def test_dynamic_import_uses_the_export(self):
        for use in ('(await import("./x")).a();', 'const ns = await import("./x"); ns.a();',
                    'const {a: run} = await import("./x"); run();', 'import("./x").then(m => m.a());'):
            with self.subTest(use=use):
                self.split(after=use)
        for use in ('import("./x");', 'import("./x").then(m => m.b());', 'const {a} = await import("./x");'):
            with self.subTest(use=use):
                self.split(after=use, expected=[self.LOSS])

    def test_jsx_uses_the_imported_binding(self):
        self.split(caller="web/src/view.tsx", before='import {a as A} from "./old"; <A/>;',
                   after='import {a as A} from "./x"; <A/>;')

    def test_destructured_export(self):
        self.split("export const {a} = {a: () => actions.filter(Boolean)};")
        self.split("export const {[key]: a} = {a: () => actions.filter(Boolean)};", expected=[self.LOSS])
        pair = "export const {a,b} = {a: () => actions.filter(Boolean), b: () => []};"
        self.split(pair)
        self.split(pair, after='import {b} from "./x"; b();', expected=[self.LOSS])

    def test_identical_destructured_filters_follow_their_own_callers(self):
        pair = "export const {a, b} = {a: () => actions.filter(Boolean), b: () => actions.filter(Boolean)};"
        before = 'import {b} from "./old"; b();'
        after = 'import {b} from "./x"; b();'
        self.split(pair, before=before, after=after, expected=[self.LOSS])
        self.split(pair, before=before, after=after, link='export {a} from "./x";')
        self.split(pair, changes={"web/src/second.ts": (before, after)})
        self.split(pair, changes={"web/src/second.ts": (before, "")}, expected=[self.LOSS])
        self.split(pair, after=self.AFTER + ' import {a as other} from "./y"; other();',
                   changes={"web/src/y.ts": (None, pair)}, expected=[self.LOSS])

    def test_array_filter_follows_its_element(self):
        cases = (
            ("export const [a, b] = [() => actions.filter(Boolean), () => []];", "b"),
            ("export const [{a, c}, b] = [{a: () => actions.filter(Boolean), c: () => []}, () => []];", "bc"),
            ("export const [[a, c], b] = [[() => actions.filter(Boolean), () => []], () => []];", "bc"),
            ("export const [a = () => actions.filter(Boolean), b] = pair;", "b"),
        )
        for code, siblings in cases:
            with self.subTest(code=code, caller="a"):
                self.split(code)
            for name in siblings:
                with self.subTest(code=code, caller=name):
                    self.split(code, before=f'import {{{name}}} from "./old"; {name}();',
                               after=f'import {{{name}}} from "./x"; {name}();', expected=[self.LOSS])

    def test_identical_array_filters_follow_their_own_callers(self):
        pair = "export const [a, b] = [() => actions.filter(Boolean), () => actions.filter(Boolean)];"
        before = 'import {b} from "./old"; b();'
        after = 'import {b} from "./x"; b();'
        self.split(pair, changes={"web/src/second.ts": (before, after)})
        for prior, current in ((self.BEFORE, self.AFTER), (before, after)):
            with self.subTest(caller=prior):
                self.split(pair, before=prior, after=current, expected=[self.LOSS])

    def test_array_filter_requires_a_known_element(self):
        for code in ("export const [a] = [() => [], () => actions.filter(Boolean)];",
                     "export const [b, a] = [...items, () => actions.filter(Boolean)];",
                     "export const [a] = [...[() => actions.filter(Boolean)]];",
                     "export const [a, b] = makePair(() => actions.filter(Boolean), () => []);"):
            with self.subTest(code=code):
                self.split(code, expected=[self.LOSS])
        self.split("export const [, b] = [() => actions.filter(Boolean), () => []];",
                   before='import {b} from "./old"; b();', after='import {b} from "./x"; b();', expected=[self.LOSS])
        self.split("export const [...a] = [() => actions.filter(Boolean)];",
                   before='import {a} from "./old"; a[0]();', after='import {a} from "./x"; a[0]();',
                   expected=[self.LOSS])

    def test_array_element_calling_a_private_helper(self):
        helper = "const visible = () => actions.filter(Boolean);\n"
        for pair in ("export const [a, b] = [() => visible(), () => []];",
                     "export const [a = () => visible(), b] = pair;"):
            with self.subTest(pair=pair):
                self.split(helper + pair)
                self.split(helper + pair, before='import {b} from "./old"; b();',
                           after='import {b} from "./x"; b();', expected=[self.LOSS])

    def test_deleted_source_requires_an_existing_caller_to_migrate(self):
        self.split(retained=None)
        self.split(retained=None, after="", expected=[self.LOSS])
        self.split(retained=None, before=None, expected=[self.LOSS])
        self.split(retained=None, moved=self.MOVED + "run();", expected=[self.LOSS])

    def test_deleted_source_split_between_two_new_modules(self):
        other = self.MOVED.replace("a()", "b()")
        self.split(self.MOVED + other, retained=None, moved=self.MOVED,
                   before='import {a, b} from "./old"; a(); b();',
                   after='import {a} from "./x"; import {b} from "./y"; a(); b();',
                   changes={"web/src/y.ts": (None, other)})

    def test_abstract_class(self):
        self.split("export abstract class a { static run() { return actions.filter(Boolean); } }",
                   before=self.BEFORE.replace("a()", "a.run()"), after=self.AFTER.replace("a()", "a.run()"))

    def test_enum(self):
        self.split("export enum a { Count = actions.filter(Boolean).length }",
                   before=self.BEFORE.replace("a()", "use(a.Count)"), after=self.AFTER.replace("a()", "use(a.Count)"))

    def test_caller_can_lose_its_own_filter(self):
        self.split(before=self.BEFORE + " actions.filter(Boolean);",
                   expected=[f"{self.CALLER}: lost action visibility filter actions.filter:Boolean"])

    def test_exported_name_and_untouched_reexport_chain(self):
        code = self.MOVED.removeprefix("export ") + "export {a as b};"
        before = 'import {b} from "./old"; b();'
        self.split(code, before=before, after='import {b} from "./x"; b();')
        self.split(code, before=before, expected=[self.LOSS])
        barrels = {"web/src/bar.ts": 'export {b as c} from "./other";',
                   "web/src/other.ts": 'export * from "./bar"; export * from "./x";'}
        self.split(code, before=before, after='import {c} from "./bar"; c();', unchanged=barrels)
        barrels["web/src/other.ts"] = 'export * from "./bar";'
        self.split(code, before=before, after='import {c} from "./bar"; c();', unchanged=barrels, expected=[self.LOSS])

    def test_export_references_private_filter_or_module_executes_it(self):
        self.split("const visible = () => actions.filter(Boolean);\nexport function a() { return visible(); }")
        self.split("run(actions.filter(Boolean));", after="", link='import "./x";')
        self.split(after="", link='import {a} from "./x"; a();')
        self.split(after="", link='import {a} from "./x"; export {a};')

    def test_filter_on_an_array_literal_is_discovered_without_other_signals(self):
        self.assertTrue(guard.signals(self.NEW, b'export const a = () => [pick("action")].filter(Boolean);'))

    def test_moved_filter_preserves_import_bindings(self):
        named = self.ITEMS
        default = 'import actions from "./items";\n'
        for prior, current in ((named, 'import {actions} from "./other";\n'),
                               (named, 'import {other as actions} from "./items";\n'),
                               (default, named), (named, default), ("", named), (named, "")):
            with self.subTest(prior=prior, current=current):
                self.split(prior + self.MOVED, moved=current + self.MOVED, unchanged=self.MODULES,
                           expected=[self.LOSS])

    def test_moved_filter_preserves_namespace_target(self):
        code = 'import * as items from "./items";\n' + self.MOVED.replace("actions", "items.actions")
        self.split(code, unchanged=self.MODULES)
        self.split(code, moved=code.replace("./items", "./other"), unchanged=self.MODULES,
                   expected=[self.LOSS.replace("actions.filter", "items.actions.filter")])

    def test_moved_filter_resolves_relative_imports_from_its_directory(self):
        code = self.ITEMS + self.MOVED
        after = 'import {a} from "./sub/x"; a();'
        self.split(code, moved=code.replace("./items", "../items"), destination="web/src/sub/x.ts",
                   after=after, unchanged=self.MODULES)
        self.split(code, destination="web/src/sub/x.ts", after=after, unchanged=self.MODULES, expected=[self.LOSS])

    def test_moved_filter_follows_barrel_exports(self):
        code = self.ITEMS + self.MOVED
        moved = 'import {actions} from "./barrel";\n' + self.MOVED
        for forward in ('export {actions} from "./items";', 'export * from "./items";'):
            with self.subTest(forward=forward):
                self.split(code, moved=moved, unchanged={**self.MODULES, "web/src/barrel.ts": forward})
                self.split(moved, unchanged=self.MODULES, expected=[self.LOSS],
                           changes={"web/src/barrel.ts": (forward, forward.replace("./items", "./other"))})

    def test_ambiguous_barrel_cannot_replace_all_filter_sources(self):
        modules = {f"web/src/{name}.ts": f"export const actions = ['{name}'];" for name in "abcd"}
        before = 'export * from "./a"; export * from "./b";'
        after = 'export * from "./c"; export * from "./d";'
        self.split('import {actions} from "./barrel";\n' + self.MOVED, unchanged=modules,
                   changes={"web/src/barrel.ts": (before, after)}, expected=[self.LOSS])

    def test_moved_reexport_preserves_its_module_target(self):
        code = 'export {actions} from "./items";\n' + self.MOVED
        self.split(code, unchanged=self.MODULES)
        self.split(code, destination="web/src/sub/x.ts", after='import {a} from "./sub/x"; a();',
                   unchanged=self.MODULES, expected=[self.LOSS])

    def test_retained_helper_preserves_body_and_dependencies(self):
        dependency = 'import {allow} from "./rules";\n'
        helper = "const visible = item => allow(item);\n"
        body = self.MOVED.replace("Boolean", "visible")
        code = dependency + helper + body
        retained = self.KEPT + dependency + "export " + helper
        moved = 'import {visible} from "./old";\n' + body
        modules = {"web/src/rules.ts": "export const allow = Boolean;",
                   "web/src/other.ts": "export const allow = () => true; export const visible = allow;"}
        self.split(code, moved=moved, retained=retained, unchanged=modules)
        loss = self.LOSS.replace("Boolean", "visible")
        barrel = 'export * from "./old"; export * from "./other";'
        self.split(code, moved=moved.replace("./old", "./barrel"), retained=retained,
                   unchanged={**modules, "web/src/barrel.ts": barrel}, expected=[loss])
        for source, target in ((retained.replace("=> allow", "=> !allow"), moved),
                               (retained.replace("./rules", "./other"), moved),
                               (retained, moved.replace("./old", "./other"))):
            with self.subTest(source=source, target=target):
                self.split(code, moved=target, retained=source, unchanged=modules, expected=[loss])

    def test_moved_filter_preserves_dynamic_import_target(self):
        code = ('export async function a() { const actions = (await import("./items")).actions; '
                'return actions.filter(Boolean); }')
        self.split(code, unchanged=self.MODULES)
        self.split(code, destination="web/src/sub/x.ts", after='import {a} from "./sub/x"; a();',
                   unchanged=self.MODULES, expected=[self.LOSS])

    def test_only_removed_code_in_new_files_with_existing_production_callers(self):
        code = self.ITEMS + self.MOVED
        self.split(code, moved="// moved\n" + code, unchanged=self.MODULES)
        self.split(moved=self.MOVED + "run();", expected=[self.LOSS])
        self.split(moved=self.MOVED.replace("return actions", "return other.actions"), expected=[self.LOSS])
        self.split(moved=self.MOVED.replace(".filter(Boolean)", ""), expected=[self.LOSS])
        self.split(unchanged={self.NEW: "export {};"}, expected=[self.LOSS])
        self.split(retained=self.KEPT + self.MOVED, code=self.MOVED + self.MOVED.replace("a()", "b()"),
                   moved=self.MOVED, expected=[self.LOSS])
        self.split(caller="web/src/view.test.ts", expected=[self.LOSS])
        self.split(before=None, expected=[self.LOSS])
        self.split(after="", expected=[self.LOSS])
        self.split(self.MOVED + self.MOVED.replace("a()", "b()"), moved=self.MOVED, expected=[self.LOSS])

    # #32943: verbatim lib splits (inbox delta/badge, session arrange, path/diff helpers)
    # are moves, not new entries or lost filters. The same code copied instead of moved, or
    # a filter predicate changed/dropped during the move, must still be rejected.
    INBOX_HELPERS = {
        "web/src/inbox-helpers.ts": (
            "export const isDone = (it) => Boolean(it.done);\n"
            "export const statusOf = (it) => it.status;\n"),
    }
    INBOX_CODE = '''import { isDone, statusOf } from "./inbox-helpers";
export function badgeCount(items) {
  return items.filter((it) => !isDone(it) && !it.read && statusOf(it) === "action").length;
}
export function applyInboxDelta(out, fresh) {
  out.push(...fresh.values());
  return out;
}
'''
    INBOX_BEFORE = 'import {badgeCount, applyInboxDelta} from "./old"; badgeCount([]); applyInboxDelta([], []);'
    INBOX_AFTER = 'import {badgeCount, applyInboxDelta} from "./x"; badgeCount([]); applyInboxDelta([], []);'

    def test_inbox_delta_and_badge_filter_move_verbatim(self):
        self.split(self.INBOX_CODE, before=self.INBOX_BEFORE, after=self.INBOX_AFTER,
                   unchanged=self.INBOX_HELPERS)

    def test_inbox_copy_instead_of_move_still_reports_new_entries(self):
        with self.assertRaises(AssertionError) as context:
            self.split(self.INBOX_CODE, before=self.INBOX_BEFORE, after=self.INBOX_AFTER,
                        unchanged=self.INBOX_HELPERS, retained=self.INBOX_CODE)
        self.assertIn("item out fresh.values", str(context.exception))

    def test_inbox_move_that_changes_filter_predicate_is_a_lost_filter(self):
        altered = self.INBOX_CODE.replace("&& !it.read", "")
        with self.assertRaises(AssertionError) as context:
            self.split(self.INBOX_CODE, moved=altered, before=self.INBOX_BEFORE,
                       after=self.INBOX_AFTER, unchanged=self.INBOX_HELPERS)
        self.assertIn("lost action visibility filter", str(context.exception))

    def test_inbox_move_that_drops_the_filter_is_a_lost_filter(self):
        dropped = self.INBOX_CODE.replace(
            'return items.filter((it) => !isDone(it) && !it.read && statusOf(it) === "action").length;',
            "return items.length;")
        with self.assertRaises(AssertionError) as context:
            self.split(self.INBOX_CODE, moved=dropped, before=self.INBOX_BEFORE,
                        after=self.INBOX_AFTER, unchanged=self.INBOX_HELPERS)
        self.assertIn("lost action visibility filter", str(context.exception))

    AGENTS_CODE = '''export function arrangeSessions(list, prefs, q = "", now = Date.now()) {
  const out = [];
  for (const session of list) {
    if (session.count) out.push(...session.groups);
  }
  return out;
}
'''

    def test_agents_arrange_sessions_move_is_neutral(self):
        self.split(
            self.AGENTS_CODE,
            before='import {arrangeSessions} from "./old"; arrangeSessions([]);',
            after='import {arrangeSessions} from "./x"; arrangeSessions([]);')

    FILES_CODE = '''export function normalizePath(p: string): string {
  return p.replace(/\\\\/g, "/");
}
export function parseDiff(diff: string) {
  const lines = [];
  for (const line of diff.split("\\n")) lines.push(line);
  return lines;
}
'''

    def test_files_normalize_path_and_parse_diff_move_is_neutral(self):
        self.split(
            self.FILES_CODE,
            before='import {normalizePath, parseDiff} from "./old"; normalizePath("a"); parseDiff("");',
            after='import {normalizePath, parseDiff} from "./x"; normalizePath("a"); parseDiff("");')


class PathCanonTests(unittest.TestCase):
    """Cross-directory moves must compare equal after one unified normalization choke point."""

    SIDEBAR_OLD = "web/src/views/Sidebar.tsx"
    SIDEBAR_NEW = "web/src/views/shell/navigation/Sidebar.tsx"
    HOST_OLD = "web/src/views/FooHost.tsx"
    HOST_NEW = "web/src/views/shell/FooHost.tsx"
    LAZY = "web/src/LazyOverlay.tsx"

    def canon(self, renames, *known):
        paths = set(known)
        for old, new in renames.items():
            paths.update((old, new))
        return guard.PathCanon(renames, paths)

    def test_target_specifier_is_resolved_and_mapped_through_the_move_table(self):
        canon = self.canon({self.SIDEBAR_OLD: self.SIDEBAR_NEW})
        before = canon.canon_target("web/src/App.tsx", "./views/Sidebar#Sidebar")
        after = canon.canon_target("web/src/App.tsx", "./views/shell/navigation/Sidebar#Sidebar")
        self.assertEqual(before, after)
        self.assertEqual(before, "web/src/views/shell/navigation/Sidebar#Sidebar")

    def test_depth_change_of_a_moved_declarer_resolves_to_the_same_module(self):
        canon = self.canon({self.HOST_OLD: self.HOST_NEW}, self.LAZY)
        before = canon.canon_target(self.HOST_OLD, "../LazyOverlay#LazyOverlay")
        after = canon.canon_target(self.HOST_NEW, "../../LazyOverlay#LazyOverlay")
        self.assertEqual(before, after)
        self.assertEqual(before, "web/src/LazyOverlay#LazyOverlay")

    def test_chain_renames_follow_to_the_final_destination(self):
        canon = self.canon({
            "web/src/views/A.tsx": "web/src/views/shell/A.tsx",
            "web/src/views/shell/A.tsx": "web/src/views/shell/navigation/A.tsx",
        })
        self.assertEqual(canon.canon_path("web/src/views/A.tsx"),
                         "web/src/views/shell/navigation/A.tsx")
        self.assertEqual(canon.canon_path("web/src/views/shell/A.tsx"),
                         "web/src/views/shell/navigation/A.tsx")

    def test_surface_owner_path_and_identity_are_canonicalized(self):
        canon = self.canon({self.HOST_OLD: self.HOST_NEW})
        entry = guard.Entry(
            surface=f"Core UI in {self.HOST_OLD}", identity="FooToggle", guarded=False,
            path=self.HOST_OLD, line=12, target="../LazyOverlay#LazyOverlay")
        canonical = canon.entry(entry)
        self.assertEqual(canonical.path, self.HOST_NEW)
        self.assertIn(self.HOST_NEW, canonical.surface)
        self.assertNotIn(self.HOST_OLD, canonical.surface)
        self.assertEqual(canonical.target, "web/src/LazyOverlay#LazyOverlay")

    def test_filter_text_rewrites_import_and_typeof_import_specifiers(self):
        canon = self.canon({self.SIDEBAR_OLD: self.SIDEBAR_NEW})
        cases = (
            ('lazy(() => import("./views/Sidebar"))',
             'lazy(() => import("web/src/views/shell/navigation/Sidebar"))'),
            ('typeof import("./views/Sidebar")',
             'typeof import("web/src/views/shell/navigation/Sidebar")'),
        )
        for text, expected in cases:
            with self.subTest(text=text):
                self.assertEqual(canon.canon_text("web/src/App.tsx", text), expected)

    def test_filter_counter_keys_match_across_a_move(self):
        canon = self.canon({self.HOST_OLD: self.HOST_NEW}, self.LAZY)
        before = Counter({(self.HOST_OLD, 'root loader import("../LazyOverlay")'): 1})
        after = Counter({(self.HOST_NEW, 'root loader import("../../LazyOverlay")'): 1})
        old_keys, new_keys = canon.filters(before), canon.filters(after)
        self.assertEqual(old_keys, new_keys)
        self.assertFalse(old_keys - new_keys)

    def test_pure_move_entries_compare_equal_in_violations(self):
        canon = self.canon({self.HOST_OLD: self.HOST_NEW}, self.LAZY)
        before = [guard.Entry(
            surface=f"Core UI in {self.HOST_OLD}", identity="FooToggle", guarded=False,
            path=self.HOST_OLD, line=10, target="../LazyOverlay#LazyOverlay")]
        after = [guard.Entry(
            surface=f"Core UI in {self.HOST_NEW}", identity="FooToggle", guarded=False,
            path=self.HOST_NEW, line=10, target="../../LazyOverlay#LazyOverlay")]
        self.assertEqual(guard.violations(before, after, canon=canon), [])

    def test_new_control_smuggled_into_a_move_is_still_reported(self):
        canon = self.canon({self.HOST_OLD: self.HOST_NEW}, self.LAZY)
        before = [guard.Entry(
            surface=f"Core UI in {self.HOST_OLD}", identity="FooToggle", guarded=False,
            path=self.HOST_OLD, line=10, target="../LazyOverlay#LazyOverlay")]
        after = before + [guard.Entry(
            surface=f"Core UI in {self.HOST_NEW}", identity="SecretButton", guarded=False,
            path=self.HOST_NEW, line=40)]
        failures = guard.violations(before, after, canon=canon)
        self.assertEqual(len(failures), 1)
        self.assertIn("SecretButton", failures[0])
        self.assertIn("new permanent", failures[0])

    def test_removed_control_during_a_move_is_reported_as_migration_loss(self):
        canon = self.canon({self.HOST_OLD: self.HOST_NEW}, self.LAZY)
        old_control = guard.Entry(
            surface=f"Core UI in {self.HOST_OLD}", identity="FooToggle", guarded=False,
            path=self.HOST_OLD, line=10, target="../LazyOverlay#LazyOverlay")
        before = [old_control, guard.Entry(
            surface=f"Core UI in {self.HOST_OLD}", identity="BarButton", guarded=False,
            path=self.HOST_OLD, line=11)]
        after = [old_control]
        failures = guard.violations(before, after, canon=canon)
        self.assertTrue(any("migration loses BarButton" in line for line in failures), failures)

    def test_without_a_canon_the_legacy_behavior_is_unchanged(self):
        entry = guard.Entry("toolbar", "Foo", False, HOST, 3)
        self.assertFalse(guard.violations([entry], [entry]))
        self.assertEqual(len(guard.violations([entry], [entry, entry])), 1)

    def test_same_module_equates_either_spelling_of_a_move(self):
        old, new = "web/src/views/chat/ChatView.tsx", "web/src/views/shell/chat/ChatView.tsx"
        canon = self.canon({old: new}, old, new)
        self.assertTrue(canon.same_module(old, new))
        self.assertTrue(canon.same_module(new, old))
        self.assertTrue(canon.same_module(old, old))
        self.assertTrue(canon.same_module(new, new))

    def test_same_module_follows_rename_chains(self):
        canon = self.canon({
            "web/src/views/A.tsx": "web/src/views/shell/A.tsx",
            "web/src/views/shell/A.tsx": "web/src/views/shell/navigation/A.tsx",
        })
        self.assertTrue(canon.same_module("web/src/views/A.tsx",
                                         "web/src/views/shell/navigation/A.tsx"))

    def test_same_module_rejects_an_unrelated_same_stem_file(self):
        # The precise rename-key comparison must not collapse two same-named files in different
        # directories that are not endpoints of one move (unlike the stem fallback in canon_path).
        canon = self.canon({"web/src/views/chat/ChatView.tsx":
                            "web/src/views/shell/chat/ChatView.tsx"})
        self.assertFalse(canon.same_module("web/src/views/other/ChatView.tsx",
                                           "web/src/views/shell/chat/ChatView.tsx"))
        self.assertFalse(canon.same_module("web/src/views/chat/ChatView.tsx",
                                           "web/src/views/chat/ReadOnlyChatView.tsx"))
        self.assertFalse(canon.same_module("", "web/src/views/shell/chat/ChatView.tsx"))

    def test_seam_host_matches_is_exact_without_a_canon(self):
        host = "web/src/views/chat/ChatView.tsx"
        self.assertTrue(guard.seam_host_matches(host, host))
        self.assertFalse(guard.seam_host_matches(
            "web/src/views/shell/chat/ChatView.tsx", host))
        self.assertFalse(guard.seam_host_matches(None, host))
        self.assertFalse(guard.seam_host_matches(host, None))

    def test_seam_host_matches_uses_the_move_table(self):
        old, new = "web/src/views/chat/ChatView.tsx", "web/src/views/shell/chat/ChatView.tsx"
        canon = self.canon({old: new}, old, new)
        self.assertTrue(guard.seam_host_matches(new, old, canon))
        self.assertTrue(guard.seam_host_matches(old, new, canon))
        # A different module must still not match, so the seam gate stays fail-closed.
        self.assertFalse(guard.seam_host_matches("web/src/views/chat/Composer.tsx", old, canon))


@unittest.skipUnless(TYPESCRIPT.is_file(), "requires npm ci in web (the scripts-only lane has no Web install)")
class WebHostTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # The shared parser serves the entire suite, including time spent in Git fixtures.
        cls.parse = staticmethod(cls.enterClassContext(guard.parser(timeout_seconds=600)))

    def check(self, before, after, *expected):
        candidate = {**before, **after}

        def reader(tree):
            # A snapshot reader must resolve arbitrary imported seam modules from the reviewed tree. The synthetic
            # fixture map wins; any path it omits is read from this checkout so seam chains resolve (the dedicated
            # temp-dir test proves the parser itself needs no disk tree).
            def read(paths):
                sources = dict(tree)
                for path in paths:
                    if path in sources:
                        continue
                    on_disk = ROOT / path
                    if on_disk.is_file():
                        sources[path] = on_disk.read_text(encoding="utf-8")
                return sources

            return read

        failures = guard.violations(guard.snapshot(reader(before), self.parse, after),
                                    guard.snapshot(reader(candidate), self.parse, after))
        self.assertEqual(len(failures), len(expected), failures)
        for name in expected:
            self.assertIn(name, "\n".join(failures))

    def test_unregistered_core_surfaces_and_action_changes(self):
        path = SHELL_CHAT + "Composer.tsx"
        for before, after in [
            ("", (ROOT / (CHAT + "FollowUpModeToggle.tsx")).read_text(encoding="utf-8")),
            ("", "const view = <FeatureToggle />"),
            ("", "const view = <a href='/new' />"),
            ("", "const view = <SyncBadge />"),
            ("", "const view = <MenuItem onSelect={extra} />"),
            ("", "const view = <input type='checkbox' onChange={setMode} />"),
            ("", "const actions = [{id:'open', run}]"),
            ("", "if (ready) rows.push({key:'inspect', onSelect: open})"),
            ("", "const tools = [Launch, Export]"),
            ("", "const tools = [makeAction('new')]"),
            ("", "const filters = ['all', 'unread']"),
            ("", "const view = <select><option value='assigned'>Mine</option></select>"),
            ("const v = compact && <Button onClick={run} />", "const v = (compact || wide) && <Button onClick={run} />"),
            ("const v = <Menu items={visible} />", "const v = <Menu items={raw} />"),
            ("const actions = [{id:'x', hosts:['web']}]", "const actions = [{id:'x', hosts:['web','watchos']}]"),
            ("const v = <Button id='x' onClick={run} />", "const v = <Button id='x' onClick={launch} />"),
            ("const v = <Button slot='more' />", "const v = <Button slot='toolbar' />"),
            ("const v = <Menu items={actions.filter(visible)} />", "const v = <Menu items={actions} />"),
            ("return ordered", "return ordered.concat(extra)"),
            ("return ordered", "return [...ordered, ...extra]"),
            ("const actions = [{id: 'mode', visible: compact}]", "const actions = [{id: 'mode', visible: true}]"),
        ]:
            with self.subTest(after=after[:90]):
                self.assertTrue(self.page_diff({path: before}, {path: after}))

    def page_diff(self, before, after):
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        old, filters = guard.page_entries(before, self.parse, owners, catalog)
        new, kept = guard.page_entries(after, self.parse, owners, catalog)
        return guard.violations(old, new) or filters - kept

    def test_lazy_loader_filter_survives_a_specifier_move_but_not_deletion(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        app = "web/src/App.tsx"
        before = (
            'import React from "react";\n'
            "const SidebarPeek = React.lazy(() => import(\"./views/SidebarPeek\"));\n"
            "function Shell() { return <SidebarPeek />; }\n"
        )
        after = before.replace("./views/SidebarPeek", "./views/shell/overlays/SidebarPeek")
        old_entries, old_filters = guard.page_entries({app: before}, self.parse, owners, catalog)
        new_entries, new_filters = guard.page_entries({app: after}, self.parse, owners, catalog)
        renames = {"web/src/views/SidebarPeek.tsx":
                   "web/src/views/shell/overlays/SidebarPeek.tsx"}
        canon = guard.PathCanon(renames, set(renames) | {
            "web/src/views/SidebarPeek.tsx",
            "web/src/views/shell/overlays/SidebarPeek.tsx", app})
        # A pure specifier rewrite normalizes both the entries and the embedded filter text.
        self.assertEqual(guard.violations(old_entries, new_entries, canon=canon), [])
        self.assertEqual(canon.filters(old_filters), canon.filters(new_filters))
        deleted = before.replace(
            'const SidebarPeek = React.lazy(() => import("./views/SidebarPeek"));\n', "")
        _, deleted_filters = guard.page_entries({app: deleted}, self.parse, owners, catalog)
        self.assertTrue(canon.filters(old_filters) - canon.filters(deleted_filters))

    def test_module_descriptors_cannot_grant_themselves_a_shell_slot(self):
        voice = "web/src/modules/voice/module.ts"
        entry = 'const d = {chatSlots: ["chat.tail"], shellSlots: ["shell.live"]}'
        self.assertFalse(self.page_diff({}, {voice: entry}))
        for path, code in (
            (voice, entry.replace("chat.tail", "chat.unlisted")),
            (voice, entry.replace('"chat.tail"', '...extras')),
            (voice, entry.replace('"chat.tail"', '"chat.tail", "chat.tail"')),
            ("web/src/modules/mail/module.ts", entry),
            (voice, 'import { chatSlotFillers as read } from "../../core/module-host"; read("chat.tail")'),
            (voice, "registerModule(other)"),
            (voice, "createPortal(widget, document.body)"),
        ):
            with self.subTest(code=code):
                self.assertTrue(self.page_diff({}, {path: code}))

    def test_live_slot_ownership_survives_descriptor_syntax_changes(self):
        voice = "web/src/modules/voice/module.ts"
        mail = "web/src/modules/mail/module.ts"
        declared = {voice: 'const d = {shellSlots: ["shell.live"]}'}
        for source in (
            'const shellSlots = ["shell.live"] as const; const d = {shellSlots}',
            'const d = {["shellSlots"]: ["shell.live"] as const}',
        ):
            with self.subTest(source=source):
                self.assertFalse(self.page_diff(declared, {voice: source}))
                self.assertTrue(self.page_diff({}, {mail: source}))
                self.assertTrue(self.page_diff(declared, {voice: source.replace("shell.live", "shell.extra")}))

    def test_module_hosts_keep_the_placement_and_loaded_live_paths(self):
        for file, old, new in (
            ("SettingsRows.tsx", "useModuleSlot(place, moduleSlots[place], settingsRowFillers)", "settingsRowFillers(place)"),
            ("TasksSlots.tsx", "useModuleSlot(slot, moduleSlots[slot], tasksSlotFillers)", "tasksSlotFillers(slot)"),
            ("ChatSlots.tsx", "<Part {...props} />", "<><Part {...props} /><BareWidget /></>"),
            ("NewAgentSlots.tsx", "moduleSlots[slot]", "other"),
            ("module-contributions.ts", "!entry ||", "true ||"),
            ("module-host.ts", "return [...registry.values()]\n    .filter((d) => d.shellSlots", "return enabledModules()\n    .filter((d) => d.shellSlots"),
            ("ShellSlots.tsx", "shellSlotFillers(", "enabled && shellSlotFillers("),
        ):
            path = "web/src/core/" + file
            source = (ROOT / path).read_text(encoding="utf-8")
            with self.subTest(file=file):
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new)}))
        path = "web/src/core/ShellSlots.tsx"
        control = 'function ShellLive() {return <Part place={place} title="End" />}'
        self.assertFalse(self.page_diff({path: control}, {path: control.replace('title="End"', 'className="wide" title="Stop"')}))

    def test_root_overlays_count_passive_siblings_and_keep_open_conditions(self):
        path = "web/src/App.tsx"
        shell = "function Shell() { return <div>%s</div> }"
        panel = "<SidePanelHost />"
        registered = {path: shell % panel}
        self.assertFalse(self.page_diff({path: shell % ""}, registered))
        for sibling in ("<Unlisted />", "{open && <Unlisted />}", panel, '<aside role="dialog" />',
                        "{createPortal(<Extra />, document.body)}", "{React.createElement(Extra)}"):
            with self.subTest(sibling=sibling):
                self.assertIn("root-overlays", str(self.page_diff(registered, {path: shell % (panel + sibling)})))
        gated = {path: shell % "{open && <Palette />}"}
        self.assertTrue(self.page_diff(gated, {path: shell % "<Palette />"}))
        self.assertFalse(self.page_diff(gated, {path: shell % '{open && <Palette title="Search" className="wide" />}'}))

    def test_root_loaders_and_live_strip_cannot_be_lost(self):
        for path, old, new in (
            ("App.tsx", 'narrow && <ShellLive place="top" />', "false"),
            ("App.tsx", "{ idle: true }", "{ idle: false }"),
            ("views/shell/overlays/side-panel-chunks.ts", 'import("./SidePanel")', 'import("./OtherPanel")'),
            ("views/UsageBars.tsx", "lazyDialog<", "eagerDialog<"),
            ("views/assistant/Tasks.tsx", "activeTray && (", "true && ("),
        ):
            path = "web/src/" + path
            source = (ROOT / path).read_text(encoding="utf-8")
            with self.subTest(path=path, old=old):
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new)}))

    def test_page_cannot_register_or_borrow_a_global_mount(self):
        page = "web/src/pages/mail/Report.tsx"
        for code in (
            'import type { RootOverlay } from "../../views/shell/root-overlays";',
            'export * from "/src/views/./shell/root-overlays.ts";',
            'const load = () => import("../../views/shell/root-overlays");',
            'import { registerContextCommands as add } from "../../lib/palette"; add(commands);',
            'import { IncomingCallHost as Call } from "../../views/shell/overlays/IncomingCallHost"; const view = <Call />;',
            'const entry = { role: "root-overlay", region: "core/shell.side-panel" };',
            'ReactDOM.createPortal(<Reminder />, document.body)',
            'createRoot(document.body).render(<Reminder />)',
        ):
            with self.subTest(code=code):
                self.assertIn("root-overlays", str(self.page_diff({}, {page: code})))
        self.assertFalse(self.page_diff({}, {page: 'const local = <Dialog title="Mail" />; openPalette("jump");'}))

    def test_composer_requires_the_live_projection_and_preserves_control_paths(self):
        for file, old, new in (
            ("composer-layout/resolve.ts", "shellPlacements(snapshot, factor)", "[]"),
            ("Composer.tsx", "composerPlacements.trailingActions.has(offeredAction.placementId)", "true"),
            ("Composer.tsx", "const toolbar = composerPlacements.inComposer", "const toolbar = allTools"),
            ("Composer.tsx", "const showStop = working", "const showStop = optional && working"),
            ("Composer.tsx", "disabled={!canSend}", "disabled={!canSend || hidden}"),
            ("Composer.tsx", "onClick={() => void submit()}", "onClick={() => {}}"),
            ("Composer.tsx", "showStop && <StopButton", "optional && showStop && <StopButton"),
            ("ChatView.tsx", "!chromePlacements.showRunningStatusBar || Boolean(wait)", "Boolean(wait)"),
            ("ChatView.tsx", "{running && <div", "{showTools && running && <div"),
            ("ChatView.tsx", "onSend={send}", "onSend={hidden ? undefined : send}"),
            ("ChatView.tsx", "!showDecision && pendingCards", "showTools && !showDecision && pendingCards"),
            ("ChatView.tsx", "stoppedLine && !stoppedTakeover", "showTools && stoppedLine && !stoppedTakeover"),
            ("ChatView.tsx", "chromePlacements.showQueueStrip && session", "session"),
            ("AgentStatusLine.tsx", "wants(COMPOSER_STATUS_WORKSPACE)", "true"),
            ("RefinedAgentStatusLine.tsx", "wants(COMPOSER_STATUS_SOURCE)", "true"),
            ("RunningStatusBar.tsx", "working && onStop && (", "working && showTools && onStop && ("),
            ("StoppedAgentLine.tsx", "onClick={onTerminal}", "hidden={hidden} onClick={onTerminal}"),
            ("ReadOnlyAgentLine.tsx", "canResume && <Button", "optional && canResume && <Button"),
            ("ContextRestartNotice.tsx", "disabled={starting}", "disabled={hidden || starting}"),
        ):
            with self.subTest(file=file, old=old):
                path = chat_path(file)
                if not (ROOT / path).is_file():
                    # #40706 deletes StoppedAgentLine.tsx in the product change; its mutation
                    # case is retired together with the file (covered by the ledger e2e tests).
                    continue
                source = (ROOT / path).read_text(encoding="utf-8")
                if old not in source:
                    # #40706 deletes the retired stopped-line anchors with the surface; their
                    # replacement shapes are covered by
                    # test_stopped_resume_vocabulary_keeps_live_composer_controls below.
                    continue
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))

    def test_stopped_resume_vocabulary_keeps_live_composer_controls(self):
        # #40706 guard prep: a stopped resumable Agent renders the standard Composer and resumes on
        # send. The evolved parser treats the old stopped-line gates and the new canCompose /
        # takeover-controller spellings as the same tokens, but every live control stays pinned.
        chat = chat_path("ChatView.tsx")
        readonly = chat_path("ReadOnlyAgentLine.tsx")
        old_chat = header() + '''
export default function ChatView(session) {
  const canCompose = sessionCan(session, "send");
  const stoppedLine = composerSlot(session) === "stopped";
  const stoppedTakeover = Boolean(stoppedLine && takeover);
  const footerTakeover = readOnlyTakeover || stoppedTakeover;
  const composerDisabled = Boolean(offlineLine) || (!noRow && !hydrating && !sessionCan(session, "send"));
  const readOnlyContinue = !childChat && !footerTakeover && (!stoppedLine || terminalAvailable === false);
  return (
    <div>
      {foregroundWorking && canStopForeground ? <StopButton stopping={stopping} onStop={interrupt} /> : undefined}
      {(commandQueueHeld || docked) && !stoppedLine && canCompose && (
        <CommandWaitingNotice interactions={docked} onAnswer={answer} />
      )}
      {session && (footerTakeover || takeoverPending) && <CodexReadOnlyLine />}
      {readOnlyContinue && session ? <ReadOnlyAgentLine /> : stoppedLine && !stoppedTakeover ? (
        <StoppedAgentLine onTerminal={openTerminal} />
      ) : !readOnlyTakeover && !stoppedTakeover && (
        <CollapsibleComposer disabled={composerDisabled}>
          <Composer onSend={send} onStop={interrupt} disabled={composerDisabled} />
        </CollapsibleComposer>
      )}
    </div>
  );
}
'''
        new_chat = header() + '''
export default function ChatView(session) {
  const canDirectSend = sessionCan(session, "send");
  const resumeOnSend = canResumeOnSend(session);
  const canCompose = canDirectSend || resumeOnSend;
  const footerTakeover = readOnlyTakeover || Boolean(claudeTakeover && !resumeOnSend);
  const menuTakeoverOnly = Boolean(resumeOnSend && takeover);
  const hasTakeoverController = footerTakeover || menuTakeoverOnly;
  const composerDisabled = Boolean(offlineLine) || (!noRow && !hydrating && !canCompose);
  const readOnlyContinue = !childChat && !footerTakeover && !resumeOnSend;
  return (
    <div>
      {foregroundWorking && canStopForeground ? <StopButton stopping={stopping} onStop={interrupt} /> : undefined}
      {(commandQueueHeld || docked) && canDirectSend && (
        <CommandWaitingNotice interactions={docked} onAnswer={answer} />
      )}
      {session && (hasTakeoverController || takeoverPending) && <CodexReadOnlyLine />}
      {readOnlyContinue && session ? <ReadOnlyAgentLine /> : !readOnlyTakeover && (
        <CollapsibleComposer disabled={composerDisabled}>
          <Composer onSend={send} onStop={interrupt} disabled={composerDisabled} />
        </CollapsibleComposer>
      )}
    </div>
  );
}
'''
        old_readonly = '''
export default function ReadOnlyAgentLine({ session, onResumed }) {
  const canResume = machine?.online && terminalResume(session) === "available";
  const resuming = resume.phase === "resuming";
  const startNew = () => { openNewAgent({}); };
  return (
    <div>
      {canResume && <Button busy={resuming} onClick={() => void resumeAgent(mid, sid)}>Resume</Button>}
      <Button disabled={resuming} onClick={startNew}>Start new</Button>
    </div>
  );
}
'''
        new_readonly = '''
export default function ReadOnlyAgentLine({ session, onResumed }) {
  const startNew = () => { openNewAgent({}); };
  return (
    <div>
      <Button onClick={startNew}>Start new</Button>
    </div>
  );
}
'''
        # The refactor must not look like a gate/control change to the governance comparison.
        self.assertFalse(self.page_diff({chat: old_chat}, {chat: new_chat}))
        self.assertFalse(self.page_diff({readonly: old_readonly}, {readonly: new_readonly}))

        # The retired vocabulary emits no essential token, even while the Phase-1 source still has it.
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        with guard.parser(timeout_seconds=600) as parse:
            _, chat_filters = guard.page_entries({chat: old_chat}, parse, owners, catalog)
            _, readonly_filters = guard.page_entries({readonly: old_readonly}, parse, owners, catalog)
        chat_tokens = {value.split(":", 1)[0] for _, value in chat_filters}
        readonly_tokens = {value.split(":", 1)[0] for _, value in readonly_filters}
        self.assertNotIn("stoppedLine", chat_tokens)
        self.assertNotIn("StoppedAgentLine", chat_tokens)
        self.assertNotIn("canResume", readonly_tokens)
        self.assertNotIn("resumeAgent", readonly_tokens)

        # Live controls keep their handlers and gates in the new stopped-resume shape.
        mutations = (
            ("Composer onSend removed", chat, new_chat, "onSend={send}", "onSend={undefined}"),
            ("Composer onStop removed", chat, new_chat, "onStop={interrupt}", "onStop={undefined}"),
            ("StopButton onStop removed", chat, new_chat,
             "<StopButton stopping={stopping} onStop={interrupt} />",
             "<StopButton stopping={stopping} onStop={undefined} />"),
            ("CommandWaitingNotice removed", chat, new_chat,
             "{(commandQueueHeld || docked) && canDirectSend && (", "{false && ("),
            ("startNew onClick removed", readonly, new_readonly, "onClick={startNew}", ""),
        )
        for label, path, source, old, new in mutations:
            with self.subTest(label=label):
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))
        # A new unregistered conditional control is still rejected even inside the resumed Composer branch.
        injected = new_chat.replace(
            "</div>", "{extraGate && <BrandNewControl onClick={runExtra} />}\n    </div>", 1)
        self.assertTrue(self.page_diff({chat: new_chat}, {chat: injected}))

    def test_context_restart_notice_survives_prompt_cache_notice_retirement(self):
        # #41029: removing PromptCacheNotice promotes ContextRestartNotice out of the ternary else-branch
        # without changing ContextRestartNotice's own session?.context_restart_recommended && !archivedHere gate.
        chat = chat_path("ChatView.tsx")
        old_chat = header() + '''
function ActiveChatView() {
  return (
    <div hidden={Boolean(picker) || composerLockedByHistory}>
      {session && promptCache && promptCacheCold && !archivedHere && !session.archived && !session.is_subagent &&
        !session.read_only_reason && !compacting ? (
        <Suspense fallback={null}>
          <PromptCacheNotice session={session} cache={promptCache} />
        </Suspense>
      ) : session?.context_restart_recommended && !archivedHere && (
        <Suspense fallback={null}>
          <ContextRestartNotice session={session} />
        </Suspense>
      )}
    </div>
  );
}
'''
        new_chat = header() + '''
function ActiveChatView() {
  return (
    <div hidden={Boolean(picker) || composerLockedByHistory}>
      {session?.context_restart_recommended && !archivedHere && (
        <Suspense fallback={null}>
          <ContextRestartNotice session={session} />
        </Suspense>
      )}
    </div>
  );
}
'''
        self.assertFalse(self.page_diff({chat: old_chat}, {chat: new_chat}))
        # Dropping ContextRestartNotice's own gate is still rejected.
        self.assertTrue(self.page_diff(
            {chat: new_chat},
            {chat: new_chat.replace("session?.context_restart_recommended && !archivedHere", "false")},
        ))

    def test_display_projection_cannot_be_replaced_with_an_unconditional_mode(self):
        for path, old, new in (
            # The unified fold decision must stay derived from the hub policy plus the session full-log
            # override, not hard-coded. Replace the whole initializer so it becomes a literal/constant.
            (chat_path("message-display-mode.ts"),
             "const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);",
             "const foldBackground = true;"),
            # `undefined`/`void 0` disable folding just as surely as `false`; they are constants too.
            (chat_path("message-display-mode.ts"),
             "const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);",
             "const foldBackground = undefined;"),
            (chat_path("message-display-mode.ts"),
             "const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);",
             "const foldBackground = void 0;"),
            (chat_path("message-display-mode.ts"), 'placements.visibility[id] === "pinned"', "true"),
            # The chat lines projection keeps receiving the derived main flag; pinning it to a literal is a bypass.
            (chat_path("ChatView.tsx"),
             "background: foldBackground, main: isMain, fullLog,",
             "background: foldBackground, main: true, fullLog,"),
            (CHAT + "SegmentView.tsx", "useMessageProcessBlocks()", "DEFAULT_MESSAGE_PROCESS_BLOCKS"),
            (chat_path("MessageActions.tsx"), "showsTurnUsage(footerPlacements)", "true"),
            (SHELL_CHAT + "ReplyBar.tsx", "showsTurnUsage(placements)", "override || showsTurnUsage(placements)"),
            ("web/src/lib/turns.ts",
             "fullFold: !fullLog && (mainFullFold || directionFold)", "fullFold: true"),
            # `undefined`/`void 0` and a negated constant are constants too; the derived expression is required.
            ("web/src/lib/turns.ts",
             "fullFold: !fullLog && (mainFullFold || directionFold)", "fullFold: undefined"),
            ("web/src/lib/turns.ts",
             "fullFold: !fullLog && (mainFullFold || directionFold)", "fullFold: !true"),
        ):
            with self.subTest(path=path, old=old):
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))

    def test_fold_convergence_can_retire_legacy_switches_and_timeline_bar(self):
        # Phase 3B (#35466): the heterogeneous leader/relay switches and the top timeline bar retire
        # into the single derived foldBackground/fullFold model. The guard must accept that vocabulary
        # removal (retired options are base-only identities) while still rejecting a hard-coded fold.
        # Fixtures are self-contained so the test no longer depends on the deleted LeaderTimelineBar.
        model = chat_path("message-display-mode.ts")
        turns = "web/src/lib/turns.ts"
        old_model = '''
export function projectMessageDisplayMode(
  { chrome, assistantInfo, sid, isMain, isDirectionLeader, notFound }, preferredFullLog,
) {
  const foldBackground = assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain;
  const foldRoutineRelayReplies = isMain && assistantInfo.fold_routine_relay_replies;
  const hidden = assistantInfo?.hide_leader_view_bar === true;
  const leaderTimelineMode = resolveLeaderTimelineMode({
    enabled: chrome.showLeaderTimeline, isDirectionLeader, preferredFullLog: preferredFullLog && !hidden,
  });
  const leaderControls = leaderTimelineMode !== "legacy" && foldBackground && !notFound && !hidden
    ? leaderTimelineMode : undefined;
  return { foldBackground, foldRoutineRelayReplies, leaderTimelineMode, leaderControls };
}
export function useMessageDisplayMode(conversation, fullLog) {
  return projectMessageDisplayMode(conversation, fullLog);
}
'''
        new_model = '''
export function projectMessageDisplayMode({ assistantInfo, sid, isMain }, fullLog) {
  const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);
  return { foldBackground };
}
export function useMessageDisplayMode(conversation, fullLog) {
  return projectMessageDisplayMode(conversation, fullLog);
}
'''
        old_turns = '''
function foldsMainChatBackground(o) { return false; }
function foldsLeaderChatBackground(o) { return false; }
function projectTurnDisplay(opts) {
  const background = opts.background === true;
  const leaderMode = opts.main ? "legacy" : opts.leaderTimelineMode ?? "legacy";
  const mainFullFold = foldsMainChatBackground({ isMain: opts.main, foldBackground: background, pushGrading: opts.pushGrading });
  const leaderFold = foldsLeaderChatBackground({ mode: leaderMode, foldBackground: background });
  return { background, leaderMode, leaderFold, fullFold: mainFullFold || leaderFold };
}
'''
        new_turns = '''
function foldsMainChatBackground(o) { return false; }
function projectTurnDisplay(opts) {
  const background = opts.background === true;
  const fullLog = opts.fullLog === true;
  const mainFullFold = foldsMainChatBackground({ isMain: opts.main, foldBackground: background, pushGrading: opts.pushGrading });
  const directionFold = background && opts.main !== true;
  const leaderFold = !fullLog && directionFold;
  return { background, fullLog, leaderFold, fullFold: !fullLog && (mainFullFold || directionFold) };
}
'''
        # Retiring the dual-track vocabulary and the bar is accepted: the derived token survives.
        self.assertFalse(self.page_diff({model: old_model, turns: old_turns},
                                        {model: new_model, turns: new_turns}))
        # But hard-coding the converged fold is a regression the guard still catches.
        literal_model = new_model.replace(
            "const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);",
            "const foldBackground = true;")
        self.assertTrue(self.page_diff({model: new_model}, {model: literal_model}))
        literal_turns = new_turns.replace(
            "fullFold: !fullLog && (mainFullFold || directionFold)", "fullFold: true")
        self.assertTrue(self.page_diff({turns: new_turns}, {turns: literal_turns}))

    def test_display_projection_rejects_bypass_override_and_dropped_fold_return(self):
        model = chat_path("message-display-mode.ts")
        view = chat_path("ChatView.tsx")
        model_source = (ROOT / model).read_text(encoding="utf-8")
        view_source = (ROOT / view).read_text(encoding="utf-8")

        # Removing the ChatView projection call and hard-coding the fold is a bypass.
        direct_call = "  const { foldBackground } = useMessageDisplayMode({ assistantInfo, sid, isMain }, fullLog);"
        bypass = view_source.replace(direct_call, "  const foldBackground = true;", 1)
        self.assertNotEqual(bypass, view_source)
        self.assertTrue(self.page_diff({view: view_source}, {view: bypass}))

        # Retaining the call behind a logical override is still a bypass.
        override = view_source.replace(
            direct_call,
            "  const { foldBackground } = (override ?? useMessageDisplayMode({ assistantInfo, sid, isMain }, fullLog));", 1)
        self.assertNotEqual(override, view_source)
        self.assertTrue(self.page_diff({view: view_source}, {view: override}))

        # The projector must keep exposing foldBackground in its return.
        dropped_return = model_source.replace("  return { foldBackground };", "  return {};", 1)
        self.assertNotEqual(dropped_return, model_source)
        self.assertTrue(self.page_diff({model: model_source}, {model: dropped_return}))

    def test_retained_chat_options_cannot_be_dropped_but_retired_ones_can(self):
        view = chat_path("ChatView.tsx")
        source = (ROOT / view).read_text(encoding="utf-8")
        # Phase 3B (#35466): the projection call keeps the retained background/main/pushGrading inputs and adds the
        # session fullLog override plus the #24004 detach flag; the retired leaderTimelineMode/foldRoutineRelayReplies
        # options are gone from the real call.
        first = "background: foldBackground, main: isMain, fullLog,"
        second = "collaborationRoles, detachBackground, pushGrading,"
        self.assertIn(first, source)
        self.assertIn(second, source)
        self.assertNotIn("leaderTimelineMode", source)
        self.assertNotIn("foldRoutineRelayReplies", source)

        # Dropping any retained fold input silently disables folding: each loses its presence filter.
        for label, old, new in (
            ("background", first, "main: isMain, fullLog,"),
            ("main", first, "background: foldBackground, fullLog,"),
            ("pushGrading", second, "collaborationRoles, detachBackground,"),
        ):
            with self.subTest(dropped=label):
                edited = source.replace(old, new, 1)
                self.assertNotEqual(edited, source)
                diff = self.page_diff({view: source}, {view: edited})
                self.assertTrue(diff, f"removing {label} must fail the guard")
                # Lost-filter failures surface as (path, filter) Counter keys; entries failures as strings.
                self.assertIn("chat-option:" + label, " ".join(str(item) for item in diff))

        # A derived complement of a reference is still a derived fold decision, not a hard-coded one.
        model = chat_path("message-display-mode.ts")
        model_source = (ROOT / model).read_text(encoding="utf-8")
        derived = model_source.replace(
            "assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain", "!isMain", 1)
        self.assertNotEqual(derived, model_source)
        self.assertFalse(self.page_diff({model: model_source}, {model: derived}))

    def test_fold_classifier_pins_constant_shapes_against_derived_references(self):
        # Precise foldClass() contract (#35466 follow-up): the named hard-coded forms — the global
        # `undefined`, `void …`, and parenthesized/negated literals — classify as `literal`, and
        # so do one-sided short-circuit/nullish expressions whose boolean outcome is forced by a
        # constant side. A runtime reference, even negated or wrapped, stays `derived`.
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        path = chat_path("message-display-mode.ts")

        def fold_token(expr):
            source = (
                "export function projectMessageDisplayMode({ assistantInfo, sid, isMain }, fullLog) {\n"
                f"  const foldBackground = {expr};\n"
                "  return { foldBackground };\n"
                "}\n"
                "export function useMessageDisplayMode(conversation, fullLog) {\n"
                "  return projectMessageDisplayMode(conversation, fullLog);\n"
                "}\n"
            )
            _, filters = guard.page_entries({path: source}, self.parse, owners, catalog)
            prefix = "projectMessageDisplayMode:foldBackground="
            for key in filters:
                filter_path, value = key if isinstance(key, tuple) else ("", key)
                if filter_path == path and value.startswith(prefix):
                    return value[len(prefix):]
            return None

        literal_shapes = (
            "undefined", "void 0", "void undefined", "null", "true", "false", "0", "1",
            "NaN", "Infinity",
            # Parenthesized and negated literals must not slip back to derived.
            "(undefined)", "((undefined))", "(void 0)", "(true)", "(false)",
            "(!false)", "!(false)", "!true", "!false", "!!true", "!0", "(!(!true))",
            "-1", "+1", "~0",
            "true || false", "false && true", "0 ?? false",
            # One-sided constants force the result even though a reference sits on the other side.
            "true || isMain", "isMain || true", "!isMain || true",
            "false && isMain", "isMain && false",
            "0 ?? isMain", "false ?? isMain",
            # Assertion/non-null wrappers are stripped before classification.
            "undefined as boolean", "undefined!",
        )
        for expr in literal_shapes:
            with self.subTest(kind="literal", expr=expr):
                self.assertEqual(fold_token(expr), "literal", expr)

        derived_shapes = (
            "isMain", "!isMain", "(isMain)", "!!isMain",
            "assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain",
            "isMain || other", "isMain && other", "cond ? a : b",
            # These reduce to the reference, so they remain runtime-dependent.
            "true && isMain", "false || isMain", "1 && isMain", "'' || isMain",
            "null ?? isMain", "undefined ?? isMain", "undefined || isMain",
        )
        for expr in derived_shapes:
            with self.subTest(kind="derived", expr=expr):
                self.assertEqual(fold_token(expr), "derived", expr)

    def test_full_fold_classifier_rejects_parenthesized_and_forced_constants(self):
        # The same classifier guards the projected `fullFold` decision in turns.ts; pin the
        # bypass shapes the follow-up review called out end to end.
        turns = "web/src/lib/turns.ts"
        base = (
            "function foldsMainChatBackground(o) { return false; }\n"
            "function projectTurnDisplay(opts) {\n"
            "  const mainFullFold = foldsMainChatBackground({ isMain: opts.main });\n"
            "  const directionFold = opts.main !== true;\n"
            "  return { fullFold: !fullLog && (mainFullFold || directionFold) };\n"
            "}\n"
        )
        for expr in ("undefined", "void 0", "(undefined)", "(!false)", "!!true",
                     "true || isMain", "isMain && false", "0 ?? isMain"):
            with self.subTest(expr=expr):
                edited = base.replace(
                    "fullFold: !fullLog && (mainFullFold || directionFold)", f"fullFold: {expr}")
                self.assertTrue(self.page_diff({turns: base}, {turns: edited}), expr)
        for expr in ("isMain", "!isMain", "(isMain)", "true && isMain", "null ?? isMain"):
            with self.subTest(expr=expr):
                edited = base.replace(
                    "fullFold: !fullLog && (mainFullFold || directionFold)", f"fullFold: {expr}")
                self.assertFalse(self.page_diff({turns: base}, {turns: edited}), expr)

    def test_chat_option_presence_filters_pin_retained_inputs_only(self):
        # Filter-level contract for the deletion guard: the three retained fold inputs each emit a
        # presence filter, while the two retired legacy options emit none. Removing a retained
        # option loses its filter; removing a retired one leaves the filter set unchanged.
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        source = (ROOT / chat_path("ChatView.tsx")).read_text(encoding="utf-8")
        first = "background: foldBackground, main: isMain, fullLog,"
        second = "collaborationRoles, detachBackground, pushGrading,"
        self.assertIn(first, source)
        self.assertIn(second, source)

        def option_filters(text):
            _, filters = guard.page_entries({chat_path("ChatView.tsx"): text}, self.parse, owners, catalog)
            return {value for path, value in filters if ":chat-option:" in value}

        def has_option(values, option):
            return any(value.endswith(":chat-option:" + option) for value in values)

        base_filters = option_filters(source)
        for option in ("background", "main", "pushGrading"):
            self.assertTrue(has_option(base_filters, option), option)
        for retired in ("leaderTimelineMode", "foldRoutineRelayReplies"):
            self.assertFalse(has_option(base_filters, retired), retired)

        # Dropping each retained input removes exactly its presence filter.
        for old, new, option in (
            (first, "main: isMain, fullLog,", "background"),
            (first, "background: foldBackground, fullLog,", "main"),
            (second, "collaborationRoles, detachBackground,", "pushGrading"),
        ):
            edited = source.replace(old, new, 1)
            self.assertNotEqual(edited, source)
            self.assertFalse(has_option(option_filters(edited), option), option)

    def test_message_hosts_reject_extra_buttons_even_with_a_borrowed_id(self):
        button = '<button data-ui-placement="core/message.share-image" onClick={share} />'
        for file, component in (("MessageActions", "MessageActions"), ("SelectionMenu", "SelectionMenu"),
                                ("Picking", "PickBar"), ("ExportDialog", "ExportDialogView"),
                                ("ExportImage", "ExportImage")):
            path = chat_path(file + ".tsx")
            with self.subTest(path=path):
                source = 'function ' + component + '() { return <div>%s</div> }'
                if file == "MessageActions":
                    source += " function messageActions() { return [] } function messageContextActions() { return [] }"
                before = {path: source % ""}
                self.assertFalse(self.page_diff(before, {path: source % '<span className="title">Share</span>'}))
                self.assertTrue(self.page_diff(before, {path: source % button}))

    def test_message_action_sources_and_export_launches_are_not_interchangeable(self):
        for file, old, new in (
            ("message-action-model.ts", "project(usePublicUIPlacements(),", "project(undefined,"),
            ("message-action-model.ts", ': key]] !== "hidden"', ': key]] === "hidden"'),
            ("ChatView.tsx", "const openExport = () =>", "openExport(); const openExport = () =>"),
            ("MessageActions.tsx", "placements={footerPlacements}", "placements={undefined}"),
            ("ReplyBar.tsx", 'placements.visibility[id] !== "hidden"', "true"),
            ("Picking.tsx", "visibleActions.map", "actions.map"),
            ("CommentBar.tsx", "selectionMenuEntries(selectionPlacements.visible", "selectionMenuEntries(all"),
            ("SelectionMenu.tsx", "rows.map", "unfiltered.map"),
            ("ExportImage.tsx", "useCanPickMessages()", "true"),
            ("ForwardDialog.tsx", "drafts.length === 1 && canPick", "drafts.length === 1"),
            ("share-image.ts", "mountShareImage(source);", "mountShareImage(source); mountShareImage(source);"),
        ):
            with self.subTest(file=file):
                path = chat_path(file)
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))

    def _hidden_banner_fixture(self):
        # Build a chrome/registry pair that advertises one synthetic hidden-default passive banner.
        # The retired LeaderTimelineBar was the last real hidden chrome entry; the guard rule is generic,
        # so exercise it with a fixture rather than resurrecting the deleted leaf (#35466).
        chrome_p, web_p = guard.CHROME, guard.parity.WEB
        chrome = (ROOT / chrome_p).read_text(encoding="utf-8")
        web = (ROOT / web_p).read_text(encoding="utf-8")

        def insert(text, anchor, replacement):
            # Every anchor must still match the real file, so the fixture never silently stops adding the banner.
            self.assertEqual(text.count(anchor), 1, anchor)
            return text.replace(anchor, replacement)

        chrome = insert(chrome,
            'export const CONVERSATION_QUEUE_STRIP = "core/conversation.queue-strip" satisfies Banner["id"];',
            'export const CONVERSATION_QUEUE_STRIP = "core/conversation.queue-strip" satisfies Banner["id"];\n'
            'export const CONVERSATION_DEMO_BANNER = "core/conversation.demo-banner" satisfies Banner["id"];')
        chrome = insert(chrome,
            '[CONVERSATION_QUEUE_STRIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },',
            '[CONVERSATION_QUEUE_STRIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },\n'
            '    [CONVERSATION_DEMO_BANNER]: { defaultVisibility: "hidden" as UIPlacementVisibility },')
        chrome = insert(chrome, "  showQueueStrip: boolean;",
                        "  showQueueStrip: boolean;\n  showDemoBanner: boolean;")
        chrome = insert(chrome, "  showQueueStrip: true,\n}",
                        "  showQueueStrip: true,\n  showDemoBanner: false,\n}")
        chrome = insert(chrome, "    showQueueStrip: shown(CONVERSATION_QUEUE_STRIP),",
                        "    showQueueStrip: shown(CONVERSATION_QUEUE_STRIP),\n"
                        "    showDemoBanner: shown(CONVERSATION_DEMO_BANNER),")
        # The chrome region's entry list, at whatever indentation its declaration has.
        queue = re.search(r'\n( +)"core/conversation\.queue-strip",\n', web)
        self.assertIsNotNone(queue)
        web = insert(web, queue.group(0), queue.group(0) + queue.group(1) + '"core/conversation.demo-banner",\n')
        return {chrome_p: chrome, web_p: web}

    def test_banner_registration_needs_the_registry_and_both_hidden_defaults(self):
        files = self._hidden_banner_fixture()
        entry = "core/conversation.demo-banner"
        self.assertEqual(guard.banner_placements(lambda paths: files, self.parse).get("showDemoBanner"),
                         (entry, "CONVERSATION_DEMO_BANNER"))
        for path, old, new in (
            (guard.parity.WEB, entry, "core/conversation.other"),
            (guard.CHROME, "showDemoBanner: false,", "showDemoBanner: true,"),
            (guard.CHROME, 'defaultVisibility: "hidden"', 'defaultVisibility: "pinned"'),
            (guard.CHROME, "shown(CONVERSATION_DEMO_BANNER)", "shown(CONVERSATION_GOAL_BAR)"),
        ):
            with self.subTest(old=old):
                changed = {**files, path: files[path].replace(old, new)}
                self.assertNotIn("showDemoBanner", guard.banner_placements(lambda paths: changed, self.parse))

    def test_banner_slots_count_passive_strips_and_keep_the_transcript_separate(self):
        frame = chat_path("ConversationFrame.tsx")
        source = (ROOT / frame).read_text(encoding="utf-8")
        for replacement in ("<ReleaseNotice />", "{active && <SyncStrip />}", "<div>New banner</div>"):
            with self.subTest(replacement=replacement):
                changed = source.replace("{children}", "{children}" + replacement)
                self.assertIn("conversation-banners", str(self.page_diff({frame: source}, {frame: changed})))
        for removed in ("derivedNav && ", "!embedded && ", "chromePlacements.showRelationBar && "):
            with self.subTest(removed=removed):
                self.assertTrue(self.page_diff({frame: source}, {frame: source.replace(removed, "")}))
        page = header() + 'const page = <div><Header />%s<div data-chat-pane>%s</div></div>'
        before = {HOST: page % ('<aside title="Info">Info</aside>', "")}
        after = {HOST: page % ('<aside className="compact" title="Details">Details</aside>', "<Paragraph />")}
        self.assertFalse(self.page_diff(before, after))
        self.assertTrue(self.page_diff(before, {HOST: page % ("<aside>Info</aside><Extra />", "")}))

    def test_banner_conjunctions_do_not_split_alternatives_or_negations(self):
        frame = chat_path("ConversationFrame.tsx")
        source = 'export function ConversationFrame() { return %s && <Notice /> }'
        before = {frame: source % "enabled && !(busy && locked) && (embedded || !hidden)"}
        stricter = source % "((embedded || !hidden) && enabled) && hasItems && !(busy && locked)"
        self.assertFalse(self.page_diff(before, {frame: stricter}))
        for exposed in ("enabled && !(busy && locked) && (embedded || !hidden || ready)",
                        "enabled && !(busy && locked && ready) && (embedded || !hidden)",
                        "enabled || !(busy && locked) && (embedded || !hidden)"):
            with self.subTest(exposed=exposed):
                self.assertTrue(self.page_diff(before, {frame: source % exposed}))

    def test_frame_keeps_visibility_inherited_from_its_mount(self):
        frame = chat_path("ConversationFrame.tsx")
        page = header(imports='import { ConversationFrame } from "./ConversationFrame";')
        page += 'const page = %s<ConversationFrame />;'
        source = 'export function ConversationFrame() { return enabled && <Notice /> }'
        before = {HOST: page % "!embedded && ", frame: source}
        after = {HOST: page % "", frame: source}
        self.assertIn("conversation-banners", str(self.page_diff(before, after)))

    def test_workbench_selects_one_registered_preview_without_exempting_its_scene(self):
        path = "web/src/views/settings-v2/layout-workbench/preview/scenes/ChatScene.tsx"
        registry = (ROOT / guard.parity.WEB).read_text(encoding="utf-8")
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        source = (ROOT / path).read_text(encoding="utf-8")
        # The leader-timeline chip retired with its bar (#35466); queue-strip is the same registered
        # passive chrome preview shape, so the workbench scene guard is exercised on a live chip.
        start = source.index("{shown(chromeQueueStrip) &&")
        end = source.index("</button>", start) + len("</button>")
        end = source.index(")}", end) + 2
        choice = source[start:end]

        def compare(old, new, live=registry):
            prior = {path: old}
            base, _ = guard.page_entries(prior, self.parse, owners, catalog)
            head, _ = guard.page_entries({path: new}, self.parse, owners, catalog,
                                         lambda paths: {guard.parity.WEB: live} if guard.parity.WEB in paths else {}, prior)
            return guard.violations(base, head)

        before = source.replace(choice, "")
        self.assertEqual(compare(before, source), [])
        self.assertTrue(compare(before, source, registry.replace("core/conversation.queue-strip", "unknown")))
        self.assertTrue(compare(source, source.replace(choice, choice * 2)))
        for edit in (choice.replace("pickItem(", "launch("), choice.replace("shown(chromeQueueStrip)", "true"),
                     choice.replace("shown(chromeQueueStrip)", "shown(chromeGoalBar)"),
                     choice.replace('type="button"', 'type="button" onMouseDown={launch}'),
                     choice.replace('chrome", "core/conversation.queue-strip', 'chrome", "other'),
                     choice + "<button onClick={publish} />"):
            with self.subTest(edit=edit[:90]):
                self.assertTrue(compare(before, source.replace(choice, edit)))

    def test_workbench_catalog_credits_registered_new_region_only(self):
        path = guard.WORKBENCH_CATALOG
        registry = (ROOT / guard.parity.WEB).read_text(encoding="utf-8")
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        source = (ROOT / path).read_text(encoding="utf-8")
        # The catalog lists core/agents.launch-bar itself since #38962, so the region added here takes a name nothing
        # uses, registered under that name in a copy of the live registry, in launch-bar's place.
        registry = registry.replace('"core/agents.launch-bar"', '"core/agents.fixture-launch-bar"')
        new_region = """  {
    id: "core/agents.fixture-launch-bar",
    domain: "agents",
    scene: "agents",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_agents_launch_bar",
    descKey: "settings-ui-layout.slot_agents_launch_bar_desc",
    icon: "plus",
    clients: ["web"],
    variants: [],
    items: [
      { id: "core/agents.launch-machine", titleKey: "k", descKey: "d", icon: "machine", defaultVisibility: "pinned" },
      { id: "core/agents.launch-workspace", titleKey: "k", descKey: "d", icon: "folder", defaultVisibility: "pinned" },
    ],
  },
"""
        tail = source.rindex("];")
        added = source[:tail] + new_region + source[tail:]

        def compare(old, new, file_path=path, live=registry):
            prior = {file_path: old}
            base, _ = guard.page_entries(prior, self.parse, owners, catalog)
            head, _ = guard.page_entries(
                {file_path: new}, self.parse, owners, catalog,
                lambda paths: {guard.parity.WEB: live} if guard.parity.WEB in paths else {}, prior,
            )
            return guard.violations(base, head)

        self.assertEqual(compare(source, added), [])
        self.assertTrue(compare(source, added, live=registry.replace("core/agents.fixture-launch-bar", "core/agents.other")))
        for name, bad in (
            ("unregistered-item", new_region.replace("core/agents.launch-workspace", "core/agents.unknown")),
            ("host-protected-item", new_region.replace('defaultVisibility: "pinned"', 'hostProtected: true, defaultVisibility: "pinned"', 1)),
            ("invalid-client", new_region.replace('clients: ["web"]', 'clients: ["desktop"]')),
            ("duplicate-client", new_region.replace('clients: ["web"]', 'clients: ["web", "web"]')),
            ("empty-items", new_region.replace(
                '      { id: "core/agents.launch-machine", titleKey: "k", descKey: "d", icon: "machine", defaultVisibility: "pinned" },\n'
                '      { id: "core/agents.launch-workspace", titleKey: "k", descKey: "d", icon: "folder", defaultVisibility: "pinned" },\n',
                "",
            )),
            ("handler-on-item", new_region.replace('defaultVisibility: "pinned"', 'onClick: launch, defaultVisibility: "pinned"', 1)),
            ("duplicate-new-region", new_region * 2),
            ("duplicate-existing-region", new_region.replace("core/agents.fixture-launch-bar", "core/navigation.sidebar-header")
             .replace("core/agents.launch-machine", "core/navigation.search-chats")
             .replace("core/agents.launch-workspace", "core/navigation.theme")),
        ):
            with self.subTest(case=name):
                self.assertTrue(compare(source, source[:tail] + bad + source[tail:]))

        other_path = "web/src/views/settings-v2/other-catalog.ts"
        self.assertTrue(compare("export const WORKBENCH_REGIONS = [];\n",
                                f"export const WORKBENCH_REGIONS = [\n{new_region}];\n", file_path=other_path))

    def test_workbench_secondary_scene_credits_registered_preview_zone_without_exempting_scene(self):
        path = "web/src/views/settings-v2/layout-workbench/preview/scenes/FilesScene.tsx"
        registry = (ROOT / guard.parity.WEB).read_text(encoding="utf-8")
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        source = (ROOT / path).read_text(encoding="utf-8")
        zone = """        {sideWorkspaceRegion && (
          <PreviewZone
            regionId="core/shell.side-workspace"
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            onSelectZone={onSelectZone}
          >
            {sideWorkspaceSplit.exposed.map((entry) => (
              <div
                key={entry.item.id}
                data-ui-placement={entry.item.id}
                onClick={pickItem("core/shell.side-workspace", entry.item.id)}
              >
                <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={24} iconSize={12} onClick={() => {}} />
              </div>
            ))}
          </PreviewZone>
        )}
"""
        decl = (
            'const filePreviewRegion = regionsById.get("core/files.preview")!;\n'
            '  const sideWorkspaceRegion = regionsById.get("core/shell.side-workspace");\n'
            '  const sideWorkspaceSplit = visibleForBar(sideWorkspaceRegion?.items ?? [], showHidden);'
        )
        added = source.replace(
            'const filePreviewRegion = regionsById.get("core/files.preview")!;', decl,
        ).replace(
            '        <PreviewZone\n          regionId="core/files.workspace-tabs"',
            zone + '        <PreviewZone\n          regionId="core/files.workspace-tabs"',
        )

        def compare(old, new, file_path=path, live=registry):
            prior = {file_path: old}
            base, _ = guard.page_entries(prior, self.parse, owners, catalog)
            head, _ = guard.page_entries(
                {file_path: new}, self.parse, owners, catalog,
                lambda paths: {guard.parity.WEB: live} if guard.parity.WEB in paths else {}, prior,
            )
            return guard.violations(base, head)

        self.assertEqual(compare(source, added), [])
        self.assertTrue(compare(source, added, live=registry.replace("core/shell.side-workspace", "core/shell.other")))
        for name, bad_zone in (
            ("unregistered-region", zone.replace("core/shell.side-workspace", "core/shell.unknown")),
            ("non-noop-icon-button", zone.replace("onClick={() => {}}", "onClick={() => launch()}")),
            ("hijacked-select-zone", zone.replace("onSelectZone={onSelectZone}", "onSelectZone={launch}")),
            ("mismatched-pick-region", zone.replace('pickItem("core/shell.side-workspace"', 'pickItem("core/files.workspace-tabs"')),
            ("extra-action-button", zone.replace("</PreviewZone>", '<button type="button" onClick={publish} /></PreviewZone>')),
            ("duplicate-new-zone", zone * 2),
            ("duplicate-existing-zone", zone.replace("core/shell.side-workspace", "core/files.workspace-tabs")),
        ):
            with self.subTest(case=name):
                mutated = added.replace(zone, bad_zone)
                if name == "duplicate-existing-zone":
                    mutated = mutated.replace('regionsById.get("core/shell.side-workspace")',
                                              'regionsById.get("core/files.workspace-tabs")')
                self.assertTrue(compare(source, mutated))

        non_scene = "web/src/views/files/NotAScene.tsx"
        self.assertTrue(compare(source, added, file_path=non_scene))

        # Newly added scene file (no base file in prior) still credits its registered zone,
        # while rejecting unregistered zones and cross-scene duplicates.
        shared_path = "web/src/views/settings-v2/layout-workbench/preview/previewShared.tsx"
        shared_src = (ROOT / shared_path).read_text(encoding="utf-8")
        new_scene_path = "web/src/views/settings-v2/layout-workbench/preview/scenes/SideWorkspaceScene.tsx"
        new_scene = """import { t } from "../../../../../i18n";
import { IconButton } from "../../../../../ui/atoms";
import { createPickItem, PreviewZone, visibleForBar, type PreviewSceneCommonProps } from "../previewShared";

export function SideWorkspaceScene({ regionsById, activeRegionId, focusedItemId, showHidden, onSelectZone, onSelectItem }: PreviewSceneCommonProps) {
  const pickItem = createPickItem(onSelectItem);
  const sideWorkspaceRegion = regionsById.get("core/shell.side-workspace");
  const sideWorkspaceSplit = visibleForBar(sideWorkspaceRegion?.items ?? [], showHidden);
  return (
    <PreviewZone regionId="core/shell.side-workspace" activeRegionId={activeRegionId} focusedItemId={focusedItemId} onSelectZone={onSelectZone}>
      {sideWorkspaceSplit.exposed.map((entry) => (
        <div key={entry.item.id} data-ui-placement={entry.item.id} onClick={pickItem("core/shell.side-workspace", entry.item.id)}>
          <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={24} iconSize={12} onClick={() => {}} />
        </div>
      ))}
    </PreviewZone>
  );
}
"""
        def read_with_shared(paths):
            out = {}
            if guard.parity.WEB in paths:
                out[guard.parity.WEB] = registry
            if shared_path in paths:
                out[shared_path] = shared_src
            return out

        base_empty, _ = guard.page_entries({}, self.parse, owners, catalog)
        head_new, _ = guard.page_entries({new_scene_path: new_scene}, self.parse, owners, catalog, read_with_shared, {})
        self.assertEqual(guard.violations(base_empty, head_new), [])

        head_new_bad, _ = guard.page_entries(
            {new_scene_path: new_scene.replace("core/shell.side-workspace", "core/shell.unknown")},
            self.parse, owners, catalog, read_with_shared, {},
        )
        self.assertTrue(guard.violations(base_empty, head_new_bad))

        # Adding the same registered zone in two scene files in one PR must fail snapshot-wide deduplication.
        base_pair, _ = guard.page_entries({path: source}, self.parse, owners, catalog)
        head_dup_across, _ = guard.page_entries(
            {path: added, new_scene_path: new_scene}, self.parse, owners, catalog, read_with_shared, {path: source},
        )
        self.assertTrue(guard.violations(base_pair, head_dup_across))

    PROJECTION_HOST = "web/src/views/assistant/TaskOutcomesProbe.tsx"
    PROJECTION_BINDING = "web/src/views/assistant/task-outcomes-placements.ts"
    PROJECTION_ENTRY = "core/usage.task-outcomes.filters"

    def _projection_files(self, host_button, binding_extra="", gate_field="filtersVisible",
                          const="TASK_OUTCOMES_FILTERS", project="projectTaskOutcomes",
                          binding_default="hidden"):
        binding = f'''import type {{ PublicPlacements }} from "../../lib/ui-placements-client";
import {{ projectUIPlacements, webUIPlacementScope }} from "../../lib/ui-placements-projection";
export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const {const} = "{self.PROJECTION_ENTRY}";
export const taskOutcomesPlacementBinding = {{
  region: TASK_OUTCOMES_REGION,
  entries: {{ [{const}]: {{ defaultVisibility: "{binding_default}" }} }},
}} as const;
export function {project}(placements: PublicPlacements | undefined) {{
  const bucket = projectUIPlacements(placements?.layout, placements?.recommendation, webUIPlacementScope("regular"))
    .find((item) => item.region_id === TASK_OUTCOMES_REGION);
  const vis = new Map();
  for (const entry of bucket?.entries ?? []) if (entry.visibility) vis.set(entry.id, entry.visibility);
  return {{ {gate_field}: vis.get({const}) !== "hidden" }};
}}
{binding_extra}
'''
        host = f'''import {{ {project}, {const} }} from "./task-outcomes-placements";
export function TaskOutcomesProbe({{ p, setFilter }}) {{
  const projected = {project}(undefined);
  return <section>{{ projected.{gate_field} && ({host_button}) }}</section>;
}}
'''
        return {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}

    def _projection_facts(self, host=None, hidden=True, entry=None, const=None):
        key = entry or self.PROJECTION_ENTRY
        return {key: {"hidden": hidden,
                      "hosts": frozenset({host or self.PROJECTION_HOST}),
                      "region": "core/usage.task-outcomes"}}

    def test_registered_projection_control_is_credited_one_to_one(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        button = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                  'onClick={() => setFilter("all")}>All</button>')
        files = self._projection_files(button)
        facts = self._projection_facts()
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertEqual(guard.violations(old, new), [])

    def test_projection_credit_rejects_each_failure_shape(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        good = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                'onClick={() => setFilter("all")}>All</button>')
        cases = {
            # No binding attribute at all: bare control.
            "bare": '<button type="button" onClick={() => setFilter("all")}>All</button>',
            # Fabricated string id that the trusted facts do not know.
            "fabricated": ('<button type="button" data-ui-placement="core/usage.task-outcomes.bogus" '
                          'onClick={() => setFilter("all")}>All</button>'),
            # Negated gate would show the control when the entry is hidden by default.
            "negated-gate": good.replace("projected.filtersVisible &&", "!projected.filtersVisible &&"),
            # Widened condition: an unrelated always-true sibling gate.
            "widened-gate": good,
        }
        # Build each variant with the exact gate text the host uses.
        variant_files = {}
        for name, button in cases.items():
            if name == "negated-gate":
                files = self._projection_files(button)
                files[self.PROJECTION_HOST] = files[self.PROJECTION_HOST].replace(
                    "projected.filtersVisible &&", "!projected.filtersVisible &&")
            elif name == "widened-gate":
                files = self._projection_files(
                    '<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                    'onClick={() => setFilter("all")}>All</button>')
                files[self.PROJECTION_HOST] = files[self.PROJECTION_HOST].replace(
                    "projected.filtersVisible && (",
                    "true && projected.filtersVisible && (")
            else:
                files = self._projection_files(button)
            variant_files[name] = files
        facts = self._projection_facts()
        for name, files in variant_files.items():
            with self.subTest(shape=name):
                old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
                new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
                self.assertTrue(guard.violations(old, new), name)

    def test_projection_credit_rejects_duplicate_mount_and_wrong_host_or_default(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        button = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                  'onClick={() => setFilter("all")}>All</button>')
        facts = self._projection_facts()
        # Two mount sites for one entry: the second occurrence must still fail.
        files = self._projection_files("<>{" + button + "}{" + button + "}</>")
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations(old, new))
        # A host outside the registered migratedHosts is not authorized.
        other = "web/src/views/assistant/OtherPage.tsx"
        files = self._projection_files(button)
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(host=other))
        self.assertTrue(guard.violations(old, new))
        # Trusted default is not hidden (exposed by the owner or catalog drift): no credit.
        old, _ = guard.page_entries({}, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(hidden=False))
        new, _ = guard.page_entries(files, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(hidden=False))
        self.assertTrue(guard.violations(old, new))
        # Typed binding itself says pinned while the trusted facts say hidden: mismatch fails.
        files = self._projection_files(button, binding_default="pinned")
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations(old, new))

    def test_projection_credit_takes_a_trusted_parent_gate_default_when_both_sides_declare_it(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        button = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                  'onClick={() => setFilter("all")}>All</button>')
        # The gate fact is only populated for a binding resolved off by the trusted base.
        for binding, default, gate, credited in (
            ("pinned", "pinned", "feature:gate_lab", True),
            ("more", "more", "feature:gate_lab", True),
            ("pinned", "pinned", None, False),          # no trusted-off gate behind the entry
            ("pinned", "more", "feature:gate_lab", False),  # Go catalog and binding disagree
            ("hidden", "pinned", "feature:gate_lab", False),  # typed binding disagrees
        ):
            with self.subTest(binding=binding, default=default, gate=gate):
                facts = {self.PROJECTION_ENTRY: {"hidden": default == "hidden", "default": default,
                                                 "gate": gate,
                                                 "hosts": frozenset({self.PROJECTION_HOST}),
                                                 "region": "core/usage.task-outcomes"}}
                files = self._projection_files(button, binding_default=binding)
                old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
                new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
                self.assertEqual(not guard.violations(old, new), credited)

    def test_projection_credit_takes_a_trusted_base_budget_default_when_both_sides_declare_it(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        button = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                  'onClick={() => setFilter("all")}>All</button>')
        # A budget-covered pinned entry is credited exactly like a gated one; an uncovered pinned fact is not.
        for binding, default, budget, credited in (
            ("pinned", "pinned", True, True),
            ("pinned", "pinned", False, False),       # no trusted-base budget covers it
            ("pinned", "more", True, False),           # Go catalog declares another value
            ("hidden", "pinned", True, False),         # typed binding disagrees
        ):
            with self.subTest(binding=binding, default=default, budget=budget):
                facts = {self.PROJECTION_ENTRY: {"hidden": default == "hidden", "default": default,
                                                 "gate": None, "budget": budget,
                                                 "hosts": frozenset({self.PROJECTION_HOST}),
                                                 "region": "core/usage.task-outcomes"}}
                files = self._projection_files(button, binding_default=binding)
                old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
                new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
                self.assertEqual(not guard.violations(old, new), credited)

    def test_projection_facts_label_budget_coverage_from_trusted_base_entries(self):
        from ui_governance.parity import Key, Default
        registry = '''export const WEB_UI_PLACEMENT_REGISTRY = {
  "core/usage.task-outcomes": [
    {
      ...items("core/usage.task-outcomes",
        "core/usage.task-outcomes.filters"),
      migratedHosts: ["web/src/views/assistant/TaskOutcomesProbe.tsx"],
    },
  ],
} as const;'''
        go = {("core/usage.task-outcomes", "core/usage.task-outcomes.filters"): Default(True, "pinned")}
        budget_entries = frozenset({("core/usage.task-outcomes", "core/usage.task-outcomes.filters")})
        facts = guard.projection_facts(registry, go, budget_entries=budget_entries)
        self.assertTrue(facts[self.PROJECTION_ENTRY]["budget"])
        self.assertEqual(facts[self.PROJECTION_ENTRY]["default"], "pinned")
        # Without the covered-pair set the fact carries no budget credit.
        self.assertFalse(guard.projection_facts(registry, go)
                         [self.PROJECTION_ENTRY]["budget"])
        # The scope-aware helper withholds coverage when a scope is over the base budget.
        from ui_governance import budgets
        table = budgets.parse(json.dumps({"regions": [{
            "region": "core/usage.task-outcomes", "tier": "standalone-low-density",
            "pinned_budget": {"web:compact": 1, "web:regular": 1}}]}))
        defaults = {
            Key("core/usage.task-outcomes", "core/usage.task-outcomes.filters", "web", "compact"):
                Default(True, "pinned"),
            Key("core/usage.task-outcomes", "core/usage.task-outcomes.filters", "web", "regular"):
                Default(True, "pinned"),
        }
        self.assertIn(("core/usage.task-outcomes", "core/usage.task-outcomes.filters"),
                      budgets.covered_entries(table, defaults))

    def test_projection_facts_label_a_resolved_gate_and_withhold_it_on_graduation(self):
        from ui_governance import gates
        from ui_governance.parity import Default
        registry = '''export const WEB_UI_PLACEMENT_REGISTRY = {
  "core/usage.task-outcomes": [
    {
      ...items("core/usage.task-outcomes",
        "core/usage.task-outcomes.filters"),
      migratedHosts: ["web/src/views/assistant/TaskOutcomesProbe.tsx"],
    },
  ],
} as const;'''
        go = {("core/usage.task-outcomes", "core/usage.task-outcomes.filters"): Default(True, "pinned")}
        binding = gates.Binding("core/usage.task-outcomes", None, gates.Gate("feature", "gate_lab"))
        evaluation = gates.Evaluation(
            frozenset({"core/usage.task-outcomes"}), frozenset(), [], [],
            {("core/usage.task-outcomes", ""): "feature:gate_lab"})
        facts = guard.projection_facts(registry, go, gated=evaluation)
        self.assertEqual(facts[self.PROJECTION_ENTRY]["gate"], "feature:gate_lab")
        self.assertEqual(facts[self.PROJECTION_ENTRY]["default"], "pinned")
        # A graduating evaluation withholds the gate label even though the binding still exists.
        graduating = gates.Evaluation(
            frozenset(), frozenset(), [],
            [gates.Graduation(binding, "feature gate_lab graduated")],
            {("core/usage.task-outcomes", ""): "feature:gate_lab"})
        facts = guard.projection_facts(registry, go, gated=graduating)
        self.assertIsNone(facts[self.PROJECTION_ENTRY]["gate"])
        # An on/unknown gate resolves to no gate label (and a problem) through evaluate(): fail closed.
        on_binding = gates.Binding("core/usage.task-outcomes", None, gates.Gate("feature", "gate_on"))
        on_evaluation = gates.evaluate([], [on_binding], {"gate_on": "stable"}, {"gate_on": "stable"},
                                      frozenset(), frozenset())
        self.assertTrue(on_evaluation.problems)
        self.assertNotIn("core/usage.task-outcomes", on_evaluation.regions)
        facts = guard.projection_facts(registry, go, gated=on_evaluation)
        self.assertIsNone(facts[self.PROJECTION_ENTRY]["gate"])

    def test_two_credentialed_entries_cannot_offset_eight_raw_controls(self):
        # The spike's real shape: eight new raw controls plus two fully credentialed
        # entries. The two registrations must offset only their own two controls; the
        # eight raw controls must all still fail.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        filters_entry = self.PROJECTION_ENTRY
        detail_entry = "core/usage.task-outcomes.open-detail"
        credited_filters = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                           'onClick={() => setFilter("all")}>All</button>')
        credited_detail = ('<button type="button" data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL} '
                          'onClick={() => open(row)}>Open</button>')
        raw_controls = "".join(
            f'<button type="button" onClick={{() => run{i}()}}>Raw{i}</button>' for i in range(8))
        binding = f'''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_FILTERS = "{filters_entry}";
export const TASK_OUTCOMES_OPEN_DETAIL = "{detail_entry}";
export const taskOutcomesPlacementBinding = {{
  region: TASK_OUTCOMES_REGION,
  entries: {{
    [TASK_OUTCOMES_FILTERS]: {{ defaultVisibility: "hidden" }},
    [TASK_OUTCOMES_OPEN_DETAIL]: {{ defaultVisibility: "hidden" }},
  }},
}} as const;
export function projectTaskOutcomes() {{
  return {{
    filtersVisible: vis.get(TASK_OUTCOMES_FILTERS) !== "hidden",
    openDetailVisible: vis.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden",
  }};
}}
'''
        host = (f'import {{ projectTaskOutcomes, TASK_OUTCOMES_FILTERS, TASK_OUTCOMES_OPEN_DETAIL }} '
                f'from "./task-outcomes-placements";\n'
                f'export function S({{ setFilter, open, run0, run1, run2, run3, run4, run5, run6, run7 }}) {{\n'
                f'  const projected = projectTaskOutcomes();\n'
                f'  return <section>'
                f'{{projected.filtersVisible && ({credited_filters})}}'
                f'{{projected.openDetailVisible && ({credited_detail})}}'
                f'{raw_controls}</section>;\n'
                f'}}')
        files = {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}
        facts = self._projection_facts()
        facts[detail_entry] = {"hidden": True,
                                "hosts": frozenset({self.PROJECTION_HOST}),
                                "region": "core/usage.task-outcomes"}
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        failures = guard.violations([], new)
        raw_failures = [f for f in failures if any(f"Raw{i}" in f or f"run{i}" in f for i in range(8))]
        self.assertEqual(len(raw_failures), 8, failures)
        self.assertFalse(any("projection control" in f for f in failures), failures)

    def test_credentialed_row_component_covers_map_instances_but_not_static_duplicates(self):
        # A row component owns one registered drill-down identity. Every data-driven
        # map instance (two lists here) is the same credentialed definition; a static
        # duplicate mount or a wrong host must still fail.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = '''import { projectTaskOutcomes, TASK_OUTCOMES_OPEN_DETAIL } from "./task-outcomes-placements";
export function OutcomeRow({ task, onOpen }) {
  const projected = projectTaskOutcomes(undefined);
  return projected.openDetailVisible ? (
    <button type="button" data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL} onClick={() => onOpen(task)}>{task.title}</button>
  ) : <div data-task-row={task.id} />;
}
export function List({ tasks, onOpen }) {
  return (
    <section>
      <div>{tasks.filter((t) => t.kind !== "open").map((task) => (
        <OutcomeRow key={task.id} task={task} onOpen={onOpen} />
      ))}</div>
      <div>{tasks.filter((t) => t.kind === "open").map((task) => (
        <OutcomeRow key={task.id} task={task} onOpen={onOpen} />
      ))}</div>
    </section>
  );
}
'''
        binding = f'''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_OPEN_DETAIL = "core/usage.task-outcomes.open-detail";
export const taskOutcomesPlacementBinding = {{
  region: TASK_OUTCOMES_REGION,
  entries: {{ [TASK_OUTCOMES_OPEN_DETAIL]: {{ defaultVisibility: "hidden" }} }},
}} as const;
export function projectTaskOutcomes() {{
  return {{ openDetailVisible: vis.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden" }};
}}
'''
        files = {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}
        facts = self._projection_facts(const="TASK_OUTCOMES_OPEN_DETAIL",
                                       entry="core/usage.task-outcomes.open-detail")
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertEqual(guard.violations([], new), [])

    def test_credentialed_row_rejects_bypassed_gate_and_wrong_host(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        base_row = ('<button type="button" data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL} '
                    'onClick={() => onOpen(task)}>{task.title}</button>')
        binding = '''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_OPEN_DETAIL = "core/usage.task-outcomes.open-detail";
export const taskOutcomesPlacementBinding = {
  region: TASK_OUTCOMES_REGION,
  entries: { [TASK_OUTCOMES_OPEN_DETAIL]: { defaultVisibility: "hidden" } },
} as const;
export function projectTaskOutcomes() {
  return { openDetailVisible: vis.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden" };
}
'''
        facts = self._projection_facts(const="TASK_OUTCOMES_OPEN_DETAIL",
                                       entry="core/usage.task-outcomes.open-detail")
        # Bypassed gate: the button is unconditional inside the row definition.
        host_bypass = f'''import {{ TASK_OUTCOMES_OPEN_DETAIL }} from "./task-outcomes-placements";
export function OutcomeRow({{ task, onOpen }}) {{
  return {base_row};
}}
export function List({{ tasks, onOpen }}) {{
  return <div>{{tasks.map((task) => <OutcomeRow key={{task.id}} task={{task}} onOpen={{onOpen}} />)}}</div>;
}}
'''
        files = {self.PROJECTION_HOST: host_bypass, self.PROJECTION_BINDING: binding}
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations([], new))
        # Wrong host: the file is not an authorized migratedHost.
        other = "web/src/views/assistant/OtherRows.tsx"
        files = {other: host_bypass.replace(self.PROJECTION_HOST, other), self.PROJECTION_BINDING: binding}
        new, _ = guard.page_entries(files, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(
                                        host=other, const="TASK_OUTCOMES_OPEN_DETAIL",
                                        entry="core/usage.task-outcomes.open-detail"))
        self.assertTrue(guard.violations([], new))

    # Registered menu item objects (#32878): the existing one-to-one projection proof
    # applies to menu objects too. The only new node shape the guard accepts is a
    # conditional array spread whose static true-branch objects are all credited and
    # the entry is mounted exactly once in the file.
    MENU_HOST = "web/src/views/TestMenuHost.tsx"
    MENU_SIDEBAR_HOST = "web/src/views/SidebarDisplayMenus.tsx"
    MENU_BINDING = "web/src/views/test-menu-placements.ts"
    MENU_ENTRY = "core/agents.row-test"
    MENU_OTHER = "core/agents.row-other"

    def _menu_binding(self, *, test_default="hidden", other_default="hidden",
                      gate='vis.get(MENU_TEST) !== "hidden"', early="", after="", extra=""):
        return f'''import type {{ PublicPlacements }} from "../../lib/ui-placements-client";
import {{ projectUIPlacements, webUIPlacementScope }} from "../../lib/ui-placements-projection";
export const MENU_TEST = "{self.MENU_ENTRY}";
export const MENU_OTHER = "{self.MENU_OTHER}";
export const menuPlacementBinding = {{
  region: "core/agents.row-menu",
  entries: {{
    [MENU_TEST]: {{ defaultVisibility: "{test_default}" }},
    [MENU_OTHER]: {{ defaultVisibility: "{other_default}" }},
  }},
}} as const;
export function projectTestMenu(placements: PublicPlacements | undefined, formFactor: string) {{
  const vis = new Map([[MENU_TEST, "hidden"], [MENU_OTHER, "hidden"]]);
  {early}
  return {{
    showTest: {gate},
    showOther: vis.get(MENU_OTHER) !== "hidden",
    {after}
  }};
}}
{extra}
'''

    def _menu_facts(self, *, host=None, entries=None):
        entries = entries if entries is not None else (self.MENU_ENTRY, self.MENU_OTHER)
        return {entry: {"hidden": True, "hosts": frozenset({host or self.MENU_HOST}),
                        "region": "core/agents.row-menu"} for entry in entries}

    def _menu_failures(self, host, binding=None, facts=None, *, host_path=None):
        path = host_path or self.MENU_HOST
        files = {path: host,
                 self.MENU_BINDING: binding if binding is not None else self._menu_binding()}
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        new, _ = guard.page_entries(
            files, self.parse, owners, catalog,
            read=lambda paths: {p: files[p] for p in paths if p in files},
            projection_facts=facts if facts is not None else self._menu_facts(host=path))
        return guard.violations([], new)

    def _menu_object(self, *, key="test", const="MENU_TEST", on_select="() => {}", placement=True):
        placement_field = f"placementId: {const}," if placement else ""
        return (f'{{ key: "{key}", {placement_field} label: "Test", '
                f'onSelect: {on_select} }}')

    def _menu_host(self, body, *, import_line=None, init=None):
        import_line = import_line or (
            'import { projectTestMenu, MENU_TEST, MENU_OTHER } '
            'from "./test-menu-placements";')
        init = init if init is not None else 'const projected = projectTestMenu(undefined, "regular");'
        return (f'{import_line}\nexport function TestMenu() {{\n  {init}\n'
                f'{body}\n  return items;\n}}\n')

    def _spread(self, gate, obj, false_branch=""):
        return f'const items = [...({gate} ? [{obj}] : [{false_branch}])];'

    def test_registered_menu_spread_with_ast_gate_and_single_mount_is_credited(self):
        obj = self._menu_object()
        cases = {
            "direct-clause": self._menu_host(self._spread("projected.showTest", obj)),
            # The OR is a nested conjunct; the top-level && still has the direct gate.
            "gate-and-or": self._menu_host(
                self._spread("projected.showTest && (ready || eligible)", obj)),
            # Two independent spreads, one per entry id.
            "separate-ids": self._menu_host(
                'const items = [...(projected.showTest ? [' + obj + '] : []),'
                '...(projected.showOther ? [' + self._menu_object(key="other", const="MENU_OTHER") + '] : [])];'),
        }
        for name, host in cases.items():
            with self.subTest(shape=name):
                failures = self._menu_failures(host)
                self.assertEqual(failures, [], failures)

    def test_dot_field_push_remains_credited_on_main_shape(self):
        # This shape already passed on main; kept as a regression, not a new capability.
        host = self._menu_host(
            'const items = [];\nif (projected.showTest) {\n'
            f'  items.push({self._menu_object()});\n}}')
        self.assertEqual(self._menu_failures(host), [])

    def test_bracket_visibility_gate_remains_uncredited(self):
        # The visibility-record spelling is intentionally not proven; it keeps failing.
        obj = self._menu_object()
        cases = {
            "spread": self._menu_host(
                f'const items = [...(projected.visibility[MENU_TEST] !== "hidden" ? [{obj}] : [])];'),
            "push": self._menu_host(
                'const items = [];\nif (projected.visibility[MENU_TEST] !== "hidden") {\n'
                f'  items.push({obj});\n}}'),
            "compound": self._menu_host(
                'const items = [];\nif (ready && projected.visibility[MENU_TEST] !== "hidden" && eligible) {\n'
                f'  items.push({obj});\n}}'),
        }
        for name, host in cases.items():
            with self.subTest(shape=name):
                self.assertTrue(self._menu_failures(host), name)

    def test_menu_objects_only_in_the_false_branch_keep_wrapper(self):
        host = self._menu_host(
            f'const items = [...(ready && projected.showTest ? [] : [{self._menu_object()}])];')
        failures = self._menu_failures(host)
        self.assertTrue(any("item items" in f for f in failures), failures)

    def test_menu_top_level_or_condition_keeps_wrapper(self):
        host = self._menu_host(
            self._spread("ready || eligible && projected.showTest", self._menu_object()))
        failures = self._menu_failures(host)
        self.assertTrue(any("item items" in f for f in failures), failures)

    def test_menu_object_spread_overriding_placement_keeps_wrapper(self):
        host = self._menu_host(
            'const overrides = { placementId: "core/agents.row-unlisted" };\n'
            'const items = [...(projected.showTest ? ['
            + self._menu_object()[:-1] + ', ...overrides}] : [])];')
        failures = self._menu_failures(host)
        self.assertTrue(any("item items" in f for f in failures), failures)

    def test_menu_caller_spread_after_placement_keeps_wrapper(self):
        host = self._menu_host(
            'const extra = { label: "X" };\n'
            'const items = [...(projected.showTest ? ['
            + self._menu_object()[:-1] + ', ...extra}] : [])];')
        failures = self._menu_failures(host)
        self.assertTrue(any("item items" in f for f in failures), failures)

    def test_menu_same_id_on_two_objects_keeps_wrapper(self):
        first = self._menu_object(on_select="() => snooze()")
        second = self._menu_object(key="test2", on_select="() => exportRow()")
        host = self._menu_host(
            self._spread("projected.showTest", first + "," + second))
        failures = self._menu_failures(host)
        self.assertTrue(any("item items" in f for f in failures), failures)

    def test_real_menu_host_with_a_second_mount_of_one_id_is_blocked(self):
        # Use the real AgentRowMenu source, binding and trusted facts: the retained push
        # for AGENT_ROW_SNOOZE already mounts that id once; the added spread is a second mount.
        anchor = "  const items: MenuItem[] = ["
        spread = ('\n    ...({}.showSnooze ? [{{ key: "snoozeAgain", label: "Snooze", '
                  'placementId: AGENT_ROW_SNOOZE, onSelect: () => o.onCustomSnooze?.(own) }}] : []),')
        projection = "const projected = projectAgentRowMenu(o.placements, formFactor);"
        real = (ROOT / self.REAL_MENU).read_text(encoding="utf-8")
        alias = real.replace(projection, projection.replace("projected", "original") + "\n  const projected = original;")
        self.assertNotEqual(alias, real)
        for name, before, after in (
                ("credited-push", real, real.replace(anchor, anchor + spread.format("projected"), 1)),
                # The retained push loses its own credit through the alias, but it still occupies the id.
                ("aliased-push", real, alias.replace(anchor, anchor + spread.format("original"), 1)),
                ("already-aliased-push", alias, alias.replace(anchor, anchor + spread.format("original"), 1))):
            with self.subTest(shape=name):
                failures = self._real_failures(self.REAL_MENU, self.REAL_MENU_BINDING, before, after)
                self.assertTrue(any("permanent item items" in f for f in failures), failures)

    def test_real_menu_push_rewritten_as_a_spread_keeps_credit_unless_its_gate_is_written(self):
        real = (ROOT / self.REAL_MENU).read_text(encoding="utf-8")
        rewritten, count = re.subn(
            r"  if \((projected\.showSelect && [^\n]+)\) \{\n(?:    //[^\n]*\n)?    items\.push\((\{\n.*?\n    \})\);\n  \}\n",
            lambda found: f"  /* write */\n  items.push(...({found[1]} ? [{found[2]}] : []));\n", real, flags=re.DOTALL)
        self.assertEqual(count, 1)
        for name, write, credited in (
                ("no-write", "", True),
                ("read-only-alias", "const flags = projected; log(flags.showSelect);", True),
                ("assignment", "projected.showSelect = o.pinned;", False),
                ("destructuring", "({ pinned: projected.showSelect } = o);", False),
                ("alias", "const flags = projected; flags.showSelect = o.pinned;", False)):
            with self.subTest(write=name):
                failures = self._real_failures(
                    self.REAL_MENU, self.REAL_MENU_BINDING, real, rewritten.replace("/* write */", write))
                self.assertEqual(not any("permanent item items" in f for f in failures), credited, failures)
                if credited:
                    self.assertEqual(failures, [])

    REAL_MENU = "web/src/views/AgentRowMenu.tsx"
    REAL_MENU_BINDING = "web/src/views/agents/agent-row-menu-placements.ts"

    def _real_failures(self, host_path, binding_path, before, after):
        """Compare two versions of a real host with its real binding, Go catalog and Web registry."""
        read = lambda path: (ROOT / path).read_text(encoding="utf-8")
        go = guard.parity.server_projection({guard.parity.CATALOG_GEN: read(guard.parity.CATALOG_GEN)})
        facts = guard.projection_facts(
            read(guard.parity.WEB),
            {(key.region, key.entry_id): value for key, value in go.items() if key.host == "web"})
        binding = read(binding_path)

        def entries(host):
            files = {host_path: host, binding_path: binding}
            return guard.page_entries(
                files, self.parse, guard.discovery.Ownership(""), slots.local(),
                read=lambda paths: {p: files[p] for p in paths if p in files}, projection_facts=facts)[0]
        return guard.violations(entries(before), entries(after))

    def test_direct_controls_keep_credit_for_every_positive_comparison(self):
        # A directly gated object or JSX control is judged as before, also when its binding deliberately
        # shows it to an older hub that sends no placements.
        pushed = self._menu_host("const items = []; if (projected.showTest) items.push(" + self._menu_object() + ");")
        button = self._menu_host("const items = projected.showTest && "
                                 "<button data-ui-placement={MENU_TEST} onClick={run} />;")
        for name, binding in {
            "not-hidden": {},
            "pinned": {"gate": 'vis.get(MENU_TEST) === "pinned"'},
            "more": {"gate": 'vis.get(MENU_TEST) === "more"'},
            "more-or-pinned": {"gate": 'vis.get(MENU_TEST) === "more" || vis.get(MENU_TEST) === "pinned"'},
            "default-hidden": {"gate": '(vis.get(MENU_TEST) ?? "hidden") !== "hidden"'},
            "default-pinned": {"gate": '(vis.get(MENU_TEST) ?? "pinned") !== "hidden"'},
            "older-hub": {"early": "if (!placements) return LEGACY;", "extra": "const LEGACY = { showTest: true, showOther: true };"},
        }.items():
            for shape, host in (("push", pushed), ("button", button)):
                with self.subTest(gate=name, shape=shape):
                    self.assertEqual(self._menu_failures(host, self._menu_binding(**binding)), [])
        for name, gate in (("equals-hidden", 'vis.get(MENU_TEST) === "hidden"'), ("not-more", 'vis.get(MENU_TEST) !== "more"')):
            with self.subTest(gate=name):
                self.assertTrue(self._menu_failures(pushed, self._menu_binding(gate=gate)))

    def _assert_wrapper(self, cases, credited):
        """Each case is (name, host source, binding source); every one mounts MENU_TEST through a conditional spread."""
        for name, host, binding in cases:
            with self.subTest(shape=name):
                failures = self._menu_failures(host, binding)
                if credited:
                    self.assertEqual(failures, [])
                else:
                    self.assertTrue(any("permanent item items" in f for f in failures), failures)

    def test_menu_projection_variable_is_the_nearest_const(self):
        spread = self._spread("projected.showTest", self._menu_object())
        call = 'projectTestMenu(undefined, "regular")'
        valid = f"const projected = {call};"
        forged = "const projected = { showTest: true };"
        host = lambda init, body=spread: self._menu_host(body, init=init)
        self._assert_wrapper([(name, source, None) for name, source in {
            "memo-expression": host(f"const projected = useMemo(() => {call}, []);"),
            "memo-single-return": host(f"const projected = useMemo(() => {{ return {call}; }}, []);"),
            "read-only-alias": host(valid + " const copy = projected; log(copy.showTest);"),
            "destructured-read": host(valid + " let other; ({ projected: other } = o); [other = projected.showTest] = o;"),
        }.items()], credited=True)
        self._assert_wrapper([(name, source, None) for name, source in {
            "inner-block": host(valid, "{ " + forged + " " + spread + " }"),
            "callback-parameter": host(valid, "rows.map((projected) => { " + spread + " return items; });"),
            "sibling-function": host(valid, "") + "function other() { " + forged + " " + spread + " return items; }",
            "let-binding": host(valid.replace("const", "let")),
            "field-write": host(valid + " projected.showTest = true;"),
            "logical-write": host(valid + " projected.showTest ||= forced;"),
            "object-assign": host(valid + " Object.assign(projected, overrides);"),
            "object-pattern": host(valid + " ({ pinned: projected.showTest } = o);"),
            "nested-pattern-default": host(valid + ' ({ a: [{ b: projected["showTest"] = true }] } = o);'),
            "array-rest-pattern": host(valid + " [, ...projected.showTest] = o;"),
            "object-rest-pattern": host(valid + " ({ a, ...projected.showTest } = o);"),
            "alias-write": host(valid + " const flags = projected; flags.showTest = true;"),
            "alias-pattern": host(valid + " let flags = projected; ({ pinned: flags.showTest } = o);"),
            "alias-object-assign": host(valid + " const flags = projected; Object.assign(flags, overrides);"),
            "memo-early-return": host(
                f"const projected = useMemo(() => {{ if (forced) return {{ showTest: true }}; return {call}; }}, []);"),
        }.items()], credited=False)

    def test_projection_forwarded_to_a_private_component(self):
        def host(mounts="<Child projected={projected} />", head="function Child({ projected })", extra=""):
            return f'''import {{ projectTestMenu, MENU_TEST }} from "./test-menu-placements";
{head} {{ return projected.showTest && <button data-ui-placement={{MENU_TEST}} onClick={{run}} />; }}
export function Parent() {{ const projected = projectTestMenu(undefined, "regular"); return <div>{mounts}</div>; }}
{extra}
'''
        control = "button data-ui-placement=MENU_TEST"
        self.assertFalse([f for f in self._menu_failures(host()) if control in f])
        for name, source in {
            "other-object": host("<Child projected={{ showTest: true }} />"),
            "second-mount": host("<><Child projected={projected} /><Child projected={{ showTest: true }} /></>"),
            "unknown-props": host("<Child projected={projected} {...rest} />"),
            "exported": host(head="export function Child({ projected })"),
            "escapes": host(extra="export const Alias = Child;"),
            "visible-default": host(head="function Child({ projected = { showTest: true } })"),
            "alias-write": host().replace("{ return projected", "{ const flags = projected; flags.showTest = true; return projected"),
        }.items():
            with self.subTest(shape=name):
                self.assertTrue([f for f in self._menu_failures(source) if control in f])

    def test_menu_field_belongs_to_the_called_builder_and_starts_hidden(self):
        host = self._menu_host(self._spread("projected.showTest", self._menu_object()))
        fallback = "const FALLBACK = {{ showTest: {}, showOther: false }};"
        early = "if (!placements) return FALLBACK;"
        self._assert_wrapper([(name, host, self._menu_binding(**binding)) for name, binding in {
            "pinned": {"gate": 'vis.get(MENU_TEST) === "pinned"'},
            "more": {"gate": 'vis.get(MENU_TEST) === "more"'},
            "more-or-pinned": {"gate": 'vis.get(MENU_TEST) === "more" || vis.get(MENU_TEST) === "pinned"'},
            "default-hidden": {"gate": '(vis.get(MENU_TEST) ?? "hidden") !== "hidden"'},
            "hidden-fallback": {"early": early, "extra": fallback.format("false")},
        }.items()], credited=True)
        cases = [(name, host, self._menu_binding(**binding)) for name, binding in {
            "equals-hidden": {"gate": 'vis.get(MENU_TEST) === "hidden"'},
            "not-more": {"gate": 'vis.get(MENU_TEST) !== "more"'},
            "mixed-constants": {"gate": 'vis.get(MENU_TEST) === "more" || vis.get(MENU_OTHER) === "pinned"'},
            "default-pinned": {"gate": '(vis.get(MENU_TEST) ?? "pinned") !== "hidden"'},
            "visible-fallback": {"early": early, "extra": fallback.format("true")},
            "mutated-fallback": {"early": early, "extra": fallback.format("false") + " FALLBACK.showTest = true;"},
            "unknown-fallback": {"early": "if (!placements) return fallback();"},
            "trailing-spread": {"after": "...overrides,"},
            "trailing-computed": {"after": '["showTest"]: true,'},
            "shadowed-constant": {"early": "const MENU_TEST = MENU_OTHER;"},
        }.items()]
        preview = self._menu_host(
            self._spread("projected.showTest", self._menu_object()), init="const projected = projectPreview();",
            import_line='import { projectTestMenu, projectPreview, MENU_TEST } from "./test-menu-placements";')
        cases.append(("other-builder", preview, self._menu_binding(
            extra="export function projectPreview() { return { showTest: true }; }")))
        self._assert_wrapper(cases, credited=False)

    def test_menu_object_names_its_entry_in_placement_id_only(self):
        dom = '"data-ui-placement": MENU_TEST,'
        objects = {
            "unlisted-id": self._menu_object().replace("placementId: MENU_TEST,", dom + ' placementId: "unlisted",'),
            "missing-id": self._menu_object().replace("placementId: MENU_TEST,", dom),
            "both": self._menu_object().replace("placementId: MENU_TEST,", dom + " placementId: MENU_TEST,"),
        }
        self._assert_wrapper([(name, self._menu_host(self._spread("projected.showTest", item)), None)
                              for name, item in objects.items()], credited=False)
        pushed = self._menu_host(f"const items = []; if (projected.showTest) items.push({objects['unlisted-id']});")
        self.assertTrue(self._menu_failures(pushed))

    def test_uncredited_mount_still_occupies_its_entry(self):
        item = self._menu_object(key="old")
        spread = "items.push(" + self._spread("projected.showTest", self._menu_object())[len("const items = ["):-2] + ");"
        renamed = 'import { projectTestMenu, MENU_TEST, MENU_TEST as RENAMED } from "./test-menu-placements";'
        self.assertEqual(self._menu_failures(self._menu_host("const items = []; " + spread)), [])
        self._assert_wrapper([(name, self._menu_host("const items = []; " + old + " " + spread, import_line=line), None)
                              for name, old, line in (
            ("strict-true", f"if (projected.showTest === true) items.push({item});", None),
            ("alias", f"const copy = projected; if (copy.showTest) items.push({item});", None),
            ("bracket", f'if (projected.visibility[MENU_TEST] !== "hidden") items.push({item});', None),
            ("ungated", f"items.push({item});", None),
            ("string-id", f"items.push({item.replace('MENU_TEST', chr(34) + self.MENU_ENTRY + chr(34))});", None),
            ("renamed-import", f"items.push({item.replace('MENU_TEST', 'RENAMED')});", renamed),
            ("jsx-string-id", f'log(<button data-ui-placement="{self.MENU_ENTRY}" onClick={{run}} />);', None),
        )], credited=False)

    def test_select_occupies_its_entry_once_however_many_options_it_has(self):
        def host(const, body=""):
            return self._menu_host(
                f"const picker = projected.{'showTest' if const == 'MENU_TEST' else 'showOther'} && "
                f"<select data-ui-placement={{{const}}} onChange={{pick}}>"
                '<option value="">None</option><option value="all">All</option>'
                "{rows.map((row) => <option key={row.id} value={row.id}>{row.name}</option>)}</select>;\n" + body)
        spread = self._spread("projected.showTest", self._menu_object())
        self.assertEqual(self._menu_failures(host("MENU_TEST")), [])
        self._assert_wrapper([("other-entry", host("MENU_OTHER", spread), None),
                              ("no-select", self._menu_host(spread), None)], credited=True)
        self._assert_wrapper([
            ("same-entry", host("MENU_TEST", spread), None),
            ("string-id", host("MENU_TEST", spread).replace(
                "data-ui-placement={MENU_TEST}", f'data-ui-placement="{self.MENU_ENTRY}"'), None)], credited=False)

    def test_menu_spread_with_an_uncredited_object_is_still_reported(self):
        mixed = self._menu_host(
            'const items = [...(projected.showTest ? ['
            + self._menu_object()
            + ', { key: "plain", label: "Plain", onSelect: () => {} }] : [])];')
        failures = self._menu_failures(mixed)
        # The spread wrapper and the key-only object are both findings; the registered
        # object inside the same spread is credited.
        self.assertEqual(len(failures), 2, failures)
        self.assertTrue(any("permanent item items" in item for item in failures), failures)
        self.assertTrue(any("key=plain" in item for item in failures), failures)

    def test_menu_key_only_and_unregistered_entries_are_reported(self):
        key_only = self._menu_host(
            'const items = [{ key: "only", label: "Only", onSelect: () => {} }];')
        self.assertTrue(self._menu_failures(key_only))
        unregistered = self._menu_host(
            self._spread("projected.showTest", self._menu_object()))
        self.assertTrue(self._menu_failures(unregistered, facts=self._menu_facts(entries=())))

    def test_menu_duplicate_identical_push_mount_still_fails(self):
        obj = self._menu_object()
        host = self._menu_host(
            'const items = [];\nif (projected.showTest) {\n'
            f'  items.push({obj});\n  items.push({obj});\n}}')
        failures = self._menu_failures(host)
        self.assertEqual(len(failures), 1, failures)
        self.assertIn("action id=" + self.MENU_ENTRY, failures[0], failures)

    def test_menu_projection_credit_rejects_bad_binding_gate_host_and_alias(self):
        obj = self._menu_object()
        cases = {
            "borrowed-dot-gate": self._menu_host(
                'const items = [];\nif (projected.showOther) {\n'
                f'  items.push({obj});\n}}'),
            "binding-not-hidden": self._menu_host(
                self._spread("projected.showTest", obj)),
            "host-not-registered": self._menu_host(
                self._spread("projected.showTest", obj)),
            "negated-dot-gate": self._menu_host(
                'const items = [];\nif (!projected.showTest) {\n'
                f'  items.push({obj});\n}}'),
            "no-condition": self._menu_host(
                f'const items = [];\nitems.push({obj});'),
            "missing-import": self._menu_host(
                self._spread("projected.showTest", obj),
                import_line='import { projectTestMenu } from "./test-menu-placements";'),
            "missing-binding-module": self._menu_host(
                self._spread("projected.showTest", obj),
                import_line='import { projectTestMenu, MENU_TEST } from "./missing-menu-placements";'),
            "renamed-import": self._menu_host(
                self._spread("projected.showTest", obj),
                import_line='import { projectTestMenu, MENU_OTHER as MENU_TEST } from "./test-menu-placements";'),
            "shadowed-constant": self._menu_host(
                self._spread("projected.showTest", obj),
                init='const projected = projectTestMenu(undefined, "regular");'
                     ' const MENU_TEST = "core/agents.row-missing";'),
        }
        facts = self._menu_facts()
        for name, host in cases.items():
            with self.subTest(shape=name):
                if name == "binding-not-hidden":
                    binding = self._menu_binding(test_default="more")
                    failures = self._menu_failures(host, binding=binding, facts=facts)
                elif name == "host-not-registered":
                    failures = self._menu_failures(
                        host, facts=self._menu_facts(host="web/src/views/OtherHost.tsx"))
                elif name == "missing-binding-module":
                    failures = self._menu_failures(host, binding="export {};")
                else:
                    failures = self._menu_failures(host, facts=facts)
                self.assertTrue(failures, name)

    def test_sidebar_display_menu_path_is_not_filename_special_cased(self):
        # The builder is generic; the real SidebarDisplayMenus host is not in the
        # registry migratedHosts, so it must not be accepted by path name alone.
        host = self._menu_host(self._spread("projected.showTest", self._menu_object()))
        failures = self._menu_failures(
            host, host_path=self.MENU_SIDEBAR_HOST, facts=self._menu_facts(host=self.MENU_HOST))
        self.assertTrue(failures, failures)

    def test_component_with_only_atomic_actions_is_not_a_new_control(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        # Same-file component whose only non-mount action is the atomic retry target:
        # the imported-child path already ignored this; the direct mount path must agree.
        path = "web/src/views/assistant/DetailBody.tsx"
        source = '''export function DetailBody({ failed, retry }) {
  if (!failed) return <div>ok</div>;
  return <Button icon="retry" onClick={retry}>Retry</Button>;
}
export function DetailDialog({ taskId }) {
  return <Dialog open={!!taskId}>{taskId && <DetailBody taskId={taskId} />}</Dialog>;
}
'''
        old, _ = guard.page_entries({}, self.parse, owners, catalog)
        new, _ = guard.page_entries({path: source}, self.parse, owners, catalog)
        self.assertEqual(guard.violations(old, new), [])
        # A non-atomic action inside the same component still counts.
        source_action = source.replace("onClick={retry}", "onClick={() => publish()}")
        new, _ = guard.page_entries({path: source_action}, self.parse, owners, catalog)
        self.assertTrue(guard.violations(old, new))

    def test_windowed_rows_layout_helper_is_not_a_control_or_feed(self):
        # Wrapping an existing list in the real WindowedRows virtualizer draws no control
        # or action feed of its own (#35650).
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = "web/src/views/agents/AgentsDirectory.tsx"
        windowed_source = (ROOT / guard.WINDOWED_ROWS).read_text(encoding="utf-8")

        def read_windowed(paths):
            return {guard.WINDOWED_ROWS: windowed_source} if guard.WINDOWED_ROWS in paths else {}

        before = '''export function AgentsDirectory({ filtered, openSession }) {
  return filtered.length ? (
    <ul>
      {filtered.map((s) => <li key={s.id}><a href={s.href} onClick={() => openSession(s)}>{s.title}</a></li>)}
    </ul>
  ) : null;
}
'''
        after = '''import { WindowedRows } from "../WindowedRows";
export function AgentsDirectory({ filtered, activeKey, openSession }) {
  return filtered.length ? (
    <ul>
      <WindowedRows
        items={filtered}
        holds={(s) => s.id === activeKey}
        render={(s) => <li key={s.id}><a href={s.href} onClick={() => openSession(s)}>{s.title}</a></li>}
      />
    </ul>
  ) : null;
}
'''
        old, _ = guard.page_entries({host: before}, self.parse, owners, catalog)
        new, _ = guard.page_entries({host: after}, self.parse, owners, catalog, read=read_windowed, previous={host: before})
        self.assertEqual(guard.violations(old, new), [])

        # A local alias of the real WindowedRows export is also recognized.
        aliased = after.replace("import { WindowedRows }", "import { WindowedRows as VirtualList }").replace(
            "<WindowedRows", "<VirtualList")
        new_aliased, _ = guard.page_entries(
            {host: aliased}, self.parse, owners, catalog, read=read_windowed, previous={host: before})
        self.assertEqual(guard.violations(old, new_aliased), [])

        # A real control added inside WindowedRows' render callback is still caught.
        with_button = after.replace(
            "{s.title}</a></li>",
            '{s.title}</a><Button onClick={() => launch(s)}>Run</Button></li>')
        new_btn, _ = guard.page_entries(
            {host: with_button}, self.parse, owners, catalog, read=read_windowed, previous={host: before})
        failures = guard.violations(old, new_btn)
        self.assertTrue(any("launch" in f for f in failures), failures)

    def test_windowed_rows_exemption_stays_strict_against_spoofs_and_real_feeds(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = "web/src/views/agents/AgentsDirectory.tsx"
        windowed_source = (ROOT / guard.WINDOWED_ROWS).read_text(encoding="utf-8")
        before = 'export function AgentsDirectory({ filtered }) { return <ul>{filtered.map((s) => <li key={s.id}>{s.title}</li>)}</ul>; }\n'
        old, _ = guard.page_entries({host: before}, self.parse, owners, catalog)

        def check_after(after, extra_files=None):
            tree = {guard.WINDOWED_ROWS: windowed_source, **(extra_files or {})}
            read = lambda paths: {p: tree[p] for p in paths if p in tree}
            new, _ = guard.page_entries({host: after}, self.parse, owners, catalog, read=read, previous={host: before})
            return guard.violations(old, new)

        # Real components taking an `items` feed still fail.
        menu_after = ('import { Menu } from "../../ui/Menu";\n'
                      'export function AgentsDirectory({ filtered, menuItems }) {\n'
                      '  return <div><Menu items={menuItems} /><ul>{filtered.map((s) => <li key={s.id}>{s.title}</li>)}</ul></div>;\n'
                      '}\n')
        failures = check_after(menu_after)
        self.assertTrue(any("feed items menuItems" in f for f in failures), failures)

        # A local component named WindowedRows cannot bypass the control or feed check.
        local_spoof = ('function WindowedRows({ items }) { return <button onClick={() => launch()}>Go</button>; }\n'
                       'export function AgentsDirectory({ filtered }) { return <WindowedRows items={filtered} />; }\n')
        failures = check_after(local_spoof)
        self.assertTrue(any("control WindowedRows" in f for f in failures), failures)
        self.assertTrue(any("feed items filtered" in f for f in failures), failures)

        # An unrelated module exporting WindowedRows cannot bypass the control or feed check.
        fake_path = "web/src/views/agents/FakeWindowedRows.tsx"
        fake_import = ('import { WindowedRows } from "./FakeWindowedRows";\n'
                       'export function AgentsDirectory({ filtered }) { return <WindowedRows items={filtered} />; }\n')
        failures = check_after(
            fake_import,
            {fake_path: 'export function WindowedRows({ items }) { return <button onClick={() => launch()}>Go</button>; }\n'})
        self.assertTrue(any("control WindowedRows" in f for f in failures), failures)
        self.assertTrue(any("feed items filtered" in f for f in failures), failures)

        # Action feed props other than `items` and interactive handlers on WindowedRows still fail.
        action_prop = ('import { WindowedRows } from "../WindowedRows";\n'
                       'export function AgentsDirectory({ filtered, extraActions }) {\n'
                       '  return <WindowedRows items={filtered} actions={extraActions} render={(s) => <li key={s.id}>{s.title}</li>} />;\n'
                       '}\n')
        failures = check_after(action_prop)
        self.assertTrue(any("feed actions extraActions" in f for f in failures), failures)

        click_prop = ('import { WindowedRows } from "../WindowedRows";\n'
                      'export function AgentsDirectory({ filtered }) {\n'
                      '  return <WindowedRows items={filtered} onClick={() => launch()} render={(s) => <li key={s.id}>{s.title}</li>} />;\n'
                      '}\n')
        failures = check_after(click_prop)
        self.assertTrue(any("launch" in f for f in failures), failures)

        # A real control or actionable item smuggled into WindowedRows.tsx itself still fails.
        smuggled_btn = windowed_source.replace(
            "return <FoldMissed.Provider value={region}>{out}</FoldMissed.Provider>;",
            "return <FoldMissed.Provider value={region}><button onClick={() => launch()}>Sneak</button>{out}</FoldMissed.Provider>;")
        valid_caller = ('import { WindowedRows } from "../WindowedRows";\n'
                        'export function AgentsDirectory({ filtered }) {\n'
                        '  return <WindowedRows items={filtered} render={(s) => <li key={s.id}>{s.title}</li>} />;\n'
                        '}\n')
        failures = check_after(valid_caller, {guard.WINDOWED_ROWS: smuggled_btn})
        self.assertTrue(any("control WindowedRows" in f for f in failures), failures)

        smuggled_out = windowed_source.replace(
            "if (!long) out.push(...items.map(render));",
            'if (!long) { out.push(...items.map(render)); out.push({ id: "sneak", onClick: launch }); }')
        failures = check_after(valid_caller, {guard.WINDOWED_ROWS: smuggled_out})
        self.assertTrue(any("control WindowedRows" in f for f in failures), failures)

    def test_windowed_rows_shadowed_bindings_still_report_control_and_feed(self):
        # A lexical or hoisted binding that shadows an imported WindowedRows (or its alias)
        # is not the real layout helper and must still trigger both control and feed findings.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = "web/src/views/agents/AgentsDirectory.tsx"
        windowed_source = (ROOT / guard.WINDOWED_ROWS).read_text(encoding="utf-8")
        before = 'export function AgentsDirectory({ filtered }) { return <ul>{filtered.map((s) => <li key={s.id}>{s.title}</li>)}</ul>; }\n'
        old, _ = guard.page_entries({host: before}, self.parse, owners, catalog)

        def read_windowed(paths):
            return {guard.WINDOWED_ROWS: windowed_source} if guard.WINDOWED_ROWS in paths else {}

        shadowed_cases = (
            ("destructured param alias", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ Rows, filtered }) { return <Rows items={filtered} />; }\n'),
            ("destructured param direct", "WindowedRows",
             'import { WindowedRows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ WindowedRows, filtered }) { return <WindowedRows items={filtered} />; }\n'),
            ("nested destructured param", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ ui: { list: [Rows] }, filtered }) { return <Rows items={filtered} />; }\n'),
            ("arrow parameter", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered, list }) {\n'
             '  const render = (Rows) => <Rows items={filtered} />;\n'
             '  return render(list);\n'
             '}\n'),
            ("local const", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered, list }) {\n'
             '  const Rows = list;\n'
             '  return <Rows items={filtered} />;\n'
             '}\n'),
            ("local destructured const", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered, ui }) {\n'
             '  const { list: Rows } = ui;\n'
             '  return <Rows items={filtered} />;\n'
             '}\n'),
            ("hoisted var in sibling block", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered, flag, list }) {\n'
             '  if (flag) { var Rows = list; }\n'
             '  return <Rows items={filtered} />;\n'
             '}\n'),
            ("nested function declaration", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered }) {\n'
             '  function Rows({ items }) { return <div>{items.length}</div>; }\n'
             '  return <Rows items={filtered} />;\n'
             '}\n'),
            ("nested class declaration", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered }) {\n'
             '  class Rows { render() { return null; } }\n'
             '  return <Rows items={filtered} />;\n'
             '}\n'),
            ("catch binding", "Rows",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered }) {\n'
             '  try { return null; } catch (Rows) { return <Rows items={filtered} />; }\n'
             '}\n'),
        )
        for label, tag, after in shadowed_cases:
            with self.subTest(case=label):
                new, _ = guard.page_entries(
                    {host: after}, self.parse, owners, catalog, read=read_windowed, previous={host: before})
                failures = guard.violations(old, new)
                self.assertTrue(any(f"control {tag}" in f for f in failures), failures)
                self.assertTrue(any("feed items filtered" in f for f in failures), failures)

        # Introducing shadowing on an existing unshadowed WindowedRows mount must also fail.
        unshadowed_before = (
            'import { WindowedRows as Rows } from "../WindowedRows";\n'
            'export function AgentsDirectory({ filtered }) {\n'
            '  return <ul><Rows items={filtered} render={(s) => <li key={s.id}>{s.title}</li>} /></ul>;\n'
            '}\n')
        shadowed_after = (
            'import { WindowedRows as Rows } from "../WindowedRows";\n'
            'export function AgentsDirectory({ Rows, filtered }) {\n'
            '  return <ul><Rows items={filtered} render={(s) => <li key={s.id}>{s.title}</li>} /></ul>;\n'
            '}\n')
        old_u, _ = guard.page_entries({host: unshadowed_before}, self.parse, owners, catalog)
        new_s, _ = guard.page_entries(
            {host: shadowed_after}, self.parse, owners, catalog, read=read_windowed, previous={host: unshadowed_before})
        failures = guard.violations(old_u, new_s)
        self.assertTrue(any("control Rows" in f for f in failures), failures)
        self.assertTrue(any("feed items filtered" in f for f in failures), failures)

        # Non-shadowing uses (renamed destructured property key, sibling block const, nested render param)
        # must still pass cleanly.
        unshadowed_cases = (
            ("renamed property key",
             'import { WindowedRows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ WindowedRows: custom, filtered }) {\n'
             '  return <ul><WindowedRows items={filtered} render={(s) => <li key={s.id}>{custom ? s.title : s.title}</li>} /></ul>;\n'
             '}\n'),
            ("sibling block const",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered, flag }) {\n'
             '  if (flag) { const Rows = null; void Rows; }\n'
             '  return <ul><Rows items={filtered} render={(s) => <li key={s.id}>{s.title}</li>} /></ul>;\n'
             '}\n'),
            ("inner render callback param",
             'import { WindowedRows as Rows } from "../WindowedRows";\n'
             'export function AgentsDirectory({ filtered }) {\n'
             '  return <ul><Rows items={filtered} render={(Rows) => <li key={Rows.id}>{Rows.title}</li>} /></ul>;\n'
             '}\n'),
        )
        for label, after in unshadowed_cases:
            with self.subTest(unshadowed=label):
                new, _ = guard.page_entries(
                    {host: after}, self.parse, owners, catalog, read=read_windowed, previous={host: before})
                self.assertEqual(guard.violations(old, new), [])

    def test_registered_conversation_host_uses_shell_only_atomic_rule(self):
        # A slot-registered conversation host such as MessageStream is a managed core shell host:
        # the broad callback-name exemption must not hide a retry action, either directly or through
        # a same-file or imported child component. Only close/dismiss stay name-atomic there.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = "web/src/views/shell/chat/MessageStream.tsx"
        ordinary = "web/src/views/assistant/DetailBody.tsx"

        def violations_for(path, source, read=None):
            old, _ = guard.page_entries({}, self.parse, owners, catalog, read=read)
            new, _ = guard.page_entries({path: source}, self.parse, owners, catalog, read=read)
            return guard.violations(old, new)

        direct_retry = 'export function MessageStream({ onRetry }) {\n  return <Button onClick={onRetry}>Retry</Button>;\n}\n'
        failures = violations_for(host, direct_retry)
        self.assertTrue(any("onRetry" in f for f in failures), failures)

        # A retry owned by a same-file local component reached through a mount is a sub-action too.
        local_child = (
            'function RetryBar({ onRetry }) {\n  return <Button onClick={onRetry}>Retry</Button>;\n}\n'
            'export function MessageStream() {\n  return <div><RetryBar /></div>;\n}\n')
        self.assertTrue(violations_for(host, local_child))

        # The imported-child reachability check must apply the same narrow rule to the managed host.
        child = "web/src/views/chat/RetryControl.tsx"
        imported = ('import { RetryControl } from "../../chat/RetryControl";\n'
                    'export function MessageStream() { return <RetryControl />; }\n')
        child_retry = 'export function RetryControl({ onRetry }) {\n  return <Button onClick={onRetry}>Retry</Button>;\n}\n'

        def read_retry(paths):
            return {child: child_retry} if child in paths else {}

        failures = violations_for(host, imported, read=read_retry)
        self.assertTrue(any("RetryControl" in f for f in failures), failures)

        # close/dismiss remain the sole name-atomic operations inside the managed host.
        direct_close = 'export function MessageStream({ onClose }) {\n  return <Button onClick={onClose}>Close</Button>;\n}\n'
        self.assertEqual(violations_for(host, direct_close), [])
        child_close = 'export function RetryControl({ onDismiss }) {\n  return <Button onClick={onDismiss}>Dismiss</Button>;\n}\n'

        def read_close(paths):
            return {child: child_close} if child in paths else {}

        self.assertEqual(violations_for(host, imported, read=read_close), [])

        # An ordinary unregistered page keeps the broad verb-name exemption for retry.
        ordinary_retry = 'export function DetailBody({ retry }) {\n  return <Button onClick={retry}>Retry</Button>;\n}\n'
        self.assertEqual(violations_for(ordinary, ordinary_retry), [])

    def test_options_of_credentialed_select_are_enumeration_data(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        binding = '''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_TYPE_FILTER = "core/usage.task-outcomes.type-filter";
export const taskOutcomesPlacementBinding = {
  region: TASK_OUTCOMES_REGION,
  entries: { [TASK_OUTCOMES_TYPE_FILTER]: { defaultVisibility: "hidden" } },
} as const;
export function projectTaskOutcomes() {
  return { typeFilterVisible: visById.get(TASK_OUTCOMES_TYPE_FILTER) !== "hidden" };
}
'''
        host = '''import { projectTaskOutcomes, TASK_OUTCOMES_TYPE_FILTER } from "./task-outcomes-placements";
export function TypeSelect({ types, value, onChange }) {
  const projected = projectTaskOutcomes();
  return projected.typeFilterVisible ? (
    <select value={value} data-ui-placement={TASK_OUTCOMES_TYPE_FILTER} onChange={(e) => onChange(e.target.value)}>
      <option value="all">All</option>
      {types.map((ty) => <option key={ty} value={ty}>{ty}</option>)}
    </select>
  ) : null;
}
'''
        files = {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}
        facts = self._projection_facts(entry="core/usage.task-outcomes.type-filter")
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertEqual(guard.violations([], new), [])
        # An option carrying its own handler is an independent control, not enumeration data.
        hostile = host.replace('<option value="all">All</option>',
                               '<option value="all" onClick={() => publish()}>All</option>')
        files = {self.PROJECTION_HOST: hostile, self.PROJECTION_BINDING: binding}
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations([], new))

    def test_projection_facts_correlate_registry_with_go_defaults(self):
        registry = '''export const WEB_UI_PLACEMENT_REGISTRY = {
  "shell.usage": [
    {
      ...items("core/usage.task-outcomes",
        "core/usage.task-outcomes.filters", "core/usage.task-outcomes.open-detail"),
      migratedHosts: ["web/src/views/assistant/TokenUsagePage.tsx"],
    },
  ],
} as const;'''
        from ui_governance.parity import Default
        go = {("core/usage.task-outcomes", "core/usage.task-outcomes.filters"): Default(True, "hidden"),
              ("core/usage.task-outcomes", "core/usage.task-outcomes.open-detail"): Default(True, "hidden")}
        facts = guard.projection_facts(registry, go)
        self.assertEqual(facts["core/usage.task-outcomes.filters"]["hidden"], True)
        self.assertIn("web/src/views/assistant/TokenUsagePage.tsx",
                      facts["core/usage.task-outcomes.filters"]["hosts"])
        self.assertNotIn("approved", facts["core/usage.task-outcomes.filters"])
        # A pinned default the trusted budget covers is labeled budget-covered; the fact map has no approval channel.
        from ui_governance.parity import Key
        region, filters = ("core/usage.task-outcomes", "core/usage.task-outcomes.filters")
        go[(region, filters)] = Default(True, "pinned")
        budget_entries = frozenset({(region, filters)})
        facts = guard.projection_facts(registry, go, None, budget_entries)
        self.assertEqual((facts[filters]["hidden"], facts[filters]["default"], facts[filters]["budget"]),
                         (False, "pinned", True))

    def test_declared_script_owners_have_live_actions(self):
        from test_ui_binding_anchors import NON_SURFACE_BINDING_ANCHORS, binding_anchor_is_live

        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        for path, roles in catalog.roles.items():
            if slots.native_source(path) or not path.endswith(guard.discovery.SCRIPTS):
                continue
            with self.subTest(path=path):
                source = (ROOT / path).read_text(encoding="utf-8")
                entries, filters = guard.page_entries({path: source}, self.parse, owners, catalog)
                surfaces = {entry.surface for entry in entries}
                # Message renderers can compose content without owning an action. Require a real JSX mount.
                parsed_entries = self.parse(path, source)["entries"]
                mounts = {e["owner"] for e in parsed_entries if e["kind"] == "mount"} | {
                    e["local"] for e in parsed_entries if e["kind"] == "mount" and e.get("local")
                }
                for name in set.union(*roles.values()):
                    if (path, name) in RETIRED_COMPOSER_ESSENTIALS:
                        # The parser intentionally retired this essential pin before the catalog
                        # entry is removed; assert the token stays gone so a stale pin cannot revive it.
                        self.assertFalse(any(value.startswith(name + ":essential ") for _, value in filters), name)
                        continue
                    root = catalog.root_hosts.get(path, {})
                    module = catalog.module_hosts.get(path, {})
                    if name in module.get("bindings", ()):
                        self.assertTrue(any(e.identity == name and e.registered for e in entries) or
                                        any(value.startswith(name + ":module binding ") for _, value in filters), name)
                    elif name in module.get("builders", ()) or name in module.get("containers", ()):
                        self.assertIn((path, name + ":module host"), filters)
                    elif name in root.get("builders", ()):
                        self.assertTrue(any(value.startswith(name + ":root ") for _, value in filters), name)
                    elif name in root.get("bindings", ()):
                        self.assertTrue(any(e.identity == name and e.registered and "root-overlays" in e.surface
                                            for e in entries), name)
                    elif name in root.get("containers", ()):
                        location = catalog.location(path, name)
                        self.assertTrue(
                            location in surfaces
                            or any("root-overlays" in e.surface for e in entries),
                            f"{location} not live in {surfaces}",
                        )
                    elif name in catalog.essential_controls.get(path, {}):
                        self.assertTrue(any(value.startswith(name + ":essential ") for _, value in filters), name)
                    elif name in catalog.composer_hosts.get(path, ()) and len(catalog.locations[path, name]) == 1:
                        self.assertTrue(catalog.location(path, name) in surfaces or name in mounts or
                                        any(value.startswith(name + ":") for _, value in filters), name)
                    elif name in catalog.message_hosts.get(path, ()):
                        self.assertIn(name, mounts)
                    elif path in (
                        chat_path("message-action-model.ts"),
                        chat_path("message-display-mode.ts"),
                        "web/src/lib/turns.ts",
                    ):
                        # A projection can own an authorization check without rendering a control.
                        self.assertTrue(any(value.startswith(name + ":") for _, value in filters), name)
                    elif path in (
                        "web/src/lib/extension-conversation-placement.ts",
                        "web/src/lib/labs-extension-conversation.ts",
                        "web/src/views/link/link-routing-placements.ts",
                    ):
                        # Placement/Labs configuration sources export typed hooks/sources used by host views
                        # without rendering JSX directly.
                        self.assertRegex(source, rf"\bexport\s+(?:const|function)\s+{re.escape(name)}\b")
                    elif path == "web/src/views/extensions/ExtensionSlots.tsx" and name in (
                        "conversationBindingReady",
                        "discussionPlacement",
                    ):
                        self.assertTrue(binding_anchor_is_live(source, name), name)
                    else:
                        location = catalog.location(path, name)
                        if (location not in surfaces
                                and (path, name) in NON_SURFACE_BINDING_ANCHORS
                                and binding_anchor_is_live(source, name)):
                            # Explicitly classified handler/resolver anchors have no JSX/DOM
                            # surface; a declaration plus a value reference is their liveness proof.
                            continue
                        self.assertIn(location, surfaces)

    def test_declared_row_builder_push_descriptors_keep_live_surface(self):
        # #39480: a builder assembled with `items.push({key, title})` row
        # descriptors must still trace to the declared row-actions builder, not
        # only an array literal of `.map()` spreads.
        path = "web/src/views/SidebarRowHoverCard.tsx"
        source = """
function Progress({ tasks }) {
  const items = [];
  for (const task of tasks) {
    items.push({ key: task.id, title: task.title, state: "working" });
  }
  items.push({ unrelated: true });
  return <ul>{items.map((item) => <li key={item.key}>{item.title}</li>)}</ul>;
}
"""
        catalog = slots.local()
        owners = guard.discovery.Ownership(
            (ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        entries, _ = guard.page_entries({path: source}, self.parse, owners, catalog)
        item_entries = [entry for entry in entries if entry.identity.startswith("item items")]
        self.assertEqual(
            {"web/row-actions/react/builders/items"},
            {entry.surface for entry in item_entries},
        )
        # Plain objects without a stable row identity/label are not row descriptors.
        self.assertEqual(1, len(item_entries))

    def test_row_descriptor_push_does_not_double_count_action_objects(self):
        # Follow-up to #41074 (Refs #39480): descriptors already credited by the
        # object-literal branch (carrying action fields such as onSelect, onClick,
        # href, or role) must only be counted once, while plain stable row
        # descriptors (`{ key, title, state }`) still trace to builders/items.
        for label, field_expr in (
            ("onSelect", "onSelect: () => openDialog()"),
            ("onClick", "onClick: () => runAction()"),
            ("href", 'href: "/tasks"'),
            ("role", 'role: "menuitem"'),
        ):
            with self.subTest(action_field=label):
                path = "web/src/views/inbox/InboxList.tsx"
                source = f"""
function rowMenu() {{
  const items = [
    {{ key: "initial", label: "Initial", {field_expr} }},
  ];
  items.push({{ key: "pushed", label: "Pushed", {field_expr} }});
  return items;
}}
"""
                parsed = self.parse(path, source)
                item_entries = [entry for entry in parsed["entries"] if entry["kind"] == "item items"]
                self.assertEqual(2, len(item_entries), item_entries)
                self.assertEqual(["key=initial", "key=pushed"], [entry["id"] for entry in item_entries])
                self.assertEqual(["items", "rowMenu"], [entry["owner"] for entry in item_entries])

        # Mixed builder: an action descriptor is counted once by the object-literal
        # branch, and a plain `{ key, title, state }` row descriptor is counted once
        # and attributed to web/row-actions/react/builders/items.
        path = "web/src/views/SidebarRowHoverCard.tsx"
        source = """
function Progress({ tasks }) {
  const items = [];
  items.push({ key: "act", label: "Open", onSelect: () => openTask() });
  for (const task of tasks) {
    items.push({ key: task.id, title: task.title, state: "working" });
  }
  return <ul>{items.map((item) => <li key={item.key}>{item.title}</li>)}</ul>;
}
"""
        parsed = self.parse(path, source)
        raw_items = [entry for entry in parsed["entries"] if entry["kind"] == "item items"]
        self.assertEqual(2, len(raw_items), raw_items)
        self.assertEqual(
            [("key=act", "Progress"), ("key=task.id", "items")],
            [(entry["id"], entry["owner"]) for entry in raw_items],
        )
        catalog = slots.local()
        owners = guard.discovery.Ownership(
            (ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        entries, _ = guard.page_entries({path: source}, self.parse, owners, catalog)
        item_entries = [entry for entry in entries if entry.identity.startswith("item items")]
        self.assertEqual(2, len(item_entries), item_entries)
        plain_entries = [entry for entry in item_entries if "key=task.id" in entry.identity]
        self.assertEqual(1, len(plain_entries))
        self.assertEqual("web/row-actions/react/builders/items", plain_entries[0].surface)

    def test_message_marks_cannot_borrow_a_placement_or_disguise_a_badge_as_prose(self):
        for path in ("web/src/ui/MessageBody.tsx", "web/src/views/shell/chat/MessageStream.tsx"):
            before = {path: 'const Note = () => <span>Example</span>'}
            for attr in ('data-badge="new"', 'role="status"', 'placementId={MESSAGE_ANSWER_BODY}'):
                with self.subTest(path=path, attr=attr):
                    self.assertTrue(self.page_diff(before, {path: before[path].replace("<span>", f"<span {attr}>")}))
            self.assertFalse(self.page_diff(before, {path: 'const Note = () => <em className="prose">New text</em>'}))

    def test_conversation_marks_keep_their_projection_and_multiplicity(self):
        path = "web/src/views/shell/navigation/ConversationRowDecorations.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        icon = '<Icon name="target" size={11} stroke={1.9} />'
        self.assertEqual(source.count(icon), 1)
        for replacement in (icon + icon, icon + "<PrioritySignal />"):
            with self.subTest(replacement=replacement):
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(icon, replacement)}))
        for removed in ("rowDisplay.directionBadge && ", "data-ui-placement={NAV_CONVERSATION_ROW_DIRECTION_BADGE}"):
            with self.subTest(removed=removed):
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(removed, "")}))
        restyled = source.replace(icon, '<Icon name="flag" size={14} className="new" />')
        restyled = restyled.replace('t("sidebar.direction_badge")', 't("new.label")')
        self.assertFalse(self.page_diff({path: source}, {path: restyled}))

    def test_conversation_row_callers_still_reject_bare_marks(self):
        # All Persona chats draws the sidebar's own row (#38161): a mark beside that row is still a new one
        for path, anchor in (("web/src/views/shell/navigation/SidebarRows.tsx", "{host && <span"),
                             ("web/src/views/shell/navigation/AllChatsPopover.tsx", "<SessionRow\n")):
            source = (ROOT / path).read_text(encoding="utf-8")
            self.assertEqual(source.count(anchor), 1)
            for mark in ('<Icon name="target" />', '<PrioritySignal />'):
                with self.subTest(path=path, mark=mark):
                    edited = source.replace(anchor, mark + anchor)
                    self.assertIn("conversation-row", str(self.page_diff({path: source}, {path: edited})))
            restyled = source.replace(anchor, '<span className="new" />' + anchor)
            self.assertFalse(self.page_diff({path: source}, {path: restyled}))

    def test_search_and_button_artwork_are_outside_the_conversation_row(self):
        path = "web/src/views/shell/navigation/AllChatsPopover.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        edited = source.replace('<Icon name="search"', '<Icon name="hint" /><Icon name="search"')
        edited = edited.replace('<Icon name="list"', '<Icon name="other" /><Icon name="list"')
        self.assertNotEqual(source, edited)
        self.assertFalse(self.page_diff({path: source}, {path: edited}))
        path = "web/src/views/shell/navigation/SidebarRows.tsx"
        row = '''function SessionRow() { return <a>{title}%s<button onClick={open}>%s</button></a> }
                 function NavRow() { const link = <a>%s{title}</a>; return link }'''
        icon = '<Icon name="sparkle" />'
        self.assertFalse(self.page_diff({path: row % ("", "", "")},
                                        {path: row % ("<span aria-hidden>" + icon + "</span>", icon, icon)}))

    def test_busy_follow_up_beside_stop_32579(self):
        path = SHELL_CHAT + "Composer.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        stop = "{showStop && <StopButton stopping={stopping} onStop={onStop!} />}"
        self.assertEqual(source.count(stop), 1)
        toggle = "{followUpMode && !editor && !blocked && !disabled && <FollowUpModeToggle {...followUpMode} />}"
        changed = source.replace(stop, toggle + stop)
        child = CHAT + "FollowUpModeToggle.tsx"
        self.check({HOST: header(), path: source, child: (ROOT / child).read_text(encoding="utf-8")},
                   {path: changed}, "core/composer.follow-up-mode")
        self.assertIn("FollowUpModeToggle", str(self.page_diff({path: source}, {path: changed})))

    def test_production_bindings_and_ordering_bypasses(self):
        for path, old, new, expected in (
            ("web/src/views/worktree-actions-placements.ts", "[...ordered, ...notes]",
             "[...ordered, ...items, ...notes]", "after ordering"),
            (CHAT + "message-process-blocks-placements.ts", "id === MESSAGE_ANSWER_BODY",
             "id === MESSAGE_ANSWER_BODY || id === MESSAGE_THINKING_BLOCK", "fullOrder.filter"),
            ("web/src/views/inbox/InboxBar.tsx", "onClick={menu.open}", "onClick={exportAll}", "page-toolbar"),
            ("web/src/views/inbox/InboxList.tsx", "markFromRow(it, !done)", "exportItem(it)", "row-actions"),
            ("web/src/views/shell/navigation/ConversationRowDecorations.tsx", "data-direction-indicator",
             "onClick={openDirection} data-direction-indicator", "conversation-row/react/bindings/renderConversationRowDecorations"),
            ("web/src/views/shell/navigation/SidebarRows.tsx", "{host && <span",
             "<span onClick={openDirection} />{host && <span", "row-actions/react/bindings/link"),
            ("web/src/views/shell/navigation/AllChatsPopover.tsx", "<SessionRow\n",
             "<span onClick={openDirection} /><SessionRow\n", "row-actions/react/bindings/AllChatsPopover"),
            ("web/src/views/AgentRowMenu.tsx", "onSelect: () => onRename(s)", "onSelect: null", "context-menu"),
            ("web/src/views/extensions/ExtensionPlaces.tsx", "onLinkClick(e, to)", "exportCard(e, to)", "bindings/head"),
            ("desktop/src/live.ts", 'action: "hang-up"', 'action: "share"', "liveMenu"),
            ("desktop/src/island.ts", '"pause-recording"', '"start-recording"', "LIVE_ACTIONS"),
            ("desktop/src/main.ts", "}, liveAction);", "}, dispatch);", "installTray"),
            ("browser-extension/background.js", "id: DISABLE_SITE_MENU_ID", 'id: "share"', "registerContextMenu"),
            ("browser-extension/popup.js", "saveInPageHotkeys(toggleInPageHotkeys.checked)",
             "saveOther(toggleInPageHotkeys.checked)", "toggleInPageHotkeys"),
        ):
            with self.subTest(path=path):
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                failures = self.page_diff({path: source}, {path: source.replace(old, new, 1)})
                self.assertIn(expected, str(failures))

    def test_extension_preferences_can_only_tighten(self):
        path = "browser-extension/lib/storage.js"
        for key in ("showSelectionButton", "annotateEnabled", "inPageHotkeys", "contextMenusEnabled"):
            def state(value):
                return {path: f"function readState() {{ return {{ {key}: {value} }}; }}"}
            saved = f"raw[STORAGE_KEYS.{key}]"
            enabled = state(saved + " !== false")
            opt_in = state(saved + " === true")
            with self.subTest(key=key):
                self.assertFalse(self.page_diff(enabled, opt_in))
                self.assertFalse(self.page_diff({}, opt_in))
                self.assertIn(key, str(self.page_diff(enabled, state("true"))))
                for relaxed in (enabled, state("true"), state("raw[STORAGE_KEYS.other] === true")):
                    self.assertIn(key, str(self.page_diff(opt_in, relaxed)))

    def test_popup_preference_saves_are_distinct_from_feature_actions(self):
        path = "browser-extension/popup.js"
        save = 'toggleContextMenus.addEventListener("change", () => saveContextMenusEnabled(toggleContextMenus.checked));'
        self.assertFalse(self.page_diff({}, {path: save}))
        refresh = '''toggleInPageHotkeys.addEventListener("change", async () => {
          await saveInPageHotkeys(toggleInPageHotkeys.checked);
          renderPageTools();
        });'''
        self.assertFalse(self.page_diff({}, {path: refresh}))
        for action in (save.replace("change", "click"), save.replace("saveContextMenusEnabled", "launch"),
                       save.replace(".checked", ".value"), refresh.replace("renderPageTools();", "exportAll();"),
                       refresh.replace("renderPageTools();", "if (ready) launch();")):
            self.assertTrue(self.page_diff({}, {path: action}))
        for file, code in (("content.js", 'document.createElement("button")'),
                           ("background.js", 'chrome.contextMenus.create({ id: "export" })')):
            self.assertTrue(self.page_diff({}, {"browser-extension/" + file: code}))

    def test_atomic_cosmetics_and_extracted_component_preserve_reachability(self):
        path = CHAT + "Panel.tsx"
        for action in ("confirm", "onCancel", "dismiss", "toggleExpanded", "copyText", "goBack", "retry",
                       "onSend", "stopGeneration", "onApprove", "pairDevice", "recover", "openSettings"):
            with self.subTest(action=action):
                self.assertFalse(self.page_diff({}, {path: f"const v = <button onClick={{{action}}} />"}))
        self.assertFalse(self.page_diff({}, {path: """const v = <><input value={name} onChange={edit} />
            <button onClick={() => navigator.clipboard.writeText(text)} /></>"""}))
        self.assertFalse(self.page_diff({}, {path: 'const v = <button onClick={() => copyText("constant")} />'}))
        self.assertTrue(self.page_diff({}, {path: 'const v = <button onClick={() => { launch(); clipboard.writeText(text) }} />'}))
        before = {path: 'const v = <IconButton icon="a" onClick={run} />'}
        after = {path: 'import {ExtraButton} from "./Extra"; const v = <ExtraButton />',
                 CHAT + "Extra.tsx": 'export const ExtraButton = () => <IconButton className="new" aria-label="Run" icon="b" onClick={run} />'}
        self.assertFalse(self.page_diff(before, after))
        self.assertTrue(self.page_diff(before, {**after, path: after[path].replace("<ExtraButton />", "<><ExtraButton /><ExtraButton /></>")}))

    def test_extraction_preserves_only_the_original_mount_when_callers_grow(self):
        host = CHAT + "Panel.tsx"
        other = CHAT + "Other.tsx"
        third = CHAT + "Third.tsx"
        child = CHAT + "Extra.tsx"
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))

        def diff(old_sources, new_sources):
            def read(paths, sources):
                return {path: sources[path] if path in sources else (ROOT / path).read_text(encoding="utf-8")
                        for path in paths if path in sources or (ROOT / path).is_file()}
            old, _ = guard.page_entries(old_sources, self.parse, owners, catalog,
                                        read=lambda paths: read(paths, old_sources))
            new, _ = guard.page_entries(new_sources, self.parse, owners, catalog,
                                        read=lambda paths: read(paths, new_sources), previous=old_sources)
            return "\n".join(guard.violations(old, new))

        before = {
            host: 'import { Extra } from "./Extra"; export const Panel = () => <Extra />',
            child: 'export const Extra = () => <button onClick={launch} />',
        }
        added = {
            **before,
            other: 'import { Extra } from "./Extra"; export const Other = () => <Extra />',
        }
        failures = diff(before, added)
        self.assertIn(other, failures)
        self.assertNotIn(child + ":", failures)
        self.assertNotIn(host + ":", failures)

        changed = {**added, child: added[child].replace("launch", "exportAll")}
        self.assertIn(child, diff(before, changed))

        gated = {host: 'import { Extra } from "./Extra"; export const Panel = () => ready && <Extra />',
                 child: before[child]}
        widened = {**added, host: 'import { Extra } from "./Extra"; export const Panel = () => <Extra />'}
        self.assertIn(host, diff(gated, widened))

        duplicate_base = {**added}
        duplicate_head = {
            **duplicate_base,
            third: 'import { Extra } from "./Extra"; export const Third = () => <Extra />',
        }
        self.assertIn(third, diff(duplicate_base, duplicate_head))

    def test_extract_from_a_registered_toolbar_without_changing_its_target(self):
        path = "web/src/views/inbox/InboxBar.tsx"
        button = '<IconButton icon="dots" onClick={menu.open} />'
        before = {path: 'function InboxBar() { return ' + button + ' }'}
        child = "web/src/views/inbox/Options.tsx"
        after = {path: 'import { Options } from "./Options"; function InboxBar() { return <Options /> }',
                 child: 'export function Options() { return ' + button.replace('dots', 'gear') + ' }'}
        self.assertFalse(self.page_diff(before, after))
        after[child] = after[child].replace("menu.open", "menu.export")
        self.assertTrue(self.page_diff(before, after))

    def test_replay_lazy_sibling_on_real_header_even_without_a_button(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        self.assertEqual(source.count(ANCHOR), 1)
        mount = '<Suspense fallback={null}><ChatWidthToggle /></Suspense>'
        lazy = 'const ChatWidthToggle = lazy(() => import("./ChatWidthToggle").then((m) => ({ default: m.ChatWidthToggle })));'
        self.check({HOST: source}, {
            HOST: lazy + "\n" + source.replace(ANCHOR, ANCHOR + mount),
            CHAT + "ChatWidthToggle.tsx": 'export function ChatWidthToggle() { return <span />; }',
        }, "ChatWidthToggle")

    def test_real_public_header_and_final_menu(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        for marker in ('headerSlot(Boolean(topCenter), "start")}>', '<EyebrowStack eyebrow={paneEyebrow}>',
                       ANCHOR, '{fixed.controls.has("panel-open-page") && chrome?.openPage}', '</header>'):
            with self.subTest(marker=marker):
                self.assertEqual(source.count(marker), 1)
                self.check({HOST: source}, {HOST: source.replace(marker, '<button id="extra" />' + marker)
                           if marker == '</header>' else source.replace(marker, marker + '<button id="extra" />')}, 'extra')
        for old, new in (
            ("actions={toolbar}", "actions={offeredHeaderActions}"),
            ("items={wrapHeaderMenu(items)}", "items={offeredHeaderActions}"),
            ("items={wrapHeaderMenu(items)}", "items={wrapHeaderMenu(offeredHeaderActions)}"),
        ):
            self.check({HOST: source}, {HOST: source.replace(old, new, 1)}, "unfiltered offers")
        row = '{key: "new-row", onSelect: launch}'
        for edit in (source.replace('items={wrapHeaderMenu(items)}',
                                    'items={wrapHeaderMenu(items.concat([' + row + ']))}'),
                     source.replace('const showMore =', 'items.push(' + row + '); const showMore =')):
            self.check({HOST: source}, {HOST: edit}, 'new-row')

    def test_composer_draft_projection_call_cannot_be_removed(self):
        path = CHAT + "composer-draft-placements.ts"
        composer = SHELL_CHAT + "Composer.tsx"
        source = (ROOT / composer).read_text(encoding="utf-8")
        old = "projectComposerDraftTools(composerPlacements.draftTools).showPreview"
        self.assertEqual(source.count(old), 1)
        projection = (ROOT / path).read_text(encoding="utf-8")
        before = {composer: source, path: projection}
        after = {composer: source.replace(old, "false", 1), path: projection}
        self.assertTrue(any(value.startswith("ComposerBody:projectComposerDraftTools(")
                            for _, value in self.page_diff(before, after)))

        bypass = projection.replace('visibility.get(COMPOSER_DRAFT_PREVIEW) === "pinned"', "false", 1)
        self.assertNotEqual(bypass, projection)
        self.assertTrue(any(value.startswith("projectComposerDraftTools:placement-gate:")
                            for _, value in self.page_diff(before, {composer: source, path: bypass})))

    def test_web_chat_builders_reject_new_actions_and_ignore_copy_edits(self):
        for path, marker in [
            ("web/src/views/assistant/AssistantChat.tsx", "const items: MenuItem[] = ["),
            ("web/src/views/agent-menu-layout.ts", "const places = ["),
            ("web/src/views/agent-menu-layout.ts", "const top = ["),
            (CHAT + "SessionReviewMenuItem.tsx", "const items: ReviewItem[] = ["),
            (CHAT + "TimelineHighlightsMenuItem.tsx", "const items: HighlightsItem[] = ["),
            (SHELL_CHAT + "ComposerPanel.tsx", 'const actions: Extract<Entry, { kind: "action" }>[] = ['),
        ]:
            with self.subTest(path=path, marker=marker):
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertEqual(source.count(marker), 1)
                added = source.replace(marker, marker + '{ key: "future-tool", label: "Old", onSelect: go },')
                self.check({HOST: header(), path: source}, {path: added}, "future-tool")
                self.check({HOST: header(), path: added}, {path: added.replace('label: "Old"', 'label: "New"')})

    def test_real_composer_toolbar_rejects_an_extra_control(self):
        path = SHELL_CHAT + "Composer.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        before = {HOST: header(), path: source}
        self.check(before, {path: source})
        for marker in (
            "{showStop && <StopButton stopping={stopping} onStop={onStop!} />}",
            "{inComposerLeft.map(({ id }) => slotNode(id))}",
            "{inComposerRight.map(({ id }) => slotNode(id))}",
        ):
            with self.subTest(marker=marker):
                self.assertEqual(source.count(marker), 1)
                added = source.replace(marker, marker + '<button id="future-tool" />')
                self.check(before, {path: added}, "future-tool")

    def test_inline_calls_follow_rendered_returns_and_local_helpers(self):
        for expression in (
            '(() => <button id="future-tool" />)()',
            '(function () { return <><button id="future-tool" /></>; })()',
            '(() => { const tool = <button id="future-tool" />; '
            'const render = () => tool; return <>{items.map(() => render())}</>; })()',
            '(() => { function render() { if (ready) return <button id="future-tool" />; } return render(); })()',
        ):
            with self.subTest(expression=expression):
                self.check({HOST: header()}, {HOST: header("{" + expression + "}")}, "future-tool")

    def test_inline_calls_ignore_copy_handlers_and_independent_surfaces(self):
        before = header('''{(() => <button className="old" onClick={() => <span />}>Old</button>)()}''')
        after = header('''{(() => {
            const unused = () => <button id="unused" />;
            return <>
              <button className="new" onClick={() => <button id="handler" />}>New</button>
              <form><button /></form><Dialog><button /></Dialog><Modal><button /></Modal>
            </>;
        })()}''')
        self.check({HOST: before}, {HOST: after})

    def test_real_header_copy_identifiers_and_local_controls(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        changed = source.replace('testId="chat-mark-read"', 'testId="renamed"')
        self.assertNotEqual(source, changed)
        changed = changed.replace('key: "info", label:', 'key: "info", testId: "new", label:')
        changed = changed.replace('items={items}', 'items={items.concat([])}')
        changed = changed.replace('</header>', '<EditDialog><button /></EditDialog><form><button /></form></header>')
        changed = changed.replace('<header ref={headerRef}', '<button /><header ref={headerRef}')
        self.check({HOST: source}, {HOST: changed})
        # The header graph ignores page siblings. The second layer checks them.
        self.assertTrue(self.page_diff({HOST: source}, {HOST: changed}))
        stable = '<Button id="fixed" testId="old" onClick={run}>Copy</Button>'
        self.check({HOST: header(stable)}, {HOST: header('<Button id="fixed" testId="new" onClick={save}>Save</Button>')}, "save")

    def test_shell_header_suppliers_and_message_action_builders(self):
        path = "web/src/views/AgentsPage.tsx"
        page = (ROOT / path).read_text(encoding="utf-8")
        before = {HOST: header(), path: page}
        for marker in ("end={<>", "</header>"):
            with self.subTest(marker=marker):
                changed = page.replace(marker, marker + "<Button />" if marker.startswith("end") else "<Button />" + marker)
                self.check(before, {path: changed}, "Button")
        self.check(before, {path: page.replace("{Directory &&", "<Button />{Directory &&")})
        path = chat_path("MessageActions.tsx")
        source = (ROOT / path).read_text(encoding="utf-8")
        extra = 'out.push({key: "extra", onSelect: open});'
        self.check({HOST: header(), path: source}, {path: source.replace("return out;", extra + "return out;")}, "extra")

    def test_incremental_paths_cover_the_real_header_graph(self):
        loaded = set()

        def read(paths):
            files = {path: (ROOT / path).read_text(encoding="utf-8") for path in paths if (ROOT / path).is_file()}
            loaded.update(files)
            return files

        guard.snapshot(read, self.parse)
        # The parser is snapshot-fed (it never reads disk), so the guard must additionally load the typed-seam
        # module that defines the host alias; its ChatView target is HOST and is already excluded above.
        seam_sources = {"web/src/views/chat/chat-surface.tsx"}
        # ChatView statically mounts SwarmBoardSlot, which lazy-mounts SwarmBoardBar; the lazy edge is resolved
        # from the same snapshot and both modules are part of the real header reachability graph (#34453).
        # MessageActions lazy-mounts MessageOutlineSlot the same way, once its placement is visible (#39086).
        lazy_sources = {CHAT + "SwarmBoardSlot.tsx", CHAT + "SwarmBoardBar.tsx", CHAT + "MessageOutlineSlot.tsx"}
        # The Composer slot renderer reaches the dictation control and its local chunk error boundary.
        slot_sources = {CHAT + "ComposerDictation.tsx", "web/src/views/LazyPart.tsx"}
        self.assertEqual(loaded - set(WEB["builders"]["callers"]) - {HOST, BINDING, guard.parity.WEB},
                         WEB["bindings"]["renderers"].keys() | set(WEB["bindings"]["children"]) |
                         WEB["builders"]["arrays"].keys() |
                         (WEB["container"]["shellHeaders"].keys() - set(WEB["builders"]["callers"])) |
                         seam_sources | lazy_sources | slot_sources)

    def test_fragments_conditions_and_duplicate_mounts(self):
        before = {HOST: header('<FooToggle />')}
        self.check(before, {HOST: header('''<React.Fragment><FooToggle />
          {ok && <React.Suspense fallback={null}>{flag ? <FooToggle /> : <Other />}</React.Suspense>}
        </React.Fragment>''')}, "FooToggle", "Other")
        self.check(before, {HOST: header('<Replacement />')}, "Replacement")
        self.check({HOST: header('<IconButton icon="first" />')},
                   {HOST: header('<IconButton icon="second" />')})
        self.check({HOST: header('<MenuItem key="copy" />')},
                   {HOST: header('<MenuItem key="move" />')}, "move")

    def test_component_picked_from_a_lookup_table_is_followed(self):
        # TakeoverAction's form: a module-level const object literal of components, one picked by key and rendered
        # through a variable. Every component in the table is a mount, so the guard still sees each one's controls.
        views = SHELL_CHAT + "views.tsx"
        before = {
            HOST: header('<Views kind={kind} />', imports='import Views from "./views";'),
            views: '''import Alpha from "./Shell";
                function Beta() { return <span />; }
                const VIEWS = { alpha: Alpha, beta: Beta } as const;
                export default function Views({ kind }) {
                  const View = kind === "alpha" || kind === "beta" ? VIEWS[kind] : null;
                  return View ? <View kind={kind} /> : null;
                }''',
            CHILD: 'export default function Alpha() { return <span />; }',
        }
        self.check(before, {CHILD: '''export default function Alpha() {
            return <><IconButton icon="pin" /><div onClick={openPanel} /></>; }'''}, "IconButton", "openPanel")
        self.check(before, {views: before[views].replace("<span />", "<Button onClick={stopRun} />")}, "stopRun")

    def test_object_literal_that_is_not_a_rendered_component_table_is_not_a_mount(self):
        # A table only mounts what a JSX tag picks from it: a component passed as a prop value from the same kind of
        # table, a table of strings behind a variable tag, and a table built inside the component stay plain data.
        views = SHELL_CHAT + "views.tsx"
        before = {
            HOST: header('<Views kind={kind} />', imports='import Views from "./views";'),
            views: '''import Alpha from "./Shell";
                const ICONS = { alpha: Alpha } as const;
                const TAGS = { alpha: "section" } as const;
                export default function Views({ kind }) {
                  const LOCAL = { alpha: Alpha };
                  const Tag = TAGS[kind];
                  const Local = LOCAL[kind];
                  return <Tag><Badge icon={ICONS[kind]} />{Local && <Local />}</Tag>;
                }''',
            CHILD: 'export default function Alpha() { return <span />; }',
        }
        self.check(before, {CHILD: '''export default function Alpha() {
            return <><IconButton icon="pin" /><div onClick={openPanel} /></>; }'''})

    def test_only_child_changes_through_lazy_alias_and_barrel(self):
        before = {
            HOST: header('<Suspense><Tools /></Suspense>', imports='''
                const Tools = React.lazy(() => import("./tools").then(mod => ({default: mod.Panel})));'''),
            SHELL_CHAT + "tools/index.ts": 'export { Shell as Panel } from "../Shell";',
            CHILD: 'export const Shell = () => <span />;',
        }
        self.check(before, {CHILD: '''export const Shell = () => <><IconButton icon="pin" />
            <div onClick={openPanel} /></>;'''}, "IconButton", "openPanel")

    def test_shell_rejects_renamed_callback_wash(self):
        # Managed shell graph uses the narrow dismiss-only name rule: the broad verb family can no
        # longer launder a new business action by naming the callback onConfirm/onStop/expand.
        for action in ("onConfirm", "onStop", "expand", "onRetry", "sendMessage", "onCancel"):
            with self.subTest(action=action):
                self.check({HOST: header()}, {HOST: header(f"<button onClick={{{action}}} />")}, action)
        # Only close/dismiss remain name-atomic inside the shell.
        for action in ("close", "onDismiss"):
            with self.subTest(action=action):
                self.check({HOST: header()}, {HOST: header(f"<button onClick={{{action}}} />")})

    def test_lazy_action_bar_alias_wash_is_reached_from_the_snapshot(self):
        # An already-mounted lazy bar gaining a new verb-named action must be inspected through the
        # lazy edge and blocked, not hidden by the atomic name exemption. The reader is the pure
        # in-memory snapshot (guard.compare never falls back to disk).
        lazy = 'const ExtraBar = lazy(() => import("./ExtraBar").then((m) => ({ default: m.ExtraBar })));'
        host = header("<Suspense><ExtraBar /></Suspense>", imports=lazy)
        bar = 'export function ExtraBar() { return <div><button onClick={already}>Old</button></div>; }'
        for added in ("onConfirm", "onStop", "expand"):
            with self.subTest(added=added):
                after_bar = bar.replace(
                    "</div>", f'<button onClick={{{added}}}>New</button></div>')
                failures = guard.compare({HOST: host, SHELL_CHAT + "ExtraBar.tsx": bar},
                                         {HOST: host, SHELL_CHAT + "ExtraBar.tsx": after_bar})
                self.assertTrue(any(added in failure for failure in failures), failures)
        # A genuine dismiss action added inside the same lazy bar stays exempt.
        dismiss_bar = bar.replace("</div>", '<button onClick={close}>X</button></div>')
        self.assertEqual(guard.compare({HOST: host, SHELL_CHAT + "ExtraBar.tsx": bar},
                                       {HOST: host, SHELL_CHAT + "ExtraBar.tsx": dismiss_bar}), [])

    def test_new_lazy_action_bar_and_direct_named_return_are_caught(self):
        base = {HOST: header()}
        # Bare lazy() with a default export mounts an unregistered control bar.
        bare = 'const ExtraBar = lazy(() => import("./ExtraBar"));'
        default_bar = 'export default function ExtraBar() { return <button onClick={exportAll} />; }'
        failures = guard.compare(base, {HOST: header("<ExtraBar />", imports=bare),
                                        SHELL_CHAT + "ExtraBar.tsx": default_bar})
        self.assertTrue(any("ExtraBar" in f for f in failures), failures)
        self.assertTrue(any("exportAll" in f for f in failures), failures)
        # The direct `.then(m => m.ExtraBar)` named-return form must resolve the named child too.
        named = 'const ExtraBar = lazy(() => import("./ExtraBar").then((m) => m.ExtraBar));'
        named_bar = 'export function ExtraBar() { return <button onClick={exportAll} />; }'
        failures = guard.compare(base, {HOST: header("<ExtraBar />", imports=named),
                                        SHELL_CHAT + "ExtraBar.tsx": named_bar})
        self.assertTrue(any("exportAll" in f for f in failures), failures)

    def test_lazy_import_edge_is_parsed_without_a_disk_tree(self):
        # CI archives only the guard package into $RUNNER_TEMP and runs the parser with cwd there and
        # no adjacent web/src tree. The lazy dynamic import edge must still be reported from the
        # inline snapshot so the Python host reachability can resolve its target.
        host = "web/src/views/chat/ShellHost.tsx"
        host_source = (
            'import React from "react";\n'
            'const ExtraBar = React.lazy(() => import("./ExtraBar").then((m) => ({ default: m.ExtraBar })));\n'
            "export function ShellHost() { return <ExtraBar />; }\n")
        config = guard.host_config(slots.local().web, slots.local())
        config.update({"sidebarPlacements": guard.SIDEBAR, "chromePlacements": guard.CHROME})
        request = {"config": config, "path": host, "files": {host: host_source}, "optional": False}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            package_dir = root / "scripts/ci/ui_governance"
            package_dir.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/ui_governance/web_ast.mjs", package_dir / "web_ast.mjs")
            self.assertFalse((root / "web/src").exists())
            process = subprocess.Popen(
                ["node", str(package_dir / "web_ast.mjs"), str(TYPESCRIPT), ""],
                cwd=root, stdin=subprocess.PIPE, stdout=subprocess.PIPE, encoding="utf-8")
            try:
                process.stdin.write(json.dumps(request) + "\n")
                process.stdin.flush()
                response = json.loads(process.stdout.readline())
                self.assertNotIn("error", response, response)
                summary = response["files"][host]
                self.assertEqual(summary["imports"]["ExtraBar"], ["./ExtraBar", "ExtraBar"])
            finally:
                process.stdin.close()
                process.wait(timeout=10)
                process.stdout.close()

    def test_nested_reexport_and_reachable_component_only(self):
        before = {
            HOST: header('<Tools />', imports='import Tools from "./tools";'),
            SHELL_CHAT + 'tools.ts': 'export {default} from "./Shell";',
            CHILD: '''import {Leaf} from "./parts";
                const Shell = () => <Leaf />; export default React.memo(Shell);''',
            SHELL_CHAT + 'parts.ts': 'export * from "./Leaf";',
            SHELL_CHAT + 'Leaf.tsx': 'export function Leaf() { return null; }',
        }
        self.check(before, {SHELL_CHAT + 'Leaf.tsx': '''export function Leaf() {
            const content = <button data-testid="jump" />;
            return <div>{content}</div>;
        }'''}, "jump")

    def test_suspense_fallback_and_text_are_not_layout_escapes(self):
        self.check({HOST: header()}, {HOST: header('''<Suspense fallback={<button onClick={open} />}>
            <FooToggle>{label}</FooToggle></Suspense>''')}, "open", "FooToggle")

    def test_reachable_exports_only_and_independent_boundaries(self):
        before = {
            HOST: header('<Tools />', imports='import {Shell as Tools} from "./Shell";'),
            CHILD: '''export function Shell() { return <><Child /><EditDialog /><form /><Modal /><OtherPage /></>; }
                const Child = () => <span />;
                function EditDialog() { return null; }
                export function Unused() { return null; }''',
        }
        independent = before[CHILD].replace('return null;', 'return <button />;').replace(
            '<form /><Modal /><OtherPage />', '<form><Button /></form><Modal><IconButton /></Modal><OtherPage />')
        self.check(before, {CHILD: independent, CHAT + 'Unrelated.tsx': 'export default () => <Button />;'})
        self.check(before, {CHILD: independent.replace('<span />', '<MenuItem testId="move" />')}, "move")

    def test_page_suffix_does_not_hide_a_header_control(self):
        before = {HOST: header("<ToolsPage />", imports='import ToolsPage from "./Shell";'),
                  CHILD: "export default function ToolsPage() { return null; }"}
        self.check(before, {CHILD: before[CHILD].replace("null", "<button onClick={launch} />")}, "launch")

    def test_promotion_in_host_child_and_action_array(self):
        self.check({HOST: header('{visible && <Tools />}')}, {HOST: header('<Tools />')}, "Tools")
        before = {HOST: header('<Shell />', imports='import Shell from "./Shell";'),
                  CHILD: 'export default function Shell() { if (!active) return null; return <button />; }'}
        self.check(before, {CHILD: 'export default function Shell() { return <button />; }'}, "button")
        item = 'offeredHeaderActions.push({id: LEGACY, onSelect: open});'
        self.check({HOST: header('', 'if (show) ' + item)}, {HOST: header('', item)}, "LEGACY")

    def test_second_header_branch_and_nested_conditional_shell(self):
        source = '''function Header() { return compact
            ? <header><ChatHeaderActions actions={toolbar} /></header>
            : <header><ChatHeaderActions actions={toolbar} /><Shell /></header>; }'''
        self.check({HOST: source}, {HOST: source.replace('<Shell />', '<Shell /><Another />')}, 'Another')
        shell = '''export function Shell() { return <>{ready && <Leaf />}</>; }
            function Leaf() { return <Button testId="launch" />; }'''
        before = {HOST: header('<Shell />', imports='import {Shell} from "./Shell";'), CHILD: shell}
        self.check(before, {CHILD: shell.replace('ready && ', '')}, 'launch')

    def test_menu_jsx_is_not_toolbar_credit_and_renderer_has_its_own_slot(self):
        source = header('<MenuItem testId="move" />', imports='import {ChatHeaderActions} from "./ChatHeaderActions";')
        after = source.replace('<MenuItem testId="move" />', '').replace('items={items} />',
            'items={items}><MenuItem testId="move" /></Menu>')
        self.check({HOST: source}, {HOST: after}, 'overflow')
        path = chat_path("ChatHeaderActions.tsx")
        renderer = (ROOT / path).read_text(encoding="utf-8")
        self.check({HOST: source, path: renderer}, {path: renderer.replace("{list.map", "<Button />{list.map")}, "Button")

    def test_secondary_header_menu_survives_anchor_rename_and_ignores_other_surfaces(self):
        source = header('', 'const spaceRows = [{key: "space", onSelect: go}];').replace(
            '</header>', '<Menu anchor={tabs.anchor} items={spaceRows} /></header>')
        renamed = source.replace('tabs.anchor', 'other.anchor').replace('menu.anchor', 'primary.anchor')
        self.check({HOST: source}, {HOST: renamed})
        self.check({HOST: source}, {HOST: renamed.replace('const spaceRows = [',
                   'const spaceRows = [{key: "extra", onSelect: act},')}, 'extra')
        self.check({HOST: source}, {HOST: renamed.replace('</header>',
                   '<EditDialog><Menu items={[{key:"dialog", onSelect: close}]} /></EditDialog></header>')})

    def test_header_caller_aliases_actions_panel_and_ordinary_headers(self):
        caller = 'web/src/views/Caller.tsx'
        source = '''import {ChatView as Conversation, Header as Bar} from "./shell/chat/ChatView";
            import {Header} from "./unrelated";
            function Screen() {
              const rows = [{key: "old", onSelect: open}];
              const panel = {openPage: <OpenPageButton />, items: rows};
              const actions = <Existing />;
              return <><Conversation headerActions={actions} /><Conversation panel={panel} />
                <Bar actions={visible && <Start />} /><Header actions={<Other />} /></>;
            }'''
        before = {HOST: header(), caller: source}
        self.check(before, {caller: source.replace('visible && ', '')}, 'Start')
        self.check(before, {caller: source.replace('const rows = [', 'const rows = [{key:"new", onSelect: go},')}, 'new')
        self.check(before, {caller: source.replace('const rows = [', 'const rows = [openInWindow(page),')}, 'openInWindow')
        self.check(before, {caller: source.replace('<OpenPageButton />', '<NewButton />')}, 'NewButton')
        self.check(before, {caller: source.replace('<Existing />', '<><Existing /><Suspense><Extra /></Suspense></>')}, 'Extra')
        self.check(before, {caller: source.replace('<Other />', '<button />').replace('onSelect: open', 'onSelect: () => save()')}, 'save')
        self.check({HOST: header()}, {caller: '''import {ChatView} from "./shell/chat/ChatView";
            export function Screen() { return <ChatView embedded headerActions={<Hidden />} />; }'''})
        self.check({HOST: header()}, {caller: '''import {ChatView} from "./shell/chat/ChatView";
            export function Screen() { return <ChatView embedded={compact} headerActions={<Launch />} />; }'''}, 'Launch')

    def test_panel_page_launcher_is_a_control_not_an_independent_page(self):
        path = 'web/src/views/assistant/TaskPanel.tsx'
        before = {HOST: header(), path: '''import {ChatView} from "../shell/chat/ChatView";
            function AgentPanel() { return <ChatView panel={{openPage: <OpenAgentPage />}} />; }
            function OpenAgentPage() { return <IconButton icon="chat" />; }'''}
        self.check(before, {path: before[path].replace('icon="chat"', 'icon="edit"')})

    def test_existing_health_and_space_control_bodies_are_reachable(self):
        for path, name in [('web/src/views/spaces/Space.tsx', 'SpaceChatActions')]:
            with self.subTest(path=path):
                source = (ROOT / path).read_text(encoding='utf-8')
                at = source.index('\n', source.index(f'function {name}('))
                extra = source[:at] + '\n  if (extra) return <button onClick={launch} />;' + source[at:]
                self.check({HOST: header(), path: source}, {path: extra}, 'launch')

    @unittest.skipUnless(TYPESCRIPT.is_file(), "requires npm ci in web (the scripts-only lane has no Web install)")
    def test_seam_aliases_resolve_from_snapshot_without_disk_tree(self):
        # Reproduce the CI layout: the guard package is archived into $RUNNER_TEMP and run with cwd there, with no
        # adjacent web/src tree. The parser must resolve seam aliases purely from the inline snapshot files.
        catalog = slots.local()
        config = guard.host_config(catalog.web, catalog)
        config.update({"sidebarPlacements": guard.SIDEBAR, "chromePlacements": guard.CHROME})
        caller = "web/src/views/SeamCaller.tsx"
        seam = "web/src/views/chat/chat-surface.tsx"
        caller_source = (
            'import { useChatSurface } from "./chat/chat-surface";\n'
            "export function Screen() { const { ChatView } = useChatSurface(); return <ChatView />; }\n")

        def request(target):
            host = f"web/src/views/chat/{target}.tsx"
            files = {
                caller: caller_source,
                seam: f'export {{ ChatView }} from "./{target}";\n',
                host: "export function ChatView() { return null; }\n",
            }
            return {"config": config, "path": caller, "files": files, "optional": False}

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            package_dir = root / "scripts/ci/ui_governance"
            package_dir.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/ui_governance/web_ast.mjs", package_dir / "web_ast.mjs")
            self.assertFalse((root / "web/src").exists())
            process = subprocess.Popen(
                ["node", str(package_dir / "web_ast.mjs"), str(TYPESCRIPT), ""],
                cwd=root, stdin=subprocess.PIPE, stdout=subprocess.PIPE, encoding="utf-8")
            try:
                aliases = {}
                for target in ("SeamBaseHost", "SeamMergedHost"):
                    process.stdin.write(json.dumps(request(target)) + "\n")
                    process.stdin.flush()
                    response = json.loads(process.stdout.readline())
                    self.assertNotIn("error", response, response)
                    summary = response["files"][caller]
                    self.assertEqual(summary["missingSeams"], [])
                    aliases[target] = summary["hookAliases"]["ChatView"]
            finally:
                process.stdin.close()
                process.wait(timeout=10)
                process.stdout.close()
            # One long-lived process serves both snapshots; a process-global path cache would leak base into merged.
            self.assertEqual(aliases["SeamBaseHost"], "web/src/views/chat/SeamBaseHost.tsx")
            self.assertEqual(aliases["SeamMergedHost"], "web/src/views/chat/SeamMergedHost.tsx")
            self.assertNotEqual(aliases["SeamBaseHost"], aliases["SeamMergedHost"])

    def test_seam_enrichment_keeps_base_and_merged_snapshots_isolated(self):
        caller = "web/src/views/SeamCaller.tsx"
        seam = "web/src/views/chat/chat-surface.tsx"
        caller_source = (
            'import { useChatSurface } from "./chat/chat-surface";\n'
            "export function Screen() { const { ChatView } = useChatSurface(); return <ChatView />; }\n")

        def resolve(target):
            host = f"web/src/views/chat/{target}.tsx"
            tree = {
                seam: f'export {{ ChatView }} from "./{target}";\n',
                host: "export function ChatView() { return null; }\n",
            }

            def read(paths):
                return {path: tree[path] for path in paths if path in tree}

            return guard.enrich_seam_module(self.parse, read, caller, caller_source)

        base = resolve("SeamBaseHost")
        merged = resolve("SeamMergedHost")
        self.assertEqual(base["hookAliases"]["ChatView"], "web/src/views/chat/SeamBaseHost.tsx")
        self.assertEqual(merged["hookAliases"]["ChatView"], "web/src/views/chat/SeamMergedHost.tsx")

    # --- Move-aware seam-alias matching (6C-2B2-prep) ---------------------------------------------
    # Explicit pre/post-move spellings: the module-level HOST alias follows the current tree, while
    # this fixture must name both endpoints of one move regardless of which side main now records.
    SEAM_MOVE_CALLER = "web/src/views/SeamMoveCaller.tsx"
    SEAM_MOVE_MODULE = "web/src/views/chat/chat-surface.tsx"
    SEAM_MOVE_HOST_OLD = CHAT + "ChatView.tsx"
    SEAM_MOVE_HOST_NEW = SHELL_CHAT + "ChatView.tsx"

    @staticmethod
    def _seam_move_host_source():
        # A valid Header slot; the supplied controls come from the caller, not this host.
        return ("function Header() { return <header><ChatHeaderActions actions={toolbar} /></header>; }\n"
                "export function ChatView() { return <Header />; }\n")

    @classmethod
    def _seam_move_caller(cls, extra="", keep=True):
        keep_button = '<button id="keep-action" onClick={keepAction}>Keep</button>' if keep else ""
        children = keep_button + extra
        return ('import { useChatSurface } from "./chat/chat-surface";\n'
                "export function SeamMoveCaller() {\n"
                "  const { ChatView } = useChatSurface();\n"
                "  return <ChatView headerActions={<>" + children + "</>} />;\n"
                "}\n")

    def _seam_move_setup(self, config_host):
        renames = {self.SEAM_MOVE_HOST_OLD: self.SEAM_MOVE_HOST_NEW}
        canon = guard.PathCanon(
            renames, {self.SEAM_MOVE_HOST_OLD, self.SEAM_MOVE_HOST_NEW,
                      self.SEAM_MOVE_MODULE, self.SEAM_MOVE_CALLER})
        catalog = slots.local()
        config = guard.host_config(WEB, catalog)
        config["container"] = {**WEB["container"], "path": config_host}
        config["pathRenames"] = dict(renames)
        return renames, canon, config

    def _seam_move_snapshot(self, parse, canon, config, config_host, side, caller_source):
        old, new = self.SEAM_MOVE_HOST_OLD, self.SEAM_MOVE_HOST_NEW
        seam, caller = self.SEAM_MOVE_MODULE, self.SEAM_MOVE_CALLER
        host_source = self._seam_move_host_source()
        if side == "base":
            # The base tree still owns the host at the old path and the seam re-exports it there.
            physical = {
                caller: caller_source,
                seam: 'export { ChatView } from "./ChatView";\n',
                old: host_source,
            }
        else:
            # The merged tree moved the host and rewrote the seam specifier; the caller is untouched.
            physical = {
                caller: caller_source,
                seam: 'export { ChatView } from "../shell/chat/ChatView";\n',
                new: host_source,
            }

        def read(paths):
            result = {}
            for path in paths:
                if path in physical:
                    result[path] = physical[path]
                elif path == config_host:
                    # A catalog pass may label the moved root under its single-sided spelling; serve the
                    # same host content under that label, mirroring check()'s move relabelling reader.
                    result[path] = host_source
            return result

        return guard.snapshot(read, parse, [caller], config, canon=canon)

    def test_moved_container_seam_alias_keeps_unchanged_callers_clean(self):
        # Both catalog spellings must compare cleanly: the pass whose config carries the old path reads
        # the new tree and vice versa, exactly the two cross-side snapshots that dropped the seam.
        caller_source = self._seam_move_caller()
        for config_host in (self.SEAM_MOVE_HOST_OLD, self.SEAM_MOVE_HOST_NEW):
            with self.subTest(config_host=config_host):
                renames, canon, config = self._seam_move_setup(config_host)
                with guard.parser(config=config) as parse:
                    before = self._seam_move_snapshot(
                        parse, canon, config, config_host, "base", caller_source)
                    after = self._seam_move_snapshot(
                        parse, canon, config, config_host, "head", caller_source)
                # The unchanged caller's control must actually be traced on both sides.
                self.assertTrue(any(e.target == "keepAction" for e in before), before)
                self.assertTrue(any(e.target == "keepAction" for e in after), after)
                self.assertEqual(guard.violations(before, after, renames, canon), [])

    def test_moved_container_seam_alias_still_reports_a_new_unregistered_control(self):
        # Move-awareness must not launder a genuinely new control added to a seam caller.
        config_host = self.SEAM_MOVE_HOST_OLD
        renames, canon, config = self._seam_move_setup(config_host)
        new_caller = self._seam_move_caller(
            extra='<button id="brand-new-action" onClick={brandNew}>New</button>')
        with guard.parser(config=config) as parse:
            before = self._seam_move_snapshot(
                parse, canon, config, config_host, "base", self._seam_move_caller())
            after = self._seam_move_snapshot(
                parse, canon, config, config_host, "head", new_caller)
        failures = guard.violations(before, after, renames, canon)
        self.assertEqual(len(failures), 1, failures)
        self.assertIn("brand-new-action", failures[0])
        self.assertIn("new permanent", failures[0])

    def test_moved_container_seam_alias_still_reports_a_lost_managed_control(self):
        # A real control removed together with the move must still be counted as a migration loss.
        config_host = self.SEAM_MOVE_HOST_NEW
        renames, canon, config = self._seam_move_setup(config_host)
        lost_caller = self._seam_move_caller(keep=False)
        with guard.parser(config=config) as parse:
            before = self._seam_move_snapshot(
                parse, canon, config, config_host, "base", self._seam_move_caller())
            after = self._seam_move_snapshot(
                parse, canon, config, config_host, "head", lost_caller)
        failures = guard.violations(before, after, renames, canon)
        self.assertTrue(any("migration loses action id=keep-action" in line for line in failures), failures)

    def test_check_wires_move_aware_seam_matching_through_a_real_git_move(self):
        # End-to-end guard.check() wiring: a real old->new git move of the ChatView container with an
        # unchanged hook-seam caller must be clean, while a control added to that caller is caught.
        old, new = self.SEAM_MOVE_HOST_OLD, self.SEAM_MOVE_HOST_NEW
        seam, caller = self.SEAM_MOVE_MODULE, self.SEAM_MOVE_CALLER
        host_source = self._seam_move_host_source()
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ):
            for key in ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"):
                os.environ.pop(key, None)
            root = Path(directory).resolve()

            def git(*args):
                return subprocess.check_output(["git", "-C", str(root), *args],
                                               encoding="utf-8", timeout=30).strip()

            def commit(path, content):
                target = root / path
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(content, encoding="utf-8")
                git("add", path)
                git("-c", "user.name=Test", "-c", "user.email=test@example.com",
                    "commit", "-qm", "fixture")
                return git("rev-parse", "HEAD")

            git("init", "-q", "-b", "base")
            commit(guard.LOCK, (ROOT / guard.LOCK).read_text(encoding="utf-8"))
            commit(old, host_source)
            commit(seam, 'export { ChatView } from "./ChatView";\n')
            base = commit(caller, self._seam_move_caller())
            git("switch", "-q", "-c", "topic")
            (root / old).unlink()
            git("add", "-A")
            commit(new, host_source)
            commit(seam, 'export { ChatView } from "../shell/chat/ChatView";\n')
            head = git("rev-parse", "HEAD")

            catalog = slots.local()
            config = dict(WEB)
            config["container"] = {**WEB["container"], "path": old}
            config["builders"] = {**WEB["builders"], "callers": [caller]}
            canon = guard.PathCanon({old: new}, {old, new, seam, caller})

            def run(head_sha):
                change = changed_ratchets.Change(changed_ratchets.Repository(root), base, head_sha)
                return guard.check(change, config, catalog=catalog, exact=True, extended=False,
                                   moves={old: new}, canon=canon)

            self.assertEqual(run(head), [])
            commit(caller, self._seam_move_caller(
                extra='<button id="brand-new-action" onClick={brandNew}>New</button>'))
            head_with_control = git("rev-parse", "HEAD")
            failures = run(head_with_control)
            self.assertEqual(len(failures), 1, failures)
            self.assertIn("brand-new-action", failures[0])
            self.assertIn("new permanent", failures[0])

    def test_real_callers_remain_roots_when_only_the_supplied_child_changes(self):
        caller = 'web/src/views/shell/overlays/PersonaAssistant.tsx'
        child = 'web/src/views/StartSessionButton.tsx'
        before = {HOST: header(), caller: (ROOT / caller).read_text(encoding='utf-8'),
                  child: (ROOT / child).read_text(encoding='utf-8')}
        changed = before[child].replace('return compact', 'if (extra) return <button onClick={launch} />; return compact')
        self.assertNotEqual(before[child], changed)
        self.check(before, {child: changed}, 'launch')
        self.check(before, {child: before[child].replace('openNewAgent({ workSession: true })', 'save()')})

    def test_real_header_tracks_secondary_rows(self):
        source = (ROOT / HOST).read_text(encoding='utf-8')
        marker = 'const { items: assistantItems'
        self.assertIn(marker, source)
        self.check({HOST: source}, {HOST: source.replace(marker,
                   'spaceRows.push({key: "extra-tab", onSelect: go});\n  ' + marker)}, 'extra-tab')

    def test_toolbar_and_overflow_construction(self):
        actions = '''const own = [{key: "old", label: "Old", onSelect: run}];
            const items = [...own, ...overflowMenuItems];'''
        before = {HOST: header('', actions)}
        self.check(before, {HOST: header('', actions.replace('"old"', '"new"'))}, "new")
        self.check(before, {HOST: header('', actions + '''
            if (ready) offeredHeaderActions.push({id: EXTRA, onSelect: run});
            toolbar.push({key: "raw", onSelect: run});
            overflowMenuItems.push({key: "overflow-row", onSelect: run});''')}, "EXTRA", "raw", "overflow-row")
        self.check(before, {HOST: header('', actions.replace('...own', '...own, ...(ok ? [{key:"extra", onSelect: go}] : [])'))}, "extra")
        self.check(before, {HOST: header('', actions.replace('label: "Old", onSelect: run',
                                                             'label: "Edit", onSelect: () => { log(); run(); }'))})

    def test_registered_projection_is_not_credit_for_a_raw_mount_or_duplicate(self):
        imports = '''import {CONVERSATION_CHAT_WIDTH as WIDTH, resolveConversationHeaderPlacements}
            from "../../chat/conversation-header-placements";'''
        declarations = '''const offeredHeaderActions = [];
            const {toolbar} = resolveConversationHeaderPlacements(width, offeredHeaderActions, layout);'''
        offer = 'if (visible) offeredHeaderActions.push({ id: WIDTH, onSelect: toggle });'
        registry = 'web/src/lib/ui-placements-registry.ts'
        before = {HOST: header('', declarations, imports),
                  BINDING: (ROOT / BINDING).read_text(encoding='utf-8'),
                  registry: (ROOT / registry).read_text(encoding='utf-8')}
        self.check(before, {HOST: header('', declarations + offer, imports)})
        self.check(before, {HOST: header('<Toggle />', declarations + offer, imports)}, 'Toggle')
        self.check(before, {HOST: header('', declarations + offer * 2, imports)}, 'chat-width')
        self.check(before, {HOST: header('', declarations + offer, imports),
                            registry: before[registry].replace('core/conversation.chat-width', 'core/other')}, 'WIDTH')

    def test_real_header_layout_action_edits_and_conditional_jump_are_unchanged(self):
        source = (ROOT / HOST).read_text(encoding='utf-8')
        edited = source.replace(ANCHOR, '<span>' + ANCHOR + '</span>').replace(
            'onClick={readNow}', 'onClick={() => { log(); readNow(); }}').replace(
            'key: "info", label:', 'key: "info", className: "new", label:')
        self.check({HOST: source}, {HOST: '\n' * 50 + edited})
        self.check({HOST: source}, {HOST: edited.replace(ANCHOR, ANCHOR + '<NewAction />')}, 'NewAction')

    def test_edits_layout_deletion_and_contextual_banner_do_not_create_entries(self):
        button = '<IconButton icon="pin" label="Pin" className="old" onClick={() => save()} />'
        before = {HOST: header(button + '<button onClick={close} />')}
        edited = '<IconButton\n className="new" label="Keep" title="Hint" icon={"pin"} onClick={() => { log(); save(); }} />'
        banner = '''function TaskCoveredByBanner() { if (!targetId) return null;
          return <div role="status"><button onClick={() => onOpen(targetId)}>Open</button></div>; }'''
        self.check(before, {HOST: '\n' * 100 + header('<Row><div>' + edited + '</div></Row>', imports=banner)})
        self.check(before, {HOST: header()})

    def test_changed_binding_under_same_local_alias_and_aliased_renderer(self):
        source = header('<Action />', imports='''import {ChatHeaderActions as Placement} from "./ChatHeaderActions";
            import {First as Action} from "./actions";''').replace('<ChatHeaderActions ', '<Placement ')
        self.check({HOST: source}, {HOST: source.replace('First as', 'Second as')}, "Second")
        self.check({HOST: source}, {HOST: source.replace('as Action', 'as Alias').replace('<Action', '<Alias')})

    def test_pure_cross_file_helper_move_is_neutral_35600(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        fn = (
            '/** A path without "." parts. */\n'
            "export function normalizePath(p: string): string {\n"
            '  const abs = p.startsWith("/");\n'
            "  const out: string[] = [];\n"
            '  for (const part of p.split("/")) {\n'
            '    if (!part || part === ".") continue;\n'
            '    if (part === ".." && out.length && out[out.length - 1] !== ".." && out[out.length - 1] !== "~") out.pop();\n'
            '    else if (part !== ".." || !abs) out.push(part);\n'
            "  }\n"
            '  return (abs ? "/" : "") + out.join("/");\n'
            "}\n"
        )
        before = {src: 'export function joinPath(a: string, b: string) { return a + "/" + b; }\n' + fn}
        after = {
            src: ('import { normalizePath } from "./path-normalize";\n'
                  'export { normalizePath };\n'
                  'export function joinPath(a: string, b: string) { return a + "/" + b; }\n'),
            dst: fn,
        }
        self.assertFalse(self.page_diff(before, after))

        # Adding export or changing comments/formatting during a pure move stays neutral.
        private_before = {src: fn.replace("export function", "function")}
        reformatted_after = {
            src: 'export { normalizePath } from "./path-normalize";\n',
            dst: "// moved helper\n" + fn.replace("  ", "    "),
        }
        self.assertFalse(self.page_diff(private_before, reformatted_after))

        # Const arrow helper functions follow the same pure-move neutrality.
        arrow = (
            "const collectSegments = (parts: string[]) => {\n"
            "  const items: string[] = [];\n"
            "  for (const part of parts) { if (part) items.push(part); }\n"
            "  return items;\n"
            "};\n"
        )
        self.assertFalse(self.page_diff(
            {src: arrow},
            {src: 'export { collectSegments } from "./path-normalize";\n', dst: "export " + arrow},
        ))

    def test_moved_helper_does_not_shadow_sibling_helper_with_same_entry_signature(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        helper_a = (
            "export function helperA(parts: string[]): string[] {\n"
            "  const out: string[] = [];\n"
            "  for (const part of parts) { if (part) out.push(part); }\n"
            "  return out;\n"
            "}\n"
        )
        helper_b = (
            "export function helperB(parts: string[]): string[] {\n"
            "  const out: string[] = [];\n"
            "  for (const part of parts) { if (part) out.push(part); }\n"
            "  return out.slice(0);\n"
            "}\n"
        )
        before = {src: helper_a + helper_b}
        # Moving helperB unchanged while helperA stays in place is neutral.
        self.assertFalse(self.page_diff(before, {src: helper_a, dst: helper_b}))
        # Deleting helperB cannot pay for copying helperA into dst.
        self.assertTrue(self.page_diff(before, {src: helper_a, dst: helper_a}))

    def test_cross_file_helper_move_still_catches_new_or_smuggled_ui_items(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        fn = (
            "export function normalizePath(p: string): string {\n"
            '  const abs = p.startsWith("/");\n'
            "  const out: string[] = [];\n"
            '  for (const part of p.split("/")) {\n'
            '    if (!part || part === ".") continue;\n'
            '    if (part === ".." && out.length && out[out.length - 1] !== ".." && out[out.length - 1] !== "~") out.pop();\n'
            '    else if (part !== ".." || !abs) out.push(part);\n'
            "  }\n"
            '  return (abs ? "/" : "") + out.join("/");\n'
            "}\n"
        )
        before = {src: fn}

        # 1. Adding a new conditional item inside the moved function changes its body and fails.
        modified = fn.replace('else if (part !== ".." || !abs) out.push(part);',
                              'else if (part !== ".." || !abs) out.push(part);\n    if (abs) out.push(extra);')
        self.assertTrue(self.page_diff(before, {src: "", dst: modified}))

        # 2. Adding a new conditional item in a new function in the moved file fails.
        extra_fn = 'export function extra(flag: boolean, x: string) { const out: string[] = []; if (flag) out.push(x); return out; }\n'
        self.assertTrue(self.page_diff(before, {src: "", dst: fn + extra_fn}))

        # 3. Adding a genuinely new conditional UI control in a new file fails.
        dst_tsx = "web/src/lib/PathToolbar.tsx"
        self.assertTrue(self.page_diff(
            before,
            {src: "", dst: fn, dst_tsx: 'export function Bar({ ok, launch }) { return ok ? <button onClick={launch}>Go</button> : null; }\n'},
        ))

        # 4. Duplicating the helper without removing it from the source fails.
        self.assertTrue(self.page_diff(before, {src: fn, dst: fn}))

        # 5. Moving a JSX-rendering helper or action-object builder across unrelated files fails.
        jsx_helper = 'export function renderExport(launch) { return ready ? <button onClick={launch}>Export</button> : null; }\n'
        self.assertTrue(self.page_diff(
            {"web/src/views/RarePanel.tsx": jsx_helper},
            {"web/src/views/RarePanel.tsx": "", "web/src/views/OtherPanel.tsx": jsx_helper},
        ))
        action_helper = (
            "export function buildMenu(run: () => void, ready: boolean) {\n"
            "  const actions = [];\n"
            '  if (ready) actions.push({ id: "export", onSelect: run });\n'
            "  return actions;\n"
            "}\n"
        )
        self.assertTrue(self.page_diff(
            {"web/src/views/rare-menu.ts": action_helper},
            {"web/src/views/rare-menu.ts": "", "web/src/views/other-menu.ts": action_helper},
        ))

        # 6. Moving a helper across ownership tiers (internal module -> core lib) fails.
        internal_src = "web/src/modules/mail/path-helper.ts"
        self.assertTrue(self.page_diff({internal_src: fn}, {internal_src: "", dst: fn}))

        # 7. Moving a helper into or out of a managed/registered host file fails.
        managed_host = "web/src/views/session/FilesPanel.tsx"
        self.assertTrue(self.page_diff(before, {src: "", managed_host: fn}))
        self.assertTrue(self.page_diff({managed_host: fn}, {managed_host: "", dst: fn}))

    def test_moved_menu_link_with_computed_destination_still_flagged(self):
        src = "web/src/views/rare-menu.ts"
        dst = "web/src/views/other-menu.ts"
        cases = (
            (
                "computed-href-in-menu",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const menus = [];\n'
                '  if (ok) menus.push({ id: "docs", href: `/docs/${x}` });\n'
                '  return menus;\n'
                '}\n',
            ),
            (
                "computed-href-via-var-in-out",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { id: "docs", href: computeHref(x) };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "computed-to-in-menu",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const menus = [];\n'
                '  if (ok) menus.push({ id: "docs", label: "Docs", to: `/docs/${x}` });\n'
                '  return menus;\n'
                '}\n',
            ),
            (
                "computed-to-via-var-in-out",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { label: "Docs", to: buildRoute(x) };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "computed-command-in-menu",
                'export function buildLinks(ok: boolean) {\n'
                '  const menus = [];\n'
                '  if (ok) menus.push({ id: "go", command: getCmd() });\n'
                '  return menus;\n'
                '}\n',
            ),
            (
                "execute-handler-onAction",
                'export function buildLinks(ok: boolean, fn: () => void) {\n'
                '  const out = [];\n'
                '  const item = { id: "go", onAction: fn };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "submenu-and-items",
                'export function buildLinks(ok: boolean, sub: unknown[]) {\n'
                '  const menus = [];\n'
                '  if (ok) menus.push({ id: "more", submenu: sub });\n'
                '  return menus;\n'
                '}\n',
            ),
            (
                "label-with-url-or-route-or-icon-or-shortcut",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { label: "Docs", url: computeUrl(x) };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "label-with-path-and-shortcut",
                'export function buildLinks(ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { title: "Docs", path: "/docs", shortcut: "Mod+K" };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "ui-role-menuitem",
                'export function buildLinks(ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { id: "go", role: "menuitem" };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "computed-key-href",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { id: "docs", ["href"]: `/docs/${x}` };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
            (
                "url-only-item",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const menus = [];\n'
                '  const item = { url: buildUrl(x) };\n'
                '  if (ok) menus.push(item);\n'
                '  return menus;\n'
                '}\n',
            ),
            (
                "computed-key-url-only-item",
                'export function buildLinks(x: string, ok: boolean) {\n'
                '  const out = [];\n'
                '  const item = { ["url"]: buildUrl(x) };\n'
                '  if (ok) out.push(item);\n'
                '  return out;\n'
                '}\n',
            ),
        )
        for label, code in cases:
            with self.subTest(case=label):
                parsed = self.parse(src, code)
                helpers = [entry["helper"] for entry in parsed["entries"] if entry.get("helper")]
                self.assertTrue(helpers, parsed["entries"])
                self.assertTrue(all(h["ui"] for h in helpers), helpers)
                self.assertTrue(self.page_diff({src: code}, {src: "", dst: code}))

    def test_pure_helper_move_ignores_jsdoc_changes(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        plain = (
            "export function normalizePath(p: string): string {\n"
            '  const abs = p.startsWith("/");\n'
            "  const out: string[] = [];\n"
            '  for (const part of p.split("/")) {\n'
            '    if (!part || part === ".") continue;\n'
            '    if (part === ".." && out.length && out[out.length - 1] !== ".." && out[out.length - 1] !== "~") out.pop();\n'
            '    else if (part !== ".." || !abs) out.push(part);\n'
            "  }\n"
            '  return (abs ? "/" : "") + out.join("/");\n'
            "}\n"
        )
        with_jsdoc = (
            "/**\n"
            " * Normalize a posix path.\n"
            " * @param p - raw path\n"
            " * @returns normalized path\n"
            " */\n"
            "export function normalizePath(/** input */ p: string): string {\n"
            "  /** leading slash flag */\n"
            '  const abs = p.startsWith("/");\n'
            "  const out: string[] = [];\n"
            '  for (const part of p.split("/")) {\n'
            '    if (!part || part === ".") continue;\n'
            '    if (part === ".." && out.length && out[out.length - 1] !== ".." && out[out.length - 1] !== "~") out.pop();\n'
            '    else if (part !== ".." || !abs) out.push(part);\n'
            "  }\n"
            '  return (abs ? "/" : "") + out.join("/");\n'
            "}\n"
        )
        edited_jsdoc = with_jsdoc.replace("Normalize a posix path.", "Updated JSDoc description.")
        # Adding, editing, or removing JSDoc comments during a pure move keeps the digest identical and stays neutral.
        self.assertFalse(self.page_diff({src: plain}, {src: "", dst: with_jsdoc}))
        self.assertFalse(self.page_diff({src: with_jsdoc}, {src: "", dst: edited_jsdoc}))
        self.assertFalse(self.page_diff({src: with_jsdoc}, {src: "", dst: plain}))

    def test_pure_helper_move_distinguishes_variable_declaration_kind(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        body = (
            "collectSegments = (parts: string[]) => {\n"
            "  const items: string[] = [];\n"
            "  for (const part of parts) { if (part) items.push(part); }\n"
            "  return items;\n"
            "};\n"
        )
        const_fn = "const " + body
        let_fn = "let " + body
        var_fn = "var " + body
        # Keeping the same declaration kind stays neutral (with or without export).
        self.assertFalse(self.page_diff({src: const_fn}, {src: "", dst: "export " + const_fn}))
        self.assertFalse(self.page_diff({src: let_fn}, {src: "", dst: "export " + let_fn}))
        self.assertFalse(self.page_diff({src: var_fn}, {src: "", dst: "export " + var_fn}))
        # Changing declaration kind (const <-> let <-> var) changes the digest and is flagged.
        for before_code, after_code in (
            (const_fn, let_fn),
            (const_fn, var_fn),
            (let_fn, const_fn),
            (let_fn, var_fn),
            (var_fn, const_fn),
            (var_fn, let_fn),
        ):
            with self.subTest(before=before_code.split()[0], after=after_code.split()[0]):
                self.assertTrue(self.page_diff({src: before_code}, {src: "", dst: after_code}))

    def test_check_allows_pure_cross_file_helper_move_and_flags_added_item_in_git_repo(self):
        src = "web/src/lib/files.ts"
        dst = "web/src/lib/path-normalize.ts"
        fn = (
            "export function normalizePath(p: string): string {\n"
            '  const abs = p.startsWith("/");\n'
            "  const out: string[] = [];\n"
            '  for (const part of p.split("/")) {\n'
            '    if (!part || part === ".") continue;\n'
            '    if (part === ".." && out.length && out[out.length - 1] !== ".." && out[out.length - 1] !== "~") out.pop();\n'
            '    else if (part !== ".." || !abs) out.push(part);\n'
            "  }\n"
            '  return (abs ? "/" : "") + out.join("/");\n'
            "}\n"
        )
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ):
            for key in ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"):
                os.environ.pop(key, None)
            root = Path(directory).resolve()

            def git(*args):
                return subprocess.check_output(["git", "-C", str(root), *args],
                                               encoding="utf-8", timeout=30).strip()

            def commit(files, message="fixture"):
                for rel, content in files.items():
                    target = root / rel
                    target.parent.mkdir(parents=True, exist_ok=True)
                    target.write_text(content, encoding="utf-8")
                    git("add", rel)
                git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", message)
                return git("rev-parse", "HEAD")

            git("init", "-q")
            git("checkout", "-q", "-b", "main")
            base = commit({
                guard.LOCK: (ROOT / guard.LOCK).read_text(encoding="utf-8"),
                src: 'export function joinPath(a: string, b: string) { return a + "/" + b; }\n' + fn,
            }, "base")
            git("checkout", "-q", "-b", "topic")
            moved_head = commit({
                src: ('import { normalizePath } from "./path-normalize";\n'
                      'export { normalizePath };\n'
                      'export function joinPath(a: string, b: string) { return a + "/" + b; }\n'),
                dst: fn,
            }, "move normalizePath")

            catalog = slots.local()
            owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))

            def run(head_sha):
                change = changed_ratchets.Change(changed_ratchets.Repository(root), base, head_sha)
                return guard.check(change, WEB, discover={src, dst}, owners=owners, catalog=catalog, exact=False)

            self.assertEqual(run(moved_head), [])

            added_head = commit({
                dst: fn + 'export function extra(ok: boolean, x: string) { const out: string[] = []; if (ok) out.push(x); return out; }\n',
            }, "add conditional item")
            failures = run(added_head)
            self.assertEqual(len(failures), 1, failures)
            self.assertIn(dst, failures[0])
            self.assertIn("new conditional", failures[0])

    def test_invalid_or_lost_host_is_not_a_clean_snapshot(self):
        for broken in (header('<Button>'), 'function Header() { return null; }'):
            with self.subTest(broken=broken), self.assertRaisesRegex(ValueError, 'ChatView.tsx'):
                guard.compare({HOST: header()}, {HOST: broken})

    def test_git_merge_uses_base_only_host_change_and_branch_only_child_not_checkout(self):
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ):
            for key in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_COMMON_DIR'):
                os.environ.pop(key, None)
            root = Path(directory).resolve()

            def git(*args):
                return subprocess.check_output(['git', '-C', str(root), *args], encoding="utf-8", timeout=30).strip()

            def commit(path, content):
                (root / path).write_text(content, encoding='utf-8')
                git('add', path)
                git('-c', 'user.name=Test', '-c', 'user.email=me@example.com', 'commit', '-qm', 'fixture')
                return git('rev-parse', 'HEAD')

            git('init', '-q', '-b', 'base')
            (root / SHELL_CHAT).mkdir(parents=True)
            commit(guard.LOCK, (ROOT / guard.LOCK).read_text(encoding="utf-8"))
            commit(HOST, header())
            initial = commit(CHILD, 'export default () => null;')
            base = commit(HOST, header('<Shell />', imports='import Shell from "./Shell";'))
            git('switch', '-q', '-c', 'topic', initial)
            head = commit(CHILD, 'export default () => <IconButton icon="more" />;')
            (root / CHILD).unlink()
            change = changed_ratchets.Change(changed_ratchets.Repository(root), base, head)
            failures = guard.check(change, WEB)
            self.assertEqual(len(failures), 1, failures)
            self.assertIn(CHILD, failures[0])
            self.assertFalse((root / CHILD).exists())


if __name__ == "__main__":
    unittest.main()
