"""Compare shared Web actions in Git objects, without loading the Web application.

Run with --base <commit> --head <commit> after npm ci --ignore-scripts in the trusted checkout's web/.
The head can be a topic branch or a precomputed merge commit. Exit 1 means new entries,
2 means the snapshots could not be verified. The incremental runner can call check(change, config).
"""
from __future__ import annotations

import argparse
from collections import Counter
from contextlib import contextmanager
from dataclasses import dataclass, field, replace
from functools import lru_cache
import json
import os
from pathlib import Path
import posixpath
import re
import shutil
import subprocess
import sys
import tempfile
from threading import Timer

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import ui_placement_parity as parity
from ui_governance import budgets, discovery, gates, slots
from ui_governance.slots import web_paths as web_graph_paths
from ui_governance.lexical import source_without_comments


PARSER = Path(__file__).with_name("web_ast.mjs")
LOCK = "web/package-lock.json"
SIDEBAR = "web/src/views/sidebar-placements.ts"
CHROME = "web/src/views/chat/conversation-chrome-placements.ts"
TYPESCRIPT = PARSER.resolve().parents[3] / "web/node_modules/typescript/lib/typescript.js"
EXTENSIONS = (".tsx", ".ts", ".jsx", ".js")
MAX_DEPTH = 6
CHAT_PREVIEW = "web/src/views/settings-v2/layout-workbench/preview/scenes/ChatScene.tsx"
WINDOWED_ROWS = "web/src/views/WindowedRows.tsx"


@dataclass(frozen=True)
class Entry:
    surface: str
    identity: str
    guarded: bool
    path: str = field(compare=False)
    line: int = field(compare=False)
    registered: bool = field(default=False, compare=False)
    hint: str = field(default="", compare=False)
    target: str = ""
    condition: str = ""
    via: tuple[str, ...] = field(default=(), compare=False)
    moved_helper: tuple[bool, str, str] | None = field(default=None, compare=False)
    managed: bool = field(default=False, compare=False)


def violations(before, after, moved=(), canon=None):
    """Match identical occurrences first. Hiding a permanent entry is not an addition.

    ``canon`` normalizes the path-bearing fields of both sides to the same repository-root spelling
    before counting, so a pure cross-directory move does not look like delete-plus-add. When it is
    given, the moved-loss selection uses its canonical new->old map.
    """
    if canon is not None:
        before = [canon.entry(entry) for entry in before]
        after = [canon.entry(entry) for entry in after]
        moved = canon.reverse
    base, head = Counter(before), Counter(after)
    removed = base - head
    added = head - base
    # Pure cross-file moves of unchanged, non-UI helper functions stay neutral: pair unmatched
    # entries across unregistered "Core UI in <path>" surfaces only when both carry the exact same
    # enclosing helper fingerprint and entry fields, never from or into a managed host and never
    # across ownership tiers.
    if added and removed:
        base_pool = Counter((entry, entry.moved_helper) for entry in before if entry.moved_helper is not None)
        head_pool = Counter((entry, entry.moved_helper) for entry in after if entry.moved_helper is not None)
        common = base_pool & head_pool
        base_left = base_pool - common
        head_left = head_pool - common
        removed_by_sig = {}
        for old_entry, helper in base_left:
            if removed[old_entry] <= 0 or old_entry.managed or old_entry.surface != "Core UI in " + old_entry.path:
                continue
            sig = (helper, old_entry.identity, old_entry.guarded, old_entry.target, old_entry.condition)
            removed_by_sig.setdefault(sig, []).append((old_entry, helper))
        for new_entry, helper in list(head_left):
            if added[new_entry] <= 0 or new_entry.managed or new_entry.surface != "Core UI in " + new_entry.path:
                continue
            sig = (helper, new_entry.identity, new_entry.guarded, new_entry.target, new_entry.condition)
            for old_entry, old_helper in removed_by_sig.get(sig, ()):
                if added[new_entry] <= 0 or head_left[(new_entry, helper)] <= 0:
                    break
                if old_entry.path == new_entry.path:
                    continue
                avail = min(added[new_entry], head_left[(new_entry, helper)],
                            removed[old_entry], base_left[(old_entry, old_helper)])
                if avail > 0:
                    added[new_entry] -= avail
                    head_left[(new_entry, helper)] -= avail
                    removed[old_entry] -= avail
                    base_left[(old_entry, old_helper)] -= avail
    offered = {entry.identity for entry in base if entry.surface == "offers"}
    mounted = {(entry.surface, entry.identity) for entry in base if entry.registered}
    failures = []
    if moved:
        # A moved caller also owns the controls reached through its imports.
        previous, current = (Counter((e.path, e) for e in entries
                                     if e.path in moved or any(p in moved for p in e.via))
                             for entries in (before, after))
        failures.extend(f"{path}: migration loses {entry.identity} on {entry.surface}" for path, entry in previous - current)
    for entry, count in added.items():
        if count <= 0:
            continue
        if entry.guarded:
            for old in removed:
                if not count:
                    break
                if (entry == replace(old, guarded=True, condition=entry.condition) and
                        (not old.guarded or old.condition and set(old.condition.split(" && ")).issubset(entry.condition.split(" && ")))):
                    used = min(count, removed[old])
                    removed[old] -= used
                    count -= used
        if entry.registered and entry.identity not in offered and (entry.surface, entry.identity) not in mounted:
            count -= 1
            mounted.add((entry.surface, entry.identity))
        if count > 0:
            description = f"{entry.identity} {entry.target} {entry.hint}".strip()
            failures.append(f"{entry.path}:{entry.line}: {entry.surface}: {count} new "
                            f"{'conditional' if entry.guarded else 'permanent'} {description}. "
                            "Use the registered placement for this slot.")
    return failures


def fetch_typescript(package, target):
    """Read only the compiler from the verified npm tarball. No npm or project configuration."""
    import base64
    import hashlib
    from http.client import HTTPException
    import io
    import tarfile
    from urllib.request import urlopen

    try:
        url = f"https://registry.npmjs.org/typescript/-/typescript-{package['version']}.tgz"
        with urlopen(url, timeout=30) as response:
            archive = response.read()
    except (OSError, HTTPException) as error:
        raise ValueError(f"Cannot download pinned TypeScript: {error}") from error
    digest = base64.b64encode(hashlib.sha512(archive).digest()).decode("ascii")
    if package["integrity"] != "sha512-" + digest:
        raise ValueError(f"TypeScript integrity mismatch against the base {LOCK}")
    try:
        with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as bundle:
            target.write_bytes(bundle.extractfile("package/lib/typescript.js").read())
    except (tarfile.TarError, KeyError) as error:
        raise ValueError(f"Cannot unpack the pinned TypeScript compiler: {error}") from error


@contextmanager
def locked_parser(change, config):
    if not shutil.which("node"):
        raise ValueError("Web host requires Node.js for TypeScript; install node on PATH")
    try:
        lock = change.repo.blobs(change.base, [LOCK])[LOCK]
        package = json.loads(lock)["packages"]["node_modules/typescript"]
        version = package["version"]
        if not re.fullmatch(r"\d+\.\d+\.\d+", version) or not package["integrity"]:
            raise ValueError("missing exact version or integrity")
    except (KeyError, TypeError, ValueError) as error:
        raise ValueError(f"Cannot read the TypeScript pin in the base {LOCK}: {error}") from error
    with tempfile.TemporaryDirectory(prefix="ui-typescript-") as directory:
        compiler = Path(os.environ.get("PERSONA_UI_TYPESCRIPT", TYPESCRIPT))
        if os.environ.get("PERSONA_UI_FETCH_TYPESCRIPT") == "1":
            compiler = Path(directory) / "typescript.js"
            fetch_typescript(package, compiler)
        if not compiler.is_absolute() or not compiler.is_file():
            raise ValueError(f"Missing TypeScript {version}; run npm ci --ignore-scripts in the trusted web directory")
        with parser(compiler, version, config) as parse:
            yield parse


def host_config(config, catalog):
    return {**config, "rowHosts": catalog.row_hosts, "bannerHosts": catalog.banner_hosts,
            "messageHosts": catalog.message_hosts, "actionHosts": catalog.action_hosts,
            "displayHosts": catalog.display_hosts, "composerHosts": catalog.composer_hosts,
            "essentialControls": catalog.essential_controls, "rootHosts": catalog.root_hosts,
            "moduleHosts": catalog.module_hosts}


@contextmanager
def parser(compiler=TYPESCRIPT, version="", config=None):
    """One trusted TypeScript process for both trees; never execute code from either tree."""
    if config is None:
        catalog = slots.local()
        config = host_config(catalog.web, catalog)
    config = {**config, "sidebarPlacements": SIDEBAR, "chromePlacements": CHROME}
    with subprocess.Popen(["node", str(PARSER), str(compiler), version], cwd=PARSER.parent,
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          text=True, encoding="utf-8") as process:
        @lru_cache(maxsize=None)
        def parse(path, text, optional=False, deps=()):
            # `deps` is a hashable tuple of (repo-relative path, source) seam files loaded from the SAME snapshot.
            files = {path: text}
            files.update(dict(deps))
            request = {"config": config, "path": path, "files": files, "optional": optional}
            print(json.dumps(request), file=process.stdin, flush=True)
            response = process.stdout.readline()
            if not response:
                raise ValueError(f"{path}: TypeScript parser stopped; run npm ci --ignore-scripts in the trusted web directory")
            result = json.loads(response)
            if "error" in result:
                raise ValueError(result["error"])
            return result["files"][path]

        timeout = Timer(120, process.kill)
        timeout.start()
        try:
            yield parse
        finally:
            timeout.cancel()
            process.stdin.close()


def candidates(owner, specifier):
    if not specifier.startswith("."):
        return []
    path = posixpath.normpath(posixpath.join(posixpath.dirname(owner), specifier))
    if not path.startswith("web/src/") or any(char in path for char in "*?[\\"):
        return []
    stem, extension = posixpath.splitext(path)
    if extension in (".tsx", ".ts"):
        return [path]
    if extension in (".jsx", ".js"):
        path = stem
    return [base + suffix for base in (path, path + "/index") for suffix in EXTENSIONS]


def caller_path(path):
    return (path.startswith("web/src/") and path.endswith((".tsx", ".jsx"))
            and not path.endswith((".test.tsx", ".test.jsx", ".spec.tsx", ".spec.jsx")))


WEB_PATH_TOKEN = re.compile(r"web/src/[^\s,;:'\"()\[\]{}]+")
REL_PATH_TOKEN = re.compile(r"(?<![\w.])(?:\.\.?/)[^\s,;:'\"()\[\]{}#]+(?:#[^\s,;:'\"()\[\]{}]+)?")
IMPORT_SPEC = re.compile(r"(import\s*\(\s*)(['\"])([^'\"]+)\2(\s*\))")
MODULE_SUFFIXES = (".tsx", ".ts", ".jsx", ".js")


def module_stem(path):
    """The extension-less, index-collapsed module identity of a repository path."""
    for suffix in MODULE_SUFFIXES:
        if path.endswith(suffix):
            path = path[: -len(suffix)]
            break
    if path.endswith("/index"):
        path = path[: -len("/index")]
    return path


class PathCanon:
    """Canonical repository-root spelling of every path embedded in a comparison.

    A cross-directory move rewrites relative import specifiers and the owner paths carried in
    surfaces, identities and visibility filters. Resolving a relative specifier against the
    declaring file and then mapping it through the unified old->new move table makes both sides of a
    pure move compare equal. The resolver is a pure snapshot transform: ``known`` is the set of
    blob paths from the Git trees and no filesystem read happens here.
    """

    def __init__(self, renames, known=()):
        self.renames = dict(renames or {})
        # Canonical destination -> canonical source, for the moved-loss selection.
        self.reverse = {}
        for old, new in self.renames.items():
            self.reverse.setdefault(self._follow(old), old)
        self.known = set(known or ())

    def _follow(self, path):
        seen = set()
        while path in self.renames and path not in seen:
            seen.add(path)
            path = self.renames[path]
        return path

    def same_module(self, left, right):
        """Whether two exact repository spellings name the same moved module.

        Unlike :meth:`canon_path`, this follows only authoritative rename keys and never the
        extension-less stem fallback, so two unrelated same-stem files cannot be equated. Both
        spellings converge on the rename chain's destination (an old path and its new path do).
        """
        if not left or not right:
            return False
        left, right = posixpath.normpath(left), posixpath.normpath(right)
        if left == right:
            return True
        return self._follow(left) == self._follow(right)

    def canon_path(self, path):
        """Map a repository-root path (possibly extension-less) to its canonical destination."""
        if not path:
            return path
        canonical = self._follow(path)
        if canonical != path:
            return canonical
        stem = module_stem(path)
        for old, new in self.renames.items():
            if module_stem(old) == stem:
                return self._follow(new)
        return path

    @lru_cache(maxsize=None)
    def resolve_module(self, declaring, spec):
        """Resolve a relative specifier to one repository-root module path.

        The two catalog passes can label new content with its retired alias (or vice versa), so a
        spec is tried against the declaring path and its move counterparts. A path that exists in
        either tree wins over a merely syntactic variant.
        """
        if not spec.startswith("."):
            return None
        owners = [declaring]
        for candidate in (self.renames.get(declaring), self.reverse.get(declaring)):
            if candidate and candidate not in owners:
                owners.append(candidate)
        variants = []
        for owner in owners:
            for variant in candidates(owner, spec):
                if variant not in variants:
                    variants.append(variant)
        if not variants:
            return None
        for variant in variants:
            if variant in self.known:
                return variant
        return variants[0]

    def canon_spec(self, declaring, spec):
        """Canonical extension-less module spelling of one import specifier."""
        resolved = self.resolve_module(declaring, spec)
        if resolved is None:
            return spec
        return module_stem(self.canon_path(resolved))

    def canon_target(self, declaring, target):
        """Normalize ``spec#symbol`` target strings while preserving the export symbol."""
        if not target:
            return target
        if "#" in target:
            spec, symbol = target.split("#", 1)
            return self.canon_spec(declaring, spec) + "#" + symbol
        return self.canon_spec(declaring, target)

    def canon_binding(self, declaring, spec):
        """Canonicalize the specifier half of a resolved ``binding()`` result."""
        if not spec:
            return spec
        return self.canon_spec(declaring, spec) if spec.startswith(".") else self.canon_path(spec)

    def canon_text(self, declaring, text):
        """Rewrite every path-like token in a surface, identity or filter fragment."""
        if not text:
            return text

        def import_repl(match):
            return match.group(1) + match.group(2) + self.canon_spec(declaring, match.group(3)) + \
                match.group(2) + match.group(4)

        text = IMPORT_SPEC.sub(import_repl, text)

        def rel_repl(match):
            token = match.group(0)
            if "#" in token:
                spec, symbol = token.split("#", 1)
                return self.canon_spec(declaring, spec) + "#" + symbol
            return self.canon_spec(declaring, token)

        text = REL_PATH_TOKEN.sub(rel_repl, text)
        text = WEB_PATH_TOKEN.sub(lambda match: self.canon_path(match.group(0)), text)
        return text

    def entry(self, entry):
        return replace(entry, path=self.canon_path(entry.path),
                       surface=self.canon_text(entry.path, entry.surface),
                       identity=self.canon_text(entry.path, entry.identity),
                       target=self.canon_target(entry.path, entry.target),
                       via=tuple(self.canon_path(path) for path in entry.via))

    def filters(self, counter):
        """Canonicalize the ``(path, value)`` keys of an action-visibility filter counter."""
        canonical = Counter()
        for (path, value), count in counter.items():
            canonical[(self.canon_path(path), self.canon_text(path, value))] += count
        return canonical


def header_ids(text):
    header = "core/conversation.header"
    return {entry for region, entry in parity.web_registry(source_without_comments(text), {header}) if region == header}


def relevant(before, changed, config):
    """Route existing roots and their local dependencies by path; discover new JSX callers in edited blobs."""
    if slots.web_paths(config).intersection(changed):
        return True
    if parity.WEB in changed:
        original, merged = before.get(parity.WEB), changed[parity.WEB]
        if not original or not merged or header_ids(original.decode()) != header_ids(merged.decode()):
            return True
    host = config["container"]["path"]
    for files in (before, changed):
        for path, data in files.items():
            if not data or not caller_path(path):
                continue
            source = source_without_comments(data.decode("utf-8"))
            if re.search(r"\b(?:headerActions|panel|actions)\s*=", source):
                imports = re.findall(r'''["'](\.[^"'\n]*)["']''', source)
                if any(host in candidates(path, specifier) for specifier in imports):
                    return True
    return False


MAX_SEAM_ROUNDS = 6


def enrich_seam_module(parse, read, path, text, optional=False):
    """Resolve typed-seam aliases entirely from the current reviewed snapshot.

    The AST parser never reads disk: it reports the relative candidate modules its import/export walk could not
    find in the supplied `files` map. Load exactly those candidates through this snapshot's own reader (the base
    or merged tree) and retry, so the two trees stay strictly isolated even though one Node process serves both.
    """
    deps: dict[str, str] = {}
    tried: set[str] = set()
    module = parse(path, text, optional)
    for _ in range(MAX_SEAM_ROUNDS):
        missing = [candidate for candidate in (module.get("missingSeams") or ()) if candidate not in tried]
        if not missing:
            return module
        tried.update(missing)
        loaded = read(missing) or {}
        added = False
        for candidate in missing:
            content = loaded.get(candidate)
            if content is None or candidate in deps:
                continue
            deps[candidate] = content
            added = True
        if not added:
            return module
        module = parse(path, text, optional, tuple(sorted(deps.items())))
    return module


def seam_host_matches(alias_host, host, canon=None):
    """Match a parser-resolved seam alias to the catalog-configured container.

    Each comparison pass keeps one catalog spelling of the managed container while the seam
    parser resolves the alias against the actual snapshot tree, so a pure move can present the
    old path on one side and the new path on the other. The authoritative move table equates the
    two spellings. With no canon table the match stays exact, preserving the non-migration path.
    """
    if not alias_host or not host:
        return False
    alias, expected = posixpath.normpath(alias_host), posixpath.normpath(host)
    if alias == expected:
        return True
    return canon.same_module(alias, expected) if canon is not None else False


def snapshot(read, parse, touched=(), config=None, optional=False, *, locate=candidates, canon=None):
    """Keep existing prop suppliers as roots for child-only edits and discover new callers in the diff."""
    config = slots.local().web if config is None else config
    host = config["container"]["path"]
    bindings = config["bindings"]
    callers = set(config["builders"]["callers"]) | {path for path in touched if caller_path(path)}
    roots = callers | {host, bindings["placements"], parity.WEB}
    sources = read(sorted(roots))
    modules = {path: sources.get(path) for path in roots}

    def load(paths):
        if not paths:
            return None
        missing = [path for path in paths if path not in modules]
        if missing:
            texts = read(missing)
            for path in missing:
                modules[path] = texts.get(path)
        for path in paths:
            text = modules[path]
            if text is not None:
                return path, parse(path, text)
        return None

    def resolve(path, module, name, seen=()):
        if (path, name) in seen or len(seen) >= MAX_DEPTH:
            return None
        seen = (*seen, (path, name))
        specifier, target = module["exports"].get(name, (None, name))
        if not specifier and target in module["components"]:
            return path, module, target
        if not specifier and target in module["imports"]:
            specifier, target = module["imports"][target]
        for source in [specifier] if specifier else module["stars"]:
            imported = load(locate(path, source))
            if imported:
                found = resolve(*imported, target, seen)
                if found:
                    return found
        return None

    entries = []

    @lru_cache(maxsize=1)
    def registered_offers():
        binding = load([bindings["placements"]])
        registry = modules[parity.WEB]
        if not binding or not registry:
            return {}
        live = header_ids(registry)
        return {name: value for name, value in binding[1]["registered"].items() if value in live}

    def visit(path, module, mounts, owner="", seen=(), conditional=False, caller="", via=()):
        for mount in mounts:
            name = mount["name"]
            guarded = conditional or mount["guarded"]
            row = mount.get("surface")
            primitive = mount.get("primitive")
            component = not row and name[0].isupper() and not primitive
            boundaries = ("Dialog", "Modal", "Form")
            child = None
            if component and not name.endswith(boundaries) and len(seen) < MAX_DEPTH:
                child = resolve(path, module, mount["local"])
                if child:
                    name = child[2]
                    if name == "default":
                        name = Path(child[0]).stem
                        if name == "index":
                            name = Path(child[0]).parent.name
            if row or mount["interactive"] or (not owner and (primitive or not mount.get("wrapper"))):
                identity = (name + " " + mount["id"]).strip()
                if mount["id"].startswith(("id=", "key=", "data-ui-placement=", "placementId=")):
                    identity = "action " + mount["id"]
                offer = mount.get("offer")
                registered = None
                if offer and bindings["placements"] in locate(path, offer[0]):
                    registered = registered_offers().get(offer[1])
                    if registered:
                        identity = f"action id={registered}"
                surface = row or mount["bucket"]
                if caller:
                    surface += " from " + caller
                if owner:
                    surface += " via " + owner
                target = mount.get("target", "")
                # The shell graph is a managed core host: use the narrow shell-only name rule so a
                # renamed callback (`onConfirm`/`onStop`/`expand`) cannot wash a new business action.
                if not discovery.shell_atomic(target or name):
                    entries.append(Entry(surface, identity, guarded, path, mount["line"], bool(registered),
                                         mount.get("hint", ""), target,
                                         mount.get("condition", "") if name != bindings["menu"] else "", via=via))
            if child:
                child_path, child_module, symbol = child
                edge = (child_path, symbol)
                if edge not in seen and not symbol.endswith(boundaries):
                    visit(child_path, child_module, child_module["components"][symbol], owner or name,
                          (*seen, edge), bool(owner) and guarded, caller, (*via, path))

    header = load([host])
    if not header:
        raise ValueError(f"{host}: missing conversation header host")
    visit(*header, header[1]["slot"])
    for path in config["container"]["shellHeaders"]:
        shell = load([path])
        if shell:
            visit(*shell, shell[1]["slot"], caller=path)
    for path, names in (*bindings["renderers"].items(), *config["builders"]["arrays"].items()):
        renderer = load([path])
        if renderer:
            for name in names:
                components = renderer[1]["components"]
                if optional and name not in components:
                    continue
                if name not in components:
                    raise ValueError(f"{path}: missing slot renderer {name}")
                visit(*renderer, components[name], owner=name)
    for path in sorted(callers | {host}):
        text = modules[path]
        # Resolve each supplied JSX binding in its own tree. Neither the filename
        # nor the local import alias has to survive a host move.
        if not text:
            continue
        module = enrich_seam_module(parse, read, path, text)
        hook_aliases = module.get("hookAliases") or {}
        for supplied in module["supplied"]:
            binding = module["imports"].get(supplied["local"])
            # Seam components (e.g. `const { ChatView } = useChatSurface()`) are resolved to their real host module by
            # the parser, so the supplied header/panel mounts stay reachable through the contract seam.
            alias_host = hook_aliases.get(supplied["local"])
            alias_matches = seam_host_matches(alias_host, host, canon)
            if ((path == host and not binding) or (binding and host in locate(path, binding[0]))
                    or alias_matches):
                visit(path, module, supplied["mounts"], caller=path, via=(host,))
    return entries


# Avoid starting Node for copy, model-only files and plain layout changes. The
# parser decides whether a signal is real and compares both complete blobs.
JSX = re.compile(rb"<(?:[A-Z]|button\b|option\b|a\b|input\b)")
SIGNAL = re.compile(rb"chatSlots|newAgentSlots|tasksSlots|settingsRows|shellSlots|SlotFillers|settingsRowFillers|"
                    rb"useModuleSlot|registerModule|shellProjection|moduleSlots|callPlacement|root-overlay|register(?:ContextCommands|SidePanel|Global|Root|Shell)|"
                    rb"createPortal|createRoot|hydrateRoot|useSidePanelHost|on(?:Click|Select|Press)|\b(?:click|role|action|run|command)\s*[:(]|"
                    rb"contextMenus|addEventListener|createElement|\.concat\(|\.visibility\s*[!=]=|"
                    rb"\b(?:clients|hosts|surfaces|positions|formFactors|platforms)\s*:\s*\[|"
                    rb"\.\.\.(?:ordered|sorted)|\.(?:push|unshift)\(|"
                    rb"(?i:actions?|tools?|buttons?|filters?|options?|tabs?|shortcuts?|menus?|commands?|categories|"
                    rb"badges?|features?|toolbar|overflow|items|out)\s*(?:[=:]\s*\[|\.(?:push|concat|unshift|filter))")


def signals(path, data):
    return data and (SIGNAL.search(data) or path.endswith((".jsx", ".tsx")) and JSX.search(data))


def row_placements(read, parse):
    """Only IDs in both the sidebar binding and the public Web registry can authorize a mark."""
    sources = read([SIDEBAR, parity.WEB])
    if SIDEBAR not in sources or parity.WEB not in sources:
        return {}
    region = "core/navigation.sidebar-conversations"
    live = {entry for area, entry in parity.web_registry(source_without_comments(sources[parity.WEB]), {region})
            if area == region and entry.startswith("core/navigation.conversation-row-")}
    return {name: entry for name, entry in parse(SIDEBAR, sources[SIDEBAR])["registered"].items() if entry in live}


PROJECTION_BINDING_SUFFIX = "-placements.ts"


def projection_credit(item, path, module, summaries, parse, locate, read, facts):
    """Prove one JSX control is the final rendered face of one registered projection entry.

    The correspondence is one-to-one and fail-closed. Every link below must hold:
    the control's placement attribute is an imported wire-ID constant from a typed
    ``*-placements.ts`` binding; that binding declares the entry hidden by default and
    maps the exact projection field the control's positive gate reads from the same
    entry constant; the project function is imported from that same binding; and the
    trusted facts (Go catalog + Web registry) confirm the entry is hidden and the host
    is a recognized consumer. An entry covered by a
    trusted-base region pinned budget (budgets.py) may start at its pinned value on the
    same terms. An entry covered by a parent gate proven off by default in the trusted
    base (gates.py) may likewise start
    at the non-hidden value the Go catalog and typed binding both declare. Returns the
    stable entry id, or None.
    """
    ref = item.get("projectionRef")
    if not ref or not facts:
        return None
    const_name = ref.get("placementConst")
    if not const_name:
        # A bare string literal cannot prove its projection source; fail closed.
        return None
    imported = module["imports"].get(const_name)
    if not imported:
        return None
    specifier, _symbol = imported
    binding_paths = [p for p in locate(path, specifier) if p.endswith(PROJECTION_BINDING_SUFFIX)]
    if not binding_paths:
        return None
    binding_path = binding_paths[0]
    binding = summaries.get(binding_path)
    if binding is None and read:
        text = read([binding_path]).get(binding_path)
        if text is not None:
            binding = parse(binding_path, text)
    if not binding:
        return None
    entry_id = binding.get("constants", {}).get(const_name)
    if not entry_id or not isinstance(entry_id, str) or not entry_id.startswith(("core/", "module/")):
        return None
    fact = facts.get(entry_id)
    if not fact:
        return None
    if fact.get("hidden"):
        expected = "hidden"
    elif fact.get("gate") and fact.get("default") in ("more", "pinned"):
        # The parent gate is proven default-off by the trusted base; the catalog value it declares is the expected one.
        expected = fact["default"]
    elif fact.get("budget") and fact.get("default") == "pinned":
        # The trusted-base region pinned budget objectively covers this entry's pinned default (a free low-density
        # slot or a high-density swap); the catalog and typed binding both declare pinned.
        expected = "pinned"
    else:
        return None
    if path not in fact.get("hosts", ()):
        return None
    declared = next((b for b in binding.get("projectionBindings", [])
                     if any(e.get("const") == const_name and e.get("entry") == entry_id for e in b["entries"])), None)
    if not declared:
        return None
    entry_decl = next(e for e in declared["entries"] if e["const"] == const_name)
    # The typed binding and the trusted Go/registry facts must both say hidden or the objectively authorized value.
    if entry_decl.get("defaultVisibility") != expected:
        return None
    gate = ref.get("gate") or {}
    field = gate.get("field")
    if not field or gate.get("negated"):
        return None
    if binding.get("projectionGates", {}).get(field) != const_name:
        return None
    project_name = gate.get("project")
    project_import = module["imports"].get(project_name) if project_name else None
    if not project_import or project_import[0] != specifier:
        return None
    if project_name not in binding.get("projectionBuilders", []):
        return None
    return entry_id


def projection_facts(registry_text, go_defaults, gated=None, budget_entries=None):
    """Build entry -> {hidden, default, gate, budget, hosts, region} from the Web registry and trusted Go defaults.

    ``go_defaults`` maps ``(region, entry)`` to a parity ``Default``. ``gated`` is a
    ``gates.Evaluation`` whose trusted-off region/entry bindings authorize the declared
    non-hidden default. ``budget_entries`` is the frozenset of ``(region, entry)`` pairs
    that ``budgets.covered_entries`` proves the trusted-base pinned budget covers. Hosts are the
    registry region declaration's explicit ``migratedHosts`` consumer paths: the
    official way a region names the pages allowed to render its controls. Parsing each
    ``items(...)``/``surface(...)`` declaration as one balanced unit keeps a host bound
    to its own region even when entry names repeat.
    """
    facts = {}
    if not registry_text:
        return facts
    registry = source_without_comments(registry_text)
    # Mirror parity.web_registry's area/declaration split so migratedHosts (a sibling
    # of the spread items() call in the same object declaration) is bound to its region.
    hosts_by_region = {}
    try:
        registry_body = parity.body(r"\bWEB_UI_PLACEMENT_REGISTRY\s*=\s*\{", registry)
        for _header, area in parity.blocks(parity.STRING + r"\s*:\s*\[", registry_body):
            for declaration in parity.parts(area):
                call = re.search(r"\b(items|surface)\s*\(", declaration)
                if not call:
                    continue
                try:
                    args = parity.parts(parity.body(r"\(", declaration))
                    region = parity.required(parity.STRING, next(args))
                except parity.PlacementError:
                    continue
                host_match = re.search(r"migratedHosts\s*:\s*\[([^\]]*)\]", declaration, re.S)
                if host_match:
                    hosts_by_region[region] = frozenset(
                        re.findall(r'''["']([^"']+)["']''', host_match.group(1)))
    except parity.PlacementError:
        # A malformed registry is already reported by the parity registry check; the
        # correspondence check simply grants no credit.
        return facts
    # A gate that graduates in this same change must not keep crediting its non-hidden controls; the graduation gate
    # in changed_ratchets reports the exposure, and the host guard withholds the projection credit too.
    graduating_pairs = set()
    for event in getattr(gated, "graduations", ()) or ():
        graduating_pairs.add(event.binding.pair)
    for region, entry_id in parity.web_registry(registry, set()):
        default = go_defaults.get((region, entry_id))
        gate_name = None
        if gated is not None:
            name = gated.gate_name(region, entry_id) or gated.gate_name(region, None)
            pair_graduates = (region, entry_id) in graduating_pairs or (region, "") in graduating_pairs
            if name and not pair_graduates:
                gate_name = name
        facts[entry_id] = {
            "hidden": bool(default is not None and default.default_visibility == "hidden"),
            "default": default.default_visibility if default is not None else None,
            "gate": gate_name,
            "budget": (region, entry_id) in (budget_entries or frozenset()),
            "hosts": hosts_by_region.get(region, frozenset()),
            "region": region,
        }
    return facts


def banner_placements(read, parse):
    """A banner needs a Web registration, a hidden default and a projected switch."""
    sources = read([CHROME, parity.WEB])
    if CHROME not in sources or parity.WEB not in sources:
        return {}
    region = "core/conversation.chrome"
    live = set(parity.web_registry(source_without_comments(sources[parity.WEB]), {region}))
    text = source_without_comments(sources[CHROME])
    for size in ("regular", "compact"):
        live.intersection_update((area, entry) for area, entry, default in parity.web_runtime({CHROME: text}, size)
                                 if default.default_visibility == "hidden")
    return {switch: (entry["id"], entry["symbol"]) for switch, entry in parse(CHROME, sources[CHROME])["registered"].items()
            if (region, entry["id"]) in live}


def page_entries(files, parse, owners, catalog, read=None, previous=None, *,
                 locate=candidates, prior_locate=candidates, row_ids=None, banner_ids=None,
                 projection_facts=None, canon=None):
    """Unregistered siblings still count when one slot in the file is registered."""
    def binding(path, module, local, resolve):
        if local not in module["imports"]:
            return ()
        specifier, symbol = module["imports"][local]
        if resolve is not candidates:
            paths = resolve(path, specifier)
            if paths:
                specifier = paths[0]
        return specifier, symbol

    def bind(path, module, local, resolve):
        # Normalize the resolved module spelling so a mount offset matches across a move.
        result = binding(path, module, local, resolve)
        if canon is not None and result:
            specifier, symbol = result
            result = (canon.canon_binding(path, specifier), symbol)
        return result

    # A renamed file is compared under its new key while the prior snapshot keeps the old key.
    previous_by_canon = {}
    if canon is not None and previous:
        previous_by_canon = {canon.canon_path(key): key for key in previous}

    def previous_key(path):
        if not previous:
            return None
        if path in previous:
            return path
        if canon is not None:
            return previous_by_canon.get(canon.canon_path(path))
        return None

    def is_windowed_rows_path(candidate):
        return candidate == WINDOWED_ROWS or (canon is not None and canon.same_module(candidate, WINDOWED_ROWS))

    def is_windowed_rows(path, module, name):
        imported = module["imports"].get(name)
        if not imported:
            return False
        specifier, symbol = imported
        return symbol == "WindowedRows" and any(is_windowed_rows_path(p) for p in locate(path, specifier))

    row_ids = row_ids or {}
    # Registered managed core shell/conversation hosts (slot-role hosts plus the Web header graph)
    # use the narrow dismiss-only name rule. Ordinary unregistered pages keep the broad verb-name
    # exemption because their bodies are governed by the page policy/page_roots instead.
    managed_web = set(catalog.roles) | web_graph_paths(catalog.web)
    summaries = {path: parse(path, text) for path, text in files.items()}
    entries, filters = [], Counter()

    # Components whose own definition contains a fully credited projection control.
    # A stable-key .map() mount of such a component is a data instance of that one
    # registered definition (the static JSX node is authored once), not a new control.
    credited_owners = {}
    if projection_facts:
        for path, module in summaries.items():
            owners_for_path = set()
            for item in module["entries"]:
                if item.get("projectionRef") and projection_credit(
                        item, path, module, summaries, parse, locate, read, projection_facts):
                    owner = item.get("owner")
                    if owner:
                        owners_for_path.add(owner)
            if owners_for_path:
                credited_owners[path] = owners_for_path

    # Attribute a direct extraction to its sole caller, so moving a button
    # across a file boundary cannot pay for a second mount or a different target.
    mounts = {}
    for path, module in summaries.items():
        if path in owners.pages:
            continue
        for item in module["entries"]:
            local = item["local"]
            if local in module["imports"] and not item.get("shadowed"):
                specifier, _ = module["imports"][local]
                paths = locate(path, specifier)
                child = next((p for p in paths if p in summaries), None)
                if child and child != path and child not in owners.pages and not owners.internal(child):
                    mounts.setdefault(child, []).append((path, item))

    extracted = {child: refs[0] for child, refs in mounts.items()
                 if len(refs) == 1 and summaries[child]["entries"]}
    frames = {child: ref for child, ref in extracted.items()
              if child in catalog.banner_hosts and ref[1].get("banner")}
    for path, module in summaries.items():
        slots = catalog.module_hosts.get(path, {})
        for part in module["contributions"]:
            name = part["name"]
            condition = part["condition"]
            owner = part["owner"]
            surface = "module-contributions in " + path + (" " + owner if owner else "")
            registered = name in slots.get("bindings", ()) and (not owner or owner in slots.get("containers", ()) or
                                                                owner in slots.get("builders", ()))
            entries.append(Entry(surface, name, bool(condition), path, part["line"], registered=registered,
                                 target=part["source"], condition=condition))
        root = catalog.root_hosts.get(path, {})
        for mount in module["overlays"]:
            condition = mount["condition"]
            name, owner = mount["name"], mount["owner"]
            registered = owner in root.get("containers", ()) and name in root.get("bindings", ())
            # All declared containers in the file share one mount per binding.
            surface = catalog.location(path, name if registered else owner) or "root-overlays in " + path
            entries.append(Entry(surface, name, bool(condition), path, mount["line"], registered=registered,
                                 target=mount["source"], condition=condition))
        if path in owners.pages:
            continue
        # One predicate per host: a managed shell/conversation host cannot wash a real action
        # through a broad verb-shaped callback name, including actions reached via local or
        # imported child components (the sub-action checks below).
        is_atomic = discovery.shell_atomic if path in managed_web else discovery.atomic
        existing = Counter()
        previews = set()
        # Local composition graph: a mounted local component may own no direct non-atomic action yet still render
        # governed controls through nested local components (e.g. the redesigned model panel). Follow the mount graph
        # so a catalog-declared container keeps its real reachability surface instead of being dropped as atomic.
        local_mounts: dict[str, set[str]] = {}
        for entry in module["entries"]:
            if entry.get("kind") == "mount" and entry.get("owner") and entry.get("local"):
                local_mounts.setdefault(entry["owner"], set()).add(entry["local"])
        action_cache: dict[str, bool] = {}

        def local_has_action(name: str, stack: tuple[str, ...] = ()) -> bool:
            if name in action_cache:
                return action_cache[name]
            if name in stack:
                return False
            direct = any(entry.get("owner") == name and entry.get("kind") != "mount"
                         and not is_atomic(entry.get("target") or entry.get("kind"))
                         for entry in module["entries"])
            if direct:
                action_cache[name] = True
                return True
            for child in local_mounts.get(name, ()):
                if child not in module["imports"] and local_has_action(child, (*stack, name)):
                    action_cache[name] = True
                    return True
            action_cache[name] = False
            return False
        prev_path = previous_key(path)
        if prev_path is not None:
            prior = parse(prev_path, previous[prev_path])
            existing.update((item["local"], bind(prev_path, prior, item["local"], prior_locate),
                             item["condition"], bool(item.get("shadowed")))
                            for item in prior["entries"] if item["kind"] == "mount")
            if path == CHAT_PREVIEW and read:
                regions = {item["preview"][0] for item in module["entries"] if item.get("preview")}
                registry = read([parity.WEB]).get(parity.WEB) if regions else None
                if registry:
                    previews = set(parity.web_registry(source_without_comments(registry), regions))
                    previews.difference_update(tuple(e["preview"]) for e in prior["entries"] if e.get("preview"))
        filters.update((path, value) for value in module["filters"])
        for item in module["entries"]:
            kind, local, target = item["kind"], item["local"], item["target"]
            # WindowedRows lays out its caller's rows in slices and draws no control or feed of its own;
            # its `items` prop is the row list, not an action/menu feed. Bind strictly to the real module.
            feed_host = item.get("feedHost")
            if kind == "feed items" and feed_host and not item.get("shadowed") and is_windowed_rows(path, module, feed_host):
                continue
            # Expand and collapse on a mode switch change the timeline itself.
            switch = catalog.display_hosts.get(path, {}).get(item["owner"]) == "containers"
            if is_atomic(target or kind) and not switch:
                continue
            if (banner := item.get("banner")) and not any(ref is item for _, ref in frames.values()):
                # Keep looking for ordinary controls below. Passive banners also count, even
                # when the component has no local import or actionable children.
                owner, mount = frames[path] if path in frames and previous is not None and path not in previous else (path, {})
                surface = catalog.location(owner, mount.get("banner", banner))
                imported = item.get("bannerImport")
                identity, registered = local, False
                for gate in item["bannerGates"]:
                    if not banner_ids or gate not in banner_ids:
                        continue
                    wire, symbol = banner_ids[gate]
                    if (item["id"] == "data-ui-placement=" + wire or
                            imported and imported[1] == symbol and CHROME in locate(path, imported[0])):
                        identity, registered = wire, True
                        break
                condition = item["condition"]
                if path in frames:
                    condition = " && ".join(filter(None, [frames[path][1]["condition"], condition]))
                entries.append(Entry(surface, f"banner {identity}", bool(condition), path, item["line"],
                                     registered=registered, target=local if registered else "", condition=condition))
            if item.get("inPlaceTitle"):
                # The row's own title in another state (web_ast.mjs inPlaceTitleEditor, #36345), not a new entry.
                continue
            if mark := item.get("mark"):
                placement = mark["placement"]
                imported = module["imports"].get(placement)
                wire = None
                if mark["literal"] and placement in row_ids.values():
                    wire = placement
                elif imported and SIDEBAR in locate(path, imported[0]):
                    wire = row_ids.get(imported[1])
                surface = catalog.location(path, mark["owner"])
                condition = item["condition"]
                label = f"row mark {wire or placement or local}"
                # Removing a text span's ID leaves plain text and no new mount to compare.
                if local == "span":
                    filters[path, f"{label} in {mark['owner']}"] = 1
                entries.append(Entry(surface, label, bool(condition), path,
                                     item["line"], registered=bool(wire), condition=condition))
                continue
            if local in module["imports"]:
                specifier, symbol = module["imports"][local]
                paths = locate(path, specifier)
                if not item.get("shadowed") and any(p in extracted and extracted[p][1] is item for p in paths):
                    continue
                if kind == "mount":
                    if any(p in owners.pages or owners.internal(p) for p in paths):
                        kind = "external " + local
                    elif any(p in catalog.roles for p in paths):
                        kind = "slot " + local
                    elif read and paths:
                        # Only follow newly mounted direct imports, never a project-wide graph.
                        key = local, bind(path, module, local, locate), item["condition"], bool(item.get("shadowed"))
                        if existing[key]:
                            existing[key] -= 1
                            continue
                        child = next(iter(read(paths).items()), None)
                        if not child:
                            continue
                        child_path, _ = child
                        child_module = parse(*child)
                        exported = child_module["exports"].get(symbol, (None, symbol))[1]
                        # WindowedRows builds its rendered ReactNode slice array in `out`; those target-less
                        # `item out` entries are row layout, not controls. Any real control still counts.
                        ignore_windowed_out = (not item.get("shadowed")
                                               and is_windowed_rows_path(child_path)
                                               and exported == "WindowedRows")
                        if not any(e["owner"] == exported and e["kind"] != "mount" and
                                   not (ignore_windowed_out and e["kind"] == "item out" and not e["target"]) and
                                   not is_atomic(e["target"] or e["kind"]) for e in child_module["entries"]):
                            continue
                        kind = "control " + local
                    else:
                        continue
                if symbol == "default":
                    kind = bind(path, module, local, locate)[0]
            elif kind == "mount":
                # Same atomic-operation rule as the imported-child path: a component
                # whose only non-mount entries are atomic actions (retry/close/…) owns
                # no new governed control. A component with any other action still counts,
                # including actions reached through nested local composition.
                if not local_has_action(local):
                    continue
                kind = "control " + local
            # A stable-key .map() instance of a component whose own definition carries
            # a fully credited projection control is data repetition of one authored
            # definition. The definition entry is credited once; the runtime row count is
            # data, not new controls. A static JSX duplicate has no dataInstance and
            # still counts, as does an index-keyed map (extractor marks it unstable).
            instance = item.get("dataInstance")
            if (kind.startswith("control ") and instance and instance.get("stable")
                    and local in credited_owners.get(path, set())):
                continue
            # Options of a fully credentialed <select> are enumeration data of that
            # one registered selector. <select> itself is not an extracted control, so
            # verify the container placement + projection chain directly from the
            # claim the AST attached to the option. An option with its own handler
            # has a non-empty target above and stays an independent control.
            enum_of = item.get("enumerationOf")
            if local == "option" and not target and enum_of and projection_credit(
                    {"projectionRef": enum_of}, path, module, summaries, parse, locate, read, projection_facts):
                continue
            registered = kind == "opt-in preference"
            if path == CHAT_PREVIEW and item.get("preview"):
                kind = "preview choice"
                registered = tuple(item["preview"]) in previews
            projection_id = projection_credit(item, path, module, summaries, parse, locate, read, projection_facts)
            if projection_id:
                # One stable entry identity per credited control; violations() still
                # offsets only one occurrence per (surface, identity), so a duplicate
                # mount of the same entry remains a failure.
                kind = "projection control"
                item = {**item, "id": f"action id={projection_id}"}
                registered = True
            owner, mount = extracted.get(path, (path, {}))
            condition = " && ".join(filter(None, [mount.get("condition"), item["condition"]]))
            position = item["position"] or mount.get("position")
            label = " ".join(filter(None, (kind, item["id"], target, position)))
            surface = (catalog.location(path, item["owner"]) or catalog.location(owner, mount.get("owner"))
                       or "Core UI in " + owner)
            helper = item.get("helper")
            moved_helper = None
            if (helper and not helper.get("ui") and not target and not registered
                    and path not in managed_web
                    and kind.startswith("item ") and not item["id"].startswith("role=")
                    and owner == path and surface == "Core UI in " + path):
                moved_helper = (owners.internal(path), helper["name"], helper["digest"])
            entries.append(Entry(surface, label, bool(condition), path, item["line"],
                                 registered=registered, condition=condition, via=(owner,),
                                 moved_helper=moved_helper, managed=path in managed_web))
    return entries, filters


def compare(base, head):
    """Compare two in-memory path-to-source mappings."""
    with parser() as parse:
        paths = base.keys() | head.keys()
        return violations(snapshot(lambda requested: base, parse, paths), snapshot(lambda requested: head, parse, paths))


def check(change, config, discover=(), owners=None, catalog=None, *, exact=True, extended=False, moves=None,
          canon=None):
    """Read just the two reachable graphs. A child-only edit can affect an unchanged host."""
    touched = set(change.touched)
    if not discover and not any(caller_path(path) or path.endswith(".ts") for path in touched):
        return []

    # Each pass uses one catalog spelling for the caller and its surface. Resolve
    # imports in the actual Git tree, then use that spelling for their targets.
    moves = moves or {}
    reverse = {new: old for old, new in moves.items()}
    moved, aliases = (reverse, moves) if extended else (moves, reverse)
    callers = touched - aliases.keys()

    def read(paths, merged=False):
        actual = {moved.get(p, p) if merged != extended else p: p for p in paths}
        updated = touched.intersection(actual) if merged else set()
        blobs = change.repo.blobs(change.base, [path for path in actual if path not in updated])
        if updated:
            blobs.update(change.as_merged(sorted(updated)))
        texts = {}
        for path, data in blobs.items():
            if data is not None:
                if not isinstance(data, bytes):
                    raise ValueError(f"{path}: resolve the merge conflict before checking the header")
                texts[actual[path]] = data.decode("utf-8")
        return texts

    def resolver(merged):
        if not moved:
            return candidates

        @lru_cache(maxsize=None)
        def locate(owner, specifier):
            if merged == extended:
                paths = candidates(owner, specifier)
            else:
                real = candidates(moved.get(owner, owner), specifier)
                paths = [aliases.get(p, p) for p in real if p not in moved]
            # Only the first live module identifies this import.
            files = read(paths, merged)
            return [p for p in paths if p in files][:1]

        return locate

    prior_locate, locate = resolver(False), resolver(True)
    if catalog:
        config = host_config(config, catalog)
        if owners:
            config["pageBodies"] = sorted(owners.pages)
    if canon is not None and canon.renames:
        # Pure path-equivalence metadata for the snapshot parser: it lets the seam alias gate
        # recognize the container under either tree spelling without reading disk or a tree.
        config = {**config, "pathRenames": dict(canon.renames)}
    with locked_parser(change, config) as parse:
        failures = []
        if exact:
            binding = config["bindings"]["placements"]
            if binding in moved:
                old, new = (parse(binding, read([binding], merged)[binding])["registered"] for merged in (False, True))
                if not old or old != new:
                    failures.append(f"{binding}: migration changes header placement bindings")
            original = (lambda p, t, optional=False, deps=(): parse(p, t, True, deps)) if extended else parse
            before = snapshot(read, original, callers, config, optional=extended,
                              locate=prior_locate, canon=canon)
            after = snapshot(lambda paths: read(paths, merged=True), parse, callers, config,
                             locate=locate, canon=canon)
            failures.extend(violations(before, after, moved, canon))
        if discover:
            def merged(paths):
                return read(paths, merged=True)

            # The correspondence facts are read from the trusted base tree plus the
            # merged Web registry: a PR cannot invent a hidden default for itself.
            base_registry = read([parity.WEB]).get(parity.WEB, "")
            merged_registry = merged([parity.WEB]).get(parity.WEB, base_registry)
            tree = change.repo.run(["ls-tree", "-r", "--name-only", "-z", change.base, "--", parity.CATALOG])
            catalog_paths = {p for p in tree.decode("utf-8", "surrogateescape").split("\0")
                             if parity.catalog_source(p)}
            # A feature PR adds its own region to an existing catalog file; include
            # touched catalog sources so the merged tree carries the new entry.
            catalog_paths |= {p for p in change.touched if parity.catalog_source(p)}
            go_base = change.repo.blobs(change.base, sorted(catalog_paths))
            go_merged = merged(sorted(catalog_paths))
            go_sources = {}
            for path in catalog_paths:
                data = go_merged.get(path) or go_base.get(path)
                if data is None:
                    continue
                if isinstance(data, bytes):
                    data = data.decode("utf-8", "replace")
                go_sources[path] = source_without_comments(data)
            # The hidden-by-default policy is enforced independently by the parity
            # snapshot/policy check that runs before this guard; here we only read
            # the effective Go defaults to corroborate the typed binding.
            go_defaults = {}
            web_projection = {}
            if go_sources:
                projection = parity.server_projection(go_sources)
                web_projection = projection
                for key, default in projection.items():
                    if key.host == "web":
                        go_defaults[(key.region, key.entry_id)] = default
            # Region pinned budgets are trusted-base only; they credit the pinned controls the capacity
            # contract objectively admits (a free low-density slot or a high-density swap).
            budget_table = budgets.parse(read([budgets.PATH]).get(budgets.PATH))
            budget_entries = budgets.covered_entries(budget_table, web_projection)
            # Parent gates: candidate bindings, trusted-base feature/module state. A malformed or conflicting gate
            # input is a verification error here, matching the parity gate's fail-closed handling.
            gate_evaluation = None
            try:
                gate_evaluation = gates.evaluate(*gates.context_from_change(change))
            except (ValueError, KeyError, TypeError, AttributeError) as error:
                raise ValueError(f"parent gate input cannot be verified ({error})") from error
            facts_before = projection_facts(base_registry, go_defaults, gate_evaluation, budget_entries)
            facts_after = projection_facts(merged_registry, go_defaults, gate_evaluation, budget_entries)
            prior = read(discover)
            rows = catalog.row_hosts.keys() & set(discover)
            banners = catalog.banner_hosts.keys() & set(discover)
            old, filters = page_entries(prior, parse, owners, catalog, locate=prior_locate,
                                        banner_ids=banner_placements(read, parse) if banners else None,
                                        row_ids=row_placements(read, parse) if rows else None,
                                        projection_facts=facts_before, canon=canon)
            new, kept = page_entries(merged(discover), parse, owners, catalog, merged, prior,
                                     locate=locate, prior_locate=prior_locate,
                                     banner_ids=banner_placements(merged, parse) if banners else None,
                                     row_ids=row_placements(merged, parse) if rows else None,
                                     projection_facts=facts_after, canon=canon)
            if canon is not None:
                filters = canon.filters(filters)
                kept = canon.filters(kept)
            failures.extend(violations(old, new, moved, canon))
            failures.extend(f"{path}: lost action visibility filter {value[:80]}" for path, value in filters - kept)
        return failures


def main():
    import changed_ratchets

    arguments = argparse.ArgumentParser(description=__doc__)
    arguments.add_argument("--root", type=Path, default=Path.cwd())
    arguments.add_argument("--base", required=True)
    arguments.add_argument("--head", required=True)
    args = arguments.parse_args()
    try:
        repo = changed_ratchets.Repository(args.root.resolve())
        change = changed_ratchets.Change(repo, args.base, args.head)
        failures = check(change, slots.Catalog(repo.blobs(change.base, [slots.PATH])[slots.PATH]).web)
    except (OSError, ValueError, changed_ratchets.CheckError) as error:
        print(f"Cannot verify Web host: {error}", file=sys.stderr)
        return 2
    if failures:
        print(*failures, sep="\n", file=sys.stderr)
        return 1
    print("Web host guard: no new shared actions")
    return 0


if __name__ == "__main__":
    sys.exit(main())
