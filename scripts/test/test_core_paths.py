"""schema/core-paths.txt (#14916): it parses, every explicit path exists, module directories are never core, and sample
paths classify as expected. Run: python3 scripts/test/test_core_paths.py"""
import re
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import core_paths as cp  # noqa: E402
import module_classification as mc  # noqa: E402

FILES = cp.tracked()
CORE = cp.Core()

SAMPLES = {
    "core": [
        "server/internal/hub/hub.go", "server/internal/modapi/modapi.go", "server/internal/modules/all/all.go",
        "server/internal/modules/all/node/node.go", "server/go.mod", "sdk/go/ext/ext.go",
        "web/src/core/module-host.ts", "web/src/lib/model-config.ts", "web/src/lib/todo-view-wire.ts",
        "web/src/lib/hub-update.ts", "web/src/lib/session-review-agent.ts",
        "android/core/hub/src/main/kotlin/A.kt", "android/core/data/src/main/kotlin/A.kt",
        "android/core/moduleapi/src/main/kotlin/A.kt", "native/app-core/Cargo.toml",
        "apple/Packages/PersonaAppCore/Sources/PersonaAppCore/HintWindow.swift",
        "apple/Packages/PersonaChat/Sources/PersonaChat/ComposerBannerCoordinator.swift",
        "apple/Packages/PersonaWire/Sources/PersonaWire/Wire.swift", "apple/Packages/PersonaModuleAPI/Package.swift",
        "apple/Persona/App/Modules.swift", "apple/modules.yml", "schema/core-paths.txt", "schema/module-classification.txt",
        "scripts/hooks/merge-pr.sh", ".github/CODEOWNERS", "server/internal/proto/proto.go",
        "server/internal/archguard/archguard_test.go",  # a guard: its tests count
        "scripts/test/test_module_flags.py",
    ],
    "panel": [
        "web/src/views/shell/chat/ChatView.tsx", "web/src/main.tsx", "web/src/App.tsx", "web/src/lib/use-hub.ts",
        "web/src/core/ModulePage.tsx", "web/src/ui/Button.tsx",
        # web/src/lib files that serve one page, menu, popover or browser preference are panel (review of #14928)
        "web/src/lib/model-panel.ts", "web/src/lib/session-panel.ts", "web/src/lib/node-palette.ts",
        "web/src/lib/model-id-input.ts", "web/src/lib/machine-alerts.ts", "web/src/lib/machine-capabilities.ts",
        "web/src/lib/todo-slim-row.ts", "web/src/lib/todo-detail-template.ts", "web/src/lib/session-insights.ts",
        "web/src/lib/todo-list-filter.ts", "web/src/lib/handoff.ts", "web/src/lib/agent-open.ts",
        "web/src/lib/todo-details.ts", "web/src/lib/todo-thread.ts", "web/src/lib/todo-stage.ts",
        "web/src/lib/agent-actions.ts", "web/src/lib/node-actions.ts", "web/src/lib/task-board.ts",
        "web/src/lib/taskdir/nested.ts", "web/src/lib/model-config-execution.ts",
        "android/app/src/main/kotlin/A.kt", "android/feature/agents/src/main/kotlin/A.kt",
        "android/core/designsystem/src/main/kotlin/A.kt", "android/core/navigation/src/main/kotlin/A.kt",
        "android/platform/notify/src/main/kotlin/A.kt",
        "apple/Persona/Views/Chat/ChatView.swift", "apple/Shared/Design/Theme.swift", "apple/Vision/V.swift",
        "apple/Packages/PersonaSSH/Sources/A.swift",
        "harmony/entry/src/main/ets/core/HubModules.ts", "harmony/entry/src/main/ets/widget/pages/PersonaWidgetCard.ets",
    ],
    "module": [
        "server/internal/modules/voice/voice.go", "server/internal/modules/voice/module.json",
        "web/src/modules/lark/module.ts", "android/module/voice/src/main/kotlin/A.kt", "apple/Modules/Health/H.swift",
        "apple/Persona/Views/Mail/MailView.swift", "apple/Persona/Voice/V.swift",
        "harmony/entry/src/main/ets/platform/device/VoiceAudioBridge.ets",
    ],
    "other": ["docs/architecture/core-and-modules.md", "README.md", "apple/project.yml", "web/package.json",
              "android/build.gradle.kts", "REVIEW.md", "server/REVIEW.md", "native/app-core/REVIEW.md",
              "server/internal/assistant/rolepipeline/REVIEW.md", "web/REVIEW.md"],
}
# Tests-only changes never count as a core change, whatever the tier.
TESTS_ONLY = [
    "server/internal/hub/hub_test.go", "server/internal/hub/testdata/x.json", "web/src/core/module-host.test.ts",
    "android/core/hub/src/androidTest/kotlin/A.kt", "android/core/hub/src/test/kotlin/A.kt",
    "apple/Packages/PersonaWire/Tests/PersonaWireTests/A.swift", "server/internal/modapi/modapi_test.go",
    "web/src/views/chat/ChatView.test.tsx", "android/app/src/test/kotlin/A.kt", "apple/PersonaTests/ChatTests.swift",
    "native/app-core/crates/persona-core/tests/transport_fixtures.rs",
    "native/app-core/crates/persona-core/src/transport/tests.rs",
]
# Rust test files under native/app-core only (#40625): tests/ directories and #[cfg(test)] src/**/tests.rs modules.
RUST_TEST_ONLY = [
    "native/app-core/crates/persona-core/tests/transport_fixtures.rs",
    "native/app-core/crates/persona-core/tests/wire_snapshot_properties.rs",
    "native/app-core/crates/persona-core-ffi/tests/lifetime.rs",
    "native/app-core/crates/persona-core-ohos/tests/continuity.rs",
    "native/app-core/crates/persona-core-runtime/tests/transport_through_runtime.rs",
    "native/app-core/tests/foo.rs",
    "native/app-core/tests/sub/foo.rs",
    "native/app-core/crates/persona-core/tests/common/mod.rs",  # nested integration-test helper
    "native/app-core/crates/persona-core/tests/common/deep/helper.rs",
    "native/app-core/crates/persona-core/src/transport/tests.rs",
    "native/app-core/crates/foo/src/tests.rs",
    "native/app-core/crates/foo/src/bar/tests.rs",
    "native/app-core/src/tests.rs",
]
# Paths that must stay tier core despite looking test-like: manifests, build scripts, production .rs, non-Rust files, and
# a `tests/` directory that is not a Cargo integration-test directory (src/, scripts/, examples/, benches/).
RUST_CORE = [
    "native/app-core/Cargo.toml", "native/app-core/Cargo.lock",
    "native/app-core/crates/persona-core/Cargo.toml", "native/app-core/crates/persona-core-ohos/build.rs",
    "native/app-core/crates/persona-core/src/lib.rs", "native/app-core/crates/persona-core/src/transport/mod.rs",
    "native/app-core/crates/persona-core/src/transport/envelope.rs",
    "native/app-core/crates/persona-core/src/foo_test_helper.rs",
    "native/app-core/crates/persona-core/src/transport/tests_helper.rs",
    "native/app-core/crates/persona-core/src/tests_common.rs",
    "native/app-core/crates/persona-core-ohos/examples/host_replay.rs",
    "native/app-core/crates/persona-core-typegen/src/main.rs",
    "native/app-core/tests/c_abi_smoke.c", "native/app-core/tests/helper.py",
    "native/app-core/scripts/test_android_packaging.py", "native/app-core/scripts/test_ohos_napi_defs.py",
    "native/app-core/scripts/test-c-abi.sh", "native/app-core/rust-toolchain.toml",
    # tests/ directories outside Cargo's integration-test locations stay core:
    "native/app-core/crates/persona-core/src/tests/foo.rs",
    "native/app-core/crates/persona-core/src/foo/tests/bar.rs",
    "native/app-core/crates/persona-core/src/tests/mod.rs",
    "native/app-core/src/tests/foo.rs",
    "native/app-core/scripts/tests/foo.rs",
    "native/app-core/examples/tests/foo.rs",
    "native/app-core/benches/tests/foo.rs",
    "native/app-core/crates/persona-core/examples/tests/foo.rs",
    "native/app-core/crates/persona-core/benches/tests/foo.rs",
    "native/app-core/crates/foo/bar/tests/x.rs",
    "native/app-core/crates/foo/bar/src/tests.rs",
    "native/terminal-vt/tests/foo.rs",  # outside native/app-core: the Rust exemption is scoped to app-core
    "server/internal/foo/tests.rs",  # a tests.rs outside native/app-core is not exempt
]

_RAW_STRING_OPEN = re.compile(r"(?:br|cr|r)(#*)\"")
_STRING_PREFIX = re.compile(r"(?:b|c)?\"")
_RUST_MOD_TESTS = re.compile(r"\bmod\s+tests\s*;")
# `#[cfg(test)]` exactly (not cfg(not(test)) or cfg(any(test, ...))), optionally followed by other non-cfg attributes and
# a visibility modifier, then `mod tests;`.
_RUST_CFG_TEST_MOD_TESTS = re.compile(
    r"#\[\s*cfg\s*\(\s*test\s*\)\s*\]"
    r"(?:\s*#\[\s*(?!cfg\b)[A-Za-z_][A-Za-z0-9_:]*[^\[\]]*\])*"
    r"\s*(?:pub(?:\s*\(\s*(?:crate|super|self|in\s+[^)]+)\s*\))?\s+)?"
    r"mod\s+tests\s*;")


def _blank(text):
    return "".join("\n" if ch == "\n" else " " for ch in text)


def strip_rust_comments_and_strings(src):
    """Rust source with comments and string/char literals blanked (newlines kept), so attribute matching sees code only.

    Handles line and doc comments, nested block comments, plain/byte/C strings with escapes, raw strings with any number
    of # delimiters (r, br, cr), and char/byte-char literals; lifetimes are left alone."""
    out, i, n = [], 0, len(src)
    while i < n:
        if src.startswith("//", i):
            j = src.find("\n", i)
            j = n if j == -1 else j
            out.append(_blank(src[i:j]))
            i = j
            continue
        if src.startswith("/*", i):
            depth, j = 1, i + 2
            while j < n and depth:
                if src.startswith("/*", j):
                    depth += 1
                    j += 2
                elif src.startswith("*/", j):
                    depth -= 1
                    j += 2
                else:
                    j += 1
            out.append(_blank(src[i:j]))
            i = j
            continue
        prev_ident = i > 0 and (src[i - 1].isalnum() or src[i - 1] == "_")
        if not prev_ident:
            m = _RAW_STRING_OPEN.match(src, i)
            if m:
                close = '"' + m.group(1)
                j = src.find(close, m.end())
                j = n if j == -1 else j + len(close)
                out.append(_blank(src[i:j]))
                i = j
                continue
            m = _STRING_PREFIX.match(src, i)
            if m:
                j = m.end()
                while j < n:
                    if src[j] == "\\":
                        j += 2
                        continue
                    if src[j] == '"':
                        j += 1
                        break
                    j += 1
                out.append(_blank(src[i:j]))
                i = j
                continue
            if src.startswith("b'", i) or src[i] == "'":
                start = i + (2 if src.startswith("b'", i) else 1)
                if start < n and src[start] == "\\":
                    k = start + 1
                    while k < n and src[k] not in "'\n":
                        k += 1
                    if k < n and src[k] == "'":
                        out.append(_blank(src[i:k + 1]))
                        i = k + 1
                        continue
                elif start + 1 < n and src[start + 1] == "'" and src[start] != "\n":
                    out.append(_blank(src[i:start + 2]))
                    i = start + 2
                    continue
        out.append(src[i])
        i += 1
    return "".join(out)


def rust_mod_tests_declarations(src):
    """(all `mod tests;` declarations, those guarded by exact #[cfg(test)]) in Rust source, comments/strings stripped."""
    code = strip_rust_comments_and_strings(src)
    return len(_RUST_MOD_TESTS.findall(code)), len(_RUST_CFG_TEST_MOD_TESTS.findall(code))

# The web/src/lib modules that only the panel uses: a headless web file may not import them.
PANEL_ONLY_WEB_IMPORT = re.compile(
    r"""(?:from\s*|import\s*\(?\s*|require\(\s*)['"](?:\.\./(?:ui|views)/[^'"]*|\./(?:router|store|palette)(?:\.\w+)?)['"]""")

# What a tier-core client directory must not contain (non-test files only): a UI framework import or a .tsx file.
UI_IMPORT = re.compile(
    r"^\s*import\s+(androidx\.compose\b|SwiftUI|UIKit|AppKit)|\bfrom\s+[\"']react(-dom)?(/[^\"']*)?[\"']"
    r"|\brequire\([\"']react", re.M)


class CorePathsTests(unittest.TestCase):
    def test_parses(self):
        classified, explicit = cp.parse(cp.FILE.read_text(encoding="utf-8"))
        self.assertEqual(set(classified), set(cp.KINDS))
        self.assertTrue(explicit)

    def test_bad_lines_are_refused(self):
        base = ("classified core go server\nclassified panel web web/src\nclassified panel gradle android\n"
                "classified panel apple apple\nclassified panel harmony harmony/entry/src/main/ets\n")
        for bad in ("nonsense x\n", "core\n", "core /abs\n", "headless a/../b\n", "classified core go server\n",
                    "classified middle go server\n"):
            with self.assertRaises(cp.FormatError, msg=bad):
                cp.parse(base + bad)
        with self.assertRaises(cp.FormatError):
            cp.parse("classified core go server\n")

    def test_every_explicit_path_exists(self):
        for e in CORE.explicit:
            hit = any(e.matches(f) for f in FILES)
            self.assertTrue(hit, f"core-paths.txt line {e.line}: `{e.kind} {e.path}` matches no tracked file (stale: "
                                 "delete the line or point it at the new place)")

    def test_explicit_paths_are_never_module_files(self):
        for e in CORE.explicit:
            for f in FILES:
                if e.matches(f):
                    self.assertIn(CORE.classification(f), (mc.CORE, None),
                                  f"line {e.line}: {f} belongs to module {CORE.classification(f)!r}")

    def test_module_directories_are_never_core_or_panel(self):
        exempt_names = {e.path for e in CORE.exempt}
        for f in FILES:
            cls = CORE.classification(f)
            if cls not in (mc.CORE, None):
                self.assertFalse(CORE.is_core(f, tests_count=True), f"{f} is in module {cls} but counts as core")
                self.assertFalse(CORE.is_panel(f), f"{f} is in module {cls} but counts as panel")
                if f.rsplit("/", 1)[-1] in exempt_names:
                    self.assertEqual(CORE.tier(f), "other", f)  # exempt wins over module classification
                else:
                    self.assertEqual(CORE.tier(f), "module", f)

    def test_modules_dirs_are_modules(self):
        mods = [f for f in FILES if f.startswith(("server/internal/modules/", "web/src/modules/", "android/module/"))]
        self.assertTrue(mods)
        for f in mods:
            if f.startswith("server/internal/modules/all/") or f.count("/") < 4 and f.startswith("web/src/modules/"):
                continue  # the composition roots and the module list, which are core
            if f in ("server/internal/modules/CLAUDE.md", "server/internal/modules/AGENTS.md"):
                self.assertTrue(cp.is_core(f), f)  # These rules apply to every server module.
                continue
            self.assertFalse(cp.is_core(f), f)
            self.assertFalse(cp.is_panel(f), f)

    def test_samples(self):
        for want, paths in SAMPLES.items():
            for p in paths:
                self.assertEqual(cp.tier(p), want, p)
                self.assertEqual(cp.is_core(p), want == "core", p)
                self.assertEqual(cp.is_panel(p), want == "panel", p)

    def test_tests_only_changes_do_not_count(self):
        for p in TESTS_ONLY:
            self.assertFalse(cp.is_core(p), p)
        self.assertEqual(cp.tier("apple/Packages/PersonaWire/Tests/PersonaWireTests/A.swift"), "core")
        self.assertEqual(cp.tier("web/src/views/chat/ChatView.test.tsx"), "panel")

    def test_headless_client_directories_have_no_ui_import(self):
        """Core has no UI: a file under a `headless` path (or a client file the tier puts in core, outside the
        foundation lines) must not import a UI framework or be a .tsx file. A failure names the file."""
        checked = 0
        for e in CORE.explicit:
            if e.kind != "headless":
                continue
            hits = [f for f in FILES if e.matches(f) and not cp.is_test_only(f)]
            self.assertTrue(hits, f"line {e.line}: `headless {e.path}` matches no non-test file")
            for f in hits:
                self.assertFalse(f.endswith(".tsx"), f"{f}: a .tsx file cannot be tier-core headless code (line {e.line})")
                if not f.endswith((".kt", ".swift", ".ts", ".js", ".mjs", ".rs")):
                    continue
                text = (cp.ROOT / f).read_text(encoding="utf-8", errors="replace")
                m = UI_IMPORT.search(text)
                self.assertIsNone(m, f"{f}: imports a UI framework ({m and m.group(0).strip()}); it cannot be headless "
                                     f"(schema/core-paths.txt line {e.line}); move it to the panel or split the UI out")
                if f.startswith("web/"):
                    m = PANEL_ONLY_WEB_IMPORT.search(text)
                    self.assertIsNone(m, f"{f}: imports a panel-only module ({m and m.group(0).strip()}); it cannot be "
                                         f"headless (schema/core-paths.txt line {e.line})")
                checked += 1
        self.assertGreater(checked, 500)

    def test_the_headless_import_rule_catches_the_review_cases(self):
        for text in ('import { toast } from "../ui/atoms";', "import { navigate } from './router';",
                     'import { getState } from "./store";', 'import { reg } from "./palette";',
                     "const m = await import('../ui/menu-model');"):
            self.assertTrue(PANEL_ONLY_WEB_IMPORT.search(text), text)
        for text in ('import { api } from "./api";', 'import type { Item } from "./types";', 'import { t } from "../i18n";',
                     'import { storeRows } from "./store-rows";'):
            self.assertIsNone(PANEL_ONLY_WEB_IMPORT.search(text), text)

    def test_every_web_lib_file_in_core_is_listed_by_name(self):
        # No prefix glob puts a page's helpers in core: each web/src/lib core entry is one .ts file (or `configuration/`).
        for e in CORE.explicit:
            if e.kind == "headless" and e.path.startswith("web/src/lib/"):
                self.assertNotIn("*", e.path, f"line {e.line}: list the web/src/lib file by name")

    def test_a_glob_star_stays_inside_one_path_segment(self):
        glob = cp.Explicit("core", "web/src/core/module-*", 1)
        self.assertTrue(glob.matches("web/src/core/module-host.ts"))
        self.assertTrue(glob.matches("web/src/core/module-foo/bar/baz.ts"))  # a matched directory covers what is below it
        self.assertFalse(glob.matches("web/src/core/x/module-host.ts"))
        ts = cp.Explicit("headless", "web/src/lib/task*.ts", 1)
        self.assertTrue(ts.matches("web/src/lib/task-board.ts"))
        self.assertFalse(ts.matches("web/src/lib/taskdir/nested.ts"))
        self.assertFalse(ts.matches("web/src/lib/task/nested.ts"))
        self.assertFalse(ts.matches("web/src/lib/task.tsx"))

    def test_headless_paths_are_not_foundation_ui(self):
        # The UI-import guard above covers `headless`; the explicit foundation `core` lines may name a file that
        # declares a UI-typed contract (the module API), so they are not scanned.
        self.assertTrue(any(e.kind == "headless" for e in CORE.explicit))

    def test_core_files_keeps_order(self):
        self.assertEqual(cp.core_files(["docs/a.md", "server/go.mod", "web/src/modules/lark/a.ts", "apple/modules.yml",
                                        "web/src/views/shell/chat/ChatView.tsx"]),
                         ["server/go.mod", "apple/modules.yml"])

    def test_test_only_rule(self):
        for p in ("a/b_test.go", "x/testdata/f.json", "web/src/a.test.tsx", "android/app/src/test/A.kt",
                  "android/app/src/debugUnitTest/A.kt", "apple/PersonaUITests/A.swift", "apple/Shared/FooTests.swift",
                  "native/app-core/crates/persona-core/tests/sync_driver.rs",
                  "native/app-core/crates/persona-core/src/transport/tests.rs"):
            self.assertTrue(cp.is_test_only(p), p)
        for p in ("server/internal/hub/hub.go", "android/app/src/main/A.kt", "web/src/test-utils.ts",
                  "native/app-core/Cargo.toml", "native/app-core/crates/persona-core/src/lib.rs",
                  "native/app-core/crates/persona-core/src/foo_test_helper.rs",
                  "native/app-core/tests/c_abi_smoke.c", "native/app-core/scripts/test_android_packaging.py"):
            self.assertFalse(cp.is_test_only(p), p)

    def test_rust_test_only_paths_under_native_app_core(self):
        # #40625: pure Rust test files under native/app-core are test-only; the location's tier stays core.
        for p in RUST_TEST_ONLY:
            self.assertTrue(cp.is_test_only(p), p)
            self.assertEqual(cp.tier(p), "core", p)
            self.assertFalse(cp.is_core(p), p)
            self.assertTrue(CORE.is_core(p, tests_count=True), p)
        for p in RUST_CORE:
            self.assertFalse(cp.is_test_only(p), p)
            self.assertTrue(cp.is_core(p), p)

    def test_tracked_app_core_rust_tests_are_test_only(self):
        rust_tests = [f for f in FILES if f.startswith("native/app-core/") and f.endswith(".rs") and cp.is_test_only(f)]
        self.assertTrue(rust_tests)
        for f in rust_tests:
            self.assertFalse(cp.is_core(f), f)

    def test_app_core_src_tests_rs_is_declared_cfg_test_only(self):
        # The src/**/tests.rs exemption is safe only while every such module is compiled under #[cfg(test)].
        tests_rs = [f for f in FILES
                    if re.match(r"^native/app-core/(?:crates/[^/]+/)?src/(?:.+/)?tests\.rs\Z", f)]
        self.assertTrue(tests_rs)
        for f in tests_rs:
            d = f.rsplit("/", 1)[0]
            parent = d.rsplit("/", 1)[0]
            name = d.rsplit("/", 1)[-1]
            candidates = [f"{d}/mod.rs", f"{parent}/{name}.rs", f"{d}/lib.rs", f"{d}/main.rs"]
            present = [c for c in candidates if (cp.ROOT / c).is_file()]
            self.assertTrue(present, f)
            source = "\n".join((cp.ROOT / c).read_text(encoding="utf-8") for c in present)
            total, guarded = rust_mod_tests_declarations(source)
            self.assertGreaterEqual(guarded, 1, f)
            self.assertEqual(total, guarded, f)

    def test_rust_comment_and_string_stripping(self):
        src = ('mod tests; // #[cfg(test)]\n'
               '/// #[cfg(test)]\n'
               '/* /* #[cfg(test)] */ mod tests; */\n'
               'let a = "#[cfg(test)] mod tests;";\n'
               'let b = b"#[cfg(test)] mod tests;";\n'
               'let c = r#"#[cfg(test)] mod tests;"#;\n'
               'let d = br##"#[cfg(test)] mod tests;"##;\n'
               'let e = \'"\';\n'
               "let f = '\\'';\n"
               "let g: &'static str = \"ok\";\n")
        code = strip_rust_comments_and_strings(src)
        self.assertNotIn("#[cfg(test)]", code)
        self.assertEqual(len(_RUST_MOD_TESTS.findall(code)), 1)
        self.assertEqual(rust_mod_tests_declarations(src), (1, 0))
        # Nested block comments end at their own closer; code after the outer closer is kept.
        self.assertIn("mod tests;", strip_rust_comments_and_strings("/* /* */ */ mod tests;"))

    def test_rust_cfg_test_guard_accepts_and_rejects(self):
        accepted = [
            "#[cfg(test)]\nmod tests;",
            "#[cfg(test)]\n#[allow(dead_code)]\npub(crate) mod tests;",
            "#[cfg(test)] /* ok */ mod tests;",
            "#[cfg(test)]\npub mod tests;",
            "#[cfg(test)]\npub(super) mod tests;",
            "#[cfg(test)]\npub(in crate::transport) mod tests;",
            "// a comment\n#[cfg(test)]\n/// doc\nmod tests;",
        ]
        rejected = [
            "mod tests;",
            "pub mod tests;",
            "// #[cfg(test)]\nmod tests;",
            "/// #[cfg(test)]\nmod tests;",
            "/* #[cfg(test)] */ mod tests;",
            "/* /* #[cfg(test)] */ */ mod tests;",
            'const S: &str = "#[cfg(test)] mod tests;";\nmod tests;',
            'const S: &str = r#"#[cfg(test)] mod tests;"#;\nmod tests;',
            'const S: &str = br##"#[cfg(test)] mod tests;"##;\nmod tests;',
            'const S: &[u8] = b"#[cfg(test)] mod tests;";\nmod tests;',
            "#[cfg(not(test))]\nmod tests;",
            '#[cfg(any(test, feature = "prod"))]\nmod tests;',
            "#[cfg(test)]\n#[cfg(not(test))]\nmod tests;",
            "#[cfg_attr(test, allow(dead_code))]\nmod tests;",
            "#[cfg(test)]\nmod tests;\nmod tests;",
        ]
        for s in accepted:
            self.assertEqual(rust_mod_tests_declarations(s), (1, 1), s)
        for s in rejected:
            total, guarded = rust_mod_tests_declarations(s)
            self.assertGreaterEqual(total, 1, s)
            self.assertLess(guarded, total, s)

    def test_colocated_review_standards_are_exempt_from_core(self):
        # #39657: a REVIEW.md next to the code it judges is documentation, not code: tier other, never core/panel/module.
        for p in ("REVIEW.md", "server/REVIEW.md", "native/app-core/REVIEW.md",
                  "server/internal/assistant/rolepipeline/REVIEW.md", "server/internal/assistant/navprefs/REVIEW.md",
                  "web/REVIEW.md", "docs/REVIEW.md", "server/extensions/recording/REVIEW.md",
                  "extensions/office/REVIEW.md"):
            self.assertEqual(cp.tier(p), "other", p)
            self.assertFalse(cp.is_core(p), p)
            self.assertFalse(CORE.is_core(p, tests_count=True), p)
            self.assertFalse(cp.is_panel(p), p)
        # Exemption wins over module classification at any depth; classification still names the module.
        module_review = "server/internal/modules/voice/REVIEW.md"
        self.assertEqual(cp.tier(module_review), "other")
        self.assertFalse(cp.is_core(module_review))
        self.assertEqual(CORE.classification(module_review), "voice")
        self.assertEqual(CORE.tier("server/extensions/recording/REVIEW.md"), "other")
        self.assertEqual(CORE.classification("server/extensions/recording/REVIEW.md"), "recording")
        # The exemption is the exact file name REVIEW.md only: other paths keep their location's tier.
        for p in ("server/REVIEW.md.bak", "server/myREVIEW.md", "server/REVIEW.md.go",
                  "server/REVIEW.md/foo.go", "server/main.go", "native/app-core/REVIEW.md.rs"):
            self.assertEqual(cp.tier(p), "core", p)
            self.assertTrue(cp.is_core(p), p)

    def test_exempt_directive_is_parsed_strictly(self):
        self.assertIn("REVIEW.md", [e.path for e in CORE.exempt])
        base = ("classified core go server\nclassified panel web web/src\nclassified panel gradle android\n"
                "classified panel apple apple\nclassified panel harmony harmony/entry/src/main/ets\n")
        for bad in ("exempt\n", "exempt a/REVIEW.md\n", "exempt /REVIEW.md\n", "exempt *\n", "exempt ..\n",
                    "exempt a b\n", "exempt R?VIEW.md\n", "exempt [R]EVIEW.md\n", "exempt a..b\n",
                    "exempt a\\b\n", "exempt .\n"):
            with self.assertRaises(cp.FormatError, msg=bad):
                cp.parse(base + bad)
        e = cp.Explicit("exempt", "REVIEW.md", 1)
        for p in ("REVIEW.md", "server/REVIEW.md", "a/b/c/REVIEW.md"):
            self.assertTrue(e.matches(p), p)
        for p in ("server/REVIEW.md.bak", "server/myREVIEW.md", "server/REVIEW.md.go", "server/REVIEW.md/foo.go"):
            self.assertFalse(e.matches(p), p)

    def test_the_core_is_a_minority_of_the_clients(self):
        counts = cp.tier_counts(FILES)
        for area in ("web", "apple", "harmony"):  # the interface is most of each of these clients
            self.assertGreater(counts.get(("panel", area), 0), 3 * counts.get(("core", area), 0), area)
        self.assertGreater(counts.get(("panel", "android"), 0), counts.get(("core", "android"), 0))
        self.assertGreater(counts[("core", "server")], 1000)


if __name__ == "__main__":
    unittest.main()
