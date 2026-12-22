#!/usr/bin/env python3
"""Coordinate an explicit release PR and its immutable GitHub Actions publication.

The pull request verifies a proposed merge commit without release credentials. A
merged release PR is the only new publication input: the protected workflow
resolves its version and exact merge result, creates the immutable tag once, and
publishes verified artifacts to that tag. Ordinary PR merges do nothing here.
"""
from __future__ import annotations

import argparse
import base64
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
from urllib.parse import urlencode

SHA = re.compile(r"[0-9a-f]{40}\Z")
STABLE = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\Z")
BETA = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-beta\.([1-9][0-9]*)\Z")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")
RELEASE_TITLE = re.compile(r"^release(?:\([^)]*\))?:\s+")
TITLE_VERSION = re.compile(r"^release(?:\([^)]*\))?:\s+v?(\d+\.\d+\.\d+(?:-beta\.\d+)?)\s*$", re.I)
DARWIN_CLI_ARCHIVES = frozenset(
    f"{program}-darwin-{arch}.gz"
    for program in ("personad", "persona-node", "persona-link", "persona-hub", "persona-manager")
    for arch in ("amd64", "arm64")
)
DARWIN_REBIND_ALLOWED = DARWIN_CLI_ARCHIVES | frozenset({"SHA256SUMS", "latest.json"})


class ReleaseError(ValueError):
    """A safe-to-report release identity or authorization failure."""


def validate_identity(repository, commit):
    if not REPOSITORY.fullmatch(repository) or not SHA.fullmatch(commit):
        raise ReleaseError("a public owner/repository and full merge commit are required")


def _reserved_tag(value):
    if not isinstance(value, str):
        return ""
    cleaned = re.sub(r"-r[1-9][0-9]*\Z", "", value.strip())
    if not cleaned:
        return ""
    return cleaned if cleaned.startswith("v") else "v" + cleaned


def release_title(title, beta):
    if not isinstance(title, str) or not RELEASE_TITLE.match(title):
        raise ReleaseError("release PR title must start with release:")
    match = TITLE_VERSION.fullmatch(title.strip())
    if not match:
        raise ReleaseError("release PR title must name exactly vX.Y.Z or vX.Y.Z-beta.N")
    version = match[1]
    tag = "v" + version
    is_beta = bool(BETA.fullmatch(tag))
    is_stable = bool(STABLE.fullmatch(tag))
    if not (is_beta or is_stable):
        raise ReleaseError("release PR title must name exactly vX.Y.Z or vX.Y.Z-beta.N")
    if is_beta != beta:
        raise ReleaseError("release PR version and selected channel differ")
    return version


def verify_pr(pr, repository, beta, merged=False, commit=None):
    if not isinstance(pr, dict):
        raise ReleaseError("release PR metadata is missing")
    if pr.get("state") != ("MERGED" if merged else "OPEN") or pr.get("isDraft") is not False:
        raise ReleaseError("release PR must be open and non-draft" if not merged else "release PR must be merged and non-draft")
    head_oid = pr.get("headRefOid")
    if pr.get("baseRefName") != "main" or not isinstance(head_oid, str) or not SHA.fullmatch(head_oid):
        raise ReleaseError("release PR must target main")
    head_repo = pr.get("headRepository") or {}
    if head_repo.get("nameWithOwner") != repository:
        raise ReleaseError("a release PR must originate in the protected repository, not a fork")
    if (pr.get("author") or {}).get("login") != "chyroc":
        raise ReleaseError("only the administrator's release PR can publish")
    if merged and (pr.get("mergeCommit") or {}).get("oid") != commit:
        raise ReleaseError("main's merge result does not belong to this release PR")
    return release_title(pr.get("title", ""), beta)


def tags(repository, runner=subprocess.check_output):
    output = runner(["git", "ls-remote", "--tags", "https://github.com/" + repository + ".git", "refs/tags/v*"],
                    text=True, timeout=120)
    result = {}
    for line in output.splitlines():
        object_id, ref = line.split("\t", 1)
        if ref.startswith("refs/tags/") and SHA.fullmatch(object_id):
            result[ref.removeprefix("refs/tags/")] = object_id
    return result


def stable_parts(tag):
    match = STABLE.fullmatch(tag)
    if not match:
        raise ReleaseError("expected a stable semantic version")
    return tuple(map(int, match.groups()))


def next_version(repository, beta, requested="", runner=subprocess.check_output, stable_tag="", reserved=()):
    known = tags(repository, runner)
    if not beta:
        # A stable release is a deliberate PR decision: feature commits bump minor, fix-only commits bump patch.
        # Never silently reuse the current stable tag or guess that an unchanged tree needs another release.
        if not STABLE.fullmatch("v" + requested):
            raise ReleaseError("a stable release PR must request an explicit vX.Y.Z version")
        reserved_stable = {tag for value in reserved if STABLE.fullmatch(tag := _reserved_tag(value))}
        if "v" + requested in known or "v" + requested in reserved_stable:
            raise ReleaseError("version already exists; choose a new immutable release PR version")
        return requested
    stable = []
    if stable_tag:
        base = stable_parts(stable_tag)
    else:
        for tag in known:
            match = STABLE.fullmatch(tag)
            if match:
                stable.append(tuple(map(int, match.groups())))
        if not stable:
            raise ReleaseError("no existing stable release version was found")
        base = max(stable)
    if beta:
        # An orphaned release-PR branch also reserves its version. Its previous failed source must never be
        # overwritten with a different main commit, even while no immutable tag exists for it yet.
        reserved_beta = {tag for value in reserved if BETA.fullmatch(tag := _reserved_tag(value))}
        used = {int(match.group(4)) for tag in (*known, *reserved_beta) if (match := BETA.fullmatch(tag))}
        number = max(used, default=0) + 1
        # An orphan may be newer than the latest tag, so its next number may already be reserved too.
        while number in used:
            number += 1
        version = "%d.%d.%d-beta.%d" % (*base, number)
    else:
        raise ReleaseError("version already exists; choose a new immutable release PR version")
    return version


def feature_subject(subject):
    if re.match(r"(?:feat|feature)(?:\([^)]*\))?!?\s*:", subject, re.IGNORECASE):
        return True
    # Some client features use an imperative subject without Conventional Commits. Only recognize an
    # explicit addition, not every imperative verb: "Fix", "Test" and "Document" remain patch changes.
    if re.match(r"add(?:s|ed)?\s+\S", subject, re.IGNORECASE):
        return True
    client = re.match(r"(?:android|ios|iphone|ipad|watch|watchos|web|desktop)(?:\([^)]*\))?:\s+(.+)", subject, re.IGNORECASE)
    if not client:
        return False
    # Platform-qualified features also use imperative nouns: "saved prompts" or "location sharing".
    action = client.group(1).split(None, 1)[0].lower().rstrip("s")
    return action in {"add", "support", "enable", "introduce", "implement", "save", "saved"}


def stable_version(stable_tag, subjects):
    major, minor, patch = stable_parts(stable_tag)
    if any(feature_subject(subject) for subject in subjects):
        return "%d.%d.0" % (major, minor + 1)
    return "%d.%d.%d" % (major, minor, patch + 1)


def scheduled_bridge(policy):
    """Mirror ValidateReleaseTransition's conditions for an ordinary release."""
    if policy["min_client_protocol"] > 0 or policy["min_app_build"] > 0:
        return "required"
    for track in (policy["hub"], policy["manager"]):
        if track["read"][0] > 1 or track["write"][0] > 1 or track["from"] > 0:
            return "required"
    return "none"


def required_bridge_core(candidate_tag, subjects, recommended_bridge):
    """Return a release core strictly newer than the required-bridge anchor.

    ValidateReleaseTransition requires the release (and the beta that precedes
    it) to sort after the pinned anchor; a prerelease of the anchor's own core
    sorts below that stable. The GitHub Latest pointer can lag an already
    published anchor, so one bump from the latest stable may still land at or
    below the anchor. Keep a candidate that already clears it; otherwise bump
    from the authoritative anchor instead of the stale pointer.
    """
    anchor = stable_parts("v" + recommended_bridge.removeprefix("v"))
    candidate = stable_parts(candidate_tag)
    if candidate > anchor:
        return "%d.%d.%d" % candidate
    return stable_version("v%d.%d.%d" % anchor, subjects)


def schedule_version(repository, channel, stable_tag, commit, previous_commit, subjects, reserved=(),
                     *, bridge="none", recommended_bridge=""):
    if not isinstance(commit, str) or not SHA.fullmatch(commit):
        raise ReleaseError("the scheduler requires a full main commit")
    if channel == "beta":
        if previous_commit == commit:
            return None
        if bridge == "required":
            # The beta shares the upcoming stable core, which must clear the anchor.
            stable_tag = "v" + required_bridge_core(stable_tag, subjects, recommended_bridge)
        return next_version(repository, True, stable_tag=stable_tag, reserved=reserved)
    if channel != "release":
        raise ReleaseError("schedule channel must be release or beta")
    if previous_commit == commit:
        return None
    core = stable_version(stable_tag, subjects)
    if bridge == "required":
        core = required_bridge_core("v" + core, subjects, recommended_bridge)
    return next_version(repository, False, core, reserved=reserved)


def next_build(current_build):
    if type(current_build) is not int or not 0 <= current_build < 999999999999:
        raise ReleaseError("current release build is invalid")
    candidate = current_build + 1
    now = int(subprocess.check_output(["date", "-u", "+%Y%m%d%H%M"], text=True, encoding="utf-8").strip())
    return max(candidate, now)


POLICY_PATH = "server/internal/upgrade/testdata/release-policy.json"
# The last stable release before snapshots. Verified against this tag's proto.go,
# migration_ledger.go, hub-preflight.json, candidate.go and published latest.json.
BOOTSTRAP = ("v0.19.0", "9fdd0189e4931a000a808bb9ed9d6662b8710d01")
BOOTSTRAP_POLICY = {
    "schema": 1, "protocol": 1, "min_client_protocol": 0, "min_app_build": 0,
    "hub": {"read": [1, 2], "write": [1, 2], "from": 0},
    "manager": {"read": [1, 1], "write": [1, 1], "from": 0},
    "recommended_bridge": "",
}


def tag_commit(repository, tag):
    refs = tags(repository, subprocess.check_output)
    return refs.get(tag + "^{}", refs.get(tag))


def snapshot(repository, commit, gh="gh"):
    validate_identity(repository, commit)
    data = subprocess.check_output([gh, "api", f"repos/{repository}/contents/{POLICY_PATH}?ref={commit}"],
                                   text=True, timeout=60, encoding="utf-8")
    return base64.b64decode(json.loads(data)["content"])


def latest_tag(repository, gh="gh"):
    latest = json.loads(subprocess.check_output(
        [gh, "api", f"repos/{repository}/releases/latest"], text=True, timeout=60, encoding="utf-8"))
    tag = latest["tag_name"]
    if latest["prerelease"] or latest["draft"] or not STABLE.fullmatch(tag):
        raise ReleaseError("Latest is not a published stable release")
    return tag


def stable_baseline(repository, gh="gh"):
    tag = latest_tag(repository, gh)
    commit = tag_commit(repository, tag)
    if not commit:
        raise ReleaseError("stable tag is missing")
    manifest = json.loads(subprocess.check_output(
        [gh, "release", "download", tag, "--repo", repository, "--pattern", "latest.json", "--output", "-"],
        text=True, timeout=120, encoding="utf-8"))
    if (manifest.get("version"), manifest.get("commit"), manifest.get("channel")) != (tag[1:], commit, "release"):
        raise ReleaseError("Latest manifest disagrees with its stable tag")
    if repository == "nwverse/persona" and (tag, commit) == BOOTSTRAP:
        raw = (json.dumps(BOOTSTRAP_POLICY, indent=2) + "\n").encode()
    else:
        raw = snapshot(repository, commit, gh)
    return tag, commit, raw


def baseline_record(tag, commit, raw):
    return {"tag": tag, "commit": commit, "policy": "previous-policy.json",
            "sha256": hashlib.sha256(raw).hexdigest()}


def check_baseline(plan, gh="gh"):
    if plan["channel"] == "release" and plan.get("previous_stable") != baseline_record(
            *stable_baseline(plan["repository"], gh)):
        raise ReleaseError("stable baseline changed; revalidate the release plan")


def bridge_role(descriptor, default=None):
    role = descriptor.get("bridge", default)
    if role not in ("none", "self", "required") or (role == "self" and descriptor["channel"] != "release"):
        raise ReleaseError("invalid or missing release bridge role")
    return role


def publication_plan(path, repository, descriptor, build, pr, merge, head, gh="gh"):
    commit, version, channel = descriptor["commit"], descriptor["version"], descriptor["channel"]
    role = bridge_role(descriptor)
    validate_identity(repository, merge)
    validate_identity(repository, head)
    plan = write_plan(path, repository, channel, version, commit, pr, merge, build, head)
    plan["bridge"] = role
    plan["changelog"] = descriptor.get("notes", "")
    if not isinstance(plan["changelog"], str):
        raise ReleaseError("release notes must be text")
    plan["policy_sha256"] = hashlib.sha256(snapshot(repository, commit, gh)).hexdigest()
    if channel == "release":
        tag, previous, raw = stable_baseline(repository, gh)
        plan["previous_stable"] = baseline_record(tag, previous, raw)
        (path.parent / plan["previous_stable"]["policy"]).write_bytes(raw)
    path.write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def standalone_plan(path, repository, tag, commit, build, root, gh="gh"):
    """A standalone tag has no merge descriptor. Its version file supplies the explicit role."""
    channel = "beta" if BETA.fullmatch(tag) else "release"
    if not (BETA.fullmatch(tag) or STABLE.fullmatch(tag)) or tag_commit(repository, tag) != commit:
        raise ReleaseError("standalone plan requires an exact immutable version tag")
    descriptor = root / ".github/release-prs" / (tag[1:] + ".json")
    if descriptor.is_file():
        data = json.loads(descriptor.read_text(encoding="utf-8"))
        data.setdefault("bridge", "none")
        if (data["version"], data["channel"], data.get("commit", commit)) != (tag[1:], channel, commit):
            raise ReleaseError("standalone release descriptor conflicts with the tag")
    elif channel == "beta":
        data = {"version": tag[1:], "channel": channel, "bridge": "none"}
    else:
        raise ReleaseError("standalone stable tag lacks an explicit release descriptor")
    return publication_plan(path, repository, dict(data, commit=commit), build, 0, commit, commit, gh)


def dispatch_version(version):
    """Validate a bare X.Y.Z or X.Y.Z-beta.N dispatch input and derive its channel."""
    if not isinstance(version, str):
        raise ReleaseError("version must be text")
    tag = "v" + version
    if STABLE.fullmatch(tag):
        return version, "release"
    if BETA.fullmatch(tag):
        return version, "beta"
    raise ReleaseError("version must be a stable X.Y.Z or a beta X.Y.Z-beta.N")


def dispatch_plan(path, repository, version, commit, build, root, *, bridge="auto", gh="gh"):
    """Plan an independent CLI/Web dispatch whose tag does not exist yet.

    A committed ``.github/release-prs/<version>.json`` descriptor is authoritative for the
    exact source and bridge role; ``auto`` (the workflow default) adopts that role and an
    explicit bridge must agree with it. Without a descriptor ``auto`` falls back to
    ``none``. The plan is built by publication_plan so every dispatch keeps the same
    policy snapshot, baseline and notes contract as release PRs.
    """
    if bridge == "auto":
        bridge = ""
    version, channel = dispatch_version(version)
    validate_identity(repository, commit)
    descriptor_path = Path(root) / ".github" / "release-prs" / (version + ".json")
    raw = _read_descriptor(descriptor_path)
    if raw is None:
        role = bridge_role({"channel": channel, "bridge": bridge or "none"})
        descriptor = {"version": version, "channel": channel, "commit": commit, "bridge": role}
    else:
        descriptor = json.loads(raw)
        if not isinstance(descriptor, dict):
            raise ReleaseError("release target descriptor must be a JSON object")
        if descriptor.get("version") != version or descriptor.get("channel") != channel:
            raise ReleaseError("dispatch descriptor does not match the requested version and channel")
        pinned = descriptor.get("commit")
        if not isinstance(pinned, str) or not SHA.fullmatch(pinned):
            raise ReleaseError("dispatch descriptor must name a full 40-character commit SHA")
        if pinned != commit:
            raise ReleaseError("dispatch descriptor commit differs from the dispatch source")
        role = bridge_role(descriptor, default="none")
        if bridge and bridge != role:
            raise ReleaseError("explicit bridge conflicts with the release descriptor bridge")
        descriptor["bridge"] = role
    return publication_plan(path, repository, descriptor, build, 0, commit, commit, gh)


def write_plan(path, repository, channel, version, commit, pr_number, merge_commit, build=None, source_commit=""):
    validate_identity(repository, commit)
    if source_commit and not SHA.fullmatch(source_commit):
        raise ReleaseError("release PR source head must be a full commit")
    if channel not in ("release", "beta"):
        raise ReleaseError("channel must be release or beta")
    tag = "v" + version
    if not ((channel == "beta" and BETA.fullmatch(tag)) or (channel == "release" and STABLE.fullmatch(tag))):
        raise ReleaseError("version and channel differ")
    if build is None:
        # The administrator chooses a previously unused build number through the protected release workflow.
        # A wall-clock minute is not unique across squash merges, and an older/newer commit must not share TestFlight's
        # build number. Retries keep this plan's number rather than minting another one from the current minute.
        raise ReleaseError("release plan requires an explicit unused build number")
    if type(build) is not int or not re.fullmatch(r"[0-9]{12}", str(build)):
        raise ReleaseError("release build must be a UTC twelve-digit number")
    data = {"schema": 1, "repository": repository, "channel": channel, "version": version,
            "tag": tag, "commit": commit, "build": build, "pr": pr_number,
            "merge_commit": merge_commit, "source_commit": source_commit or commit, "artifacts": []}
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
    return data


def load_plan(path, repository, channel, commit):
    data = json.loads(Path(path).read_text(encoding="utf-8"))
    if (not isinstance(data, dict) or data.get("schema") != 1 or data.get("repository") != repository
            or data.get("channel") != channel or data.get("commit") != commit):
        raise ReleaseError("release plan does not belong to this exact merge result")
    if not isinstance(data.get("version"), str) or "v" + data["version"] != data.get("tag"):
        raise ReleaseError("release plan version and tag differ")
    if channel == "beta" and not BETA.fullmatch(data["tag"]):
        raise ReleaseError("release plan is not an immutable beta")
    if channel == "release" and not STABLE.fullmatch(data["tag"]):
        raise ReleaseError("release plan is not an immutable stable version")
    if type(data.get("build")) is not int or not re.fullmatch(r"[0-9]{12}", str(data["build"])):
        raise ReleaseError("release plan has no valid build number")
    if not isinstance(data.get("artifacts"), list):
        raise ReleaseError("release plan artifact list is invalid")
    return data


def verify_merged_pr(pr, repository, channel, commit, actor):
    if actor != "chyroc":
        raise ReleaseError("only the administrator can authorize publication")
    if not isinstance(pr, dict) or pr.get("state") != "MERGED" or pr.get("isDraft") is not False:
        raise ReleaseError("only a merged non-draft release PR can publish")
    if pr.get("baseRefName") != "main" or (pr.get("headRepository") or {}).get("nameWithOwner") != repository:
        raise ReleaseError("release PR source or target is not the protected main repository")
    if (pr.get("author") or {}).get("login") != "chyroc":
        raise ReleaseError("release PR author must be the administrator")
    merged_by = (pr.get("mergedBy") or {}).get("login")
    if merged_by != "chyroc":
        raise ReleaseError("the verified release workflow must merge with the administrator's protected token")
    version = release_title(pr.get("title", ""), channel == "beta")
    if (pr.get("mergeCommit") or {}).get("oid") != commit:
        raise ReleaseError("the merged commit differs from the release plan")
    return version


def verify_plan_digest(path, expected):
    if hashlib.sha256(path.read_bytes()).hexdigest() != expected:
        raise ReleaseError("downloaded plan differs from the verified run")
    plan = json.loads(path.read_text(encoding="utf-8"))
    if plan["channel"] == "release":
        previous = plan["previous_stable"]
        if (previous["policy"] != "previous-policy.json" or
                hashlib.sha256((path.parent / previous["policy"]).read_bytes()).hexdigest() != previous["sha256"]):
            raise ReleaseError("previous stable policy differs from the verified plan")


def ensure_tag(plan, gh="gh"):
    repository, tag, commit = plan["repository"], plan["tag"], plan["commit"]
    existing = tag_commit(repository, tag)
    if existing and existing != commit:
        raise ReleaseError("tag identifies another source; refusing to move or replace it")
    if plan["channel"] == "release" and (not existing or latest_tag(repository, gh) != tag):
        check_baseline(plan, gh)
    if not existing:
        # The administrator token creates a tag push, which starts release.yml.
        api = [gh, "api", "--method", "POST"]
        endpoint = f"repos/{repository}/git/"
        obj = json.loads(subprocess.check_output(
            [*api, endpoint + "tags", "-f", "tag=" + tag, "-f", "message=Persona " + tag,
             "-f", "object=" + commit, "-f", "type=commit"], text=True, timeout=60, encoding="utf-8"))
        subprocess.run([*api, endpoint + "refs", "-f", "ref=refs/tags/" + tag, "-f", "sha=" + obj["sha"]],
                       check=True, timeout=60)
    if tag_commit(repository, tag) != commit:
        raise ReleaseError("remote tag does not resolve to the verified target")


def release_body(body, notes, pr):
    """Validate ownership even when no signing credentials are installed."""
    marker = f"release-pr: {pr}" if pr else ""
    owner = re.compile(r"release-pr\s*:", re.I)
    if owner.search(notes):
        raise ReleaseError("ownership must not appear in manifest notes")
    if owner.search(body):
        lines = body.splitlines()
        if not pr or len(owner.findall(body)) != 1 or lines[-1] != marker:
            raise ReleaseError("conflicting or malformed release PR ownership")
        body = "\n".join(lines[:-1])
    if pr:
        body = body.rstrip()
    notes = notes.rstrip()
    if notes and body != notes and not body.startswith(notes + "\n\n"):
        if body and notes.endswith("\n\n" + body):
            body = notes
        else:
            body = "\n\n".join(filter(None, (notes, body)))
    return "\n\n".join(filter(None, (body, marker)))


def read_body(repository, tag, gh="gh"):
    body = json.loads(subprocess.check_output(
        [gh, "release", "view", tag, "--repo", repository, "--json", "body"], text=True, timeout=60, encoding="utf-8"))["body"] or ""
    return body.replace("\r\n", "\n").rstrip("\n")


def finalize_body(plan, directory, gh="gh", *, manifest_path=None):
    repository, tag = plan["repository"], plan["tag"]
    manifest = (manifest_path or directory / "downloads/latest.json").read_bytes()
    remote = subprocess.check_output([gh, "release", "download", tag, "--repo", repository,
                                      "--pattern", "latest.json", "--output", "-"], timeout=120)
    if remote != manifest or tag_commit(repository, tag) != plan["commit"]:
        raise ReleaseError("release tag or immutable manifest changed")
    body = read_body(repository, tag, gh)
    expected = release_body(body, json.loads(manifest).get("notes", ""), plan["pr"])
    if body != expected:
        path = directory / "body.md"
        path.write_text(expected, encoding="utf-8")
        subprocess.run([gh, "release", "edit", tag, "--repo", repository, "--latest=false", "--notes-file", str(path)],
                       check=True, timeout=60)
    if read_body(repository, tag, gh) != expected:
        raise ReleaseError("published release notes differ from the verified body")


def sha256_stream(stream):
    digest = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(chunk)
    return digest.hexdigest()


def check_manifest_bytes(directory, item):
    if not isinstance(item, dict):
        raise ReleaseError("a release download's manifest entry is invalid")
    name = item.get("name")
    size = item.get("size")
    if (not isinstance(name, str) or not name or name in (".", "..")
            or "/" in name or "\\" in name or Path(name).name != name):
        raise ReleaseError("a release download's name is invalid")
    path = directory / name
    if (path.is_symlink() or not path.is_file()
            or type(size) is not int or path.stat().st_size != size):
        raise ReleaseError("a release download's size differs from its manifest")
    with path.open("rb") as stream:
        if sha256_stream(stream) != item.get("sha256"):
            raise ReleaseError("a release download's archive digest differs from its manifest")
    with path.open("rb") as stream:
        with gzip.open(stream, "rb") as unpacked:
            if sha256_stream(unpacked) != item.get("binary_sha256"):
                raise ReleaseError("a release download's executable digest differs from its manifest")


def bind_cli_web(plan_path, directory):
    plan = json.loads(Path(plan_path).read_text(encoding="utf-8"))
    directory = Path(directory)
    for name in ("install.sh", "VERSION", "SHA256SUMS", "latest.json"):
        path = directory / name
        if not path.is_file() or path.is_symlink() or path.stat().st_size == 0:
            raise ReleaseError("a required release bootstrap file is missing, empty or not a regular file: " + name)
    manifest = json.loads((directory / "latest.json").read_text(encoding="utf-8"))
    if (manifest.get("version") != plan.get("version") or manifest.get("commit") != plan.get("commit")
            or manifest.get("build") != plan.get("build") or manifest.get("channel", "release") != plan.get("channel")):
        raise ReleaseError("the built manifest is not the release PR's exact version, source, build and channel")
    artifacts = []
    for path in sorted(directory.iterdir()):
        if path.is_symlink():
            raise ReleaseError("release downloads must contain only regular files: " + path.name)
        if not path.is_file():
            continue
        artifacts.append({"name": path.name, "path": str(path), "sha256": hashlib.sha256(path.read_bytes()).hexdigest()})
    names = {item["name"] for item in artifacts}
    if not artifacts or len(names) != len(artifacts):
        raise ReleaseError("release downloads are empty or have duplicate names")
    for group in ("files", "links"):
        for item in manifest.get(group, {}).values():
            if item.get("name") not in names:
                raise ReleaseError("the release manifest names a download absent from the verified artifacts")
            check_manifest_bytes(directory, item)
    for group in ("programs", "nodes", "helpers"):
        for platforms in manifest.get(group, {}).values():
            for item in platforms.values():
                if item.get("name") not in names:
                    raise ReleaseError("the release manifest names a node/helper absent from the verified artifacts")
                check_manifest_bytes(directory, item)
    plan["notes"] = manifest.get("notes", "")
    plan["artifacts"] = artifacts
    Path(plan_path).write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def _read_descriptor(path):
    try:
        mode = path.lstat().st_mode
    except FileNotFoundError:
        return None
    if not stat.S_ISREG(mode):
        raise ReleaseError("release target descriptor must be a regular file")
    return path.read_bytes()


def release_descriptor(version, channel, merge_commit, plan_dir=".github/release-prs", *, read=_read_descriptor):
    """Only a confirmed absent descriptor binds a legacy release directly to the merge."""
    if channel not in ("release", "beta"):
        raise ReleaseError("channel must be release or beta")
    if not isinstance(merge_commit, str) or not SHA.fullmatch(merge_commit):
        raise ReleaseError("a full merge commit is required to resolve the release target")
    tag = "v" + version
    if not ((channel == "beta" and BETA.fullmatch(tag)) or (channel == "release" and STABLE.fullmatch(tag))):
        raise ReleaseError("version and channel differ")
    raw = read(Path(plan_dir) / (version + ".json"))
    if raw is None:
        return {"version": version, "channel": channel, "commit": merge_commit, "bridge": "none"}
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise ReleaseError("release target descriptor must be a JSON object")
    if data.get("version") != version or data.get("channel") != channel:
        raise ReleaseError("release target descriptor does not match the release PR version and channel")
    target = data.get("commit")
    if not isinstance(target, str) or not SHA.fullmatch(target):
        raise ReleaseError("release target descriptor must name a full 40-character commit SHA")
    data["bridge"] = bridge_role(data, default="none")
    if "ci_run_id" in data:
        ci_run_id = data["ci_run_id"]
        if type(ci_run_id) is not int or ci_run_id < 1:
            raise ReleaseError("release target descriptor ci_run_id must be a positive integer")
    return data


def resolve_target_commit(plan_dir, version, channel, merge_commit, cwd=None, runner=subprocess.check_output):
    target = release_descriptor(version, channel, merge_commit, plan_dir)["commit"]
    if target != merge_commit:
        try:
            runner(["git", "merge-base", "--is-ancestor", target, merge_commit],
                   cwd=cwd, text=True, timeout=60)
        except subprocess.CalledProcessError as exc:
            raise ReleaseError("pinned release target commit is not an ancestor of the merge commit") from exc
    return target


def verify_artifacts(plan_path, repository, channel, commit, additional=(), merge_commit=""):
    plan = load_plan(plan_path, repository, channel, commit)
    expected_merge = merge_commit or commit
    if not isinstance(expected_merge, str) or not SHA.fullmatch(expected_merge) or plan.get("merge_commit") != expected_merge:
        raise ReleaseError("the verified release plan does not name the actual merge commit")
    artifacts = list(plan["artifacts"])
    by_name = {item["name"]: item for item in artifacts}
    for directory in additional:
        for path in sorted(Path(directory).iterdir()):
            if path.is_file():
                item = {"name": path.name, "path": str(path), "sha256": hashlib.sha256(path.read_bytes()).hexdigest()}
                existing = by_name.get(path.name)
                if existing is not None:
                    # The same verified download may be presented again by another platform's job. A different path
                    # with the same bytes is fine; changed bytes or a different hash is never a duplicate to ignore.
                    if existing["sha256"] != item["sha256"]:
                        raise ReleaseError("another platform's artifact already owns this name: " + path.name)
                    continue
                by_name[path.name] = item
    artifacts = sorted(by_name.values(), key=lambda item: item["name"])
    if not artifacts:
        raise ReleaseError("the verified release plan has no artifacts")
    plan["artifacts"] = artifacts
    for item in plan["artifacts"]:
        path = Path(item.get("path", ""))
        if (not path.is_file() or path.is_symlink() or item.get("name") != path.name
                or hashlib.sha256(path.read_bytes()).hexdigest() != item.get("sha256")):
            raise ReleaseError("a verified artifact is missing, renamed or differs from its receipt")
    Path(plan_path).write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def find_release_pr(repository, tag, commit, gh="gh", runner=subprocess.run):
    """Return the unique merged administrator release PR number owning (tag, commit), or None."""
    validate_identity(repository, commit)
    if STABLE.fullmatch(tag):
        channel = "release"
    elif BETA.fullmatch(tag):
        channel = "beta"
    else:
        return None
    version = tag[1:]
    # Paginate release titles, then match the version exactly. Re-read each PR because
    # search results alone cannot establish the owner or the pinned target.
    query = urlencode({"q": f'repo:{repository} is:pr is:merged base:main author:chyroc release in:title',
                       "per_page": 100})
    res = runner([gh, "api", "--paginate", "--slurp", "search/issues?" + query],
                 capture_output=True, text=True, timeout=120, check=True)
    pages = json.loads(res.stdout)
    numbers = {item["number"] for page in pages for item in page["items"]
               if (match := TITLE_VERSION.fullmatch(item["title"])) and match[1] == version}
    if (not pages or any(page["incomplete_results"] for page in pages)
            or sum(len(page["items"]) for page in pages) != pages[0]["total_count"]):
        raise ReleaseError("incomplete release PR search")
    owners = set()
    for number in numbers:
        pr = json.loads(runner([gh, "api", f"repos/{repository}/pulls/{number}"],
                               capture_output=True, text=True, timeout=60, check=True).stdout)
        if not isinstance(pr, dict) or not pr.get("merged_at") or pr.get("draft") is not False:
            continue
        if (pr.get("base") or {}).get("ref") != "main":
            continue
        if ((pr.get("head") or {}).get("repo") or {}).get("full_name") != repository:
            continue
        if (pr.get("user") or {}).get("login") != "chyroc" or (pr.get("merged_by") or {}).get("login") != "chyroc":
            continue
        try:
            pr_version = release_title(pr.get("title", ""), channel == "beta")
        except ReleaseError:
            continue
        if pr_version != version:
            continue
        merge_sha = pr.get("merge_commit_sha") or ""
        if SHA.fullmatch(merge_sha):
            desc_res = runner(
                [gh, "api", f"repos/{repository}/contents/.github/release-prs/{version}.json?ref={merge_sha}"],
                capture_output=True, text=True, timeout=60,
            )
            if desc_res.returncode != 0:
                combined = (desc_res.stdout or "") + "\n" + (desc_res.stderr or "")
                if "404" in combined or "Not Found" in combined:
                    if merge_sha == commit:
                        owners.add(number)
                    continue
                raise ReleaseError("could not read pinned release PR descriptor")
            payload = json.loads(desc_res.stdout or "{}")
            raw_b64 = "".join(str(payload.get("content", "")).split())
            if not raw_b64:
                continue
            descriptor = json.loads(base64.b64decode(raw_b64).decode("utf-8"))
            if (isinstance(descriptor, dict) and descriptor.get("version") == version
                    and descriptor.get("channel") == channel and descriptor.get("commit") == commit):
                owners.add(number)
    if len(owners) > 1:
        raise ReleaseError("multiple release PRs own this tag and source")
    return next(iter(owners), None)


def _parse_sha256sums(text):
    digests = {}
    for line in text.splitlines():
        if not line.strip():
            continue
        match = re.fullmatch(r"([0-9a-f]{64})  ([^\r\n/]+)", line)
        if match is None or match.group(2) in digests:
            raise ReleaseError("SHA256SUMS contains malformed or duplicate entries")
        digests[match.group(2)] = match.group(1)
    return digests


def rebind_signed_darwin(plan_path, directory, repository, channel, commit, merge_commit=""):
    """Audit and rebind only the 10 Darwin CLI archives, SHA256SUMS, and latest.json after Developer ID signing."""
    plan = load_plan(plan_path, repository, channel, commit)
    expected_merge = merge_commit or commit
    if not isinstance(expected_merge, str) or not SHA.fullmatch(expected_merge) or plan.get("merge_commit") != expected_merge:
        raise ReleaseError("the verified release plan does not name the actual merge commit")
    directory = Path(directory)
    if not directory.is_dir() or directory.is_symlink():
        raise ReleaseError("release downloads directory must be a real directory")
    prior = {item["name"]: item for item in plan["artifacts"]}
    if len(prior) != len(plan["artifacts"]) or not DARWIN_REBIND_ALLOWED.issubset(prior):
        raise ReleaseError("release plan artifacts are missing required Darwin CLI or index entries")

    entries = [path for path in sorted(directory.iterdir())]
    for path in entries:
        if path.is_symlink() or not path.is_file():
            raise ReleaseError("release downloads must contain only regular files: " + path.name)
    actual_names = {path.name for path in entries}
    if actual_names != set(prior):
        raise ReleaseError("signed release downloads differ from the verified plan file list")

    actual_digests = {}
    for path in entries:
        actual_digests[path.name] = hashlib.sha256(path.read_bytes()).hexdigest()
    for name, digest in actual_digests.items():
        if name not in DARWIN_REBIND_ALLOWED and digest != prior[name]["sha256"]:
            raise ReleaseError("non-darwin artifact changed during Darwin signing: " + name)
    for name in sorted(DARWIN_CLI_ARCHIVES):
        if actual_digests[name] == prior[name]["sha256"]:
            raise ReleaseError("Darwin CLI archive digest was not updated after signing: " + name)

    manifest = json.loads((directory / "latest.json").read_text(encoding="utf-8"))
    if (manifest.get("version") != plan.get("version") or manifest.get("commit") != plan.get("commit")
            or manifest.get("build") != plan.get("build") or manifest.get("channel", "release") != plan.get("channel")):
        raise ReleaseError("the signed manifest is not the release PR's exact version, source, build and channel")

    if manifest.get("notes", "") != plan.get("notes", ""):
        raise ReleaseError("Darwin signing changed the verified release notes")
    listed_names = set()
    for group in ("files", "links"):
        for item in manifest.get(group, {}).values():
            name = item.get("name")
            if name not in actual_names:
                raise ReleaseError("the signed manifest names a download absent from the verified artifacts")
            check_manifest_bytes(directory, item)
            listed_names.add(name)
    for group in ("programs", "nodes", "helpers"):
        for platforms in manifest.get(group, {}).values():
            for item in platforms.values():
                name = item.get("name")
                if name not in actual_names:
                    raise ReleaseError("the signed manifest names a node/helper absent from the verified artifacts")
                check_manifest_bytes(directory, item)
                listed_names.add(name)
    if not DARWIN_CLI_ARCHIVES.issubset(listed_names):
        raise ReleaseError("the signed manifest does not list all 10 Darwin CLI archives")

    sums = _parse_sha256sums((directory / "SHA256SUMS").read_text(encoding="utf-8"))
    expected_gzs = {name for name in actual_names if name.endswith(".gz")}
    if set(sums) != expected_gzs:
        raise ReleaseError("SHA256SUMS entries do not match the release gzip archives")
    for name, expected_sum in sums.items():
        if actual_digests.get(name) != expected_sum:
            raise ReleaseError("SHA256SUMS digest mismatch for " + name)

    updated_artifacts = []
    for item in plan["artifacts"]:
        name = item["name"]
        if name in DARWIN_REBIND_ALLOWED:
            updated_artifacts.append({**item, "sha256": actual_digests[name]})
        else:
            updated_artifacts.append(item)
    plan["artifacts"] = updated_artifacts
    plan["darwin_cli_signed"] = True
    Path(plan_path).write_text(json.dumps(plan, indent=2) + "\n", encoding="utf-8")
    return plan


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--channel", choices=("release", "beta"), default="")
    sub = parser.add_subparsers(dest="command", required=True)
    for command in ("tag", "finalize-body"):
        action = sub.add_parser(command)
        action.add_argument("--plan", type=Path, required=True)
    verify = sub.add_parser("verify-pr")
    verify.add_argument("--pr-json", type=Path, required=True)
    verify.add_argument("--merged", action="store_true")
    verify.add_argument("--commit", default="")
    version = sub.add_parser("next-version")
    version.add_argument("--version", default="")
    version.add_argument("--stable-tag", default="")
    version.add_argument("--reserved", nargs="*", default=[])
    schedule = sub.add_parser("schedule-version")
    schedule.add_argument("--bridge", choices=("auto", "none", "self", "required"), default="auto")
    schedule.add_argument("--stable-tag", required=True)
    schedule.add_argument("--commit", required=True)
    schedule.add_argument("--previous-commit", required=True)
    schedule.add_argument("--subjects", type=Path, required=True)
    schedule.add_argument("--reserved", nargs="*", default=[])
    plan = sub.add_parser("plan")
    plan.add_argument("--version", required=True)
    plan.add_argument("--commit", required=True)
    plan.add_argument("--pr", type=int, required=True)
    plan.add_argument("--merge-commit", required=True)
    plan.add_argument("--build", type=int, required=True)
    plan.add_argument("--source-commit", required=True)
    plan.add_argument("--out", type=Path, required=True)
    dispatch = sub.add_parser("dispatch-plan")
    dispatch.add_argument("--version", required=True)
    dispatch.add_argument("--commit", required=True)
    dispatch.add_argument("--build", type=int, required=True)
    dispatch.add_argument("--root", type=Path, default=Path("."))
    dispatch.add_argument("--bridge", choices=("auto", "none", "self", "required"), default="auto")
    dispatch.add_argument("--out", type=Path, required=True)
    dispatch.add_argument("--gh", default="gh")
    check = sub.add_parser("check-plan")
    check.add_argument("--plan", type=Path, required=True)
    check.add_argument("--commit", required=True)
    build_parser = sub.add_parser("next-build")
    build_parser.add_argument("--current", type=int, required=True)
    bind = sub.add_parser("bind-cli-web")
    bind.add_argument("--plan", type=Path, required=True)
    bind.add_argument("--downloads", type=Path, required=True)
    verify_artifacts_parser = sub.add_parser("verify-artifacts")
    verify_artifacts_parser.add_argument("--plan", type=Path, required=True)
    verify_artifacts_parser.add_argument("--commit", required=True)
    verify_artifacts_parser.add_argument("--plan-sha256")
    verify_artifacts_parser.add_argument("--merge-commit", default="")
    verify_artifacts_parser.add_argument("--add", type=Path, nargs="*", default=[])
    resolve = sub.add_parser("resolve-target")
    resolve.add_argument("--dir", type=Path, required=True)
    resolve.add_argument("--version", required=True)
    resolve.add_argument("--merge-commit", required=True)
    merged = sub.add_parser("verify-merged-pr")
    merged.add_argument("--pr-json", type=Path, required=True)
    merged.add_argument("--commit", required=True)
    merged.add_argument("--actor", required=True)
    find_pr = sub.add_parser("find-release-pr")
    find_pr.add_argument("--tag", required=True)
    find_pr.add_argument("--commit", required=True)
    find_pr.add_argument("--gh", default="gh")
    rebind = sub.add_parser("rebind-signed-darwin")
    rebind.add_argument("--plan", type=Path, required=True)
    rebind.add_argument("--downloads", type=Path, required=True)
    rebind.add_argument("--commit", required=True)
    rebind.add_argument("--merge-commit", default="")
    args = parser.parse_args(argv)
    if not REPOSITORY.fullmatch(args.repository):
        raise ReleaseError("repository must be owner/name")
    if args.command != "dispatch-plan" and not args.channel:
        parser.error("--channel is required for " + args.command)
    if args.command == "dispatch-plan":
        data = dispatch_plan(args.out, args.repository, args.version, args.commit, args.build,
                             args.root, bridge=args.bridge, gh=args.gh)
        print(data["tag"])
        return 0
    if args.command in ("tag", "finalize-body"):
        data = json.loads(args.plan.read_text(encoding="utf-8"))
        if data["repository"] != args.repository or data["channel"] != args.channel:
            raise ReleaseError("unexpected release repository or channel")
        if args.command == "tag":
            ensure_tag(data)
        else:
            finalize_body(data, args.plan.parent)
    elif args.command == "verify-pr":
        print(verify_pr(json.loads(args.pr_json.read_text(encoding="utf-8")), args.repository, args.channel == "beta", args.merged, args.commit))
    elif args.command == "next-version":
        print(next_version(args.repository, args.channel == "beta", args.version, stable_tag=args.stable_tag, reserved=args.reserved))
    elif args.command == "schedule-version":
        subjects = args.subjects.read_text(encoding="utf-8").splitlines()
        policy = json.loads(Path(POLICY_PATH).read_text(encoding="utf-8"))
        bridge = scheduled_bridge(policy) if args.bridge == "auto" else args.bridge
        selected = schedule_version(args.repository, args.channel, args.stable_tag, args.commit, args.previous_commit,
                                    subjects, args.reserved, bridge=bridge, recommended_bridge=policy["recommended_bridge"])
        if selected:
            print(selected, bridge)
        else:
            print('No new release needed; the exact source is already published.')
    elif args.command == "next-build":
        print(next_build(args.current))
    elif args.command == "plan":
        if args.pr < 1:
            raise ReleaseError("release PR number must be positive")
        validate_identity(args.repository, args.merge_commit)
        descriptor = release_descriptor(args.version, args.channel, args.merge_commit)
        if descriptor["commit"] != args.commit:
            raise ReleaseError("descriptor differs from resolved release identity")
        data = publication_plan(args.out, args.repository, descriptor, args.build, args.pr,
                                args.merge_commit, args.source_commit)
        print(data["tag"])
    elif args.command == "verify-merged-pr":
        print(verify_merged_pr(json.loads(args.pr_json.read_text(encoding="utf-8")), args.repository, args.channel, args.commit, args.actor))
    elif args.command == "find-release-pr":
        found = find_release_pr(args.repository, args.tag, args.commit, gh=args.gh)
        if found is not None:
            print(found)
    elif args.command == "rebind-signed-darwin":
        data = rebind_signed_darwin(args.plan, args.downloads, args.repository, args.channel, args.commit, args.merge_commit)
        print("Rebound signed Darwin CLI artifacts for %s" % data["tag"])
    elif args.command == "bind-cli-web":
        data = bind_cli_web(args.plan, args.downloads)
        print('Bound %d verified CLI/Web artifacts' % len(data['artifacts']))
    elif args.command == "verify-artifacts":
        if args.plan_sha256 is not None:
            verify_plan_digest(args.plan, args.plan_sha256)
        data = verify_artifacts(args.plan, args.repository, args.channel, args.commit, args.add, args.merge_commit)
        print('Verified %d artifacts for %s' % (len(data['artifacts']), data['tag']))
    elif args.command == "resolve-target":
        print(resolve_target_commit(args.dir, args.version, args.channel, args.merge_commit))
    else:
        data = load_plan(args.plan, args.repository, args.channel, args.commit)
        print(json.dumps({key: data[key] for key in ("tag", "version", "build", "commit", "pr")}, sort_keys=True))


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ReleaseError, OSError, ValueError, subprocess.SubprocessError) as error:
        print("Release coordination failed: " + str(error), file=sys.stderr)
        sys.exit(1)
