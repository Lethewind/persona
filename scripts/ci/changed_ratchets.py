#!/usr/bin/env python3
"""What main's per-file ratchets will say about the files a change touches once it merges (#7977).

scripts/ci/guards.sh fails when a Go test file has more fixed time.Sleep calls than scripts/ci/sleep_baseline.json
allows (sleep_ratchet.py), a web/src file more hard-coded px font sizes than scripts/ci/web_font_baseline.json
allows (web_font_ratchet.py), more everyday-copy violations than scripts/ci/everyday_copy_baseline.json allows, or a doc
more lines in Chinese, Japanese or Korean than scripts/ci/docs_english_baseline.json allows (docs_english_ratchet.py). Those scan the whole tree: seconds, and a failure in any file. This reads only the files
the change touches and the baseline entries it edits, from Git objects, as the merge leaves them: the change's version,
merged three ways (git merge-file) with the base's where the base changed the file too. No checkout is needed. Each
ratchet's own counting and messages apply, and only what the merge adds is reported. A count ratchet fails only when a
count rises (docs/operations/testing.md, "Count ratchets"), so a merge is refused only when a file ends further above
its baseline than the base has it: a file under its baseline merges, as the checkers pass it. A file the base already
has above its baseline is the base's failure, unless the change moves it further. A file the two sides change in
conflicting ways is left to the merge itself, which refuses it. Holding a changed file to its count at the base, as
the checkers do with --base, is not done here: a change that raises a count back into the room a fall left under the
baseline merges.

A Go test file the change adds under a review-round name (`*_review8_test.go`, `*_r6_fix_test.go`) is refused (#22918).

The UI placement gate (#28869) checks merged bindings and defaults in each device scope. Newly supported optional
entries must be hidden. Existing defaults cannot gain exposure, and protected entries must remain reachable.
It preserves legacy exposure limits, Settings category registration and navigation ownership.
The Web and native host guards compare new mounts and actions at the controlled boundaries.
Unlike the other ratchets, a conflict in a UI input is a check error. Use --ui-only for Core UI Governance.
All modes compare native system declarations. --pr-static skips the other UI checks and reports copy and
review-round guesses as warnings. Raising a baseline still fails, including a baseline for an advisory check.

Every other count baseline the change edits is held to never rising (#22564): any file with "baseline" in its name
(.json or .txt), the internal_temp inventory and its per-module size caps, prompt sizes and Android lint's baseline. No entry may rise and no new
entry, line or list item may appear; a renamed source file keeps its entry, and new entries keyed by a
path may take only what other paths' entries of the same metric gave up in the same change (a split or a move). A
metric the file never had (a new count kept per path, {"<path>": {"<new metric>": n}}) is a new ratchet and starts free. The
prompt sizes keep their own rule: the pieces' total and each role's fixed prefix never grow (docs/assistant/prompts.md).
Lowering or removing entries is always allowed, and so is a new baseline file (a new ratchet).

The domain rules' baseline is read that way too, its lines one metric, except for the record lines
(app-exported-record) of each group of packages the change moved .go files between (git's renames since the merge
base), held as archguard's TestDomainLayers holds them (#23961): together, a count line's count and one for each
allowance, they may rise by the records the moves exported less those they unexported, and no more; and the records
the merge's code counts in those packages may not pass the base's count and that carry, so a record no move exported
fails even where the base's lines had room left. Their allowances are the base's, or ones a move carried to another
package of the group: none is new, and none is there twice. A group's fall gives room to new lines as any fall does.
This clone's archguard counts it all, never the change's own code: the moved packages' .go files at the base and as the
merge leaves them go to a temporary directory, and `go test -run '^TestDomainCarry$' ./internal/archguard/ -args
-domain-carry <dir>` runs in this clone's server/ (seconds once Go's build cache holds archguard's tests). Go runs only
when such a record line rises or appears; without Go, when the run fails (a baseline that TestDomainLayers would fail
as it reads, a repeated line say, fails it), or when a .go file of those packages has a tab or newline in its name,
the check cannot run (exit 2).

scripts/hooks/merge-pr.sh runs it before merging, with its trusted copy of this script and of the ratchets:

  python3 scripts/ci/changed_ratchets.py --base <base sha> --head <head sha> [--root <repository>]

Exit codes: 0 the merge adds no ratchet failure, 1 it adds one (a line per file), 2 the check could not run.
"""
import argparse
from collections import Counter
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _proc  # noqa: E402
import sleep_ratchet  # noqa: E402
import web_font_ratchet  # noqa: E402
import everyday_copy_ratchet  # noqa: E402
import docs_english_ratchet  # noqa: E402
import wire_types_ratchet  # noqa: E402
import ui_placement_ratchet as placement
from ui_governance import (budgets, discovery, gates, integrity, native_host_guard, pages, policy,
                           registry, slots, system_surfaces, web_host_guard)

GIT_TIMEOUT = 120  # seconds for one git command; a large change lists and reads its files in a few
LS_TREE_CHUNK = 500  # paths per git ls-tree call, well under any command-line limit
CAT_FILE_CHUNK = 500  # blobs per git cat-file --batch call, so a large diff never waits on one cold batch
CONFLICT = object()  # a file the two sides change in ways a merge cannot combine
# Literal paths, a package subtree and the placement script family. The trusted
# checker reads this declaration from the proposed version without importing it.
UI_GUARDS = {
    "scripts/ci/changed_ratchets.py", "scripts/ci/ui_governance/", "scripts/ci/ui_placement_",
    "scripts/ci/ratchet_base.py", "scripts/ci/guards.sh", "scripts/hooks/merge-pr.sh",
    "scripts/test/core_paths.py", "scripts/test/module_classification.py",
    "scripts/operations/pr_watch_verify.py", "scripts/operations/pr_watch_review.py",
    ".github/workflows/ui-governance.yml", ".claude/skills/pr-review-merge-loop/SKILL.md",
    "spec/ui-governance/slots.json", "spec/ui-governance/page-exemptions.json",
    "spec/ui-governance/parent-gates.json", "spec/ui-governance/region-budgets.json",
}


class CheckError(Exception):
    """The check could not be run: git failed, or a baseline is malformed."""


class Ratchet:
    """One per-file ratchet: which files it counts, how, its baseline, and its own messages."""

    def __init__(self, name, baseline, covers, count, parse, violations, errors, decode, raised=None):
        self.name = name
        self.baseline = baseline
        self.covers = covers
        self.count = count
        self.parse = parse
        self.violations = violations
        self.errors = errors
        self.decode = decode
        self.raised = raised


def _sleep_covers(path):
    """The files sleep_ratchet.scan counts: _test.go files under its roots, outside .git directories."""
    parts = path.split("/")
    return (any(path.startswith(root + "/") for root in sleep_ratchet.ROOTS) and parts[-1].endswith("_test.go")
            and ".git" not in parts[:-1])


def _font_covers(path):
    """The files web_font_ratchet.scan counts: sources under web/src, tests and node_modules excluded."""
    parts = path.split("/")
    return (path.startswith(web_font_ratchet.SOURCE + "/") and os.path.splitext(path)[1] in web_font_ratchet.SUFFIXES
            and not web_font_ratchet.is_test(parts[-1]) and "node_modules" not in parts)


def _docs_covers(path):
    """The files docs_english_ratchet.scan counts: Markdown under docs/, docs/archive/ left out."""
    return docs_english_ratchet.covers(path)


def _copy_covers(path):
    """The files everyday_copy_ratchet.scan counts: everyday web sources and locale values, with its explicit allowlist."""
    return everyday_copy_ratchet.covers(path)


RATCHETS = (
    Ratchet("fixed sleeps", sleep_ratchet.BASELINE_REL, _sleep_covers, sleep_ratchet.count_sleeps,
            sleep_ratchet.parse_baseline, sleep_ratchet.count_violations, sleep_ratchet.SleepError,
            lambda data: data.decode("utf-8", "backslashreplace"), raised=sleep_ratchet.raised_against),
    # The font ratchet has no never-raise check against an earlier commit, so none is applied here either.
    Ratchet("web font sizes", web_font_ratchet.BASELINE_REL, _font_covers, web_font_ratchet.count_sizes,
            web_font_ratchet.parse_baseline, web_font_ratchet.violations, web_font_ratchet.FontError,
            lambda data: data.decode("utf-8", "replace")),
    Ratchet("everyday web copy", everyday_copy_ratchet.BASELINE_REL, _copy_covers,
            everyday_copy_ratchet.count_findings, everyday_copy_ratchet.parse_baseline,
            everyday_copy_ratchet.violations, everyday_copy_ratchet.CopyError,
            lambda data: data.decode("utf-8", "replace"), raised=everyday_copy_ratchet.raised_against),
    # Docs are English only (#23256): a doc the change leaves with more CJK lines than its baseline is refused. The
    # baseline itself never rising is the generic baseline check below (baseline_raises).
    Ratchet("docs English only", docs_english_ratchet.BASELINE_REL, _docs_covers, docs_english_ratchet.count_lines,
            docs_english_ratchet.parse_baseline, docs_english_ratchet.violations, docs_english_ratchet.DocsEnglishError,
            lambda data: data.decode("utf-8", "replace")),
)


class Repository:
    """Read-only Git access: changed paths, blobs and three-way merges of single files."""

    def __init__(self, root):
        self.root = str(root)
        self.cache = {}
        self.symlinks = set()

    def run(self, args, data=None):
        try:
            result = subprocess.run(["git", "-C", self.root] + args, input=data, capture_output=True,
                                    timeout=GIT_TIMEOUT)
        except subprocess.TimeoutExpired:
            raise CheckError("changed ratchets: git {0} timed out".format(" ".join(args[:3])))
        if result.returncode:
            detail = result.stderr.decode("utf-8", "replace").strip()
            raise CheckError("changed ratchets: git {0} failed{1}".format(" ".join(args[:3]),
                                                                           ": " + detail if detail else ""))
        return result.stdout

    def commit(self, rev):
        return self.run(["rev-parse", "--verify", "--quiet", "--end-of-options", rev + "^{commit}"]).decode().strip()

    def merge_base(self, base, head):
        return self.run(["merge-base", base, head]).decode().strip()

    def changed(self, old, new):
        """Paths that differ between two commits, each side of a rename on its own."""
        out = self.run(["diff", "--name-only", "--no-renames", "-z", old, new, "--"])
        return [name for name in out.decode("utf-8", "surrogateescape").split("\0") if name]

    def renames(self, old, new, under=None):
        """{new path: old path} for the files git's rename detection sees as moved between two commits. -l0 removes
        git's rename-pairing limit, so a large diff cannot silently truncate moves (move-smuggling checks and
        TestDomainLayers read every move); with under (a directory), only paths there are returned."""
        args = ["diff", "--name-status", "-M", "-l0", "-z", old, new, "--"]
        if under is not None:
            args.append(under)
        out = self.run(args)
        fields = out.decode("utf-8", "surrogateescape").split("\0")
        moved, at = {}, 0
        while at < len(fields) and fields[at]:
            if fields[at].startswith(("R", "C")):
                if fields[at].startswith("R"):
                    moved[fields[at + 2]] = fields[at + 1]
                at += 3
            else:
                at += 2
        return moved

    def blobs(self, rev, paths):
        """{path: bytes} for the paths that are files at rev; a path that is absent or not a file is missing."""
        wanted = [path for path in paths if (rev, path) not in self.cache]
        oids = {}
        for start in range(0, len(wanted), LS_TREE_CHUNK):
            chunk = wanted[start:start + LS_TREE_CHUNK]
            out = self.run(["ls-tree", "-r", "-z", "--full-tree", rev, "--"] + chunk)
            for record in out.decode("utf-8", "surrogateescape").split("\0"):
                if not record:
                    continue
                meta, path = record.split("\t", 1)
                mode, kind, oid = meta.split(" ")
                if mode == "120000":
                    self.symlinks.add((rev, path))
                if kind == "blob":
                    oids[path] = oid
        if oids:
            contents = self._cat(list(oids.values()))
            for path, oid in oids.items():
                self.cache[(rev, path)] = contents[oid]
        for path in wanted:
            self.cache.setdefault((rev, path), None)
        return {path: self.cache[(rev, path)] for path in paths if self.cache[(rev, path)] is not None}

    def files_in(self, rev, dirs):
        """The paths of the files directly in each of dirs (directories from the repository's root) at rev."""
        found = []
        for start in range(0, len(dirs), LS_TREE_CHUNK):
            chunk = [d + "/" for d in dirs[start:start + LS_TREE_CHUNK]]
            out = self.run(["ls-tree", "-z", "--full-tree", rev, "--"] + chunk)
            for record in out.decode("utf-8", "surrogateescape").split("\0"):
                if record:
                    meta, path = record.split("\t", 1)
                    if meta.split(" ")[1] == "blob":
                        found.append(path)
        return found

    def tree_entries(self, rev, prefix):
        """Every blob-kind entry under a directory prefix ending in "/" at rev as {path: (mode, oid)}; empty when the
        prefix is absent. ls-tree reads tree objects only, so a blob:none clone never downloads file contents here."""
        out = self.run(["ls-tree", "-r", "-z", "--full-tree", rev, "--", prefix])
        entries = {}
        for record in out.decode("utf-8", "surrogateescape").split("\0"):
            if not record:
                continue
            meta, path = record.split("\t", 1)
            mode, kind, oid = meta.split(" ")
            if kind == "blob":
                entries[path] = (mode, oid)
                if mode == "120000":
                    self.symlinks.add((rev, path))
        return entries

    def tree_states(self, rev, paths):
        """{path: (mode, oid)} for the blob-kind entries among paths at rev, in chunks. Metadata only: no cat-file and
        no blob download, which lets merge survival and symlink mode be decided tree-level."""
        found = {}
        wanted = list(paths)
        for start in range(0, len(wanted), LS_TREE_CHUNK):
            chunk = wanted[start:start + LS_TREE_CHUNK]
            out = self.run(["ls-tree", "-r", "-z", "--full-tree", rev, "--"] + chunk)
            for record in out.decode("utf-8", "surrogateescape").split("\0"):
                if not record:
                    continue
                meta, path = record.split("\t", 1)
                mode, kind, oid = meta.split(" ")
                if kind == "blob":
                    found[path] = (mode, oid)
                    if mode == "120000":
                        self.symlinks.add((rev, path))
        return found

    def _cat(self, oids):
        """{oid: bytes} through git cat-file --batch calls in fixed-size chunks."""
        unique = list(dict.fromkeys(oids))
        contents = {}
        for start in range(0, len(unique), CAT_FILE_CHUNK):
            chunk = unique[start:start + CAT_FILE_CHUNK]
            out = self.run(["cat-file", "--batch"], data="".join(oid + "\n" for oid in chunk).encode())
            at = 0
            for oid in chunk:
                end = out.index(b"\n", at)
                header = out[at:end].split()
                if len(header) != 3 or header[1] != b"blob":
                    raise CheckError("changed ratchets: git cat-file could not read blob {0}".format(oid))
                size = int(header[2])
                contents[oid] = out[end + 1:end + 1 + size]
                at = end + 1 + size + 1  # the content, then the newline cat-file adds after it
        return contents

    def merged(self, path, ancestor, ours, theirs):
        """The file as the merge leaves it: bytes, None when the merge removes it, or CONFLICT."""
        if ours == theirs or ancestor == theirs:
            return ours
        if ancestor == ours:
            return theirs
        if None in (ancestor, ours, theirs):
            return CONFLICT  # added on both sides, or changed on one and removed on the other
        with tempfile.TemporaryDirectory(prefix="changed-ratchets-") as temp:
            names = []
            for label, data in (("ours", ours), ("base", ancestor), ("theirs", theirs)):
                name = os.path.join(temp, label)
                with open(name, "wb") as out:
                    out.write(data)
                names.append(name)
            try:
                result = subprocess.run(["git", "merge-file", "-p", "--quiet"] + names, capture_output=True,
                                        timeout=GIT_TIMEOUT)
            except subprocess.TimeoutExpired:
                raise CheckError("changed ratchets: git merge-file timed out on " + path)
        # The exit status is the number of conflicts; a negative one (shown as 255 or more) is an error.
        if result.returncode == 0:
            return result.stdout
        if 0 < result.returncode < 128:
            return CONFLICT
        raise CheckError("changed ratchets: git merge-file failed on {0}: {1}".format(
            path, result.stderr.decode("utf-8", "replace").strip()))


class Change:
    """A head to merge onto a base, with the paths each side changed since their merge base."""

    def __init__(self, repo, base, head):
        self.repo = repo
        self.base = repo.commit(base)
        self.head = repo.commit(head)
        self.ancestor = repo.merge_base(self.base, self.head)
        self.touched = repo.changed(self.ancestor, self.head)
        self.moved_on = set(repo.changed(self.ancestor, self.base))

    def as_merged(self, paths):
        """{path: bytes, None or CONFLICT} for each path, as the merge of head onto base leaves it."""
        theirs = self.repo.blobs(self.head, paths)
        ours = self.repo.blobs(self.base, paths)
        both = [path for path in paths if path in self.moved_on]
        ancestor = self.repo.blobs(self.ancestor, both)
        result = {}
        for path in paths:
            if path in self.moved_on:
                result[path] = self.repo.merged(path, ancestor.get(path), ours.get(path), theirs.get(path))
            else:
                result[path] = theirs.get(path)
        return result


def worse(got, allowed, base_got, base_allowed):
    """Whether a file ends further above its baseline than the base has it. Under the baseline is never worse."""
    delta, base_delta = got - allowed, base_got - base_allowed
    return delta > max(base_delta, 0)


def ratchet_failures(change, ratchet, *, advisory=False):
    """(failure lines, notes) for one ratchet on the files the change touches and the entries it edits."""
    rel = ratchet.baseline
    base_text = change.repo.blobs(change.base, [rel]).get(rel)
    if base_text is None:
        return [], []  # the base has no such ratchet
    merged_text = change.as_merged([rel])[rel]
    if merged_text is CONFLICT:
        return [], ["{0}: conflicts with the base; {1} not checked".format(rel, ratchet.name)]
    if merged_text is None:
        return ["{0}: the merge removes the {1} baseline".format(rel, ratchet.name)], []
    try:
        base_counts = ratchet.parse(ratchet.decode(base_text), change.base[:12] + ":" + rel)
        merged_counts = ratchet.parse(ratchet.decode(merged_text), "the merge's " + rel)
        texts = change.repo.blobs(change.head, [rel])
        head_counts = ratchet.parse(ratchet.decode(texts[rel]), change.head[:12] + ":" + rel) if rel in texts else {}
        texts = change.repo.blobs(change.ancestor, [rel])
        ancestor_counts = (ratchet.parse(ratchet.decode(texts[rel]), change.ancestor[:12] + ":" + rel)
                           if rel in texts else {})
    except ratchet.errors as error:
        raise CheckError(str(error))
    edited = {path for path in set(head_counts) | set(ancestor_counts)
              if head_counts.get(path, 0) != ancestor_counts.get(path, 0)}
    paths = sorted({path for path in change.touched if ratchet.covers(path)} | edited)
    merged = change.as_merged(paths)
    base_files = change.repo.blobs(change.base, paths)
    failures, notes = [], []
    for path in paths:
        text = merged[path]
        if text is CONFLICT:
            notes.append("{0}: conflicts with the base; {1} not checked".format(path, ratchet.name))
            continue
        counted = ratchet.covers(path)
        got = ratchet.count(ratchet.decode(text)) if counted and text is not None else 0
        allowed = merged_counts.get(path, 0)
        base_got = ratchet.count(ratchet.decode(base_files[path])) if counted and path in base_files else 0
        if worse(got, allowed, base_got, base_counts.get(path, 0)):
            (notes if advisory else failures).extend(ratchet.violations({path: got}, {path: allowed}))
    if ratchet.raised:
        current = {path: merged_counts[path] for path in sorted(edited) if path in merged_counts}
        # A file the change only moved keeps the entry it had (sleep_ratchet.carry_renames): moving is no raise.
        moved = {new: old for new, old in change.repo.renames(change.base, change.head).items()
                 if ratchet.covers(new) and ratchet.covers(old)}
        failures.extend(ratchet.raised(current, sleep_ratchet.carry_renames(base_counts, moved), change.base[:12]))
    return failures, notes


def global_failures(change):
    """Failure lines for the wire types baseline: a global count baseline has no files to count here (the counter
    needs Go), so the merge is held to what it can check from Git alone, that the baseline never rises."""
    rel = wire_types_ratchet.BASELINE_REL
    base_text = change.repo.blobs(change.base, [rel]).get(rel)
    if base_text is None or rel not in change.touched:
        return [], []
    merged = change.as_merged([rel])[rel]
    if merged is CONFLICT:
        return [], ["{0}: conflicts with the base; wire types not checked".format(rel)]
    if merged is None:
        return ["{0}: the merge removes the wire types baseline".format(rel)], []
    try:
        previous = wire_types_ratchet.parse_baseline(base_text.decode("utf-8"), change.base[:12] + ":" + rel)
        candidate = wire_types_ratchet.parse_baseline(merged.decode("utf-8"), "the merge's " + rel)
    except wire_types_ratchet.WireTypesError as error:
        raise CheckError(str(error))
    return (wire_types_ratchet.raised_against(candidate[0], previous[0], change.base[:12], candidate[2], previous[2])
            + wire_types_ratchet.exceptions_grow(candidate[0], candidate[1], previous[0], previous[1], change.base[:12])), []


def ui_merged(change, paths):
    merged = {}
    for path, data in change.as_merged(sorted(paths)).items():
        if data is CONFLICT:
            if (path.endswith(".go") and path not in placement.parity.SOURCES and not placement.parity.catalog_source(path)):
                versions = (change.repo.blobs(rev, [path]).get(path, b"") for rev in
                            (change.base, change.head, change.ancestor))
                if not any(placement.has_legacy_placement(text.decode("utf-8")) for text in versions):
                    continue
            raise CheckError(f"{path}: conflicts with the base; resolve the conflict and retry Core UI Governance")
        merged[path] = data
    return merged


def ui_registry_failures(change, before, changed):
    failures = [f"{path}: build-time UI governance data cannot enter Web"
                for path, data in changed.items() if data and
                registry.web_references(data) - registry.web_references(before.get(path, b""))]
    settings = {registry.SETTINGS, registry.COMPAT}
    try:
        if settings.intersection(changed):
            files = ui_merged(change, settings)
            registry.categories({path: placement.source_without_comments(data.decode()) for path, data in files.items()})
        if placement.parity.WEB in changed:
            registry.navigation(changed[placement.parity.WEB].decode())
        if registry.PROJECTIONS in change.touched or any(placement.parity.catalog_source(p) for p in change.touched):
            catalog = change.repo.files_in(change.base, [placement.parity.CATALOG.rstrip("/")])
            paths = {p for p in catalog + change.touched if placement.parity.catalog_source(p)}
            files = ui_merged(change, paths | {registry.PROJECTIONS})
            registry.placements({path: data.decode() for path, data in files.items() if data is not None})
    except (ValueError, re.error) as error:
        failures.append(f"UI governance registry: {error}")
    except (KeyError, IndexError, TypeError, AttributeError) as error:
        raise CheckError(f"UI governance registry: cannot verify inputs ({error}); correct them and retry") from error
    return failures


def ui_move_failures(change, moves, owners):
    """Both paths must describe a single physical move under the trusted ownership rules."""
    failures = []
    for old, new in moves.items():
        if (change.base, old) in change.repo.symlinks or (change.head, new) in change.repo.symlinks:
            failures.append(f"{slots.PATH}: migration {old} -> {new} requires regular files")
        if owners.internal(old) != owners.internal(new):
            failures.append(f"{slots.PATH}: migration changes ownership of {old} at {new}")
        # These guards select special behavior by literal path even after a move record expires.
        if old in (native_host_guard.STATUS_MENU, native_host_guard.INDEX, native_host_guard.CONVERSATION,
                   native_host_guard.COMPOSER, native_host_guard.AGENT_MENU, "browser-extension/popup.js",
                   "browser-extension/lib/storage.js", "desktop/src/main.ts") or (
                old.startswith("apple/Mac/") != new.startswith("apple/Mac/")):
            failures.append(f"{old}: update the path-specific host guard before moving this source")
    return failures


def tree_merge_status(ancestor, base, head, main_changed):
    """Survival/conflict of one path in the three-way merge, decided from tree metadata only.

    Entries are ``(mode, oid)`` or None when the path is absent. Blob OIDs identify
    contents, so comparing them reproduces Repository.merged's early returns without
    reading a single blob. Returns ``(survives, conflict)``: a conflict means one side
    deleted while the other changed, or both sides added different contents; the
    content merge must run and the UI gate reports it.
    """
    if not main_changed:
        return head is not None, False

    def content(entry):
        return None if entry is None else entry[1]

    if content(base) == content(head) or content(ancestor) == content(head):
        return base is not None, False
    if content(ancestor) == content(base):
        return head is not None, False
    if ancestor is None or base is None or head is None:
        return False, True
    # All three sides exist and differ: git merge-file decides the text merge, and
    # the path survives either way; its bytes are read only when the gate audits it.
    return True, False


def ui_pages(change, inputs, catalogs, failures):
    """New audits cover only files this change touches or newly brings under exemption.

    Both exact ``pages`` records and directory ``page_roots`` are trusted only per file, where the base
    (prior) and the merge (current) resolve the same exemption. A root added or broadened in this PR
    therefore cannot self-exempt the files the PR touches; those stay governed until a later PR.

    A root trusted in the base may absorb genuinely new business page files, but an existing source
    moved into it from outside is rename smuggling and is refused. Enumeration and survival are
    merge-aware at tree level (ls-tree mode/OID, no blob downloads): a file main deleted while the PR
    was in flight is absent from the merge and must not become a missing-page failure for an unrelated
    PR. Trusted, untouched files need no content read -- the tree checks confirm they survive as
    regular, non-protected files, and the PR that last changed their content already audited it.
    """
    hosts = set().union(*(catalog.source_paths for catalog in catalogs))
    base_text = inputs[pages.PATH] if pages.PATH in inputs else None
    prior = pages.parse(base_text, catalogs[0].source_paths) if base_text is not None else pages.Policy()
    data = ui_merged(change, [pages.PATH])[pages.PATH]
    if data is None:
        if base_text is not None:
            failures.append(f"{pages.PATH}: cannot remove the page manifest")
        return set()
    current = pages.parse(data, hosts)
    # Expand the current roots from tree metadata (mode + OID only). ls-tree reads tree objects, never
    # blob contents, so an unrelated PR does not download the trusted tree's hundreds of page sources
    # through cat-file in a blob:none partial clone (#34281). The head and base trees are unioned
    # because the PR head may predate a main-side delete or rename.
    candidates = set(current)
    root_sources = set()
    for root in current.roots:
        suffixes = pages.SUFFIXES.get(root.client, ())
        head_entries = change.repo.tree_entries(change.head, root.root)
        base_entries = change.repo.tree_entries(change.base, root.root)
        for path in set(head_entries) | set(base_entries):
            if not path.endswith(suffixes) or not slots.valid_source(path):
                continue
            root_sources.add(path)
            if root.covers(path):
                candidates.add(path)
    universe = candidates | root_sources
    # Tree-level three-way resolution for every candidate and root member: survival and symlink mode
    # come from OID/mode, with zero blob reads.
    trees = {rev: change.repo.tree_states(rev, universe)
             for rev in {change.ancestor, change.base, change.head}}
    status = {path: tree_merge_status(trees[change.ancestor].get(path), trees[change.base].get(path),
                                      trees[change.head].get(path), path in change.moved_on)
              for path in universe}
    # Read merged contents only for files that need a content audit or a real merge: files this PR
    # touches in the exemption universe (the PR owns their merge/conflict), and files the current
    # policy newly covers but the prior one did not. Trusted untouched files are deliberately absent.
    content_paths = {path for path in universe if path in change.touched}
    content_paths |= {path for path in candidates if status[path][0] and not prior.covers(path)}
    content_paths |= {path for path, (_, conflict) in status.items() if conflict}
    merged = ui_merged(change, sorted(content_paths)) if content_paths else {}
    # Protected names (NavigationBar, index, app, ...) must be explicitly excluded, never auto-covered.
    surviving = {path for path in universe if status[path][0]}
    pages.reject_protected_root_members(current.roots, surviving)
    # An existing managed source moved into a root would launder its audit in the same PR. Git rename
    # detection pairs the move; genuinely new files have no old path. Only a destination the trusted
    # prior root actually covers can newly gain an exemption; a source already prior-covered is fine.
    smuggled = set()
    for new, old in change.repo.renames(change.ancestor, change.head).items():
        trusted_root = next((root for root in prior.roots if root.covers(new)
                             and new.endswith(pages.SUFFIXES.get(root.client, ()))
                             and slots.valid_source(new)), None)
        if trusted_root is None or prior.covers(old):
            continue
        smuggled.add(new)
        failures.append(
            f"{pages.PATH}: {old} -> {new}: an existing source moved into trusted page_root "
            f"{trusted_root.root!r} cannot gain a directory exemption in the same change; land the "
            "root first and move or audit the source in a separate change")
    for path in sorted(candidates):
        survives, _ = status[path]
        head_entry = trees[change.head].get(path)
        base_entry = trees[change.base].get(path)
        is_symlink = ((head_entry is not None and head_entry[0] == "120000")
                      or (base_entry is not None and base_entry[0] == "120000"))
        if is_symlink:
            failures.append(f"{pages.PATH}: expected a regular file at {path}")
        elif not survives and path not in current:
            # The merge removed this root-discovered file (a main-side delete/rename the PR did not
            # restore): nothing remains to audit and an untouched PR must not be blamed.
            continue
        elif not prior.covers(path) and path in change.touched:
            failures.append(f"{pages.PATH}: audit {path} separately from source changes")
        elif survives and prior.covers(path) and path not in change.touched:
            # Trusted in the base and untouched by this PR: tree-level survival, regular-file mode
            # and protected-name checks already ran, so its blob is never read again.
            continue
        else:
            # A surviving audited path has its merged bytes; an exact page record the merge removed
            # reports the same missing/empty error as reading a None source, without fetching a stale
            # head blob the merge discards.
            source = merged.get(path)
            pages.check_source(path, source if source is not None else b"")
    # The trusted exemption is the intersection of the two policies over concrete files that survive
    # the merge; a path the merge removes has nothing left to exempt.
    return {path for path in candidates
            if status[path][0] and prior.covers(path) and current.covers(path)
            and path not in smuggled}


def system_surface_failures(change):
    def relevant(path):
        return discovery.system_manifest(path) or discovery.android_xml(path)

    paths = {p for p in change.touched if relevant(p)}
    if not paths:
        return []
    # Either side of a manifest binding can change alone. Only look up XML
    # resources within the affected Android source set.
    roots = {p.partition("/src/main/")[0] + "/src/main" if p.startswith("android/") else p.partition("/")[0]
             for p in paths}
    names = change.repo.run(["ls-tree", "-r", "-z", "--name-only", change.base, "--", *sorted(roots)])
    paths.update(p for p in names.decode("utf-8", "surrogateescape").split("\0") if relevant(p))
    before = change.repo.blobs(change.base, sorted(paths))
    after = ui_merged(change, paths)
    try:
        return system_surfaces.failures(before, after)
    except (ValueError, KeyError, TypeError, AttributeError) as error:
        raise CheckError(f"Core UI Governance: cannot verify native system declarations ({error})") from error


def shell_rename_map(change, moves, exempt):
    """Unified old->new move table for path-normalized comparison.

    The trusted slots migrations are authoritative. Git rename detection fills in ordinary core
    shell files that were pure ``git mv`` moves but are not registered hosts. A git pair is only
    accepted when both endpoints are governed Web shell sources outside the page-exemption boundary:
    pairing must never launder a move into (or out of) an exempt page, and the page policy already
    refuses a shell source moved into a trusted page root.
    """
    unified = dict(moves)
    for new, old in change.repo.renames(change.ancestor, change.head).items():
        if old in unified or new in unified.values():
            continue
        if not (old.startswith("web/src/") and new.startswith("web/src/")):
            continue
        if not (old.endswith(web_host_guard.EXTENSIONS) and new.endswith(web_host_guard.EXTENSIONS)):
            continue
        if old in exempt or new in exempt:
            continue
        unified[old] = new
    return unified


def ui_governance_failures(change):
    web = {path for path in change.touched if path.startswith("web/src/")}
    clients = {path for path in change.touched if discovery.production(path) and not discovery.system_manifest(path)}
    paths = web | clients
    changed = ui_merged(change, paths) if paths else {}
    before = change.repo.blobs(change.base, paths) if paths else {}
    failures = system_surface_failures(change)
    failures.extend(ui_registry_failures(change, before, {p: changed[p] for p in web}))
    if not clients and not {slots.PATH, pages.PATH}.intersection(change.touched):
        placement_errors, notes = ui_placement_failures(change)
        return failures + placement_errors, notes
    try:
        # The workflow checks a sparse merge tree. Read policy data from the
        # trusted Git base so changing ownership cannot exempt the same diff.
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH, discovery.CLASSIFICATION])
        if not inputs.get(slots.PATH):
            raise CheckError(f"{slots.PATH}: missing base catalog; restore it and retry")
        candidate = ui_merged(change, [slots.PATH])[slots.PATH] if slots.PATH in change.touched else None
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        if slots.PATH in change.touched:
            if candidate is None:
                failures.append(f"{slots.PATH}: cannot remove the shared slot catalog")
            else:
                catalogs.append(slots.Catalog(candidate))

        exempt = ui_pages(change, inputs, catalogs, failures)
        owners = discovery.Ownership(inputs.get(discovery.CLASSIFICATION, b"").decode(), exempt)
        moves = catalogs[-1].moves_from(catalogs[0])
        placement_errors, notes = ui_placement_failures(change, migrating=bool(moves))
        failures.extend(placement_errors)

        # Only new registrations and edited hosts need a lookup in the merged tree.
        touched = set(change.touched)
        paths = catalogs[-1].source_paths
        sources = (paths - catalogs[0].source_paths) | (paths & touched)
        invalid = {path for path in sources if not slots.valid_source(path)}
        live = ui_merged(change, sources - invalid)
        missing = [path for path, data in live.items() if not data or not data.strip()]
        if invalid or missing:
            failures.extend(f"{slots.PATH}: invalid slot source path {path!r}" for path in sorted(invalid))
            failures.extend(f"{path}: missing or empty slot source in the merge" for path in missing)
            return failures, notes

        if len(catalogs) == 2:
            # A catalog-only redirect may leave one endpoint untouched. Check both sides in Git.
            endpoints = (moves.keys() & catalogs[0].source_paths) | set(moves.values())
            untouched = endpoints - touched
            if untouched:
                before.update(change.repo.blobs(change.base, sorted(untouched)))
                changed.update(ui_merged(change, untouched))
            # A retirement record must prove its owning source is gone in the merge. Fetch every
            # newly retired path on both sides so losses() can tell deletion (None) from absent input.
            retired_paths = set(catalogs[-1].retirements_from(catalogs[0]))
            if retired_paths:
                before.update(change.repo.blobs(change.base, sorted(retired_paths)))
                changed.update(ui_merged(change, sorted(retired_paths)))
            failures.extend(catalogs[0].losses(catalogs[1], before=before, after=changed))
            failures.extend(ui_move_failures(change, moves, owners))
            if moves and failures:
                return failures, notes

        # Check both graphs against the same pair of snapshots. A PR cannot
        # erase a boundary or defer enforcement of a new one to the next PR.
        core = clients - moves.keys() - exempt
        rename_map = shell_rename_map(change, moves, exempt)
        canon = None
        if rename_map:
            # Tree metadata only: the union of the two sides' Web modules lets relative specifiers
            # resolve to the real destination even when a pass labels content with its alias.
            known = set()
            for rev in (change.base, change.head):
                known.update(change.repo.tree_entries(rev, "web/src/").keys())
            canon = web_host_guard.PathCanon(rename_map, known)
        for i, catalog in enumerate(catalogs):
            # Compare the same two blobs under each catalog's own spelling of the host.
            moved = {new if i else old: (before[old], live[new]) for old, new in moves.items()}
            covered = (catalog.roles.keys() & touched) | moved.keys()
            targets = covered | (core if i == len(catalogs) - 1 else set())
            native = {p for p in targets if slots.native_source(p) or discovery.loom_screen(p)}
            if native or catalog.native_paths.intersection(change.touched):
                failures.extend(native_host_guard.check(change, catalog, native, moved=moved))
            # The two category tables are compared structurally by ui_registry_failures.
            scripts = {p for p in targets if p.endswith(discovery.SCRIPTS) and not slots.native_source(p) and
                       p not in (registry.COMPAT, registry.SETTINGS) and
                       (p in covered or web_host_guard.signals(p, before.get(p)) or web_host_guard.signals(p, changed.get(p)))}
            # A page exemption covers its body only. Global mounts still belong to the shell.
            if i == len(catalogs) - 1:
                scripts.update(p for p in exempt & web if p in clients)
            exact = catalog.web and web_host_guard.relevant(before, changed, catalog.web)
            if scripts or exact:
                failures.extend(web_host_guard.check(change, catalog.web or {}, scripts, owners, catalog,
                                                     exact=exact, extended=bool(i), moves=moves, canon=canon))
        for path in sorted(core):
            if path.endswith((".html", ".xml", ".json")):
                source = moved[path][0] if path in moved else before.get(path, b"")
                old = discovery.system_entries(path, source.decode())
                new = discovery.system_entries(path, (changed[path] or b"").decode())
                if path in moved and old != new:
                    failures.append(f"{path}: migration changes system entries")
                failures.extend(f"{path}: new system entry {entry}" for entry in new - old)
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        raise CheckError(f"Core UI Governance: cannot verify hosts ({error}); correct the inputs and retry") from error
    return list(dict.fromkeys(failures)), notes


def ui_parity_failures(change, migrating):
    """Read both sides of the placement contract from the candidate merge, not the checkout."""
    parity = placement.parity
    tree = change.repo.run(["ls-tree", "-r", "--name-only", "-z", change.base, "--", parity.WEB_VIEWS, parity.CATALOG])
    candidates = tree.decode("utf-8", "surrogateescape").split("\0") + change.touched
    bindings = {path for path in candidates if parity.web_binding(path) or parity.catalog_source(path)}
    paths = parity.SOURCES | bindings | {budgets.PATH}
    merged = ui_merged(change, paths)
    base = change.repo.blobs(change.base, paths)
    missing = parity.SOURCES - base.keys()
    if missing:
        raise CheckError(f"{min(missing)}: missing base UI placement registry; restore it and retry")
    removed = [f"{path}: the merge removes a required UI placement registry" for path in sorted(parity.SOURCES)
               if merged[path] is None]
    if removed:
        return removed

    def snapshot(files):
        return parity.snapshot({path: data.decode("utf-8") for path, data in files.items() if data is not None})

    before, after = snapshot(base), snapshot(merged)
    problems = Counter(after.problems) - Counter(before.problems)
    # Region pinned budgets are trusted-base only for the allow/graduation rules; the candidate table is used
    # solely for completeness/truthfulness of the manifest this change proposes.
    base_budgets = budgets.parse(change.repo.blobs(change.base, [budgets.PATH]).get(budgets.PATH))
    candidate_budgets = budgets.parse(merged.get(budgets.PATH))
    # Parent gates: the binding may be the change's own, but whether the gate is off by default is read from the
    # trusted base features.yaml / opt-in module list (gates.py). A graduation transition is reported separately.
    gate_context = gates.context_from_change(change)
    gate_evaluation = gates.evaluate(*gate_context)
    failures = list(problems.elements()) + policy.failures(before.defaults, after.defaults, gate_evaluation,
                                                           base_budgets)
    failures.extend(gate_evaluation.problems)
    # Graduation is exempt only by a fitting trusted-base pinned budget; the caller passes the base copy.
    failures.extend(gates.graduation_failures(gate_evaluation.graduations, after.defaults, base_budgets))
    # The proposed budget manifest must cover every pinned region/scope in the merged tree and never under-count it.
    failures.extend(budgets.coverage_problems(candidate_budgets, after.defaults))
    # Its base->head diff must not raise/freeze-high-density or reserve unearned headroom for a new high-density row or
    # scope; the merged defaults supply the actual pinned count for the zero-free-slot rule.
    failures.extend(budgets.change_problems(base_budgets, candidate_budgets, after.defaults))
    if migrating:
        for key in sorted(before.defaults.keys() | after.defaults.keys()):
            if before.defaults.get(key) != after.defaults.get(key):
                failures.append(f"{key}: migration changes placement support, default or protection")
    return failures


def ui_placement_failures(change, *, migrating=False):
    """Check the merged config and sources with the trusted UI placement counter."""
    parity = placement.parity
    prefixes = tuple(path for path in UI_GUARDS if path.endswith(("/", "_")))
    guards = {p for p in change.touched if p in UI_GUARDS or p.startswith(prefixes)}
    # The two manifests have dedicated structural and liveness checks above.
    check_parity = bool(guards - {slots.PATH, pages.PATH, placement.BASELINE_REL}) or any(
        path in parity.SOURCES or parity.web_binding(path) or parity.catalog_source(path) for path in change.touched)
    baseline = placement.BASELINE_REL
    legacy = {path for path in change.touched if placement.legacy_source(path)}
    # A feature-stage flip, a parent-gate binding edit or an OptInModules() change must run the graduation gate even
    # when no placement source changed: graduating a gate is itself the exposure decision the gate exists to catch.
    gate_inputs = {gates.PATH, gates.FEATURES_PATH, gates.MODAPI_PATH} & set(change.touched)
    if not check_parity and not legacy and not guards and not gate_inputs:
        return [], []
    original = change.repo.blobs(change.base, [baseline])
    if baseline not in original:
        raise CheckError(f"{baseline}: missing base UI placement configuration; restore it and retry")
    config = ui_merged(change, {baseline} | guards)
    missing = [path for path, data in config.items()
               if data is None or not data.strip()
               or (change.head, path) in change.repo.symlinks]
    if missing:
        return [f"{path}: the merge removes UI placement configuration or a guard" for path in missing], []
    try:
        if guards:
            print("Core UI Governance: checking guard edits with trusted rules: " + ", ".join(sorted(guards)))
        if budgets.PATH in guards:
            # Show the manifest's base->head diff; the objective diff rules (high-density freeze, low cap, and the
            # zero-headroom check against merged counts) run in ui_parity_failures, which has the merged defaults.
            base_budget_rows = budgets.parse(change.repo.blobs(change.base, [budgets.PATH]).get(budgets.PATH))
            candidate_budget_rows = budgets.parse(config[budgets.PATH])
            for line in budgets.changes(base_budget_rows, candidate_budget_rows):
                print("Core UI Governance: " + line)
        failures = [error for path in sorted(guards)
                    for error in integrity.failures(path, config[path], UI_GUARDS)]
        before = placement.parse_baseline(original[baseline])
        allowed = placement.parse_baseline(config[baseline])
        failures.extend(placement.baseline_raises(before, allowed))
        if check_parity or gate_inputs:
            failures.extend(ui_parity_failures(change, migrating))
        edited = {p for p in before.keys() | allowed.keys() if before.get(p) != allowed.get(p)}
        paths = sorted(legacy | edited)
        base_files = change.repo.blobs(change.base, paths)
        for path, data in ui_merged(change, paths).items():
            if data is None:
                if path in placement.required_sources():
                    failures.append(f"{path}: the merge removes a source required by the UI placement guard")
                continue
            findings = placement.legacy_defaults(path, data.decode("utf-8"))
            prior = placement.legacy_defaults(path, base_files[path].decode("utf-8")) if path in base_files else {}
            limit = placement.counts(prior) & Counter(allowed.get(path, {}))
            failures.extend(placement.violations(path, findings, limit))
        return failures, []
    except (ValueError, KeyError, TypeError, AttributeError, IndexError, SyntaxError) as error:
        raise CheckError(f"Core UI Governance: cannot verify inputs ({error}); correct them and retry") from error


# Go test files named for the review round that added them, not for what they test (#22918): a file per round, next to
# the feature's own, left the same scenario tested in several places (73 such files were folded back in 12-2026). A new
# one is refused; the files the tree has stay. A segment of the name before _test.go: reviewN, roundN, rN_fix,
# adversarial (with _rN), final_audit / final_review / final_round, hardening, regression, gaps, fix. A feature's own
# name (project_review, supervise_review_cards) is none of them.
ROUND_NAME = re.compile(r"(?:^|_)(review\d+|round\d+|r\d+_fix|adversarial(?:_r\d+)?|final_(?:audit|review|round)|hardening"
                        r"|regression|gaps|fix)(?=_|$)")


def round_name(path):
    """The review-round part of a Go test file's name, None for any other path."""
    name = path.rsplit("/", 1)[-1]
    if not name.endswith("_test.go"):
        return None
    found = ROUND_NAME.search(name[:-len("_test.go")])
    return found.group(1) if found else None


def round_files(change):
    """Failure lines for the Go test files the change adds (or renames to) under a review-round name: absent where the
    branch started and on the base, present at the head."""
    named = [path for path in change.touched if round_name(path)]
    if not named:
        return [], []
    head = change.repo.blobs(change.head, named)
    before = change.repo.blobs(change.ancestor, named)
    base = change.repo.blobs(change.base, named)
    return ["{0}: a new test file named for a review round ({1}): put its tests in the test file of the feature they "
            "cover (docs/operations/testing.md, \"Test files by feature\")".format(path, round_name(path))
            for path in named if path in head and path not in before and path not in base], []


# Baselines with their own never-raise check above (wire types, fixed sleeps, everyday copy), and files named like a
# baseline that hold no counts (source files, Android's baseline profile, test fixtures).
OWN_CHECK = {wire_types_ratchet.BASELINE_REL, sleep_ratchet.BASELINE_REL, everyday_copy_ratchet.BASELINE_REL,
             placement.BASELINE_REL}
NOT_COUNTS = re.compile(r"(^|/)baseline-prof\.txt$|^spec/fixtures/")
PROMPT_SIZES = "server/internal/assistant/testdata/prompt_sizes.json"
LINT_BASELINE = re.compile(r"(^|/)lint-baseline\.xml$")
BASELINE_NAME = re.compile(r"(^|/)[^/]*baseline[^/]*\.(json|txt)$", re.IGNORECASE)
DOMAIN_LAYERS = "server/internal/archguard/testdata/domain_layers/baseline.txt"
INTERNAL_TEMP = "server/internal/archguard/testdata/internal_temp.txt"
INTERNAL_TEMP_SIZE = "server/internal/archguard/testdata/internal_temp_size.txt"
LIST_ITEM = "[]"  # the key under which a leaf stands for an item of a list (or a line of a text baseline)


def is_baseline(path):
    """Whether a path is a count baseline the generic never-raise check reads."""
    if path in OWN_CHECK or NOT_COUNTS.search(path):
        return False
    return path in (PROMPT_SIZES, INTERNAL_TEMP, INTERNAL_TEMP_SIZE) or bool(
        LINT_BASELINE.search(path) or BASELINE_NAME.search(path))


def domain_counts(text):
    """The domain rules' baseline as counts, read like lower_baselines.domain_counts: "<key> <rule> <n>" lines plus
    one per "<key> <rule> <Type> #PR ..." allowance as {"<key> <rule>": limit}, each allowance also {"<key> <rule> <Type>": 1}."""
    counts = {}
    for line in text.splitlines():
        fields = line.split()
        if not fields or fields[0].startswith("#"):
            continue
        key = " ".join(fields[:2])
        if len(fields) == 3 and fields[2].isdigit():
            counts[key] = counts.get(key, 0) + int(fields[2])
        elif len(fields) > 3 and not fields[2].isdigit():
            counts[key] = counts.get(key, 0) + 1
            counts[" ".join(fields[:3])] = 1
        else:
            raise ValueError("neither <key> <rule> <count> nor <key> <rule> <Type> #PR ...: " + line)
    return counts


def internal_temp_size_counts(text):
    """The internal_temp size caps as {"<id>": {"files": n, "lines": n}}, matching archguard's
    parseInternalTempSize: each row is "<id> <dir> <production_go_files> <production_go_lines>". The dir is identity
    checked by the Go guard against internal_temp.txt; the merge check compares only the two numeric caps, which may
    only fall, so a module that shrinks merges while a raised cap or a newly added module row is refused."""
    counts = {}
    for raw_line in text.splitlines():
        # Match archguard's listLine: everything from the first '#' on is a comment, inline included.
        line = raw_line
        hash_at = line.find("#")
        if hash_at >= 0:
            line = line[:hash_at]
        fields = line.split()
        if not fields:
            continue
        if len(fields) != 4:
            raise ValueError(
                'internal_temp_size row must be "<id> <dir> <files> <lines>": ' + raw_line)
        try:
            files, lines = int(fields[2]), int(fields[3])
        except ValueError as error:
            raise ValueError("internal_temp_size counts must be non-negative integers: " + line) from error
        if files < 0 or lines < 0:
            raise ValueError("internal_temp_size counts must be non-negative integers: " + line)
        if fields[0] in counts:
            raise ValueError("internal_temp_size lists %s twice" % fields[0])
        counts[fields[0]] = {"files": files, "lines": lines}
    return counts


def baseline_counts(path, data):
    """A baseline file as nested counts: JSON as it is; Android lint's baseline as its number of issues; the domain
    rules' counts; the internal_temp size caps as per-module numeric counts; any other text file as the list of its
    lines, comments and blank lines left out."""
    text = data.decode("utf-8")
    if path.endswith(".json"):
        return json.loads(text)
    if LINT_BASELINE.search(path):
        return {"issues": len(re.findall(r"<issue\b", text))}
    if path == DOMAIN_LAYERS:
        return domain_counts(text)
    if path == INTERNAL_TEMP_SIZE:
        return internal_temp_size_counts(text)
    return [line.strip() for line in text.splitlines() if line.strip() and not line.lstrip().startswith("#")]


def leaves(value, keys=()):
    """{key path: number} for every number in nested dicts; any other value (a list item, a string) is an entry of its
    own, {key path + ("[]", its JSON): None}, that can be added or removed but has no number."""
    found = {}
    if isinstance(value, dict):
        for key, inner in value.items():
            found.update(leaves(inner, keys + (str(key),)))
    elif isinstance(value, list):
        for item in value:
            found.update(leaves(item, keys + (LIST_ITEM,)) if isinstance(item, dict) else
                         {keys + (LIST_ITEM, json.dumps(item, ensure_ascii=False, sort_keys=True)): None})
    elif isinstance(value, (int, float)) and not isinstance(value, bool):
        found[keys] = value
    else:
        found[keys + (LIST_ITEM, json.dumps(value, ensure_ascii=False, sort_keys=True))] = None
    return found


def entry_at(keys):
    """The position of the key that names a source path (it has a "/"), or None: entries keyed by a path may move."""
    for at, key in enumerate(keys):
        if "/" in key and (at == 0 or keys[at - 1] != LIST_ITEM):
            return at
    return None


def renamed_key(key, moved):
    """The key a path entry had before the change renamed its file, or None. Keys may hold the path relative to some
    directory ("Persona/App/X.swift" for apple/Persona/App/X.swift) and may carry a suffix ("<path>::Function")."""
    for new, old in moved.items():
        for at in range(len(key), 0, -1):
            stem = key[:at]
            if stem and new.endswith(stem) and (len(stem) == len(new) or new[-len(stem) - 1] == "/"):
                prefix = new[:len(new) - len(stem)]
                if old.startswith(prefix) and (at == len(key) or not key[at].isalnum()):
                    return old[len(prefix):] + key[at:]
    return None


def raised_entries(rel, before, after, moved, given=None):
    """Lines for what after has above before: a higher number, or a new entry, line or list item. A path entry a
    rename carries keeps its number; new path entries take only what other path entries of their metric gave up, and
    what given ({metric: number}) says entries checked elsewhere gave up."""
    old, new = leaves(before), leaves(after)
    was = {}
    for keys in new:
        at = entry_at(keys)
        if keys not in old and at is not None:
            renamed = renamed_key(keys[at], moved)
            if renamed is not None and keys[:at] + (renamed,) + keys[at + 1:] in old:
                was[keys] = keys[:at] + (renamed,) + keys[at + 1:]
    now = {prior: keys for keys, prior in was.items()}  # an old entry -> the key that carries it on
    room = dict(given or {})  # metric (the key path without the path key) -> what path entries of that metric gave up
    for keys, number in old.items():
        at = entry_at(keys)
        if at is not None and number is not None:
            metric = keys[:at] + keys[at + 1:]
            room[metric] = room.get(metric, 0) + number - (new.get(now.get(keys, keys)) or 0)
    found, added = [], {}
    for keys in sorted(new):
        number, name = new[keys], "/".join(k for k in keys if k != LIST_ITEM)
        prior = was.get(keys, keys)
        if prior in old:
            if number is not None and old[prior] is not None and number > old[prior]:
                found.append("{0}: {1}: {2} -> {3}".format(rel, name, old[prior], number))
            continue
        at = entry_at(keys)
        if number is not None and at is not None:
            metric = keys[:at] + keys[at + 1:]
            if at < len(keys) - 1 and metric not in room:
                continue  # a metric the base's file never had: a new ratchet starts at its current counts
            added.setdefault(metric, []).append((name, number))
        else:
            found.append("{0}: adds {1}{2}".format(rel, name, "" if number is None else " = {0}".format(number)))
    for metric, entries in sorted(added.items()):
        if sum(number for _, number in entries) > max(room.get(metric, 0), 0):
            found.extend("{0}: adds {1} = {2}".format(rel, name, number) for name, number in entries)
    return found


def prompt_size_raises(before, after):
    """The prompt sizes' own rule (docs/assistant/prompts.md): pieces may move between prompts, but their total never
    grows, and neither does any role's fixed prefix (fixed_prefix.*, kept out of the total)."""
    fixed = lambda key: key.startswith("fixed_prefix.")  # noqa: E731
    total = lambda counts: sum(v for k, v in counts.items() if not fixed(k))  # noqa: E731
    found = []
    if total(after) > total(before):
        found.append("{0}: total {1} -> {2}".format(PROMPT_SIZES, total(before), total(after)))
    for key in sorted(k for k in after if fixed(k) and k in before):  # a new role's prefix starts its own ratchet
        if after[key] > before[key]:
            found.append("{0}: {1}: {2} -> {3}".format(PROMPT_SIZES, key, before[key], after[key]))
    return found


# The domain rules carry the records a move exports (#23908): TestDomainLayers lets the record lines of the packages a
# change moved .go files between rise together by the records the moves exported, less those they unexported
# (domainrules.Base.Carries). The merge is held to the same rise, counted by this clone's archguard (TestDomainCarry)
# on the files the merge leaves, never by the change's own code (#23961).
DOMAIN_RECORDS = "app-exported-record"
DOMAIN_CARRY = ["go", "test", "-count=1", "-run", "^TestDomainCarry$", "./internal/archguard/", "-args",
                "-domain-carry"]
GO_TIMEOUT = 900  # seconds for TestDomainCarry, a cold build of archguard's tests included
SKIPPED_DIRS = ("testdata", "vendor")
NAMES_HINT = ("python3 scripts/test/name_freezes.py moves prints what the moves carried, and TestDomainLayers with "
              "CI_BASE_SHA names the new records")


def rules_go(path):
    """Whether path is a .go file under server/ that the domain rules read (domainrules' Load and Moves): none in a
    testdata, vendor or hidden directory and no hidden file."""
    parts = path.split("/")
    if parts[0] != "server" or len(parts) < 2 or not path.endswith(".go"):
        return False
    return not any(p in SKIPPED_DIRS or p[:1] in "._" for p in parts[1:-1]) and parts[-1][:1] not in "._"


def odd_name(path):
    """Whether path holds a tab or newline, which TestDomainCarry's renames cannot hold."""
    return "\t" in path or "\n" in path


def go_dir(path):
    """The package directory under server/ of a file there: server/internal/x/a.go -> internal/x."""
    return path[len("server/"):].rpartition("/")[0]


def domain_moves(change):
    """[(old, new)]: the .go files under server/ the change itself moved (git's renames since the merge base), as
    TestDomainLayers reads them."""
    return sorted((old, new) for new, old in change.repo.renames(change.ancestor, change.head, under="server").items()
                  if rules_go(old) and rules_go(new) and not odd_name(old) and not odd_name(new))


def record_package(key):
    """The package of a domain baseline key of the record count, "<package> app-exported-record" or an allowance's
    "<package> app-exported-record <Type>"; None for any other key."""
    fields = key.split(" ")
    return fields[0] if len(fields) >= 2 and fields[1] == DOMAIN_RECORDS else None


class Carry:
    """One line of TestDomainCarry's carry.txt, a JSON object (domainrules.GroupCarry): a group of packages the moves
    connect, how far its record lines may rise together, the records the moves exported, those of them the base's
    allowances allow already and those they unexported; and the records the group counts in the merge's code, the most
    it may count there, and the records new since the base that no move exported."""

    LISTS = ("packages", "exported", "paid", "unexported", "new")
    NUMBERS = ("rise", "count", "held")

    def __init__(self, line):
        try:
            fields = json.loads(line)
        except ValueError:
            fields = None
        if (not isinstance(fields, dict) or sorted(fields) != sorted(self.LISTS + self.NUMBERS)
                or not fields["packages"]
                or not all(isinstance(fields[key], list) and all(isinstance(item, str) for item in fields[key])
                           for key in self.LISTS)
                or not all(type(fields[key]) is int and fields[key] >= 0 for key in self.NUMBERS)):
            raise CheckError("changed ratchets: TestDomainCarry wrote a line that does not read as a carry: " + line)
        self.rise, self.count, self.held = (fields[key] for key in self.NUMBERS)
        self.packages, self.exported, self.paid, self.unexported, self.new = (fields[key] for key in self.LISTS)

    def carried(self):
        """What the moves carried, worded as TestDomainLayers words it (carry.carried)."""
        if not self.paid and not self.unexported:
            return "{0} records the moves exported".format(self.rise)
        text = "{0} the moves carried, {1} records they exported".format(self.rise, len(self.exported))
        if self.paid:
            text += ", {0} of them allowed already".format(len(self.paid))
        if self.unexported:
            text += ", less {0} they unexported".format(len(self.unexported))
        return text


def read_carries(text, dirs):
    """The groups carry.txt holds (Carry), each of packages in dirs, the package directories the change moved files
    between, and no package in two: a package the rules did not get from those moves would join the group's total
    without its code being counted, so any other answer is an error."""
    groups, seen = [], set()
    for line in text.splitlines():
        if not line.strip():
            continue
        group = Carry(line)
        strays = [package for package in group.packages if package not in dirs or package in seen]
        if strays:
            raise CheckError("changed ratchets: TestDomainCarry reported {0}, no package the change moved .go files "
                             "between or one in two groups: {1}".format(", ".join(strays), line))
        seen.update(group.packages)
        groups.append(group)
    return groups


def allowance_types(counts, keys):
    """{type: how many of keys (domain baseline keys) are allowances for it in counts}."""
    types = {}
    for key in keys:
        fields = key.split(" ")
        if len(fields) == 3 and key in counts:
            types[fields[2]] = types.get(fields[2], 0) + 1
    return types


def write_carry_trees(change, work, dirs, moves, merged_baseline):
    """Write what TestDomainCarry reads to work: base/ and merged/, the .go files directly in dirs (package directories
    under server/) at the base and as the merge leaves them, under their paths in server/, each with its domain
    baseline (the merge's is merged_baseline); and renames, the moves. A file the change moved and the base changed
    since is merged at its new path, as git's merge follows the rename; any other file the two sides change in
    conflicting ways stops the check, and so does a file there whose name holds a tab or newline: the moves that name
    it cannot be written, and left out, its records would not be counted."""
    listed = change.repo.files_in(change.base, sorted("server/" + d if d else "server" for d in dirs))
    base_files = [path for path in listed if rules_go(path) and go_dir(path) in dirs]
    touched = sorted(path for path in change.touched if rules_go(path) and go_dir(path) in dirs)
    odd = sorted(path for path in set(base_files) | set(touched) if odd_name(path))
    if odd:
        raise CheckError("changed ratchets: a tab or newline in the name of {0}: the records the moves carried cannot "
                         "be counted on the merge, so rename it".format(", ".join(repr(path) for path in odd)))
    merged = change.as_merged(touched)
    for old, new in moves:
        if merged.get(old) is CONFLICT and new in merged:
            ancestor = change.repo.blobs(change.ancestor, [old]).get(old)
            ours = change.repo.blobs(change.base, [old]).get(old)
            merged[old], merged[new] = None, change.repo.merged(new, ancestor, ours, merged[new])
    conflicts = sorted(path for path, text in merged.items() if text is CONFLICT)
    if conflicts:
        raise CheckError("changed ratchets: {0} conflicts with the base, so the records the moves carried cannot be "
                         "counted on the merge; merge the base into the change first".format(", ".join(conflicts)))
    sides = {"base": change.repo.blobs(change.base, base_files)}
    sides["merged"] = dict(sides["base"])
    for path in touched:
        if merged[path] is None:
            sides["merged"].pop(path, None)
        else:
            sides["merged"][path] = merged[path]
    sides["base"][DOMAIN_LAYERS] = change.repo.blobs(change.base, [DOMAIN_LAYERS])[DOMAIN_LAYERS]
    sides["merged"][DOMAIN_LAYERS] = merged_baseline
    for side, files in sides.items():
        os.makedirs(os.path.join(work, side), exist_ok=True)
        for path, data in files.items():
            target = os.path.join(work, side, *path[len("server/"):].split("/"))
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with open(target, "wb") as out:
                out.write(data)
    with open(os.path.join(work, "renames"), "w", encoding="utf-8", errors="surrogateescape") as out:
        out.write("".join("{0}\t{1}\n".format(old[len("server/"):], new[len("server/"):]) for old, new in moves))


def run_domain_carry(server, work):
    """carry.txt's text: the trusted archguard's TestDomainCarry, run in server (this clone's server/ directory) over
    what work holds (write_carry_trees). Go missing, or a run that fails or writes nothing, is a CheckError: the merge
    is never let through without it. Tests replace this function."""
    if shutil.which("go") is None:
        raise CheckError("changed ratchets: go is not on PATH, so the records the moves carried in the domain counts "
                         "cannot be counted; run merge-pr.sh where Go is installed")
    try:
        result = _proc.run(DOMAIN_CARRY + [work], cwd=server, capture_output=True, encoding="utf-8", errors="replace",
                          timeout=GO_TIMEOUT)
    except subprocess.TimeoutExpired:
        raise CheckError("changed ratchets: TestDomainCarry ran over {0} s".format(GO_TIMEOUT))
    except OSError as error:
        raise CheckError("changed ratchets: could not run TestDomainCarry: {0}".format(error))
    if result.returncode:
        raise CheckError("changed ratchets: TestDomainCarry failed in {0}:\n{1}".format(
            server, (result.stdout + result.stderr).strip()[-2000:]))
    try:
        with open(os.path.join(work, "carry.txt"), encoding="utf-8") as text:
            return text.read()
    except OSError:
        raise CheckError("changed ratchets: TestDomainCarry in {0} wrote no carry.txt".format(server))


def domain_raises(change, before, after, moved, merged_baseline):
    """(failure lines, notes) for the domain baseline, the base's counts against the merge's (merged_baseline its
    text): raised_entries, but the record lines of each group of packages the change moved .go files between are held
    together, as TestDomainLayers holds them, by this clone's archguard on the merge (TestDomainCarry): their total, a
    count line's count and one for each allowance, may rise by what the moves carried and no more, and the records the
    merge's code counts in them may not pass what the base's code counted and the moves carried, so a record no move
    exported fails even where the base's lines had room left; and the group takes no allowance for a type more often
    than the base's lines give it one (Base.allowsType). A group's fall gives room to new lines elsewhere, as any fall
    does; what the moves carried does not. Go runs only when the change moved files between packages and the merge
    raises or adds a record line of theirs: lines that only fall are held as any others."""
    moves = domain_moves(change)
    dirs = {go_dir(path) for old, new in moves if go_dir(old) != go_dir(new) for path in (old, new)}
    if not any(record_package(key) in dirs and after[key] > before.get(key, 0) for key in after):
        return raised_entries(DOMAIN_LAYERS, before, after, moved), []
    with tempfile.TemporaryDirectory(prefix="changed-ratchets-carry-") as work:
        write_carry_trees(change, work, dirs, moves, merged_baseline)
        groups = read_carries(run_domain_carry(os.path.join(change.repo.root, "server"), work), dirs)
    before, after = dict(before), dict(after)
    found, notes, given = [], [], 0
    for group in groups:
        keys = sorted(key for key in set(before) | set(after) if record_package(key) in group.packages)
        counts = [key for key in keys if len(key.split(" ")) == 2]  # a count's key holds its allowances too
        was, now = (sum(side.get(key, 0) for key in counts) for side in (before, after))
        failed = len(found)
        if now > was + group.rise:
            found.append("{0}: {1} {2}: {3} -> {4} together ({5}), above the base's {3} and the {6}: a record no move "
                         "exported is new, so fix it instead of recording it ({7})".format(
                             DOMAIN_LAYERS, ", ".join(group.packages), DOMAIN_RECORDS, was, now, ", ".join(
                                 "{0} {1} -> {2}".format(record_package(key), before.get(key, 0), after.get(key, 0))
                                 for key in counts if before.get(key, 0) != after.get(key, 0)), group.carried(),
                             NAMES_HINT))
        if group.count > group.held:
            found.append("{0}: {1} {2}: the merge's code counts {3} records together, more than the {4} "
                         "TestDomainLayers holds it to, the base's code's and the {5}{6}: a record no move exported is "
                         "new, so fix the code that adds it ({7})".format(
                             DOMAIN_LAYERS, ", ".join(group.packages), DOMAIN_RECORDS, group.count, group.held,
                             group.carried(), "; new since the base, and no move exported them: " + ", ".join(group.new)
                             if group.new else "", NAMES_HINT))
        # An allowance is an open PR's from the day the baseline landed (Base.allowsType): a move carries one to another
        # package of the group, and the group gets no new one, nor one twice.
        had, has = allowance_types(before, keys), allowance_types(after, keys)
        for key in keys:
            kind = key.split(" ")[2:]
            if kind and key in after and key not in before and has[kind[0]] > had.get(kind[0], 0):
                found.append("{0}: adds the allowance {1}: the base's baseline has {2} for {3} in {4} and the merge "
                             "{5}; allowances were the open PRs' the day the baseline landed and none is added since, "
                             "a move only carries one between the packages it moved files between".format(
                                 DOMAIN_LAYERS, key, had.get(kind[0], 0), kind[0], ", ".join(group.packages),
                                 has[kind[0]]))
        if len(found) == failed and now > was:
            notes.append("{0}: {1} {2}: {3} -> {4} together, within the base's {3} and the {5} "
                         "(TestDomainCarry)".format(DOMAIN_LAYERS, ", ".join(group.packages), DOMAIN_RECORDS, was, now,
                                                    group.carried()))
        given += max(was - now, 0)
        for key in keys:
            before.pop(key, None)
            after.pop(key, None)
    return raised_entries(DOMAIN_LAYERS, before, after, moved, given={(): given}) + found, notes


def baseline_raises(change):
    """(failure lines, notes) for the count baselines the change edits, the base's against the merge's."""
    paths = sorted(path for path in change.touched if is_baseline(path))
    if not paths:
        return [], []
    base_texts = change.repo.blobs(change.base, paths)
    merged = change.as_merged(paths)
    moved, raised = None, False
    failures, notes = [], []
    for path in paths:
        if path not in base_texts or merged[path] is None:
            continue  # a new baseline (a new ratchet) or one the change removes: nothing rises
        if merged[path] is CONFLICT:
            notes.append("{0}: conflicts with the base; baseline not checked".format(path))
            continue
        try:
            before = baseline_counts(path, base_texts[path])
        except (ValueError, UnicodeDecodeError) as error:
            notes.append("{0}: the base's copy does not read as counts ({1}); baseline not checked".format(path, error))
            continue
        try:
            after = baseline_counts(path, merged[path])
        except (ValueError, UnicodeDecodeError) as error:
            failures.append("{0}: the merge's copy does not read as counts: {1}".format(path, error))
            continue
        if path == PROMPT_SIZES:
            failures.extend(prompt_size_raises(before, after))
            continue
        if moved is None:
            moved = change.repo.renames(change.base, change.head)
        if path == DOMAIN_LAYERS:
            found, carried = domain_raises(change, before, after, moved, merged[path])
            failures.extend(found)
            notes.extend(carried)
            raised = raised or bool(found)  # each follows a line the merge raises or adds, the code count too
            continue
        failures.extend(raised_entries(path, before, after, moved))
    if raised or any(": adds " in line or " -> " in line for line in failures):
        failures.insert(0, "changed ratchets: the merge raises a baseline; baselines only go down, so fix the new "
                           "findings instead of recording them (docs/operations/testing.md, \"Count ratchets\"):")
    return failures, notes


def check(root, base, head, *, pr_static=False):
    """(failure lines, notes, number of files checked) for merging head onto base."""
    change = Change(Repository(root), base, head)
    failures, notes, checked = [], [], set()
    for gate in (global_failures, ui_governance_failures, baseline_raises, round_files):
        if pr_static and gate is ui_governance_failures:
            failures.extend(system_surface_failures(change))
            continue
        found, skipped = gate(change)
        (notes if pr_static and gate is round_files else failures).extend(found)
        notes.extend(skipped)
    for ratchet in RATCHETS:
        found, skipped = ratchet_failures(change, ratchet, advisory=pr_static and ratchet.covers is _copy_covers)
        failures.extend(found)
        notes.extend(skipped)
        checked.update(path for path in change.touched if ratchet.covers(path))
    return failures, notes, len(checked)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base", required=True, help="the commit the change merges onto")
    parser.add_argument("--head", required=True, help="the change's head commit")
    parser.add_argument("--root", default=".", help="repository with both commits (default: the working directory)")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--ui-only", action="store_true", help="run only incremental Core UI Governance")
    mode.add_argument("--pr-static", action="store_true", help="static PR checks including native system declarations")
    args = parser.parse_args(argv)
    try:
        if args.ui_only:
            failures, notes = ui_governance_failures(Change(Repository(args.root), args.base, args.head))
            if notes:
                raise CheckError("Cannot verify Core UI Governance; resolve and retry: " + "; ".join(notes))
        else:
            failures, notes, checked = check(args.root, args.base, args.head, pr_static=args.pr_static)
    except (CheckError, OSError) as error:
        print(error, file=sys.stderr)
        if args.ui_only:
            print("Core UI Governance could not verify the merge; check the inputs and retry.", file=sys.stderr)
        return 2
    for note in notes:
        if args.pr_static:
            note = note.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")
        print(("::warning::" if args.pr_static else "") + "changed ratchets: " + note, file=sys.stderr)
    if failures:
        if args.ui_only:  # UI governance reports one path-prefixed line per finding.
            print("\n".join(failures), file=sys.stderr)
            return 1
        print("Violated: the merge adds ratchet failures", *failures, sep="\n", file=sys.stderr)
        print("Fix: Correct the reported source or move tests to the feature they cover. Never raise baselines.",
              file=sys.stderr)
        flag = " --pr-static" if args.pr_static else ""
        print(f"Verify: python3 scripts/ci/changed_ratchets.py{flag} --base origin/main --head HEAD", file=sys.stderr)
        return 1
    if args.ui_only:
        print("Core UI Governance: no new violations")
        return 0
    print("changed ratchets: {0} changed file(s) under the fixed-sleep, web font, everyday-copy and docs English "
          "ratchets; the "
          "merge adds no failure and raises no baseline".format(checked))
    return 0


if __name__ == "__main__":
    sys.exit(main())
