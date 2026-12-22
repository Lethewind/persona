#!/usr/bin/env python3
"""Fail-closed routing for the single-extension CI lane.

The CI runner invokes `bash scripts/ci-pkg.sh <ext_id>` from the repository root.
This program validates the id, decides whether the current change is confined to
that extension, and then executes either `bash scripts/ci.sh pkg <ext_id>` or the
complete `bash scripts/ci.sh`.

Base selection, in order:

1. `--base <commit>`;
2. the first set variable among CI_PKG_BASE, PERSONA_CI_PKG_BASE,
   CATALOG_PR_BASE_SHA and CI_ARTIFACT_BASE;
3. refs/remotes/origin/main.

The diff compares the base tree directly with HEAD and then includes tracked and
untracked working-tree changes.  A head that is behind origin/main therefore also
shows the reverse differences and falls back to the full gate.  If the base cannot
be resolved, the diff cannot be read, or any changed path is outside the selected
extension and its own guide at `docs/extensions/<ext_id>.md`, the safe choice is
always the complete gate.  No other documentation path is accepted.
"""
import os
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import host_bash  # noqa: E402

ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{0,63}$")
BASE_ENV = (
    "CI_PKG_BASE",
    "PERSONA_CI_PKG_BASE",
    "CATALOG_PR_BASE_SHA",
    "CI_ARTIFACT_BASE",
)
USAGE = "usage: scripts/ci-pkg.sh <ext_id> [--base <commit>]"


class Decision:
    def __init__(self, mode, base="", base_label="", paths=None, reason=""):
        self.mode = mode
        self.base = base
        self.base_label = base_label
        self.paths = sorted(paths or ())
        self.reason = reason


def valid_ext_id(ext_id):
    """The runner accepts one safe path component; '..' is rejected even inside a match."""
    return bool(ID_RE.fullmatch(ext_id or "")) and ".." not in ext_id


def _git(root, args):
    return subprocess.run(
        ["git", "-C", str(root), *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        check=False,
    )


def resolve_commit(root, rev):
    if not rev or rev.startswith("-") or "\x00" in rev:
        return ""
    result = _git(root, ["rev-parse", "--verify", "--end-of-options", rev + "^{commit}"])
    if result.returncode != 0:
        return ""
    sha = result.stdout.decode("ascii", "replace").strip()
    return sha if re.fullmatch(r"[0-9a-f]{40}", sha) else ""


def changed_paths(root, base):
    """Return every path differing in base..HEAD or in the working tree.

    NUL-delimited output keeps unusual but valid filenames unambiguous.  Any git
    failure raises RuntimeError so the caller can choose the full gate.
    """
    commands = (
        ["diff", "--name-only", "--no-renames", "-z", base, "HEAD", "--"],
        ["diff", "--name-only", "--no-renames", "-z", "HEAD", "--"],
        ["ls-files", "--others", "--exclude-standard", "-z", "--"],
    )
    paths = set()
    for args in commands:
        result = _git(root, args)
        if result.returncode != 0:
            detail = result.stderr.decode("utf-8", "replace").strip().splitlines()
            raise RuntimeError(detail[-1] if detail else "git diff failed")
        for raw in result.stdout.split(b"\0"):
            if raw:
                paths.add(os.fsdecode(raw))
    return paths


def _path_kind(path, ext_id):
    parts = path.split("/")
    if not path or path.startswith("/") or any(part in ("", ".", "..") for part in parts):
        return "invalid path"
    if parts[0] == "extensions":
        if len(parts) >= 2 and parts[1] == ext_id:
            return "private"
        return "another extension"
    # An extension release also updates its own guide.  Match the complete path,
    # so README files, nested directories, other extensions and every other docs
    # location remain shared and fail closed to the full gate.
    if parts == ["docs", "extensions", f"{ext_id}.md"]:
        return "private"
    return "shared repository path"


def decide(root, ext_id, explicit_base="", environ=None):
    environ = os.environ if environ is None else environ
    base = explicit_base
    label = "--base"
    if not base:
        for key in BASE_ENV:
            value = environ.get(key, "").strip()
            if value:
                base = value
                label = key
                break

    if base:
        sha = resolve_commit(root, base)
        if not sha:
            return Decision(
                "all",
                reason=f"provided base cannot be resolved to a commit ({label}={base!r}); "
                "cannot prove the change is extension-private",
            )
    else:
        label = "refs/remotes/origin/main"
        sha = resolve_commit(root, label)
        if not sha:
            return Decision(
                "all",
                reason="no explicit base was provided and refs/remotes/origin/main is unavailable; "
                "cannot prove the change is extension-private",
            )

    ancestry = _git(root, ["merge-base", sha, "HEAD"])
    if ancestry.returncode != 0:
        return Decision(
            "all",
            base=sha,
            base_label=label,
            reason=f"no common ancestor between {label} and HEAD; cannot determine a safe diff",
        )

    try:
        paths = changed_paths(root, sha)
    except RuntimeError as error:
        return Decision(
            "all",
            base=sha,
            base_label=label,
            reason=f"unable to read the change range ({error}); refusing to select only {ext_id}",
        )

    outside = {}
    for path in paths:
        kind = _path_kind(path, ext_id)
        if kind != "private":
            outside.setdefault(kind, []).append(path)

    if outside:
        fragments = []
        for kind in sorted(outside):
            sample = ", ".join(outside[kind][:12])
            if len(outside[kind]) > 12:
                sample += f", ... ({len(outside[kind])} total)"
            fragments.append(f"{kind}: {sample}")
        return Decision(
            "all",
            base=sha,
            base_label=label,
            paths=paths,
            reason=f"change is not confined to extensions/{ext_id} or its own guide "
            f"docs/extensions/{ext_id}.md (" + "; ".join(fragments) + ")",
        )

    guide_path = f"docs/extensions/{ext_id}.md"
    if guide_path in paths:
        reason = f"all changed paths are inside extensions/{ext_id} or {guide_path}"
    else:
        reason = f"all changed paths are inside extensions/{ext_id}"
    return Decision(
        "pkg",
        base=sha,
        base_label=label,
        paths=paths,
        reason=reason,
    )


def _parse_args(argv):
    ext_id = ""
    base = ""
    index = 0
    while index < len(argv):
        arg = argv[index]
        if arg == "--base":
            if index + 1 >= len(argv) or base:
                raise ValueError(USAGE)
            base = argv[index + 1]
            index += 2
            continue
        if arg.startswith("--base="):
            if base:
                raise ValueError(USAGE)
            base = arg.split("=", 1)[1]
            index += 1
            continue
        if arg.startswith("-") or ext_id:
            raise ValueError(USAGE)
        ext_id = arg
        index += 1
    if not ext_id:
        raise ValueError(USAGE)
    return ext_id, base


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    try:
        ext_id, base = _parse_args(argv)
    except ValueError as error:
        print(f"ci-pkg: {error}", file=sys.stderr)
        return 64

    root = Path(__file__).resolve().parents[2]
    if not valid_ext_id(ext_id):
        print(
            f"ci-pkg: invalid extension id {ext_id!r}; expected ^[a-z0-9][a-z0-9._-]{{0,63}}$ "
            "and no '..' path component",
            file=sys.stderr,
        )
        return 64
    if not (root / "extensions" / ext_id).is_dir():
        print(f"ci-pkg: extensions/{ext_id} does not exist", file=sys.stderr)
        return 64

    print("\n== pkg scope", flush=True)
    print(f"ci-pkg: selected extension: {ext_id}", flush=True)
    decision = decide(root, ext_id, base)
    if decision.base:
        print(f"ci-pkg: base {decision.base} ({decision.base_label})", flush=True)
    print(f"ci-pkg: changed paths: {len(decision.paths)}", flush=True)

    if decision.mode == "all":
        print(f"ci-pkg: full-gate fallback required: {decision.reason}", flush=True)
        print("== pkg fallback all", flush=True)
        command = [host_bash.bash(), "scripts/extensions/ci.sh"]
    else:
        print(f"ci-pkg: {decision.reason}", flush=True)
        print("ci-pkg: running repository-wide checks and this extension's complete checks", flush=True)
        command = [host_bash.bash(), "scripts/extensions/ci.sh", "pkg", ext_id]

    os.chdir(root)
    try:
        os.execvp(command[0], command)
    except OSError as error:
        print(f"ci-pkg: unable to execute {command[0]}: {error}", file=sys.stderr)
        return 127
    return 127


if __name__ == "__main__":
    sys.exit(main())
