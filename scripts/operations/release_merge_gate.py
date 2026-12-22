#!/usr/bin/env python3
"""Verify the proposed merge for both merge paths and the actual main build before publication."""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import urlencode

import release_merge_check as checks
import release_pr

SHA = re.compile(r"[0-9a-f]{40}\Z")
PR_NUMBER = re.compile(r"[1-9][0-9]*\Z")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")


class ReleaseMergeError(ValueError):
    pass


def _validate_repository(repository):
    if not isinstance(repository, str) or not REPOSITORY.fullmatch(repository):
        raise ReleaseMergeError("release repository must be owner/name")
    owner, name = repository.split("/", 1)
    if owner in (".", "..") or name in (".", ".."):
        raise ReleaseMergeError("release repository must be owner/name")


def _validate_pr_number(number):
    if isinstance(number, bool) or not PR_NUMBER.fullmatch(str(number)):
        raise ReleaseMergeError("release PR number must be a positive integer")


def _load_json_pages(raw):
    """Parse one or more JSON objects emitted by `gh api --paginate`."""
    if not isinstance(raw, str):
        raise TypeError("expected JSON text")
    decoder = json.JSONDecoder()
    index = 0
    length = len(raw)
    pages = []
    while index < length:
        while index < length and raw[index].isspace():
            index += 1
        if index >= length:
            break
        page, index = decoder.raw_decode(raw, index)
        if not isinstance(page, dict):
            raise TypeError("expected JSON object page")
        pages.append(page)
    if not pages:
        raise json.JSONDecodeError("empty JSON response", raw, 0)
    return pages


def resolve_repository(env=None, runner=None):
    effective_env = os.environ if env is None else env
    repository = (effective_env.get("GITHUB_REPOSITORY") or "").strip()
    if repository:
        _validate_repository(repository)
        return repository
    call = runner or subprocess.check_output
    kwargs = {"text": True}
    if env is not None and runner is None:
        kwargs["env"] = env
    try:
        repository = call(
            ["gh", "repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"],
            **kwargs,
        ).strip()
    except (subprocess.SubprocessError, OSError) as error:
        raise ReleaseMergeError("could not determine release repository") from error
    _validate_repository(repository)
    return repository


def verified_run(repository, number, head, merge, title, branch, *, merged=False, run_id=0, runner=None):
    """The same check owns the receipt before merge and after a fresh main build."""
    runner = runner or subprocess.check_output
    capture_stderr = runner is subprocess.check_output

    def api(endpoint, *options):
        kwargs = {"text": True}
        # The real CLI reports some GitHub API errors only on stderr.
        if capture_stderr:
            kwargs["stderr"] = subprocess.PIPE
        return runner(["gh", "api", f"repos/{repository}/{endpoint}", *options], **kwargs)

    def read_descriptor(path):
        try:
            response = api(f"contents/{path.as_posix()}?ref={merge}")
        except subprocess.CalledProcessError as exc:
            # A missing descriptor is a benign 404. A missing ref also returns
            # 404 but with a different message, and every other error stays closed.
            output = (exc.output or "").strip()
            if output:
                try:
                    error = json.loads(output)
                except json.JSONDecodeError:
                    error = None
                if isinstance(error, dict) and str(error.get("status")) == "404" \
                        and error.get("message") == "Not Found":
                    return None
            elif "Not Found (HTTP 404)" in (exc.stderr or ""):
                return None
            raise
        return base64.b64decode(json.loads(response)["content"])

    def items(endpoint, key):
        for page in _load_json_pages(api(endpoint, "--paginate")):
            values = page[key]
            if not isinstance(values, list) or not all(isinstance(item, dict) for item in values):
                raise TypeError("invalid " + key)
            yield from values

    matches = [check for check in items(f"commits/{merge}/check-runs?per_page=100", "check_runs")
               if check.get("name") == checks.CHECK_NAME and check.get("head_sha") == merge
               and check.get("external_id") == checks.external_id(number, merge)]
    if len(matches) != 1:
        raise ReleaseMergeError("expected a unique verification check for this merge")
    check = matches[0]
    if (check["app"]["slug"] != "github-actions"
            or check["status"] != "completed" or check["conclusion"] != "success"):
        raise ReleaseMergeError("the exact release verification check did not pass")
    proof = json.loads(check["output"]["summary"])
    name = f"release-pr-verified-{number}-{merge}"
    query = urlencode({"name": name, "per_page": 100})
    artifacts = [item for item in items("actions/artifacts?" + query, "artifacts")
                 if item["name"] == name and item["expired"] is False and item["id"] == proof["artifact_id"]]
    if len(artifacts) != 1:
        raise ReleaseMergeError("the exact verified release plan artifact is missing or expired")
    artifact = artifacts[0]
    source = proof["run_id"]
    if (type(source) is not int or source <= 0 or (run_id and run_id != source)
            or artifact["workflow_run"]["id"] != source or artifact["digest"] != proof["digest"]
            or not re.fullmatch("sha256:[a-f0-9]{64}", proof["digest"])):
        raise ReleaseMergeError("wrong release run or artifact digest")
    run = json.loads(api(f"actions/runs/{source}"))
    expected = ("push", "main", merge) if merged else ("pull_request", branch, head)
    finished = run["status"] == "completed" and run["conclusion"] == "success"
    if (run["id"] != source or run["path"] != ".github/workflows/release-pr.yml"
            or run["repository"]["full_name"] != repository or run["head_repository"]["full_name"] != repository
            or (run["event"], run["head_branch"], run["head_sha"]) != expected
            or (merged and (run["actor"]["login"] != "chyroc" or run["triggering_actor"]["login"] != "chyroc"))
            or not (finished or (not merged and run["status"] == "in_progress"))):
        raise ReleaseMergeError("untrusted release workflow run")
    beta = "-beta." in title
    version = release_pr.release_title(title, beta)
    channel = "beta" if beta else "release"
    descriptor = release_pr.release_descriptor(version, channel, merge, read=read_descriptor)
    target = descriptor["commit"]
    if (proof["repository"] != repository or proof["pr"] != int(number)
            or (proof["source_commit"], proof["merge_commit"], proof["commit"]) != (head, merge, target)
            or (proof["version"], proof["channel"], proof["bridge"]) != (version, channel, descriptor["bridge"])
            or type(proof["build"]) is not int or not re.fullmatch("[0-9]{12}", str(proof["build"]))
            or not re.fullmatch("[a-f0-9]{64}", proof["plan_sha256"])):
        raise ReleaseMergeError("release receipt differs from PR identity")
    raw = base64.b64decode(json.loads(api(f"contents/{release_pr.POLICY_PATH}?ref={target}"))["content"])
    if proof["policy_sha256"] != hashlib.sha256(raw).hexdigest():
        raise ReleaseMergeError("release policy differs from the pinned commit")
    return proof


def authorize_publication(repository, pr, run_id):
    """Resolve the run from the check at the actual main merge, including manual retries."""
    merge = pr["mergeCommit"]["oid"]
    release_pr.validate_identity(repository, merge)
    channel = "beta" if "-beta." in pr["title"] else "release"
    version = release_pr.verify_merged_pr(pr, repository, channel, merge, os.environ["GITHUB_ACTOR"])
    proof = verified_run(repository, pr["number"], pr["headRefOid"], merge, pr["title"], "main",
                         merged=True, run_id=run_id)
    return {"version": version, "channel": channel, "merge_commit": merge, "commit": proof["commit"],
            "run_id": proof["run_id"], "plan_sha256": proof["plan_sha256"]}


def require_verified(repository, number, head, title, runner=None, expected_merge="", run_id=0):
    runner = runner or subprocess.check_output
    if not isinstance(title, str):
        raise ReleaseMergeError("release PR title is required")
    if not isinstance(head, str) or not SHA.fullmatch(head):
        raise ReleaseMergeError("release PR head is not a full commit")
    if not title.startswith("release:"):
        return
    _validate_pr_number(number)
    _validate_repository(repository)
    try:
        data = json.loads(runner(["gh", "api", f"repos/{repository}/pulls/{number}"], text=True))
        if not isinstance(data, dict):
            raise TypeError("pull request payload must be a JSON object")
        if data.get("state") != "open" or data.get("draft") is not False:
            raise ReleaseMergeError("release PR is not open and non-draft")
        base = data.get("base") or {}
        head_info = data.get("head") or {}
        if base.get("ref") != "main" or head_info.get("sha") != head:
            raise ReleaseMergeError("release PR source moved or is not main")
        if (head_info.get("repo") or {}).get("full_name") != repository:
            raise ReleaseMergeError("release PR must be in the protected repository")
        if (data.get("user") or {}).get("login") != "chyroc":
            raise ReleaseMergeError("release PR author is not the administrator")
        if data.get("mergeable") is not True or data.get("mergeable_state") in ("dirty", "unknown"):
            raise ReleaseMergeError("release PR has no clean up-to-date merge result yet; wait for GitHub or resolve conflicts first")
        merge_commit = data.get("merge_commit_sha")
        if not isinstance(merge_commit, str) or not SHA.fullmatch(merge_commit):
            raise ReleaseMergeError("release PR has no proposed merge result yet; resolve conflicts first")
        if data["title"] != title or (expected_merge and merge_commit != expected_merge):
            raise ReleaseMergeError("release PR title or proposed merge result changed")
        return verified_run(repository, number, head, merge_commit, title, head_info["ref"],
                            runner=runner, run_id=run_id)
    except ReleaseMergeError:
        raise
    except (KeyError, TypeError, AttributeError, ValueError, subprocess.SubprocessError, OSError) as error:
        raise ReleaseMergeError("could not verify the release PR's exact merge result") from error


def main(argv=None, env=None, runner=None):
    argv = sys.argv if argv is None else argv
    if argv[1:2] == ["authorize"]:
        parser = argparse.ArgumentParser(description=__doc__)
        parser.add_argument("--pr-json", type=Path, required=True)
        parser.add_argument("--repository", required=True)
        parser.add_argument("--run-id", type=int, required=True)
        args = parser.parse_args(argv[2:])
        data = authorize_publication(args.repository, json.loads(args.pr_json.read_text(encoding="utf-8")), args.run_id)
        for key, value in data.items():
            print(f"{key}={value}")
        return
    if len(argv) < 4:
        raise ReleaseMergeError("usage: release_merge_gate.py <pr> <head> <title>")
    number, head, title = argv[1], argv[2], argv[3]
    if not isinstance(title, str):
        raise ReleaseMergeError("release PR title is required")
    if not isinstance(head, str) or not SHA.fullmatch(head):
        raise ReleaseMergeError("release PR head is not a full commit")
    if not title.startswith("release:"):
        return
    _validate_pr_number(number)
    repository = resolve_repository(env=env, runner=runner)
    require_verified(repository, number, head, title, runner=runner,
                     expected_merge=argv[4] if len(argv) > 4 else "", run_id=int(argv[5]) if len(argv) > 5 else 0)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
        print("release merge gate: " + str(error), file=sys.stderr)
        sys.exit(1)
