#!/usr/bin/env python3
"""Select the newest first-parent main commit whose full CI workflow passed.

The release scheduler calls this script instead of blindly pinning current main
HEAD. Walking backward along main's first-parent history avoids releasing broken
commits while never regressing to or before the previously released commit.
"""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

SHA = re.compile(r"[0-9a-f]{40}\Z")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")
WORKFLOW = re.compile(r"[A-Za-z0-9_.-]+\Z")
WORKFLOW_FILE = "ci.yml"
# Every job a release candidate's CI run must have passed, by its exact name (#28097). A run that lacks one is not green,
# whatever else passed: the routine dispatch runs the server's compile checks only ("Server build-compile (no tests)",
# "Server build-vet-1 (no tests)".."6", "Server build-windows (no tests)", "Server build-windows-vet-1 (no tests)".."6",
# "Server build-tags (no tests)", "Server build-modules-1 (no tests)".."10", "Server build-modules-test-1 (no tests)".."10",
# "Server build-archguard (no tests)", "Server build-smoke (no tests)", "Server build-core-sample (no tests)",
# "Server build-schedule-sample (no tests)", "Server build-n1 (no tests)", "Server core-other (no tests)") and none of
# the server test shards below, so only a run dispatched with server_tests counts (ci-server-tests.yml dispatches one a day).
# Keep this in step with the workflows: a job renamed there leaves no run green until it is renamed here too, so the
# schedule then finds no commit rather than a wrong one. The iOS 18.6 and Vision Pro lanes are not here: a full run skips them.
REQUIRED_JOBS = (
    "Manual path selection",
    "Manual repository guards",
    "CI required",
    "server / Server node",
    "server / Server managers",
    "server / Server managers-large",
    "server / Server other",
    "server / Server core-node",
    "server / Server core-managers",
    "server / Server core-managers-large",
    "server / Server core-other",
    "server / Server build-compile (no tests)",
    "server / Server build-vet-1 (no tests)",
    "server / Server build-vet-2 (no tests)",
    "server / Server build-vet-3 (no tests)",
    "server / Server build-vet-4 (no tests)",
    "server / Server build-vet-5 (no tests)",
    "server / Server build-vet-6 (no tests)",
    "server / Server build-windows (no tests)",
    "server / Server build-windows-vet-1 (no tests)",
    "server / Server build-windows-vet-2 (no tests)",
    "server / Server build-windows-vet-3 (no tests)",
    "server / Server build-windows-vet-4 (no tests)",
    "server / Server build-windows-vet-5 (no tests)",
    "server / Server build-windows-vet-6 (no tests)",
    "server / Server build-tags (no tests)",
    "server / Server build-modules-1 (no tests)",
    "server / Server build-modules-2 (no tests)",
    "server / Server build-modules-3 (no tests)",
    "server / Server build-modules-4 (no tests)",
    "server / Server build-modules-5 (no tests)",
    "server / Server build-modules-6 (no tests)",
    "server / Server build-modules-7 (no tests)",
    "server / Server build-modules-8 (no tests)",
    "server / Server build-modules-9 (no tests)",
    "server / Server build-modules-10 (no tests)",
    "server / Server build-modules-test-1 (no tests)",
    "server / Server build-modules-test-2 (no tests)",
    "server / Server build-modules-test-3 (no tests)",
    "server / Server build-modules-test-4 (no tests)",
    "server / Server build-modules-test-5 (no tests)",
    "server / Server build-modules-test-6 (no tests)",
    "server / Server build-modules-test-7 (no tests)",
    "server / Server build-modules-test-8 (no tests)",
    "server / Server build-modules-test-9 (no tests)",
    "server / Server build-modules-test-10 (no tests)",
    "server / Server build-archguard (no tests)",
    "server / Server build-smoke (no tests)",
    "server / Server build-core-sample (no tests)",
    "server / Server build-schedule-sample (no tests)",
    "server / Server build-n1 (no tests)",
    "server / Server node (no tests)",
    "server / Server managers (no tests)",
    "server / Server other (no tests)",
    "server / Server core-node (no tests)",
    "server / Server core-other (no tests)",
    "web / Web typecheck and build",
    "web / Web lint, tests and build (1/20)",
    "web / Web lint, tests and build (2/20)",
    "web / Web lint, tests and build (3/20)",
    "web / Web lint, tests and build (4/20)",
    "web / Web lint, tests and build (5/20)",
    "web / Web lint, tests and build (6/20)",
    "web / Web lint, tests and build (7/20)",
    "web / Web lint, tests and build (8/20)",
    "web / Web lint, tests and build (9/20)",
    "web / Web lint, tests and build (10/20)",
    "web / Web lint, tests and build (11/20)",
    "web / Web lint, tests and build (12/20)",
    "web / Web lint, tests and build (13/20)",
    "web / Web lint, tests and build (14/20)",
    "web / Web lint, tests and build (15/20)",
    "web / Web lint, tests and build (16/20)",
    "web / Web lint, tests and build (17/20)",
    "web / Web lint, tests and build (18/20)",
    "web / Web lint, tests and build (19/20)",
    "web / Web lint, tests and build (20/20)",
    "android / Android lint-core-module",
    "android / Android lint-feature-heavy",
    "android / Android lint-feature-other",
    "android / Android lint-app",
    "android / Android lint-platform-spacepro",
    "android / Android build-apk",
    "android / Android build-guards",
    "android / Android test-feature-chat-shots",
    "android / Android test-feature-chat-core",
    "android / Android test-feature-settings",
    "android / Android test-feature-assistant",
    "android / Android test-feature-agents",
    "android / Android test-feature-other",
    "android / Android test-core-hub",
    "android / Android test-core-other",
    "android / Android test-modules",
    "android / Android test-app-debug",
    "android / Android test-app-release",
    "android / Android test-platform-spacepro",
    "android / Android core-alone-test",
    "android / Android core-alone-lint",
    "android / Android hub-edition-core-only",
    "android / Android hub-edition-full",
    "android / Android exact-source result",
    "iOS and Watch / iOS, Watch and HTML tests (Xcode 26.0)",
    "iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)",
    "iOS and Watch / Core-only iOS build (Xcode 26.0)",
    "core / Shared Rust core",
    "runtimes / Runtime integrations and TypeScript SDK (antigravity-1)",
    "runtimes / Runtime integrations and TypeScript SDK (antigravity-2)",
    "runtimes / Runtime integrations and TypeScript SDK (antigravity-3)",
    "runtimes / Runtime integrations and TypeScript SDK (opencode-1)",
    "runtimes / Runtime integrations and TypeScript SDK (opencode-2)",
    "runtimes / Runtime integrations and TypeScript SDK (sdk-and-integrations)",
    "desktop / Linux tests",
    "desktop / macOS universal package",
    "desktop / Windows package and smoke test",
    "desktop / Update from a local feed (Linux)",
    "desktop / Update from a local feed (macOS)",
    "desktop / Update from a local feed (Windows)",
    "scripts / Scripts and guards shard 0",
    "scripts / Scripts and guards shard 1",
    "scripts / Scripts and guards shard 2",
    "scripts / Scripts and guards shard 3",
    "scripts / Scripts and guards shard 4",
    "scripts / Scripts and guards shard 5",
    "scripts / Scripts and guards shard 6",
    "scripts / Scripts and guards shard 7",
)
ALLOWED_CONCLUSIONS = frozenset(("success", "skipped", "neutral"))


class GreenCommitError(ValueError):
    """A validation or GitHub/git query error while selecting a green commit."""


def _validate_sha(value, label):
    if not isinstance(value, str) or not SHA.fullmatch(value):
        raise GreenCommitError(f"{label} must be a full 40-character commit SHA")


def candidate_commits(head, previous_commit="", max_commits=200, cwd=None, runner=subprocess.check_output):
    """Return first-parent main commits up to head that previous_commit does not contain.

    A stable release can be pinned to a release-branch commit that diverged
    from main. Such a previous commit need not be an ancestor of head, but it
    must share main's history. The previous..head range still excludes every
    main commit reachable from that release pin, so accepting the divergence
    neither moves the selection boundary back to the merge-base nor reintroduces
    already contained commits.
    """
    _validate_sha(head, "head")
    if max_commits < 1:
        raise GreenCommitError("max_commits must be positive")
    if previous_commit:
        _validate_sha(previous_commit, "previous_commit")
        if previous_commit == head:
            return []
        try:
            runner(["git", "merge-base", "--is-ancestor", previous_commit, head],
                   cwd=cwd, text=True, timeout=60)
        except subprocess.CalledProcessError as exc:
            if exc.returncode == 1:
                try:
                    merge_base = runner(["git", "merge-base", previous_commit, head],
                                        cwd=cwd, text=True, timeout=60).strip()
                except subprocess.CalledProcessError as merge_exc:
                    if merge_exc.returncode == 1:
                        raise GreenCommitError("previous_commit and head have no common git history") from merge_exc
                    raise GreenCommitError("previous_commit or head is not present in the local git repository") from merge_exc
                _validate_sha(merge_base, "merge-base")
                if merge_base == head:
                    raise GreenCommitError("previous_commit is not an ancestor of head") from exc
            else:
                raise GreenCommitError("previous_commit or head is not present in the local git repository") from exc
        rev_range = f"{previous_commit}..{head}"
    else:
        rev_range = head
    output = runner(
        ["git", "rev-list", "--first-parent", f"--max-count={max_commits}", rev_range],
        cwd=cwd,
        text=True,
        timeout=60,
    )
    commits = [line.strip() for line in output.splitlines() if line.strip()]
    for commit in commits:
        _validate_sha(commit, "candidate commit")
    return commits


def is_full_green_run(run, jobs):
    """Return True only when run is a completed, successful full-platform CI run on main."""
    if not isinstance(run, dict) or not isinstance(jobs, list) or not jobs:
        return False
    if run.get("head_branch") != "main":
        return False
    if run.get("status") != "completed" or run.get("conclusion") != "success":
        return False
    if not SHA.fullmatch(str(run.get("head_sha") or "")):
        return False

    by_name = {}
    for job in jobs:
        if not isinstance(job, dict):
            return False
        name = job.get("name")
        status = job.get("status")
        conclusion = job.get("conclusion")
        if not isinstance(name, str) or not name:
            return False
        if status != "completed" or conclusion not in ALLOWED_CONCLUSIONS:
            return False
        by_name.setdefault(name, []).append(conclusion)

    for required in REQUIRED_JOBS:
        if "success" not in by_name.get(required, ()):
            return False

    return True


def _positive_int(value, label):
    if isinstance(value, bool) or not isinstance(value, int) or value < 1:
        raise GreenCommitError(f"{label} must be a positive integer")
    return value


def _validate_workflow(workflow):
    if not isinstance(workflow, str) or not WORKFLOW.fullmatch(workflow) or ".." in workflow:
        raise GreenCommitError("workflow must be a simple workflow file name or ID")


def _parse_json_object(raw, label):
    try:
        payload = json.loads(raw)
    except (TypeError, ValueError) as exc:
        raise GreenCommitError(f"{label} returned invalid JSON") from exc
    if not isinstance(payload, dict):
        raise GreenCommitError(f"{label} returned a non-object JSON payload")
    return payload


def _write_json_atomic(path, payload):
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp_path = None
    try:
        with tempfile.NamedTemporaryFile(
            mode="w",
            encoding="utf-8",
            dir=path.parent,
            prefix=f".{path.name}.",
            suffix=".tmp",
            delete=False,
        ) as handle:
            tmp_path = Path(handle.name)
            handle.write(json.dumps(payload, indent=2) + "\n")
            handle.flush()
        os.replace(tmp_path, path)
        tmp_path = None
    finally:
        if tmp_path is not None:
            try:
                tmp_path.unlink()
            except OSError:
                pass


def fetch_successful_runs(repository, workflow=WORKFLOW_FILE, max_pages=3, runner=subprocess.check_output):
    """Fetch recent successful workflow runs on main for the given workflow file."""
    if not REPOSITORY.fullmatch(repository):
        raise GreenCommitError("repository must be owner/name")
    _validate_workflow(workflow)
    max_pages = _positive_int(max_pages, "max_pages")
    runs = []
    for page in range(1, max_pages + 1):
        endpoint = (
            f"repos/{repository}/actions/workflows/{workflow}/runs"
            f"?branch=main&status=success&per_page=100&page={page}"
        )
        raw = runner(["gh", "api", endpoint], text=True, timeout=120)
        payload = _parse_json_object(raw, f"workflow {workflow} runs")
        page_runs = payload.get("workflow_runs")
        if page_runs is None:
            page_runs = []
        if not isinstance(page_runs, list):
            raise GreenCommitError(f"workflow {workflow} runs payload must contain a list")
        runs.extend(page_runs)
        if len(page_runs) < 100:
            break
    return runs


def fetch_run_jobs(repository, run_id, max_pages=5, runner=subprocess.check_output):
    """Fetch all jobs for a workflow run, failing closed if the job list is truncated."""
    if not REPOSITORY.fullmatch(repository):
        raise GreenCommitError("repository must be owner/name")
    run_id = _positive_int(run_id, "run_id")
    max_pages = _positive_int(max_pages, "max_pages")
    jobs = []
    expected_total = None
    last_page_full = False
    for page in range(1, max_pages + 1):
        endpoint = f"repos/{repository}/actions/runs/{run_id}/jobs?per_page=100&page={page}"
        raw = runner(["gh", "api", endpoint], text=True, timeout=120)
        payload = _parse_json_object(raw, f"workflow run {run_id} jobs")
        page_jobs = payload.get("jobs")
        if page_jobs is None:
            page_jobs = []
        if not isinstance(page_jobs, list):
            raise GreenCommitError(f"workflow run {run_id} jobs payload must contain a list")
        raw_total = payload.get("total_count")
        if raw_total is not None:
            if isinstance(raw_total, bool) or not isinstance(raw_total, int) or raw_total < 0:
                raise GreenCommitError(f"workflow run {run_id} jobs total_count must be a non-negative integer")
            expected_total = raw_total
        jobs.extend(page_jobs)
        last_page_full = len(page_jobs) >= 100
        if expected_total is not None and len(jobs) >= expected_total:
            break
        if not last_page_full:
            break
    if (expected_total is not None and len(jobs) < expected_total) or (expected_total is None and last_page_full):
        raise GreenCommitError(f"workflow run {run_id} job list was truncated after {max_pages} page(s)")
    return jobs


def select_green_commit(candidates, runs, jobs_for_run, workflow=WORKFLOW_FILE):
    """Return metadata for the newest candidate commit with a full green CI run, or None."""
    runs_by_sha = {}
    for run in runs:
        if not isinstance(run, dict):
            continue
        sha = run.get("head_sha")
        raw_id = run.get("id")
        if (
            not isinstance(raw_id, bool)
            and isinstance(raw_id, int)
            and raw_id > 0
            and run.get("head_branch") == "main"
            and run.get("status") == "completed"
            and run.get("conclusion") == "success"
            and isinstance(sha, str)
            and SHA.fullmatch(sha)
        ):
            runs_by_sha.setdefault(sha, []).append(run)
    for sha_runs in runs_by_sha.values():
        sha_runs.sort(key=lambda item: item["id"], reverse=True)

    for commit in candidates:
        for run in runs_by_sha.get(commit, ()):
            run_id = run["id"]
            jobs = jobs_for_run(run_id)
            if is_full_green_run(run, jobs):
                result = {
                    "commit": commit,
                    "ci_run_id": run_id,
                    "workflow": workflow,
                }
                if isinstance(run.get("html_url"), str) and run["html_url"]:
                    result["html_url"] = run["html_url"]
                return result
    return None


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--head", required=True)
    parser.add_argument("--previous-commit", default="")
    parser.add_argument("--workflow", default=WORKFLOW_FILE)
    parser.add_argument("--max-commits", type=int, default=200)
    parser.add_argument("--max-pages", type=int, default=3)
    parser.add_argument("--out", type=Path, default=None)
    args = parser.parse_args(argv)

    if not REPOSITORY.fullmatch(args.repository):
        raise GreenCommitError("repository must be owner/name")
    _validate_workflow(args.workflow)
    _positive_int(args.max_pages, "max_pages")

    candidates = candidate_commits(args.head, args.previous_commit, max_commits=args.max_commits)
    if not candidates:
        if args.out is not None and args.out.exists():
            args.out.unlink()
        print("No newer commits between previous release and main head.", file=sys.stderr)
        return 0

    runs = fetch_successful_runs(args.repository, workflow=args.workflow, max_pages=args.max_pages)
    selected = select_green_commit(
        candidates,
        runs,
        lambda run_id: fetch_run_jobs(args.repository, run_id),
        workflow=args.workflow,
    )
    if selected is None:
        if args.out is not None and args.out.exists():
            args.out.unlink()
        print(
            f"No newer full green {args.workflow} commit found in {len(candidates)} candidate(s).",
            file=sys.stderr,
        )
        return 0

    if args.out is not None:
        _write_json_atomic(args.out, selected)
    print(selected["commit"])
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (GreenCommitError, OSError, ValueError, subprocess.SubprocessError) as error:
        print("Green CI commit selection failed: " + str(error), file=sys.stderr)
        sys.exit(1)
