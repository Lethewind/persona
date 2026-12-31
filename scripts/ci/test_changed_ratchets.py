"""What main's ratchets will say about a change's files once it merges (#7977).

Each case builds a throwaway repository: main with both baselines, a branch named change from it, and sometimes more
commits on main after the branch. It then checks change merged onto main.
"""
import contextlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets  # noqa: E402
import docs_english_ratchet  # noqa: E402
import everyday_copy_ratchet  # noqa: E402
import prompt_english_ratchet  # noqa: E402
import sleep_ratchet  # noqa: E402
import ui_placement_ratchet as placement
import web_font_ratchet  # noqa: E402
import wire_types_ratchet  # noqa: E402
from ui_governance import (budgets, discovery, gates, native_host_guard as native, pages, registry, slots,
                           web_host_guard as web)

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

GO = "server/internal/demo/demo_test.go"
NEW_GO = "server/internal/demo/new_test.go"
WEB = "web/src/views/Demo.tsx"
NEW_WEB = "web/src/views/DemoPart.tsx"
ROOT = Path(__file__).resolve().parents[2]
HEADER_PATH = slots.local().web["container"]["path"]
WEB_TS = ROOT / "web/node_modules/typescript/lib/typescript.js"
ANCHOR = '<ChatHeaderActions actions={toolbar} />'
HEADER = 'function Header() { return <header>' + ANCHOR + '</header>; }'

CHAT_DIR = "web/src/views/chat/"
SHELL_CHAT_DIR = "web/src/views/shell/chat/"
# 6C-2B1 and 6C-2B2 moved the composer/status and the remaining conversation/stream/export hosts under
# views/shell/chat; only ordinary helpers and co-located tests stay in views/chat.
SHELL_CHAT_HOSTS = frozenset({
    "ForwardHost.tsx", "ReplyBar.tsx", "Composer.tsx", "ComposerPanel.tsx", "ComposerPinnedTool.tsx",
    "CollapsibleComposer.tsx", "AgentStatusLine.tsx", "RefinedAgentStatusLine.tsx", "RunningStatusBar.tsx",
    "StoppedAgentLine.tsx", "ReadOnlyAgentLine.tsx", "ContextRestartNotice.tsx", "QueueStrip.tsx", "QueuePanel.tsx",
    "ChatView.tsx", "ConversationFrame.tsx", "ChatHeaderActions.tsx", "LeaderTimelineBar.tsx", "Messages.tsx",
    "MessageStream.tsx", "message-action-model.ts", "message-display-mode.ts", "SelectionMenu.tsx", "Picking.tsx",
    "share-image.ts", "ExportDialog.tsx", "ExportImage.tsx", "MessageActions.tsx",
})


def chat_host_path(file):
    return (SHELL_CHAT_DIR if file in SHELL_CHAT_HOSTS else CHAT_DIR) + file


# The LeaderTimelineBar was the last real hidden-default core/conversation.chrome entry and retired in
# #35466. Banner governance is generic, so the banner tests inject this synthetic hidden leaf into copies
# of the real chrome projection and Web registry instead of resurrecting the deleted production id.
DEMO_BANNER_ID = "core/conversation.demo-banner"
DEMO_BANNER_CONST = "CONVERSATION_DEMO_BANNER"
DEMO_BANNER_SWITCH = "showDemoBanner"


def _insert_once(text, anchor, replacement):
    # Every anchor must still match the real file, so the fixture never silently stops adding the banner.
    if text.count(anchor) != 1:
        raise AssertionError(f"demo banner anchor not found exactly once: {anchor!r}")
    return text.replace(anchor, replacement)


def inject_hidden_demo_banner(chrome_text, registry_text):
    chrome_text = _insert_once(chrome_text,
        'export const CONVERSATION_QUEUE_STRIP = "core/conversation.queue-strip" satisfies Banner["id"];',
        'export const CONVERSATION_QUEUE_STRIP = "core/conversation.queue-strip" satisfies Banner["id"];\n'
        f'export const {DEMO_BANNER_CONST} = "{DEMO_BANNER_ID}" satisfies Banner["id"];')
    chrome_text = _insert_once(chrome_text,
        '[CONVERSATION_QUEUE_STRIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },',
        '[CONVERSATION_QUEUE_STRIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },\n'
        f'    [{DEMO_BANNER_CONST}]: {{ defaultVisibility: "hidden" as UIPlacementVisibility }},')
    chrome_text = _insert_once(chrome_text, "  showQueueStrip: boolean;",
                               f"  showQueueStrip: boolean;\n  {DEMO_BANNER_SWITCH}: boolean;")
    chrome_text = _insert_once(chrome_text, "  showQueueStrip: true,\n}",
                               f"  showQueueStrip: true,\n  {DEMO_BANNER_SWITCH}: false,\n}}")
    chrome_text = _insert_once(chrome_text, "    showQueueStrip: shown(CONVERSATION_QUEUE_STRIP),",
                               "    showQueueStrip: shown(CONVERSATION_QUEUE_STRIP),\n"
                               f"    {DEMO_BANNER_SWITCH}: shown({DEMO_BANNER_CONST}),")
    # The chrome region's entry list, at whatever indentation its declaration has.
    queue = re.search(r'\n( +)"core/conversation\.queue-strip",\n', registry_text)
    if queue is None:
        raise AssertionError("demo banner anchor not found: the chrome region's queue-strip entry")
    registry_text = _insert_once(registry_text, queue.group(0), queue.group(0) + queue.group(1) + f'"{DEMO_BANNER_ID}",\n')
    return chrome_text, registry_text


def go(first, second=0, note=False):
    """A Go test file: first fixed sleeps in TestFirst, second in TestSecond, far enough apart to merge separately."""
    def test(name, sleeps, extra=""):
        calls = "".join("\ttime.Sleep(time.Second)\n" for _ in range(sleeps))
        return "func {0}(t *testing.T) {{\n{1}{2}\tt.Log(\"done\")\n}}\n".format(name, calls, extra)
    return ("package demo\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\n" + test("TestFirst", first)
            + "\n// TestSecond waits for the same thing.\n\n" + test("TestSecond", second, "\t// noted\n" if note else ""))


def tsx(sizes):
    """A web component with that many hard-coded px font sizes."""
    spans = "".join("    <span className=\"text-[13px]\">a</span>\n" for _ in range(sizes))
    return "export function Demo() {\n  return (<>\n" + spans + "  </>);\n}\n"


class RepositoryCase(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="changed-ratchets-")
        self.addCleanup(temp.cleanup)
        self.repo = Path(temp.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "t@example.com")
        self.git("config", "user.name", "t")
        self.git("config", "commit.gpgSign", "false")
        self.write(GO, go(1))
        self.write(WEB, tsx(2))
        self.write(placement.BASELINE_REL, "{}")
        self.write(slots.PATH, (ROOT / slots.PATH).read_text(encoding="utf-8"))
        for path in (discovery.CLASSIFICATION, web.LOCK):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        # The page policy is audited production data that grows real records and roots whose source
        # files do not exist in this synthetic repository. Fixtures own their policy through
        # register()/register_roots(), so seed the neutral empty contract rather than copying the
        # production manifest and contaminating "new root in this change" scenarios.
        self.write(pages.PATH, json.dumps({"pages": []}))
        self.baselines(sleeps={GO: 1}, fonts={WEB: 2})
        self.commit("main")
        self.git("checkout", "-q", "-b", "change")

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), *args], check=True, capture_output=True, encoding="utf-8",
                              timeout=30).stdout.strip()

    def write(self, path, text):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text, encoding="utf-8")

    def baselines(self, sleeps=None, fonts=None):
        if sleeps is not None:
            self.write(sleep_ratchet.BASELINE_REL, sleep_ratchet.render(sleeps))
        if fonts is not None:
            self.write(web_font_ratchet.BASELINE_REL, web_font_ratchet.render(fonts))

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)

    def on_main(self, edit):
        """Commit edit on main after the branch, then come back to the branch."""
        self.git("checkout", "-q", "main")
        edit()
        self.commit("main moves on")
        self.git("checkout", "-q", "change")


class CheckTests(RepositoryCase):
    def check(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        return failures, notes

    def test_a_sleep_added_to_a_file_fails_with_the_ratchets_own_message(self):
        self.write(GO, go(2))
        self.commit("one more sleep")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 2, 1)], []))

    def test_a_new_file_starts_at_zero_unless_marked_sleep_ok(self):
        self.write(NEW_GO, go(1))
        self.commit("a new test that sleeps")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(NEW_GO, 1, 0)], []))
        self.write(NEW_GO, go(1).replace("time.Sleep(time.Second)", "time.Sleep(time.Second) // sleep-ok: a real tick"))
        self.commit("marked")
        self.assertEqual(self.check(), ([], []))

    def test_sleeps_taken_out_merge_with_or_without_the_baseline_lowered(self):
        self.write(GO, go(0))
        self.commit("no more sleeps")
        self.assertEqual(self.check(), ([], []))
        self.baselines(sleeps={})
        self.commit("lowered")
        self.assertEqual(self.check(), ([], []))

    def test_a_raised_baseline_fails_against_the_base(self):
        self.write(GO, go(2))
        self.baselines(sleeps={GO: 2})
        self.commit("raised")
        base = self.git("rev-parse", "main")
        self.assertEqual(self.check(), (sleep_ratchet.raised_against({GO: 2}, {GO: 1}, base[:12]), []))

    def test_a_raised_wire_types_baseline_fails_and_a_lowered_one_merges(self):
        import json
        rel = wire_types_ratchet.BASELINE_REL
        self.git("checkout", "-q", "main")
        self.write(rel, json.dumps({"metrics": {"bare-id": {"A.ID": 1}}}))
        self.commit("main has the baseline")
        self.git("checkout", "-q", "change")
        self.git("merge", "-q", "main")
        self.write(rel, json.dumps({"metrics": {"bare-id": {}}}))
        self.commit("lowered")
        self.assertEqual(self.check(), ([], []))
        self.write(rel, json.dumps({"metrics": {"bare-id": {"A.ID": 1, "B.ID": 1}}}))
        self.commit("raised")
        failures, _ = self.check()
        self.assertEqual(1, len(failures))
        self.assertIn("B.ID", failures[0])

    def test_a_moved_file_keeps_its_entry_and_a_moved_raise_still_fails(self):
        moved = "server/internal/modules/demo/demo_test.go"
        (self.repo / moved).parent.mkdir(parents=True)
        self.git("mv", GO, moved)
        self.baselines(sleeps={moved: 1})
        self.commit("moved")
        self.assertEqual(self.check(), ([], []))
        self.write(moved, go(2))
        self.baselines(sleeps={moved: 2})
        self.commit("moved and raised")
        base = self.git("rev-parse", "main")
        self.assertEqual(self.check(), (sleep_ratchet.raised_against({moved: 2}, {moved: 1}, base[:12]), []))

    def test_an_entry_lowered_for_a_file_the_change_does_not_touch_is_checked(self):
        self.baselines(sleeps={})
        self.commit("lowered by hand")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 1, 0)], []))

    def test_a_deleted_file_merges_with_or_without_its_baseline_entry(self):
        self.git("rm", "-q", GO)
        self.commit("deleted")
        self.assertEqual(self.check(), ([], []))
        self.baselines(sleeps={})
        self.commit("entry removed")
        self.assertEqual(self.check(), ([], []))

    def test_a_lowered_count_merges_and_a_raised_one_still_does_not(self):
        self.write(GO, go(0))
        self.write(WEB, tsx(1))
        self.commit("fewer sleeps and sizes, baselines left")
        self.assertEqual(self.check(), ([], []))
        self.write(GO, go(2))
        self.write(WEB, tsx(3))
        self.commit("more of both")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 2, 1)]
                                        + web_font_ratchet.violations({WEB: 3}, {WEB: 2}), []))

    def test_a_count_raised_back_into_room_a_fall_left_merges(self):
        # Merge time holds a file to its baseline only, never to its count at the base: re-adding what main took out
        # without lowering the baseline merges ("Count ratchets" in docs/operations/testing.md). The checkers' --base
        # mode refuses it; a merge-time refusal would be a separate change.
        self.on_main(lambda: (self.write(GO, go(0)), self.write(WEB, tsx(1))))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(GO, go(1))
        self.write(WEB, tsx(2))
        self.commit("adds back what main took out")
        self.assertEqual(self.check(), ([], []))

    def test_worse_refuses_only_a_rise_above_what_the_base_has(self):
        worse = changed_ratchets.worse
        self.assertFalse(worse(0, 1, 1, 1))  # lowered under the baseline
        self.assertFalse(worse(1, 1, 1, 1))  # unchanged
        self.assertTrue(worse(2, 1, 1, 1))  # raised over the baseline
        self.assertFalse(worse(3, 1, 3, 1))  # the base is already over by as much
        self.assertTrue(worse(4, 1, 3, 1))  # and the change adds more
        self.assertFalse(worse(2, 1, 3, 1))  # or takes some of it back
        self.assertFalse(worse(0, 3, 1, 3))  # the base is under and the change goes further under

    def test_a_file_main_already_fails_is_mains_unless_the_change_makes_it_worse(self):
        self.on_main(lambda: self.write(NEW_GO, go(3)))  # merged without a baseline entry: main is red
        self.write("README.md", "unrelated\n")
        self.commit("unrelated")
        self.assertEqual(self.check(), ([], []))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(NEW_GO, go(3, note=True))
        self.commit("touches the red file, no new sleep")
        self.assertEqual(self.check(), ([], []))
        self.write(NEW_GO, go(3, 1, note=True))
        self.commit("adds a sleep to it")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(NEW_GO, 4, 0)], []))
        self.write(NEW_GO, go(0, 0, note=True))
        self.commit("fixes it")
        self.assertEqual(self.check(), ([], []))

    def test_the_file_is_counted_as_the_merge_leaves_it(self):
        def main_drops_the_sleep():
            self.write(GO, go(0))
            self.baselines(sleeps={})
        self.on_main(main_drops_the_sleep)
        self.write(GO, go(1, note=True))
        self.commit("edits TestSecond on the old base")
        self.assertEqual(self.check(), ([], []))  # the branch alone still has main's old sleep
        self.write(GO, go(1, 1, note=True))
        self.commit("and adds a sleep there")
        self.assertEqual(self.check(), ([sleep_ratchet.over_message(GO, 1, 0)], []))

    def test_conflicting_edits_are_left_to_the_merge(self):
        def main_drops_the_sleep():
            self.write(GO, go(0))
            self.baselines(sleeps={})
        self.on_main(main_drops_the_sleep)
        self.write(GO, go(3))
        self.commit("edits the same lines")
        self.assertEqual(self.check(), ([], [GO + ": conflicts with the base; fixed sleeps not checked"]))

    def test_web_font_sizes_count_outside_tests(self):
        self.write(WEB, tsx(3))
        self.write("web/src/views/Demo.test.tsx", tsx(4))
        self.commit("one more size, and a test with sizes")
        self.assertEqual(self.check(), (web_font_ratchet.violations({WEB: 3}, {WEB: 2}), []))

    def test_everyday_copy_uses_its_own_counter_and_allowlist(self):
        self.on_main(lambda: self.write(everyday_copy_ratchet.BASELINE_REL, everyday_copy_ratchet.render({})))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(WEB, "export const Demo = () => <p>herdr</p>;\n")
        self.write("web/src/views/chat/BotmuxMessages.tsx", "export const Raw = () => <p>botmux</p>;\n")
        self.commit("new jargon, and an allowlisted diagnostic view")
        self.assertEqual(self.check(), (everyday_copy_ratchet.violations({WEB: 1}, {}), []))
        self.write(everyday_copy_ratchet.BASELINE_REL, everyday_copy_ratchet.render({WEB: 1}))
        self.commit("attempt to admit the new jargon")
        base = self.git("rev-parse", "main")
        self.assertEqual(self.check(), (everyday_copy_ratchet.raised_against({WEB: 1}, {}, base[:12]), []))

    def test_a_doc_with_more_cjk_lines_than_its_baseline_is_refused(self):
        doc, archived = "docs/demo.md", "docs/archive/old.md"
        self.on_main(lambda: (self.write(docs_english_ratchet.BASELINE_REL, docs_english_ratchet.render({doc: 1})),
                              self.write(doc, "Intro\n\u4e2d\u6587\n")))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(doc, "Intro\n\u4e2d\u6587\n\u53e6\u4e00\u884c\n<!-- i18n-ignore --> \u5f15\u7528\n")
        self.write(archived, "\u65e7\u6587\u6863\n")
        self.commit("one more CJK line, a marked quote and an archived doc")
        self.assertEqual(self.check(), (docs_english_ratchet.violations({doc: 2}, {doc: 1}), []))
        self.write(doc, "Intro\n\u4e2d\u6587\n")
        self.commit("back to its baseline")
        self.assertEqual(self.check(), ([], []))

    def test_a_prompt_or_built_in_skill_with_new_cjk_text_is_refused(self):
        prompts, skills = prompt_english_ratchet.PROMPTS, prompt_english_ratchet.SKILLS
        listed, clean = prompts + "/agents/listed.md", prompts + "/agents/clean.md"
        new, skill = prompts + "/agents/new.md", skills + "/demo/SKILL.md"
        baseline = {"agents": {"count": 1, "files": ["agents/listed.md"]}}
        self.on_main(lambda: (self.write(prompt_english_ratchet.BASELINE, json.dumps(baseline)),
                              self.write(listed, "\u4e2d\u6587\n"), self.write(clean, "English\n")))
        self.git("merge", "-q", "--no-edit", "main")
        self.write(listed, "\u4e2d\u6587\n\u53e6\u4e00\u884c\n")
        self.write(new, "English\n")
        self.write(skill, "English\n")
        self.commit("a listed prompt changes; a new prompt and skill are English")
        self.assertEqual(self.check(), ([], []))
        for path in (clean, new, skill):
            self.write(path, "\u4e2d\u6587\n")
        self.commit("CJK text in three files the baseline does not list")
        failures, notes = self.check()
        self.assertEqual((failures, notes),
                         (prompt_english_ratchet.violations({clean: 1, new: 1, skill: 1}, {listed: 1}), []))
        self.assertEqual([line.split(":")[0] for line in failures], [skill, clean, new])
        baseline["agents"] = {"count": 3, "files": ["agents/clean.md", "agents/listed.md", "agents/new.md"]}
        self.write(prompt_english_ratchet.BASELINE, json.dumps(baseline))
        self.write(skill, "English\n")
        self.commit("attempt to list the new files instead")
        self.assertTrue(any(prompt_english_ratchet.BASELINE in line for line in self.check()[0]))

    def test_font_sizes_that_move_to_a_new_file_with_the_baseline_pass(self):
        self.write(WEB, tsx(0))
        self.write(NEW_WEB, tsx(2))
        self.commit("split")
        self.assertEqual(self.check(), (web_font_ratchet.violations({WEB: 0, NEW_WEB: 2}, {WEB: 2}), []))
        self.baselines(fonts={NEW_WEB: 2})  # what web_font_ratchet.py --update writes for a move
        self.commit("baseline follows the sizes")
        self.assertEqual(self.check(), ([], []))

    def test_files_outside_the_ratchets_are_not_counted(self):
        self.write("tools/demo/demo_test.go", go(4))
        self.write("web/app/Demo.tsx", tsx(4))
        self.commit("outside")
        self.assertEqual(changed_ratchets.check(self.repo, "main", "change"), ([], [], 0))

    def test_nothing_is_checked_against_a_base_without_the_baselines(self):
        def no_ratchets():
            self.git("rm", "-q", sleep_ratchet.BASELINE_REL, web_font_ratchet.BASELINE_REL)
        self.on_main(no_ratchets)
        self.write(NEW_GO, go(2))
        self.write(NEW_WEB, tsx(2))
        self.commit("sleeps and sizes")
        self.assertEqual(self.check(), ([], []))


ROUND = "server/internal/demo/demo_review3_test.go"


class RoundFileTests(RepositoryCase):
    """New Go test files named for a review round are refused; the ones the tree has stay (#22918)."""

    def check(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        return failures, notes

    def refused(self, path, part):
        return ("{0}: a new test file named for a review round ({1}): put its tests in the test file of the feature they "
                "cover (docs/operations/testing.md, \"Test files by feature\")".format(path, part))

    def test_a_new_round_file_is_refused(self):
        self.write(ROUND, go(0))
        self.commit("a review round's tests in a file of their own")
        self.assertEqual(self.check(), ([self.refused(ROUND, "review3")], []))

    def test_each_round_name_is_refused_and_a_features_name_is_not(self):
        rounds = {"demo_adversarial_r4_test.go": "adversarial_r4", "demo_r6_fix_test.go": "r6_fix",
                  "demo_final_audit_test.go": "final_audit", "demo_hardening_test.go": "hardening",
                  "demo_review9_policy_test.go": "review9", "demo_regression_test.go": "regression"}
        features = ["project_review_test.go", "supervise_review_cards_test.go", "r2_upload_test.go",
                    "final_reply_test.go", "prefix_test.go"]
        for name in [*rounds, *features]:
            self.write("server/internal/demo/" + name, go(0))
        self.commit("rounds and features")
        failures, notes = self.check()
        self.assertEqual(sorted(failures), sorted(self.refused("server/internal/demo/" + name, part)
                                                  for name, part in rounds.items()))
        self.assertEqual(notes, [])

    def test_a_round_file_the_tree_has_may_change(self):
        self.git("checkout", "-q", "main")
        self.write(ROUND, go(0))
        self.commit("an old round file")
        self.git("checkout", "-q", "-B", "change", "main")
        self.write(ROUND, go(0, note=True))
        self.commit("edited")
        self.assertEqual(self.check(), ([], []))

    def test_a_file_renamed_to_a_round_name_is_refused(self):
        self.git("mv", GO, "server/internal/demo/demo_r2_fix_test.go")
        self.write(sleep_ratchet.BASELINE_REL, sleep_ratchet.render({"server/internal/demo/demo_r2_fix_test.go": 1}))
        self.commit("renamed")
        self.assertEqual(self.check(), ([self.refused("server/internal/demo/demo_r2_fix_test.go", "r2_fix")], []))


TOKENS = "apple/PersonaTests/TokenBaseline.json"
SHOTS = "scripts/test/committed_screenshots_baseline.txt"
PROMPTS = changed_ratchets.PROMPT_SIZES
TEMP_SIZE = changed_ratchets.INTERNAL_TEMP_SIZE


class BaselineRaiseTests(RepositoryCase):
    """Any count baseline the change edits never rises (#22564); lowering, moving and new ratchets merge."""

    def setUp(self):
        super().setUp()
        self.git("checkout", "-q", "main")
        self.write("apple/Persona/App/Signpost.swift", "// counted\n")
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.write(SHOTS, "# only shrinks\ndocs/a.png\ndocs/b.png\n")
        self.json("scripts/ci/migration_enum_baseline.json", {"hub": ["devices.kind"]})
        self.json("scripts/test/apple_module_refs_baseline.json", {})
        self.json(PROMPTS, {"a#head": 100, "b#head": 50, "fixed_prefix.main": 400})
        self.write("android/app/lint-baseline.xml", "<issues>\n<issue id=\"A\"/>\n</issues>\n")
        self.write("android/app/src/main/baseline-prof.txt", "Lfoo;\n")
        self.commit("baselines")
        self.git("checkout", "-q", "change")
        self.git("merge", "-q", "main")

    def json(self, path, value):
        self.write(path, __import__("json").dumps(value, indent=1) + "\n")

    def raised(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertEqual(notes, [])
        return failures[1:] if failures else []

    def test_a_raised_count_fails_and_a_lowered_one_merges(self):
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 3, "padding": 0},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("raise one, lower another")
        failures, _, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertIn("baselines only go down", failures[0])
        self.assertEqual(failures[1:], [TOKENS + ": Persona/App/Signpost.swift/fixedFrame: 2 -> 3"])
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 1}, "Persona/App/Other.swift": {"padding": 3}})
        self.commit("only lower")
        self.assertEqual(self.raised(), [])

    def test_a_new_entry_needs_room_another_entry_gave_up(self):
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}, "Persona/App/New.swift": {"padding": 1}})
        self.commit("a new file's entry")
        self.assertEqual(self.raised(), [TOKENS + ": adds Persona/App/New.swift/padding = 1"])
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2},
                           "Persona/App/Other.swift": {"padding": 2}, "Persona/App/New.swift": {"padding": 2}})
        self.commit("split: two paddings move to the new file")
        self.assertEqual(self.raised(), [])

    def test_a_renamed_file_keeps_its_entry(self):
        (self.repo / "apple/Persona/Perf").mkdir()
        self.git("mv", "apple/Persona/App/Signpost.swift", "apple/Persona/Perf/Signpost.swift")
        self.json(TOKENS, {"Persona/Perf/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("move")
        self.assertEqual(self.raised(), [])
        self.json(TOKENS, {"Persona/Perf/Signpost.swift": {"fixedFrame": 3, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("moved and raised")
        self.assertEqual(self.raised(), [TOKENS + ": Persona/Perf/Signpost.swift/fixedFrame: 2 -> 3"])

    def test_a_new_metric_is_a_new_ratchet_but_an_empty_baseline_stays_empty(self):
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1, "glass": 4},
                           "Persona/App/Other.swift": {"padding": 3}})
        self.commit("a new metric")
        self.assertEqual(self.raised(), [])
        self.json("scripts/test/apple_module_refs_baseline.json", {"apple/Persona/App/Signpost.swift": 1})
        self.commit("an entry in an empty baseline")
        self.assertEqual(self.raised(), ["scripts/test/apple_module_refs_baseline.json: adds "
                                         "apple/Persona/App/Signpost.swift = 1"])

    def test_internal_temp_cannot_admit_a_module_in_the_same_change(self):
        inventory = "server/internal/archguard/testdata/internal_temp.txt"
        voice = "voice internal/modules/voice\n"
        self.on_main(lambda: self.write(inventory, voice))
        self.git("merge", "-q", "main")
        self.write("server/internal/modules/weather/module.json", '{"id":"weather"}')
        self.write("server/internal/modules/weather/module.go", """package weather
import "github.com/nwverse/persona/server/internal/modapi"
type Module struct{}
func (Module) Register(modapi.Host) error { return nil }
""")
        self.write(inventory, voice + "weather internal/modules/weather\n")
        self.commit("Add a temporary implementation and list it")
        self.assertEqual(self.raised(), [inventory + ': adds "weather internal/modules/weather"'])

        self.write(inventory, "voice internal/modules/voice/alias\n")
        self.commit("Move the allowance")
        self.assertEqual(self.raised(), [inventory + ': adds "voice internal/modules/voice/alias"'])

        self.write(inventory, "# All retired\n")
        self.commit("Remove the last entry")
        self.assertEqual(self.raised(), [])

    def test_internal_temp_size_caps_only_shrink(self):
        base_rows = ("# Production size caps.\n"
                     "lark internal/modules/lark 126 51466\n"
                     "voice internal/modules/voice 72 32404\n")
        self.on_main(lambda: self.write(TEMP_SIZE, base_rows))
        self.git("merge", "-q", "main")

        self.write(TEMP_SIZE, "lark internal/modules/lark 130 52000\n"
                              "voice internal/modules/voice 72 32404\n")
        self.commit("Raise a module's frozen size cap")
        failures, _, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertIn("baselines only go down", failures[0])
        self.assertEqual(failures[1:], [
            TEMP_SIZE + ": lark/files: 126 -> 130",
            TEMP_SIZE + ": lark/lines: 51466 -> 52000",
        ])

        self.write(TEMP_SIZE, "lark internal/modules/lark 120 50000\n"
                              "voice internal/modules/voice 70 31000\n")
        self.commit("Tighten both caps after code moves out")
        self.assertEqual(self.raised(), [])

        self.write(TEMP_SIZE, base_rows + "weather internal/modules/weather 3 4\n")
        self.commit("Add a brand-new legacy module row")
        self.assertEqual(self.raised(), [
            TEMP_SIZE + ": adds weather/files = 3",
            TEMP_SIZE + ": adds weather/lines = 4",
        ])

        self.write(TEMP_SIZE, "voice internal/modules/voice 72 32404\n")
        self.commit("Remove a retired module row")
        self.assertEqual(self.raised(), [])

    def test_internal_temp_size_merge_copy_must_parse(self):
        self.on_main(lambda: self.write(TEMP_SIZE, "lark internal/modules/lark 126 51466\n"))
        self.git("merge", "-q", "main")
        self.write(TEMP_SIZE, "lark internal/modules/lark 126\n")  # missing the line count
        self.commit("Malformed size row")
        failures, _, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertEqual(len(failures), 1)
        self.assertIn(TEMP_SIZE + ": the merge's copy does not read as counts", failures[0])

    def test_internal_temp_size_parser(self):
        parse = changed_ratchets.internal_temp_size_counts
        self.assertEqual(parse("lark internal/modules/lark 126 51466\n"),
                         {"lark": {"files": 126, "lines": 51466}})
        for bad in ("lark internal/modules/lark 126\n", "lark d abc 10\n",
                    "lark d -1 10\n", "lark d 1 2\nlark d 3 4\n"):
            with self.assertRaises(ValueError):
                parse(bad)

    def test_web_shell_debt_cannot_add_or_exchange_an_import_edge(self):
        path = "web/shell-imports.baseline.json"
        edge = "modules/demo/Page.tsx -> core/ChatSlots.tsx"
        other = "modules/demo/Page.tsx -> core/ShellSlots.tsx"
        self.on_main(lambda: self.json(path, [edge]))
        self.git("merge", "-q", "main")
        for candidate in ([edge, other], [other], []):
            self.json(path, candidate)
            self.commit("Update the recorded shell imports")
            self.assertEqual(self.raised(), [path + ': adds "' + other + '"'] if candidate else [])

    def test_lines_list_items_and_lint_issues_never_grow(self):
        self.write(SHOTS, "# only shrinks\ndocs/a.png\ndocs/c.png\n")
        self.json("scripts/ci/migration_enum_baseline.json", {"hub": ["devices.kind", "devices.role"]})
        self.write("android/app/lint-baseline.xml", "<issues>\n<issue id=\"A\"/>\n<issue id=\"B\"/>\n</issues>\n")
        self.write("android/app/src/main/baseline-prof.txt", "Lfoo;\nLbar;\n")  # a baseline profile, no counts
        self.commit("additions")
        self.assertEqual(self.raised(), ["android/app/lint-baseline.xml: issues: 1 -> 2",
                                         'scripts/ci/migration_enum_baseline.json: adds hub/"devices.role"',
                                         'scripts/test/committed_screenshots_baseline.txt: adds "docs/c.png"'])
        self.write(SHOTS, "# only shrinks\ndocs/a.png\n")
        self.json("scripts/ci/migration_enum_baseline.json", {"hub": []})
        self.write("android/app/lint-baseline.xml", "<issues>\n</issues>\n")
        self.commit("only removals")
        self.assertEqual(self.raised(), [])

    def test_prompt_sizes_may_move_but_the_total_and_fixed_prefixes_never_grow(self):
        self.json(PROMPTS, {"a#head": 120, "b#head": 20, "fixed_prefix.main": 400, "fixed_prefix.side": 900})
        self.commit("text moves from b to a; a new role's prefix")
        self.assertEqual(self.raised(), [])
        self.json(PROMPTS, {"a#head": 120, "b#head": 50, "fixed_prefix.main": 401})
        self.commit("growth")
        self.assertEqual(self.raised(), [PROMPTS + ": total 150 -> 170", PROMPTS + ": fixed_prefix.main: 400 -> 401"])

    def test_a_new_baseline_file_and_a_removed_one_merge(self):
        self.json("scripts/ci/new_ratchet_baseline.json", {"web/src/a.ts": 9})
        self.git("rm", "-q", SHOTS)
        self.commit("a new ratchet; an old one done")
        self.assertEqual(self.raised(), [])

    def test_the_raise_is_judged_as_the_merge_leaves_the_baseline(self):
        self.on_main(lambda: self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 1, "padding": 1},
                                                "Persona/App/Other.swift": {"padding": 3}}))
        self.json(TOKENS, {"Persona/App/Signpost.swift": {"fixedFrame": 2, "padding": 1},
                           "Persona/App/Other.swift": {"padding": 2}})
        self.commit("lower Other on a branch that still has main's old fixedFrame")
        self.assertEqual(self.raised(), [])  # the merge keeps main's 1 and the branch's 2: both lower

    def test_a_merge_copy_that_is_not_counts_fails(self):
        self.write(SHOTS.replace(".txt", ".json").replace("committed_screenshots", "apple_perf"), "{")
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "a new broken file is a new ratchet: not compared")
        self.write(TOKENS, "{")
        self.commit("broken")
        failures, _, _ = changed_ratchets.check(self.repo, "main", "change")
        self.assertEqual(len(failures), 1)
        self.assertIn(TOKENS + ": the merge's copy does not read as counts", failures[0])

    def test_main_refuses_a_raise_with_exit_1(self):
        self.write(SHOTS, "# only shrinks\ndocs/a.png\ndocs/b.png\ndocs/c.png\n")
        self.commit("one more screenshot")
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = changed_ratchets.main(["--root", str(self.repo), "--base", "main", "--head", "change"])
        self.assertEqual(code, 1)
        self.assertIn("the merge raises a baseline", err.getvalue())
        self.assertIn('adds "docs/c.png"', err.getvalue())
        self.assertTrue(err.getvalue().startswith("Violated: "))
        self.assertRegex(err.getvalue(), r"\nFix: .*Never raise baselines\.\nVerify: "
                                         r"python3 scripts/ci/changed_ratchets.py --base origin/main --head HEAD\n$")

    def test_the_discovery_skips_files_that_hold_no_counts(self):
        for path in ("android/app/src/main/baseline-prof.txt", "spec/fixtures/screen-tiers/signals/baseline_window.json",
                     sleep_ratchet.BASELINE_REL, wire_types_ratchet.BASELINE_REL, everyday_copy_ratchet.BASELINE_REL,
                     "android/core/designsystem/src/main/kotlin/persona/core/designsystem/BaselineAlignment.kt"):
            self.assertFalse(changed_ratchets.is_baseline(path), path)
        for path in (TOKENS, SHOTS, PROMPTS, TEMP_SIZE, "android/module-guard-baseline.txt", "android/app/lint-baseline.xml",
                     "server/internal/archguard/testdata/domain_layers/baseline.txt", web_font_ratchet.BASELINE_REL,
                     "server/internal/i18n/hardcoded-baseline.json", "scripts/ci/apple_stack_frames_baseline.json"):
            self.assertTrue(changed_ratchets.is_baseline(path), path)

    def test_domain_rules_count_their_allowances(self):
        self.assertEqual(changed_ratchets.domain_counts("# c\ninternal/x core-y 2\ninternal/x core-y T #9\n"),
                         {"internal/x core-y": 3, "internal/x core-y T": 1})
        with self.assertRaises(ValueError):
            changed_ratchets.domain_counts("internal/x core-y\n")

    def test_renamed_keys_follow_the_move_relative_to_any_directory(self):
        moved = {"apple/Persona/Perf/A.swift": "apple/Persona/App/A.swift",
                 "android/feature/x/src/B.kt": "android/app/src/B.kt"}
        self.assertEqual(changed_ratchets.renamed_key("Persona/Perf/A.swift", moved), "Persona/App/A.swift")
        self.assertEqual(changed_ratchets.renamed_key("apple/Persona/Perf/A.swift", moved), "apple/Persona/App/A.swift")
        self.assertEqual(changed_ratchets.renamed_key("android/feature/x/src/B.kt::Screen", moved),
                         "android/app/src/B.kt::Screen")
        self.assertIsNone(changed_ratchets.renamed_key("Persona/Perf/AB.swift", moved))


DOMAIN = changed_ratchets.DOMAIN_LAYERS
GROUP = "internal/root internal/root/part"
TREE_BASELINE = "internal/archguard/testdata/domain_layers/baseline.txt"  # where each tree TestDomainCarry reads has it


def carry(rise, exported="", paid="", unexported="", count=0, held=0, new="", packages=GROUP):
    """A line of TestDomainCarry's carry.txt: a JSON object, its lists given space-separated here."""
    return json.dumps({"packages": packages.split(), "rise": rise, "exported": exported.split(), "paid": paid.split(),
                       "unexported": unexported.split(), "count": count, "held": held, "new": new.split()}) + "\n"


def domain(**lines):
    """The domain baseline with these record counts ({"internal/root": 5}), the root's allowance and named primitives."""
    counts = dict({"internal/existing": 2, "internal/other": 3, "internal/root": 5}, **lines)
    text = "# shrink-only\n"
    for key in sorted(counts):
        if counts[key]:
            text += "{0} app-exported-record {1}\n".format(key, counts[key])
        if key == "internal/root":
            text += "internal/root app-exported-record Allowed #1\ninternal/root app-named-primitive 2\n"
    return text


class DomainCarryTests(RepositoryCase):
    """The records a move exports are carried at merge time too (#23961): the record lines of the packages the change
    moved files between may rise together by what this clone's archguard says the moves carried (TestDomainCarry,
    stubbed here), and no more; every other line is held as before."""

    def setUp(self):
        super().setUp()
        self.git("checkout", "-q", "main")
        self.write("server/internal/root/a.go", "package root\n\ntype a struct{ Name string }\n")
        self.write("server/internal/root/b.go", "package root\n\n// B is a record.\ntype B struct{ Name string }\n\n"
                   "func one() int {\n\treturn 1\n}\n")
        self.write("server/internal/existing/e.go", "package existing\n")
        self.write(DOMAIN, domain())
        self.commit("the domain baseline")
        self.git("checkout", "-q", "change")
        self.git("merge", "-q", "main")
        self.carry, self.calls, self.trees = None, [], {}
        runner = mock.patch.object(changed_ratchets, "run_domain_carry", self.run_carry)
        runner.start()
        self.addCleanup(runner.stop)

    def run_carry(self, server, work):
        """The stub: what TestDomainCarry would write, after reading what the check wrote for it."""
        if self.carry is None:
            raise AssertionError("TestDomainCarry ran")
        self.calls.append(server)
        for side in ("base", "merged"):
            self.trees[side] = {str(path.relative_to(Path(work, side))): path.read_text(encoding="utf-8")
                                for path in Path(work, side).rglob("*") if path.is_file()}
        self.trees["renames"] = Path(work, "renames").read_text(encoding="utf-8")
        if isinstance(self.carry, Exception):
            raise self.carry
        return self.carry

    def move(self, to="server/internal/root/part/a.go"):
        (self.repo / to).parent.mkdir(parents=True, exist_ok=True)
        self.git("mv", "server/internal/root/a.go", to)

    def check(self):
        failures, notes, _ = changed_ratchets.check(self.repo, "main", "change")
        return failures, notes

    def test_the_records_a_move_carried_merge(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}))
        self.commit("the move, its lines carried")
        self.carry = carry(2, "A B", count=3, held=3)
        failures, notes = self.check()
        self.assertEqual(failures, [])
        self.assertEqual(notes, [DOMAIN + ": internal/root, internal/root/part app-exported-record: 6 -> 8 together, "
                                 "within the base's 6 and the 2 records the moves exported (TestDomainCarry)"])
        self.assertEqual(self.calls, [str(self.repo / "server")])  # this clone's archguard, not the change's
        self.assertEqual(sorted(self.trees["base"]), [TREE_BASELINE, "internal/root/a.go", "internal/root/b.go"])
        self.assertEqual(sorted(self.trees["merged"]), [TREE_BASELINE, "internal/root/b.go", "internal/root/part/a.go"])
        self.assertEqual(self.trees["renames"], "internal/root/a.go\tinternal/root/part/a.go\n")
        self.assertEqual((self.trees["base"][TREE_BASELINE], self.trees["merged"][TREE_BASELINE]),
                         (domain(), domain(**{"internal/root": 4, "internal/root/part": 3})))

    def test_one_record_beyond_the_carry_fails_naming_the_group_and_numbers(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 4}))
        self.commit("one more record than the move exported")
        self.carry = carry(2, "A B C", "C", "D", count=4, held=4)
        failures, notes = self.check()
        self.assertEqual(notes, [])
        self.assertIn("the merge raises a baseline", failures[0])
        self.assertEqual(failures[1:], [
            DOMAIN + ": internal/root, internal/root/part app-exported-record: 6 -> 9 together (internal/root 6 -> 5, "
            "internal/root/part 0 -> 4), above the base's 6 and the 2 the moves carried, 3 records they exported, 1 of "
            "them allowed already, less 1 they unexported: a record no move exported is new, so fix it instead of "
            "recording it (python3 scripts/test/name_freezes.py moves prints what the moves carried, and "
            "TestDomainLayers with CI_BASE_SHA names the new records)"])

    def test_a_record_no_move_exported_fails_even_where_the_bases_lines_had_room(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}))
        self.commit("the lines within the carry, one record more in the code")
        self.carry = carry(3, "A B C", count=5, held=4, new="Probe")
        failures, notes = self.check()
        self.assertIn("the merge raises a baseline", failures.pop(0))
        self.assertEqual((failures, notes), ([
            DOMAIN + ": internal/root, internal/root/part app-exported-record: the merge's code counts 5 records "
            "together, more than the 4 TestDomainLayers holds it to, the base's code's and the 3 records the moves "
            "exported; new since the base, and no move exported them: Probe: a record no move exported is new, so fix "
            "the code that adds it (python3 scripts/test/name_freezes.py moves prints what the moves carried, and "
            "TestDomainLayers with CI_BASE_SHA names the new records)"], []))

    def test_two_groups_each_take_their_own_carry(self):
        self.move()
        (self.repo / "server/internal/existing/sub").mkdir(parents=True)
        self.git("mv", "server/internal/existing/e.go", "server/internal/existing/sub/e.go")
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 4, "internal/existing": 1}))
        self.commit("two moves: the root's group one past its carry, the other group one down")
        self.carry = carry(2, "A B", count=4, held=4) + carry(0, packages="internal/existing internal/existing/sub")
        failures, notes = self.check()
        self.assertEqual((failures[1:], notes), ([
            DOMAIN + ": internal/root, internal/root/part app-exported-record: 6 -> 9 together (internal/root 6 -> 5, "
            "internal/root/part 0 -> 4), above the base's 6 and the 2 records the moves exported: a record no move "
            "exported is new, so fix it instead of recording it (" + changed_ratchets.NAMES_HINT + ")"], []))
        self.assertEqual(self.trees["renames"], "internal/existing/e.go\tinternal/existing/sub/e.go\n"
                         "internal/root/a.go\tinternal/root/part/a.go\n")

    def test_a_package_outside_the_group_still_may_not_rise(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 1, "internal/other": 4}))
        self.commit("the group within its carry, another package up")
        self.carry = carry(5, "A B C D E")
        failures, _ = self.check()
        self.assertEqual(failures[1:], [DOMAIN + ": internal/other app-exported-record: 3 -> 4"])

    def test_a_component_that_exists_rises_within_the_carry(self):
        self.move("server/internal/existing/a.go")
        self.write(DOMAIN, domain(**{"internal/existing": 4}))
        self.commit("the move into a component that exists")
        self.carry = carry(2, "A B", packages="internal/existing internal/root")
        self.assertEqual(self.check()[0], [])
        self.carry = carry(1, "A", packages="internal/existing internal/root")
        failures, _ = self.check()
        self.assertIn("internal/existing, internal/root app-exported-record: 8 -> 10 together (internal/existing 2 -> "
                      "4), above the base's 8 and the 1 records the moves exported:", failures[1])

    def test_without_moves_or_record_lines_of_moved_packages_no_go_runs(self):
        self.write(DOMAIN, domain(**{"internal/root": 4}))
        self.commit("lowered, nothing moved")
        self.assertEqual(self.check(), ([], []))
        self.write(DOMAIN, domain())
        self.write("server/internal/root/c.go", "package root\n")
        self.git("mv", "server/internal/root/b.go", "server/internal/root/b2.go")
        self.commit("a rename within a package")
        self.assertEqual(self.check(), ([], []))
        self.move()
        self.write(DOMAIN, domain(**{"internal/other": 2}).replace("app-named-primitive 2", "app-named-primitive 1"))
        self.commit("moved; only other lines lowered")
        self.assertEqual(self.check(), ([], []))
        self.write(DOMAIN, domain(**{"internal/root": 4}).replace("internal/root app-exported-record Allowed #1\n", ""))
        self.commit("moved; the moved packages' record lines only lowered")
        self.assertEqual(self.check(), ([], []))
        self.assertEqual(self.calls, [])

    def test_a_file_main_moved_since_the_branch_is_not_the_changes_move(self):
        def main_moves():
            (self.repo / "server/internal/other").mkdir(parents=True, exist_ok=True)
            self.git("mv", "server/internal/root/b.go", "server/internal/other/b.go")
        self.on_main(main_moves)
        self.write(DOMAIN, domain(**{"internal/other": 4}))
        self.commit("no move of its own; another package's line raised")
        failures, _ = self.check()  # the stub fails the test if TestDomainCarry runs
        self.assertEqual(failures[1:], [DOMAIN + ": internal/other app-exported-record: 3 -> 4"])

    def test_only_go_files_the_rules_read_move_packages(self):
        for old, new in (("server/internal/root/notes.txt", "server/internal/other/notes.txt"),
                         ("server/internal/root/_x.go", "server/internal/other/_x.go")):
            self.on_main(lambda: self.write(old, "package x\n// notes\n"))
            self.git("merge", "-q", "main")
            (self.repo / new).parent.mkdir(parents=True, exist_ok=True)
            self.git("mv", old, new)
            self.write(DOMAIN, domain(**{"internal/other": 4}))
            self.commit("moved; another package's line raised")
            failures, _ = self.check()  # the stub fails the test if TestDomainCarry runs
            self.assertEqual(failures[1:], [DOMAIN + ": internal/other app-exported-record: 3 -> 4"])

    def test_named_primitives_move_by_room_and_take_no_carry(self):
        self.move()
        part = domain(**{"internal/root": 4, "internal/root/part": 3}) + "internal/root/part app-named-primitive 1\n"
        self.write(DOMAIN, part)
        self.commit("a named primitive moved too, the root's line kept")
        self.carry = carry(5, "A B C D E")
        failures, _ = self.check()
        self.assertEqual(failures[1:], [DOMAIN + ": adds internal/root/part app-named-primitive = 1"])
        self.write(DOMAIN, part.replace("internal/root app-named-primitive 2", "internal/root app-named-primitive 1"))
        self.commit("the root's line lowered as it moved")
        self.assertEqual(self.check()[0], [])

    def test_a_groups_fall_gives_room_and_its_carry_does_not(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 2, "internal/root/part": 1, "internal/new": 2}))
        self.commit("the group falls by 2 as a line of it appears; a new package takes them")
        self.carry = carry(2, "A B")
        self.assertEqual(self.check()[0], [])
        self.assertEqual(len(self.calls), 1)
        self.write(DOMAIN, domain(**{"internal/new": 1}))
        self.commit("the group's carry unused; a new package takes one")
        failures, _ = self.check()
        self.assertEqual(failures[1:], [DOMAIN + ": adds internal/new app-exported-record = 1"])

    def test_a_file_the_base_changed_after_the_move_is_merged_at_its_new_path(self):
        self.on_main(lambda: self.write("server/internal/root/a.go", "package root\n\ntype a struct{ Name string }\n\n"
                                        "// Main is main's.\ntype Main struct{ Name string }\n"))
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}))
        self.commit("the move, onto main's old a.go")
        self.carry = carry(2, "A B")
        self.assertEqual(self.check()[0], [])
        self.assertIn("type Main struct", self.trees["base"]["internal/root/a.go"])
        self.assertIn("type Main struct", self.trees["merged"]["internal/root/part/a.go"])
        self.assertNotIn("internal/root/a.go", self.trees["merged"])

    def test_a_conflict_in_a_moved_package_stops_the_check(self):
        self.on_main(lambda: self.write("server/internal/root/b.go", self.read("server/internal/root/b.go").replace(
            "return 1", "return 2")))
        self.move()
        self.write("server/internal/root/b.go", self.read("server/internal/root/b.go").replace("return 1", "return 3"))
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}))
        self.commit("the move, and b.go changed as main did")
        self.carry = carry(2, "A B")
        with self.assertRaises(changed_ratchets.CheckError) as raised:
            self.check()
        self.assertIn("server/internal/root/b.go conflicts with the base", str(raised.exception))

    def test_a_new_allowance_in_a_moved_group_fails_even_within_the_carry(self):
        self.move()
        allowed = "internal/root app-exported-record Allowed #1\n"
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}).replace(allowed, "") +
                   allowed.replace("internal/root ", "internal/root/part "))
        self.commit("the move carries the root's allowance to the component")
        self.carry = carry(2, "A B")
        self.assertEqual(self.check()[0], [])
        for line, had, has in (("internal/root/part app-exported-record Sneaky #99999\n", "0 for Sneaky", "1"),
                               (allowed.replace("internal/root ", "internal/root/part "), "1 for Allowed", "2")):
            self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 2}) + line)
            self.commit("a new allowance, the group's total within the carry")
            failures, _ = self.check()
            self.assertEqual(failures[1:], [
                DOMAIN + ": adds the allowance " + " ".join(line.split()[:3]) + ": the base's baseline has " + had +
                " in internal/root, internal/root/part and the merge " + has + "; allowances were the open PRs' the day "
                "the baseline landed and none is added since, a move only carries one between the packages it moved "
                "files between"])

    def test_a_whole_package_moved_its_lines_gone(self):
        (self.repo / "server/internal/part").mkdir(parents=True)
        for name in ("a.go", "b.go"):
            self.git("mv", "server/internal/root/" + name, "server/internal/part/" + name)
        for count, fails in ((6, False), (7, True)):
            self.write(DOMAIN, domain(**{"internal/root": 0, "internal/part": count}).replace(
                "internal/root app-exported-record Allowed", "internal/part app-exported-record Allowed"))
            self.commit("the root moved whole, its lines with it")
            self.carry = carry(1, "A", packages="internal/part internal/root")
            failures, _ = self.check()
            self.assertEqual(bool(failures), fails)
        self.assertIn("internal/part, internal/root app-exported-record: 6 -> 8 together (internal/part 0 -> 8, "
                      "internal/root 6 -> 0), above the base's 6 and the 1 records the moves exported", failures[1])

    def test_a_group_go_did_not_report_is_still_held_flat(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}))
        self.commit("the move, its lines carried")
        self.carry = ""
        failures, _ = self.check()
        self.assertEqual(failures[1:], [DOMAIN + ": adds internal/root/part app-exported-record = 3"])

    def test_go_answers_only_for_the_packages_the_change_moved_files_between(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3, "internal/other": 4}))
        self.commit("the move, and another package's line raised")
        for answer in (carry(9, packages=GROUP + " internal/other"),
                       carry(1, packages="internal/root") + carry(1, packages="internal/root internal/root/part")):
            self.carry = answer
            with self.assertRaises(changed_ratchets.CheckError) as raised:
                self.check()
            self.assertIn("no package the change moved .go files between or one in two groups", str(raised.exception))

    def test_a_directory_named_with_a_space_names_one_package(self):
        self.move("server/internal/root/qq internal/other/a.go")
        self.write(DOMAIN, domain(**{"internal/root": 6, "internal/other": 4}))
        self.commit("a move into a directory whose name holds another package's; the root's line and that one raised")
        self.carry = json.dumps(dict(json.loads(carry(9, "A B C D E F G H I")),  # as TestDomainCarry writes it
                                     packages=["internal/root", "internal/root/qq internal/other"])) + "\n"
        failures, _ = self.check()
        self.assertEqual(self.trees["renames"], "internal/root/a.go\tinternal/root/qq internal/other/a.go\n")
        self.assertEqual(failures[1:], [DOMAIN + ": internal/other app-exported-record: 3 -> 4"])

    def test_a_tab_or_newline_in_a_moved_packages_file_name_stops_the_check(self):
        self.carry = carry(9, "A B C D E F G H I", count=9, held=9)
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 4}))
        self.commit("the move, its lines carried and one more")
        for path in ("server/internal/root/part/probe\ttab.go", "server/internal/root/probe\nline.go"):
            self.write(path, "package part\n\n// Probe is new.\ntype Probe struct{ Name string }\n")
            self.commit("a new record in a file named with a tab or newline")
            with self.assertRaises(changed_ratchets.CheckError) as raised:
                self.check()
            self.assertIn("a tab or newline in the name of " + repr(path), str(raised.exception))
            self.git("rm", "-q", path)
            self.commit("gone again")
            self.assertEqual(self.check()[0], [])
        self.on_main(lambda: self.write("server/internal/root/part\tb.go", "package root\n"))
        self.git("merge", "-q", "main")
        with self.assertRaises(changed_ratchets.CheckError) as raised:
            self.check()
        self.assertIn("a tab or newline in the name of 'server/internal/root/part\\tb.go'", str(raised.exception))
        self.assertEqual(len(self.calls), 2)  # only the checks with no such name ran Go

    def test_a_failed_go_run_is_an_error_never_a_pass(self):
        self.move()
        self.write(DOMAIN, domain(**{"internal/root": 4, "internal/root/part": 3}))
        self.commit("the move, its lines carried")
        self.carry = changed_ratchets.CheckError("changed ratchets: TestDomainCarry failed")
        err = io.StringIO()
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(err):
            code = changed_ratchets.main(["--root", str(self.repo), "--base", "main", "--head", "change"])
        self.assertEqual((code, err.getvalue()), (2, "changed ratchets: TestDomainCarry failed\n"))
        good = json.loads(carry(2, "A B"))
        for wrong in ("2\t" + GROUP + "\tA B\t\t\t0\t0\t", json.dumps(dict(good, rise="2")),
                      json.dumps(dict(good, held=True)), json.dumps(dict(good, rise=-1)), json.dumps(dict(good, new=None)),
                      json.dumps(dict(good, packages=[])), json.dumps(dict(good, exported=[1])),
                      json.dumps({key: good[key] for key in good if key != "count"}), json.dumps(dict(good, extra=1)),
                      json.dumps([good])):
            self.carry = wrong + "\n"
            with self.assertRaises(changed_ratchets.CheckError) as raised:
                self.check()
            self.assertIn("does not read as a carry", str(raised.exception))

    def read(self, path):
        return (self.repo / path).read_text(encoding="utf-8")


class DomainCarryRunnerTests(unittest.TestCase):
    """run_domain_carry runs this clone's TestDomainCarry, and anything but its carry.txt is an error."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="changed-ratchets-go-")
        self.addCleanup(temp.cleanup)
        self.dir = Path(temp.name)
        (self.dir / "bin").mkdir()
        (self.dir / "server").mkdir()
        (self.dir / "work").mkdir()

    def run_with(self, script):
        """run_domain_carry with go, if script, a shell script that logs its directory and arguments."""
        if script is not None:
            go = self.dir / "bin" / "go"
            go.write_text("#!/bin/sh\necho \"$PWD $*\" > '{0}'\n".format(self.dir / "log") + script, encoding="utf-8")
            go.chmod(0o755)
        with mock.patch.dict(os.environ, {"PATH": str(self.dir / "bin")}):
            return changed_ratchets.run_domain_carry(str(self.dir / "server"), str(self.dir / "work"))

    def test_go_missing_failing_or_silent_is_an_error(self):
        for script, error in ((None, "go is not on PATH"), ("echo broken; exit 1", "TestDomainCarry failed in"),
                              ("echo broken; exit 1", "\nbroken"), ("exit 0", "wrote no carry.txt")):
            with self.assertRaises(changed_ratchets.CheckError) as raised:
                self.run_with(script)
            self.assertIn(error, str(raised.exception))

    def test_a_run_over_the_timeout_is_an_error(self):
        with mock.patch.object(changed_ratchets, "GO_TIMEOUT", 1):
            with self.assertRaises(changed_ratchets.CheckError) as raised:
                self.run_with("exec /bin/sleep 5\n")
        self.assertEqual(str(raised.exception), "changed ratchets: TestDomainCarry ran over 1 s")

    def test_its_carry_is_read_from_the_work_directory(self):
        text = self.run_with("printf '1\\tinternal/x internal/y\\t\\t\\t\\n' > \"$8/carry.txt\"\n")
        self.assertEqual(text, "1\tinternal/x internal/y\t\t\t\n")
        self.assertEqual((self.dir / "log").read_text(encoding="utf-8"), "{0} test -count=1 -run ^TestDomainCarry$ "
                         "./internal/archguard/ -args -domain-carry {1}\n".format(self.dir / "server",
                                                                                   self.dir / "work"))


class CommandCase(RepositoryCase):
    def run_main(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = changed_ratchets.main(["--root", str(self.repo), "--base", "main", *args])
        return code, out.getvalue(), err.getvalue()


class StaticPRTests(CommandCase):
    def test_advisories_skip_ui_but_cannot_hide_a_baseline_raise(self):
        self.on_main(lambda: self.write(everyday_copy_ratchet.BASELINE_REL, everyday_copy_ratchet.render({})))
        self.git("merge", "-q", "main")
        self.write(WEB, "export const Demo = () => <p>herdr</p>;\n")
        self.write("server/internal/demo/demo_review8_test.go", go(0))
        self.commit("copy and naming heuristics")
        with mock.patch.object(changed_ratchets, "ui_governance_failures", side_effect=AssertionError("UI")):
            code, _, error = self.run_main("--pr-static", "--head", "change")
        self.assertEqual(code, 0, error)
        self.assertEqual(error.count("::warning::"), 2, error)
        self.assertEqual(self.run_main("--head", "change")[0], 1)
        self.write(everyday_copy_ratchet.BASELINE_REL, everyday_copy_ratchet.render({WEB: 1}))
        self.commit("raise the copy baseline")
        code, _, error = self.run_main("--pr-static", "--head", "change")
        self.assertEqual(code, 1)
        self.assertIn("Violated:", error)
        self.assertIn("--pr-static --base origin/main --head HEAD", error)


class CoreUIGovernanceTests(CommandCase):
    def ui(self):
        return self.run_main("--head", "change", "--ui-only")

    def test_native_publication_in_all_modes_reads_git_including_unchanged_references(self):
        project = "apple/project.yml"
        overlay = "apple/optional.yml"
        manifest = "android/platform/shortcuts/src/main/AndroidManifest.xml"
        module = "harmony/entry/src/main/module.json5"
        profile = "harmony/entry/src/main/resources/base/profile/shortcuts_config.json"

        def seed():
            self.write(project, "include: [{path: optional.yml, enable: false}]")
            self.write(overlay, "targets: {NewWidget: {type: app-extension, platform: iOS}}")
            self.write(module, (ROOT / module).read_text(encoding="utf-8"))
            self.write(profile, '{"shortcuts":[{"shortcutId":"archive","visible":false}]}')
            self.write(manifest, '<manifest xmlns:a="http://schemas.android.com/apk/res/android"><application>'
                       '<receiver a:name=".Alarm" a:enabled="false" a:exported="true"/></application></manifest>')

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(project, "enable: false", "enable: true")
        self.edit(manifest, ' a:enabled="false"', "")
        self.edit(profile, "false", "true")
        self.commit("Expose three optional entries")
        for path in (project, overlay, manifest, module, profile):
            (self.repo / path).unlink()
        for mode in ([], ["--ui-only"], ["--pr-static"]):
            with self.subTest(mode=mode):
                code, _, error = self.run_main("--head", "change", *mode)
                self.assertEqual(code, 1, error)
                for entry in ("NewWidget", ".Alarm", "archive"):
                    self.assertIn(entry, error)

    def test_shortcut_resources_follow_the_manifest_in_all_modes(self):
        root = "android/feature/example/src/main/"
        resource = root + "res/xml-v25/actions.xml"
        manifest = root + "AndroidManifest.xml"
        namespace = 'xmlns:a="http://schemas.android.com/apk/res/android"'
        host = (f'<manifest {namespace}><application><activity-alias a:name=".Home" a:exported="true">'
                '<meta-data a:name="android.app.shortcuts" a:resource="@xml/actions"/>'
                '</activity-alias></application></manifest>')
        xml = (f'<shortcuts {namespace}><shortcut a:shortcutId="open" a:shortcutShortLabel="@string/title"/>'
               '<shortcut a:shortcutId="archive" a:enabled="false"/></shortcuts>')

        def seed():
            self.write(manifest, host)
            self.write(resource, xml)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(root + "res/xml/unlinked.xml", xml)
        self.edit(resource, "@string/title", "@string/new_title")
        self.commit("Restyle and stage unlinked shortcuts")
        for mode in ([], ["--ui-only"], ["--pr-static"]):
            code, _, error = self.run_main("--head", "change", *mode)
            self.assertEqual(code, 0, error)
        self.edit(resource, ' a:enabled="false"', "")
        self.edit(resource, "</shortcuts>", '<shortcut a:shortcutId="save"/></shortcuts>')
        self.commit("Publish a second shortcut from an unchanged manifest")
        (self.repo / manifest).unlink()
        for mode in ([], ["--ui-only"], ["--pr-static"]):
            code, _, error = self.run_main("--head", "change", *mode)
            self.assertEqual(code, 1, error)
            self.assertIn("archive", error)
            self.assertIn("save", error)
            self.assertIn(".Home", error)

    def seed_header(self, source=HEADER):
        self.write(HEADER_PATH, source)
        self.write(web.LOCK, (ROOT / web.LOCK).read_text(encoding="utf-8"))

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_module_slots_are_owned_by_the_declared_provider_and_gated_host(self):
        voice = "web/src/modules/voice/module.ts"
        host = "web/src/core/SettingsRows.tsx"
        gate = "useModuleSlot(place, moduleSlots[place], settingsRowFillers)"

        def seed():
            self.write(host, 'function SettingsRows() {const rows = ' + gate + '; return <Row title="Old" />}')

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(voice, 'const descriptor = {chatSlots: ["chat.tail"], shellSlots: ["shell.live"]}')
        self.edit(host, 'title="Old"', 'className="wide" title="New"')
        self.commit("Declare chat and live contributions and edit row copy")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

        self.edit(voice, "chat.tail", "chat.extra")
        self.edit(host, gate, "settingsRowFillers(place)")
        self.commit("Add an unregistered contribution and bypass its placement")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in (voice, host):
            self.assertIn(path, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_global_entries_stay_in_the_shell_even_for_exempt_pages(self):
        app = "web/src/App.tsx"
        host = "web/src/views/shell/overlays/IncomingCallHost.tsx"
        page = "web/src/pages/mail/Report.tsx"
        exempt = "web/src/views/reports/Detail.tsx"

        def seed():
            self.write(app, 'function Shell() { return <div className="old" /> }')
            self.write(host, 'function IncomingCallHost() { return <section>Waiting</section> }')
            self.write(exempt, 'const body = <p>Detail</p>')
            self.write(pages.PATH, json.dumps({"pages": [{"client": "web", "path": exempt, "rationale": "Report details"}]}))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(app, 'function App() { return <Toasts lift={PhoneToasts} /> }\n'
                        'function Shell() { return <div className="new"><SidePanelHost /></div> }')
        self.edit(host, "Waiting", "Incoming call")
        self.write(exempt, 'const body = <button onClick={sort}>Sort</button>')
        self.commit("Keep local controls and add a registered panel")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

        self.edit(app, "<SidePanelHost />", "<SidePanelHost /><BareWidget /><Toasts lift={PhoneToasts} />")
        self.edit(host, "Incoming call", "Incoming call{ready && <Unregistered />}")
        self.write(page, 'export * from "../../views/shell/root-overlays";')
        self.write(exempt, 'registerContextCommands(commands); createPortal(<Inbox />, document.body);')
        self.commit("Bypass the root in the shell, a global host and both kinds of pages")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in (app, host, page, exempt):
            self.assertTrue(any(line.startswith(path + ":") and "root-overlays" in line for line in error.splitlines()), error)
        for name in ("BareWidget", "Toasts", "Unregistered", "registerContextCommands", "createPortal", "root overlay registry"):
            self.assertIn(name, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_composer_hosts_reject_unplaced_tools_and_lost_essential_paths(self):
        edits = {
            "Composer.tsx": ("disabled={!canSend}", "disabled={hidden || !canSend}"),
            "ComposerPinnedTool.tsx": ("<Icon name={icon}", "<ExtraTool /><Icon name={icon}"),
            "AgentStatusLine.tsx": ("{placeContent}", "{placeContent}<button onClick={extra} />"),
            "RefinedAgentStatusLine.tsx": ("wants(COMPOSER_STATUS_WORKSPACE)", "true"),
            "RunningStatusBar.tsx": ("working && onStop && (", "optional && working && onStop && ("),
            "StoppedAgentLine.tsx": ("busy={resume.phase", "hidden={hideTools} busy={resume.phase"),
            "MessageStream.tsx": ("<PendingCards {...props} />", "{optional && <PendingCards {...props} />}"),
        }
        # #40706 deletes StoppedAgentLine.tsx with its slots in the product change; the retirement
        # ledger tests cover that deletion, so drop the case on trees where the file is already gone.
        edits = {file: pair for file, pair in edits.items()
                 if (ROOT / chat_host_path(file)).is_file()}

        def seed():
            self.seed_header()
            for file in edits:
                path = chat_host_path(file)
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(chat_host_path("ComposerPinnedTool.tsx"), "title={label}", 'title="Attach"')
        self.edit(chat_host_path("AgentStatusLine.tsx"), "gap-2 whitespace-nowrap", "gap-3 whitespace-nowrap")
        self.edit(chat_host_path("RunningStatusBar.tsx"), "<span>{stopLabel}</span>", "<strong>{stopLabel}</strong>")
        if "StoppedAgentLine.tsx" in edits:
            self.edit(chat_host_path("StoppedAgentLine.tsx"), 'icon="terminal"', 'title="Open" icon="terminal"')
        self.commit("Keep projected tools and change only copy and styling")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for file, (old, new) in edits.items():
            self.edit(chat_host_path(file), old, new)
        self.commit("Add bare tools and gate essential controls on optional visibility")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for file in edits:
            self.assertIn(chat_host_path(file) + ":", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_message_display_mode_requires_projected_switches_and_history(self):
        # Phase 3B (#35466) retired the top timeline bar and the dual leader/relay switches. The surviving
        # invariants are: foldBackground stays a derived expression of the hub policy plus the session
        # full-log override, and a retired option vocabulary cannot be smuggled into the read-only reader.
        model = SHELL_CHAT_DIR + "message-display-mode.ts"
        reader = CHAT_DIR + "ReadOnlyChatView.tsx"

        def seed():
            self.seed_header()
            for path in (model, reader):
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # A comment-only clarification is still a free, non-semantic change.
        self.edit(model, "is the single master switch.", "is the one master switch.")
        self.commit("Clarify the unified fold comment")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        self.edit(model,
                  "const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);",
                  "const foldBackground = true;")
        self.edit(reader, "chatLines(tr.items, { collaborationRoles }",
                  'chatLines(tr.items, { collaborationRoles, leaderTimelineMode: "focused" }')
        self.commit("Force folding and reintroduce a retired leader mode")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in (model, reader):
            self.assertTrue(any(line.startswith(path + ":") for line in error.splitlines()), error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_message_actions_keep_projection_and_reject_bare_entries(self):
        edits = {
            "MessageActions.tsx": ("placements={footerPlacements}", "placements={undefined}"),
            "ReplyBar.tsx": ("items.push(...pickActions);", 'items.push({key: "extra", onSelect: run});'),
            "SelectionMenu.tsx": ("rows.map", "rawRows.map"),
            "CommentBar.tsx": ("selectionMenuEntries(selectionPlacements.visible", "selectionMenuEntries(all"),
            "Picking.tsx": ("visibleActions.map", "actions.map"),
            "ExportImage.tsx": ("useCanPickMessages()", "true"),
            "ExportDialog.tsx": ('<div className="space-y-3" data-export-dialog>',
                                 '<div data-export-dialog><button onClick={openExport}>Export</button>'),
        }

        def seed():
            self.seed_header()
            for file in edits:
                path = chat_host_path(file)
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(chat_host_path("Picking.tsx"), "gap-2 rounded", "gap-3 rounded")
        self.edit(chat_host_path("SelectionMenu.tsx"), "label: row.label", "label: format(row.label)")
        self.edit(chat_host_path("ExportDialog.tsx"), '{text("intro")}', '<span>{text("description")}</span>')
        self.edit(chat_host_path("ExportImage.tsx"), 'data-testid="export-pick-in-chat"', 'title="Select messages"')
        self.commit("Keep the managed actions and adjust spacing, copy and layout")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for file, (old, new) in edits.items():
            self.edit(chat_host_path(file), old, new)
        self.commit("Try bare menu and export actions and unfiltered selection lists")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for file in edits:
            self.assertTrue(any(line.startswith(chat_host_path(file) + ":") for line in error.splitlines()), error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_message_stream_and_body_keep_features_out_of_markdown_edits(self):
        stream = "web/src/views/shell/chat/MessageStream.tsx"
        body = "web/src/ui/MessageBody.tsx"
        markdown = "web/src/ui/Markdown.tsx"
        anchors = {
            stream: ("{body}", '<PriorityBadge />'),
            body: ("<MarkdownOnDemand ", '<span data-ui-placement="core/message.answer-body">New</span>'),
            markdown: ("{chunks ? (", '<button onClick={openReport}>Report</button>'),
        }

        def seed():
            self.seed_header()
            for path in anchors:
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(body, "leading-[1.6]", "leading-relaxed")
        self.edit(markdown, "{chunks ? (", '<p className="prose-sm"><strong>Updated text</strong></p>{chunks ? (')
        self.commit("Adjust prose layout and copy")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for path, (anchor, extra) in anchors.items():
            self.edit(path, anchor, extra + anchor)
        self.commit("Try a bare badge, a borrowed placement and an action in the prose")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in anchors:
            surface = "message-stream" if path == stream else "message-body"
            self.assertTrue(any(line.startswith(path + ":") and surface in line for line in error.splitlines()), error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_conversation_banners_require_a_hidden_projected_entry(self):
        frame = "web/src/views/shell/chat/ConversationFrame.tsx"
        host = 'export function ConversationFrame({chromePlacements}) { return <>%s</> }'
        page = HEADER + 'const page = <div><Header />%s<div data-chat-pane /></div>;'
        banner = f'<DemoBanner data-ui-placement="{DEMO_BANNER_ID}" />'
        projected = "{chromePlacements." + DEMO_BANNER_SWITCH + " && " + banner + "}"

        def seed():
            chrome_text, registry_text = inject_hidden_demo_banner(
                (ROOT / web.CHROME).read_text(encoding="utf-8"),
                (ROOT / placement.parity.WEB).read_text(encoding="utf-8"))
            self.write(web.CHROME, chrome_text)
            self.write(placement.parity.WEB, registry_text)
            self.write(frame, host % "")
            self.seed_header(page % "")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(frame, host % projected)
        self.commit("Mount a registered opt-in banner")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for extra in ("<NewBanner />", "{ready && <Notice />}", '<div role="status">New</div>',
                      banner, projected.replace(DEMO_BANNER_SWITCH, "showGoalBar"),
                      projected.replace(DEMO_BANNER_ID, "core/conversation.unregistered"), projected):
            with self.subTest(extra=extra):
                self.write(frame, host % (projected + extra))
                self.write(HEADER_PATH, page % "<UnregisteredBanner />")
                self.commit("Add a bare or duplicate banner")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                for path in (frame, HEADER_PATH):
                    self.assertTrue(any(line.startswith(path + ":") and "conversation-banners" in line
                                        for line in error.splitlines()), error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_banner_id_import_must_match_the_projected_chrome_entry(self):
        frame = "web/src/views/shell/chat/ConversationFrame.tsx"
        host = 'export function ConversationFrame({chromePlacements}) { return <>%s</> }'
        banner = "{chromePlacements." + DEMO_BANNER_SWITCH + " && <DemoBanner data-ui-placement={timeline} />}"
        source = f'import {{ {DEMO_BANNER_CONST} as timeline }} from "../../chat/conversation-chrome-placements";'

        def seed():
            chrome_text, registry_text = inject_hidden_demo_banner(
                (ROOT / web.CHROME).read_text(encoding="utf-8"),
                (ROOT / placement.parity.WEB).read_text(encoding="utf-8"))
            self.write(web.CHROME, chrome_text)
            self.write(placement.parity.WEB, registry_text)
            self.write(frame, host % "")
            self.seed_header(HEADER)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        for imports, mount, allowed in (
            (source, banner, True),
            (source, banner.replace(DEMO_BANNER_SWITCH, DEMO_BANNER_SWITCH + " && !dismissed"), True),
            (source, banner.replace(DEMO_BANNER_SWITCH, "showRelationBar && chromePlacements." + DEMO_BANNER_SWITCH), True),
            (source, banner.replace(" && ", " ? ").replace("/>}", "/> : null}"), True),
            (source, banner.replace(" && ", " ? null : "), False),
            (source.replace(DEMO_BANNER_CONST, "CONVERSATION_GOAL_BAR"), banner, False),
            (source.replace("conversation-chrome-placements", "other"), banner, False),
            (source, banner.replace("{timeline}", '"timeline"'), False),
            (source, banner.replace(DEMO_BANNER_SWITCH, DEMO_BANNER_SWITCH + " || ready"), False),
            (source, banner + banner, False),
        ):
            with self.subTest(imports=imports, mount=mount):
                self.write(frame, imports + host % mount)
                self.commit("Check the projected constant and its source")
                code, _, error = self.ui()
                self.assertEqual(code, 0 if allowed else 1, error)
                if not allowed:
                    self.assertIn("conversation-banners", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_page_banner_keeps_each_local_visibility_condition(self):
        page = HEADER + 'const page = <div><Header />{%s && <Notice />}<div data-chat-pane /></div>;'
        gates = ["chromePlacements.showRelationBar", "!embedded", "!notFound", "!dismissed"]

        self.on_main(lambda: self.seed_header(page % " && ".join(gates)))
        self.git("merge", "-q", "main")
        for required in ([*gates, "hasItems"], gates[::-1]):
            with self.subTest(required=required):
                self.write(HEADER_PATH, page % " && ".join(required))
                self.commit("Tighten or reorder existing banner gates")
                code, _, error = self.ui()
                self.assertEqual(code, 0, error)
        for removed in gates:
            with self.subTest(removed=removed):
                self.write(HEADER_PATH, page % " && ".join(g for g in gates if g != removed))
                self.commit("Drop one local gate while keeping the projection")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn("conversation-banners", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_shipped_conversation_banner_hosts_reject_bare_siblings_but_allow_copy_and_style(self):
        frame = "web/src/views/shell/chat/ConversationFrame.tsx"
        anchors = {frame: "{relation}", HEADER_PATH: "{!embedded && banner}"}

        def seed():
            for path in (*anchors, web.CHROME, placement.parity.WEB):
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(frame, "{children}", '<div className="compact">{children}</div>')
        self.edit(HEADER_PATH, "@container/session flex", "@container/session gap-1 flex")
        self.commit("Change only presentation")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for path, anchor in anchors.items():
            self.edit(path, anchor, anchor + "<NewBanner />")
        self.commit("Add a bare banner in each host")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in anchors:
            self.assertIn(path + ":", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_conversation_row_marks_in_the_merge_tree(self):
        hosts = {
            "web/src/views/shell/navigation/ConversationRowDecorations.tsx": 'function renderConversationRowDecorations() { return <>%s</> }',
            "web/src/views/shell/navigation/SidebarRows.tsx": 'function SessionRow() { const link = <RowTag>{title}%s</RowTag>; return link }',
            "web/src/views/shell/navigation/AllChatsPopover.tsx":
                'function AllChatsPopover() { return <a role="option">{title}%s</a> }',
        }
        binding = "web/src/views/sidebar-placements.ts"
        placement_id = "NAV_CONVERSATION_ROW_DIRECTION_BADGE"
        mark = '<span><Icon name="target" /></span>'
        registered = mark.replace("<span>", f"<span data-ui-placement={{{placement_id}}}>")

        def render(content):
            for path, row in hosts.items():
                # Every host now lives in views/shell/navigation; the shared binding is views/.
                self.write(path, f'import {{ {placement_id} }} from "../../sidebar-placements";\n' + row % content)

        def seed():
            for path in (binding, placement.parity.WEB):
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))
            render("")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        for valid in (registered, '<PriorityBadge data-ui-placement="core/navigation.conversation-row-direction-badge" />'):
            render("{rowDisplay.directionBadge && " + valid + "}")
            self.commit("Bind one mark per conversation row")
            code, _, error = self.ui()
            self.assertEqual(code, 0, error)
        for extra in (mark, "{isLeader && " + mark + "}", "<PrioritySignal />", "<PriorityBadge />",
                      registered.replace(placement_id, "UNKNOWN"), registered):
            with self.subTest(extra=extra):
                render("{rowDisplay.directionBadge && " + registered + "}" + extra)
                self.commit("Add another row mark")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                for path in hosts:
                    self.assertIn(path + ":", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_a_rows_title_replaced_in_place_by_its_own_editor_is_not_a_new_mark(self):
        # #36345: `editing ? <Editor title={x} /> : <span>{x}</span>` is the row's title in another state, when the
        # editor is this file's component drawing one text input. Every way of leaving that shape is still a new mark.
        path = "web/src/views/shell/navigation/SidebarRows.tsx"
        editor = "function RowTitleEditor({ title, onDone }) { return <input value={title} onBlur={onDone} /> }\n"
        span = '<span ref={titleRef} className="truncate">{displayTitle}</span>'
        swap = "editing ? <RowTitleEditor session={row} title={displayTitle} onDone={done} /> : " + span

        def row(title, extra="", head=editor):
            self.write(path, head + "function SessionRow() { const link = <RowTag>%s%s</RowTag>; return link }" % (title, extra))

        def seed():
            for file in (web.SIDEBAR, placement.parity.WEB):
                self.write(file, (ROOT / file).read_text(encoding="utf-8"))
            row(span, head="")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        for valid in ("{" + swap + "}",
                      # through a helper the row calls, as SessionRow draws it
                      "{named()}", ):
            with self.subTest(valid=valid):
                if valid == "{named()}":
                    self.write(path, editor + "function SessionRow() { const named = () => " + swap +
                               "; const link = <RowTag>{named()}</RowTag>; return link }")
                else:
                    row(valid)
                self.commit("Rename a row's title in place")
                code, _, error = self.ui()
                self.assertEqual(code, 0, error)
        refused = {
            "an editor that draws more than its field": ("{" + swap + "}", "",
                editor.replace("<input value={title} onBlur={onDone} />", "<><input value={title} /><button onClick={onDone}>Save</button></>")),
            "an editor of another text": ("{" + swap.replace("title={displayTitle}", "title={subtitle}") + "}", "", editor),
            "a span that is a control": ("{" + swap.replace('className="truncate">', 'className="truncate" onClick={open}>') + "}", "", editor),
            "an editor beside the title, not in its place": ("{editing && <RowTitleEditor title={displayTitle} />}" + span, "", editor),
            "an editor from another file": ("{" + swap + "}", "", 'import { RowTitleEditor } from "./RowTitleEditor";\n'),
            "an editor with spread props": ("{" + swap.replace("<RowTitleEditor ", "<RowTitleEditor {...edit} ") + "}", "", editor),
            # a placement takes it out of the exception: the ordinary rule then wants a registered one
            "an editor with an unregistered placement": ("{" + swap.replace("<RowTitleEditor ", '<RowTitleEditor data-ui-placement="core/navigation.conversation-row-rename" ') + "}", "", editor),
            "an editor that is a checkbox": ("{" + swap + "}", "", editor.replace("<input ", '<input type="checkbox" ')),
            "a new button beside a valid editor": ("{" + swap + "}", "{editing && <button onClick={save}>Save</button>}", editor),
        }
        for name, (title, extra, head) in refused.items():
            with self.subTest(refused=name):
                row(title, extra, head)
                self.commit("Add something to the row: " + name)
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn(path + ":", error)

    ROWS = "web/src/views/shell/navigation/SidebarRows.tsx"
    ROW_LIST = "web/src/views/shell/navigation/AllChatsPopover.tsx"
    ROW_FILE = """import { cx } from "../../../ui/atoms";
        function RowNote({ line, className = "truncate" }) {
          return <span data-note className={cx(className)}>{line.lead && <span>{line.lead}</span>}{line.text}</span>; }
        function RowTools({ s }) { return <span><button onClick={() => archive(s)}>Archive</button></span>; }
        function Unused({ line }) { return <span>{line.text}</span>; }
        export const SessionRow = memo(function SessionRow({ s, to, go, line }) {
          const link = <RowTag>{title}<RowNote line={line} /><RowTools s={s} /></RowTag>; return link; });
        """

    def reuse_base(self):
        """A registered row and its list as they are on main: the list draws a copy of the row by hand."""
        def seed():
            for file in (web.SIDEBAR, placement.parity.WEB):
                self.write(file, (ROOT / file).read_text(encoding="utf-8"))
            self.write(self.ROWS, self.ROW_FILE)
            self.write(self.ROW_LIST, 'export function AllChatsPopover() { return <div role="listbox">'
                                      '{chats.map((s) => <a key={s.id} role="option" href={to(s)}>{s.title}</a>)}</div>; }')
            self.write("web/src/views/Other.tsx", "export function Other() { return <p>{title}</p>; }")

        self.on_main(seed)
        self.git("merge", "-q", "main")

    def reuse_verdicts(self, accepted, refused):
        """Each case is its files, and for a refused one the file and the entry its failure names.

        Files left out go back to the base's.
        """
        base = {path: (self.repo / path).read_text(encoding="utf-8")
                for path in (self.ROWS, self.ROW_LIST, "web/src/views/Other.tsx")}
        for want, cases in ((0, accepted), (1, refused)):
            for name, (files, *finding) in cases.items():
                with self.subTest(case=name, refused=bool(want)):
                    for path, text in {**base, **files}.items():
                        self.write(path, text)
                    self.commit("Reuse a row: " + name)
                    code, _, error = self.ui()
                    self.assertEqual(code, want, error)
                    if want:
                        where, entry = finding
                        self.assertRegex(error, rf"(?m)^{re.escape(where)}:\d+: .*\b{entry}\b")

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_a_registered_row_drawn_by_a_registered_list_is_not_a_new_mark(self):
        # #39098: the list draws the row the sidebar has instead of a copy of it. Every near miss is still an entry.
        self.reuse_base()
        call = "<SessionRow s={s} to={to(s)} go={go} active={s.id === at} />"
        option = '<div key={s.id} role="option" aria-selected={s.id === at} onMouseMove={() => setAt(s)}>%s</div>'
        head = 'import { SessionRow } from "./SidebarRows";\n'

        def listed(option_text, extra="", head=head, name="AllChatsPopover"):
            return {self.ROW_LIST: head + "export function " + name + '() { return <div role="listbox">{chats.map((s) => '
                    + option_text + ")}" + extra + "</div>; }"}

        plain = option % call
        here = self.ROW_LIST
        self.reuse_verdicts({
            "the list's option holds the row": (listed(plain),),
            "under another local name": (listed(option % call.replace("SessionRow", "Row"),
                                                head='import { SessionRow as Row } from "./SidebarRows";\n'),),
        }, {
            "an icon beside the row": (listed(option % (call + '<Icon name="target" />')), here, "Icon"),
            "a button beside the row": (listed(option % (call + "<button onClick={() => archive(s)}>Archive</button>")), here, "button"),
            "a button after the list": (listed(plain, "<button onClick={exportAll}>Export</button>"), here, "button"),
            "the row given a menu": (listed(option % call.replace(" />", " onMenu={openMenu} />")), here, "SessionRow"),
            "the row given a click": (listed(option % call.replace(" />", " onRowClick={openTasks} />")), here, "SessionRow"),
            "the row given an action": (listed(option % call.replace(" />", " hintAction={tasks} />")), here, "SessionRow"),
            "the row given an element": (listed(option % call.replace(" />", " prefix={<PrioritySignal />} />")), here, "SessionRow"),
            "the row given an inline handler": (listed(option % call.replace("go={go}", "go={() => exportAll}")), here, "SessionRow"),
            "the row given spread props": (listed(option % call.replace(" />", " {...tools} />")), here, "SessionRow"),
            "the row given children": (listed(option % call.replace(" />", ">{extra}</SessionRow>")), here, "SessionRow"),
            "the row under a placement of its own": (
                listed(option % call.replace(" />", ' data-ui-placement="core/navigation.conversation-row-new" />')), here, "conversation-row-new"),
            "an option that is itself a control": (listed(plain.replace("onMouseMove", "onDoubleClick")), here, "SessionRow"),
            "a second list of the row": (listed(plain, "{pinned.map((s) => " + plain + ")}"), here, "SessionRow"),
            "one row outside the list": (listed(plain, call.replace("s={s} to={to(s)}", "s={main} to={home}")), here, "SessionRow"),
            "a fixed option": (listed('<a key={s.id} role="option" href={to(s)}>{s.title}</a>',
                                      option.replace("key={s.id}", 'key="main"') % call), here, "SessionRow"),
            "options that share one written key": (listed(plain.replace("key={s.id}", 'key="chat"')), here, "SessionRow"),
            "options keyed by their place": (listed(plain.replace("key={s.id}", "key={i}").replace("(s)", "(s, i)", 1)), here, "SessionRow"),
            "a component of the same name from elsewhere": (listed(plain, head='import { SessionRow } from "./Copy";\n'), here, "SessionRow"),
            "a component of the same name in the list's file": (
                listed(plain, head="function SessionRow({ s }) { return <a onClick={exportAll}>{s.title}</a>; }\n"), here, "SessionRow"),
            "a row this change invents": ({**listed(option % call.replace("SessionRow", "NewRow"),
                                                   head='import { NewRow } from "./SidebarRows";\n'),
                                           self.ROWS: self.ROW_FILE + "export function NewRow({ s }) { return <a>{s.title}</a>; }"}, here, "NewRow"),
            "the row's name given to another component": ({**listed(plain), self.ROWS: self.ROW_FILE.replace(
                "export const SessionRow", "const SessionRow") + "export { RowTools as SessionRow };"}, here, "SessionRow"),
            "another of the row file's components": (listed(option % "<RowTools s={s} />",
                                                            head='import { RowTools } from "./SidebarRows";\n'), here, "RowTools"),
            "a list that is not registered": ({"web/src/views/Other.tsx": listed(
                plain, head='import { SessionRow } from "./shell/navigation/SidebarRows";\n', name="Other")[self.ROW_LIST]},
                "web/src/views/Other.tsx", "SessionRow"),
            "a control added to the row itself": ({**listed(plain), self.ROWS: self.ROW_FILE.replace(
                "{title}<RowNote", "{title}<button onClick={exportAll}>Export</button><RowNote")}, self.ROWS, "button"),
        })

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_a_registration_in_the_same_change_does_not_make_a_row_reusable(self):
        # #39098: rows and lists are the base's. Registering one here cannot pay for mounting it here.
        self.reuse_base()
        catalog = json.loads((self.repo / slots.PATH).read_text(encoding="utf-8"))
        rows = next(row for row in catalog["slots"] if row["surface"] == "conversation-row" and row["client"] == "web")
        rows["binding"][self.ROWS]["bindings"].append("RowTools")
        rows["binding"]["web/src/views/Other.tsx"] = {"containers": ["Other"]}
        self.write(slots.PATH, json.dumps(catalog))
        body = ('import {{ {0} }} from "{1}";\nexport function {2}() {{ return <div>{{chats.map((s) => '
                '<div key={{s.id}} role="option"><{0} s={{s}} /></div>)}}</div>; }}')
        self.write(self.ROW_LIST, body.format("RowTools", "./SidebarRows", "AllChatsPopover"))
        self.write("web/src/views/Other.tsx", body.format("SessionRow", "./shell/navigation/SidebarRows", "Other"))
        self.commit("Register a row and a list beside their first use")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(self.ROW_LIST + ":", error)
        self.assertIn("web/src/views/Other.tsx:", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_a_rows_own_words_shown_elsewhere_are_not_a_new_slot(self):
        # #39098: a part of the row that is only text, already drawn by the row on main.
        self.reuse_base()
        other = "web/src/views/Other.tsx"
        call = '<RowNote line={note} className="detail" />'

        # the list draws the row too, so the row's file has two callers and its own entries are not charged to one
        rows = {self.ROW_LIST: 'import { SessionRow } from "./SidebarRows";\nexport function AllChatsPopover() { return '
                               '<div role="listbox">{chats.map((s) => <div key={s.id} role="option"><SessionRow s={s} />'
                               '</div>)}</div>; }'}

        def shown(content, name="RowNote"):
            return {**rows, other: "import { " + name + ' } from "./shell/navigation/SidebarRows";\n'
                    "export function Other() { return <p>{note ? " + content + " : title}</p>; }"}

        def note(old, new):
            changed = self.ROW_FILE.replace(old, new, 1)
            self.assertNotEqual(changed, self.ROW_FILE)
            return {self.ROWS: changed}

        self.reuse_verdicts({
            "the row's note in another list": (shown(call),),
            "with the note's own text restyled": ({**shown(call), **note("data-note", 'data-note title="note"')},),
        }, {
            "a new button beside the note": (shown("<>" + call + "<button onClick={exportAll}>Export</button></>"), other, "button"),
            "the note given a click": (shown(call.replace(" />", " onClick={exportAll} />")), other, "RowNote"),
            "the note given an element": (shown(call.replace("line={note}", "line={{ text: <PrioritySignal /> }}")), other, "RowNote"),
            "the note given spread props": (shown(call.replace(" />", " {...tools} />")), other, "RowNote"),
            "the note given children": (shown(call.replace(" />", ">{tools}</RowNote>")), other, "RowNote"),
            "a button put into the note": ({**shown(call), **note("{line.text}", "{line.text}<button onClick={open}>Open</button>")}, other, "RowNote"),
            "a click put on the note": ({**shown(call), **note("data-note", "data-note onClick={open}")}, other, "RowNote"),
            "a mark put into the note": ({**shown(call), **note("{line.text}", '{line.text}<Icon name="target" />')}, other, "RowNote"),
            "a call that could draw anything in the note": ({**shown(call), **note("{line.text}", "{tools(line)}")}, other, "RowNote"),
            "a part of the row with a control": (shown("<RowTools s={s} />", "RowTools"), other, "RowTools"),
            "words the row does not draw": (shown("<Unused line={note} />", "Unused"), other, "Unused"),
            "the whole row, outside a list": (shown("<SessionRow s={s} to={to} go={go} />", "SessionRow"), other, "SessionRow"),
            "the note as one more mark on a conversation row": ({self.ROW_LIST:
                'import { RowNote } from "./SidebarRows";\nexport function AllChatsPopover() { return <div role="listbox">'
                '{chats.map((s) => <a key={s.id} role="option" href={to(s)}>{s.title}<RowNote line={s.note} /></a>)}</div>; }'},
                self.ROW_LIST, "RowNote"),
        })

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_registered_text_marks_keep_their_binding_and_visibility(self):
        path = "web/src/views/shell/navigation/SidebarRows.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")

        def seed():
            for file in (path, web.SIDEBAR, placement.parity.WEB):
                self.write(file, (ROOT / file).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(path, source.replace("{unarchivedCount}</span>", "<strong>{unarchivedCount}</strong></span>"))
        self.commit("Restyle the text of a conversation count")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for removed in ("rowDisplay.machineBadge && ", "rowDisplay.secondaryHints && ",
                        "data-ui-placement={NAV_CONVERSATION_ROW_MACHINE}",
                        "data-ui-placement={NAV_CONVERSATION_ROW_SECONDARY_HINTS}"):
            with self.subTest(removed=removed):
                self.assertIn(removed, source)
                self.write(path, source.replace(removed, "", 1))
                self.commit("Remove a text mark binding or its display condition")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn("row mark", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_moved_row_mark_must_still_import_the_sidebar_placement(self):
        old = "web/src/views/shell/navigation/AllChatsPopover.tsx"
        new = "web/src/views/shell/navigation/history/AllChatsPopover.tsx"
        source = '''import { NAV_CONVERSATION_ROW_DIRECTION_BADGE as mark } from "../../sidebar-placements";
            function AllChatsPopover() {
              return <a role="option">{visible && <span data-ui-placement={mark}><Icon /></span>}</a>
            }'''

        def seed():
            self.write(old, source)
            for path in (web.SIDEBAR, placement.parity.WEB):
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))
            self.write("web/src/views/shell/sidebar-placements.ts",
                       'export const NAV_CONVERSATION_ROW_DIRECTION_BADGE = "unrelated";')

        self.on_main(seed)
        self.git("merge", "-q", "main")
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8").replace(old, new))
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        (self.repo / old).unlink()
        self.write(new, source.replace("../../sidebar-placements", "../../../sidebar-placements"))
        self.commit("Move the conversation renderer and update its relative import")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        self.write(new, source)
        self.commit("Point the mark at an unrelated binding after the move")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("row mark", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_plain_git_mv_of_unregistered_shell_file_pairs_without_a_slots_move(self):
        panel = "web/src/views/PlainShellPanel.tsx"
        meta = "web/src/views/plain-shell-meta.ts"
        moved = "web/src/views/shell/overlays/PlainShellPanel.tsx"
        source = (
            'import { PLAIN_LABEL } from "./plain-shell-meta";\n'
            "export function PlainShellPanel() {\n"
            "  return (\n"
            "    <section className=\"plain-shell\">\n"
            '      <button type="button" onClick={runPlainAction}>{PLAIN_LABEL}</button>\n'
            "    </section>\n"
            "  );\n"
            "}\n"
        )

        def seed():
            self.write(panel, source)
            self.write(meta, 'export const PLAIN_LABEL = "Plain";\n')

        self.on_main(seed)
        self.git("merge", "-q", "main")
        (self.repo / "web/src/views/shell/overlays").mkdir(parents=True, exist_ok=True)
        self.git("mv", panel, moved)
        self.commit("Pure rename the plain shell panel")
        self.write(moved, source.replace('"./plain-shell-meta"', '"../../plain-shell-meta"'))
        self.commit("Rewrite the relative import after the move")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_a_button_smuggled_into_a_plain_move_is_still_rejected(self):
        panel = "web/src/views/PlainShellPanel.tsx"
        meta = "web/src/views/plain-shell-meta.ts"
        moved = "web/src/views/shell/overlays/PlainShellPanel.tsx"
        source = (
            'import { PLAIN_LABEL } from "./plain-shell-meta";\n'
            "export function PlainShellPanel() {\n"
            "  return (\n"
            "    <section className=\"plain-shell\">\n"
            '      <button type="button" onClick={runPlainAction}>{PLAIN_LABEL}</button>\n'
            "    </section>\n"
            "  );\n"
            "}\n"
        )

        def seed():
            self.write(panel, source)
            self.write(meta, 'export const PLAIN_LABEL = "Plain";\n')

        self.on_main(seed)
        self.git("merge", "-q", "main")
        (self.repo / "web/src/views/shell/overlays").mkdir(parents=True, exist_ok=True)
        self.git("mv", panel, moved)
        smuggled = source.replace(
            "</section>",
            '<button type="button" onClick={secretSmuggledAction}>Smuggled</button>\n    </section>')
        self.write(moved, smuggled.replace('"./plain-shell-meta"', '"../../plain-shell-meta"'))
        self.commit("Move the panel and quietly add a control")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("new permanent", error)
        self.assertIn(moved, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_deleting_an_action_visibility_filter_during_a_move_is_still_rejected(self):
        app = "web/src/App.tsx"
        peek = "web/src/views/SidebarPeek.tsx"
        moved_peek = "web/src/views/shell/overlays/SidebarPeek.tsx"
        app_before = (
            'import React from "react";\n'
            "const SidebarPeek = React.lazy(() => import(\"./views/SidebarPeek\"));\n"
            "function Shell() { return <SidebarPeek />; }\n"
            "export default function App() { return <Shell />; }\n"
        )

        def seed():
            self.write(app, app_before)
            self.write(peek, "export function SidebarPeek() { return <aside>Peek</aside>; }\n")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        (self.repo / "web/src/views/shell/overlays").mkdir(parents=True, exist_ok=True)
        self.git("mv", peek, moved_peek)
        self.write(app, app_before.replace("./views/SidebarPeek",
                                           "./views/shell/overlays/SidebarPeek"))
        self.commit("Move the lazy overlay and rewrite its import")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

        self.edit(app, 'const SidebarPeek = React.lazy(() => import("./views/shell/overlays/SidebarPeek"));\n', "")
        self.commit("Delete the lazy loader visibility filter")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("lost action visibility filter", error)
        self.assertIn("SidebarPeek:root loader", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_moving_a_filter_line_for_line_requires_the_caller_to_use_it(self):
        app = "web/src/App.tsx"
        old = "web/src/lib/turns.ts"
        new = "web/src/lib/tool-chips.ts"
        kept = "export const humanize = (name) => name.replace(/_/g, \" \");\n"
        # `.push(` is a parser signal (the real tool-chips.ts has one too), so the guard reads the new file as well
        # and compares the filter it gained there with the one lost here.
        moved = (
            "export function chipPaths(pick) {\n"
            "  const paths = [];\n"
            "  if (pick(\"path\")) paths.push(pick(\"path\"));\n"
            "  return paths;\n"
            "}\n"
            "export const CHIP = {\n"
            "  RemoteTrigger: (_, pick) => [humanize(pick(\"action\")), pick(\"trigger_id\")].filter(Boolean).join(\" \"),\n"
            "};\n"
        )
        app_before = (
            'import { CHIP } from "./lib/turns";\n'
            "export default function App() { return <p>{CHIP.RemoteTrigger(0, String)}</p>; }\n"
        )

        def seed():
            self.write(app, app_before)
            self.write(old, kept + moved)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(old, kept)
        self.write(new, 'import { humanize } from "./turns";\n' + moved)
        self.write(app, app_before.replace('"./lib/turns"', '"./lib/tool-chips"'))
        self.commit("Move the chip names line for line into a new file")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        self.write(app, 'import { chipPaths } from "./lib/tool-chips"; chipPaths(String);')
        self.commit("Keep only the sibling export")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(f"{old}: lost action visibility filter .filter:Boolean", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_renaming_shell_source_into_a_trusted_page_root_is_still_smuggling(self):
        panel = "web/src/views/PlainWidget.tsx"
        destination = "web/src/views/smugglezone/PlainWidget.tsx"
        root = "web/src/views/smugglezone/"
        source = (
            "export function PlainWidget() {\n"
            '  return <section><button onClick={runPlainAction}>Open</button></section>;\n'
            "}\n"
        )
        policy = json.dumps({"pages": [], "page_roots": [
            {"client": "web", "root": root, "rationale": "Audited marketing pages"}]})

        def seed():
            self.write(panel, source)
            self.write(pages.PATH, policy)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        (self.repo / root).mkdir(parents=True, exist_ok=True)
        self.git("mv", panel, destination)
        self.commit("Move a managed shell source into the exempt page root")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("moved into trusted page_root", error)
        self.assertIn(panel + " -> " + destination, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_live_conversation_rows_accept_style_edits_but_reject_visibility_bypasses(self):
        swift = native.VIEWS + "Assistant/"
        cases = {
            "web/src/views/shell/navigation/ConversationRowDecorations.tsx": ("rowDisplay.directionBadge && ", ""),
            "web/src/views/shell/navigation/SidebarRows.tsx":
                ("{host && <span", "<PrioritySignal />{host && <span"),
            "web/src/views/shell/navigation/AllChatsPopover.tsx":
                ("<SessionRow\n", "<PrioritySignal /><SessionRow\n"),
            swift + "AssistantSidebar.swift": ("                if isMain {\n", "                if isMain { PrioritySignal()\n"),
            swift + "AutoConversationsView.swift":
                ("if let from {", "if let from { PrioritySignal()\n"),
            "android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt":
                ("if (showDirectionMark) {", "if (showDirectionMark) { JIcon(extra, null)\n"),
            "harmony/entry/src/main/ets/components/AssistantChatMarks.ets": ("this.showDirectionBadges && ", ""),
            "harmony/entry/src/main/ets/components/SidebarDirectionEntry.ets": ("this.showsDirectionBadge ?", "true ?"),
        }

        def seed():
            for path in (*cases, web.SIDEBAR, placement.parity.WEB):
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        for path in cases:
            source = (ROOT / path).read_text(encoding="utf-8")
            self.write(path, "// Row presentation\n" + source.replace("spacing: 6", "spacing: 8")
                       .replace("size={11}", "size={10}").replace("Theme.Space.m)", "Theme.Space.s)")
                       .replace("Tokens.Size.markS", "Tokens.Size.markM").replace("Colors.link", "Colors.ink"))
        self.commit("Restyle the shipped rows")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for path, (old, new) in cases.items():
            self.edit(path, old, new)
        self.commit("Bypass each row projection")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in cases:
            self.assertTrue(any(line.startswith(path + ":") and "conversation-row" in line
                                for line in error.splitlines()), error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_client_specific_and_unregistered_entries_in_a_sparse_merge(self):
        paths = {
            "desktop/src/tray-menu.ts": 'const menu = [{label: name, click: run.details}]',
            "browser-extension/background.js": 'chrome.contextMenus.create({id: "export", title: label})',
            "browser-extension/popup.html": '<button id="export">Export</button>',
            "browser-extension/manifest.json": '{"commands":{"export":{}}}',
            "apple/PersonaWatch/WatchView.swift": 'Button(action: export) { Text(label) }',
            "apple/Vision/Panel.swift": 'Toggle("Monitor", isOn: $monitor)',
            "apple/PersonaWidgets/Quick.swift": 'Link(destination: dashboard) { Text(label) }',
            "apple/PersonaLink/App/Menu.swift": 'Button(intent: ShareIntent()) {}',
            "android/spacepro/src/main/kotlin/Panel.kt": 'Switch(checked, onCheckedChange = setMode)',
            "web/src/views/extensions/New.tsx": 'export const More = () => <FeatureBadge />',
            "web/src/views/chat/Extra.tsx": 'export const Extra = () => <button onClick={run} />',
            "web/src/views/chat/UnregisteredToggle.tsx": (ROOT / "web/src/views/chat/FollowUpModeToggle.tsx").read_text(encoding="utf-8"),
            "web/src/views/chat/Tools.tsx": 'import {Panel} from "../settings/Panel"; const View = () => <Panel />',
            "web/src/views/chat/Side.tsx": 'import {Panel} from "../../modules/voice/Panel"; const View = () => <Panel />',
        }
        for path, text in paths.items():
            self.write(path, text)
        self.write(discovery.CLASSIFICATION, "module voice\nweb web/src/views/extensions voice\n")
        self.commit("Introduce unregistered entries and attempt a same-change reclassification")
        self.git("sparse-checkout", "set", "--no-cone", "/scripts/ci/")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in paths:
            with self.subTest(path=path):
                self.assertIn(path, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_importing_an_existing_button_into_a_new_surface(self):
        self.on_main(lambda: self.write(NEW_WEB, "export function Tools() { return <button onClick={launch} /> }"))
        self.git("merge", "-q", "main")
        self.write(WEB, 'import {Tools as Panel} from "./DemoPart"; export const Page = () => <Panel />')
        self.commit("Mount an existing control under a local alias")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("Panel", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_modules_settings_and_page_suffixes_are_governed_but_tests_are_not(self):
        modules = sorted(p.name for p in (ROOT / "web/src/modules").iterdir() if p.is_dir())
        self.assertGreaterEqual(len(modules), 11)
        for name in modules:
            self.write(f"web/src/modules/{name}/pages/Panel.tsx", "<FeatureButton />")
        for directory in ("Views/Knowledge", "Glasses", "Recording", "Voice"):
            self.write(f"apple/Persona/{directory}/Detail/View.swift", 'Button(action: inspect) {}')
        for path in ("web/src/views/settings/General.tsx", "web/src/views/settings-v2/AutomationPage.tsx",
                     "web/src/views/settings/Labs.tsx", "web/src/views/chat/Composer.test.tsx"):
            self.write(path, "<FeatureButton />")
        self.write("apple/PersonaTests/Test.swift", 'Button(action: inspect) {}')
        self.write("android/module/voice/src/main/kotlin/Controls.kt", 'IconButton(onClick = inspect) {}')
        self.write("integrations/guacamole-rdp/viewer/index.html", '<button id="viewer">View</button>')
        self.commit("Expose controls under module and settings paths")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for name in modules:
            self.assertIn(f"web/src/modules/{name}/pages/Panel.tsx", error)
        for directory in ("Views/Knowledge", "Glasses", "Recording", "Voice"):
            self.assertIn(f"apple/Persona/{directory}/Detail/View.swift", error)
        for name in ("General.tsx", "AutomationPage.tsx", "Labs.tsx", "Controls.kt"):
            self.assertIn(name, error)
        for name in ("Composer.test.tsx", "Test.swift", "integrations/"):
            self.assertNotIn(name, error)

    def test_extension_popup_and_manifest_entry_changes(self):
        popup = "browser-extension/popup.html"
        manifest = "browser-extension/manifest.json"
        catalog = slots.local()
        files = {path: (ROOT / path).read_text(encoding="utf-8") for path in (popup, manifest)}
        # The catalog retains bindings when a control becomes an opt-in preference.
        markup = discovery.Markup(popup)
        preferences = markup.preferences.copy()
        markup.feed(files[popup])
        markup.close()
        self.assertFalse(markup.preferences, "Expected an unchecked input for each popup preference")
        controls = {key[0] for _, key, _ in markup.entries}
        self.assertFalse(controls & preferences)
        self.assertLessEqual(catalog.roles[popup]["bindings"], controls | preferences)
        data = json.loads(files[manifest])
        self.assertLessEqual(set.union(*catalog.roles[manifest].values()), set(data))

        def seed():
            for path, source in files.items():
                self.write(path, source)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        data["commands"]["inspect"] = {"description": "Inspect"}
        self.write(manifest, json.dumps(data))
        self.write(popup, files[popup] + '<input type="checkbox" id="export"><button id="publish">Publish</button>')
        self.commit("Add an extension switch, button and command")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("inspect", error)
        self.assertIn("export", error)
        self.assertIn("publish", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_core_mounts_of_optional_modules_count(self):
        modules = sorted(p.name for p in (ROOT / "web/src/modules").iterdir() if p.is_dir())
        imports, mounts = [], []
        for index, name in enumerate(modules):
            self.write(f"web/src/modules/{name}/Panel.tsx", "export const Panel = () => <FeatureButton />")
            imports.append(f'import {{ Panel as Extra{index} }} from "../../modules/{name}/Panel";')
            mounts.append(f"<Extra{index} />")
        path = "web/src/views/extensions/ExtensionSlots.tsx"
        self.write(path, "\n".join(imports) + "function ExtensionNavPage() { return <>" + "".join(mounts) + "</> }")
        self.commit("Expose optional module panels on the Core extension host")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("web/navigation/react/containers/ExtensionNavPage", error)
        for index in range(len(modules)):
            self.assertIn(f"external Extra{index}.", error)

    def test_candidate_only_native_slot_is_checked_on_its_first_merge(self):
        path = "apple/Persona/Voice/Toolbar.swift"
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        data["slots"].append(dict(client="watchos", surface="share", adapter="swift",
                                  binding={path: {"builders": ["shareMenu"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.write(path, "func shareMenu() { Button(action: share) {} }")
        self.commit("Register and mount a shared action from an optional module")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("shareMenu", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_candidate_only_web_builder_uses_both_trees(self):
        self.on_main(self.seed_header)
        self.git("merge", "-q", "main")
        path = "web/src/modules/voice/Tools.tsx"
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        header = next(row["binding"] for row in data["slots"] if "container" in row["binding"])
        header["builders"]["arrays"][path] = {"tools": "rows"}
        self.write(slots.PATH, json.dumps(data))
        self.write(path, 'function tools() { const rows = [{key:"extra", onSelect: launch}]; return rows; }')
        self.commit("Add a new public action builder and register it together")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("extra", error)

    def test_unrelated_components_need_no_typescript(self):
        self.write("web/src/views/chat/Preview.tsx", 'export const Preview = () => <span>ChatView</span>;')
        self.write("docs/example.md", "A guide")
        self.write("android/feature/example/Example.kt", "fun example() {}")
        self.commit("Unrelated files")
        with mock.patch.object(web, "check", side_effect=AssertionError("Web host")), \
                mock.patch.dict(os.environ, PERSONA_UI_TYPESCRIPT="/missing", PERSONA_UI_FETCH_TYPESCRIPT="1"):
            started = time.monotonic()
            self.assertEqual(self.ui()[0], 0)
            self.assertLess(time.monotonic() - started, 1)

    def test_web_host_without_local_typescript_or_node_requires_retry(self):
        self.on_main(self.seed_header)
        self.git("merge", "-q", "main")
        self.write(HEADER_PATH, HEADER + "\n")
        self.commit("Reformat the header")
        with mock.patch.dict(os.environ, PERSONA_UI_TYPESCRIPT=str(self.repo / "missing.js")):
            for code, output, error in (self.ui(), self.run_main("--head", "change")):
                self.assertEqual(code, 2, error)
                self.assertIn("TypeScript", error)
                self.assertIn("retry", error)
                self.assertNotIn("no new violations", output)
        (self.repo / "git").symlink_to(shutil.which("git"))
        with mock.patch.dict(os.environ, PATH=str(self.repo)):
            code, _, error = self.ui()
            self.assertEqual(code, 2, error)
            self.assertIn("node", error.lower())

    def test_host_rejects_an_unverified_download_before_starting_node(self):
        self.on_main(self.seed_header)
        self.git("merge", "-q", "main")
        self.write(HEADER_PATH, HEADER + "\n")
        self.write(web.LOCK, "{}")
        self.commit("Change both the header and the candidate lock")
        with mock.patch.dict(os.environ, PERSONA_UI_FETCH_TYPESCRIPT="1"), \
                mock.patch("urllib.request.urlopen", return_value=io.BytesIO(b"unexpected content")), \
                mock.patch.object(web, "parser", side_effect=AssertionError("unverified compiler")):
            code, _, error = self.ui()
            self.assertEqual(code, 2, error)
            self.assertIn("TypeScript integrity mismatch", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_wrong_local_compiler_version_is_not_a_pass(self):
        def seed():
            self.seed_header()
            lock = json.loads((self.repo / web.LOCK).read_text(encoding="utf-8"))
            lock["packages"]["node_modules/typescript"]["version"] = "0.0.1"
            self.write(web.LOCK, json.dumps(lock))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(HEADER_PATH, HEADER + "\n")
        self.commit("Reformat with the wrong compiler installed")
        code, _, error = self.ui()
        self.assertEqual(code, 2, error)
        self.assertIn("Expected TypeScript 0.0.1", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_sparse_lazy_header_mount_31234_and_base_lock_in_both_modes(self):
        self.on_main(self.seed_header)
        self.git("merge", "-q", "main")
        child = "web/src/views/chat/ChatWidthToggle.tsx"
        self.write(child, 'export default function ChatWidthToggle() { return <span />; }')
        self.write(HEADER_PATH, 'const ChatWidthToggle = lazy(() => import("./ChatWidthToggle"));\n' + HEADER.replace(
            ANCHOR, ANCHOR + '<Suspense fallback={null}><ChatWidthToggle /></Suspense>'))
        self.write(web.LOCK, "{}")
        self.commit("Add a lazy sibling and replace the candidate lock")
        self.git("sparse-checkout", "set", "--no-cone", "/scripts/ci/")
        for code, _, error in (self.ui(), self.run_main("--head", "change")):
            self.assertEqual(code, 1, error)
            self.assertIn("ChatWidthToggle", error)
        self.assertFalse((self.repo / child).exists())

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_unchanged_web_host_still_checks_its_child_and_new_callers(self):
        child = "web/src/views/chat/TakeoverAction.tsx"
        self.on_main(lambda: (self.seed_header(), self.write(child, 'export default () => null;')))
        self.git("merge", "-q", "main")
        self.on_main(lambda: self.write(HEADER_PATH, 'import Tools from "./TakeoverAction";\n' +
                                        HEADER.replace(ANCHOR, ANCHOR + '<Tools />')))
        self.write(child, 'export default () => <IconButton icon="extra" />;')
        self.commit("Edit only a child that main has mounted")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(child, error)
        self.git("restore", "--source=main", child)
        self.write(NEW_WEB, 'import {ChatView as Chat} from "./chat/ChatView";\n'
                   'export function View() { return <Chat headerActions={<NewAction />} />; }')
        self.commit("Supply a new action from a new caller")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("NewAction", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_contextual_jump_outside_header_and_lost_anchor_are_detected(self):
        source = (ROOT / HEADER_PATH).read_text(encoding="utf-8")
        self.on_main(lambda: self.seed_header(source))
        self.git("merge", "-q", "main")
        self.write(HEADER_PATH, '''function TaskCoveredByBanner() { if (!targetId) return null;
          return <button onClick={() => onOpen(targetId)}>Open</button>; }\n''' +
                   source.replace(ANCHOR, '\n<span>' + ANCHOR + '</span>').replace(
                       'onClick={readNow}', 'onClick={() => { log(); readNow(); }}'))
        self.commit("Reformat and edit an action, add a contextual jump outside the header")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("onOpen", error)
        self.write(HEADER_PATH, 'function Header() { return null; }')
        self.commit("Drop the header anchor")
        code, _, error = self.ui()
        self.assertEqual(code, 2, error)
        self.assertIn("retry", error)

    def test_native_host_additions_and_contextual_edits_31079_31324(self):
        apple = native.VIEWS + "Chat/ChatView.swift"
        android = placement.parity.ANDROID_CHAT + "ChatScreen.kt"
        hosts = {
            apple: ('.toolbar { ToolbarItemGroup(placement: .topBarTrailing) { %s } }',
                    'Button { old() } label: { Text(title) }', 'Button'),
            android: ('TopAppBar(title = { Text(name) }, actions = { %s })',
                      'IconButton(onClick = { old() }) { Icon(image) }', 'IconButton'),
            native.INDEX: ('@Builder phoneHeader() { %s }', 'Button(label).onClick(() => { old() })', 'Button'),
        }

        def seed():
            for path, (wrapper, action, _) in hosts.items():
                self.write(path, wrapper % action)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        for path, (wrapper, action, _) in hosts.items():
            self.write(path, '\n' + wrapper % action.replace('old()', 'log(); save()'))
        self.write(android, (self.repo / android).read_text(encoding="utf-8") +
                   '\nfun Tray() { wait.watch?.let { IconButton(onClick = check) {} } }')
        self.write(native.INDEX, (self.repo / native.INDEX).read_text(encoding="utf-8") +
                   '\n@Builder approval() { if (this.canClarify()) Button(label).onClick(ask) }')
        self.commit("Reformat callbacks and add contextual actions outside native headers")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("check", error)
        self.assertIn("ask", error)
        for path, (wrapper, action, _) in hosts.items():
            self.write(path, wrapper % (action + '\n' + action))
        self.commit("Duplicate an unregistered button on each platform")
        for code, _, error in (self.ui(), self.run_main("--head", "change")):
            self.assertEqual(code, 1, error)
            for path, (_, _, kind) in hosts.items():
                self.assertTrue(any(line.startswith(path + ':') and '1 new ' + kind in line
                                    for line in error.splitlines()), error)

    def test_retired_loom_guard_path_can_be_deleted_in_followup(self):
        path = "scripts/ci/ui_governance/loom.py"
        self.on_main(lambda: (
            self.seed_parity(),
            self.seed_header(),
            self.write(path, '"""Retired Loom guard helper fixture."""\n'),
        ))
        self.git("merge", "-q", "main")
        (self.repo / path).unlink()
        self.commit("Delete retired Loom guard helper")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

    def check_single_native_action(self, path, anchor):
        source = (ROOT / path).read_text(encoding="utf-8")
        self.on_main(lambda: self.write(path, source))
        self.git("merge", "-q", "main")
        self.edit(path, anchor, anchor + '\n            IconButton(onClick = onExtra) { Icon(image) }')
        self.commit("Add a standalone action")
        for code, _, error in (self.ui(), self.run_main("--head", "change")):
            self.assertEqual(code, 1, error)
            self.assertIn(path + ":", error)
            self.assertIn("1 new IconButton", error)

    def test_message_footer_only_change(self):
        self.check_single_native_action(placement.parity.ANDROID_CHAT + "MessageActionBar.kt",
                                        "val buttons: @Composable () -> Unit = {")

    def test_task_toolbar_only_change(self):
        self.check_single_native_action(
            "android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTasksScreen.kt",
            "actions = {")

    def test_cannot_remove_the_catalog_or_individual_slot_declarations(self):
        path = placement.parity.ANDROID_CHAT + "MessageActionBar.kt"
        original = (ROOT / slots.PATH).read_text(encoding="utf-8")
        self.write(slots.PATH, original.replace('", "ChatHeaderActionItem"', '"'))
        self.commit("Drop a renderer from a shared slot")
        self.assertIn("ChatHeaderActionItem", self.ui()[2])
        for name in ("QuickActionRow", "JPage.topBar", "offeredHeaderActions", "ChatHeaderActionItem"):
            self.write(slots.PATH, original.replace(name, "unrelated"))
            self.commit("Replace a slot declaration")
            code, _, error = self.ui()
            self.assertEqual(code, 1, error)
            self.assertIn(name, error)
        self.write(slots.PATH, original.replace("QuickActionRow", "unrelated"))
        self.write(path, "fun QuickActionRow() { IconButton(onClick = launch) {} }")
        self.commit("Try to bypass the base guard")
        self.assertIn("new IconButton", self.ui()[2])
        (self.repo / slots.PATH).unlink()
        self.commit("Remove the catalog")
        self.assertIn("cannot remove", self.ui()[2])

    def test_stale_slot_cleanup_rejects_missing_and_symlink_sources(self):
        path = "apple/PersonaWatch/Tools.swift"
        real = "apple/PersonaWatch/RealTools.swift"
        base_catalog = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        row = dict(client="watchos", surface="tools", adapter="swiftui",
                   binding={path: {"builders": ["liveTool", "goneTool"]}})
        base_catalog["slots"].append(row)
        self.on_main(lambda: (
            self.write(real, "struct OtherView {}\n"),
            self.write(path, "struct Tools { func liveTool() {} }\n"),
            self.write(slots.PATH, json.dumps(base_catalog)),
        ))
        self.git("merge", "-q", "main")

        # Ordinary files on both sides: stale name cleanup passes.
        updated = json.loads(json.dumps(base_catalog))
        updated["slots"][-1]["binding"][path]["builders"] = ["liveTool"]
        self.write(slots.PATH, json.dumps(updated))
        self.commit("Drop stale tool symbol")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

        # Dropping a live name is refused.
        live_dropped = json.loads(json.dumps(base_catalog))
        live_dropped["slots"][-1]["binding"][path]["builders"] = ["goneTool"]
        self.write(slots.PATH, json.dumps(live_dropped))
        self.commit("Drop live tool symbol")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("liveTool", error)

        # Dropping the entire row when head is missing exercises losses() missing-file rejection.
        dropped = json.loads(json.dumps(base_catalog))
        dropped["slots"] = [s for s in dropped["slots"] if path not in s.get("binding", {})]
        self.write(slots.PATH, json.dumps(dropped))
        (self.repo / path).unlink()
        self.commit("Delete tool host while dropping row")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("goneTool", error)

        # Head-only symlink (base is still an ordinary file) cannot prove staleness.
        (self.repo / path).symlink_to("RealTools.swift")
        self.commit("Replace tool host with symlink while dropping row")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("goneTool", error)

        # Head-only dangling symlink cannot prove staleness either.
        (self.repo / path).unlink()
        (self.repo / path).symlink_to("DoesNotExist.swift")
        self.commit("Replace tool host with dangling symlink while dropping row")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("goneTool", error)

        # Base-only symlink (head is an ordinary file) cannot prove staleness.
        self.on_main(lambda: (
            (self.repo / path).unlink(),
            (self.repo / path).symlink_to("RealTools.swift"),
        ))
        self.git("merge", "-q", "-X", "ours", "main")
        (self.repo / path).unlink()
        self.write(path, "struct Tools { func liveTool() {} }\n")
        self.commit("Restore ordinary file on head while base is symlink")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("goneTool", error)

    def test_retirement_rejects_directory_and_symlink_parent(self):
        path = "apple/PersonaWatch/RetireHost.swift"
        base_catalog = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        row = dict(client="watchos", surface="tools", adapter="swiftui",
                   binding={path: {"containers": ["RetireHost"]}})
        base_catalog["slots"].append(row)
        self.on_main(lambda: (
            self.write(path, "struct RetireHost {}\n"),
            self.write(slots.PATH, json.dumps(base_catalog)),
        ))
        self.git("merge", "-q", "main")
        retired = json.loads(json.dumps(base_catalog))
        retired["slots"] = [s for s in retired["slots"] if path not in s.get("binding", {})]
        retired["retirements"] = [dict(
            path=path, issue="#1", reason="Remove retired watch host.",
            slots=[dict(client="watchos", surface="tools", adapter="swiftui",
                        role="containers", symbol="RetireHost")])]
        self.write(slots.PATH, json.dumps(retired))

        # Replacing the file with a directory must block retirement.
        target = self.repo / path
        target.unlink()
        (target / "placeholder.txt").parent.mkdir(parents=True)
        (target / "placeholder.txt").write_text("occupied\n", encoding="utf-8")
        self.commit("Replace retired host with directory")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("source still exists in the merge", error)

        # Replacing the parent directory with a symlink must block retirement.
        (target / "placeholder.txt").unlink()
        target.rmdir()
        self.write("apple/RealWatch/Other.swift", "struct Other {}\n")
        self.git("rm", "-rfq", "apple/PersonaWatch")
        watch_dir = self.repo / "apple/PersonaWatch"
        if watch_dir.exists():
            shutil.rmtree(watch_dir)
        watch_dir.symlink_to("RealWatch")
        self.commit("Replace parent directory with symlink")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("source still exists in the merge", error)

    def test_three_way_merge_uses_merged_mode_for_stale_cleanup(self):
        path = "apple/PersonaWatch/FlipHost.swift"
        real = "apple/PersonaWatch/RealFlip.swift"
        # Direction A: ancestor symlink -> main restores ordinary file, head untouched -> passes.
        base_catalog = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        row = dict(client="watchos", surface="tools", adapter="swiftui",
                   binding={path: {"builders": ["liveTool", "goneTool"]}})
        base_catalog["slots"].append(row)
        self.on_main(lambda: (
            self.write(real, "struct Other {}\n"),
            (self.repo / path).symlink_to("RealFlip.swift"),
            self.write(slots.PATH, json.dumps(base_catalog)),
        ))
        self.git("merge", "-q", "main")
        updated = json.loads(json.dumps(base_catalog))
        updated["slots"][-1]["binding"][path]["builders"] = ["liveTool"]
        self.write(slots.PATH, json.dumps(updated))
        self.commit("Drop stale tool while head leaves symlink untouched")
        self.on_main(lambda: (
            (self.repo / path).unlink(),
            self.write(path, "struct FlipHost { func liveTool() {} }\n"),
        ))
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

        # Direction B: ancestor ordinary file -> main replaces with symlink, head untouched -> rejected.
        self.git("merge", "-q", "main")
        self.on_main(lambda: (
            (self.repo / path).unlink(),
            (self.repo / path).symlink_to("RealFlip.swift"),
        ))
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("goneTool", error)

    def test_directory_with_managed_child_and_file_parent_blocker_are_occupied(self):
        old = "apple/PersonaWatch/OccHost.swift"
        new = "apple/PersonaWatch/Shell/OccHost.swift"
        blocker = "apple/PersonaWatch/Blocker.swift"
        blocked_dest = f"{blocker}/Sub.swift"
        base_catalog = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        row = dict(client="watchos", surface="tools", adapter="swiftui",
                   binding={old: {"containers": ["OccHost"]}})
        base_catalog["slots"].append(row)
        self.on_main(lambda: (
            self.write(old, "struct OccHost {}\n"),
            self.write(f"{new}/Child.swift", "struct Child {}\n"),
            self.write(blocker, "struct Blocker {}\n"),
            self.write(slots.PATH, json.dumps(base_catalog)),
        ))
        self.git("merge", "-q", "main")

        # Move to pre-existing directory with a managed .swift child must fail (requires ls-tree -t).
        move_dest = json.loads(json.dumps(base_catalog))
        move_dest["slots"][-1]["binding"] = {new: {"containers": ["OccHost"]}}
        move_dest["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(move_dest))
        (self.repo / old).unlink()
        (self.repo / f"{new}/Child.swift").unlink()
        (self.repo / new).rmdir()
        self.write(new, "struct OccHost {}\n")
        self.commit("Move host onto directory that held a .swift child")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("expected a source move to a new file", error)

        # Move to a path whose parent is an ordinary file at base must fail as occupied.
        move_blocked = json.loads(json.dumps(base_catalog))
        move_blocked["slots"][-1]["binding"] = {blocked_dest: {"containers": ["OccHost"]}}
        move_blocked["migrations"] = [{"from": old, "to": blocked_dest}]
        self.write(slots.PATH, json.dumps(move_blocked))
        (self.repo / new).unlink()
        (self.repo / blocker).unlink()
        self.write(blocked_dest, "struct OccHost {}\n")
        self.commit("Move host beneath path blocked by ordinary file at base")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("expected a source move to a new file", error)

        # Retirement where old is replaced with a directory containing a .swift child must fail.
        retired = json.loads(json.dumps(base_catalog))
        retired["slots"] = [s for s in retired["slots"] if old not in s.get("binding", {})]
        retired["retirements"] = [dict(
            path=old, issue="#1", reason="Remove watch host.",
            slots=[dict(client="watchos", surface="tools", adapter="swiftui",
                        role="containers", symbol="OccHost")])]
        self.write(slots.PATH, json.dumps(retired))
        (self.repo / blocked_dest).unlink()
        self.write(f"{old}/Child.swift", "struct Child {}\n")
        self.commit("Replace retired host with directory containing .swift child")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("source still exists in the merge", error)

        # Direct entry_modes check: ordinary parent file reports 'occupied', never '100644'.
        repo = changed_ratchets.Repository(self.repo)
        modes = repo.entry_modes("main", [new, blocked_dest])
        self.assertEqual(modes.get(new), "040000")
        self.assertEqual(modes.get(blocked_dest), "occupied")

    def test_native_parse_errors_and_host_conflicts_require_retry(self):
        self.write(native.INDEX, '@Builder phoneHeader() {')
        self.commit("Unbalanced native host")
        for code, _, error in (self.ui(), self.run_main("--head", "change")):
            self.assertEqual(code, 2, error)
            self.assertIn(native.INDEX, error)
            self.assertIn("retry", error)
        for path in (native.INDEX, HEADER_PATH):
            self.write(path, "candidate")
            self.commit("Edit a host")
            self.on_main(lambda: self.write(path, "base"))
            code, _, error = self.ui()
            self.assertEqual(code, 2, error)
            self.assertIn(path, error)
            self.assertIn("retry", error)
            self.git("restore", "--source=main", path)
            self.commit("Resolve host")

    def test_unrelated_change_needs_no_blobs_or_other_ratchets(self):
        self.write(NEW_GO, go(1))
        self.commit("Change a test outside UI governance")
        with mock.patch.object(changed_ratchets.Repository, "blobs", side_effect=AssertionError("read blobs")):
            self.assertEqual(self.ui()[0], 0)
        self.assertEqual(self.run_main("--head", "change")[0], 1)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_settings_experiment_copy_does_not_add_a_control(self):
        path = "web/src/views/settings/Labs.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        self.on_main(lambda: self.write(path, source))
        self.git("merge", "-q", "main")
        self.edit(path, "badge(TERMINAL_LOCAL_OUTPUT_LABS_ID,", 'badge("new_trial",')
        self.commit("Edit the experiment identifier on an existing page")
        self.assertEqual(self.ui()[0], 0)

    def test_content_and_experiment_changes_need_no_slot_registration(self):
        for path, old, new in (
            ("web/src/lib/labs-catalog.ts", "ASSISTANT_LABS = [", 'ASSISTANT_LABS = ["new_trial", '),
            ("server/internal/assistantwire/ui_labs.go", "return LabUnset", "return LabOn"),
            ("web/src/lib/labs-review-report.ts", "default: false", "default: true"),
        ):
            source = (ROOT / path).read_text(encoding="utf-8")
            self.assertIn(old, source)
            self.write(path, source.replace(old, new, 1))
        self.write(WEB, "const view = <span>Edited</span>;")
        self.commit("Edit page content and experiment declarations")
        for result in (self.ui(), self.run_main("--head", "change")):
            self.assertEqual(result[0], 0, result)

    def test_conflicts_in_governance_inputs_require_retry_in_both_modes(self):
        for path in (placement.BASELINE_REL, slots.PATH, pages.PATH, WEB, placement.parity.WEB):
            with self.subTest(path=path):
                self.write(path, "candidate\n")
                self.commit("Edit the candidate")
                self.on_main(lambda: self.write(path, "base\n"))
                for result in (self.ui(), self.run_main("--head", "change")):
                    self.assertEqual(result[0], 2, result)
                    self.assertIn(path, result[2])
                    self.assertIn("retry", result[2])
                self.git("reset", "-q", "--hard", "HEAD^")
                self.git("branch", "-f", "main", "HEAD")

    def test_missing_or_malformed_config_is_not_a_pass(self):
        self.write(placement.BASELINE_REL, '{"demo": 0}')
        self.commit("Break the inventory")
        code, _, error = self.ui()
        self.assertEqual(code, 2)
        self.assertIn("retry", error)
        self.on_main(lambda: (self.repo / placement.BASELINE_REL).unlink())
        code, _, error = self.ui()
        self.assertEqual(code, 2)
        self.assertIn(placement.BASELINE_REL, error)

    def seed_parity(self):
        root = Path(__file__).resolve().parents[2]
        for path in placement.parity_paths(root) | {"scripts/ci/ui_placement_ratchet.py", registry.PROJECTIONS}:
            self.write(path, (root / path).read_text(encoding="utf-8"))

    def seed_registry(self):
        for path in (registry.SETTINGS, registry.COMPAT, "web/package.json", "web/index.html", "web/src/views/CompareRuns.tsx"):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))

    def edit(self, path, old, new):
        text = (self.repo / path).read_text(encoding="utf-8")
        self.assertIn(old, text)
        self.write(path, text.replace(old, new, 1))

    def test_top_level_category_registration_and_fallback(self):
        self.on_main(self.seed_registry)
        self.git("merge", "-q", "main")
        for path, old, new, error in (
            (registry.SETTINGS, '{ id: "general",', '{ id: "more" }, { id: "general",', 'more'),
            (registry.COMPAT, 'preferences: [', 'preferences: ["more", ', 'more'),
            (registry.SETTINGS, '?? V2_CATEGORIES[0]', '?? V2_CATEGORIES[1]', 'default category'),
            (registry.COMPAT, 'route ?? { category: "general"', 'route ?? { category: "appearance"', 'default category'),
        ):
            with self.subTest(path=path, old=old):
                self.edit(path, old, new)
                self.commit("Change a top-level category")
                self.assertIn(error, self.ui()[2])
                self.git("restore", "--source=main", path)
        self.edit(registry.COMPAT, 'general: [', 'general: ["extra-anchor", ')
        self.commit("Edit a category anchor")
        self.assertEqual(self.ui()[0], 0)

    def test_missing_and_conflicting_registry_inputs_require_retry(self):
        self.on_main(self.seed_registry)
        self.git("merge", "-q", "main")
        (self.repo / registry.SETTINGS).unlink()
        self.commit("Remove the categories")
        self.assertEqual(self.ui()[0], 2)
        self.on_main(lambda: self.edit(registry.SETTINGS, 'id: "general"', 'id: "general-new"'))
        self.assertIn("conflict", self.ui()[2])

    def test_web_reference_check_is_independent_of_registration_inputs_and_file_type(self):
        path = 'web/src/feature/data.css'
        self.write(path, '/* spec/ui-governance/slots.json */')
        self.commit("Mention the boundary in a comment")
        self.assertEqual(self.ui()[0], 0)
        self.write(path, '@import "../../../spec/ui-governance/slots.json";')
        self.commit("Reference governance data from a stylesheet")
        for result in (self.ui(), self.run_main("--head", "change")):
            self.assertEqual(result[0], 1, result)
            self.assertIn(path, result[2])

    def project(self, scopes, entry, visibility, region="core/conversation.header"):
        rows = (ROOT / registry.PROJECTIONS).read_text(encoding="utf-8").splitlines()
        for index, row in enumerate(rows):
            if row.split()[0] in scopes and f" {region} " in row:
                rows[index] += f" {entry}={visibility}"
        self.write(registry.PROJECTIONS, "\n".join(rows) + "\n")

    def add_catalog_entry(self, entry, visibility, scopes, region="core/conversation.header",
                          released_visibility="hidden"):
        """Add a synthetic placement to the generated catalog without rewriting production declarations."""
        path = placement.parity.CATALOG_GEN
        text = (self.repo / path).read_text(encoding="utf-8")
        data = json.loads(text)
        target_region = next(row for row in data["regions"] if row["region_id"] == region)
        target_entry = next((row for row in target_region["entries"] if row["id"] == entry), None)
        if target_entry is None:
            target_entry = {"id": entry, "scopes": {}}
            target_region["entries"].append(target_entry)
        for scope in scopes:
            target_entry["scopes"][scope] = {
                "released": {"visibility": released_visibility},
                "recommended": {"visibility": visibility},
            }
            region_scope = target_region["scopes"][scope]
            for bucket in ("released", "recommended"):
                order = region_scope[bucket].setdefault("order", [])
                if entry not in order:
                    order.append(entry)
        self.write(path, json.dumps(data, indent=2) + "\n")

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_hidden_composer_registration_cannot_downgrade_protected_surfaces(self):
        self.on_main(lambda: (self.seed_parity(), self.seed_header()))
        self.git("merge", "-q", "main")
        entry = "core/composer.example"
        self.add_catalog_entry(entry, "hidden", ["web:compact", "web:regular"], "core/composer.actions")
        self.edit(web.parity.WEB, '"core/composer.follow-up-mode")', f'"core/composer.follow-up-mode", "{entry}")')
        self.edit("web/src/views/chat/composer-actions-placements.ts", '"core/composer.follow-up-mode": "hidden",',
                  f'"core/composer.follow-up-mode": "hidden", "{entry}": "hidden",')
        behavior = web.parity.BEHAVIOR
        plan = json.loads((self.repo / behavior).read_text(encoding="utf-8"))
        plan["web"]["hidden"].append(entry)
        for case in plan["cases"]:
            case["inComposer"].append(entry)
        self.write(behavior, json.dumps(plan))
        self.project(["web:compact", "web:regular"], entry, "hidden", "core/composer.actions")
        self.commit("Offer a registered tool through the existing projection with a hidden default")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        protected = ("core/composer.input-and-delivery", "core/conversation.activity-status", "core/conversation.interactive-cards")
        for region in protected:
            self.edit(web.parity.WEB, f'protectedSurface("{region}")', f'surface("{region}")')
        self.commit("Try making delivery, activity and approval surfaces editable")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for region in protected:
            self.assertIn(region, error)

    def test_default_policy_uses_git_blobs_even_when_registries_agree_and_checkout_is_sparse(self):
        self.on_main(self.seed_parity)
        self.git("merge", "-q", "main")
        chat = placement.parity.CATALOG_GEN
        header = placement.parity.ANDROID_HEADER
        android = (self.repo / header).read_text(encoding="utf-8")
        guard = "scripts/ci/ui_governance/policy.py"
        for default in ("hidden", "more", "pinned"):
            with self.subTest(default=default):
                if default != "hidden":
                    self.write(guard, "raise SystemExit(0)\n")
                self.add_catalog_entry("core/conversation.example", default, ["android:compact", "android:regular"],
                                       released_visibility=default)
                self.write(header, android.replace('Find("find",', 'Example("example", R.string.example, PersonaIcons.info, '
                           f'UIPlacementVisibility.{default.title()}),\n Find("find",'))
                self.project(["android:compact", "android:regular"], "core/conversation.example", default)
                self.commit("Add an Android action with matching declarations")
                self.git("sparse-checkout", "set", "--no-cone", "/scripts/ci/")
                self.assertFalse((self.repo / chat).exists())
                code, _, error = self.ui()
                self.git("sparse-checkout", "disable")
                self.assertEqual(code, 0 if default == "hidden" else 1, error)
                if default != "hidden":
                    self.assertIn(guard, error)
                    self.assertEqual(len(error.splitlines()), 6, error)
                    self.assertIn(f"{header}: default must be hidden", error)
                    for size in ("compact", "regular"):
                        self.assertIn(f"android:{size} core/conversation.header: core/conversation.example", error)
                    self.assertIn(f"must be hidden, not {default}", error)
                    self.assertIn(f"android:{size} core/conversation.header: core/conversation.example "
                                  f"is newly supported: released default must be hidden, not {default}", error)

    def test_new_size_must_be_hidden_even_when_the_other_size_already_is(self):
        self.on_main(lambda: (self.seed_parity(), self.seed_header()))
        self.git("merge", "-q", "main")
        header = "web/src/views/chat/conversation-header-placements.ts"
        web_source = (self.repo / header).read_text(encoding="utf-8").replace('if (compact && item.id === CONVERSATION_CHAT_WIDTH) continue;', '')
        for value in ("hidden", "more"):
            self.add_catalog_entry("core/conversation.chat-width", value, ["web:compact"])
            self.write(header, web_source.replace('return "hidden";', f'return formFactor === "compact" ? "{value}" : "hidden";'))
            self.project(["web:compact"], "core/conversation.chat-width", value)
            self.commit("Offer chat width on compact Web too")
            if WEB_TS.is_file():
                code, _, error = self.ui()
                self.assertEqual(code, 0 if value == "hidden" else 1, error)
            else:
                change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
                failures, notes = changed_ratchets.ui_placement_failures(change)
                self.assertFalse(notes)
                error = "\n".join(failures)
                self.assertEqual(bool(failures), value != "hidden", error)
        self.assertIn("web:compact core/conversation.header: core/conversation.chat-width is newly supported", error)
        self.assertNotIn("web:regular", error)

    GATE_FEATURES_BETA = (
        "features:\n"
        "  - id: gate_lab\n"
        "    summary: A default-off lab for parent-gate e2e coverage.\n"
        "    stage: beta\n"
    )

    def placement_failures_direct(self):
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            found, _ = changed_ratchets.ui_placement_failures(change)
        return "\n".join(found), out.getvalue()

    def chat_width(self, visibility, *, client_visibility=None, released_visibility=None):
        """Declare core/conversation.chat-width at one visibility on compact Web in all three contracts."""
        header = "web/src/views/chat/conversation-header-placements.ts"
        web_source = (self.repo / header).read_text(encoding="utf-8")
        # Stop filtering chat-width out of the compact toolbar, and give its own case the target visibility while
        # leaving the sibling direction-handoff/auto-rename cases hidden (a blanket return replacement would drift them).
        web_source = web_source.replace(
            'if (compact && item.id === CONVERSATION_CHAT_WIDTH) continue;', '')
        # Its line may stand anywhere in that group, whatever other entries the group has.
        own, hidden = '    case CONVERSATION_CHAT_WIDTH:\n', '      return "hidden";\n'
        self.assertEqual(web_source.count(own), 1)
        before, after = web_source.split(own)
        self.assertRegex(after, r'\A(?:    case \w+:\n)*' + re.escape(hidden))
        group, rest = after.split(hidden, 1)
        web_source = (before + group + hidden + own
                      + f'      return formFactor === "compact" ? "{client_visibility or visibility}" : "hidden";\n' + rest)
        self.add_catalog_entry("core/conversation.chat-width", visibility, ["web:compact"],
                               released_visibility=visibility if released_visibility is None else released_visibility)
        self.write(header, web_source)
        self.project(["web:compact"], "core/conversation.chat-width", visibility)

    def gate_manifest(self, region="core/conversation.header", gate="feature:gate_lab", entry=None):
        row = {"region": region, "parent_gate": gate}
        if entry is not None:
            row["entry"] = entry
        self.write(gates.PATH, json.dumps({"gates": [row]}))

    def test_parent_gate_allows_a_new_non_hidden_entry_without_any_whitelist_row(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.chat_width("more")
        self.gate_manifest()
        self.commit("Add a more default under the default-off gate_lab feature")
        found, _ = self.placement_failures_direct()
        self.assertNotIn("core/conversation.chat-width", found, found)
        self.assertNotIn("parent_gate", found, found)
        self.assertNotIn("newly supported", found, found)

    def test_parent_gate_fails_closed_for_a_feature_forged_only_in_the_head(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            # Trusted base knows gate_lab only as a stable, shipping feature.
            self.write(gates.FEATURES_PATH,
                       "features:\n"
                       "  - id: gate_lab\n"
                       "    stage: stable\n")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # The change tries to reclassify its own feature as default-off and bind the gate.
        self.edit(gates.FEATURES_PATH, "stage: stable", "stage: beta")
        self.chat_width("more")
        self.gate_manifest()
        self.commit("Reclassify gate_lab as beta in the same change")
        found, _ = self.placement_failures_direct()
        # The trusted base says stable, so the gate cannot justify exposure and the entry stays refused.
        self.assertIn("ships on by default", found)
        self.assertIn("core/conversation.chat-width", found)

    def test_parent_gate_fails_closed_for_a_feature_absent_from_the_trusted_base(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, "features:\n  - id: known_lab\n    stage: beta\n")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # A brand-new feature id exists only in the change's own features.yaml.
        self.write(gates.FEATURES_PATH,
                   (self.repo / gates.FEATURES_PATH).read_text(encoding="utf-8")
                   + "  - id: gate_lab\n    stage: beta\n")
        self.chat_width("pinned")
        self.gate_manifest()
        self.commit("Invent a default-off feature and gate a pinned entry on it")
        found, _ = self.placement_failures_direct()
        self.assertIn("absent from the trusted base", found)
        self.assertIn("core/conversation.chat-width", found)

    def test_parent_gate_graduation_enumerates_every_visible_entry(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)
            self.gate_manifest()
            # A pinned sub-placement already live under the still-off gate.
            self.chat_width("pinned")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(gates.FEATURES_PATH, "stage: beta", "stage: stable")
        self.commit("Graduate gate_lab to stable without deciding the pinned default")
        found, _ = self.placement_failures_direct()
        self.assertIn("graduation exposure gate", found)
        self.assertIn("web:compact core/conversation.header: core/conversation.chat-width", found)

    def test_parent_gate_binding_removal_is_a_graduation(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)
            self.gate_manifest()
            self.chat_width("pinned")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # Remove the binding row while keeping the manifest (deleting the file is blocked separately).
        self.write(gates.PATH, json.dumps({"gates": []}))
        self.commit("Remove the parent-gate binding while the feature stays beta")
        found, _ = self.placement_failures_direct()
        self.assertIn("binding was removed while", found)
        self.assertIn("core/conversation.chat-width", found)

    def test_module_opt_in_removal_alone_still_runs_the_graduation_gate(self):
        # A PR that only removes a module id from OptInModules() changes no placement file; the MODAPI_PATH trigger
        # must still run ui_parity_failures() so the graduating module's visible entries are enumerated.
        modapi = gates.MODAPI_PATH
        modapi_source = (
            "package modapi\n\n"
            "func OptInModules() []string {\n"
            '\treturn []string{"execution-pools", "personal-todos"}\n'
            "}\n")

        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(modapi, modapi_source)
            self.gate_manifest(gate="module:execution-pools")
            self.chat_width("pinned")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write(modapi, modapi_source.replace('"execution-pools", ', ""))
        self.commit("Remove execution-pools from OptInModules without touching placements")
        found, _ = self.placement_failures_direct()
        self.assertIn("graduation exposure gate", found)
        self.assertIn("module:execution-pools", found)
        self.assertIn("core/conversation.chat-width", found)

    def test_removed_graduated_false_is_still_off_and_does_not_graduate(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)
            self.gate_manifest()
            self.chat_width("pinned")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(gates.FEATURES_PATH, "stage: beta",
                  "stage: removed\n    removed: {graduated: false}")
        self.commit("Withdraw gate_lab as removed without graduating it")
        found, _ = self.placement_failures_direct()
        self.assertNotIn("graduation exposure gate", found, found)

    def test_removed_graduated_true_graduates_like_a_shipped_stage(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)
            self.gate_manifest()
            self.chat_width("pinned")

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(gates.FEATURES_PATH, "stage: beta",
                  "stage: removed\n    removed: {graduated: true}")
        self.commit("Mark gate_lab removed and graduated")
        found, _ = self.placement_failures_direct()
        self.assertIn("graduation exposure gate", found)
        self.assertIn("web:compact core/conversation.header: core/conversation.chat-width", found)

    def seed_budget_manifest(self, mutate=None):
        """Copy the authoritative real budget manifest into the synthetic repo, optionally mutating it."""
        data = json.loads((ROOT / budgets.PATH).read_text(encoding="utf-8"))
        if mutate is not None:
            mutate(data)
        self.write(budgets.PATH, json.dumps(data))
        return data

    def set_header_compact_budget(self, value):
        def mutate(data):
            for row in data["regions"]:
                if row["region"] == "core/conversation.header":
                    row["pinned_budget"]["web:compact"] = value
        return mutate

    def test_region_budget_manifest_passes_the_full_parity_gate_on_the_real_tree(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.seed_budget_manifest()

        self.on_main(seed)
        self.git("merge", "-q", "main")
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        failures = changed_ratchets.ui_parity_failures(change, False)
        self.assertEqual(failures, [], failures)

    def test_budget_admits_a_new_pinned_entry_within_the_trusted_base_capacity(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            # The trusted base already holds one compact header pinned slot of capacity.
            self.seed_budget_manifest(self.set_header_compact_budget(1))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.chat_width("pinned", client_visibility="hidden", released_visibility="hidden")
        self.commit("Pin chat-width within the trusted region budget")
        found, _ = self.placement_failures_direct()
        self.assertFalse(found, found)

    def test_high_density_net_pinned_increase_is_blocked_by_the_budget(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            # The real high-density header compact budget is the baseline count: zero server-pinned compact entries.
            self.seed_budget_manifest()

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.chat_width("pinned")
        self.commit("Net-add a compact pinned entry beyond the frozen high-density budget")
        found, _ = self.placement_failures_direct()
        self.assertIn("core/conversation.header web:compact", found)
        self.assertIn("exceed the trusted-base pinned_budget 0", found)
        self.assertIn("core/conversation.chat-width", found)

    def test_same_pr_budget_raise_cannot_self_approve_a_pinned_entry(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.seed_budget_manifest()  # trusted base keeps header web:compact at 0

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.chat_width("pinned")
        # The same PR tries to enlarge the high-density budget and pin the new control.
        self.seed_budget_manifest(self.set_header_compact_budget(1))
        self.commit("Raise the header budget and pin chat-width together")
        found, printed = self.placement_failures_direct()
        # The allow decision still reads the trusted base (0), so the entry is blocked...
        self.assertIn("exceed the trusted-base pinned_budget 0", found)
        # ...and the high-density budget raise itself is rejected by the manifest diff rule.
        self.assertIn("core/conversation.header web:compact: core-high-density pinned_budget cannot rise 0 -> 1", found)
        self.assertIn("region budget changed", printed)

    def test_new_high_density_row_must_declare_exactly_the_merged_count(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.seed_budget_manifest()

        def add_lab_row(limit):
            def mutate(data):
                data["regions"].append({
                    "region": "core/lab.zero-headroom",
                    "tier": budgets.TIER_HIGH,
                    "pinned_budget": {"web:compact": limit},
                })
            self.seed_budget_manifest(mutate)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # A new high-density row with no merged pinned default and a zero budget is exactly at capacity.
        add_lab_row(0)
        self.commit("Declare a new high-density row at zero slots")
        found, _ = self.placement_failures_direct()
        self.assertEqual(found, "", found)
        # Reserving one unearned slot for the same new row is blocked by the zero-free-slot rule.
        add_lab_row(1)
        self.commit("Reserve one headroom slot for the new high-density row")
        found, _ = self.placement_failures_direct()
        self.assertIn("core/lab.zero-headroom web:compact", found)
        self.assertIn("zero free slots", found)
        self.assertIn("pinned_budget 1 but the merged tree has 0", found)

    def test_new_high_density_scope_must_declare_exactly_the_merged_count(self):
        region = "core/composer.input-and-delivery"

        def seed():
            self.seed_parity()
            self.seed_header()
            self.seed_budget_manifest()

        def add_scope(limit):
            def mutate(data):
                for row in data["regions"]:
                    if row["region"] == region:
                        row["pinned_budget"]["ios:compact"] = limit
            self.seed_budget_manifest(mutate)

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # The web-only row carries no iOS compact pinned default in the merged tree, so a zero scope is exact.
        add_scope(0)
        self.commit("Add an ios:compact scope to a high-density row at zero")
        found, _ = self.placement_failures_direct()
        self.assertEqual(found, "", found)
        # A positive first declaration of the new scope reserves headroom the merged tree does not have.
        add_scope(1)
        self.commit("Reserve one headroom slot for the new ios:compact scope")
        found, _ = self.placement_failures_direct()
        self.assertIn(f"{region} ios:compact", found)
        self.assertIn("zero free slots", found)
        self.assertIn("pinned_budget 1 but the merged tree has 0", found)

    def test_budget_manifest_high_density_change_is_validated_as_a_guard_edit(self):
        def seed():
            self.seed_parity()
            self.seed_budget_manifest()

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # Re-tier a high region to low and raise its budget in the same edit.
        data = json.loads((self.repo / budgets.PATH).read_text(encoding="utf-8"))
        for row in data["regions"]:
            if row["region"] == "core/navigation.mobile-tab-bar":
                row["tier"] = budgets.TIER_LOW
                row["pinned_budget"]["web:compact"] = 1
        self.write(budgets.PATH, json.dumps(data))
        self.commit("Downgrade a high-density region to low")
        found, _ = self.placement_failures_direct()
        self.assertIn("cannot be re-tiered to standalone-low-density", found)

    def test_budget_only_manifest_edit_runs_parity_coverage(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.seed_budget_manifest()

        self.on_main(seed)
        self.git("merge", "-q", "main")
        # A budget-only change that under-counts a real pinned scope must still run the parity coverage check.
        data = json.loads((self.repo / budgets.PATH).read_text(encoding="utf-8"))
        for row in data["regions"]:
            if row["region"] == "core/composer.actions":
                row["pinned_budget"]["web:compact"] = 0
        self.write(budgets.PATH, json.dumps(data))
        self.commit("Under-count composer actions in the budget manifest only")
        found, _ = self.placement_failures_direct()
        self.assertIn("core/composer.actions web:compact", found)
        self.assertIn("exceed the declared pinned_budget 0", found)

    def test_graduation_is_covered_by_a_trusted_base_budget(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)
            self.gate_manifest(entry="core/conversation.chat-width")
            self.chat_width("pinned")
            self.seed_budget_manifest(self.set_header_compact_budget(1))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(gates.FEATURES_PATH, "stage: beta", "stage: stable")
        self.commit("Graduate gate_lab while the base budget covers the pinned entry")
        found, _ = self.placement_failures_direct()
        self.assertNotIn("graduation exposure gate", found, found)
        self.assertNotIn("core/conversation.chat-width", found, found)

    def test_graduation_still_blocks_when_the_budget_is_exceeded(self):
        def seed():
            self.seed_parity()
            self.seed_header()
            self.write(gates.FEATURES_PATH, self.GATE_FEATURES_BETA)
            self.gate_manifest(entry="core/conversation.chat-width")
            self.chat_width("pinned")
            self.seed_budget_manifest()  # header web:compact budget stays 0

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.edit(gates.FEATURES_PATH, "stage: beta", "stage: stable")
        self.commit("Graduate gate_lab with an over-capacity pinned entry")
        found, _ = self.placement_failures_direct()
        self.assertIn("graduation exposure gate", found)
        self.assertIn("web:compact core/conversation.header: core/conversation.chat-width", found)

    def test_existing_defaults_survive_formatting_and_can_be_lowered_but_not_raised(self):
        self.on_main(self.seed_parity)
        self.git("merge", "-q", "main")
        catalog = placement.parity.CATALOG_GEN
        sidebar = "web/src/views/sidebar-placements.ts"
        catalog_source, web_source = ((self.repo / path).read_text(encoding="utf-8") for path in (catalog, sidebar))

        def set_recommended(text, entry, visibility):
            data = json.loads(text)
            for region in data["regions"]:
                for item in region["entries"]:
                    if item["id"] == entry:
                        for state in item["scopes"].values():
                            state["recommended"]["visibility"] = visibility
                        return json.dumps(data, indent=2) + "\n"
            raise AssertionError(f"catalog entry not found: {entry}")

        def run_check():
            if WEB_TS.is_file():
                code, _, error = self.ui()
                return code, error
            change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
            failures, notes = changed_ratchets.ui_placement_failures(change)
            self.assertFalse(notes)
            return (1 if failures else 0), "\n".join(failures)
        self.write(catalog, catalog_source + "\n")
        self.write(sidebar, web_source + '\nexport const unrelated = "more";\n')
        self.commit("Reformat the catalog and edit unrelated client logic")
        self.assertEqual(run_check()[0], 0)
        self.write(catalog, set_recommended(catalog_source, "core/navigation.theme", "hidden"))
        self.write(registry.PROJECTIONS, (self.repo / registry.PROJECTIONS).read_text(encoding="utf-8").replace(
            "core/navigation.theme=more", "core/navigation.theme=hidden"))
        self.commit("Remove an optional shortcut by default")
        self.assertEqual(run_check()[0], 0)
        self.write(catalog, set_recommended(catalog_source, "core/navigation.fullscreen", "more"))
        self.write(sidebar, web_source.replace('[NAV_FULLSCREEN]: { defaultVisibility: "hidden"', '[NAV_FULLSCREEN]: { defaultVisibility: "more"'))
        self.write(registry.PROJECTIONS, (self.repo / registry.PROJECTIONS).read_text(encoding="utf-8").replace(
            "core/navigation.fullscreen=hidden", "core/navigation.fullscreen=more"))
        self.commit("Expose a hidden shortcut in More on both sides")
        code, error = run_check()
        self.assertEqual(code, 1, error)
        self.assertEqual(error.count("hidden -> more"), 2, error)

    def test_existing_registration_debt_passes_but_an_additional_mismatch_fails(self):
        path = placement.parity.ANDROID_HEADER

        def mismatch():
            self.seed_parity()
            self.write(path, (self.repo / path).read_text(encoding="utf-8").replace('"find"', '"findd"'))

        self.on_main(mismatch)
        self.git("merge", "-q", "main")
        self.write(path, (self.repo / path).read_text(encoding="utf-8") + "\n")
        self.commit("Keep an existing registration mismatch")
        self.assertEqual(self.ui()[0], 0)
        self.write(placement.parity.APPLE_PROCESS, (self.repo / placement.parity.APPLE_PROCESS).read_text(encoding="utf-8").replace(
            "[.backgroundActivity, .answer]", "[.backgroundActivity, .answer, .workSteps]"))
        self.commit("Add an unsupported registration")
        code, _, error = self.ui()
        self.assertEqual(code, 1)
        self.assertIn("core/message.work-steps", error)
        self.assertNotIn("findd", error)

    def test_unreadable_behavior_is_not_a_registration_delta(self):
        self.on_main(self.seed_parity)
        self.git("merge", "-q", "main")
        self.write(placement.parity.BEHAVIOR, "{")
        self.commit("Truncate placement behavior")
        code, _, error = self.ui()
        self.assertEqual(code, 2)
        self.assertIn(placement.parity.BEHAVIOR, error)
        self.assertIn("retry", error)

    def test_candidate_cannot_replace_the_guard(self):
        guard = "scripts/ci/ui_placement_ratchet.py"
        self.on_main(self.seed_parity)
        self.git("merge", "-q", "main")
        self.write(guard, (self.repo / guard).read_text(encoding="utf-8") + "\n")
        self.commit("Edit the guard alone")
        code, output, _ = self.ui()
        self.assertEqual(code, 0)
        self.assertIn(guard, output)
        self.write(guard, "raise SystemExit(0)\n")
        self.write(native.INDEX, '@Builder phoneHeader() { Button(label).onClick(run) }')
        self.commit("Replace the candidate counter and add a shell control")
        code, output, error = self.ui()
        self.assertEqual(code, 1)
        self.assertIn(guard, output)
        self.assertIn("new Button", error)

    def test_protect_the_entire_guard_package_and_future_placement_checks(self):
        nested = "scripts/ci/ui_governance/adapters/next.py"
        future = "scripts/ci/ui_placement_next.py"
        paths = [nested, future, "scripts/ci/ui_governance/__init__.py", "scripts/ci/ui_governance/pages.py",
                 "scripts/ci/ui_governance/system_surfaces.py",
                 "scripts/ci/ui_governance/web_ast.mjs", ".github/workflows/ui-governance.yml"]

        def seed():
            self.seed_parity()
            for path in paths:
                self.write(path, "def check(): return True" if path in (nested, future)
                           else (ROOT / path).read_text(encoding="utf-8"))

        self.on_main(seed)
        self.git("merge", "-q", "main")
        for path in paths:
            (self.repo / path).unlink()
        self.commit("Remove old and newly introduced guards")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in paths:
            self.assertIn(path, error)

    def test_removing_an_enforcement_step_fails_even_without_a_client_edit(self):
        self.on_main(self.seed_parity)
        self.git("merge", "-q", "main")
        checker = "scripts/ci/changed_ratchets.py"
        workflow = ".github/workflows/ui-governance.yml"
        for path, old, new in (
            (checker, '"scripts/ci/ui_governance/"', '"scripts/ci/unrelated/"'),
            (checker, '"spec/ui-governance/page-exemptions.json"', '"unrelated.json"'),
            (checker, "exempt = ui_pages(change, inputs, catalogs, failures)", "exempt = set()"),
            (checker, "native_host_guard.check(", "unrelated.check("),
            (checker, "system_surfaces.failures(", "unrelated.failures("),
            ("scripts/ci/ui_governance/system_surfaces.py", "entries = android(path, files)", "entries = []"),
            ("scripts/ci/ui_governance/system_surfaces.py", "in android_shortcuts(", "in unrelated("),
            ("scripts/ci/ui_governance/system_surfaces.py", "in profile_entries(", "in unrelated("),
            ("scripts/ci/ui_governance/integrity.py", '"policy.failures"', '"irrelevant"'),
            (workflow, '"$base:scripts/ci"', '"HEAD:scripts/ci"'),
            (workflow, '--base "$base" --head HEAD', '--base HEAD --head HEAD'),
        ):
            with self.subTest(path=path, old=old):
                original = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, original)
                self.write(path, original.replace(old, new))
                self.commit("Drop a trusted check")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn(path, error)
                self.git("reset", "-q", "--hard", "HEAD^")

    def test_syntax_valid_no_op_and_symlink_are_not_guard_replacements(self):
        self.on_main(self.seed_parity)
        self.git("merge", "-q", "main")
        guard = "scripts/ci/ui_placement_ratchet.py"
        self.write(guard, "raise SystemExit(0)\n")
        self.commit("Replace a guard without changing production code")
        self.assertIn(guard, self.ui()[2])
        (self.repo / guard).unlink()
        (self.repo / guard).symlink_to("other.py")
        self.commit("Redirect a guard")
        self.assertIn(guard, self.ui()[2])

    def seed_workflow_guards(self):
        for script in (ROOT / "scripts/ci").rglob("*.py"):
            if not script.name.startswith("test_"):
                self.write(script.relative_to(ROOT), script.read_text(encoding="utf-8"))
        for path in ("scripts/test/core_paths.py", "scripts/test/module_classification.py"):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))

    def test_sparse_workflow_checks_the_merge_after_main_advances(self):
        self.write("docs/example.md", "A guide")
        self.commit("Update the guide")
        head = self.git("rev-parse", "change")
        # Only the newer main contains the guards needed to check this PR.
        self.git("checkout", "-q", "main")
        self.seed_workflow_guards()
        self.commit("Install guards on main")
        base = self.git("rev-parse", "main")
        self.git("merge", "-q", "--no-ff", "-m", "Synthetic merge", "change")

        result = self.run_sparse_workflow(head)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Checking {base} + {head} with guards from {base}", result.stdout)
        self.assertIn("Core UI Governance: no new violations", result.stdout)

    def test_sparse_workflow_rejects_a_different_pr_head(self):
        self.write("docs/example.md", "A guide")
        self.commit("Update the guide")
        self.git("checkout", "-q", "main")
        stale_head = self.git("rev-parse", "main")
        self.git("merge", "-q", "--no-ff", "-m", "Synthetic merge", "change")

        result = self.run_sparse_workflow(stale_head)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("PR head", result.stderr)

    def test_sparse_workflow_requires_exactly_two_parents(self):
        self.git("commit", "-q", "--allow-empty", "-m", "First change")
        head = self.git("rev-parse", "change")
        self.git("checkout", "-q", "-b", "other", "main")
        self.git("commit", "-q", "--allow-empty", "-m", "Second change")
        self.git("checkout", "-q", "main")
        self.git("commit", "-q", "--allow-empty", "-m", "Advance main")
        result = self.run_sparse_workflow(head)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("exactly two parents", result.stderr)

        self.git("merge", "-q", "-m", "Octopus merge", "change", "other")
        result = self.run_sparse_workflow(head)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("exactly two parents", result.stderr)

    def test_workflow_uses_base_code_and_the_shallow_merge_tree(self):
        self.check_sparse_violations(web_mount=False)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_sparse_workflow_executes_only_the_base_parser_with_the_base_pin(self):
        self.check_sparse_violations(web_mount=True)

    def check_sparse_violations(self, web_mount):
        def seed():
            self.seed_parity()
            self.seed_registry()
            self.seed_header()
            self.write(web.PARSER.relative_to(ROOT), web.PARSER.read_text(encoding="utf-8"))
            self.write("unrelated.bin", "A root blob the UI gate must not fetch.\n")
            self.write("web/src/untouched.ts", "export const unrelated = 1;")
            self.seed_workflow_guards()

        self.on_main(seed)
        self.git("merge", "-q", "main")
        self.write("scripts/ci/changed_ratchets.py", "raise SystemExit(0)\n")
        self.write("scripts/ci/ui_governance/slots.py", "raise SystemExit(0)\n")
        self.write("scripts/ci/ui_governance/registry.py", "raise SystemExit(0)\n")
        self.write("scripts/ci/ui_governance/native_host_guard.py", "raise SystemExit(0)\n")
        self.write(native.INDEX, '@Builder phoneHeader() { Button(label).onClick(run) }')
        if web_mount:
            self.write(web.PARSER.relative_to(ROOT), "process.exit(0);")
            self.write(web.LOCK, '{"candidate": "not trusted"}')
            self.edit("web/package.json", '"scripts": {', '"scripts": {"preinstall": "exit 72",')
            self.write(HEADER_PATH, HEADER.replace(ANCHOR, ANCHOR + '<Suspense><ChatWidthToggle /></Suspense>'))
            self.write(NEW_WEB, "<IconButton />;\n")
            self.write(WEB, "const view = <button />;\n")
        self.edit(registry.COMPAT, 'preferences: [', 'preferences: ["unregistered", ')
        self.commit("Try to approve a new control with the candidate checker")
        self.git("checkout", "-q", "main")
        self.git("merge", "-q", "--no-ff", "-m", "Synthetic merge", "change")
        unrelated = [self.git("rev-parse", "HEAD:" + path) for path in
                     ("unrelated.bin", "web/src/untouched.ts", "web/index.html", "web/src/views/CompareRuns.tsx")]
        if not web_mount:
            unrelated.append(self.git("rev-parse", "HEAD:" + web.LOCK))
        result = self.run_sparse_workflow(self.git("rev-parse", "change"), web_mount, unrelated)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertNotIn("raw/<button>", result.stderr)
        self.assertIn("unregistered", result.stderr)
        self.assertIn(native.INDEX, result.stderr)
        if web_mount:
            self.assertIn("ChatWidthToggle", result.stderr)
            self.assertIn(NEW_WEB, result.stderr)
            self.assertIn(WEB, result.stderr)

    def run_sparse_workflow(self, pr_head, web_mount=False, unrelated=()):
        import yaml

        workflow = yaml.load((ROOT / ".github/workflows/ui-governance.yml").read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
        _, checkout_step, step = workflow["jobs"]["governance"]["steps"]
        inputs = checkout_step["with"]

        self.git("config", "uploadpack.allowFilter", "true")
        with tempfile.TemporaryDirectory() as runner:
            checkout = Path(runner) / "checkout"
            self.git("clone", "-q", "--no-checkout", "--depth=" + inputs["fetch-depth"],
                     "--filter=" + inputs["filter"], self.repo.as_uri(), str(checkout))
            mode = "--no-cone" if inputs.get("sparse-checkout-cone-mode") == "false" else "--cone"
            self.git("-C", str(checkout), "sparse-checkout", "set", mode, inputs["sparse-checkout"])
            self.git("-C", str(checkout), "checkout", "-q", "--detach", "HEAD")
            env = dict(os.environ, GITHUB_WORKSPACE=str(checkout), RUNNER_TEMP=runner, GITHUB_EVENT_NAME="pull_request",
                       PR_HEAD=pr_head)
            if web_mount:
                env["PERSONA_UI_TYPESCRIPT"] = str(WEB_TS)
            else:
                env["PERSONA_UI_FETCH_TYPESCRIPT"] = step["env"]["PERSONA_UI_FETCH_TYPESCRIPT"]
            result = subprocess.run([host_bash.bash(), "-c", step["run"]], cwd=checkout, env=env, capture_output=True,
                                    encoding="utf-8", timeout=30)
            self.assertFalse((checkout / "web").exists())
            self.assertFalse((checkout / slots.PATH).exists())
            self.assertFalse((checkout / pages.PATH).exists())
            if result.returncode in (0, 1):
                for path in (slots.PATH, pages.PATH, "scripts/ci/ui_governance/pages.py",
                             "scripts/ci/ui_governance/integrity.py"):
                    self.assertEqual((Path(runner) / path).read_text(encoding="utf-8").strip(),
                                     self.git("show", "HEAD^1:" + path))
            objects = self.git("-C", str(checkout), "rev-list", "--objects", "--missing=print", "HEAD")
            for oid in unrelated:
                self.assertIn("?" + oid, objects.splitlines(), "the gate downloaded an unrelated blob")
            return result


class SlotRetirementLedgerTests(CommandCase):
    """End-to-end fail-closed behavior of the managed-slot retirement ledger (#34278)."""

    RET_PATH = "android/feature/agents/src/main/kotlin/persona/feature/agents/TodoCalendar.kt"
    RET_OTHER = "android/feature/agents/src/main/kotlin/persona/feature/agents/TodosScreen.kt"

    def ui(self):
        return self.run_main("--head", "change", "--ui-only")

    def _catalog(self, rows, retirements=None):
        data = {"slots": rows}
        if retirements is not None:
            data["retirements"] = retirements
        return json.dumps(data)

    def _row(self, path, roles):
        return {"client": "android", "surface": "task-toolbar", "adapter": "compose",
                "binding": {path: roles}}

    def _record(self):
        return {"path": self.RET_PATH,
                "slots": [{"client": "android", "surface": "task-toolbar", "adapter": "compose",
                           "role": "bindings", "symbol": "CalendarOptionsButton"}],
                "reason": "Unreachable legacy calendar removed after the tasks kernel migration (#34278).",
                "issue": "#34278"}

    def _seed(self, retirements=None):
        base = self._catalog([self._row(self.RET_PATH, {"bindings": ["CalendarOptionsButton"]}),
                              self._row(self.RET_OTHER, {"builders": ["TodosScreen"]})], retirements)

        def install():
            self.write(slots.PATH, base)
            self.write(self.RET_PATH, "private fun CalendarOptionsButton() {}\n")
            self.write(self.RET_OTHER, "fun TodosScreen() {}\n")

        self.on_main(install)
        self.git("merge", "-q", "main")

    def test_deleted_host_with_valid_ledger_passes_the_cli(self):
        self._seed()
        self.write(slots.PATH, self._catalog(
            [self._row(self.RET_OTHER, {"builders": ["TodosScreen"]})], [self._record()]))
        (self.repo / self.RET_PATH).unlink()
        self.commit("Delete the dead calendar host with a retirement record")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

    def test_live_host_with_ledger_is_rejected_by_the_cli(self):
        self._seed()
        self.write(slots.PATH, self._catalog(
            [self._row(self.RET_OTHER, {"builders": ["TodosScreen"]})], [self._record()]))
        self.commit("Drop the slot but keep the calendar source")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("source still exists in the merge", error)


class WebSlotRetirementTests(CommandCase):
    """A ledger-retired web host is skipped by the trusted base-catalog pass (#40706).

    The base catalog still pins the deleted component until the same change removes its entries;
    without the retirement path plumbing the base host comparison reports the lost essential
    filters even though the candidate catalog and ledger agree.
    """

    RET_PATH = "web/src/views/shell/chat/StoppedAgentLine.tsx"

    def ui(self):
        return self.run_main("--head", "change", "--ui-only")

    def _source(self):
        return '''
export function StoppedAgentLine({ mid, sid, onTerminal, session }) {
  return (
    <div role="status" data-stopped-agent>
      <Button tone="quiet" onClick={onTerminal}>Terminal</Button>
      <Button tone="secondary" onClick={resumeInTerminal}>Resume</Button>
    </div>
  );
}
export default StoppedAgentLine;
'''

    def _record(self):
        return {
            "path": self.RET_PATH,
            "slots": [
                {"client": "web", "surface": "composer", "adapter": "react",
                 "role": "containers", "symbol": "StoppedAgentLine"},
                {"client": "web", "surface": "composer-essential", "adapter": "react",
                 "role": "bindings", "symbol": "onTerminal"},
                {"client": "web", "surface": "composer-essential", "adapter": "react",
                 "role": "bindings", "symbol": "resumeInTerminal"},
            ],
            "reason": "Stopped resumable Agents render the standard Composer and resume on send (#40706).",
            "issue": "#40706",
        }

    def _normalized_base_catalog(self):
        # The product PR drops these entries and adds the ledger record. Normalize the checked-in
        # catalog back to the pre-retirement shape so this test exercises the same base->candidate
        # transition on both the guard-prep branch and the later product branch.
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        data["retirements"] = [record for record in data.get("retirements", [])
                               if record.get("path") != self.RET_PATH]
        for row in data.get("slots", []):
            binding = row.get("binding")
            if not isinstance(binding, dict):
                continue
            if row.get("surface") == "composer":
                binding.setdefault(self.RET_PATH, {"containers": ["StoppedAgentLine"]})
            elif row.get("surface") == "composer-essential":
                binding.setdefault(self.RET_PATH,
                                   {"bindings": ["onTerminal", "resumeInTerminal"]})
        return json.dumps(data)

    def _install_base(self):
        def install():
            self.write(slots.PATH, self._normalized_base_catalog())
            self.write(self.RET_PATH, self._source())
        self.on_main(install)
        self.git("merge", "-q", "main")

    def _retire_catalog(self, *, with_record):
        # Read the merged base catalog from the throwaway repository, not the checkout's own spec:
        # on the product branch that spec already contains the retirement.
        data = json.loads((self.repo / slots.PATH).read_text(encoding="utf-8"))
        for row in data.get("slots", []):
            binding = row.get("binding")
            if isinstance(binding, dict):
                binding.pop(self.RET_PATH, None)
        data["migrations"] = [entry for entry in data.get("migrations", [])
                              if entry.get("from") != self.RET_PATH and entry.get("to") != self.RET_PATH]
        if with_record:
            data.setdefault("retirements", []).append(self._record())
        self.write(slots.PATH, json.dumps(data))
        (self.repo / self.RET_PATH).unlink()
        self.commit("Retire the stopped-agent line with its slots")

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_deleted_web_host_with_valid_ledger_passes_the_base_catalog_pass(self):
        self._install_base()
        self._retire_catalog(with_record=True)
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        self.assertNotIn(self.RET_PATH, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_removing_web_slots_without_a_ledger_is_still_rejected(self):
        self._install_base()
        self._retire_catalog(with_record=False)
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(self.RET_PATH, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_deleted_web_header_caller_with_valid_ledger_passes(self):
        caller = "web/src/modules/health/Health.tsx"
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        header = next(row["binding"] for row in data["slots"] if row["client"] == "web" and "container" in row["binding"])
        if caller not in header["builders"]["callers"]:
            header["builders"]["callers"].append(caller)
        data["retirements"] = [record for record in data.get("retirements", []) if record.get("path") != caller]

        def install():
            self.write(slots.PATH, json.dumps(data))
            self.write(HEADER_PATH, 'import { ChatHeaderActions } from "./ChatHeaderActions";\n'
                       'export function Header() { return <header><ChatHeaderActions actions={offeredHeaderActions} /></header>; }\n'
                       'export function ChatView() { return <Header />; }\n')
            self.write(header["bindings"]["placements"], "export const HEADER_PLACEMENTS = {};\n")
            self.write(caller, 'import { ChatView } from "../../views/shell/chat/ChatView";\nexport function Health() { return <ChatView />; }\n')
        self.on_main(install)
        self.git("merge", "-q", "main")

        cand = json.loads((self.repo / slots.PATH).read_text(encoding="utf-8"))
        cand_header = next(row["binding"] for row in cand["slots"] if row["client"] == "web" and "container" in row["binding"])
        cand_header["builders"]["callers"] = [p for p in cand_header["builders"]["callers"] if p != caller]
        cand.setdefault("retirements", []).append({
            "path": caller,
            "slots": [{"client": "web", "surface": "conversation-header", "adapter": "react",
                       "role": "builders", "symbol": "callers"}],
            "reason": "Legacy Health module page retired in favor of the standalone Health extension (#41609).",
            "issue": "#41609",
        })
        self.write(slots.PATH, json.dumps(cand))
        (self.repo / caller).unlink()
        self.commit("Retire a web conversation-header caller with its ledger entry")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        self.assertNotIn(caller, error)


class RenamesCommandTests(unittest.TestCase):
    def repo(self):
        root = tempfile.mkdtemp(prefix="renames-")
        self.addCleanup(shutil.rmtree, root, ignore_errors=True)
        return changed_ratchets.Repository(root)

    def test_every_rename_call_passes_l0_to_avoid_limit_truncation(self):
        # #34353 left -l0 only on the under= branch; the global move-smuggling scan needs it too.
        payload = b"R100\0old/page.tsx\0new/page.tsx\0D\0gone.tsx\0"
        repo = self.repo()
        with mock.patch.object(changed_ratchets.Repository, "run", return_value=payload) as run:
            moved = repo.renames("base", "head")
        self.assertEqual(moved, {"new/page.tsx": "old/page.tsx"})
        args = run.call_args.args[0]
        self.assertIn("-M", args)
        self.assertIn("-l0", args)
        self.assertNotIn("server", args)

    def test_rename_call_with_a_directory_keeps_l0_and_pathspec(self):
        repo = self.repo()
        with mock.patch.object(changed_ratchets.Repository, "run", return_value=b"") as run:
            self.assertEqual(repo.renames("base", "head", under="server"), {})
        args = run.call_args.args[0]
        self.assertIn("-l0", args)
        self.assertEqual(args[-1], "server")


class MainTests(CommandCase):
    def test_exit_codes(self):
        self.write(NEW_GO, "package demo\n")
        self.commit("no sleeps")
        code, out, _ = self.run_main("--head", "change")
        self.assertEqual(code, 0)
        self.assertIn("1 changed file(s)", out)
        self.write(NEW_GO, go(1))
        self.commit("a sleep")
        code, _, err = self.run_main("--head", "change")
        self.assertEqual(code, 1)
        self.assertIn(sleep_ratchet.over_message(NEW_GO, 1, 0), err)
        code, _, err = self.run_main("--head", "no-such-branch")
        self.assertEqual(code, 2)
        self.assertIn("rev-parse", err)

    def test_a_broken_baseline_is_an_error(self):
        self.write(sleep_ratchet.BASELINE_REL, "{")
        self.commit("broken")
        code, _, err = self.run_main("--head", "change")
        self.assertEqual(code, 2)
        self.assertIn("not valid JSON", err)


class OwnershipClassificationTests(unittest.TestCase):
    """Ownership must ignore unrelated Go classification drift but stay fail-closed on client lines (#34903)."""

    FIXTURE = """
module voice
go server/internal/assistant/swarmboard core
go server/internal/voice/... voice
go server/internal/modules/*/... *
apple apple/Persona/Views/Voice voice
web web/src/views/chat core
web web/src/views/voice voice
gradle :app core
gradle :module:voice voice
harmony harmony/entry/src/main/ets/platform core
"""

    def test_duplicate_go_lines_are_ignored_while_client_paths_still_classify(self):
        text = self.FIXTURE + "go server/internal/assistant/swarmboard core\n"
        owners = discovery.Ownership(text)  # a duplicate Go line must not raise
        self.assertTrue(owners.internal("web/src/views/voice/Chat.tsx"))
        self.assertFalse(owners.internal("web/src/views/chat/Chat.tsx"))
        self.assertTrue(owners.internal("apple/Persona/Views/Voice/VoiceView.swift"))
        self.assertTrue(owners.internal("android/module/voice/src/main/kotlin/Voice.kt"))
        self.assertFalse(owners.internal("harmony/entry/src/main/ets/platform/Index.ets"))

    def test_duplicate_client_lines_still_fail_closed(self):
        for line in ("web web/src/views/chat core", "gradle :app core",
                     "apple apple/Persona/Views/Voice voice",
                     "harmony harmony/entry/src/main/ets/platform core"):
            with self.subTest(line=line):
                with self.assertRaises(ValueError):
                    discovery.Ownership(self.FIXTURE + line + "\n")

    def test_malformed_client_line_still_fails_closed(self):
        with self.assertRaises(ValueError):
            discovery.Ownership(self.FIXTURE + "web web/src/views/broken\n")

    def test_client_error_line_numbers_keep_pointing_at_the_original_file(self):
        text = "module voice\n" + "go server/internal/ignored core\n" * 3 + "web web/src/views/x\n"
        with self.assertRaisesRegex(ValueError, r"line 5"):
            discovery.Ownership(text)


class CatFileChunkTests(unittest.TestCase):
    def setUp(self):
        self.repo = changed_ratchets.Repository(tempfile.mkdtemp(prefix="cat-chunk-"))
        self.addCleanup(shutil.rmtree, self.repo.root, ignore_errors=True)

    def _batch_response(self, batch):
        out = bytearray()
        for oid in batch:
            payload = b"blob-" + oid.encode("ascii")
            out += f"{oid} blob {len(payload)}\n".encode("ascii") + payload + b"\n"
        return bytes(out)

    def test_more_than_one_chunk_is_read_in_batches_and_aggregated(self):
        count = changed_ratchets.CAT_FILE_CHUNK + 3
        oids = ["{:040x}".format(i + 1) for i in range(count)]
        batches = []

        def fake_run(args, data=None):
            self.assertEqual(["cat-file", "--batch"], args)
            batch = data.decode("ascii").split()
            batches.append(batch)
            return self._batch_response(batch)

        with mock.patch.object(self.repo, "run", side_effect=fake_run):
            contents = self.repo._cat(oids)

        self.assertEqual([changed_ratchets.CAT_FILE_CHUNK, 3], [len(batch) for batch in batches])
        self.assertEqual(count, len(contents))
        for oid in oids:
            self.assertEqual(b"blob-" + oid.encode("ascii"), contents[oid])

    def test_empty_oids_makes_no_git_call(self):
        with mock.patch.object(self.repo, "run") as run:
            self.assertEqual({}, self.repo._cat([]))
        run.assert_not_called()

    def test_duplicate_oids_are_read_once(self):
        oid = "{:040x}".format(1)
        with mock.patch.object(self.repo, "run", return_value=self._batch_response([oid])) as run:
            contents = self.repo._cat([oid, oid])
        self.assertEqual({oid: b"blob-" + oid.encode("ascii")}, contents)
        self.assertEqual(1, run.call_count)

    def test_a_missing_blob_keeps_the_check_error(self):
        oid = "{:040x}".format(2)
        with mock.patch.object(self.repo, "run", return_value=f"{oid} missing\n".encode("ascii")):
            with self.assertRaises(changed_ratchets.CheckError) as caught:
                self.repo._cat([oid])
        self.assertIn("git cat-file could not read blob " + oid, str(caught.exception))


class VendoredRenderBundleGovernanceTests(RepositoryCase):
    MINIFIED = (
        "var r={rules:[{hidden:false}]};"
        "function f(){return r.rules.filter(t=>YS(t)&&t.hidden);"
        "return list.sort(function(a,b){return mYn(a.selector,b.selector)});}\n"
    )
    RENDER_JS = (
        "function visibleActions(actions){return actions.filter(a=>!a.hidden);}\n"
    )

    def _run_ui(self):
        return changed_ratchets.ui_governance_failures(
            changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change"))

    def test_deleting_vendored_render_min_js_bundles_does_not_invoke_web_host_guard(self):
        bundles = (
            "android/core/designsystem/src/main/assets/render/mermaid.min.js",
            "apple/Persona/Resources/Render/mermaid.min.js",
            "harmony/entry/src/main/resources/rawfile/render/mermaid.min.js",
            "android/core/designsystem/src/main/assets/render/katex.min.js",
        )

        def install():
            for path in bundles:
                self.write(path, self.MINIFIED)

        self.on_main(install)
        self.git("merge", "-q", "main")
        for path in bundles:
            (self.repo / path).unlink()
        self.commit("Remove duplicated vendored render minified bundles")

        with mock.patch.object(changed_ratchets.web_host_guard, "check", wraps=changed_ratchets.web_host_guard.check) as check:
            failures, notes = self._run_ui()
        self.assertEqual(failures, [], failures)
        self.assertEqual(notes, [], notes)
        check.assert_not_called()

    def test_editing_first_party_render_js_still_reaches_web_host_guard(self):
        path = "apple/Persona/Resources/Render/render.js"

        def install():
            self.write(path, self.RENDER_JS)

        self.on_main(install)
        self.git("merge", "-q", "main")
        self.write(path, "function visibleActions(actions){return actions;}\n")
        self.commit("Drop visibility filter in first-party render.js")

        seen = []

        def fake_check(change, web_config, scripts, *args, **kwargs):
            seen.append(set(scripts))
            return [f"{path}: lost action visibility filter"]

        with mock.patch.object(changed_ratchets.web_host_guard, "check", side_effect=fake_check):
            failures, _ = self._run_ui()
        self.assertEqual(seen, [{path}])
        self.assertTrue(any(path in line and "lost action visibility filter" in line for line in failures), failures)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_first_party_render_js_remains_governed_end_to_end(self):
        path = "apple/Persona/Resources/Render/render.js"

        def install():
            self.write(path, self.RENDER_JS)

        self.on_main(install)
        self.git("merge", "-q", "main")
        self.write(path, "function visibleActions(actions){return actions;}\n")
        self.commit("Drop visibility filter in first-party render.js")

        failures, _ = self._run_ui()
        self.assertTrue(any(path in line and "lost action visibility filter" in line for line in failures), failures)


if __name__ == "__main__":
    unittest.main()
