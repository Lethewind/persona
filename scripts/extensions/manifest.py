#!/usr/bin/env python3
"""Read an extension's manifest: extensions/<id>/persona-extension.json, the one file an extension has.

  scripts/manifest.py path <id>       the manifest's path
  scripts/manifest.py version <id>    its version
  scripts/manifest.py packaged <id>   the runtime manifest: without source-only "tags" and "replaces"
  scripts/manifest.py ids             every extension in extensions/
  scripts/manifest.py check           every manifest is sound (what CI runs): id, version, tags, no retired files,
                                      its files and pack members are here, no reserved module feature names, no
                                      reserved first-party id taken over, no mcp_tools name a hub refuses (its
                                      id-derived prefix, the hub's own tool families: scripts/hub_tools.py),
                                      .github/CODEOWNERS owns every reserved path, and its planned market release
                                      fits the Hub schema
  scripts/manifest.py changed <ref>   the extensions whose version is not what it was at <ref> (new ones too)
  scripts/manifest.py last-released   the commit CI last released for (its newest "market: index after" commit)
  scripts/manifest.py base <ref>…     the first ref HEAD descends from: where a push's release diffs from
  scripts/manifest.py selected <id or ref>…   what scripts/ci.sh release releases: each id (also as extensions/<id>),
                                      and what changed since each git ref; anything else fails
"""
import json, os, posixpath, re, subprocess, sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import catalog
import icons

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
NEW, OLD = "persona-extension.json", "persona-plugin.json"
# What a hub takes as a market entry's tags (nwverse/persona server/internal/extension/market.go).
TAGS_MOST, TAG_LONGEST = 16, 24
# The directories scripts/package.sh copies into a package besides the manifest and the program.
PACKAGED_DIRS = ("skills", "assistant", "looks", "assets")
# macOS/editor junk by basename: AppleDouble ._* and .DS_Store (a stray ._* at the package root is a second
# top-level entry, so the hub finds no manifest) and Python's __pycache__/. scripts/package.sh excludes the same
# names from the tar; failing here names the file to remove before a package is ever built.
JUNK_NAMES = (".DS_Store", "__pycache__")
JUNK_PREFIXES = ("._",)
# Feature names only the hub announces (nwverse/persona#16254): the "modules" marker and each module's flag
# "module.<id>". A hub drops them from an extension's api.features; a manifest declaring one is refused here.
RESERVED_FEATURE, RESERVED_FEATURE_PREFIX = "modules", "module."
# First-party extension ids (nwverse/persona#16265; imessage reserved by nwverse/persona#16271 before its
# package is merged): the hub's own built-ins whose official package keeps their id, which the hub trusts beyond
# the catalog signature (a built-in's same-id handoff; office's host-granted skills).
# Anything merged to main is signed with the official key, so code owners review them: CODEOWNERS must own each one's
# extensions/<id>/, and scripts/ and .github/ that hold this list and that file. No extension may take one over
# through "replaces". Adding an id here is a change to scripts/, which its code owners review.
RESERVED_IDS = ("imessage", "office", "voice", "volc")
CODEOWNED = (".github/", "scripts/extensions/") + tuple("extensions/%s/" % i for i in RESERVED_IDS)
CODEOWNERS = os.path.join(ROOT, ".github", "CODEOWNERS")
CODEOWNERS_NAME = ".github/CODEOWNERS"


def ids():
    d = os.path.join(ROOT, "extensions")
    return sorted(e for e in os.listdir(d) if os.path.isdir(os.path.join(d, e))) if os.path.isdir(d) else []


def path(id):
    p = os.path.join(ROOT, "extensions", id, NEW)
    if not os.path.exists(p):
        sys.exit("extensions/%s has no %s" % (id, NEW))
    return p


def _no_duplicate_keys(pairs):
    # A repeated key is an error, not last-one-wins: a bad merge once shipped two "version" lines that parsers
    # (Python's json, Go's encoding/json, the hub) all accepted silently.
    seen = set()
    for k, _ in pairs:
        if k in seen:
            raise ValueError("manifest has a duplicate key %r" % k)
        seen.add(k)
    return dict(pairs)


def load(id):
    with open(path(id)) as f:
        return json.load(f, object_pairs_hook=_no_duplicate_keys)


def tags(id):
    return load(id).get("tags", [])


def replaces(id):
    return load(id).get("replaces", "")


def icon(id):
    return load(id).get("icon", "")


def packaged(id):
    """The runtime manifest: source-only tags/replaces/icon belong in the signed entry instead."""
    return catalog.source_entry(load(id))["manifest"]


def dumps(m):
    return json.dumps(m, ensure_ascii=False, indent=2) + "\n"


def git(*args):
    """Run git in ROOT, capturing text output. Callers interpret the status; every caller must distinguish a name
    git does not know from git itself failing (issue #100)."""
    try:
        return subprocess.run(["git", "-C", ROOT, *args], capture_output=True, text=True)
    except OSError as e:
        sys.exit("could not run git: %s" % e)


def version_at(ref, id):
    """The version at a git ref, or None when the extension wasn't there (also under its pre-monorepo path).
    git failing for any reason besides that absence is fatal: taken for absence it would mark every extension
    new and release it all (issue #100)."""
    for p in ("extensions/%s/%s" % (id, NEW), "extensions/%s/%s" % (id, OLD), "%s/%s" % (id, OLD)):
        r = git("show", "%s:%s" % (ref, p))
        if r.returncode == 0:
            return json.loads(r.stdout).get("version")
        # show fails both for a path that is not at the ref and when git is broken (an unreadable object). ls-tree
        # tells them apart: an absent path lists nothing, a present one lists a line, a broken git fails itself.
        t = git("ls-tree", ref, "--", p)
        if t.returncode != 0:
            sys.exit("git could not read %s at %s: %s" % (p, ref, (t.stderr or r.stderr).strip() or "git gave no error"))
        if t.stdout.strip():
            sys.exit("git show %s:%s failed though that path is in the tree: %s"
                     % (ref, p, r.stderr.strip() or "git gave no error"))
    return None


def is_commit(ref):
    r = git("rev-parse", "--verify", "--quiet", "--end-of-options", ref + "^{commit}")
    if r.returncode == 0:
        return True
    # --quiet silences only "no such revision"; an operational failure (a broken git, an unreadable repository)
    # still explains itself on stderr. Surface it rather than passing a broken git off as an unknown ref (#100).
    why = r.stderr.strip()
    if why:
        sys.exit("git could not resolve %r as a commit: %s" % (ref, why))
    return False


def changed(ref):
    """The extensions whose version is not what it was at ref. A ref git doesn't have fails: version_at could not tell
    it from one where no extension was there yet, and every extension would count as new."""
    if not is_commit(ref):
        sys.exit("%r is not a git commit here" % ref)
    return [id for id in ids() if version_at(ref, id) != load(id)["version"]]


INDEXED = re.compile(r"^market: index after ([0-9a-f]{7,40})$")


def last_released():
    """The commit CI last released for: the one its newest "market: index after <sha>" commit names (the index commit
    the release job pushes, .github/workflows/ci.yml), "" when HEAD has none."""
    r = git("log", "--format=%s", "-n", "500", "HEAD")
    if r.returncode != 0:
        sys.exit("git could not read the history: %s" % (r.stderr.strip() or "git gave no error"))
    for subject in r.stdout.splitlines():
        m = INDEXED.match(subject.strip())
        if m and is_commit(m.group(1)):
            return git("rev-parse", "--verify", "--quiet", m.group(1) + "^{commit}").stdout.strip()
    return ""


def base(*refs):
    """The first of refs that names a commit HEAD descends from, or "" when none does: where a push to main's release
    diffs from. CI gives last_released(), then the push's "before": GitHub keeps one waiting run per concurrency group
    and drops the one before it, so a push whose release was dropped while it waited is released by the next one."""
    for ref in refs:
        if not ref or set(ref) == {"0"}:
            continue
        if git("merge-base", "--is-ancestor", ref, "HEAD").returncode == 0:
            return ref
    return ""


def selected(args):
    """The extensions to release for scripts/ci.sh release's arguments: an id as scripts/release.sh takes it, or a git
    ref to release what changed since. A misspelled id must fail, not pass for a ref and select every extension."""
    out = []
    for a in args:
        id = a.rstrip("/")
        id = id[len("extensions/"):] if id.startswith("extensions/") else id
        if id in ids():
            out.append(id)
        elif is_commit(a):
            out += changed(a)
        else:
            sys.exit("%r is not an extension in extensions/ nor a git commit" % a)
    return out


def referenced(m):
    """The package paths a manifest references, as (what, path, kind): kind "skill" is a directory with SKILL.md,
    "file" a file. The hub refuses a package without them at install (nwverse/persona server/internal/extension).
    A skill or instructions with "source": "data" lives in the extension's data directory, which the extension
    writes at run time, so the package does not carry it."""
    c = m.get("contributes") or {}
    out = []
    if "icon" in m:
        out.append(("icon", m["icon"], "icon"))
    for s in c.get("skills") or []:
        if s.get("source") != "data":
            out.append(("skills %s: dir" % s.get("id"), s.get("dir"), "skill"))
    for p in c.get("prompts") or []:
        if p.get("kind") == "instructions" and p.get("source") != "data":
            out.append(("prompts %s: file" % p.get("id"), p.get("file"), "file"))
    for a in c.get("assistant") or []:
        for sk in a.get("skills") or []:
            out.append(("assistant %s: skills" % a.get("id"), sk, "skill"))
        for key in ("instructions", "gate"):
            if a.get(key):
                out.append(("assistant %s: %s" % (a.get("id"), key), a.get(key), "file"))
    for look in c.get("looks") or []:
        for size, p in sorted(((look.get("avatar") or {}).get("sizes") or {}).items()):
            out.append(("looks %s: avatar %s" % (look.get("id"), size), p, "file"))
        for state, s in sorted(((look.get("dot") or {}).get("states") or {}).items()):
            out.append(("looks %s: dot %s" % (look.get("id"), state), (s or {}).get("file"), "file"))
    return out


def inside(p):
    """A clean relative path inside the package, as the hub takes one (its checkPackagePath)."""
    return isinstance(p, str) and p not in ("", ".", "..") and not p.startswith(("/", "../")) and "\\" not in p \
        and posixpath.normpath(p) == p


def check_files(id, m):
    """Each path the manifest references is inside the extension, under a directory scripts/package.sh copies, and
    there: a path anywhere else would be left out of the package without a word."""
    bad = []
    root = os.path.join(ROOT, "extensions", id)
    for what, p, kind in referenced(m):
        where = "extensions/%s: %s %r" % (id, what, p)
        if not inside(p):
            bad.append("%s is not a path inside the package" % where)
        elif p.split("/", 1)[0] not in PACKAGED_DIRS:
            bad.append("%s is not under %s/: scripts/package.sh would leave it out" % (where, "/ or ".join(PACKAGED_DIRS)))
        elif kind == "icon":
            try:
                icons.validate_icon(root, p)
            except (ValueError, OSError) as e:
                bad.append("%s: %s" % (where, e))
        elif kind == "skill" and not os.path.isfile(os.path.join(root, p, "SKILL.md")):
            bad.append("%s has no SKILL.md" % where)
        elif kind == "file" and not os.path.isfile(os.path.join(root, p)):
            bad.append("%s is not a file in the extension" % where)
    return bad


def reserved_feature(f):
    return isinstance(f, str) and (f == RESERVED_FEATURE or f.startswith(RESERVED_FEATURE_PREFIX))


def check_features(id, m):
    """No feature flag a manifest declares is a reserved module name: not in contributes.api[].features, nor in a
    "features" list of any other contribution, nor in a top-level "features" or "api". Only the hub says which
    modules are present (from its own build or an approved installed provider); an extension cannot claim one."""
    bad = []

    def scan(where, value):
        if isinstance(value, list):
            for f in value:
                if reserved_feature(f):
                    bad.append("extensions/%s: %s declares the reserved feature %r; only the hub announces "
                               "%r and %s<id> flags" % (id, where, f, RESERVED_FEATURE, RESERVED_FEATURE_PREFIX))

    scan("features", m.get("features"))
    api = m.get("api")
    if isinstance(api, dict):
        scan("api.features", api.get("features"))
    contributes = m.get("contributes")
    if isinstance(contributes, dict):
        for point, items in sorted(contributes.items()):
            for item in items if isinstance(items, list) else [items]:
                if isinstance(item, dict):
                    scan("contributes.%s %s: features" % (point, item.get("id")), item.get("features"))
    return bad


def check_reserved(id, m):
    """No extension names a first-party id as its "replaces" predecessor: the hub would move that id's installations,
    settings and trust over to it. Whether one exists here yet makes no difference."""
    p = m.get("replaces")
    if p in RESERVED_IDS:
        return ["extensions/%s: replaces the reserved first-party id %r; only its own extensions/%s/ carries it"
                % (id, p, p)]
    return []


def codeowners():
    """CODEOWNERS as (directory, owners) rules in file order, and what is wrong with it. Each rule is an anchored
    directory "/<dir>/" owned by @user or @org/team handles, so a path's owners are the last rule whose directory holds
    it (GitHub's last match wins). A pattern this cannot evaluate (a wildcard, a file, an unanchored name) is refused,
    not guessed at."""
    try:
        with open(CODEOWNERS, encoding="utf-8") as f:
            lines = f.read().splitlines()
    except OSError as e:
        return [], ["%s: %s" % (CODEOWNERS_NAME, e.strerror or e)]
    rules, bad = [], []
    for n, line in enumerate(lines, 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        pattern, *owners = line.split()
        where = "%s:%d" % (CODEOWNERS_NAME, n)
        is_dir = pattern.endswith("/")
        segments = pattern[1:-1].split("/") if is_dir else pattern[1:].split("/")
        if (not re.fullmatch(r"/(?:[A-Za-z0-9._*-]+/)*(?:[A-Za-z0-9._*-]+/?)", pattern)
                or any(s in ("", ".", "..") for s in segments)):
            bad.append("%s: %r is not an anchored path like /scripts/extensions/" % (where, pattern))
        elif owners and any(not re.fullmatch(r"@[A-Za-z0-9-]+(?:/[A-Za-z0-9._-]+)?", o) for o in owners):
            bad.append("%s: %s needs one or more @user or @org/team owners" % (where, pattern))
        elif is_dir and owners:
            rules.append((pattern[1:], owners))
    return rules, bad


def check_codeowners():
    """CODEOWNERS owns every reserved path: each first-party extension's directory, scripts/ and .github/."""
    rules, bad = codeowners()
    for d in CODEOWNED:
        if not any(d.startswith(r) for r, _ in rules):
            bad.append("%s: no rule owns /%s; reserved first-party paths need code-owner review" % (CODEOWNERS_NAME, d))
    return bad


def check_pack(id, m):
    """A pack's members from its own market (no "market" of their own) are extensions of this repository."""
    bad, here = [], ids()
    for e in m.get("extension_pack") or []:
        member = e.get("id") if isinstance(e, dict) else None
        if isinstance(e, dict) and e.get("market"):
            continue
        if member == id:
            bad.append("extensions/%s: extension_pack lists the pack itself" % id)
        elif member not in here:
            bad.append("extensions/%s: extension_pack member %r is not an extension in extensions/" % (id, member))
    return bad


def is_junk(name):
    return name in JUNK_NAMES or any(name.startswith(p) for p in JUNK_PREFIXES)


def check_junk(id):
    """No macOS/editor junk under the trees scripts/package.sh copies verbatim: the tar excludes these basenames,
    so shipping them silently drops files at install time; a top-level ._* also hides the manifest from the hub."""
    bad = []
    root = os.path.join(ROOT, "extensions", id)

    def raise_error(e):
        raise e  # an unreadable tree must fail the check, not scan as clean

    for d in PACKAGED_DIRS:
        top = os.path.join(root, d)
        if not os.path.isdir(top):
            continue  # most extensions have neither directory; os.walk's NotFound is not junk to report
        for dirpath, dirnames, filenames in os.walk(top, onerror=raise_error):
            kept = []
            for name in dirnames:
                if is_junk(name):
                    rel = os.path.relpath(os.path.join(dirpath, name), root)
                    bad.append("extensions/%s: %s is packaging junk (._* AppleDouble, .DS_Store, __pycache__); "
                               "remove it" % (id, rel))
                else:
                    kept.append(name)  # no point descending into a directory that is itself junk
            dirnames[:] = kept
            for name in filenames:
                if is_junk(name):
                    rel = os.path.relpath(os.path.join(dirpath, name), root)
                    bad.append("extensions/%s: %s is packaging junk (._* AppleDouble, .DS_Store, __pycache__); "
                               "remove it" % (id, rel))
    return bad


def check():
    previous = {}
    if catalog.CATALOG.exists():
        try:
            _, market = catalog.verified()
        except (ValueError, OSError, TypeError, KeyError, subprocess.SubprocessError) as error:
            print(f"could not verify the signed catalog for manifest compatibility: {error}", file=sys.stderr)
            return False
        previous = {entry["manifest"]["id"]: entry for entry in market["extensions"]}
    import hub_tools  # here, not at the top: scripts/package.sh's copies of this file (and their tests) never check
    try:
        tools = hub_tools.load()
    except (ValueError, OSError) as error:
        print(f"could not read the hub's tool names (scripts/hub-tools.json): {error}", file=sys.stderr)
        return False
    bad, inventory, sources = [], [], []
    for id in ids():
        try:
            m = load(id)
        except ValueError as e:
            bad.append("extensions/%s: %s" % (id, e))
            continue
        sources.append(m)
        if m.get("id") != id:
            bad.append("extensions/%s: the manifest's id is %r, not the directory's name" % (id, m.get("id")))
        try:
            entry = catalog.source_entry(m)
            inventory.append(entry)
            if catalog.CATALOG.exists():
                catalog.check_source_release(entry["manifest"], previous.get(id))
        except ValueError as e:
            bad.append("extensions/%s: %s" % (id, e))
        t = m.get("tags", [])
        if not isinstance(t, list) or len(t) > TAGS_MOST or any(not isinstance(x, str) or not 0 < len(x) <= TAG_LONGEST for x in t):
            bad.append("extensions/%s: tags must be at most %d strings of 1 to %d characters" % (id, TAGS_MOST, TAG_LONGEST))
        # Generated or folded into the manifest now: scripts/package.sh writes persona-plugin.json, tags are in it.
        for gone in (OLD, "market.json"):
            if os.path.exists(os.path.join(ROOT, "extensions", id, gone)):
                bad.append("extensions/%s: no %s (one manifest: %s; see docs/reference.md)" % (id, gone, NEW))
        bad += check_files(id, m) + check_pack(id, m) + check_junk(id) + check_features(id, m) + check_reserved(id, m)
        # A hub refuses these at install (HTTP 400), after the package is built and published (nwverse/persona
        # server/internal/extension/mcp_tools.go): catch them before merge.
        bad += hub_tools.check_manifest(id, m, tools)
    bad += check_codeowners()
    try:
        icons.validate_registry(ROOT, sources)
    except (ValueError, OSError, KeyError, TypeError) as e:
        bad.append("icon-sources.json: %s" % e)
    try:
        catalog.validate_entry_identities(inventory)
    except ValueError as e:
        bad.append(str(e))
    for b in bad:
        print(b, file=sys.stderr)
    return not bad


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else ""
    if cmd == "path":
        print(path(sys.argv[2]))
    elif cmd == "version":
        print(load(sys.argv[2])["version"])
    elif cmd == "packaged":
        sys.stdout.write(dumps(packaged(sys.argv[2])))
    elif cmd == "ids":
        print("\n".join(ids()))
    elif cmd == "changed":
        print("\n".join(changed(sys.argv[2])))
    elif cmd == "base":
        print(base(*sys.argv[2:]))
    elif cmd == "last-released":
        print(last_released())
    elif cmd == "selected":
        print("\n".join(selected(sys.argv[2:])))
    elif cmd == "check":
        sys.exit(0 if check() else 1)
    else:
        sys.exit(__doc__)
