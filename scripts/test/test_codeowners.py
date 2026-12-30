"""The Persona Core block of .github/CODEOWNERS is generated from schema/core-paths.txt (#14916): it is current, it owns
every core file, and it leaves every module file without an owner. Run: python3 scripts/test/test_codeowners.py"""
from pathlib import Path
import re
import subprocess
import sys
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "hooks"))
sys.path.insert(0, str(ROOT / "scripts" / "test"))
import codeowners as co  # noqa: E402
import core_paths as cp  # noqa: E402


def owned(path, patterns):
    """Whether the last matching pattern gives path an owner (CODEOWNERS: `/dir/`, `/dir/*/`, `/file`)."""
    result = False
    for pat, own in patterns:
        pat = pat.lstrip("/")
        if pat.endswith("/"):
            rx = re.escape(pat.rstrip("/")).replace(r"\*", "[^/]+") + "/"
            hit = re.match(rx, path) is not None
        else:
            hit = path == pat
        if hit:
            result = own
    return result


def file_owned(path, text):
    """The owners of path under GitHub CODEOWNERS's last-match-wins order for the rules used in this file: an
    anchored directory `/dir/`, an anchored file `/file`, and an unanchored single name (any depth, like REVIEW.md)."""
    owners = None
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        pat, *rule_owners = stripped.split()
        if pat.startswith("/") and pat.endswith("/"):
            hit = path.startswith(pat[1:])
        elif pat.startswith("/"):
            hit = path == pat[1:]
        elif "/" in pat:
            hit = path == pat or path.startswith(pat) or path.endswith("/" + pat)
        else:
            hit = pat in path.split("/")
        if hit:
            owners = rule_owners
    return owners


class CodeownersTests(unittest.TestCase):
    def test_generated_block_is_current(self):
        text = (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")
        self.assertEqual(co.extract(text), co.block(),
                         "the CODEOWNERS core block is out of date: run python3 scripts/hooks/codeowners.py --write")

    def test_super_rules_line_is_kept(self):
        self.assertIn("/docs/SUPER_RULES.md @chyroc", (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8").splitlines())

    def test_owners_are_the_two_named(self):
        expected = ["@chyroc", "@szupzj18"]
        for line in co.extract((ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")).splitlines():
            if line and not line.startswith("#") and len(line.split()) > 1:
                self.assertEqual(line.split()[1:], expected, line)

    def test_block_owns_core_and_not_modules(self):
        text = (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")
        patterns = []
        for line in co.extract(text).splitlines():
            if line and not line.startswith("#"):
                patterns.append((line.split()[0], len(line.split()) > 1))
        c = cp.Core()
        for f in cp.tracked():
            cls = c.classification(f)
            if c.is_core(f, tests_count=True):
                self.assertTrue(owned(f, patterns), f"core file {f} has no owner")
            elif cls not in (None, "core"):
                self.assertFalse(owned(f, patterns), f"module file {f} ({cls}) has an owner")
            elif c.is_panel(f):
                self.assertFalse(owned(f, patterns), f"panel file {f} has an owner from the generated block")

    def test_samples(self):
        patterns = [(l.split()[0], len(l.split()) > 1) for l in co.block().splitlines() if l and not l.startswith("#")]
        for f in ("server/internal/hub/hub.go", "server/internal/node/hooks/authorize.go", "server/internal/node/execpolicy/store.go",
                  "server/internal/nodecmd/localrpc/route.go", "android/core/hub/src/main/kotlin/persona/core/hub/Hub.kt",
                  "apple/Packages/PersonaAppCore/Package.swift", "apple/Packages/PersonaChat/Package.swift",
                  "apple/Packages/PersonaWire/Package.swift", "web/src/core/module-host.ts"):
            self.assertTrue(owned(f, patterns), f)
        for f in ("web/src/views/shell/chat/ChatView.tsx", "android/feature/agents/src/main/kotlin/A.kt", "apple/Persona/Views/Chat/ChatView.swift",
                  "android/app/src/main/kotlin/A.kt", "web/src/modules/lark/module.ts", "docs/architecture/core-and-modules.md"):
            self.assertFalse(owned(f, patterns), f)

    def test_no_wildcard_clears_owners(self):
        # The block names each directory it un-owns; a `dir/*/` catch-all would also strip a sibling nobody listed.
        for line in co.block().splitlines():
            if line and not line.startswith("#"):
                self.assertNotIn("*", line, line)

    def test_unlisted_sibling_under_an_owned_directory_keeps_the_owner(self):
        # Under an owned parent: three non-core directories (a module, the panel, one the tiers do not cover) and a core one.
        tiers = {"p/core1": "core", "p/core2": "core", "p/mod": "module", "p/ui": "panel", "p/misc": "other"}
        files = [f"{d}/f{i}.x" for d in tiers for i in range(40 if tiers[d] == "core" else 4)]  # p/ is 91% core: owned whole
        block = co.block(files, tier=lambda f: tiers[f.rsplit("/", 1)[0]])
        patterns = [(l.split()[0], len(l.split()) > 1) for l in block.splitlines() if l and not l.startswith("#")]
        self.assertTrue(owned("p/core2/f1.x", patterns))
        for d in ("mod", "ui", "misc"):
            self.assertFalse(owned(f"p/{d}/f1.x", patterns), d)  # listed non-core directories lose the generated owner
        self.assertTrue(owned("p/other-new/f.x", patterns))  # a directory the tree never listed is not stripped
        self.assertNotIn("/p/*/", block)

    def test_few_patterns(self):
        self.assertLess(len(co.block().splitlines()), 250)

    def test_replace_keeps_the_rest(self):
        old = "/docs/SUPER_RULES.md @chyroc\n\n" + co.BEGIN + "\n/x/ @a\n" + co.END + "\n# tail\n"
        new = co.replace(old, co.BEGIN + "\n/y/ @a\n" + co.END + "\n")
        self.assertEqual(new, "/docs/SUPER_RULES.md @chyroc\n\n" + co.BEGIN + "\n/y/ @a\n" + co.END + "\n# tail\n")
        self.assertEqual(co.replace("/docs/SUPER_RULES.md @chyroc\n", "B\n"), "/docs/SUPER_RULES.md @chyroc\n\nB\n")

    def test_review_arbiters_block_is_generated_and_last(self):
        text = (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")
        self.assertEqual(co.extract_arbiters(text), co.arbiters_block(),
                         "the CODEOWNERS review-arbiters block is out of date: "
                         "run python3 scripts/hooks/codeowners.py --write")
        self.assertIn(co.BEGIN_ARBITERS, text)
        self.assertIn(co.END_ARBITERS, text)
        self.assertLess(text.index(co.END), text.index(co.BEGIN_ARBITERS))
        # Last block in the file: no later rule can override its patterns (GitHub CODEOWNERS: last match wins).
        self.assertEqual(text.split(co.END_ARBITERS, 1)[1].strip(), "")

    def test_review_arbiters_use_the_core_owners(self):
        lines = [l for l in co.arbiters_block().splitlines() if l and not l.startswith("#")]
        self.assertEqual([l.split()[0] for l in lines], ["REVIEW.md", "/docs/review/"])
        for line in lines:
            self.assertEqual(line.split()[1:], list(co.OWNERS), line)

    def test_review_arbiters_derive_bare_names_from_core_paths(self):
        # Single source: every validated `exempt` bare name from schema/core-paths.txt feeds the arbiter block.
        core = cp.Core()
        self.assertEqual(co.arbiter_patterns(core), tuple(e.path for e in core.exempt) + ("/docs/review/",))
        self.assertEqual(co.arbiter_patterns(core), ("REVIEW.md", "/docs/review/"))

    def test_check_helper_rejects_stale_or_misplaced_blocks(self):
        text = (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")
        self.assertIsNone(co.check(text))
        stale_core = text.replace(co.extract(text), co.BEGIN + "\n/x/ @a\n" + co.END + "\n", 1)
        self.assertIn("core block", co.check(stale_core))
        stale_arb = text.replace(co.arbiters_block(), co.BEGIN_ARBITERS + "\nREVIEW.md @a\n" + co.END_ARBITERS + "\n", 1)
        self.assertIn("review-arbiters", co.check(stale_arb))
        misplaced = text.replace(co.arbiters_block(), "", 1).rstrip("\n") + "\n" + co.arbiters_block() + "/extra/ @a\n"
        self.assertIn("last block", co.check(misplaced))

    def test_check_cli_passes_on_checked_in_file(self):
        r = subprocess.run([sys.executable, "-I", "-B", str(ROOT / "scripts/hooks/codeowners.py"), "--check"],
                           capture_output=True, encoding="utf-8", timeout=60)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_review_arbiters_block_owns_review_files_and_docs_review(self):
        text = (ROOT / ".github" / "CODEOWNERS").read_text(encoding="utf-8")
        owners = list(co.OWNERS)
        for f in ("REVIEW.md", "server/REVIEW.md", "web/REVIEW.md", "extensions/foo/REVIEW.md",
                  "server/extensions/recording/REVIEW.md", "native/app-core/REVIEW.md",
                  "server/internal/assistant/rolepipeline/REVIEW.md", "docs/review/ux-invariants.md"):
            self.assertEqual(file_owned(f, text), owners, f)
        # A directory the core block un-owns (a module) is still owned for its REVIEW.md by the trailing block, while
        # its other files stay un-owned.
        self.assertEqual(file_owned("server/extensions/recording/REVIEW.md", text), owners)
        self.assertEqual(file_owned("server/extensions/recording/main.go", text), [])  # un-owned by the core block
        # The block matches the exact REVIEW.md name and the /docs/review/ directory only.
        block = co.arbiters_block()
        for f in ("server/REVIEW.md.bak", "server/myREVIEW.md", "server/REVIEW.md.go", "docs/review-notes.md",
                  "docs/reviewer/x.md", "web/README.md"):
            self.assertIsNone(file_owned(f, block), f)

    def test_review_arbiters_rewrite_is_idempotent_and_moves_last(self):
        core = co.BEGIN + "\n/x/ @a\n" + co.END + "\n"
        base = "/docs/SUPER_RULES.md @chyroc\n\n" + core + "# tail\n"
        once = co.rewrite(base, core, co.arbiters_block())
        self.assertTrue(once.endswith(co.arbiters_block()))
        self.assertEqual(co.rewrite(once, core, co.arbiters_block()), once)
        self.assertEqual(co.extract_arbiters(once), co.arbiters_block())
        self.assertEqual(co.extract(once), core)
        # A block sitting before another rule is moved to the end.
        moved = co.replace_arbiters(co.arbiters_block() + "\n# tail\n", co.arbiters_block())
        self.assertTrue(moved.endswith(co.arbiters_block()))
        self.assertEqual(moved.count(co.BEGIN_ARBITERS), 1)
        self.assertEqual(moved.split(co.END_ARBITERS, 1)[1].strip(), "")


if __name__ == "__main__":
    unittest.main()
