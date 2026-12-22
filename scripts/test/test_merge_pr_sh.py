"""scripts/hooks/merge-pr.sh merges exactly the head, title and body it scanned, read from one snapshot of the PR.

Each test builds a throwaway clone (isolated HOME and Git config) whose origin is a local bare repository with
refs/heads/main and refs/pull/7/head, and puts a fake gh first on PATH. The fake serves `pr view` from a state file,
answers `repo view` and `api`, and logs every call. Like GitHub with squash messages set to PR_TITLE / PR_BODY, it
records `<title> (#7)` and the body as they are at merge time (`at_merge`: an edit saved after the last view) unless
the merge passes --subject / --body-file. The real gh never runs. The clone carries this checkout's copies of the scripts
merge-pr.sh runs: privacy_check.py and scripts/ci/changed_ratchets.py with the ratchets it loads (#7977) and the
ratchet_base.py they import. Its main carries the required UI configuration; other baselines are added by individual
tests. The fake answers `repo view` with example/persona, so bodies link that repository's issues.
"""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

SCRIPTS = Path(__file__).resolve().parent.parent
WORD = "quill" + "wren"  # a made-up private word, split so the repository scan of this file does not see it
# The variables that name a build config (privacy_check.CONFIG_ENV): left set, they would point the scan at this
# machine's real config.
_spec = importlib.util.spec_from_file_location("privacy_check", SCRIPTS / "privacy_check.py")
_privacy_check = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_privacy_check)
CONFIG_ENV = set(_privacy_check.CONFIG_ENV)
# The automated merge (docs/operations/pr-review-automation.md) takes the same lock.
sys.path.insert(0, str(SCRIPTS / "operations"))
import pr_watch_merge  # noqa: E402
sys.path.insert(0, str(SCRIPTS / "test"))
import fake_exe  # noqa: E402
import fake_gh  # noqa: E402
from fake_gh import rows  # noqa: E402
sys.path.insert(0, str(SCRIPTS / "hooks"))
import pr_text_check  # noqa: E402

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

RATCHET_SCRIPTS = ("_proc.py", "changed_ratchets.py", "sleep_ratchet.py", "web_font_ratchet.py", "everyday_copy_ratchet.py",
                   "ui_placement_ratchet.py", "ui_placement_parity.py", "ui_placement_baseline.json",
                   "wire_types_ratchet.py", "merge_wire_types.py",
                   "merge_assistant_root.py", "docs_english_ratchet.py", "merge_docs_checks.py", "merge_gofmt.py",
                   "merge_verify.py", "go_failure_compare.py", "voice_package_record.py", "ratchet_base.py")  # scripts/ci
GO_TEST = "server/internal/demo/demo_test.go"

class MergePrTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="merge-pr-test-")
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.repo, self.home, self.origin, bin_dir = root / "repo", root / "home", root / "origin.git", root / "bin"
        for d in (self.repo, self.home, bin_dir):
            d.mkdir()
        fake_gh.write(bin_dir)
        self.state, self.log = root / "state.json", root / "gh.log"
        self.env = {k: v for k, v in os.environ.items()
                    if not k.startswith(("GIT_", "GH_", "PYTHON")) and k not in CONFIG_ENV}
        self.env.update({"HOME": str(self.home), "XDG_CONFIG_HOME": str(self.home / ".config"),
                         "PATH": str(bin_dir) + os.pathsep + os.environ["PATH"],
                         "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
                         "GIT_AUTHOR_NAME": "Test User", "GIT_AUTHOR_EMAIL": "test@example.com",
                         "GIT_COMMITTER_NAME": "Test User", "GIT_COMMITTER_EMAIL": "test@example.com",
                         "PERSONA_MERGE_SKIP_VERIFY": "1",
                         "FAKE_GH_STATE": str(self.state), "FAKE_GH_LOG": str(self.log)})
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text(WORD + "\n", encoding="utf-8")
        self.git("init", "-q", "--bare", str(self.origin))
        self.git("init", "-q", "-b", "main")
        self.git("config", "commit.gpgSign", "false")
        self.git("remote", "add", "origin", str(self.origin))
        (self.repo / "scripts").mkdir()
        shutil.copy2(SCRIPTS / "privacy_check.py", self.repo / "scripts/privacy_check.py")
        shutil.copytree(SCRIPTS / "hooks", self.repo / "scripts/hooks")
        (self.repo / "scripts/ci").mkdir()
        for name in RATCHET_SCRIPTS:
            shutil.copy2(SCRIPTS / "ci" / name, self.repo / "scripts/ci" / name)
        shutil.copytree(SCRIPTS / "ci/ui_governance", self.repo / "scripts/ci/ui_governance",
                        ignore=shutil.ignore_patterns("__pycache__"))
        (self.repo / "spec/ui-governance").mkdir(parents=True)
        catalog = "spec/ui-governance/slots.json"
        shutil.copy2(SCRIPTS.parent / catalog, self.repo / catalog)
        for rel in ("scripts/test/core_paths.py", "scripts/test/module_classification.py", "scripts/ci/android-shards.py",
                    "schema/core-paths.txt", "schema/module-classification.txt", "android/settings.gradle.kts"):
            (self.repo / rel).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS.parent / rel, self.repo / rel)  # what core-change-check.py reads
        (self.repo / "config.example.json").write_text("{}\n", encoding="utf-8", newline="\n")
        self.git("add", ".")
        self.git("commit", "-q", "-m", "Initial")
        self.git("push", "-q", "origin", "main")

    def git(self, *args):
        result = subprocess.run(("git",) + args, cwd=self.repo, env=self.env, capture_output=True, encoding="utf-8",
                                timeout=30)
        if result.returncode:
            self.fail(result.stdout + result.stderr)
        return result.stdout.strip()

    def open_pr(self, message="Add notes", content="Public notes.\n", files=None):
        """A commit on top of main (notes.md, or files: {path: text}) pushed as refs/pull/7/head; returns its sha."""
        self.git("checkout", "-q", "-B", "feature", "main")
        files = files or {"notes.md": content}
        for path, text in files.items():
            (self.repo / path).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / path).write_text(text, encoding="utf-8", newline="\n")
        self.git("add", "--", *files)
        self.git("commit", "-q", "-m", message)
        self.git("push", "-q", "origin", "+HEAD:refs/pull/7/head")
        return self.git("rev-parse", "HEAD")

    def view(self, head, **fields):
        return dict({"headRefOid": head, "headRefName": "fix/7-notes", "isCrossRepository": False,
                     "baseRefName": "main", "title": "fix: add notes", "body": "Adds notes.\n\nFixes #6"}, **fields)

    def merge_pr(self, pr, at_merge=None, arg="7", extra_args=()):
        self.state.write_text(json.dumps({"pr": pr, "at_merge": at_merge}), encoding="utf-8")
        result = subprocess.run([host_bash.bash(), str(self.repo / "scripts/hooks/merge-pr.sh")] + list(extra_args) + [arg],
                                cwd=self.repo, env=self.env, capture_output=True, encoding="utf-8", timeout=60)
        calls = [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines()] if self.log.exists() else []
        return result, calls

    def merges(self, calls):
        return [c for c in calls if c["argv"][:2] == ["pr", "merge"]]

    def merge_with_files(self, files, labels=(), body="Adds notes.\n\nFixes #6", api_files=None):
        """Merge a PR whose commit adds `files` (paths). The fake files API answers `api_files` (default: nothing at all):
        the check reads the verified head's diff, so what the API says must not matter."""
        head = self.open_pr(files={f: ("package x\n" if f.endswith(".go") else "x\n") for f in files})
        pr = self.view(head, body=body, labels=[{"name": n} for n in labels])
        self.state.write_text(json.dumps({"pr": pr, "files": rows(*(api_files or []))}), encoding="utf-8")
        result = subprocess.run([host_bash.bash(), str(self.repo / "scripts/hooks/merge-pr.sh"), "7"], cwd=self.repo, env=self.env,
                                capture_output=True, encoding="utf-8", timeout=60)
        calls = [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines()] if self.log.exists() else []
        return result, calls

    def test_a_core_change_merges_without_the_label_advisory(self):
        """core-change-check.py (#17195): a PR that changes a core path merges without the label; the check is advisory."""
        core = ["server/internal/hub/hub.go"]
        why = "Fixes #6\n\n## Why this must change the core\n\nThe hub must route the new frame.\n"
        for name, labels, body in (("no label, no section", (), "Fixes #6"), ("no label", (), why),
                                   ("no section", ("core-change",), "Fixes #6"),
                                   ("with label and reason", ("core-change",), why)):
            with self.subTest(name):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_with_files(core, labels, body)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(len(self.merges(calls)), 1)
        self.log.unlink(missing_ok=True)
        result, calls = self.merge_with_files(core, ("core-change",), why)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)
        self.assertEqual(len([c for c in calls if c["argv"][:2] == ["pr", "view"]]), 1)  # still one snapshot

    def test_module_docs_and_tests_only_changes_merge_untouched(self):
        for name, files in (("module", ["server/internal/modules/voice/voice.go", "web/src/modules/lark/a.ts"]),
                            ("docs", ["docs/architecture/core-and-modules.md"]),
                            ("tests", ["server/internal/hub/hub_test.go", "web/src/lib/model-config.test.ts"]),
                            ("panel only", ["web/src/views/chat/TeamPanel.tsx", "web/src/lib/model-panel.ts",
                                            "android/feature/agents/src/main/kotlin/A.kt"])):
            with self.subTest(name):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_with_files(files)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(len(self.merges(calls)), 1)

    def test_a_headless_web_file_is_core(self):
        # #17195: a headless (core) file merges without a label now; the check is advisory.
        result, calls = self.merge_with_files(["web/src/lib/model-config.ts"])
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("web/src/lib/model-config.ts", result.stdout)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_the_check_reads_the_verified_head_not_the_files_api(self):
        """The files come from the diff of the head merge-pr.sh verified: an API that says nothing (or something else,
        as it would if the PR moved after the check) changes no verdict."""
        for name, api in (("api empty", []), ("api names a panel file", ["web/src/views/shell/chat/ChatView.tsx"])):
            with self.subTest(name):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_with_files(["server/internal/hub/hub.go"], api_files=api)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)  # merges now (#17195)
                self.assertIn("server/internal/hub/hub.go", result.stdout)
                self.assertEqual(len(self.merges(calls)), 1)
                # no files list read from the API (the delete-branch call after merging is fine)
                self.assertEqual([c for c in calls if c["argv"][:1] == ["api"] and "/files" in c["argv"][1]], [])

    def test_a_rename_out_of_a_core_path_counts(self):
        self.git("checkout", "-q", "main")
        (self.repo / "web/src/lib").mkdir(parents=True)
        (self.repo / "web/src/lib/model-config.ts").write_text("export const a = 1;\n" * 20, encoding="utf-8", newline="\n")
        self.git("add", ".")
        self.git("commit", "-q", "-m", "A headless file")
        self.git("push", "-q", "origin", "main")
        self.git("checkout", "-q", "-B", "feature", "main")
        (self.repo / "web/src/modules/lark").mkdir(parents=True)
        self.git("mv", "web/src/lib/model-config.ts", "web/src/modules/lark/model-config.ts")
        self.git("commit", "-q", "-m", "Move it into a module")
        self.git("push", "-q", "origin", "+HEAD:refs/pull/7/head")
        pr = self.view(self.git("rev-parse", "HEAD"))
        result, calls = self.merge_pr(pr)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)  # merges now (#17195)
        self.assertIn("web/src/lib/model-config.ts", result.stdout)  # the name it moved away from
        self.assertEqual(len(self.merges(calls)), 1)

    def test_web_first_screen_low_room_is_an_advisory(self):
        """A web PR's final reported build line is re-surfaced below 3,000 B, never changing the merge verdict."""
        for room in (2999, 3000, 3001):
            with self.subTest(room=room):
                self.log.unlink(missing_ok=True)
                line = (f"startup-preload: first screen en 100 B, ja 200 B; {room:,} B left under "
                        "FIRST_SCREEN_BUDGET (ja)")
                head = self.open_pr(files={
                    "web/src/demo.ts": "export const demo = true;\n",
                    "web/src/startup-preload.ts": "export const FIRST_SCREEN_LOW_ROOM = 3_000;\n",
                })
                result, calls = self.merge_pr(self.view(head, body="Final build:\n\n```text\n" + line + "\n```\n\nFixes #6"))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(len(self.merges(calls)), 1)
                if room < 3000:
                    self.assertIn("merge-pr: web first-screen advisory: " + line, result.stdout)
                else:
                    self.assertNotIn("web first-screen advisory", result.stdout + result.stderr)

    def test_web_first_screen_advisory_uses_the_last_line_and_skips_non_web(self):
        low = "startup-preload: first screen en 100 B, ja 200 B; 2,999 B left under FIRST_SCREEN_BUDGET (ja)"
        enough = "startup-preload: first screen en 100 B, ja 200 B; 3,000 B left under FIRST_SCREEN_BUDGET (ja)"
        cases = (
            ("non-web", {"notes.md": "x\n"}, low, False),
            ("web without evidence", {"web/src/demo.ts": "x\n"}, "No build line.", False),
            ("last line is final", {
                "web/src/demo.ts": "x\n",
                "web/src/startup-preload.ts": "export const FIRST_SCREEN_LOW_ROOM = 3_000;\n",
            }, low + "\n" + enough, False),
        )
        for name, files, evidence, warns in cases:
            with self.subTest(name):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_pr(self.view(self.open_pr(files=files), body=evidence + "\n\nFixes #6"))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(len(self.merges(calls)), 1)
                self.assertEqual("merge-pr: web first-screen advisory" in result.stdout, warns)

    def test_merges_the_scanned_head_title_and_body_once(self):
        head = self.open_pr()
        result, calls = self.merge_pr(self.view(head))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        [merge] = self.merges(calls)
        argv = merge["argv"]
        self.assertIn("--squash", argv)
        self.assertEqual(argv[argv.index("--match-head-commit") + 1], head)
        self.assertEqual(argv[argv.index("--repo") + 1], "example/persona")
        self.assertEqual(merge["subject"], "fix: add notes (#7)")
        self.assertEqual(merge["body"], "Adds notes.\n\nFixes #6")
        # Git Bash's / is its install folder, as Windows Python sees it.
        root = "/" if os.name != "nt" else os.path.normpath(
            subprocess.run([host_bash.bash(), "-c", "cd / && pwd -W"], capture_output=True, encoding="utf-8").stdout.strip())
        self.assertEqual(merge["cwd"], root)
        self.assertEqual(len([c for c in calls if c["argv"][:2] == ["pr", "view"]]), 1)  # one snapshot
        self.assertIn(["api", "-X", "DELETE", "repos/example/persona/git/refs/heads/fix/7-notes"],
                      [c["argv"] for c in calls])

    def test_an_edit_after_the_scan_does_not_reach_the_merge(self):
        head = self.open_pr()
        edited = self.view(head, title="fix: " + WORD, body="Now names " + WORD + ".")
        result, calls = self.merge_pr(self.view(head), at_merge=edited)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        [merge] = self.merges(calls)
        self.assertEqual((merge["subject"], merge["body"]), ("fix: add notes (#7)", "Adds notes.\n\nFixes #6"))

    def test_a_private_word_blocks_the_merge(self):
        cases = {"title": ({}, {"title": "fix: " + WORD}), "body": ({}, {"body": "Tested on " + WORD + "."}),
                 "commit message": ({"message": "Add " + WORD + " notes"}, {}),
                 "file": ({"content": "Runs on " + WORD + ".\n"}, {})}
        for name, (commit, fields) in cases.items():
            with self.subTest(name):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_pr(self.view(self.open_pr(**commit), **fields))
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("not merged", result.stderr)
                self.assertEqual(self.merges(calls), [])

    def test_a_ratchet_failure_the_merge_would_add_blocks_it(self):
        """A fixed sleep the PR adds to a Go test stops the merge (changed_ratchets.py); marked sleep-ok, it merges."""
        self.git("checkout", "-q", "main")
        for name in ("sleep_baseline.json", "web_font_baseline.json"):
            (self.repo / "scripts/ci" / name).write_text("{}\n", encoding="utf-8", newline="\n")
        self.git("add", "scripts/ci")
        self.git("commit", "-q", "-m", "Baselines")
        self.git("push", "-q", "origin", "main")
        wait = "package demo\n\nfunc TestWait(t *testing.T) {\n\ttime.Sleep(time.Second)%s\n}\n"
        result, calls = self.merge_pr(self.view(self.open_pr(files={GO_TEST: wait % ""})))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(GO_TEST + ": 1 time.Sleep call(s), baseline 0", result.stderr)
        self.assertIn("not merged: fix the ratchet failures", result.stderr)
        self.assertEqual(self.merges(calls), [])
        self.log.unlink()
        result, calls = self.merge_pr(self.view(self.open_pr(files={GO_TEST: wait % " // sleep-ok: the child exits"})))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_unverifiable_web_and_new_native_actions_stop_the_merge(self):
        for path, source, diagnostic in (
            ("web/src/views/shell/chat/ChatView.tsx", "function Header() { return null; }", "TypeScript"),
            ("apple/Persona/Views/Chat/ChatView.swift", ".toolbar { ToolbarItem { Button(action: run) {} } }", "1 new Button"),
        ):
            with self.subTest(path=path):
                result, calls = self.merge_pr(self.view(self.open_pr(files={path: source})))
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(diagnostic, result.stderr)
                self.assertEqual(self.merges(calls), [])

    def test_a_new_shell_action_blocks_the_merge(self):
        source = "@Builder phoneHeader() { Button(label).onClick(open) }"
        head = self.open_pr(files={"harmony/entry/src/main/ets/pages/Index.ets": source})
        result, calls = self.merge_pr(self.view(head))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("new Button", result.stderr)
        self.assertEqual(self.merges(calls), [])

    def test_core_ui_governance_is_a_hard_block_even_with_verify_bypass_and_no_remote_check(self):
        """6D: the Core UI Governance gate is part of the unconditional changed-ratchets step, so
        PERSONA_MERGE_SKIP_VERIFY=1 (which only skips merge_verify.py) cannot bypass it. merge-pr.sh trusts its own
        exact-head gate and never polls remote check statuses; a missing/pending remote check therefore cannot open
        the merge, and a local violation still refuses it."""
        self.assertEqual(self.env.get("PERSONA_MERGE_SKIP_VERIFY"), "1")
        head = self.open_pr(files={"harmony/entry/src/main/ets/pages/Index.ets":
                                   "@Builder phoneHeader() { Button(label).onClick(open) }"})
        result, calls = self.merge_pr(self.view(head))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("new Button", result.stderr)
        self.assertIn("not merged: fix the ratchet failures", result.stderr)
        self.assertEqual(self.merges(calls), [])
        # No remote check-status/read call may substitute for or override the local gate.
        self.assertFalse(
            [c for c in calls if c["argv"][:1] == ["api"] and
             any("check-runs" in a or a.endswith("/statuses") or "/checks" in a for a in c["argv"])],
            [c["argv"] for c in calls if c["argv"][:1] == ["api"]])

    def test_an_unformatted_go_file_blocks_the_merge(self):
        """The Go files the PR changes under server/ must be gofmt-formatted (merge_gofmt.py); formatted, it merges."""
        path = "server/internal/demo/demo.go"
        result, calls = self.merge_pr(self.view(self.open_pr(files={path: "package demo\nfunc  F() {}\n"})))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("needs formatting (run gofmt -w): " + path, result.stderr)
        self.assertEqual(self.merges(calls), [])
        result, calls = self.merge_pr(self.view(self.open_pr(files={path: "package demo\n\nfunc F() {}\n"})))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_a_pr_that_only_lowers_a_count_merges(self):
        """A count under its baseline is not a failure (docs/operations/testing.md, "Count ratchets"), so a PR that takes
        a sleep out and leaves the baseline merges; lowering the baseline is tidying for later."""
        wait = "package demo\n\nfunc TestWait(t *testing.T) {\n%s}\n"
        self.git("checkout", "-q", "main")
        (self.repo / GO_TEST).parent.mkdir(parents=True, exist_ok=True)
        (self.repo / GO_TEST).write_text(wait % "\ttime.Sleep(time.Second)\n", encoding="utf-8", newline="\n")
        (self.repo / "scripts/ci/sleep_baseline.json").write_text(json.dumps({GO_TEST: 1}) + "\n", encoding="utf-8", newline="\n")
        (self.repo / "scripts/ci/web_font_baseline.json").write_text("{}\n", encoding="utf-8", newline="\n")
        self.git("add", "scripts/ci", GO_TEST)
        self.git("commit", "-q", "-m", "Baselines")
        self.git("push", "-q", "origin", "main")
        result, calls = self.merge_pr(self.view(self.open_pr(files={GO_TEST: wait % ""})))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_a_description_that_links_no_issue_is_refused(self):
        """#22564: the PR links an issue, as pr-needs-issue.yml asks; the workflow only runs when dispatched by hand."""
        head = self.open_pr()
        for body in ("Adds notes.", "Adds notes.\n\n`Fixes #6`", "Adds notes.\n\n<!-- Fixes #6 -->",
                     "Adds notes.\n\n```\nFixes #6\n```", "Fixes other/repo#6"):
            with self.subTest(body):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_pr(self.view(head, body=body))
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("links no issue", result.stderr)
                self.assertIn("not merged: edit the PR title or description", result.stderr)
                self.assertEqual(self.merges(calls), [])
        for body in ("refs: #6", "Closes example/persona#6", "See https://github.com/example/persona/issues/6.",
                     "RESOLVED #6"):
            with self.subTest(body):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_pr(self.view(head, body=body))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(len(self.merges(calls)), 1)

    def test_a_bot_or_release_pr_needs_no_issue(self):
        head = self.open_pr()
        for author in ({"login": "dependabot[bot]"}, {"login": "renovate", "is_bot": True}):
            with self.subTest(author):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_pr(self.view(head, body="Bumps a dependency.", author=author))
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(len(self.merges(calls)), 1)
        self.release_gate(0)
        self.log.unlink(missing_ok=True)
        result, calls = self.merge_pr(self.view(head, title="release: v1.4.0", body="Release candidate.",
                                                author={"login": "someone", "is_bot": False}))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_a_title_or_description_that_is_not_english_is_refused(self):
        """English only; CJK text may stand only as quoted data: code, a fenced block, a comment or quotes."""
        head = self.open_pr()
        for fields, where in (({"title": "fix: \u4fee\u590d\u901a\u77e5"}, "the title is not English"),
                              ({"body": "## \u6539\u4e86\u4ec0\u4e48\n\nFixes #6"}, "the description is not English (line 1)"),
                              ({"body": "So \u5168\u90e8\u673a\u5668 is hidden.\n\nFixes #6"}, "(line 1)"),
                              ({"body": "Fixes #6\n\n\u30bf\u30b9\u30af and \ud0dc\uc2a4\ud06c"}, "(line 3)")):
            with self.subTest(fields):
                self.log.unlink(missing_ok=True)
                result, calls = self.merge_pr(self.view(head, **fields))
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(where, result.stderr)
                self.assertIn("quote data in `code`", result.stderr)
                self.assertEqual(self.merges(calls), [])
        quoted = ("The label `\u4efb\u52a1` and \"\u4e3b\u5bf9\u8bdd\" and \u201c\u5f85\u529e\u201d and "
                  "\u300c\u5c55\u5f00\u300d stay.\n\n```text\n\u6d4b\u8bd5 hub \u5df2\u90e8\u7f72\n```\n"
                  "<!-- \u6ce8\u91ca -->\n\nFixes #6 \u2014 punctuation like \u2192 and \u00d7 is fine.")
        self.log.unlink(missing_ok=True)
        result, calls = self.merge_pr(self.view(head, title="fix(web): rename `\u4efb\u52a1`", body=quoted))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_a_raised_baseline_blocks_the_merge(self):
        """changed_ratchets.py refuses a PR that raises any ratchet baseline (#22564); lowering one merges."""
        tokens = "apple/PersonaTests/TokenBaseline.json"
        self.git("checkout", "-q", "main")
        (self.repo / tokens).parent.mkdir(parents=True, exist_ok=True)
        (self.repo / tokens).write_text(json.dumps({"Persona/App/A.swift": {"padding": 2}}) + "\n", encoding="utf-8", newline="\n")
        self.git("add", tokens)
        self.git("commit", "-q", "-m", "Token baseline")
        self.git("push", "-q", "origin", "main")
        result, calls = self.merge_pr(self.view(self.open_pr(files={tokens: json.dumps(
            {"Persona/App/A.swift": {"padding": 3}}) + "\n"})))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(tokens + ": Persona/App/A.swift/padding: 2 -> 3", result.stderr)
        self.assertIn("baselines only go down", result.stderr)
        self.assertEqual(self.merges(calls), [])
        self.log.unlink()
        result, calls = self.merge_pr(self.view(self.open_pr(files={tokens: json.dumps(
            {"Persona/App/A.swift": {"padding": 1}}) + "\n"})))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_a_moved_head_is_refused(self):
        self.open_pr()
        result, calls = self.merge_pr(self.view(self.git("rev-parse", "main")))
        self.assertEqual(result.returncode, 1)
        self.assertIn("moved", result.stderr)
        self.assertEqual(self.merges(calls), [])

    def release_gate(self, code):
        """A stand-in for scripts/operations/release_merge_gate.py that records its arguments and answers `code`;
        returns the file it records them in, one JSON list a call."""
        record = self.home / "release-gate.log"
        gate = self.repo / "scripts/operations/release_merge_gate.py"
        gate.parent.mkdir(exist_ok=True)
        # os.fsencode undoes the surrogate escapes a non-UTF-8 locale gives argv, so the title reads as it was sent
        gate.write_text("import json, os, sys\n"
                        "with open(%r, 'a', encoding='utf-8') as f:\n"
                        "    f.write(json.dumps([os.fsencode(a).decode('utf-8') for a in sys.argv[1:]]) + '\\n')\n"
                        "sys.exit(%d)\n" % (str(record), code), encoding="utf-8", newline="\n")
        return record

    def test_a_release_pr_waits_for_the_release_gate(self):
        """A release PR merges only when its gate has verified the exact merge result (#20658): the gate gets the PR,
        the head and the title of the snapshot the merge uses, and its refusal stops the merge."""
        record = self.release_gate(1)
        head = self.open_pr()
        result, calls = self.merge_pr(self.view(head, title="release: 1.4.0"))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual([json.loads(line) for line in record.read_text(encoding="utf-8").splitlines()], [["7", head, "release: 1.4.0"]])
        self.assertEqual(self.merges(calls), [])

    def test_a_release_title_is_read_in_any_locale(self):
        """The title is read as UTF-8 whatever the locale's encoding (#20658). A read that failed used to leave the title
        empty and skip the gate: on Windows its inline /tmp path was never converted, and a non-ASCII title fails the
        same way under a locale that is not UTF-8."""
        record = self.release_gate(1)
        head = self.open_pr()
        title = "release: 1.4.0 \N{EM DASH} notes"
        self.env.update({"LC_ALL": "C", "LANG": "C", "PYTHONUTF8": "0", "PYTHONCOERCECLOCALE": "0"})
        result, calls = self.merge_pr(self.view(head, title=title))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertTrue(record.exists(), "the release gate never ran: " + result.stderr)
        self.assertEqual([json.loads(line) for line in record.read_text(encoding="utf-8").splitlines()], [["7", head, title]])
        self.assertEqual(self.merges(calls), [])

    def test_a_cross_repository_branch_is_not_deleted(self):
        result, calls = self.merge_pr(self.view(self.open_pr(), isCrossRepository=True))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)
        self.assertEqual([c for c in calls if c["argv"][0] == "api" and "-X" in c["argv"]], [])  # no DELETE (the files read is a GET)

    def test_a_clone_without_remote_tracking_refs_scans_the_fetched_base(self):
        self.git("config", "--unset-all", "remote.origin.fetch")
        self.git("update-ref", "-d", "refs/remotes/origin/main")
        result, calls = self.merge_pr(self.view(self.open_pr()))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_a_competing_fetch_between_the_two_fetches_cannot_change_the_merged_base(self):
        """The watcher preparing a worktree in the same clone fetches the PR head into the shared FETCH_HEAD (#16759).
        That fetch is made to land between merge-pr.sh's own base and head fetches; the base it verified must still
        merge, because each fetch lands in its own ref instead of FETCH_HEAD."""
        head = self.open_pr()
        base = self.git("rev-parse", "main")
        real_git = shutil.which("git")
        wrapper = fake_exe.write(Path(self.env["PATH"].split(os.pathsep)[0]) / "git",
                                 "#!/bin/sh\n\"%s\" \"$@\"\nstatus=$?\n"
                                 "case \" $* \" in\n"
                                 "  (*\" fetch \"*\" refs/heads/main\"*) \"%s\" -C \"%s\" fetch -q origin pull/7/head ;;\n"
                                 "esac\nexit $status\n" % (real_git, real_git, self.repo))
        try:
            result, calls = self.merge_pr(self.view(head), extra_args=["--expect-head", head, "--expect-base", base])
        finally:
            wrapper.unlink()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)

    def test_expected_head_and_base_are_required(self):
        head = self.open_pr()
        base = self.git("rev-parse", "main")
        expected = ["--expect-head", head, "--expect-base", base]
        result, calls = self.merge_pr(self.view(head), extra_args=expected)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.merges(calls)), 1)
        for args in (["--expect-head", "f" * 40, "--expect-base", base],
                     ["--expect-head", head, "--expect-base", "f" * 40]):
            self.log.unlink(missing_ok=True)
            result, calls = self.merge_pr(self.view(head), extra_args=args)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(self.merges(calls), [])

    def test_a_held_lock_makes_the_merge_wait(self):
        """Another merge-pr.sh (flock, or msvcrt.locking on Windows) or pr_watch_merge holding the lock blocks this one."""
        def raw_lock():
            fd = os.open(self.repo / ".git/persona-pr-merge.lock", os.O_RDWR | os.O_CREAT, 0o600)
            if os.name == "nt":
                import msvcrt
                msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(fd, fcntl.LOCK_EX)
            return lambda: os.close(fd)

        def watcher_lock():
            return pr_watch_merge.merge_lock(str(self.repo)).close

        for name, hold in (("merge-pr.sh", raw_lock), ("pr_watch_merge", watcher_lock)):
            with self.subTest(name):
                self.log.unlink(missing_ok=True)
                self.state.write_text(json.dumps({"pr": self.view(self.open_pr()), "at_merge": None}), encoding="utf-8")
                release = hold()
                try:
                    proc = subprocess.Popen([host_bash.bash(), str(self.repo / "scripts/hooks/merge-pr.sh"), "7"],
                                            cwd=self.repo, env=self.env, stdout=subprocess.PIPE,
                                            stderr=subprocess.PIPE, encoding="utf-8")
                    self.addCleanup(lambda p=proc: p.poll() is None and p.kill())
                    with self.assertRaises(subprocess.TimeoutExpired):
                        proc.wait(timeout=3)
                    self.assertFalse(self.log.exists())  # gh has not run
                finally:
                    release()
                out, err = proc.communicate(timeout=60)
                self.assertEqual(proc.returncode, 0, out + err)
                calls = [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines()]
                self.assertEqual(len(self.merges(calls)), 1)

    def test_a_non_number_is_refused_before_gh_runs(self):
        result, calls = self.merge_pr(self.view("0" * 40), arg="7a")
        self.assertEqual(result.returncode, 2)
        self.assertEqual(calls, [])

    def test_antigravity_ts_manifest_gate_refuses_stale_and_merges_synced(self):
        import hashlib
        def h(text):
            return hashlib.sha256(text.encode("utf-8")).hexdigest()

        ts = "export const v = 1;\n"
        js = "export const v=1;\n"
        tsconfig = '{"compilerOptions":{"strict":true}}\n'
        build_js = "console.log('build');\n"
        manifest = json.dumps({
            "version": 1,
            "esbuildVersion": "0.28.2",
            "tsconfigSha256": h(tsconfig),
            "buildScriptSha256": h(build_js),
            "typeDeclarations": {},
            "files": {
                "src/mod.ts": {
                    "srcSha256": h(ts),
                    "out": "lib/mod.js",
                    "outSha256": h(js),
                },
            },
        }, indent=2) + "\n"

        # Stale lib/mod.js (without Node on PATH): refused before gh merge runs.
        stale_files = {
            "integrations/antigravity/tsconfig.json": tsconfig,
            "integrations/antigravity/scripts/build.mjs": build_js,
            "integrations/antigravity/src/mod.ts": ts,
            "integrations/antigravity/lib/mod.js": "export const v=999;\n",
            "integrations/antigravity/.build-manifest.json": manifest,
        }
        stale_head = self.open_pr(files=stale_files)
        no_node_env = dict(self.env, PATH=os.pathsep.join([str(Path(self.env["PATH"].split(os.pathsep)[0])),
                                                           str(Path(sys.executable).parent), "/usr/bin", "/bin"]))
        self.state.write_text(json.dumps({"pr": self.view(stale_head), "at_merge": None}), encoding="utf-8")
        stale_res = subprocess.run([host_bash.bash(), str(self.repo / "scripts/hooks/merge-pr.sh"), "7"],
                                   cwd=self.repo, env=no_node_env, capture_output=True, encoding="utf-8", timeout=60)
        stale_calls = [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines()] if self.log.exists() else []
        self.assertNotEqual(stale_res.returncode, 0)
        self.assertEqual(self.merges(stale_calls), [])
        self.assertIn("antigravity build manifest:", stale_res.stderr)

        # Synced build outputs (without Node on PATH): merges cleanly.
        self.log.unlink(missing_ok=True)
        synced_head = self.open_pr(files={**stale_files, "integrations/antigravity/lib/mod.js": js})
        self.state.write_text(json.dumps({"pr": self.view(synced_head), "at_merge": None}), encoding="utf-8")
        ok_res = subprocess.run([host_bash.bash(), str(self.repo / "scripts/hooks/merge-pr.sh"), "7"],
                                cwd=self.repo, env=no_node_env, capture_output=True, encoding="utf-8", timeout=60)
        ok_calls = [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines()] if self.log.exists() else []
        self.assertEqual(ok_res.returncode, 0, ok_res.stdout + ok_res.stderr)
        self.assertEqual(len(self.merges(ok_calls)), 1)

    def _init_go_module_on_main(self):
        self.git("checkout", "-q", "main")
        files = {
            "server/go.mod": "module example.com/mergepr/server\n\ngo 1.22\n",
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 1 }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) {\n\tif Value() != 1 {\n\t\tt.Fatalf(\"got %d\", Value())\n\t}\n}\n"
            ),
        }
        for rel, text in files.items():
            path = self.repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text, encoding="utf-8", newline="\n")
        self.git("add", "server")
        self.git("commit", "-q", "-m", "Add server module")
        self.git("push", "-q", "origin", "main")

    def _run_merge_with_env(self, pr, extra_env=None, enable_verify=True):
        env = dict(self.env)
        if enable_verify:
            env.pop("PERSONA_MERGE_SKIP_VERIFY", None)
        if extra_env:
            env.update(extra_env)
        self.state.write_text(json.dumps({"pr": pr, "at_merge": None}), encoding="utf-8")
        result = subprocess.run([host_bash.bash(), str(self.repo / "scripts/hooks/merge-pr.sh"), "7"],
                                cwd=self.repo, env=env, capture_output=True, encoding="utf-8", timeout=90)
        calls = [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines()] if self.log.exists() else []
        return result, calls

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_merge_verify_passes_clean_go_pr_and_refuses_compile_and_test_breaks(self):
        self._init_go_module_on_main()
        work_tmp = self.home / "verify-tmp"
        work_tmp.mkdir()
        tmp_env = {"PERSONA_MERGE_VERIFY_TMPDIR": str(work_tmp)}

        # Clean Go PR merges.
        head_ok = self.open_pr(files={
            "server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return Value() + 1 }\n",
        })
        res_ok, calls_ok = self._run_merge_with_env(self.view(head_ok), tmp_env)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        self.assertEqual(len(self.merges(calls_ok)), 1)
        self.assertEqual(list(work_tmp.glob("merge-verify-*")), [])

        # Failing test is refused with dedicated exit 3, package/test name, and opt-out hint, and cleaned up.
        self.log.unlink(missing_ok=True)
        head_fail = self.open_pr(files={
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 99 }\n",
        })
        res_fail, calls_fail = self._run_merge_with_env(self.view(head_fail), tmp_env)
        self.assertEqual(res_fail.returncode, 3, res_fail.stdout + res_fail.stderr)
        self.assertEqual(self.merges(calls_fail), [])
        self.assertIn("TestValue", res_fail.stderr)
        self.assertIn("PERSONA_MERGE_SKIP_VERIFY=1", res_fail.stderr)
        self.assertEqual(list(work_tmp.glob("merge-verify-*")), [])
        worktrees = [ln for ln in self.git("worktree", "list", "--porcelain").splitlines() if ln.startswith("worktree ")]
        self.assertEqual(len(worktrees), 1, worktrees)

        # Opt-out bypasses verification, logs a warning, and merges.
        self.log.unlink(missing_ok=True)
        res_skip, calls_skip = self._run_merge_with_env(
            self.view(head_fail), {**tmp_env, "PERSONA_MERGE_SKIP_VERIFY": "1"},
        )
        self.assertEqual(res_skip.returncode, 0, res_skip.stdout + res_skip.stderr)
        self.assertIn("PERSONA_MERGE_SKIP_VERIFY=1", res_skip.stderr)
        self.assertEqual(len(self.merges(calls_skip)), 1)

        # Compile break against moved main is refused with exit 3 and cleaned up.
        self.log.unlink(missing_ok=True)
        head_caller = self.open_pr(files={
            "server/pkg/caller/caller.go": (
                "package caller\n\nimport \"example.com/mergepr/server/pkg/api\"\n\n"
                "func Call() int { return api.Value() }\n"
            ),
        })
        self.git("checkout", "-q", "main")
        (self.repo / "server/pkg/api/api.go").write_text("package api\n\nfunc Value(n int) int { return n }\n",
                                                         encoding="utf-8", newline="\n")
        (self.repo / "server/pkg/api/api_test.go").write_text(
            "package api\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { if Value(1) != 1 { t.Fatal() } }\n",
            encoding="utf-8", newline="\n",
        )
        self.git("add", "server/pkg/api")
        self.git("commit", "-q", "-m", "Change Value signature on main")
        self.git("push", "-q", "origin", "main")
        res_compile, calls_compile = self._run_merge_with_env(self.view(head_caller), tmp_env)
        self.assertEqual(res_compile.returncode, 3, res_compile.stdout + res_compile.stderr)
        self.assertEqual(self.merges(calls_compile), [])
        self.assertIn("go build ./... failed in server", res_compile.stderr)
        self.assertIn("example.com/mergepr/server/pkg/caller", res_compile.stderr)
        self.assertIn("PERSONA_MERGE_SKIP_VERIFY=1", res_compile.stderr)
        self.assertEqual(list(work_tmp.glob("merge-verify-*")), [])

    def test_merge_verify_timeout_refuses_and_cleans_up(self):
        self._init_go_module_on_main()
        head = self.open_pr(files={
            "server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n",
        })
        work_tmp = self.home / "verify-timeout-tmp"
        work_tmp.mkdir()
        slow_bin = self.home / "slow-bin"
        slow_bin.mkdir()
        fake_exe.write(slow_bin / "go", fake_exe.PYTHON + "import time\ntime.sleep(30)\n")
        res, calls = self._run_merge_with_env(
            self.view(head),
            {
                "PATH": str(slow_bin) + os.pathsep + self.env["PATH"],
                "PERSONA_MERGE_VERIFY_TMPDIR": str(work_tmp),
                "PERSONA_MERGE_VERIFY_BUILD_TIMEOUT": "1",
            },
        )
        self.assertEqual(res.returncode, 2, res.stdout + res.stderr)
        self.assertEqual(self.merges(calls), [])
        self.assertIn("timed out", res.stderr)
        self.assertIn("PERSONA_MERGE_SKIP_VERIFY=1", res.stderr)
        self.assertEqual(list(work_tmp.glob("merge-verify-*")), [])
        worktrees = [ln for ln in self.git("worktree", "list", "--porcelain").splitlines() if ln.startswith("worktree ")]
        self.assertEqual(len(worktrees), 1, worktrees)

    def test_merge_verify_base_move_during_verification_exits_2_without_merging(self):
        """S-6 (X2): if origin/main advances while merge_verify.py runs, merge-pr.sh exits 2 and does not merge."""
        self._init_go_module_on_main()
        head = self.open_pr(files={
            "server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n",
        })
        mover = self.home / "mover"
        self.git("clone", "-q", "-b", "main", str(self.origin), str(mover))
        subprocess.run(["git", "-C", str(mover), "config", "commit.gpgSign", "false"], check=True, env=self.env)
        (mover / "out_of_lock.txt").write_text("moved\n", encoding="utf-8", newline="\n")
        subprocess.run(["git", "-C", str(mover), "add", "out_of_lock.txt"], check=True, env=self.env)
        subprocess.run(["git", "-C", str(mover), "commit", "-q", "-m", "Out-of-lock merge"], check=True, env=self.env)

        work_tmp = self.home / "verify-basemove-tmp"
        work_tmp.mkdir()
        move_bin = self.home / "move-bin"
        move_bin.mkdir()
        moved_flag = self.home / "base-moved.flag"
        fake_exe.write(
            move_bin / "go",
            fake_exe.PYTHON + (
                "import pathlib, subprocess, sys\n"
                "args = sys.argv[1:]\n"
                "if args[:1] == ['env']:\n"
                "    print('{}')\n"
                "    raise SystemExit(0)\n"
                f"flag = pathlib.Path({str(moved_flag)!r})\n"
                "if args[:1] == ['build'] and not flag.exists():\n"
                "    flag.write_text('1', encoding='utf-8')\n"
                f"    subprocess.run(['git', '-C', {str(mover)!r}, 'push', '-q', 'origin', 'main'], check=True)\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['list']:\n"
                "    print('example.com/mergepr/server/pkg/api\\t' + str(pathlib.Path('pkg/api').resolve()) + '\\t\\t\\t')\n"
                "    raise SystemExit(0)\n"
                "raise SystemExit(0)\n"
            ),
        )
        res, calls = self._run_merge_with_env(
            self.view(head),
            {
                "PATH": str(move_bin) + os.pathsep + self.env["PATH"],
                "PERSONA_MERGE_VERIFY_TMPDIR": str(work_tmp),
            },
        )
        self.assertEqual(res.returncode, 2, res.stdout + res.stderr)
        self.assertEqual(self.merges(calls), [], "must not merge when base moved during verification")
        self.assertIn("moved during pre-merge verification", res.stderr)
        self.assertEqual(list(work_tmp.glob("merge-verify-*")), [])




ISSUE_BODIES = (
    "Fixes #6", "fixes: #6", "Refs #6, refs #7", "Closes example/persona#8", "Closes other/repo#8", "fix #9!",
    "`Fixes #6`", "``Fixes #6``", "```\nFixes #6\n```", "~~~\nFixes #6\n", "> ```\n> Fixes #6\n> ```\nRefs #3",
    "```js `x`\nFixes #6", "<!-- Fixes #6 -->", "https://github.com/example/persona/issues/12",
    "https://www.github.com/EXAMPLE/persona/issues/13x", "http://github.com/example/persona/pull/14",
    "Prefixes #6", "Refs#6", "Refs  #6", "Fixes #6abc", "`a\n\nFixes #6`", "Resolves #1\r\nCloses #2",
)


class PrTextCheckTests(unittest.TestCase):
    """scripts/hooks/pr_text_check.py, the PR text rules merge-pr.sh holds a PR to (#22564)."""

    def test_issue_links_match_the_workflow_parser(self):
        """The Python port and the JavaScript of .github/workflows/pr-needs-issue.yml read the same links."""
        node = shutil.which("node")
        if node is None:
            self.skipTest("node is not on PATH")
        workflow = (SCRIPTS.parent / ".github/workflows/pr-needs-issue.yml").read_text(encoding="utf-8")
        start, end = workflow.index("function stripCode"), workflow.index("const { owner, repo } = context.repo")
        program = workflow[start:end] + (
            "\nconst cases = JSON.parse(require('fs').readFileSync(0, 'utf8'));"
            "\nprocess.stdout.write(JSON.stringify(cases.map((b) => linkedIssues(b, 'example', 'persona'))));\n")
        result = subprocess.run([node, "-e", program], input=json.dumps(ISSUE_BODIES), capture_output=True, encoding="utf-8",
                                timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        expected = json.loads(result.stdout)
        self.assertEqual([pr_text_check.linked_issues(b, "example", "persona") for b in ISSUE_BODIES], expected)
        self.assertIn([], expected)
        self.assertIn([6], expected)

    def test_cjk_lines_report_the_line_and_skip_quoted_data(self):
        text = "Plain.\nSo \u5168\u90e8 is hidden.\n`\u4efb\u52a1` \"\u4e3b\" \u300c\u5c55\u300d\n```\n\u4e2d\u6587\n```\n\u3042"
        self.assertEqual(pr_text_check.cjk_lines(text), [(2, "So \u5168\u90e8 is hidden."), (7, "\u3042")])
        self.assertEqual(pr_text_check.cjk_lines("Arrows \u2192, dashes \u2014, \u00e9, \u00d7 and emoji \U0001f600"), [])

    def test_exit_codes(self):
        with tempfile.TemporaryDirectory() as temp:
            title, body = Path(temp) / "title", Path(temp) / "body"
            title.write_text("fix: notes", encoding="utf-8")
            body.write_text("Refs #4", encoding="utf-8")
            args = ["--repo", "example/persona", "--title-file", str(title), "--body-file", str(body)]
            self.assertEqual(pr_text_check.main(args), 0)
            body.write_text("No link.", encoding="utf-8")
            with contextlib.redirect_stderr(io.StringIO()) as err:
                self.assertEqual(pr_text_check.main(args), 1)
            self.assertIn("links no issue", err.getvalue())
            self.assertEqual(pr_text_check.main(args + ["--bot"]), 0)
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as exit_:
                pr_text_check.main(["--repo", "bad", "--title-file", str(title), "--body-file", str(body)])
            self.assertEqual(exit_.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
