#!/usr/bin/env python3
import argparse
import ast
import fnmatch
from functools import cached_property
import json
import os
from pathlib import Path
import posixpath
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]

# --- What web/src and its tests read (#10619) ---------------------------------------------------------------------
# The web lane's inputs outside web/ and check-fast's web test selection both come from one scan of the files vitest
# and tsc read: the code under web/src and web/public-share, and every vitest file in web/. Nothing is listed by hand.

_WEB_CODE = re.compile(r"\.[cm]?[jt]sx?$")
_WEB_TEST = re.compile(r"\.(?:test|spec)\.[cm]?[jt]sx?$")
_WEB_SKIP_DIRS = {"node_modules", "dist", "coverage"}
# A path relative to the file, right after its opening quote: "../../../spec/fixtures/x.json", "./frame.js?raw",
# `../examples/${name}.json`. The quote is checked by hand: a pattern that starts at every quote is several times slower.
_RELATIVE = re.compile(r"""\.\.?/[^"'`\s]*""")
# The same path passed element by element: join(__dirname, "..", "..", "spec", "fixtures", "x").
_JOINED = re.compile(r"""["']\.\.["'](?:\s*,\s*["'][^"'\s,()]*["'])+""")
_ELEMENT = re.compile(r"""["']([^"']*)["']""")
_FS_IMPORT = re.compile(r"""["'](?:node:)?fs(?:/promises)?["']""")
# How a quoted fs module name ends ("fs", "node:fs/promises"): looked for as substrings before _FS_IMPORT runs,
# which on every file would take about a third of the scan's time.
_FS_ENDINGS = ('fs"', "fs'", 'fs/promises"', "fs/promises'")
_SCHEMA_REF = re.compile(r'"\$ref"\s*:\s*"([^"#:]+)')
_WILDCARD = re.compile(r"[*?\[{$]")

# Web files that most tests import (lib/store.ts ~825 of ~1,350 test files, lib/api.ts ~1,040, ui/atoms.tsx ~930,
# i18n/ ~1,190, the vitest setup file included) run the whole suite in check-fast: following the imports would select
# nearly all of it and only add the time to walk the graph. So does any change outside web/src (the Vite and
# TypeScript configs, package.json, package-lock.json, the global setup in web/scripts, public/, e2e/), a change to
# a web/src module the Vite configs import, and a change to anything the vitest setup files reach (_setup_reach).
WEB_FULL_SUITE = ("web/src/lib/store.ts", "web/src/lib/api.ts", "web/src/ui/atoms.tsx", "web/src/i18n/*")
WEB_CONFIGS = ("web/vite.config.ts", "web/vite.public.config.ts", "web/vite.review.config.ts")
_CONFIG_IMPORT = re.compile(r"""from\s+["'](\./src/[^"']+)["']""")
# A config's test.setupFiles and test.globalSetup: one path or a list, relative to web/.
_SETUP_OPTION = re.compile(r"""\b(?:setupFiles|globalSetup)\s*:\s*(\[[^\]]*\]|["'][^"']*["'])""")
# TypeScript type-only imports/exports are erased before runtime: _setup_reach must not walk them into lazy module graphs.
_TYPE_ONLY_IMPORT = re.compile(r"""^\s*(?:import|export)\s+type\b[^;]*?from\s+["'][^"']+["']\s*;?""", re.M)
# How an import without its file's extension resolves (TypeScript's bundler resolution): the path as written, with
# an extension, or the index of a directory; an import that names a .js file may mean the .ts or .tsx beside it.
_MODULE_SUFFIXES = ("", ".ts", ".tsx", ".mts", ".js", ".jsx", ".mjs", "/index.ts", "/index.tsx", "/index.js")
# The modules a file imports to build, serve or test through a Vite config (WebFile.build).
_VITE_API = ("vite", "vitest/node")


class WebFile:
    """What one scanned web file reads.

    fs: it reads through node's fs (fs, node:fs, fs/promises, node:fs/promises, readFileSync), so the path can be built
    at run time.
    vite: it reads through Vite, a glob or a query import (?raw, ?url, ?inline, ?worker). Those paths are literal, but
    vitest related follows a dependency only when its id is a file on disk, which a query import's never is.
    build: it imports Vite's or vitest's node API (vite, vitest/node), so it builds or serves through a Vite config
    (scripts/public-share-build.test.mjs). What that build reads, the config's own reads included (vite.public.config.ts
    reads src/styles.css with readFileSync), is in no import of the file.
    named: the repository paths it names relative to itself (a trailing / for a directory), wildcards kept.
    """

    def __init__(self, path, text):
        self.path = path
        self.test = bool(_WEB_TEST.search(path))
        refs = [match.group(0) for match in _RELATIVE.finditer(text)
                if match.start() and text[match.start() - 1] in "\"'`"]
        refs += ["/".join(_ELEMENT.findall(match.group(0))) for match in _JOINED.finditer(text)]
        self.fs = "readFileSync" in text or (any(end in text for end in _FS_ENDINGS) and bool(_FS_IMPORT.search(text)))
        self.vite = "import.meta.glob" in text or any("?" in ref for ref in refs)
        self.build = any(f"{quote}{name}{quote}" in text for name in _VITE_API for quote in "\"'")
        base = posixpath.dirname(path)
        named = set()
        for ref in refs:
            ref = ref.split("?")[0]  # a Vite query (?raw) is not part of the file
            target = posixpath.normpath(posixpath.join(base, ref))
            if target in (".", "..") or target.startswith("../"):
                continue  # the repository root, or outside the repository
            named.add(target + "/" if ref.endswith("/") else target)
        self.named = sorted(named)
        # Value-only references (excluding erased TypeScript `import type` / `export type` statements), used by _setup_reach.
        if _TYPE_ONLY_IMPORT.search(text):
            value_text = _TYPE_ONLY_IMPORT.sub("", text)
            value_refs = [match.group(0) for match in _RELATIVE.finditer(value_text)
                          if match.start() and value_text[match.start() - 1] in "\"'`"]
            value_refs += ["/".join(_ELEMENT.findall(match.group(0))) for match in _JOINED.finditer(value_text)]
            value_named = set()
            for ref in value_refs:
                ref = ref.split("?")[0]
                target = posixpath.normpath(posixpath.join(base, ref))
                if target in (".", "..") or target.startswith("../"):
                    continue
                value_named.add(target + "/" if ref.endswith("/") else target)
            self.value_named = sorted(value_named)
        else:
            self.value_named = self.named


def _web_files(root):
    """The web files whose text the scan reads, as repository paths."""
    for directory, subdirs, names in os.walk(root / "web"):
        subdirs[:] = sorted(d for d in subdirs if d not in _WEB_SKIP_DIRS and not d.startswith("."))
        prefix = Path(directory).relative_to(root).as_posix()
        for name in sorted(names):
            path = f"{prefix}/{name}"
            if _WEB_CODE.search(name) and (_WEB_TEST.search(name) or path.startswith(("web/src/", "web/public-share/", "web/public-review/"))):
                yield path


_GIT_DIRS = {}


def _git_dirs(root):
    """Tracked directories at HEAD, cached per root, so sparse checkouts still recognize directories outside the cone."""
    root = Path(root)
    key = root.resolve()
    if key in _GIT_DIRS:
        return _GIT_DIRS[key]
    dirs = frozenset()
    try:
        result = subprocess.run(
            ["git", "-C", str(root), "ls-tree", "-r", "-d", "-z", "--name-only", "HEAD"],
            capture_output=True,
            timeout=30,
        )
        if result.returncode == 0:
            dirs = frozenset(name for name in result.stdout.decode("utf-8", "surrogateescape").split("\0") if name)
    except (OSError, subprocess.TimeoutExpired):
        pass
    _GIT_DIRS[key] = dirs
    return dirs


def _pattern(root, target):
    """A named path as an fnmatch pattern: up to its first wildcard or ${…} part; a directory covers what is in it."""
    wildcard = _WILDCARD.search(target)
    if wildcard:
        return target[:wildcard.start()] + "*"
    if target.endswith("/") or (root / target).is_dir() or target in _git_dirs(root):
        return target.rstrip("/") + "/**"
    return target


def _schema_refs(root, target, seen):
    """A JSON file and, for a JSON Schema, the files its $refs name, followed to the end."""
    if target in seen:
        return
    seen.add(target)
    file = root / target
    if target.endswith(".json") and file.is_file():
        for ref in _SCHEMA_REF.findall(file.read_text(errors="replace")):
            _schema_refs(root, posixpath.normpath(posixpath.join(posixpath.dirname(target), ref)), seen)


def _minimal(patterns):
    """Drop each pattern another one already covers (fnmatch's * matches / too, as in select)."""
    kept = []
    for pattern in sorted(set(patterns)):
        if any(fnmatch.fnmatchcase(pattern, other) for other in kept):
            continue
        kept = [other for other in kept if not fnmatch.fnmatchcase(other, pattern)] + [pattern]
    return sorted(kept)


_SCANS = {}


def web_scan(root=ROOT):
    """Every file vitest and tsc read in web/: web/src, web/public-share and each vitest file elsewhere in web/.

    The repository's own scan is made once per process (FILTERS needs it on import); any other root is scanned anew.
    """
    root = Path(root)
    if root == ROOT and ROOT in _SCANS:
        return _SCANS[ROOT]
    scan = [WebFile(path, (root / path).read_text(errors="replace")) for path in _web_files(root)]
    if root == ROOT:
        _SCANS[ROOT] = scan
    return scan


def _add_read(root, target, found):
    """Add the patterns of one named path to found: a file as itself, with the files a JSON Schema's $refs name; a
    directory, a glob or a path with a ${…} part as everything under its literal part."""
    pattern = _pattern(root, target)
    if pattern == target:
        _schema_refs(root, target, found)
    else:
        found.add(pattern)


def _read_patterns(root, file):
    """The patterns of what a web file reads: each path it names (_add_read)."""
    found = set()
    for target in file.named:
        _add_read(root, target, found)
    return found


def web_inputs(root=ROOT):
    """The files outside web/ that web/src and its tests read, as fnmatch patterns (_read_patterns)."""
    root = Path(root)
    found = set()
    for file in web_scan(root):
        for target in file.named:
            if target == "web" or target.startswith("web/"):
                if target.endswith(".json"):
                    refs = set()
                    _schema_refs(root, target, refs)
                    found.update(p for p in refs if not p.startswith("web/"))
                continue
            added = set()
            _add_read(root, target, added)
            found.update(p for p in added if not p.startswith("web/"))
    return _minimal(found)


def _config_sources(root):
    """The web/src modules the Vite configs import, without their extension: they shape how every test is built."""
    sources = set()
    for config in WEB_CONFIGS:
        file = root / config
        if file.is_file():
            for ref in _CONFIG_IMPORT.findall(file.read_text(errors="replace")):
                sources.add(posixpath.splitext(posixpath.normpath(posixpath.join("web", ref)))[0])
    return sources


def _module(root, target):
    """The file an import of a named path resolves to (_MODULE_SUFFIXES), or None: not a module, or not there."""
    if target.endswith("/") or _WILDCARD.search(target):
        return None
    candidates = [target + suffix for suffix in _MODULE_SUFFIXES]
    if target.endswith(".js"):
        candidates += [target[:-3] + ".ts", target[:-3] + ".tsx"]
    return next((path for path in candidates if (root / path).is_file()), None)


def _setup_reach(root):
    """What the vitest setup files reach, as fnmatch patterns: each setup file the Vite configs name, everything it
    reads (_add_read), and each module it imports, followed to the end. Every test runs the setup files first, and
    vitest related follows only the test's own imports, so a change to any of these must run the whole suite."""
    scanned = {file.path: file for file in web_scan(root)}
    todo = []
    for config in WEB_CONFIGS:
        file = root / config
        if file.is_file():
            for option in _SETUP_OPTION.findall(file.read_text(errors="replace")):
                todo += [path for name in _ELEMENT.findall(option)
                         if (path := _module(root, posixpath.normpath(posixpath.join("web", name))))]
    reach, seen = set(), set()
    while todo:
        path = todo.pop()
        if path in seen:
            continue
        seen.add(path)
        reach.add(path)
        file = scanned.get(path) or WebFile(path, (root / path).read_text(errors="replace"))
        for target in file.value_named:
            module = _module(root, target)
            if module and _WEB_CODE.search(module):
                todo.append(module)
            elif module:
                _schema_refs(root, module, reach)  # a JSON or other file it imports, as itself
            else:
                _add_read(root, target, reach)
    return reach


class _WebIndex:
    """What web_plan derives from the scan of web/ (the inputs, the Vite configs' sources, the vitest setup's reach,
    each file's reads), worked out once and kept for every plan made with it (web_plans)."""

    def __init__(self, root):
        self.root = Path(root)
        self._reads = {}

    @cached_property
    def inputs(self):
        return web_inputs(self.root)

    @cached_property
    def config(self):
        return _config_sources(self.root)

    @cached_property
    def setup(self):
        return _setup_reach(self.root)

    def reads(self, file):
        if file.path not in self._reads:
            self._reads[file.path] = _read_patterns(self.root, file)
        return self._reads[file.path]

    def plan(self, changed):
        web = [path for path in changed if path.startswith("web/")]
        outside = [path for path in changed if not path.startswith("web/")
                   and any(fnmatch.fnmatchcase(path, pattern) for pattern in self.inputs)]
        if not web and not outside:
            return "none", "no change under web/ or in a file web/src and its tests read", []
        for path in web:
            if not path.startswith("web/src/"):
                return "full", f"{path} is outside web/src", []
            if any(fnmatch.fnmatchcase(path, pattern) for pattern in WEB_FULL_SUITE):
                return "full", f"{path} is a shared entry point", []
            if posixpath.splitext(path)[0] in self.config:
                return "full", f"{path} is part of the Vite config", []
        for path in web + outside:
            if any(fnmatch.fnmatchcase(path, pattern) for pattern in self.setup):
                return "full", f"{path} is part of the vitest setup", []
        readers = []
        for file in web_scan(self.root):
            always = file.fs or file.build or (file.test and file.vite)
            if always or (file.vite and any(fnmatch.fnmatchcase(path, pattern)
                                            for pattern in self.reads(file) for path in changed)):
                readers.append(file.path)
        files = list(dict.fromkeys(web + outside + sorted(readers)))
        reason = f"{len(web) + len(outside)} changed file(s) and {len(readers)} that read files from disk"
        return "related", reason, [posixpath.relpath(path, "web") for path in files]


def web_plan(changed, root=ROOT):
    """check-fast's web check for a list of changed repository paths (#10619): (mode, reason, files).

    "none" when nothing changed under web/ or in a file web/src and its tests read; "full" when the whole suite runs
    (WEB_FULL_SUITE, anything in web/ outside web/src, a module the Vite configs import, anything the vitest setup files
    reach); "related" when vitest related runs from files, relative to web/: the changed web/src and outside files,
    every vitest file that reads through fs or Vite or builds through a Vite config (the import graph does not see what
    they read), every other web/src module that reads through fs or builds, and each one that reads through Vite a
    path a changed file matches.
    """
    return _WebIndex(root).plan(changed)


def web_plans(paths, root=ROOT):
    """web_plan of each path on its own, from one scan (check-fast --each, #11026)."""
    index = _WebIndex(root)
    return [index.plan([path]) for path in paths]


# Go compatibility tests read these client contracts and interaction entry points,
# not unrelated Mac/Android screens or their build toolchains. internal/proto reads the wire package's JSONValue.swift
# (#11026: check-fast runs it for that file, so CI's server lane does too).
SERVER_CLIENT_INPUTS = [
    "apple/Shared/**", "apple/Persona/Views/Interactions/**", "apple/Persona/Views/Knowledge/KBTopics.swift",
    "apple/Persona/App/**", "apple/Persona/Intents/**", "apple/PersonaWatch/**", "apple/PersonaWidgets/**",
    "apple/LiveActivity/**", "apple/PersonaTests/**", "apple/Packages/PersonaWire/**",
    "android/core/contracts/**", "android/module/knowledge-ui/src/main/kotlin/persona/module/knowledge/KnowledgeMap.kt",
]

def mock_domain_inputs(root=ROOT):
    # Parse the registry's literal inventory, not its executable route setup, and only when desktop selection is
    # requested: minimal Web fixture repositories need not carry the mock hub.
    registry = ast.parse((Path(root) / "scripts/mock/mock_domains.py").read_text())
    names = next(ast.literal_eval(node.value) for node in registry.body if isinstance(node, ast.Assign)
                 and [getattr(target, "id", None) for target in node.targets] == ["DOMAINS"])
    return [f"scripts/mock/{name}.py" for name in names]


_BASE_FILTERS = {
    "server": ["server/**", "sdk/go/**", "sdk/ts/src/**", "schema/**", "spec/**", "integrations/**", "docs/assistant/prompts.md", "docs/protocol/**", "scripts/test/server_test_env.py", "scripts/test/go_trimpath.sh", "scripts/ci/*server*", "scripts/ci/postgres.py", "scripts/ci/gofmt.py", ".github/workflows/server-test.yml"] + SERVER_CLIENT_INPUTS,
    # The files outside web/ that web/src and its tests read are derived lazily via web_inputs().
    "web": ["web/**", "scripts/ci/web.sh", ".github/workflows/web-test.yml"],
    "android": ["android/**", "native/app-core/**", "schema/**", "spec/**", "scripts/app/*android*", "scripts/ci/*android*", ".github/workflows/android-test.yml"],
    "apple": ["apple/**", "native/app-core/**", "schema/**", "spec/**", "scripts/app/sim-boot.sh", "scripts/i18n/**", "scripts/ci/apple*", "scripts/test/isolation-lint*", "scripts/test/isolation-lint/**", "scripts/test/apple_isolation_baseline.json", "scripts/test/test_apple_no_callkit.py", "scripts/release/check_no_callkit.py", ".github/workflows/apple-test.yml"],
    "core": ["native/app-core/**", "spec/fixtures/continuity/**", "spec/fixtures/sync-driver/**", "android/core/rustcore/src/main/kotlin/**", "apple/Packages/PersonaCore/**", "harmony/entry/src/main/ets/core/rustcore/**", "harmony/entry/src/main/ets/core/PersonaCore.ts",
                   "harmony/entry/src/main/cpp/types/libpersona_core/**", "harmony/tests/rustcore-*.test.mjs", "harmony/tests/core-host/**",
                   "scripts/ci/core.sh", ".github/workflows/core-test.yml"],
    "runtimes": ["integrations/**", "sdk/ts/**", "schema/**", "spec/**", "scripts/ci/runtimes.sh", "scripts/ci/opencode-contract.mjs", "scripts/ci/node-test-shard-hook.mjs", ".github/workflows/runtimes-test.yml"],
    # The lane builds and loads the web client, drives the synthetic hub and compiles the shared bridge type. The hub
    # loads every module of mock_domains.DOMAINS as it starts.
    "desktop": ["desktop/**", "web/**", "scripts/mock/mock_hub.py", "scripts/mock/mock_domains.py",
                  "scripts/mock/stream_trace.py", "scripts/mock/test_desktops_mock.py", "spec/desktop-bridge.d.ts",
                  # web/scripts/build-pake.mjs compiles these Go sources into the sign-in WebAssembly.
                  "server/cmd/password-wasm/**", "server/internal/passwordpake/**", "server/go.mod", "server/go.sum", "scripts/ci/desktop*.sh", ".github/workflows/desktop-test.yml"],
    "scripts": ["**"],
    "image": ["Dockerfile", ".dockerignore", "deploy/docker/**", "server/**", "sdk/go/**", "web/**", "integrations/**", "schema/extension/**", "spec/fixtures/**", "scripts/ci/hub-image.sh", ".github/workflows/release.yml", ".github/workflows/hub-image.yml"],
}


def _ensure_web_checkout(root=ROOT):
    """In a minimal sparse checkout that omitted web/, expand sparse-checkout on demand before scanning web/."""
    root = Path(root)
    if (root / "web").is_dir():
        return
    try:
        sparse = subprocess.run(
            ["git", "-C", str(root), "config", "--bool", "--get", "core.sparseCheckout"],
            capture_output=True, text=True, timeout=15,
        )
        if sparse.returncode == 0 and sparse.stdout.strip() == "true":
            subprocess.run(
                ["git", "-C", str(root), "sparse-checkout", "set", "--no-cone",
                 "/scripts/ci/", "/scripts/mock/mock_domains.py", "/web/", "/schema/"],
                check=True, stdout=sys.stderr, timeout=180,
            )
    except (OSError, subprocess.CalledProcessError, subprocess.TimeoutExpired):
        pass


class _LazyFilters(dict):
    """dict of lane filters whose `web` entry resolves web_inputs() only when accessed."""

    def __init__(self, base):
        super().__init__(base)
        self._web_loaded = False

    def _load_web(self):
        if not self._web_loaded:
            _ensure_web_checkout(ROOT)
            super().__setitem__("web", ["web/**", *web_inputs(), "scripts/ci/web.sh", ".github/workflows/web-test.yml"])
            self._web_loaded = True

    def __getitem__(self, key):
        if key == "web":
            self._load_web()
        return super().__getitem__(key)

    def get(self, key, default=None):
        if key == "web":
            self._load_web()
        return super().get(key, default)

    def items(self):
        self._load_web()
        return super().items()

    def values(self):
        self._load_web()
        return super().values()


# CI's lanes. check-fast's own per-path table, for the checks it runs beyond the web plan above, is beside this file in
# scripts/ci/check_fast_map.py (#11535).
FILTERS = _LazyFilters(_BASE_FILTERS)
SHARED = [".github/workflows/ci.yml", "scripts/ci/common.sh", "scripts/ci/run.py", "scripts/ci/paths.py", "scripts/ci/test_ci.py"]
# Spec files holding repository governance metadata validated only by the scripts lane (never read by platform builds).
SCRIPTS_ONLY_PATHS = ("spec/cross-client-tracking.yaml",)


def select(paths, all_platforms=False):
    shared = all_platforms or any(fnmatch.fnmatchcase(path, pattern) for path in paths for pattern in SHARED)
    platform_paths = [path for path in paths if path not in SCRIPTS_ONLY_PATHS]
    selected = {}
    for platform in _BASE_FILTERS:
        if shared:
            selected[platform] = True
            continue
        candidate_paths = paths if platform == "scripts" else platform_paths
        base_patterns = _BASE_FILTERS[platform]
        matched = any(fnmatch.fnmatchcase(path, pattern) for path in candidate_paths for pattern in base_patterns)
        if not matched and platform == "web" and candidate_paths:
            matched = any(fnmatch.fnmatchcase(path, pattern) for path in candidate_paths for pattern in FILTERS["web"])
        selected[platform] = matched
    if not selected["desktop"] and any(path.startswith("scripts/mock/") and path.endswith(".py") for path in paths):
        # The synthetic minimal repositories used by the Web planner have no mock registry and no desktop input.
        registry = ROOT / "scripts/mock/mock_domains.py"
        if registry.is_file():
            selected["desktop"] = any(fnmatch.fnmatchcase(path, pattern) for path in paths
                                      for pattern in mock_domain_inputs())
    return selected


LANES = tuple(name for name in _BASE_FILTERS if name != "image")


def head_parents():
    """HEAD's parents, first parent first."""
    return subprocess.check_output(["git", "rev-parse", "HEAD^@"], timeout=30).decode().split()


ZERO_SHA = "0" * 40


def resolve_base(base=None, event=None, parents=()):
    if base:
        return base
    event = event or {}
    if "pull_request" in event:
        pull = event["pull_request"]
        # actions/checkout checks out refs/pull/<n>/merge: first parent the base branch as it is now, second the PR
        # head. base.sha is where the PR was opened and does not move as the base branch advances; comparing with it
        # would count every commit that landed since as the PR's.
        head = pull.get("head", {}).get("sha")
        if head and len(parents) == 2 and parents[1] == head:
            return parents[0]
        return pull["base"]["sha"]
    if "merge_group" in event:
        return event["merge_group"]["base_sha"]
    if "before" in event and "commits" in event:
        before = event.get("before") or ""
        if before and before != ZERO_SHA:
            return before
        return "HEAD~1"
    return "origin/main"


def select_lanes(paths, lanes="auto", all_platforms=False):
    if all_platforms or lanes == "all":
        return select([], True)
    if lanes == "auto":
        return select(paths)
    requested = {name.strip() for name in lanes.split(",")}
    unknown = requested - set(LANES)
    if unknown:
        raise ValueError(f"Unknown lanes: {', '.join(sorted(unknown))}; use auto, all, or {','.join(LANES)}")
    return {name: name in requested for name in FILTERS}


def _commit_oid(ref):
    result = subprocess.run(
        ["git", "rev-parse", "--verify", "--quiet", "--end-of-options", f"{ref}^{{commit}}"],
        capture_output=True,
        text=True,
        timeout=30,
    )
    return result.stdout.strip() if result.returncode == 0 else None


def _has_merge_base(base_oid):
    result = subprocess.run(
        ["git", "merge-base", base_oid, "HEAD"],
        capture_output=True,
        timeout=30,
    )
    return result.returncode == 0


def _shallow_commits():
    result = subprocess.run(["git", "rev-parse", "--git-path", "shallow"], capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        return set()
    shallow_path = Path(result.stdout.strip())
    if not shallow_path.is_file():
        return set()
    return set(shallow_path.read_text(encoding="utf-8", errors="replace").split())


def _range_hits_shallow(base_oid):
    shallow = _shallow_commits()
    if not shallow:
        return False
    result = subprocess.run(["git", "rev-list", f"{base_oid}..HEAD"], capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        return True
    return bool(shallow.intersection(result.stdout.split()))


def _fetch_refspec(ref):
    if ref == "origin/main":
        return "+refs/heads/main:refs/remotes/origin/main"
    if ref.startswith("origin/"):
        branch = ref[len("origin/"):]
        return f"+refs/heads/{branch}:refs/remotes/origin/{branch}"
    return ref


def _git_fetch(*args, git_filter="blob:none"):
    cmd = ["git", "-c", "protocol.version=2", "fetch", "--no-tags"]
    if git_filter:
        cmd.append(f"--filter={git_filter}")
    cmd.extend(args)
    subprocess.run(
        cmd,
        check=True,
        stdout=sys.stderr,
        timeout=180,
    )


_DEFAULT_LOCAL_MIRROR = Path("/var/cache/persona-git/persona.git")


def _alternate_object_dirs():
    """Return resolved object directories listed in `.git/objects/info/alternates`."""
    result = subprocess.run(
        ["git", "rev-parse", "--git-path", "objects/info/alternates"],
        capture_output=True, text=True, timeout=30,
    )
    if result.returncode != 0:
        return []
    alt_path = Path(result.stdout.strip())
    if not alt_path.is_file():
        return []
    base_dir = alt_path.parent.parent  # .git/objects
    dirs = []
    for raw_line in alt_path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        if len(line) >= 2 and line[0] == '"' and line[-1] == '"':
            line = line[1:-1]
        candidate = Path(line)
        if not candidate.is_absolute():
            candidate = (base_dir / candidate).resolve()
        if candidate.is_dir():
            dirs.append(candidate)
    return dirs


def _has_alternates():
    return bool(_alternate_object_dirs())


def _safe_directory_paths(repo_path):
    """Return deduplicated path strings for Git `safe.directory` (raw + resolved for symlinks)."""
    raw = str(repo_path)
    try:
        resolved = str(Path(repo_path).resolve())
    except OSError:
        resolved = raw
    return list(dict.fromkeys([resolved, raw]))


def _mirror_git_cmd(mirror_repo, *args):
    """Build a `git -C <mirror_repo>` command that trusts a root-owned runner mirror via `safe.directory`."""
    cmd = ["git"]
    for path in _safe_directory_paths(mirror_repo):
        cmd.extend(["-c", f"safe.directory={path}"])
    cmd.extend(["-C", str(mirror_repo), *args])
    return cmd


def _env_with_safe_directory(mirror_repo):
    """Return a subprocess env with `safe.directory` appended via `GIT_CONFIG_*` so child processes
    spawned by local `git fetch` (notably `git-upload-pack`) also trust a root-owned bare mirror."""
    env = dict(os.environ)
    try:
        count = int(env.get("GIT_CONFIG_COUNT", "0") or "0")
    except ValueError:
        count = 0
    for path in _safe_directory_paths(mirror_repo):
        env[f"GIT_CONFIG_KEY_{count}"] = "safe.directory"
        env[f"GIT_CONFIG_VALUE_{count}"] = path
        count += 1
    env["GIT_CONFIG_COUNT"] = str(count)
    return env


def _is_bare_git_repo(path):
    return (path / "HEAD").is_file() and (path / "objects").is_dir()


def _is_shallow_repo(repo_path=None):
    if repo_path is not None:
        cmd = _mirror_git_cmd(repo_path, "rev-parse", "--is-shallow-repository")
        result = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
        if result.returncode != 0:
            # Fail closed on mirror probe error so callers never prune shallow grafts against an unreadable mirror.
            return True
        return result.stdout.strip() == "true"
    result = subprocess.run(["git", "rev-parse", "--is-shallow-repository"], capture_output=True, text=True, timeout=30)
    return result.returncode == 0 and result.stdout.strip() == "true"


def _local_mirror_repo():
    """Discover a local bare mirror repository on the runner, if available.

    Prefers the bare repo owning any `.git/objects/info/alternates` entry (for example
    `/var/cache/persona-git/persona.git/objects` -> `/var/cache/persona-git/persona.git`), then
    falls back to `/var/cache/persona-git/persona.git` (or `PERSONA_GIT_MIRROR` when set).
    Returns `(repo_path, is_alternate)` or `(None, False)`.
    """
    for obj_dir in _alternate_object_dirs():
        if obj_dir.name == "objects" and _is_bare_git_repo(obj_dir.parent):
            return obj_dir.parent, True
    override = os.environ.get("PERSONA_GIT_MIRROR", "").strip()
    candidates = [Path(override)] if override else [_DEFAULT_LOCAL_MIRROR]
    for candidate in candidates:
        if _is_bare_git_repo(candidate):
            return candidate, False
    return None, False


def _mirror_has_commit(mirror_repo, oid):
    result = subprocess.run(
        _mirror_git_cmd(mirror_repo, "cat-file", "-e", f"{oid}^{{commit}}"),
        capture_output=True, timeout=30,
    )
    return result.returncode == 0


def _commit_parents(oid):
    result = subprocess.run(
        ["git", "cat-file", "-p", oid],
        capture_output=True, text=True, timeout=30,
    )
    if result.returncode != 0:
        return []
    parents = []
    for line in result.stdout.splitlines():
        if not line:
            break
        if line.startswith("parent "):
            parents.append(line.split()[1])
    return parents


def _prune_shallow_via_alternate_mirror(mirror_repo):
    """Remove `.git/shallow` boundary commits whose parents are already present in a complete
    local alternate mirror.

    Because the mirror is mounted in `.git/objects/info/alternates` and is non-shallow, any
    shallow graft commit whose parents already exist in the mirror has its full ancestry
    locally readable with zero object copying or remote network round trips.
    """
    if _is_shallow_repo(mirror_repo):
        return False
    result = subprocess.run(["git", "rev-parse", "--git-path", "shallow"], capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        return False
    shallow_path = Path(result.stdout.strip())
    if not shallow_path.is_file():
        return False
    shallow_oids = shallow_path.read_text(encoding="utf-8", errors="replace").split()
    if not shallow_oids:
        return False
    remaining = []
    pruned = 0
    for oid in shallow_oids:
        parents = _commit_parents(oid)
        if not parents:
            # Root commit has no parent; keeping it in `.git/shallow` is redundant and falsely
            # marks the repository/range as hitting a shallow boundary.
            pruned += 1
        elif all(_mirror_has_commit(mirror_repo, parent) for parent in parents):
            pruned += 1
        else:
            remaining.append(oid)
    if pruned == 0:
        return False
    if remaining:
        shallow_path.write_text("\n".join(remaining) + "\n", encoding="utf-8")
    else:
        shallow_path.unlink(missing_ok=True)
    print(
        f"paths: pruned {pruned} shallow boundary commit(s) via local alternate mirror {mirror_repo} "
        f"({len(remaining)} remaining)",
        file=sys.stderr,
    )
    return True


def _try_fetch_from_local_mirror(mirror_repo, *refspecs, unshallow=False):
    """Fetch requested refs from a local bare mirror (fast local I/O, no GitHub round trips).

    Never raises: if the mirror does not have a requested commit (e.g. PR-only commits or a few
    seconds of mirror sync lag), returns False so the caller falls back to `origin`.
    """
    if not refspecs:
        return False
    cmd = ["git"]
    for path in _safe_directory_paths(mirror_repo):
        cmd.extend(["-c", f"safe.directory={path}"])
    cmd.extend(["fetch", "--no-tags"])
    if unshallow and _is_shallow_repo():
        cmd.append("--unshallow")
    cmd.append(str(mirror_repo))
    cmd.extend(refspecs)
    result = subprocess.run(
        cmd,
        env=_env_with_safe_directory(mirror_repo),
        capture_output=True,
        text=True,
        timeout=120,
    )
    if result.returncode == 0:
        print(f"paths: fetched {', '.join(refspecs)} via local mirror {mirror_repo}", file=sys.stderr)
    return result.returncode == 0


def _try_heal_history_via_mirror(mirror_repo, is_alternate, base_oid, base_ref):
    """Use a local bare mirror to eliminate shallow boundaries backed by main/base history."""
    if mirror_repo is None:
        return
    if is_alternate:
        _prune_shallow_via_alternate_mirror(mirror_repo)
        return
    # Non-alternate local mirror: fetch main / base directly over local filesystem I/O.
    refs = []
    if base_oid and _mirror_has_commit(mirror_repo, base_oid):
        refs.append(base_oid)
    elif base_ref:
        refs.append(_fetch_refspec(base_ref))
    refs.append("+refs/heads/main:refs/remotes/origin/main")
    _try_fetch_from_local_mirror(mirror_repo, *dict.fromkeys(refs), unshallow=True)


def _is_promisor_repo():
    result = subprocess.run(["git", "config", "--bool", "--get", "remote.origin.promisor"], capture_output=True, text=True, timeout=30)
    return result.returncode == 0 and result.stdout.strip() == "true"


def _resolve_remote_branch_oid(branch):
    result = subprocess.run(
        ["git", "-c", "protocol.version=2", "ls-remote", "--heads", "origin", branch],
        capture_output=True,
        text=True,
        timeout=30,
    )
    if result.returncode != 0:
        return None
    for line in result.stdout.splitlines():
        parts = line.split()
        if len(parts) >= 2 and parts[1] == f"refs/heads/{branch}":
            return parts[0]
    return None


def _try_pin_origin_ref_locally(ref):
    """If `ref` is `origin/<branch>` and its remote tip commit is already present locally (for example via
    the checkout's depth=20 PR merge commit or a shared alternates object store), update `refs/remotes/origin/<branch>`
    directly without running `git fetch`."""
    if not ref.startswith("origin/"):
        return None
    branch = ref[len("origin/"):]
    remote_oid = _resolve_remote_branch_oid(branch)
    if remote_oid and _commit_oid(remote_oid) == remote_oid:
        subprocess.run(
            ["git", "update-ref", f"refs/remotes/origin/{branch}", remote_oid],
            check=True,
            timeout=30,
        )
        return remote_oid
    return None


def _default_fetch_filter():
    """Choose the fetch filter for targeted base/merge-base fetches.

    On a non-promisor repository that uses Git object alternates (e.g., self-hosted runners with a shared
    reference cache), mixing `--filter=tree:0` into a secondary fetch forces `index-pack --promisor` to run
    `pack-objects` to repack local links (~25s overhead, and prone to Git 2.56 `pack-objects` SIGABRT on
    partial/alternates links). In that case, omit `--filter` so `git fetch` stays non-promisor and fast.
    """
    if _has_alternates() and not _is_promisor_repo():
        return None
    return "tree:0"


def ensure_base(base, *, full_range=False, fetch_origin_main=False):
    """Ensure `base` resolves locally and shares a merge-base with HEAD in a shallow/partial checkout.

    Fetches only the targeted commit/branch (never all remote branches or tags). When a local bare mirror is
    available on the runner (discovered via `.git/objects/info/alternates` or `/var/cache/persona-git/persona.git`),
    resolves `base`/`origin/main` and prunes main-backed shallow boundaries locally before falling back to `origin`.
    When `full_range` is True, also deepens HEAD until every commit in `<base>..HEAD` is un-grafted so commit-message
    privacy scans and ratchet ancestry checks see the complete branch history.
    """
    fetch_filter = _default_fetch_filter()
    mirror_repo, mirror_is_alternate = _local_mirror_repo()
    head_oid = _commit_oid("HEAD")
    base_oid = _commit_oid(base)
    if base_oid is None:
        base_oid = _try_pin_origin_ref_locally(base)
    if base_oid is None and mirror_repo is not None and not mirror_is_alternate:
        if _try_fetch_from_local_mirror(mirror_repo, _fetch_refspec(base)):
            base_oid = _commit_oid(base)
    if base_oid is None:
        _git_fetch("--depth=50", "origin", _fetch_refspec(base), git_filter=fetch_filter)
        base_oid = _commit_oid(base)
    if base_oid is None:
        raise RuntimeError(f"Could not resolve base commit {base!r} after targeted fetch")

    if fetch_origin_main and _commit_oid("origin/main") is None:
        try:
            if _try_pin_origin_ref_locally("origin/main") is None:
                # Use depth=20 rather than depth=1 so when origin/main equals base_oid (the common PR merge
                # case), git does not graft base_oid into .git/shallow and falsely trigger --fetch-full-range
                # deepening on already-fetched history.
                _git_fetch("--depth=20", "origin", "+refs/heads/main:refs/remotes/origin/main", git_filter=fetch_filter)
        except subprocess.CalledProcessError:
            pass

    if mirror_repo is not None:
        if mirror_is_alternate and _is_shallow_repo():
            _prune_shallow_via_alternate_mirror(mirror_repo)
        elif not mirror_is_alternate and (not _has_merge_base(base_oid) or (full_range and _range_hits_shallow(base_oid))):
            _try_heal_history_via_mirror(mirror_repo, False, base_oid, base)

    if not _has_merge_base(base_oid):
        # Deepen both ends in bounded steps before falling back to single-ref unshallow.
        for deepen in (50, 200):
            refspecs = [r for r in dict.fromkeys([head_oid, _fetch_refspec(base)]) if r]
            _git_fetch(f"--deepen={deepen}", "origin", *refspecs, git_filter=fetch_filter)
            if mirror_repo is not None and mirror_is_alternate:
                _prune_shallow_via_alternate_mirror(mirror_repo)
            if _has_merge_base(base_oid):
                break
        if not _has_merge_base(base_oid):
            extra = ["--unshallow"] if _is_shallow_repo() else []
            refspecs = [r for r in dict.fromkeys([head_oid, _fetch_refspec(base)]) if r]
            _git_fetch(*extra, "origin", *refspecs, git_filter=fetch_filter)

    if full_range and _range_hits_shallow(base_oid):
        # For a shallow PR merge commit, `base..HEAD` can hit a shallow boundary on the second-parent chain
        # when the PR branched >20 main commits back; deepen in bounded steps (pruning any newly reached
        # main commits already present in the local mirror) before falling back to unshallow.
        for deepen in (64, 256):
            if head_oid:
                _git_fetch(f"--deepen={deepen}", "origin", head_oid, git_filter=fetch_filter)
                if mirror_repo is not None and mirror_is_alternate:
                    _prune_shallow_via_alternate_mirror(mirror_repo)
            if not _range_hits_shallow(base_oid):
                break
        if _range_hits_shallow(base_oid):
            extra = ["--unshallow"] if _is_shallow_repo() else []
            refspecs = [r for r in dict.fromkeys([head_oid, _fetch_refspec(base)]) if r]
            _git_fetch(*extra, "origin", *refspecs, git_filter=fetch_filter)

    return base_oid


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base")
    parser.add_argument("--all", action="store_true")
    parser.add_argument("--lanes", default="auto", help="auto, all, or comma-separated " + ",".join(LANES))
    parser.add_argument("--exclude", default="", help="comma-separated lanes to force false after selection")
    parser.add_argument("--print-base", action="store_true")
    parser.add_argument("--fetch-base", action="store_true",
                        help="in a shallow checkout, fetch only the target base/HEAD history needed for merge-base")
    parser.add_argument("--fetch-full-range", action="store_true",
                        help="with --fetch-base, also deepen HEAD so every commit in <base>..HEAD and origin/main is available")
    parser.add_argument("--web-inputs", action="store_true", help="print the files outside web/ that web/src and its tests read")
    parser.add_argument("--web-plan", action="store_true",
                        help="read changed paths from stdin, one per line, and print check-fast's web check: "
                             "a first line '<none|full|related> <reason>', then vitest related's files relative to web/")
    parser.add_argument("--lanes-for", action="store_true",
                        help="read changed paths from stdin, one per line, and print the lanes CI runs for them "
                             "(not image), space-separated on one line (check-fast names the ones it does not run)")
    parser.add_argument("--lanes-for-each", action="store_true",
                        help="read paths from stdin, one per line, and print --lanes-for of each path on its own, one "
                             "line per path in the same order (check-fast --each)")
    parser.add_argument("--web-plan-each", action="store_true",
                        help="read paths from stdin, one per line, and print the first line of --web-plan for each "
                             "path on its own, one line per path in the same order (check-fast --each)")
    args = parser.parse_args()
    if args.web_inputs:
        print("\n".join(web_inputs()))
        return
    if args.web_plan:
        mode, reason, files = web_plan([line for line in sys.stdin.read().splitlines() if line])
        print("\n".join([f"{mode} {reason}", *files]))
        return
    if args.lanes_for:
        selected = select([line for line in sys.stdin.read().splitlines() if line])
        print(" ".join(lane for lane in LANES if selected[lane]))
        return
    if args.lanes_for_each:
        for path in [line for line in sys.stdin.read().splitlines() if line]:
            selected = select([path])
            print(" ".join(lane for lane in LANES if selected[lane]))
        return
    if args.web_plan_each:
        for mode, reason, _ in web_plans([line for line in sys.stdin.read().splitlines() if line]):
            print(f"{mode} {reason}")
        return
    event_path = os.environ.get("GITHUB_EVENT_PATH")
    event = json.loads(Path(event_path).read_text()) if event_path else {}
    parents = head_parents() if not args.base and "pull_request" in event else ()
    base = resolve_base(args.base, event, parents)
    if args.fetch_base:
        ensure_base(base, full_range=args.fetch_full_range, fetch_origin_main=args.fetch_full_range)
    if args.print_base:
        # Resolve to a commit before exposing it to guards or path selection.
        sha = subprocess.check_output(["git", "rev-parse", "--verify", "--end-of-options", f"{base}^{{commit}}"], timeout=30).decode().strip()
        print(sha)
        if os.environ.get("GITHUB_OUTPUT"):
            with open(os.environ["GITHUB_OUTPUT"], "a") as output:
                output.write(f"base={sha}\n")
        return
    paths = []
    if not args.all and args.lanes == "auto":
        raw = subprocess.check_output(["git", "diff", "--name-only", "--no-renames", "-z", f"{base}...HEAD"], timeout=30)
        paths = raw.decode().split("\0")[:-1]
    try:
        selected = select_lanes(paths, args.lanes, args.all)
    except ValueError as error:
        parser.error(str(error))
    if args.exclude:
        excluded = {name.strip() for name in args.exclude.split(",") if name.strip()}
        unknown = excluded - set(LANES)
        if unknown:
            parser.error(f"Unknown excluded lanes: {', '.join(sorted(unknown))}; use {','.join(LANES)}")
        for name in excluded:
            selected[name] = False
    print(json.dumps(selected, sort_keys=True))
    if os.environ.get("GITHUB_OUTPUT"):
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            for platform, needed in selected.items():
                output.write(f"{platform}={str(needed).lower()}\n")


if __name__ == "__main__":
    main()
