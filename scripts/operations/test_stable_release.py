"""Exercise publication and recovery against an in-memory GitHub repository."""
import base64
import hashlib
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import release_pr
import stable_release
import tag_release


class StableReleaseTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.manifest = self.root / "downloads/latest.json"
        self.manifest.parent.mkdir()
        self.repo = "example/project"
        self.commit = "c" * 40
        self.tag = "v0.2.1"
        self.notes = "Upgrade instructions\n\n升级说明\n\nChanges"  # i18n-ignore
        self.manifest.write_text(json.dumps(dict(version="0.2.1", build=202611110749, notes=self.notes,
                                                 channel="release", commit=self.commit)))
        self.fixed = self.manifest.read_bytes()
        self.latest = "v0.2.0"
        self.refs = {self.latest: "a" * 40}
        self.body = "release-pr: 7"
        self.edits = []
        self.accept = True
        self.plan_path = self.root / "plan.json"
        self.plan = dict(repository=self.repo, tag=self.tag, commit=self.commit, pr=7, build=202611110749,
                         channel="release", previous_stable=release_pr.baseline_record(self.latest, "a"*40, b"policy"),
                         artifacts=[dict(name="latest.json", sha256=hashlib.sha256(self.fixed).hexdigest())])
        self.plan_path.write_text(json.dumps(self.plan))
        for mock in (patch("subprocess.check_output", side_effect=self.output),
                     patch("subprocess.run", side_effect=self.gh_run),
                     patch("urllib.request.urlopen", side_effect=self.fetch)):
            mock.start()
            self.addCleanup(mock.stop)

    def output(self, cmd, **kwargs):
        if cmd[:2] == ["git", "ls-remote"]:
            return "".join(f"{sha}\trefs/tags/{ref}\n" for ref, sha in self.refs.items())
        if cmd[:3] == ["gh", "release", "list"]:
            return json.dumps([{"tagName": ref} for ref in self.refs if "^" not in ref])
        if cmd[:3] == ["gh", "release", "view"]:
            self.assertEqual(cmd[-1], "body")
            return json.dumps({"body": self.body})
        if cmd[:3] == ["gh", "release", "download"]:
            if cmd[3] == self.tag:
                return self.fixed
            return json.dumps(dict(version=cmd[3][1:], commit=self.refs[cmd[3]], channel="release"))
        if cmd[:2] == ["gh", "api"]:
            if cmd[2].endswith("/releases/latest"):
                return json.dumps(dict(tag_name=self.latest, prerelease=False, draft=False))
            if "/contents/" in cmd[2]:
                return json.dumps({"content": base64.b64encode(b"policy").decode()})
            if "/git/tags" in cmd[4]:
                self.assertIn("object=" + self.commit, cmd)
                return json.dumps({"sha": "b" * 40})
        self.fail(cmd)

    def fetch(self, url, **kwargs):
        self.assertEqual(url, "https://github.com/example/project/releases/download/v0.2.1/latest.json")
        return io.BytesIO(self.fixed)

    def gh_run(self, cmd, **kwargs):
        if cmd[:2] == ["gh", "api"]:
            self.assertIn("ref=refs/tags/" + self.tag, cmd)
            self.refs[self.tag] = "b" * 40
            self.refs[self.tag + "^{}"] = self.commit
        elif "--notes-file" in cmd:
            self.assertIn("--latest=false", cmd)
            self.body = Path(cmd[-1]).read_text()
        elif "--latest" in cmd:
            if self.accept:
                self.latest = cmd[3]
        else:
            self.fail(cmd)
        self.edits.append(cmd)
        return subprocess.CompletedProcess(cmd, 0)

    def promote(self):
        return stable_release.promote_stable(self.repo, self.tag, self.manifest, self.plan_path)

    def test_initial_annotated_tag_body_and_verified_latest(self):
        release_pr.ensure_tag(self.plan)
        release_pr.finalize_body(self.plan, self.root)
        self.assertEqual(self.body, self.notes + "\n\nrelease-pr: 7")
        self.assertTrue(self.promote())
        self.assertEqual(self.latest, self.tag)
        self.assertEqual(len(self.edits), 3)

    def test_existing_tag_retry_preserves_notes_and_does_not_recreate_the_tag(self):
        self.refs[self.tag] = self.commit
        self.body = self.notes
        release_pr.ensure_tag(self.plan)
        release_pr.finalize_body(self.plan, self.root)
        release_pr.finalize_body(self.plan, self.root)
        self.assertEqual(len(self.edits), 1)
        self.assertEqual(self.body, self.notes + "\n\nrelease-pr: 7")
        self.refs[self.tag + "^{}"] = "e"*40
        with self.assertRaisesRegex(ValueError, "another source"):
            release_pr.ensure_tag(self.plan)

    def test_existing_tag_retry_after_promotion_accepts_only_the_verified_commit(self):
        self.refs[self.tag] = self.commit
        self.latest = self.tag
        release_pr.ensure_tag(self.plan)
        self.refs[self.tag] = "e" * 40
        with self.assertRaisesRegex(release_pr.ReleaseError, "another source"):
            release_pr.ensure_tag(self.plan)
        self.assertEqual(self.edits, [])

    def test_existing_tag_retry_rejects_another_stable_release_taking_latest(self):
        self.refs[self.tag] = self.commit
        self.latest = "v0.2.2"
        self.refs[self.latest] = "d" * 40
        with self.assertRaisesRegex(release_pr.ReleaseError, "baseline"):
            release_pr.ensure_tag(self.plan)
        self.assertEqual(self.edits, [])

    def test_existing_beta_tag_retry_does_not_depend_on_stable_latest(self):
        tag = self.tag + "-beta.1"
        self.refs[tag] = self.commit
        with patch.object(release_pr, "latest_tag") as latest:
            release_pr.ensure_tag(dict(self.plan, tag=tag, channel="beta"))
        latest.assert_not_called()
        self.assertEqual(self.edits, [])

    def test_already_promoted_verified_artifacts_need_no_second_edit(self):
        self.refs[self.tag] = self.commit
        self.body = self.notes + "\n\nrelease-pr: 7"
        self.latest = self.tag
        self.assertTrue(self.promote())
        self.assertEqual(self.edits, [])

    def test_incorrect_duplicate_and_misplaced_ownership_block_writes(self):
        self.refs[self.tag] = self.commit
        for body in ("release-pr: 8", "release-pr: 7\nrelease-pr: 7", "release-pr: 7\nrelease-pr: 8",
                     "release-pr: 7\nChanges", "text release-pr: 7", "release-pr: 07"):
            self.body = body
            with self.subTest(body=body), self.assertRaisesRegex(ValueError, "ownership"):
                release_pr.finalize_body(self.plan, self.root)
        self.assertEqual(self.edits, [])

    def test_changed_baseline_blocks_both_tag_and_promotion(self):
        self.refs[self.latest] = "d" * 40
        with self.assertRaisesRegex(ValueError, "baseline"):
            release_pr.ensure_tag(self.plan)
        self.refs[self.tag] = self.commit
        self.body = self.notes + "\n\nrelease-pr: 7"
        with self.assertRaisesRegex(ValueError, "baseline"):
            self.promote()
        self.assertEqual(self.edits, [])

    def test_older_stable_does_not_move_latest_backward(self):
        self.refs.update({self.tag: self.commit, "v0.10.0": "d"*40})
        self.assertFalse(self.promote())
        self.assertEqual(self.edits, [])

    def test_wrong_commit_manifest_or_body_cannot_move_latest(self):
        self.refs[self.tag] = "e"*40
        with self.assertRaisesRegex(ValueError, "commit"):
            self.promote()
        self.refs[self.tag] = self.commit
        self.fixed += b" "
        with self.assertRaisesRegex(ValueError, "latest.json"):
            self.promote()
        self.fixed = self.manifest.read_bytes()
        with self.assertRaisesRegex(ValueError, "notes"):
            self.promote()
        self.manifest.write_bytes(self.fixed + b" ")
        with self.assertRaisesRegex(ValueError, "plan"):
            self.promote()
        self.assertEqual(self.edits, [])

    def test_latest_readback_failure_is_an_error(self):
        self.refs[self.tag] = self.commit
        self.body = self.notes + "\n\nrelease-pr: 7"
        self.accept = False
        with self.assertRaisesRegex(tag_release.ConfigError, "did not become"):
            self.promote()


if __name__ == "__main__":
    unittest.main()
