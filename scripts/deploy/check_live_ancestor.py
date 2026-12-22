#!/usr/bin/env python3
"""Guard scripts/deploy/deploy.sh against overwriting uncontained live binaries.

Checks that a target host's currently installed personad binary is a clean Git
build whose revision is an ancestor of HEAD before any installation write runs.
Fails closed (exit code 2) on dirty live binaries, unreadable revisions, or
commits not contained in HEAD unless explicitly acknowledged via --allow-drop
(wired from PERSONA_ALLOW_DROP_LIVE_COMMITS).
"""

import argparse
import os
import re
import subprocess
import sys
from typing import Dict, List, Optional, Set, Tuple

HEX_SHA_RE = re.compile(r"^[0-9a-f]{7,40}$")
DESCRIBE_HASH_RE = re.compile(r"(?:-g|^)([0-9a-fA-F]{7,40})(-dirty)?-[0-9]{12}$")
# A development build's describe string carries "-g<hash>-<build>"; the release parser rejects these
# even though DESCRIBE_HASH_RE takes precedence in resolution.
DESCRIBE_SHAPE_RE = re.compile(r"-g[0-9a-fA-F]{7,40}(?:-dirty)?-[0-9]{12}$")
# Strict semver release core with an optional prerelease segment (the leading "v" is optional).
RELEASE_CORE_RE = re.compile(
    r"^v?(?P<core>\d+\.\d+\.\d+(?:-[0-9A-Za-z][0-9A-Za-z.-]*)?)$"
)
# The original tag rule, retained as a fallback for non-semver "v..." tags a describe can name
# (v1, v1.2, v0.14.0_rc1, v0.14.0/hotfix), each carrying the 12-digit build suffix.
LEGACY_TAG_VERSION_RE = re.compile(r"^(v[0-9][^\s]*?)(-dirty)?-[0-9]{12}$")
BUILD_SUFFIX_RE = re.compile(r"-[0-9]{12}$")
# Tag names may contain "/" (git describe can name v1.2/hotfix). The refspec is always prefixed
# "refs/tags/" and never starts with "-", so there is no option-injection surface; valid_tag_name
# still refuses ref-traversal sequences.
TAG_NAME_RE = re.compile(r"^v[0-9A-Za-z][0-9A-Za-z._/-]*$")
DIRTY_VERSION_RE = re.compile(r"-dirty(?:-[0-9]{12})?$")
MAX_LOG_COMMITS = 20
FETCH_TIMEOUT_SECONDS = 20
UNSHALLOW_TIMEOUT_SECONDS = 120
GIT_TIMEOUT_SECONDS = 15

PROBE_PREFIX = "PERSONA_LIVE_"


def parse_allow_drop(raw: str) -> Set[str]:
    tokens = set()  # type: Set[str]
    for part in re.split(r"[\s,]+", raw or ""):
        cleaned = part.strip().lower()
        if cleaned:
            tokens.add(cleaned)
    return tokens


def strip_dirty(rev: str) -> Tuple[str, bool]:
    cleaned = (rev or "").strip().lower()
    if cleaned.endswith("-dirty"):
        return cleaned[:-6], True
    return cleaned, False


def normalize_sha(raw: str) -> Tuple[str, bool]:
    cleaned, dirty = strip_dirty(raw)
    if HEX_SHA_RE.match(cleaned):
        return cleaned, dirty
    return "", dirty


def git_run(repo_dir: str, args: List[str], timeout: int = GIT_TIMEOUT_SECONDS) -> subprocess.CompletedProcess:
    env = dict(os.environ)
    env["GIT_TERMINAL_PROMPT"] = "0"
    return subprocess.run(
        ["git", *args],
        cwd=repo_dir,
        env=env,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout,
    )


def resolve_commit(repo_dir: str, spec: str) -> Optional[str]:
    try:
        res = git_run(repo_dir, ["rev-parse", "--verify", "--quiet", f"{spec}^{{commit}}"])
    except (OSError, subprocess.TimeoutExpired):
        return None
    if res.returncode != 0:
        return None
    out = res.stdout.strip().lower()
    return out if HEX_SHA_RE.match(out) else None


def resolve_tag_commit(repo_dir: str, tag: str) -> Optional[str]:
    return resolve_commit(repo_dir, f"refs/tags/{tag}")


def valid_tag_name(tag: str) -> bool:
    if not tag or not TAG_NAME_RE.match(tag):
        return False
    # Git check-ref-format rejects these; refuse them before building a refspec.
    return ".." not in tag and "//" not in tag and "/." not in tag and not tag.endswith(("/", "."))


def is_shallow_repository(repo_dir: str) -> bool:
    try:
        res = git_run(repo_dir, ["rev-parse", "--is-shallow-repository"])
    except (OSError, subprocess.TimeoutExpired):
        return False
    return res.returncode == 0 and res.stdout.strip().lower() == "true"


def fetch_tag(repo_dir: str, tag: str) -> None:
    """Fetch one release tag from origin so its commit resolves in a local-only clone.

    Never passes --depth: a depth fetch in a FULL clone writes a shallow boundary and permanently
    hides older history (review blocker). Shallow clones are deepened separately by
    ensure_history_complete before ancestry is decided.
    """
    if not valid_tag_name(tag):
        return
    try:
        git_run(
            repo_dir,
            ["fetch", "--no-tags", "origin", f"refs/tags/{tag}:refs/tags/{tag}"],
            timeout=FETCH_TIMEOUT_SECONDS,
        )
    except (OSError, subprocess.TimeoutExpired):
        return


def ensure_history_complete(repo_dir: str, allow_fetch: bool) -> bool:
    """Remove shallow boundaries when possible so merge-base ancestry is decisive.

    Returns True when the repository has full history (or was already non-shallow), False when it
    remains shallow. A false ancestry result in a still-shallow clone is not trustworthy and the
    caller must report "cannot determine" rather than "not an ancestor".
    """
    if not is_shallow_repository(repo_dir):
        return True
    if allow_fetch:
        try:
            git_run(
                repo_dir,
                ["fetch", "--unshallow", "--no-tags", "origin"],
                timeout=UNSHALLOW_TIMEOUT_SECONDS,
            )
        except (OSError, subprocess.TimeoutExpired):
            pass
    return not is_shallow_repository(repo_dir)


def is_ancestor(repo_dir: str, ancestor: str, descendant: str) -> bool:
    try:
        res = git_run(repo_dir, ["merge-base", "--is-ancestor", ancestor, descendant])
    except (OSError, subprocess.TimeoutExpired):
        return False
    return res.returncode == 0


def fetch_commit(repo_dir: str, full_sha: str) -> None:
    if len(full_sha) != 40 or not HEX_SHA_RE.match(full_sha):
        return
    try:
        # No --depth for the same reason as fetch_tag: it must not turn a full clone shallow.
        git_run(
            repo_dir,
            ["fetch", "--no-tags", "origin", full_sha],
            timeout=FETCH_TIMEOUT_SECONDS,
        )
    except (OSError, subprocess.TimeoutExpired):
        return


def uncontained_commits(repo_dir: str, head_sha: str, live_sha: str) -> Tuple[List[str], bool]:
    try:
        res = git_run(
            repo_dir,
            ["log", "--oneline", f"-n{MAX_LOG_COMMITS + 1}", f"{head_sha}..{live_sha}"],
        )
    except (OSError, subprocess.TimeoutExpired):
        return [], False
    if res.returncode != 0:
        return [], False
    lines = [line for line in res.stdout.splitlines() if line.strip()]
    truncated = len(lines) > MAX_LOG_COMMITS
    return lines[:MAX_LOG_COMMITS], truncated


def sha_matches_allow(rev: str, allow_tokens: Set[str]) -> Optional[str]:
    for tok in sorted(allow_tokens):
        if HEX_SHA_RE.match(tok) and (rev.startswith(tok) or (len(rev) < 40 and tok.startswith(rev))):
            return tok
    return None


def _strip_dirty_marker(version: str) -> Tuple[str, bool]:
    """Remove a standalone "-dirty" marker (before or after the build suffix)."""
    dirty = bool(DIRTY_VERSION_RE.search(version))
    cleaned = re.sub(r"-dirty(?=-|$)", "", version)
    return cleaned, dirty


def parse_release_version(version: str) -> Optional[Tuple[str, bool]]:
    """Map a personad release version to its primary tag (with the leading "v") and dirty flag.

    Accepts the forms the build actually reports: the bare official release ("0.14.0", the release
    workflow's ${tag#v}), that core with the leading "v" ("v0.14.0"), an optional prerelease
    ("0.14.0-beta.2"), and any of those with a "-dirty" marker and/or the 12-digit UTC build suffix
    ("v0.14.0-202612100100", "0.14.0-dirty-202612100100"). Returns None for a development
    describe string (handled separately) or a non-semver/custom tag (see version_tag_candidates)
    and for "dev".
    """
    s = (version or "").strip()
    if not s or DESCRIBE_SHAPE_RE.search(s):
        return None
    s, dirty = _strip_dirty_marker(s)
    build = BUILD_SUFFIX_RE.search(s)
    if build:
        s = s[: build.start()]
    m = RELEASE_CORE_RE.match(s)
    if not m:
        return None
    return "v" + m.group("core"), dirty


def _tag_from_version_token(token: str) -> Optional[str]:
    token = (token or "").strip()
    if not token:
        return None
    if not token.startswith("v"):
        token = "v" + token
    return token if valid_tag_name(token) else None


def version_tag_candidates(version: str) -> List[str]:
    """Ordered unique tags that could name the commit a version string was built from.

    Only strings matching the release grammar or the legacy "v...<build>" rule produce candidates;
    bare tokens such as "dev", "garbage" or "0.14" must never map to "vdev"/"vgarbage"/"v0.14".

    For a bare official form ending in "-<12 digits>", that suffix is ambiguous between a build
    number and a legal numeric prerelease segment, so both the exact whole-string tag
    ("v0.1.0-202612100100") and the stripped base tag ("v0.1.0") are candidates. A leading "v" keeps
    the historical build-suffix rule only, plus the legacy non-semver fallback.
    """
    ver = (version or "").strip()
    if not ver or DESCRIBE_SHAPE_RE.search(ver):
        return []
    cleaned, _ = _strip_dirty_marker(ver)
    candidates: List[str] = []

    def add(token: str) -> None:
        tag = _tag_from_version_token(token)
        if tag and tag not in candidates:
            candidates.append(tag)

    core = cleaned
    build = BUILD_SUFFIX_RE.search(core)
    if build:
        core = core[: build.start()]

    if not ver.startswith("v"):
        # Bare official string: the whole token is a candidate only when it is itself a valid
        # release core (this admits the numeric-prerelease ambiguity but rejects "dev"/"0.14").
        if RELEASE_CORE_RE.match(cleaned):
            add(cleaned)
        if RELEASE_CORE_RE.match(core):
            add(core)
    else:
        # Leading "v": preserve the historical strip-build rule for semver and custom tags.
        if RELEASE_CORE_RE.match(core):
            add(core)
    legacy = LEGACY_TAG_VERSION_RE.match(ver)
    if legacy:
        add(legacy.group(1))
    return candidates


def remote_tag_shas(repo_dir: str, tags: List[str]) -> Optional[Dict[str, str]]:
    """Query origin for the given exact tag refs in one ls-remote call.

    Returns {tag: remote-object-sha} for refs present on a reachable remote (empty values omitted),
    an empty dict when the remote is reachable but none of the tags exist, or None when the remote
    could not be queried (transport/timeout): the caller treats those tags as unconfirmable.
    """
    if not tags:
        return {}
    patterns = [f"refs/tags/{tag}" for tag in tags]
    try:
        res = git_run(
            repo_dir, ["ls-remote", "--tags", "origin", *patterns], timeout=FETCH_TIMEOUT_SECONDS
        )
    except (OSError, subprocess.TimeoutExpired):
        return None
    if res.returncode != 0:
        return None
    found = {}  # type: Dict[str, str]
    for line in res.stdout.splitlines():
        parts = line.split()
        if len(parts) < 2 or parts[1].endswith("^{}"):
            continue
        ref = parts[1]
        prefix = "refs/tags/"
        if ref.startswith(prefix):
            found[ref[len(prefix):]] = parts[0]
    return found


def resolve_version(version: str, repo_dir: str, allow_fetch: bool = False) -> Dict[str, object]:
    """Resolve a version string with explicit certainty about every candidate tag.

    Returns a dict: status ("hash" | "resolved" | "ambiguous" | "unknown"), sha (the usable commit
    when one is known), dirty, source and ambiguity (non-empty when the caller must fail closed
    because two interpretations differ or another candidate's existence could not be ruled out).

    A candidate missing locally is "absent" only when a reachable remote query confirms it; a
    failed query or --no-fetch leaves it "unknown", so an ambiguous bare build string cannot be
    accepted on the strength of one local tag.
    """
    result = {
        "status": "unknown", "sha": "", "dirty": False, "source": "", "ambiguity": "",
    }  # type: Dict[str, object]
    ver = (version or "").strip()
    if not ver:
        return result

    dirty = bool(DIRTY_VERSION_RE.search(ver))
    result["dirty"] = dirty

    # A git describe hash (the "-g<hash>-<build>" form or a bare git describe --always hash such
    # as "6522d97bbe-202612100100") names the commit directly.
    m = DESCRIBE_HASH_RE.search(ver)
    if m:
        result.update(status="hash", sha=m.group(1).lower(), source="binary-version")
        result["dirty"] = dirty or bool(m.group(2))
        return result

    candidates = version_tag_candidates(ver)
    if not candidates:
        return result

    present = {}  # type: Dict[str, str]
    unresolved = []  # type: List[str]
    for tag in candidates:
        commit = resolve_tag_commit(repo_dir, tag)
        if commit:
            present[tag] = commit
        else:
            unresolved.append(tag)

    unconfirmable = []  # type: List[str]
    if unresolved:
        if allow_fetch:
            remote = remote_tag_shas(repo_dir, unresolved)
            if remote is None:
                unconfirmable = list(unresolved)
            else:
                for tag in unresolved:
                    if tag not in remote:
                        continue  # positively absent on a reachable origin
                    fetch_tag(repo_dir, tag)
                    commit = resolve_tag_commit(repo_dir, tag)
                    if commit:
                        present[tag] = commit
                    else:
                        unconfirmable.append(tag)
        else:
            unconfirmable = list(unresolved)

    distinct = set(present.values())
    if len(distinct) > 1:
        detail = ", ".join(f"{tag}={commit[:12]}" for tag, commit in present.items())
        result.update(
            status="ambiguous",
            ambiguity=(
                f"version {ver!r} matches multiple release tags pointing at different commits "
                f"({detail}); cannot determine which build is installed."
            ),
        )
        return result

    sole_sha = next(iter(distinct), "")
    if present and unconfirmable:
        other = ", ".join(unconfirmable)
        result.update(
            status="ambiguous",
            sha=sole_sha,
            source="binary-version-tag",
            ambiguity=(
                f"version {ver!r} could also name tag(s) {other}, whose existence could not be "
                f"confirmed (offline or fetch disabled); refusing to choose {next(iter(present))} "
                f"without ruling the other tag out."
            ),
        )
        return result

    if present:
        result.update(status="resolved", sha=sole_sha, source="binary-version-tag")
        return result

    # No tag resolved; if some candidate was unconfirmable the revision is genuinely unknown.
    return result


def resolve_from_version(
    version: str, repo_dir: str, allow_fetch: bool = False
) -> Tuple[str, bool, str, str]:
    """Backward-compatible 4-tuple wrapper around resolve_version."""
    out = resolve_version(version, repo_dir, allow_fetch=allow_fetch)
    return (
        str(out["sha"]), bool(out["dirty"]), str(out["source"]), str(out["ambiguity"]),
    )


def parse_probe(text: str, repo_dir: str) -> Dict[str, str]:
    fields = {}  # type: Dict[str, str]
    go_build = {}  # type: Dict[str, str]
    probe_ok = False
    for raw_line in text.splitlines():
        line = raw_line.strip("\r\n")
        if not line.startswith(PROBE_PREFIX):
            continue
        rest = line[len(PROBE_PREFIX):]
        key, sep, val = rest.partition("=")
        if not sep:
            continue
        if key == "PROBE_OK" and val.strip() == "1":
            probe_ok = True
        elif key == "GO_BUILD":
            bk, bsep, bv = val.partition("=")
            if bsep:
                go_build[bk.strip()] = bv.strip()
        else:
            fields[key] = val.strip()

    if not probe_ok:
        return {
            "status": "probe_error", "live_rev": "", "live_modified": "unknown",
            "source": "none", "live_version": "",
        }

    status = fields.get("STATUS", "")
    if status == "absent":
        return {
            "status": "absent", "live_rev": "", "live_modified": "false",
            "source": "none", "live_version": "",
        }
    if status != "present":
        return {
            "status": "probe_error", "live_rev": "", "live_modified": "unknown",
            "source": "none", "live_version": "",
        }

    bin_version = fields.get("BIN_VERSION", "")
    dirty_flag = bool(DIRTY_VERSION_RE.search(bin_version))
    release_info = parse_release_version(bin_version)
    if release_info is not None:
        dirty_flag = dirty_flag or release_info[1]
    go_mod = go_build.get("vcs.modified", "").lower()
    if go_mod == "true":
        dirty_flag = True

    live_rev = ""
    source = "none"

    if "vcs.revision" in go_build:
        sha, d = normalize_sha(go_build["vcs.revision"])
        dirty_flag = dirty_flag or d
        if sha:
            live_rev = sha
            source = "go-version-m"

    if not live_rev and fields.get("HUB_API_COMMIT"):
        api_ver = fields.get("HUB_API_VERSION", "")
        if not bin_version or api_ver == bin_version:
            sha, d = normalize_sha(fields["HUB_API_COMMIT"])
            dirty_flag = dirty_flag or d
            if sha:
                live_rev = sha
                source = "hub-api"

    if not live_rev and fields.get("MANIFEST_COMMIT") and bin_version:
        if fields.get("MANIFEST_VERSION", "") == bin_version:
            sha, d = normalize_sha(fields["MANIFEST_COMMIT"])
            dirty_flag = dirty_flag or d
            if sha:
                live_rev = sha
                source = "package-manifest"

    if not live_rev and bin_version:
        # Local-only parse here; ambiguity and missing tags are decided again in evaluate, which
        # may fetch and can fail closed with a specific message.
        sha, d, vsrc, _ambiguity = resolve_from_version(bin_version, repo_dir)
        dirty_flag = dirty_flag or d
        if sha:
            live_rev = sha
            source = vsrc

    if dirty_flag:
        live_modified = "true"
    elif go_mod == "false":
        live_modified = "false"
    else:
        live_modified = "unknown"

    return {
        "status": "present",
        "live_rev": live_rev,
        "live_modified": live_modified,
        "source": source,
        "live_version": bin_version,
    }


def evaluate(
    target: str,
    repo_dir: str,
    status: str,
    live_rev: str,
    live_modified: str,
    head: str = "HEAD",
    live_version: str = "",
    allow_drop_raw: str = "",
    no_fetch: bool = False,
    live_source: str = "",
) -> Tuple[int, List[str]]:
    messages = []  # type: List[str]
    target_key = target.strip().lower()
    allow_tokens = parse_allow_drop(allow_drop_raw)

    if status == "absent":
        messages.append(f"deploy: {target}: no existing personad binary; skipping live-commit ancestor check.")
        return 0, messages

    if status != "present":
        messages.append(
            f"deploy: {target}: could not inspect installed personad binary cleanly; refusing to overwrite."
        )
        return 2, messages

    head_sha = resolve_commit(repo_dir, head)
    if not head_sha:
        messages.append(f"deploy: {target}: could not resolve target deploy commit {head!r} in {repo_dir}.")
        return 2, messages

    raw_rev = (live_rev or "").strip()
    norm_rev, rev_dirty = normalize_sha(raw_rev)
    live_version = (live_version or "").strip()
    # Dirty is parsed from the version unconditionally: a bare "-dirty" form must require the
    # dirty:<target> acknowledgment even when a raw --live-rev is also supplied.
    ver_dirty = bool(DIRTY_VERSION_RE.search(live_version))
    release_info = parse_release_version(live_version)
    if release_info is not None:
        ver_dirty = ver_dirty or release_info[1]
    version_ambiguity = ""
    # The probe's local parse may have filled live_rev from a tag without checking remote
    # candidates. Re-run the strict, fetch-aware resolution whenever the revision came from the
    # version string (or there is no revision yet). Authoritative go/API/manifest commits and an
    # explicit CLI --live-rev are trusted and are not re-derived from the version.
    rev_from_version = live_source in ("binary-version", "binary-version-tag")
    if live_version and (not raw_rev or rev_from_version):
        outcome = resolve_version(live_version, repo_dir, allow_fetch=not no_fetch)
        ver_dirty = ver_dirty or bool(outcome["dirty"])
        if outcome["sha"]:
            norm_rev, _ = normalize_sha(str(outcome["sha"]))
        if outcome["ambiguity"]:
            version_ambiguity = str(outcome["ambiguity"])

    is_dirty = (live_modified or "").strip().lower() == "true" or rev_dirty or ver_dirty
    reasons = []  # type: List[str]
    needed = []  # type: List[str]
    acks = []  # type: List[str]

    if is_dirty:
        dirty_token = f"dirty:{target_key}"
        if dirty_token in allow_tokens:
            acks.append(
                f"deploy: {target}: allowing overwrite of dirty live binary ({dirty_token})."
            )
        else:
            reasons.append(
                "installed personad was built with uncommitted changes (vcs.modified=true); "
                "overwriting it may discard local modifications not recorded in Git."
            )
            needed.append(dirty_token)

    if version_ambiguity:
        unknown_token = f"unknown:{target_key}"
        if unknown_token in allow_tokens:
            acks.append(
                f"deploy: {target}: allowing overwrite despite ambiguous release tags ({unknown_token})."
            )
        else:
            reasons.append(version_ambiguity)
            needed.append(unknown_token)
    elif not norm_rev:
        unknown_token = f"unknown:{target_key}"
        if unknown_token in allow_tokens:
            acks.append(
                f"deploy: {target}: allowing overwrite of binary with unreadable revision ({unknown_token})."
            )
        else:
            detail = f" (raw value {raw_rev!r})" if raw_rev else ""
            reasons.append(
                f"installed personad exists on {target}, but its Git revision could not be read{detail}."
            )
            needed.append(unknown_token)
    else:
        resolved_live = resolve_commit(repo_dir, norm_rev)
        if resolved_live is None and not no_fetch and len(norm_rev) == 40:
            fetch_commit(repo_dir, norm_rev)
            resolved_live = resolve_commit(repo_dir, norm_rev)

        # Try containment first: a recent/HEAD commit is already provable in a shallow clone and
        # must not pay for an unshallow fetch. Only a negative/inconclusive answer (including a
        # short or unfetchable SHA outside the shallow window) triggers deepening; a still-shallow
        # clone with a negative/missing answer is "cannot determine", never a definite drop or an
        # unpushed commit.
        is_inside = resolved_live is not None and is_ancestor(repo_dir, resolved_live, head_sha)
        history_complete = True
        if not is_inside:
            history_complete = ensure_history_complete(repo_dir, allow_fetch=not no_fetch)
            if history_complete:
                if resolved_live is None:
                    resolved_live = resolve_commit(repo_dir, norm_rev)
                if resolved_live is not None:
                    is_inside = is_ancestor(repo_dir, resolved_live, head_sha)

        if is_inside:
            pass
        else:
            match_rev = resolved_live or norm_rev
            short_live = match_rev[:12]
            short_head = head_sha[:12]
            unknown_token = f"unknown:{target_key}"
            matched = sha_matches_allow(match_rev, allow_tokens)
            if matched is not None:
                acks.append(
                    f"deploy: {target}: allowing overwrite of uncontained live commit {short_live} "
                    f"(matched {matched})."
                )
            elif not history_complete:
                # Ancestry is unprovable in the remaining shallow clone. The explicit
                # unknown:<target> token is the human's acknowledgment; a SHA prefix above also works.
                if unknown_token in allow_tokens:
                    acks.append(
                        f"deploy: {target}: allowing overwrite despite undetermined shallow ancestry "
                        f"({unknown_token})."
                    )
                else:
                    reasons.append(
                        f"installed personad runs commit {short_live}, but this checkout is a shallow "
                        f"clone whose history may not reach HEAD ({short_head}); ancestry cannot be "
                        f"determined. Unshallow the deploy checkout ('git fetch --unshallow origin') and "
                        f"re-run, or acknowledge the unknown revision with {unknown_token}."
                    )
                    needed.append(unknown_token)
            elif resolved_live is not None:
                lines, truncated = uncontained_commits(repo_dir, head_sha, resolved_live)
                summary = [
                    f"installed personad runs commit {short_live}, which is not an ancestor of HEAD ({short_head}).",
                ]
                if lines:
                    summary.append("  Commits on the target that would be dropped:")
                    for entry in lines:
                        summary.append(f"    {entry}")
                    if truncated:
                        summary.append(f"    ... (showing first {MAX_LOG_COMMITS} commits)")
                reasons.append("\n".join(summary))
                needed.append(short_live)
            else:
                reasons.append(
                    f"installed personad runs commit {short_live}, which is not present in this clone or on origin "
                    f"(likely an unpushed branch commit) and cannot be verified as an ancestor of HEAD ({short_head})."
                )
                needed.append(short_live)

    if reasons:
        messages.append(f"deploy: refusing to overwrite {target}:")
        for reason in reasons:
            messages.append(f"  - {reason}")
        override = ",".join(needed)
        messages.append(
            f"  Merge/rebase the live commit into HEAD first, or if dropping it is intentional "
            f"(for example after a squash-merge), re-run with PERSONA_ALLOW_DROP_LIVE_COMMITS={override}"
        )
        return 2, messages

    return 0, acks


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="Verify installed personad commit is an ancestor of HEAD.")
    parser.add_argument("--target", required=True, help="Target machine identifier.")
    parser.add_argument("--repo-dir", default=".", help="Path to the Git checkout being deployed.")
    parser.add_argument("--head", default="HEAD", help="Commit being deployed (default: HEAD).")
    parser.add_argument("--absent", action="store_true", help="Target has no existing personad binary.")
    parser.add_argument("--live-rev", default="", help="Currently installed Git revision.")
    parser.add_argument(
        "--live-modified",
        default="unknown",
        choices=("true", "false", "unknown"),
        help="Whether the currently installed binary had uncommitted modifications.",
    )
    parser.add_argument("--live-version", default="", help="Optional version output fallback when --live-rev is empty.")
    parser.add_argument("--probe-stdin", action="store_true", help="Read structured PERSONA_LIVE_* lines from stdin.")
    parser.add_argument(
        "--allow-drop",
        default=os.environ.get("PERSONA_ALLOW_DROP_LIVE_COMMITS", ""),
        help="Comma-separated exact SHA prefixes (>=7 hex chars), dirty:<target>, or unknown:<target>.",
    )
    parser.add_argument("--no-fetch", action="store_true", help="Skip fetching a missing live commit from origin.")
    args = parser.parse_args(argv)

    live_source = ""
    if args.probe_stdin:
        parsed = parse_probe(sys.stdin.read(), args.repo_dir)
        status = parsed["status"]
        live_rev = parsed["live_rev"]
        live_modified = parsed["live_modified"]
        # Keep the raw version so evaluate can fetch a release tag parse_probe could not see locally.
        live_version = parsed.get("live_version", "")
        live_source = parsed.get("source", "")
    elif args.absent:
        status = "absent"
        live_rev = ""
        live_modified = "false"
        live_version = ""
    else:
        status = "present"
        live_rev = args.live_rev
        live_modified = args.live_modified
        live_version = args.live_version

    code, messages = evaluate(
        target=args.target,
        repo_dir=args.repo_dir,
        status=status,
        live_rev=live_rev,
        live_modified=live_modified,
        head=args.head,
        live_version=live_version,
        allow_drop_raw=args.allow_drop,
        no_fetch=args.no_fetch,
        live_source=live_source,
    )
    for line in messages:
        print(line, file=sys.stderr)
    return code


if __name__ == "__main__":
    sys.exit(main())
