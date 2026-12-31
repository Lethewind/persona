"""Tests for selecting the newest full green CI commit on main."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import select_green_commit as selector

SHA_PREV = "1" * 40
SHA_OLD_GREEN = "2" * 40
SHA_NEW_GREEN = "3" * 40
SHA_PARTIAL = "4" * 40
SHA_HEAD_BROKEN = "5" * 40


def make_run(run_id, sha, *, branch="main", status="completed", conclusion="success"):
    return {
        "id": run_id,
        "head_sha": sha,
        "head_branch": branch,
        "status": status,
        "conclusion": conclusion,
        "html_url": f"https://github.com/nwverse/persona/actions/runs/{run_id}",
    }


def make_full_green_jobs(*, omit_platform=None, skip_optional_ios=True, fail_job=None):
    jobs = [{"name": name, "status": "completed", "conclusion": "success"} for name in selector.REQUIRED_JOBS]
    if skip_optional_ios:
        jobs.append({
            "name": "iOS and Watch / iOS 18.6 compatibility (Xcode 26.3)",
            "status": "completed",
            "conclusion": "skipped",
        })
    if omit_platform:
        prefix = omit_platform + " / "
        jobs = [job for job in jobs if not job["name"].startswith(prefix)]
        jobs.append({"name": omit_platform, "status": "completed", "conclusion": "skipped"})
    if fail_job:
        for job in jobs:
            if job["name"] == fail_job:
                job["conclusion"] = "failure"
    return jobs


class SelectGreenCommitTests(unittest.TestCase):
    def test_picks_newest_full_green_commit_skipping_broken_and_partial_commits(self):
        candidates = [SHA_HEAD_BROKEN, SHA_PARTIAL, SHA_NEW_GREEN, SHA_OLD_GREEN]
        runs = [
            make_run(104, SHA_HEAD_BROKEN, conclusion="failure"),
            make_run(103, SHA_PARTIAL, conclusion="success"),
            make_run(102, SHA_NEW_GREEN, conclusion="success"),
            make_run(101, SHA_OLD_GREEN, conclusion="success"),
        ]
        jobs_by_id = {
            103: make_full_green_jobs(omit_platform="server"),
            102: make_full_green_jobs(skip_optional_ios=True),
            101: make_full_green_jobs(),
        }
        selected = selector.select_green_commit(candidates, runs, lambda run_id: jobs_by_id[run_id])
        self.assertEqual(selected["commit"], SHA_NEW_GREEN)
        self.assertEqual(selected["ci_run_id"], 102)
        self.assertEqual(selected["workflow"], "ci.yml")

    def test_rejects_partial_run_even_without_top_level_skipped_stub(self):
        jobs = [job for job in make_full_green_jobs() if not job["name"].startswith("desktop / ")]
        self.assertFalse(selector.is_full_green_run(make_run(200, SHA_NEW_GREEN), jobs))

    def test_rejects_the_routine_compile_only_run(self):
        # The routine dispatch (server_tests off): the server's compile checks pass, its test shards never run.
        jobs = [job for job in make_full_green_jobs() if not job["name"].startswith("server / ")]
        jobs += [
            {"name": "server / Server ${{ matrix.shard }}", "status": "completed", "conclusion": "skipped"},
            {"name": "server / Server build-compile (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-vet-1 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-vet-2 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-vet-3 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-vet-4 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-vet-5 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-vet-6 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows-vet-1 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows-vet-2 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows-vet-3 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows-vet-4 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows-vet-5 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-windows-vet-6 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-tags (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-1 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-2 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-3 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-4 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-5 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-6 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-7 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-8 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-9 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-10 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-1 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-2 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-3 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-4 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-5 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-6 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-7 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-8 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-9 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-modules-test-10 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-archguard (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-smoke (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-core-sample (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-schedule-sample (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server build-n1 (no tests)", "status": "completed", "conclusion": "success"},
            {"name": "server / Server core-other (no tests)", "status": "completed", "conclusion": "success"},
        ]
        self.assertFalse(selector.is_full_green_run(make_run(210, SHA_NEW_GREEN), jobs))

    def test_every_named_job_is_required(self):
        run = make_run(211, SHA_NEW_GREEN)
        self.assertTrue(selector.is_full_green_run(run, make_full_green_jobs()))
        for name in selector.REQUIRED_JOBS:
            with self.subTest(job=name):
                missing = [job for job in make_full_green_jobs() if job["name"] != name]
                self.assertFalse(selector.is_full_green_run(run, missing))
                self.assertFalse(selector.is_full_green_run(run, make_full_green_jobs(fail_job=name)))
                skipped = make_full_green_jobs()
                next(job for job in skipped if job["name"] == name)["conclusion"] = "skipped"
                self.assertFalse(selector.is_full_green_run(run, skipped))

    def test_rejects_failed_or_missing_guards_or_ci_required(self):
        run = make_run(201, SHA_NEW_GREEN)
        self.assertFalse(selector.is_full_green_run(run, make_full_green_jobs(fail_job="Manual repository guards")))
        self.assertFalse(selector.is_full_green_run(run, make_full_green_jobs(fail_job="CI required")))
        no_guards = [job for job in make_full_green_jobs() if job["name"] != "Manual repository guards"]
        self.assertFalse(selector.is_full_green_run(run, no_guards))

    def test_rejects_non_main_branch_or_incomplete_jobs(self):
        self.assertFalse(selector.is_full_green_run(
            make_run(202, SHA_NEW_GREEN, branch="feature/test"),
            make_full_green_jobs(),
        ))
        in_progress = make_full_green_jobs()
        in_progress[0]["status"] = "in_progress"
        self.assertFalse(selector.is_full_green_run(make_run(203, SHA_NEW_GREEN), in_progress))

    def test_returns_none_when_no_candidate_after_previous_is_green(self):
        candidates = [SHA_HEAD_BROKEN, SHA_PARTIAL]
        runs = [
            make_run(301, SHA_PREV, conclusion="success"),
            make_run(302, SHA_PARTIAL, conclusion="success"),
        ]
        jobs_by_id = {
            301: make_full_green_jobs(),
            302: make_full_green_jobs(omit_platform="android"),
        }
        self.assertIsNone(selector.select_green_commit(candidates, runs, lambda run_id: jobs_by_id[run_id]))

    def test_falls_back_to_earlier_run_for_same_commit_if_latest_was_partial(self):
        candidates = [SHA_NEW_GREEN]
        runs = [
            make_run(402, SHA_NEW_GREEN, conclusion="success"),
            make_run(401, SHA_NEW_GREEN, conclusion="success"),
        ]
        jobs_by_id = {
            402: make_full_green_jobs(omit_platform="web"),
            401: make_full_green_jobs(),
        }
        selected = selector.select_green_commit(candidates, runs, lambda run_id: jobs_by_id[run_id])
        self.assertEqual(selected["ci_run_id"], 401)

    def test_candidate_commits_walks_real_git_first_parent_range(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            env = {
                "GIT_AUTHOR_NAME": "Test",
                "GIT_AUTHOR_EMAIL": "test@example.com",
                "GIT_COMMITTER_NAME": "Test",
                "GIT_COMMITTER_EMAIL": "test@example.com",
            }
            subprocess.run(["git", "init", "-b", "main"], cwd=repo, check=True, capture_output=True)

            def commit(name):
                (repo / "f.txt").write_text(name + "\n")
                subprocess.run(["git", "add", "f.txt"], cwd=repo, check=True)
                subprocess.run(["git", "commit", "-m", name], cwd=repo, env=env, check=True, capture_output=True)
                return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()

            c1 = commit("c1")
            c2 = commit("c2")
            c3 = commit("c3")
            self.assertEqual(selector.candidate_commits(c3, c1, cwd=repo), [c3, c2])
            self.assertEqual(selector.candidate_commits(c3, c3, cwd=repo), [])
            with self.assertRaises(selector.GreenCommitError):
                selector.candidate_commits(c1, c3, cwd=repo)

    def test_candidate_commits_accepts_a_diverged_release_branch_pin(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            env = {
                "GIT_AUTHOR_NAME": "Test",
                "GIT_AUTHOR_EMAIL": "test@example.com",
                "GIT_COMMITTER_NAME": "Test",
                "GIT_COMMITTER_EMAIL": "test@example.com",
            }
            subprocess.run(["git", "init", "-b", "main"], cwd=repo, check=True, capture_output=True)

            def commit(name):
                (repo / "f.txt").write_text(name + "\n")
                subprocess.run(["git", "add", "f.txt"], cwd=repo, check=True)
                subprocess.run(["git", "commit", "-m", name], cwd=repo, env=env,
                                check=True, capture_output=True)
                return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()

            base = commit("base")
            subprocess.run(["git", "switch", "-c", "release/v1.0.0"], cwd=repo,
                           check=True, capture_output=True)
            previous = commit("release-only fix")
            subprocess.run(["git", "switch", "main"], cwd=repo, check=True, capture_output=True)
            main_one = commit("main one")
            head = commit("main two")

            self.assertEqual(selector.candidate_commits(head, previous, cwd=repo), [head, main_one])
            self.assertEqual(selector.candidate_commits(head, previous, max_commits=1, cwd=repo), [head])
            subjects = subprocess.check_output(
                ["git", "log", "--format=%s", "--no-merges", f"{previous}..{head}"],
                cwd=repo, text=True,
            ).splitlines()
            self.assertEqual(subjects, ["main two", "main one"])
            self.assertNotIn("release-only fix", subjects)
            self.assertNotIn("base", subjects)
            self.assertEqual(
                subprocess.check_output(["git", "merge-base", previous, head], cwd=repo, text=True).strip(),
                base,
            )

    def test_candidate_commits_rejects_unrelated_missing_and_malformed_previous_commits(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            env = {
                "GIT_AUTHOR_NAME": "Test",
                "GIT_AUTHOR_EMAIL": "test@example.com",
                "GIT_COMMITTER_NAME": "Test",
                "GIT_COMMITTER_EMAIL": "test@example.com",
            }
            subprocess.run(["git", "init", "-b", "main"], cwd=repo, check=True, capture_output=True)
            (repo / "f.txt").write_text("main\n")
            subprocess.run(["git", "add", "f.txt"], cwd=repo, check=True)
            subprocess.run(["git", "commit", "-m", "main"], cwd=repo, env=env,
                            check=True, capture_output=True)
            head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()

            subprocess.run(["git", "checkout", "--orphan", "unrelated"], cwd=repo,
                           check=True, capture_output=True)
            subprocess.run(["git", "rm", "-rf", "."], cwd=repo, check=True, capture_output=True)
            (repo / "other.txt").write_text("other\n")
            subprocess.run(["git", "add", "other.txt"], cwd=repo, check=True)
            subprocess.run(["git", "commit", "-m", "unrelated"], cwd=repo, env=env,
                            check=True, capture_output=True)
            unrelated = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()

            with self.assertRaisesRegex(selector.GreenCommitError, "no common git history"):
                selector.candidate_commits(head, unrelated, cwd=repo)
            with self.assertRaisesRegex(selector.GreenCommitError, "not present"):
                selector.candidate_commits(head, SHA_PREV, cwd=repo)
            with self.assertRaisesRegex(selector.GreenCommitError, "full 40-character"):
                selector.candidate_commits(head, SHA_PREV[:-1], cwd=repo)

    def test_cli_writes_json_when_found_and_removes_stale_file_when_none(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory) / "green.json"
            with patch.object(selector, "candidate_commits", return_value=[SHA_HEAD_BROKEN, SHA_NEW_GREEN]), \
                 patch.object(selector, "fetch_successful_runs", return_value=[make_run(500, SHA_NEW_GREEN)]), \
                 patch.object(selector, "fetch_run_jobs", return_value=make_full_green_jobs()):
                rc = selector.main([
                    "--repository", "nwverse/persona",
                    "--head", SHA_HEAD_BROKEN,
                    "--previous-commit", SHA_PREV,
                    "--out", str(out),
                ])
            self.assertEqual(rc, 0)
            payload = json.loads(out.read_text())
            self.assertEqual(payload["commit"], SHA_NEW_GREEN)
            self.assertEqual(payload["ci_run_id"], 500)

            with patch.object(selector, "candidate_commits", return_value=[SHA_HEAD_BROKEN]), \
                 patch.object(selector, "fetch_successful_runs", return_value=[]):
                rc = selector.main([
                    "--repository", "nwverse/persona",
                    "--head", SHA_HEAD_BROKEN,
                    "--previous-commit", SHA_PREV,
                    "--out", str(out),
                ])
            self.assertEqual(rc, 0)
            self.assertFalse(out.exists())

    def test_fetch_run_jobs_fails_closed_on_truncated_pagination_and_accepts_exact_page_boundary(self):
        page1 = [{"name": f"job-{i}", "status": "completed", "conclusion": "success"} for i in range(100)]

        # Truncated with explicit total_count > fetched jobs.
        with self.assertRaisesRegex(selector.GreenCommitError, "truncated"):
            selector.fetch_run_jobs(
                "nwverse/persona",
                901,
                max_pages=1,
                runner=lambda cmd, **kw: json.dumps({"total_count": 101, "jobs": page1}),
            )

        # Truncated when final page is full and total_count is absent.
        with self.assertRaisesRegex(selector.GreenCommitError, "truncated"):
            selector.fetch_run_jobs(
                "nwverse/persona",
                902,
                max_pages=1,
                runner=lambda cmd, **kw: json.dumps({"jobs": page1}),
            )

        # Truncated when a short page returns fewer items than total_count.
        with self.assertRaisesRegex(selector.GreenCommitError, "truncated"):
            selector.fetch_run_jobs(
                "nwverse/persona",
                903,
                max_pages=2,
                runner=lambda cmd, **kw: json.dumps({"total_count": 50, "jobs": page1[:10]}),
            )

        # Exact boundary (100 of 100) succeeds without requesting an extra page.
        calls = []
        def exact_runner(cmd, **kw):
            calls.append(cmd)
            return json.dumps({"total_count": 100, "jobs": page1})

        got = selector.fetch_run_jobs("nwverse/persona", 904, max_pages=1, runner=exact_runner)
        self.assertEqual(len(got), 100)
        self.assertEqual(len(calls), 1)

    def test_fetch_rejects_invalid_workflow_pages_run_id_and_malformed_payloads(self):
        for bad_workflow in ("", "../other.yml", "ci.yml?branch=evil", "dir/ci.yml", "ci.yml#frag"):
            with self.subTest(workflow=bad_workflow):
                with self.assertRaises(selector.GreenCommitError):
                    selector.fetch_successful_runs("nwverse/persona", workflow=bad_workflow, runner=lambda *a, **kw: "{}")

        with self.assertRaises(selector.GreenCommitError):
            selector.fetch_successful_runs("nwverse/persona", max_pages=0, runner=lambda *a, **kw: "{}")
        with self.assertRaises(selector.GreenCommitError):
            selector.fetch_run_jobs("nwverse/persona", 0, runner=lambda *a, **kw: "{}")
        with self.assertRaises(selector.GreenCommitError):
            selector.fetch_run_jobs("nwverse/persona", True, runner=lambda *a, **kw: "{}")
        with self.assertRaises(selector.GreenCommitError):
            selector.fetch_run_jobs("nwverse/persona", 500, max_pages=0, runner=lambda *a, **kw: "{}")

        for bad_raw in ("not json", "[]", json.dumps({"workflow_runs": "bad"})):
            with self.subTest(runs_raw=bad_raw):
                with self.assertRaises(selector.GreenCommitError):
                    selector.fetch_successful_runs("nwverse/persona", runner=lambda *a, **kw: bad_raw)

        for bad_raw in ("not json", "[]", json.dumps({"jobs": "bad"}), json.dumps({"jobs": [], "total_count": "5"})):
            with self.subTest(jobs_raw=bad_raw):
                with self.assertRaises(selector.GreenCommitError):
                    selector.fetch_run_jobs("nwverse/persona", 500, runner=lambda *a, **kw: bad_raw)

    def test_select_green_commit_skips_runs_with_missing_or_invalid_id(self):
        candidates = [SHA_NEW_GREEN, SHA_OLD_GREEN]
        runs = [
            {"head_sha": SHA_NEW_GREEN, "head_branch": "main", "status": "completed", "conclusion": "success"},
            make_run(None, SHA_NEW_GREEN),
            make_run("abc", SHA_NEW_GREEN),
            make_run(True, SHA_NEW_GREEN),
            make_run(0, SHA_NEW_GREEN),
            make_run(-5, SHA_NEW_GREEN),
            make_run(701, SHA_OLD_GREEN),
        ]
        selected = selector.select_green_commit(
            candidates,
            runs,
            lambda run_id: make_full_green_jobs() if run_id == 701 else [],
        )
        self.assertIsNotNone(selected)
        self.assertEqual(selected["commit"], SHA_OLD_GREEN)
        self.assertEqual(selected["ci_run_id"], 701)

    def test_cli_out_write_is_atomic_and_cleans_up_temp_file_on_replace_error(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory) / "green.json"
            original = json.dumps({"commit": SHA_OLD_GREEN, "ci_run_id": 100}) + "\n"
            out.write_text(original)
            with patch.object(selector, "candidate_commits", return_value=[SHA_NEW_GREEN]), \
                 patch.object(selector, "fetch_successful_runs", return_value=[make_run(600, SHA_NEW_GREEN)]), \
                 patch.object(selector, "fetch_run_jobs", return_value=make_full_green_jobs()), \
                 patch.object(selector.os, "replace", side_effect=OSError("disk full")):
                with self.assertRaisesRegex(OSError, "disk full"):
                    selector.main([
                        "--repository", "nwverse/persona",
                        "--head", SHA_NEW_GREEN,
                        "--out", str(out),
                    ])
            # Existing output remains intact and no sibling temporary file is leaked.
            self.assertEqual(out.read_text(), original)
            self.assertEqual([p.name for p in Path(directory).iterdir()], ["green.json"])


if __name__ == "__main__":
    unittest.main()
