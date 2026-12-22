"""A release PR can merge only after its exact proposed merge result passes every required platform check."""
import base64
import hashlib
import json
import tempfile
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_merge_gate as gate

COMMIT = "a" * 40
MERGE = "b" * 40


class ReleaseMergeGateTests(unittest.TestCase):
    def pr(self):
        return {
            "state": "open",
            "draft": False,
            "base": {"ref": "main"},
            "head": {"ref": "release/next", "sha": COMMIT, "repo": {"full_name": "nwverse/persona"}},
            "user": {"login": "chyroc"},
            "title": "release: v0.9.2-beta.2",
            "mergeable": True,
            "mergeable_state": "clean",
            "merge_commit_sha": MERGE,
        }

    def setUp(self):
        self.repo = "nwverse/persona"
        self.title = self.pr()["title"]
        self.target = "c" * 40
        self.descriptor = dict(version="0.9.2-beta.2", channel="beta", bridge="none", commit=self.target)
        self.plan = dict(self.descriptor, repository=self.repo, pr=7, source_commit=COMMIT, merge_commit=MERGE,
                         build=202612151000, policy_sha256=hashlib.sha256(b"policy").hexdigest(),
                         artifacts=[{"name": "latest.json", "sha256": "a"*64}])
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "plan.json"
            path.write_text(json.dumps(self.plan), encoding="utf-8")
            self.proof = gate.checks.receipt(path, 121, 901, "d"*64)
        self.artifact = {"name": "release-pr-verified-7-" + MERGE, "expired": False, "id": 901,
                         "workflow_run": {"id": 121}, "digest": "sha256:" + "d"*64}
        self.workflow = dict(id=121, path=".github/workflows/release-pr.yml", repository={"full_name": self.repo},
                             head_repository={"full_name": self.repo}, event="pull_request", head_sha=COMMIT,
                             head_branch="release/next", status="in_progress", conclusion=None)

    def check(self):
        return {"name": gate.checks.CHECK_NAME, "head_sha": MERGE, "status": "completed",
                "conclusion": "success", "external_id": gate.checks.external_id(7, MERGE),
                "app": {"slug": "github-actions"}, "output": {"summary": json.dumps(self.proof)}}

    def successful(self, command, **kwargs):
        endpoint = command[2]
        if "/pulls/" in endpoint:
            return json.dumps(self.pr())
        if "check-runs" in endpoint:
            return json.dumps({"check_runs": [self.check()]})
        if "/actions/runs/" in endpoint:
            return json.dumps(self.workflow)
        if "/contents/" in endpoint:
            data = json.dumps(self.descriptor).encode() if "release-prs" in endpoint else b"policy"
            return json.dumps({"content": base64.b64encode(data).decode()})
        return json.dumps({"artifacts": [self.artifact]})

    def test_exact_successful_merge_result_and_artifact_are_required(self):
        for args in ([], [MERGE, "121"]):
            gate.main(["gate", "7", COMMIT, self.title, *args],
                      env={"GITHUB_REPOSITORY": self.repo}, runner=self.successful)
        for field in ("source_commit", "merge_commit", "commit", "version", "channel", "bridge", "policy_sha256"):
            with self.subTest(field=field), patch.dict(self.proof, {field: "f"*40}), self.assertRaises(gate.ReleaseMergeError):
                gate.require_verified(self.repo, 7, COMMIT, self.title, runner=self.successful)
        for target, change in ((self.artifact, {"expired": True}), (self.artifact, {"workflow_run": {"id": 122}}),
                               (self.artifact, {"digest": "sha256:" + "0"*64}), (self.artifact, {"id": 902}),
                               (self.workflow, {"head_repository": {"full_name": "fork/project"}}),
                               (self.workflow, {"path": "other"}), (self.workflow, {"head_sha": MERGE}),
                               (self.workflow, {"head_branch": "another"})):
            with self.subTest(change=change), patch.dict(target, change), self.assertRaises(gate.ReleaseMergeError):
                gate.require_verified(self.repo, 7, COMMIT, self.title, runner=self.successful)
        for args in ([COMMIT, "121"], [MERGE, "122"]):
            with self.assertRaises(gate.ReleaseMergeError):
                gate.main(["gate", "7", COMMIT, self.title, *args], env={"GITHUB_REPOSITORY": self.repo},
                          runner=self.successful)

    def test_credential_check_is_selected_over_the_actions_job_check_with_the_same_name(self):
        credential = self.check()
        actions_job = {
            "name": gate.checks.CHECK_NAME,
            "head_sha": MERGE,
            # The Actions verify job carries a plain runner UUID, not the sealed credential id.
            "external_id": "8f3c1d2e-9b4a-4f6d-8c21-0a1b2c3d4e5f",
            "status": "completed", "conclusion": "success", "app": {"slug": "github-actions"},
            "output": {"summary": "not the sealed receipt"},
        }

        def runner(checks):
            def api(command, **kwargs):
                if "check-runs" in command[2]:
                    return json.dumps({"check_runs": checks})
                return self.successful(command, **kwargs)
            return api

        # The renamed-back Actions job and the release_merge_check credential share a name;
        # only the external_id-bound credential is the unique authoritative check.
        self.assertEqual(
            gate.require_verified(self.repo, 7, COMMIT, self.title, runner=runner([actions_job, credential])),
            self.proof)
        # A same-name Actions check with a plain UUID can never authorize the merge.
        with self.assertRaises(gate.ReleaseMergeError):
            gate.require_verified(self.repo, 7, COMMIT, self.title, runner=runner([actions_job]))
        # Two credential check-runs owning the same exact merge result stay ambiguous and fail closed.
        with self.assertRaises(gate.ReleaseMergeError):
            gate.require_verified(self.repo, 7, COMMIT, self.title,
                                 runner=runner([credential, dict(credential)]))

    def test_legacy_descriptor_keeps_the_target_and_defaults_only_the_missing_role(self):
        del self.descriptor["bridge"]

        def verify():
            return gate.require_verified(self.repo, 7, COMMIT, self.title, runner=self.successful)

        self.assertEqual(verify(), self.proof)
        for change in ({"commit": MERGE}, {"bridge": "required"}):
            with self.subTest(change=change), patch.dict(self.proof, change), self.assertRaises(gate.ReleaseMergeError):
                verify()
        for change in ({"bridge": None}, {"bridge": ""}, {"bridge": "auto"}, {"bridge": "self"}, {"ci_run_id": 0},
                       {"version": "0.9.1-beta.1"}, {"channel": "release"}):
            with self.subTest(change=change), patch.dict(self.descriptor, change), self.assertRaises(gate.ReleaseMergeError):
                verify()

    def test_only_a_missing_descriptor_at_the_exact_merge_allows_the_merge_target(self):
        def verify(error, *, missing_policy=False):
            def api(command, **kwargs):
                endpoint = command[2]
                if "/contents/.github/release-prs/" in endpoint:
                    self.assertTrue(endpoint.endswith(f"/0.9.2-beta.2.json?ref={MERGE}"))
                    raise subprocess.CalledProcessError(1, command, output=error)
                if "/contents/" in endpoint:
                    self.assertTrue(endpoint.endswith("?ref=" + MERGE))
                    if missing_policy:
                        raise subprocess.CalledProcessError(1, command, output=error)
                return self.successful(command, **kwargs)
            return gate.require_verified(self.repo, 7, COMMIT, self.title, runner=api)

        absent = '{"status":"404","message":"Not Found"}'
        with self.assertRaises(gate.ReleaseMergeError):
            verify(absent)
        self.proof["commit"] = MERGE
        self.assertEqual(verify(absent), self.proof)
        with self.assertRaises(gate.ReleaseMergeError):
            verify(absent, missing_policy=True)
        for error in ('{"status":"404","message":"No commit found for the ref"}',
                      '{"status":"403","message":"Forbidden"}', 'Not Found', None):
            with self.subTest(error=error), self.assertRaises(gate.ReleaseMergeError):
                verify(error)
        self.proof["bridge"] = "required"
        with self.assertRaises(gate.ReleaseMergeError):
            verify(absent)

    def test_default_check_output_pipes_stderr_for_gh_api_errors(self):
        calls = []

        def response(command, **kwargs):
            calls.append((command, kwargs))
            return self.successful(command, **kwargs)

        with patch.object(gate.subprocess, "check_output", side_effect=response):
            gate.require_verified(self.repo, 7, COMMIT, self.title)

        contents = [(command, kwargs) for command, kwargs in calls if "/contents/" in command[2]]
        self.assertTrue(contents)
        for command, kwargs in contents:
            self.assertTrue(kwargs.get("text"))
            self.assertEqual(kwargs.get("stderr"), subprocess.PIPE)

    def test_stderr_only_not_found_falls_back_but_other_stderr_fails_closed(self):
        seen_kwargs = []

        def verify(stderr):
            def api(command, **kwargs):
                endpoint = command[2]
                if "/contents/.github/release-prs/" in endpoint:
                    self.assertTrue(endpoint.endswith(f"/0.9.2-beta.2.json?ref={MERGE}"))
                    seen_kwargs.append(kwargs)
                    raise subprocess.CalledProcessError(1, command, output="", stderr=stderr)
                return self.successful(command, **kwargs)
            return gate.require_verified(self.repo, 7, COMMIT, self.title, runner=api)

        with self.assertRaises(gate.ReleaseMergeError):
            verify("gh: No commit found for the ref deadbeef (HTTP 404)")
        self.assertEqual(seen_kwargs[-1], {"text": True})

        self.proof["commit"] = MERGE
        self.assertEqual(verify("gh: Not Found (HTTP 404)"), self.proof)

        for stderr in ("gh: No commit found for the ref deadbeef (HTTP 404)",
                       "gh: HTTP 500 Internal Server Error",
                       "gh: 403 Forbidden",
                       "network error",
                       ""):
            with self.subTest(stderr=stderr):
                with self.assertRaises(gate.ReleaseMergeError):
                    verify(stderr)

    def test_matching_noncanonical_digests_cannot_authorize_a_merge(self):
        # Even if both sources agree, only the canonical GitHub digest is valid.
        for digest in ("d"*64, "sha256:sha256:" + "d"*64, "sha512:" + "d"*64, "sha256:" + "D"*64):
            with self.subTest(digest=digest), patch.dict(self.proof, digest=digest), \
                    patch.dict(self.artifact, digest=digest), self.assertRaisesRegex(gate.ReleaseMergeError, "digest"):
                gate.require_verified(self.repo, 7, COMMIT, self.title, runner=self.successful)

    def test_post_merge_manual_and_automatic_use_only_successful_main_run(self):
        def verify(run_id):
            return gate.verified_run(self.repo, 7, COMMIT, MERGE, self.title, "main", merged=True,
                                     run_id=run_id, runner=self.successful)
        with self.assertRaises(gate.ReleaseMergeError):
            verify(121)
        self.workflow.update(event="push", head_branch="main", head_sha=MERGE, status="completed",
                             actor={"login": "chyroc"}, triggering_actor={"login": "chyroc"}, conclusion="success")
        self.assertEqual(verify(0), verify(121))
        with self.assertRaises(gate.ReleaseMergeError):
            verify(120)
        for change in (dict(conclusion="failure"), dict(actor={"login": "other"}), dict(head_sha=self.target)):
            with patch.dict(self.workflow, change), self.assertRaises(gate.ReleaseMergeError):
                verify(0)

    def test_failed_missing_or_stale_verification_blocks_merge(self):
        for change in ("failed", "pending", "missing", "expired", "fork", "actor", "head"):
            def response(command, **kwargs):
                if command[:2] == ["gh", "api"] and "/pulls/" in command[2]:
                    data = self.pr()
                    if change == "fork":
                        data["head"]["repo"]["full_name"] = "fork/persona"
                    elif change == "actor":
                        data["user"]["login"] = "other"
                    elif change == "head":
                        data["head"]["sha"] = "c" * 40
                    return json.dumps(data)
                if "check-runs" in command[2]:
                    if change == "missing":
                        return json.dumps({"check_runs": []})
                    return json.dumps({"check_runs": [{"name": "All available release-PR checks passed", "head_sha": MERGE,
                                                       "status": "completed" if change == "failed" else "in_progress",
                                                       "conclusion": "failure" if change == "failed" else None}]})
                return json.dumps({"artifacts": [{"name": "release-pr-verified-7-" + MERGE, "expired": change == "expired"}]})
            with self.subTest(change=change), patch.object(gate.subprocess, "check_output", side_effect=response):
                with self.assertRaises(gate.ReleaseMergeError):
                    gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2")

    def test_paginated_check_runs_and_artifacts_are_parsed_across_pages(self):
        commands = []

        def paged(command, **kwargs):
            commands.append(command)
            page = self.successful(command)
            if "check-runs" in command[2]:
                return json.dumps({"check_runs": [{"name": "Other check"}]}) + page
            if "actions/artifacts" in command[2]:
                return json.dumps({"artifacts": [{"name": "other-artifact"}]}) + "\n" + page
            return page

        gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=paged)
        check_cmd = next(cmd for cmd in commands if "check-runs" in cmd[2])
        artifact_cmd = next(cmd for cmd in commands if "actions/artifacts" in cmd[2])
        self.assertIn("--paginate", check_cmd)
        self.assertIn("per_page=100", check_cmd[2])
        self.assertIn("--paginate", artifact_cmd)
        self.assertIn("per_page=100", artifact_cmd[2])
        self.assertIn("name=release-pr-verified-7-" + MERGE, artifact_cmd[2])

    def test_main_resolves_repository_when_env_missing(self):
        seen = []

        def runner(command, **kwargs):
            seen.append(command)
            if command[:3] == ["gh", "repo", "view"]:
                return "nwverse/persona\n"
            return self.successful(command, **kwargs)

        gate.main(["release_merge_gate.py", "7", COMMIT, "release: v0.9.2-beta.2"], env={}, runner=runner)
        self.assertEqual(seen[0][:3], ["gh", "repo", "view"])

    def test_main_uses_env_repository_skips_non_release_and_validates_inputs(self):
        seen = []

        def runner(command, **kwargs):
            seen.append(command)
            return self.successful(command, **kwargs)

        gate.main(["release_merge_gate.py", "7", COMMIT, "release: v0.9.2-beta.2"],
                  env={"GITHUB_REPOSITORY": "nwverse/persona"}, runner=runner)
        self.assertFalse(any(cmd[:3] == ["gh", "repo", "view"] for cmd in seen))

        seen.clear()
        gate.main(["release_merge_gate.py", "7", COMMIT, "fix: ordinary change"], env={}, runner=runner)
        self.assertEqual(seen, [])

        for bad_number in ("0", "-1", "7a", None, True):
            with self.subTest(bad_number=bad_number):
                seen.clear()
                with self.assertRaisesRegex(gate.ReleaseMergeError, "positive integer"):
                    gate.main(["release_merge_gate.py", bad_number, COMMIT, "release: v0.9.2-beta.2"], env={}, runner=runner)
                self.assertEqual(seen, [])

        with self.assertRaises(gate.ReleaseMergeError):
            gate.main(["release_merge_gate.py", "7"], env={}, runner=runner)

        with self.assertRaisesRegex(gate.ReleaseMergeError, "title is required"):
            gate.main(["release_merge_gate.py", "7", COMMIT, None], env={}, runner=runner)

    def test_resolve_repository_rejects_errors_and_invalid_names(self):
        for bad_repo in ("", "   ", "onlyone", "../evil", "owner/..", "./persona"):
            with self.subTest(bad_repo=bad_repo):
                with self.assertRaisesRegex(gate.ReleaseMergeError, "owner/name"):
                    gate.resolve_repository(env={}, runner=lambda cmd, **kw: bad_repo)

        for exc in (subprocess.CalledProcessError(1, "gh"), OSError("gh missing")):
            with self.subTest(exc=type(exc).__name__):
                def fail(cmd, **kw):
                    raise exc
                with self.assertRaisesRegex(gate.ReleaseMergeError, "could not determine"):
                    gate.resolve_repository(env={}, runner=fail)

    def test_unmergeable_or_stale_merge_state_blocks_merge(self):
        cases = (
            {"mergeable": None},
            {"mergeable": False},
            {"mergeable_state": "unknown"},
            {"mergeable_state": "dirty"},
            {"drop_mergeable": True},
        )
        for patch_fields in cases:
            def response(command, **kwargs):
                data = self.pr()
                if patch_fields.get("drop_mergeable"):
                    data.pop("mergeable", None)
                else:
                    data.update(patch_fields)
                return json.dumps(data)

            with self.subTest(patch_fields=patch_fields):
                with self.assertRaisesRegex(gate.ReleaseMergeError, "clean up-to-date merge result"):
                    gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=response)

    def test_paginated_failed_check_on_later_page_blocks_merge(self):
        def paged_failure(command, **kwargs):
            if command[:2] == ["gh", "api"] and "/pulls/" in command[2]:
                return json.dumps(self.pr())
            if "check-runs" in command[2]:
                return (
                    json.dumps({"check_runs": [{"name": "All available release-PR checks passed", "head_sha": MERGE,
                                                "status": "completed", "conclusion": "success"}]})
                    + json.dumps({"check_runs": [{"name": "All available release-PR checks passed", "head_sha": MERGE,
                                                  "status": "completed", "conclusion": "failure"}]})
                )
            return json.dumps({"artifacts": [{"name": "release-pr-verified-7-" + MERGE, "expired": False}]})

        with self.assertRaises(gate.ReleaseMergeError):
            gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=paged_failure)

    def test_deleted_head_repo_null_and_null_merge_commit_raise_release_merge_error(self):
        def null_repo(command, **kwargs):
            data = self.pr()
            data["head"]["repo"] = None
            return json.dumps(data)

        with self.assertRaisesRegex(gate.ReleaseMergeError, "protected repository"):
            gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=null_repo)

        def null_merge_commit(command, **kwargs):
            data = self.pr()
            data["merge_commit_sha"] = None
            return json.dumps(data)

        with self.assertRaisesRegex(gate.ReleaseMergeError, "no proposed merge result"):
            gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=null_merge_commit)

    def test_malformed_or_corrupt_check_runs_and_artifacts_fail_closed(self):
        valid_check = self.check()
        valid_artifact = {"name": "release-pr-verified-7-" + MERGE, "expired": False}

        for payload in (
            "",
            "   ",
            "[]",
            "{}",
            '{"check_runs": "bad"}',
            json.dumps({"check_runs": [valid_check, None]}),
            json.dumps({"check_runs": [valid_check]}) + json.dumps({"message": "error"}),
            json.dumps({"check_runs": [valid_check]}) + " garbage",
        ):
            def bad_checks(command, **kwargs):
                if command[:2] == ["gh", "api"] and "/pulls/" in command[2]:
                    return json.dumps(self.pr())
                if "check-runs" in command[2]:
                    return payload
                return json.dumps({"artifacts": [valid_artifact]})

            with self.subTest(endpoint="check-runs", payload=payload):
                with self.assertRaisesRegex(gate.ReleaseMergeError, "could not verify"):
                    gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=bad_checks)

        for payload in (
            "",
            "   ",
            "[]",
            "{}",
            '{"artifacts": "bad"}',
            json.dumps({"artifacts": [valid_artifact, None]}),
            json.dumps({"artifacts": [valid_artifact]}) + json.dumps({"message": "error"}),
            json.dumps({"artifacts": [valid_artifact]}) + " garbage",
        ):
            def bad_artifacts(command, **kwargs):
                if command[:2] == ["gh", "api"] and "/pulls/" in command[2]:
                    return json.dumps(self.pr())
                if "check-runs" in command[2]:
                    return json.dumps({"check_runs": [valid_check]})
                return payload

            with self.subTest(endpoint="artifacts", payload=payload):
                with self.assertRaisesRegex(gate.ReleaseMergeError, "could not verify"):
                    gate.require_verified("nwverse/persona", 7, COMMIT, "release: v0.9.2-beta.2", runner=bad_artifacts)


if __name__ == "__main__":
    unittest.main()
