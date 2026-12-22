#!/bin/bash
# Build an extension for every platform its manifest names and pack it: dist/<id>-<version>.tar.gz (+ its sha256).
#   ./scripts/package.sh <id>          the extension is extensions/<id>/
# Install on the hub's machine: personad extension install file:/path/to/<id>-<version>.tar.gz
set -euo pipefail
cd "$(dirname "$0")/../.."
id="${1:?usage: scripts/extensions/package.sh <extension id>}"
id="${id%/}"; id="${id#extensions/}"
src="extensions/$id"
# Release bundles build into their own temporary dist directory and select one Manager platform. Unset keeps
# the standalone market-package behavior (every declared runtime platform, dist/ under the checkout).
dist="${PERSONA_PACKAGE_DIST:-dist}"
case "$dist" in /*) ;; *) dist="$PWD/$dist" ;; esac
target="${PERSONA_PACKAGE_TARGET:-}"
case "$target" in
  ""|linux-amd64|linux-arm64|darwin-amd64|darwin-arm64) ;;
  *) echo "PERSONA_PACKAGE_TARGET must be empty or one of linux-amd64, linux-arm64, darwin-amd64, darwin-arm64" >&2; exit 2 ;;
esac
if [ "$dist" = "/" ]; then echo "refusing to use / as the package dist directory" >&2; exit 2; fi
manifest=$(scripts/extensions/manifest.py path "$id")
version=$(scripts/extensions/manifest.py version "$id")
out="$dist/$id"
rm -rf "${out:?}" && mkdir -p "$out/bin"
# The manifest goes in under both names, without source-only tags/replaces/icon (scripts/extensions/manifest.py packaged).
# Hubs from before the rename to extensions (nwverse/persona#1844) read only persona-plugin.json, newer ones
# prefer persona-extension.json, and
# hubs from before tags (nwverse/persona#2424) refuse a manifest with them. Only persona-extension.json is committed;
# stop writing persona-plugin.json once the compatibility period ends (docs/reference.md, "Compatibility").
scripts/extensions/manifest.py packaged "$id" >"$out/persona-extension.json"
cp "$out/persona-extension.json" "$out/persona-plugin.json"
if [ -n "$target" ]; then
  # A Manager bundle carries only its own runtime binary, but keeps every Node and skill program declared for
  # other computers. Prune the packaged runtime map too, so the manifest and its file closure agree.
  python3 -I - "$out/persona-extension.json" "$out/persona-plugin.json" "$target" <<'PY'
import json, sys
current, legacy, target = sys.argv[1:]
with open(current, encoding="utf-8") as stream:
    manifest = json.load(stream)
runtime = manifest.get("runtime") or {}
command = runtime.get("command")
if isinstance(command, dict):
    if target not in command:
        raise SystemExit(f"{manifest['id']}: runtime.command has no {target} build")
    runtime["command"] = {target: command[target]}
data = json.dumps(manifest, ensure_ascii=False, indent=2) + "\n"
for path in (current, legacy):
    with open(path, "w", encoding="utf-8") as stream:
        stream.write(data)
PY
fi
build_manifest="$out/persona-extension.json"
# Package source-owned assets (icons and their licenses) alongside skills, instructions, looks and translations.
for extra in skills assistant looks assets l10n; do
  [ -d "$src/$extra" ] && cp -R "$src/$extra" "$out/"
done
# The packaged manifest owns the exact contents of each offline Web UI bundle.
python3 -I - "$src" "$out" "$id" <<'PY'
import base64
import hashlib
import json
import os
import pathlib
import posixpath
import re
import stat
import sys

src = pathlib.Path(sys.argv[1])
out = pathlib.Path(sys.argv[2])
ext_id = sys.argv[3]
web_root = src / "web"

ALLOWED_TIERS = ("static", "privileged")
# Persona Core schema/extension/view.schema.json#/$defs/Platform.
ALLOWED_CLIENTS = {"ios", "mac", "android", "web"}
PAGE_ID_RE = re.compile(r"[a-z0-9][a-z0-9_-]{0,31}")
BUNDLE_PATH_RE = re.compile(r"[A-Za-z0-9_.~-]*[A-Za-z0-9_~-](?:/[A-Za-z0-9_.~-]*[A-Za-z0-9_~-])*")
TEXT_EXTS = {".html", ".htm", ".css", ".js", ".mjs", ".cjs", ".json", ".svg", ".txt", ".xml"}
CODE_EXTS = {".html", ".htm", ".css", ".js", ".mjs", ".cjs"}
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"

REMOTE_URL_RE = re.compile(r"(?:https?|wss?|ftp)://|(?:src|href)\s*=\s*['\"]\s*//|url\(\s*['\"]?\s*//", re.IGNORECASE)
CROSS_LAYER_RE = re.compile(
    r"\.\./|\.\.\\|(?<![a-zA-Z0-9_./-])(?:/assets/|/?web/(?:static|privileged)\b)",
    re.IGNORECASE,
)
DATA_URI_RE = re.compile(
    r"(?<![a-zA-Z0-9_-])data:([a-zA-Z0-9.+-]+/[a-zA-Z0-9.+-]+(?:;[a-zA-Z0-9.=+-]+)*)?,([^'\"`\s)]*)",
    re.IGNORECASE,
)

FORBIDDEN_COMMON = (
    ("eval()", re.compile(r"\beval\s*\(")),
    ("new Function", re.compile(r"\bnew\s+Function\b")),
    ("WebAssembly", re.compile(r"\bWebAssembly\b")),
    ("<form>", re.compile(r"<\s*form\b", re.IGNORECASE)),
    ("<input type=password>", re.compile(r"<\s*input\b[^>]*\btype\s*=\s*['\"]?password\b", re.IGNORECASE)),
    ("<iframe>/<object>/<embed>", re.compile(r"<\s*(?:iframe|object|embed)\b", re.IGNORECASE)),
    ("document.write()", re.compile(r"\bdocument\.write\s*\(")),
    ("innerHTML/outerHTML/insertAdjacentHTML", re.compile(r"\b(?:innerHTML|outerHTML|insertAdjacentHTML)\b")),
    ("Canvas drawImage()", re.compile(r"\bdrawImage\s*\(")),
    ("XMLHttpRequest/WebSocket/EventSource/importScripts/sendBeacon", re.compile(r"\b(?:XMLHttpRequest|WebSocket|EventSource|importScripts|sendBeacon)\b")),
)
FORBIDDEN_STATIC_ONLY = (
    ("fetch()", re.compile(r"\bfetch\s*\(")),
    ("synchronous layout reads", re.compile(r"\b(?:getBoundingClientRect|offsetWidth|offsetHeight|clientWidth|clientHeight)\b")),
)


def fail(msg):
    raise SystemExit(f"web bundle check failed ({ext_id}): {msg}")


def is_junk(name):
    return name.startswith(".") or name == "__pycache__" or name.endswith(("~", ".pyc"))


def check_clients(item, allowed, label):
    if "clients" not in item:
        return allowed
    clients = item["clients"]
    if (
        not isinstance(clients, list)
        or not clients
        or any(not isinstance(c, str) or c not in allowed for c in clients)
        or len(set(clients)) != len(clients)
    ):
        fail(f"{label} has invalid clients: {clients!r}")
    return set(clients)


manifest = json.loads((out / "persona-extension.json").read_text(encoding="utf-8"))
ui = manifest.get("contributes", {}).get("ui", [])
pages = [item for item in ui if "web_bundle" in item]
if not pages and not web_root.exists() and not web_root.is_symlink():
    sys.exit(0)

allowed = check_clients(manifest, ALLOWED_CLIENTS, "extension manifest")
declared = {}
for item in ui:
    check_clients(item, allowed, f"UI item {item.get('id')!r}")
for item in pages:
    page_id = item.get("id")
    bundle = item["web_bundle"]
    if not isinstance(page_id, str) or not PAGE_ID_RE.fullmatch(page_id):
        fail(f"invalid web bundle page id: {page_id!r}")
    if not isinstance(bundle, dict) or bundle.get("tier") not in ALLOWED_TIERS:
        fail(f"UI item {page_id!r} has an invalid web_bundle tier")
    if page_id in declared:
        fail(f"duplicate web bundle declaration: {page_id!r}")
    declared[page_id] = bundle

if web_root.is_symlink() or not web_root.is_dir():
    fail("web/ must be an existing directory (not a symlink or file)")
if not declared:
    fail("web/ exists without any web_bundle declaration in persona-extension.json")

assets_out = out / "assets"
if assets_out.exists():
    for leaked in (assets_out / "web", assets_out / "web-manifest.json"):
        if leaked.exists() or leaked.is_symlink():
            fail(f"web bundle files must not leak into assets/: found {leaked.relative_to(out)}")

for entry in sorted(os.scandir(web_root), key=lambda e: e.name):
    if entry.is_symlink():
        fail(f"symlink not allowed under web/: web/{entry.name}")
    if entry.name not in ALLOWED_TIERS or not entry.is_dir(follow_symlinks=False):
        fail(f"web/ may only contain static/ and privileged/ directories, found web/{entry.name}")

for tier in ALLOWED_TIERS:
    tier_dir = web_root / tier
    if not tier_dir.exists():
        continue
    for page_entry in sorted(os.scandir(tier_dir), key=lambda e: e.name):
        page_id = page_entry.name
        if page_entry.is_symlink():
            fail(f"symlink not allowed: web/{tier}/{page_id}")
        if is_junk(page_id) or not PAGE_ID_RE.fullmatch(page_id):
            fail(f"invalid web bundle page id: web/{tier}/{page_id}")
        if not page_entry.is_dir(follow_symlinks=False):
            fail(f"web/{tier}/{page_id} must be a directory")
        bundle = declared.get(page_id)
        if bundle is None or bundle["tier"] != tier:
            fail(f"undeclared bundle: web/{tier}/{page_id}")
        del declared[page_id]

        bundle_src = tier_dir / page_id
        payload = {}

        def walk_bundle(cur_dir):
            for item in sorted(os.scandir(cur_dir), key=lambda e: e.name):
                name = item.name
                full = pathlib.Path(item.path)
                rel = full.relative_to(bundle_src).as_posix()
                if item.is_symlink():
                    fail(f"symlink not allowed in web/{tier}/{page_id}: {rel}")
                if is_junk(name):
                    fail(f"junk or hidden entry not allowed in web/{tier}/{page_id}: {rel}")
                if not BUNDLE_PATH_RE.fullmatch(rel) or posixpath.normpath(rel) != rel:
                    fail(f"invalid path in web/{tier}/{page_id}: {rel}")
                st = os.lstat(full)
                if stat.S_ISDIR(st.st_mode):
                    walk_bundle(full)
                elif stat.S_ISREG(st.st_mode):
                    payload[rel] = full.read_bytes()
                else:
                    fail(f"non-regular file not allowed in web/{tier}/{page_id}: {rel}")

        walk_bundle(bundle_src)

        # Static security and isolation checks across all bundle files.
        for rel in sorted(payload):
            data = payload[rel]
            ext = pathlib.Path(rel).suffix.lower()
            if ext not in TEXT_EXTS:
                continue
            try:
                text = data.decode("utf-8")
            except UnicodeDecodeError as exc:
                fail(f"web/{tier}/{page_id}/{rel} is not valid UTF-8: {exc}")
            if REMOTE_URL_RE.search(text):
                fail(f"remote URL forbidden in web/{tier}/{page_id}/{rel}")
            if CROSS_LAYER_RE.search(text):
                fail(f"cross-layer or parent-traversal reference forbidden in web/{tier}/{page_id}/{rel}")
            for match in DATA_URI_RE.finditer(text):
                meta = (match.group(1) or "").lower()
                b64 = match.group(2) or ""
                if meta != "image/png;base64":
                    fail(f"unverified data URI forbidden in web/{tier}/{page_id}/{rel}: data:{meta},...")
                try:
                    raw = base64.b64decode(b64, validate=True)
                except Exception as exc:
                    fail(f"invalid base64 PNG data URI in web/{tier}/{page_id}/{rel}: {exc}")
                if not raw.startswith(PNG_MAGIC):
                    fail(f"data:image/png payload failed PNG header verification in web/{tier}/{page_id}/{rel}")
            if ext in CODE_EXTS:
                for label, pattern in FORBIDDEN_COMMON:
                    if pattern.search(text):
                        fail(f"forbidden pattern {label} in web/{tier}/{page_id}/{rel}")
                if tier == "static":
                    for label, pattern in FORBIDDEN_STATIC_ONLY:
                        if pattern.search(text):
                            fail(f"forbidden static-tier pattern {label} in web/{tier}/{page_id}/{rel}")

        computed_files = [
            {
                "path": rel,
                "sha256": hashlib.sha256(payload[rel]).hexdigest(),
                "bytes": len(payload[rel]),
            }
            for rel in sorted(payload)
        ]

        declared_files = bundle.get("files")
        if not isinstance(declared_files, list) or any(
            not isinstance(file, dict) or not isinstance(file.get("path"), str) or type(file.get("bytes")) is not int
            for file in declared_files
        ):
            fail(f"invalid web_bundle.files for web/{tier}/{page_id}")
        if declared_files != computed_files:
            declared_paths = {file["path"] for file in declared_files}
            extra_files = sorted(payload.keys() - declared_paths)
            missing_files = sorted(declared_paths - payload.keys())
            if extra_files:
                fail(f"unregistered file(s) in web/{tier}/{page_id}: {', '.join(extra_files)}")
            if missing_files:
                fail(f"declared file(s) missing in web/{tier}/{page_id}: {', '.join(missing_files)}")
            fail(f"web_bundle.files digest/bytes/order mismatch for web/{tier}/{page_id}")

        entry_file = bundle.get("entry")
        if (
            not isinstance(entry_file, str)
            or entry_file not in payload
            or pathlib.Path(entry_file).suffix.lower() not in {".html", ".htm"}
        ):
            fail(f"web/{tier}/{page_id} has an invalid or missing HTML entry: {entry_file!r}")

        bundle_out = out / "web" / tier / page_id
        bundle_out.mkdir(parents=True, exist_ok=True)
        for rel in sorted(payload):
            dest = bundle_out / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(payload[rel])
            os.chmod(dest, 0o644)

if declared:
    missing = ", ".join(f"web/{bundle['tier']}/{page_id}" for page_id, bundle in sorted(declared.items()))
    fail(f"missing declared bundle directories: {missing}")
PY
# Native TypeScript source packages ship the import-free bundle and its verified digest.
if python3 -I -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("runtime", {}).get("mode") == "deno" else 1)' "$manifest"; then
  # A clean checkout has no build output. Compile through the extension's locked
  # public dependencies, not a pre-existing local bundle or an untracked SDK edit.
  if [ ! -x "$src/node_modules/.bin/esbuild" ]; then
    npm --prefix sdk/ts ci --ignore-scripts --registry=https://registry.npmjs.org --no-audit --no-fund
    npm --prefix "$src" ci --ignore-scripts --registry=https://registry.npmjs.org --no-audit --no-fund
  fi
  npm --prefix "$src" run build:source
  python3 -I - "$src" "$out" <<'PY'
import hashlib, json, pathlib, sys
src, out = map(pathlib.Path, sys.argv[1:])
m = json.loads((src / "persona-extension.json").read_text())
source = m["runtime"]["source"]
bundle = src / source["bundle"]
data = bundle.read_bytes()
if not data or hashlib.sha256(data).hexdigest() != source["sha256"]:
    raise SystemExit("source bundle digest does not match the manifest")
for name in ("persona-extension.json", "persona-plugin.json"):
    (out / name).write_bytes((out / name).read_bytes())
target = out / source["bundle"]
target.parent.mkdir(parents=True, exist_ok=True)
target.write_bytes(data)
PY
fi
# A Python extension (a requirements.txt next to its manifest) runs from its source as it is: the launcher in bin/, the
# program in src/ and the hash-locked requirements.txt it installs itself on first start. Not its tests; caches
# (__pycache__, *.pyc) and editor leftovers stay out, files are 0644 and launchers 0755.
if [ -f "$src/requirements.txt" ]; then
  cp -R "$src/bin" "$src/src" "$out/"
  cp "$src/requirements.txt" "$out/"
  python3 -I - "$out" <<'PY'
import os, shutil, sys
out = sys.argv[1]
for top in ("bin", "src", "skills", "assistant"):
    for dirpath, dirs, files in os.walk(os.path.join(out, top), topdown=True):
        for name in [n for n in dirs + files if n.startswith(".") or n.endswith(("~", ".pyc")) or n == "__pycache__"]:
            p = os.path.join(dirpath, name)
            shutil.rmtree(p) if os.path.isdir(p) else os.remove(p)
            if name in dirs:
                dirs.remove(name)
        for name in files:
            p = os.path.join(dirpath, name)
            if os.path.exists(p):
                os.chmod(p, 0o755 if top == "bin" else 0o644)
PY
fi
# A declarative extension (no runtime: skills, prompts, themes, a pack…) has no program to build. A command that is a
# string (a Python launcher) has none either: only a platform map is built with Go. Node programs use the same module
# and are built for every declared platform; when a Node path is also the Manager runtime path, build it only once.
# -I: with -c, Python would otherwise put the cwd (repo root, an untrusted PR tree in CI) first on sys.path,
# letting a planted json.py shadow the stdlib module. The snippet uses only stdlib json/sys and an explicit argv path.
python3 -I - "$build_manifest" <<'PY' |
import json, sys
with open(sys.argv[1], encoding="utf-8") as stream:
    manifest = json.load(stream)
jobs = set()
runtime = manifest.get("runtime") or {}
command = runtime.get("command")
if isinstance(command, dict):
    jobs.update(command.items())
node = manifest.get("node") or {}
command = node.get("command")
if isinstance(command, dict):
    jobs.update(command.items())
for platform, path in sorted(jobs):
    print(platform, path)
PY
while read -r plat path; do
  # In the extension's own module (extensions/<id>/go.mod): there is none at the repository root.
  build_env=(GOOS="${plat%-*}" GOARCH="${plat#*-}" CGO_ENABLED=0)
  case "$id:$plat" in
    agent-bypass-allow:darwin-*|ats:darwin-*) build_env+=(GOTOOLCHAIN=go1.26.11) ;;
  esac
  env "${build_env[@]}" go -C "$src" build -trimpath -buildvcs=false -ldflags "-s -w" -o "$out/$path" .
done
# A skill's programs (contributes.skills[].programs, nwverse/persona#16265): one build per platform the manifest names,
# darwin, linux or windows, at the package path it gives (the hub hands each computer its own platform's at
# skills/<dir>/bin/<name>). The program is the module's cmd/<name> when there is one, its root package otherwise.
python3 -I -c 'import json,sys
for s in json.load(open(sys.argv[1])).get("contributes", {}).get("skills", []):
    for name, c in sorted((s.get("programs") or {}).items()):
        for plat, path in sorted(c.items()):
            print(name, plat, path)' "$manifest" |
while read -r name plat path; do
  pkg=.
  [ -d "$src/cmd/$name" ] && pkg="./cmd/$name"
  env GOOS="${plat%-*}" GOARCH="${plat#*-}" CGO_ENABLED=0 go -C "$src" build -trimpath -buildvcs=false -ldflags "-s -w" -o "$out/$path" "$pkg"
done
rmdir "$out/bin" 2>/dev/null || true # nothing built: no empty bin/ in the package
# No macOS/editor junk in the archive, and no variable metadata: the same input tree must produce the same bytes.
# Python's tar/gzip writers give every entry mtime 0, uid/gid 0 and a stable sorted order, and gzip mtime 0, on
# both GNU and BSD tar systems. File modes keep only the executable bit, normalized across umasks and checkouts.
python3 -I - "$dist" "$id" "$version" <<'PY'
import gzip
import hashlib
import os
import pathlib
import stat
import sys
import tarfile

dist, extension_id, version = sys.argv[1:]
root = pathlib.Path(dist) / extension_id
archive = pathlib.Path(dist) / f"{extension_id}-{version}.tar.gz"


def junk(name):
    return name in (".DS_Store", "__pycache__") or name.startswith("._")


entries = [root]
for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
    dirnames[:] = sorted(name for name in dirnames if not junk(name))
    for name in dirnames:
        entries.append(pathlib.Path(dirpath) / name)
    for name in sorted(filenames):
        if not junk(name):
            entries.append(pathlib.Path(dirpath) / name)

entries.sort(key=lambda path: path.relative_to(root).as_posix())
temporary = archive.with_name(archive.name + ".tmp")
try:
    with open(temporary, "wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=0, compresslevel=9) as compressed:
            with tarfile.open(fileobj=compressed, mode="w", format=tarfile.GNU_FORMAT) as bundle:
                for path in entries:
                    relative = path.relative_to(root).as_posix()
                    name = extension_id if relative == "." else f"{extension_id}/{relative}"
                    info = tarfile.TarInfo(name)
                    info.mtime = 0
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    info.pax_headers = {}
                    mode = path.lstat().st_mode
                    if stat.S_ISLNK(mode):
                        info.type = tarfile.SYMTYPE
                        info.linkname = os.readlink(path)
                        info.mode = 0o777
                        info.size = 0
                        bundle.addfile(info)
                    elif stat.S_ISDIR(mode):
                        info.type = tarfile.DIRTYPE
                        info.name += "/"
                        info.mode = 0o755
                        info.size = 0
                        bundle.addfile(info)
                    elif stat.S_ISREG(mode):
                        info.type = tarfile.REGTYPE
                        info.mode = 0o755 if mode & 0o111 else 0o644
                        info.size = path.stat().st_size
                        with open(path, "rb") as source:
                            bundle.addfile(info, source)
                    else:
                        raise SystemExit(f"unsupported file type in package: {path}")
    os.chmod(temporary, 0o644)
    os.replace(temporary, archive)
finally:
    temporary.unlink(missing_ok=True)

digest = hashlib.sha256()
with open(archive, "rb") as stream:
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(chunk)
sha256 = digest.hexdigest()
archive.with_name(archive.name + ".sha256").write_text(f"{sha256}  {archive.name}\n", encoding="ascii")
print(f"{sha256}  {archive.name}")
PY
