"""Which PRs get the docs checks at merge time (#23256)."""
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import merge_docs_checks  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "test"))
import fake_exe  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


class ChangesDocsTests(unittest.TestCase):
    def test_docs_markdown_and_agent_instructions_count(self):
        for path in ("docs/operations/testing.md", "CLAUDE.md", "server/internal/CLAUDE.md", "AGENTS.md",
                     "docs/archive/old.md"):
            self.assertTrue(merge_docs_checks.changes_docs([path]), path)

    def test_other_files_do_not(self):
        for path in ("README.md", "web/src/App.tsx", "site/public/img/recording.webp", "server/internal/hub/hub.go",
                     "scripts/ci/guards.sh"):
            self.assertFalse(merge_docs_checks.changes_docs([path]), path)

    def test_the_checks_name_files_the_repository_has(self):
        for name, script in merge_docs_checks.CHECKS:
            self.assertTrue((ROOT / script[0]).is_file(), name)


class MergeDocsChecksTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.repo = Path(directory.name)
        self.git("init", "-q", "-b", "main")
        self.write("scripts/test/test_doc_paths.py",
                   "from pathlib import Path\n"
                   "if '(missing.md)' in Path('docs/guide.md').read_text():\n"
                   "    raise SystemExit('missing doc target: missing.md')\n")
        self.write("docs/guide.md", "# Guide\n")
        self.base = self.commit()
        self.git("update-ref", "refs/remotes/origin/main", self.base)
        self.git("checkout", "-q", "-b", "change")

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), "-c", "user.name=Test", "-c",
                               "user.email=test@example.com", *args], check=True, capture_output=True, encoding="utf-8",
                              timeout=30).stdout.strip()

    def write(self, path, text):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text, encoding="utf-8")

    def commit(self):
        self.git("add", "-A")
        self.git("commit", "-qm", "docs")
        return self.git("rev-parse", "HEAD")

    def run_gate(self, base, head):
        result = subprocess.run([sys.executable, "-B", str(ROOT / "scripts/ci/merge_docs_checks.py"),
                                 "--root", str(self.repo), "--base", base, "--head", head],
                                capture_output=True, encoding="utf-8", timeout=30)
        return result.returncode, result.stdout, result.stderr

    def assert_cli_verdict(self, markdown, code, message):
        self.write("docs/guide.md", markdown)
        head = self.commit()
        by_sha = self.run_gate(self.base, head)
        self.assertEqual(code, by_sha[0], by_sha)
        self.assertIn(message, by_sha[1] + by_sha[2])
        # The previous checkout has a meaning in the caller's reflog only.
        for base_ref, head_ref in (("origin/main", "HEAD"), ("@{-1}", "change")):
            with self.subTest(base=base_ref, head=head_ref):
                self.assertEqual(by_sha, self.run_gate(base_ref, head_ref))

    def test_rejects_a_missing_doc_target_for_every_head_ref(self):
        self.assert_cli_verdict("# Guide\n[Missing](missing.md)\n", 1, "missing doc target: missing.md")

    def test_accepts_a_valid_doc_for_every_head_ref(self):
        self.assert_cli_verdict("# Updated guide\n", 0, "doc paths checked on the merge")

    def test_invalid_refs_are_reported_as_could_not_run(self):
        for base_ref, head_ref in (("no-such-base", "HEAD"), ("main", "no-such-head")):
            with self.subTest(base=base_ref, head=head_ref):
                code, _, stderr = self.run_gate(base_ref, head_ref)
                self.assertEqual(2, code)
                self.assertIn("merge docs checks: could not run", stderr)

    def test_detects_docs_with_spaces_and_non_ascii_names(self):
        self.git("checkout", "-q", "main")
        self.write(
            "scripts/test/test_doc_paths.py",
            "from pathlib import Path\n"
            "for p in sorted(Path('docs').rglob('*.md')):\n"
            "    if '(missing.md)' in p.read_text(encoding='utf-8'):\n"
            "        raise SystemExit(f'missing doc target in {p.as_posix()}')\n",
        )
        self.base = self.commit()
        self.git("update-ref", "refs/remotes/origin/main", self.base)

        for branch, rel_path in (
            ("space-doc", "docs/release notes.md"),
            ("unicode-doc", "docs/caf\u00e9.md"),
        ):
            with self.subTest(path=rel_path):
                self.git("checkout", "-q", "-b", branch, self.base)
                self.write(rel_path, "# Notes\n[Broken](missing.md)\n")
                head = self.commit()
                code, stdout, stderr = self.run_gate(self.base, head)
                self.assertEqual(1, code, (stdout, stderr))
                self.assertIn("missing doc target", stdout + stderr)

    def test_ignores_commit_gpgsign_and_repo_hooks_in_throwaway_merge(self):
        # Create a non-fast-forward merge scenario by advancing main independently.
        self.git("checkout", "-q", "main")
        self.write("README.md", "main advance\n")
        self.base = self.commit()

        self.git("checkout", "-q", "change")
        self.write("docs/guide.md", "# Updated guide\n")
        head = self.commit()

        # Enable GPG signing, signature verification, and repo hooks before invoking the gate.
        marker = self.repo / ".hook-ran"
        for hook_name in ("post-checkout", "pre-merge-commit", "post-merge"):
            hook_path = self.repo / "scripts/hooks" / hook_name
            hook_path.parent.mkdir(parents=True, exist_ok=True)
            fake_exe.write(
                hook_path,
                f"#!/bin/sh\necho {hook_name} >> \"{marker}\"\nexit 1\n",
            )
        self.git("config", "core.hooksPath", "scripts/hooks")
        self.git("config", "commit.gpgSign", "true")
        self.git("config", "gpg.program", "/nonexistent/gpg-must-not-run")
        self.git("config", "merge.verifySignatures", "true")

        code, stdout, stderr = self.run_gate(self.base, head)
        self.assertEqual(0, code, (stdout, stderr))
        self.assertIn("doc paths checked on the merge", stdout)
        self.assertFalse(marker.exists(), "git hooks must not execute during throwaway merge")

    def test_refuses_true_merge_conflict(self):
        self.write("docs/guide.md", "# Branch version\n")
        head = self.commit()
        self.git("checkout", "-q", "main")
        self.write("docs/guide.md", "# Main version\n")
        base = self.commit()
        code, stdout, stderr = self.run_gate(base, head)
        self.assertEqual(1, code, (stdout, stderr))
        self.assertIn("does not merge cleanly", stdout + stderr)


if __name__ == "__main__":
    unittest.main()
