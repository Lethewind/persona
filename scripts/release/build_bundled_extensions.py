#!/usr/bin/env python3
"""Build the selected offline extension packages for one Manager platform.

  python3 scripts/release/build_bundled_extensions.py --target linux-amd64 --output dist/bundled/linux-amd64
  python3 scripts/release/build_bundled_extensions.py --target darwin-arm64 --edition core-only --output empty
  python3 scripts/release/build_bundled_extensions.py --target linux-amd64 --input-hash
  python3 scripts/release/build_bundled_extensions.py --verify-bundle dist/bundled/linux-amd64

The selection and its staged/blocked states live in catalog/bundled.json. Only active entries with selected=true
enter a default full build; --extension ID explicitly selects an active entry. A missing selected source fails before
any package is built. package.sh builds the target Manager runtime and every declared Node/skill program; this script
prunes the packaged runtime map, validates both manifests against the SDK schema, checks the package's file closure,
and records exact archive bytes and SHA-256 digests. bundle.json deliberately has no build timestamp, so rebuilding
the same inputs produces byte-identical output.
"""
from __future__ import annotations

import argparse
import hashlib
import importlib.util
import json
import os
import pathlib
import posixpath
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

SCRIPTS = pathlib.Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SCRIPTS))
import host_bash  # noqa: E402

SCHEMA_VERSION = 1
PLATFORMS = ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")
STATUSES = {"active", "staged", "blocked"}
BUNDLE_FILE = "bundle.json"
ID_RE = re.compile(r"^[a-z0-9][a-z0-9_-]{1,63}$")
IGNORED_INPUT_DIRS = {".git", "node_modules", "__pycache__"}


class BundleError(RuntimeError):
    pass


def require(condition, message):
    if not condition:
        raise BundleError(message)


def read_json(path):
    try:
        with path.open(encoding="utf-8") as stream:
            return json.load(stream)
    except (OSError, ValueError) as error:
        raise BundleError(f"cannot read JSON from {path}: {error}") from error


def write_json(path, value):
    data = json.dumps(value, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
    path.write_text(data, encoding="utf-8")


def sha256_file(path):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def load_catalog(root, path):
    catalog = read_json(path)
    require(isinstance(catalog, dict), "bundled catalog must be an object")
    require(catalog.get("schema_version") == SCHEMA_VERSION,
            f"catalog schema_version must be {SCHEMA_VERSION}")
    platforms = catalog.get("manager_platforms")
    require(isinstance(platforms, list) and len(platforms) == len(PLATFORMS)
            and set(platforms) == set(PLATFORMS),
            "catalog manager_platforms must declare the four Manager targets")
    full = catalog.get("full")
    require(isinstance(full, list), "catalog full must be a list")
    seen = set()
    for entry in full:
        require(isinstance(entry, dict), "every full entry must be an object")
        extension_id = entry.get("id")
        require(isinstance(extension_id, str) and ID_RE.fullmatch(extension_id),
                f"invalid extension id in full: {extension_id!r}")
        require(extension_id not in seen, f"duplicate full entry: {extension_id}")
        seen.add(extension_id)
        require(type(entry.get("default_enabled")) is bool,
                f"{extension_id}: default_enabled must be a boolean")
        status = entry.get("status")
        require(status in STATUSES, f"{extension_id}: invalid status {status!r}")
        require(type(entry.get("selected")) is bool,
                f"{extension_id}: selected must be a boolean")
        require(isinstance(entry.get("source"), str) and entry["source"],
                f"{extension_id}: source must be a non-empty path")
        if entry["selected"]:
            require(status == "active",
                    f"{extension_id}: selected entry is {status}; only active sources can enter a bundle")
        if status == "active":
            require(entry["source"] == f"extensions/{extension_id}",
                    f"{extension_id}: active source must be extensions/{extension_id}")
    require(catalog.get("core-only") == [], "catalog core-only must be an explicit empty list []")
    return catalog


def select_entries(catalog, edition, requested):
    if edition == "core-only":
        require(not requested, "--extension cannot be used with --edition core-only")
        return []
    by_id = {entry["id"]: entry for entry in catalog["full"]}
    if requested:
        unknown = sorted(set(requested) - set(by_id))
        require(not unknown, "extension(s) not declared in catalog full: " + ", ".join(unknown))
        entries = [by_id[extension_id] for extension_id in requested]
        for entry in entries:
            require(entry["status"] == "active",
                    f"{entry['id']}: explicitly selected entry is {entry['status']}, not active")
    else:
        entries = [entry for entry in catalog["full"] if entry["selected"]]
    return sorted(entries, key=lambda entry: entry["id"])


def load_manifest_helpers(root):
    """Load manifest.py's pure path/reference helpers without letting its catalog module leak between roots."""
    path = root / "scripts" / "extensions" / "manifest.py"
    require(path.is_file(), f"missing manifest helper: {path}")
    saved_modules = {name: sys.modules.get(name) for name in ("catalog", "icons")}
    saved_path = list(sys.path)
    for name in saved_modules:
        sys.modules.pop(name, None)
    try:
        spec = importlib.util.spec_from_file_location("persona_bundle_manifest", path)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module
    finally:
        sys.path[:] = saved_path
        for name, previous in saved_modules.items():
            if previous is None:
                sys.modules.pop(name, None)
            else:
                sys.modules[name] = previous


def preflight_sources(root, entries, helpers, target):
    sources = {}
    package_script = root / "scripts" / "extensions" / "package.sh"
    require(package_script.is_file(), f"missing packaging script: {package_script}")
    for entry in entries:
        extension_id = entry["id"]
        source_dir = root / "extensions" / extension_id
        manifest_path = source_dir / "persona-extension.json"
        # This is deliberately before any package build: a selected entry that has not migrated to extensions/
        # (or was deleted) fails closed instead of silently producing a partial bundle.
        require(manifest_path.is_file(),
                f"selected extension {extension_id} is missing {manifest_path.relative_to(root)}; "
                f"catalog source is {entry['source']!r} and status is {entry['status']!r}")
        manifest = read_json(manifest_path)
        require(manifest.get("id") == extension_id,
                f"extensions/{extension_id}/persona-extension.json has id {manifest.get('id')!r}")
        runtime_command = (manifest.get("runtime") or {}).get("command")
        if isinstance(runtime_command, dict):
            require(target in runtime_command,
                    f"{extension_id}: runtime.command has no {target} platform")
        bad = list(helpers.check_files(extension_id, manifest)) + list(helpers.check_junk(extension_id))
        require(not bad, f"{extension_id}: source manifest closure failed: " + "; ".join(bad[:5]))
        sources[extension_id] = manifest
    return sources


def add_hash_file(hasher, label, path):
    hasher.update(label.encode("utf-8", "surrogateescape"))
    hasher.update(b"\0")
    if path.is_symlink():
        data = os.readlink(path).encode("utf-8", "surrogateescape")
        hasher.update(b"L")
    else:
        data = path.read_bytes()
        hasher.update(b"F")
    hasher.update(len(data).to_bytes(8, "big"))
    hasher.update(data)


def hash_source_tree(hasher, root, source_root):
    for dirpath, dirnames, filenames in os.walk(source_root, followlinks=False):
        dirnames[:] = sorted(name for name in dirnames if name not in IGNORED_INPUT_DIRS)
        for name in sorted(filenames):
            if name.endswith(".pyc") or name == ".DS_Store" or name.startswith("._"):
                continue
            path = pathlib.Path(dirpath) / name
            add_hash_file(hasher, path.relative_to(root).as_posix(), path)


def input_digest(root, catalog_path, target, edition, entries):
    """Content address every input that can change the built archives, independent of absolute checkout paths."""
    hasher = hashlib.sha256()
    selection = [entry["id"] for entry in entries]
    hasher.update(json.dumps([SCHEMA_VERSION, target, edition, selection], separators=(",", ":")).encode())
    add_hash_file(hasher, "catalog/bundled.json", catalog_path)
    packaging = [
        "scripts/host_bash.py",
        "scripts/extensions/package.sh",
        "scripts/extensions/manifest.py",
        "scripts/extensions/catalog.py",
        "scripts/extensions/config_form.py",
        "scripts/extensions/icons.py",
    ]
    for relative in packaging:
        path = root / relative
        require(path.is_file(), f"missing packaging input: {relative}")
        add_hash_file(hasher, relative, path)
    builder = pathlib.Path(__file__).resolve()
    add_hash_file(hasher, "scripts/release/build_bundled_extensions.py", builder)
    # Extension modules replace against these shared local modules; their sources are build inputs too. The SDK
    # tree also carries the JSON schemas used to validate packaged manifests.
    for relative in ("sdk/go", "pluginkit"):
        source_root = root / relative
        if source_root.is_dir():
            hash_source_tree(hasher, root, source_root)
    if entries:
        go_version = subprocess.run(["go", "version"], capture_output=True, text=True)
        if go_version.returncode == 0:
            hasher.update(b"go-version\0" + go_version.stdout.strip().encode())
    for entry in entries:
        hash_source_tree(hasher, root, root / "extensions" / entry["id"])
    return hasher.hexdigest()


def git_source(root, inputs_hash):
    def git(*args):
        return subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True)

    commit = git("rev-parse", "HEAD")
    if commit.returncode != 0:
        return {"commit": None, "tree": None, "dirty": None, "inputs_sha256": inputs_hash}
    tree = git("rev-parse", "HEAD^{tree}")
    status = git("status", "--porcelain", "--untracked-files=normal")
    dirty = bool(status.stdout.strip()) if status.returncode == 0 else None
    return {
        "commit": commit.stdout.strip(),
        "tree": tree.stdout.strip() if tree.returncode == 0 else None,
        "dirty": dirty,
        "inputs_sha256": inputs_hash,
    }


def make_schema_validator(root):
    try:
        from jsonschema import Draft202012Validator
        from referencing import Registry, Resource
        from referencing.exceptions import NoSuchResource
        from referencing.jsonschema import DRAFT202012
    except ImportError as error:
        raise BundleError(
            "manifest schema validation needs jsonschema and referencing; "
            "install scripts/ci/requirements.txt"
        ) from error
    schema_dir = root / "sdk" / "go" / "wire" / "schema"
    schema_path = schema_dir / "manifest.schema.json"
    require(schema_path.is_file(), f"missing schema: {schema_path}")
    schema = read_json(schema_path)

    def retrieve(uri):
        name = uri.rsplit("/", 1)[-1]
        path = schema_dir / name
        if not name.endswith(".schema.json") or not path.is_file():
            raise NoSuchResource(ref=uri)
        return Resource.from_contents(read_json(path), default_specification=DRAFT202012)

    registry = Registry(retrieve=retrieve)
    return Draft202012Validator(schema, registry=registry)


def validate_manifest_schema(validator, manifest):
    errors = sorted(validator.iter_errors(manifest), key=lambda error: list(error.absolute_path))
    if errors:
        details = []

        def collect(error):
            if error.context:
                for child in error.context:
                    collect(child)
            else:
                location = "/".join(str(part) for part in error.absolute_path) or "$"
                details.append(f"{location}: {error.message}")

        for error in errors:
            collect(error)
        unique = list(dict.fromkeys(details))
        raise BundleError("packaged manifest failed schema validation: " + "; ".join(unique[:8]))


def command_platforms(command):
    return sorted(command) if isinstance(command, dict) else []


def inspect_archive(archive, extension_id, target, source_manifest, validator, helpers):
    """Validate safe tar paths, both manifests, schema, declarations and every referenced file."""
    files = {}
    with tarfile.open(archive, "r:gz") as package:
        for info in package.getmembers():
            name = info.name
            require(name and not name.startswith("/") and "\\" not in name,
                    f"{extension_id}: unsafe archive path {name!r}")
            name = name.rstrip("/")
            parts = name.split("/")
            require(parts[0] == extension_id and ".." not in parts and "." not in parts,
                    f"{extension_id}: archive entry outside its root: {info.name!r}")
            relative = "/".join(parts[1:])
            if not relative:
                continue
            require(posixpath.normpath(relative) == relative,
                    f"{extension_id}: non-canonical archive path {relative!r}")
            require(relative not in files, f"{extension_id}: duplicate archive path {relative!r}")
            if info.isreg():
                files[relative] = info
            elif not (info.isdir() or info.issym()):
                raise BundleError(f"{extension_id}: unsupported archive member {relative!r}")

        manifests = {}
        for name in ("persona-extension.json", "persona-plugin.json"):
            require(name in files, f"{extension_id}: package is missing {name}")
            extracted = package.extractfile(files[name])
            require(extracted is not None, f"{extension_id}: cannot read {name}")
            manifests[name] = extracted.read()
        require(manifests["persona-extension.json"] == manifests["persona-plugin.json"],
                f"{extension_id}: the two packaged manifest names differ")
        packaged = json.loads(manifests["persona-extension.json"].decode("utf-8"))

    require(isinstance(packaged, dict), f"{extension_id}: packaged manifest is not an object")
    require(packaged.get("id") == extension_id,
            f"{extension_id}: packaged manifest id is {packaged.get('id')!r}")
    validate_manifest_schema(validator, packaged)

    runtime_command = (packaged.get("runtime") or {}).get("command")
    node_command = (packaged.get("node") or {}).get("command")
    if source_manifest is not None:
        require(packaged.get("version") == source_manifest.get("version"),
                f"{extension_id}: packaged version differs from its source manifest")
        source_runtime = (source_manifest.get("runtime") or {}).get("command")
        if isinstance(source_runtime, dict):
            require(runtime_command == {target: source_runtime[target]},
                    f"{extension_id}: packaged runtime must contain only {target}")
        else:
            require(runtime_command == source_runtime,
                    f"{extension_id}: packaged runtime command changed")
        require(node_command == ((source_manifest.get("node") or {}).get("command")),
                f"{extension_id}: packaged node.command was changed")
        source_skills = (source_manifest.get("contributes") or {}).get("skills") or []
        packaged_skills = (packaged.get("contributes") or {}).get("skills") or []
        require([skill.get("programs") for skill in packaged_skills]
                == [skill.get("programs") for skill in source_skills],
                f"{extension_id}: packaged skill programs were changed")
    elif isinstance(runtime_command, dict):
        require(set(runtime_command) == {target},
                f"{extension_id}: verified bundle runtime platforms do not match {target}")

    executable_paths = set()
    required_paths = set()

    def add_command(command, label, allow_string):
        if isinstance(command, dict):
            for platform, path in command.items():
                require(isinstance(platform, str) and isinstance(path, str) and helpers.inside(path),
                        f"{extension_id}: invalid {label} path for {platform}: {path!r}")
                executable_paths.add(path)
        elif isinstance(command, str):
            require(allow_string and helpers.inside(command),
                    f"{extension_id}: invalid {label} path {command!r}")
            required_paths.add(command)
        elif command is not None:
            raise BundleError(f"{extension_id}: invalid {label} command")

    add_command(runtime_command, "runtime.command", True)
    add_command(node_command, "node.command", True)
    skill_platforms = set()
    for skill in (packaged.get("contributes") or {}).get("skills") or []:
        programs = skill.get("programs") or {}
        require(isinstance(programs, dict), f"{extension_id}: invalid skill programs")
        for program_name, platforms in programs.items():
            require(isinstance(platforms, dict),
                    f"{extension_id}: skill program {program_name} must map platforms to paths")
            for platform, path in platforms.items():
                require(helpers.inside(path),
                        f"{extension_id}: invalid skill program path {path!r} for {platform}")
                executable_paths.add(path)
                skill_platforms.add(platform)

    for what, path, kind in helpers.referenced(packaged):
        if kind == "icon":
            continue  # package.sh strips the source-only icon declaration
        require(isinstance(path, str) and helpers.inside(path),
                f"{extension_id}: invalid referenced path for {what}: {path!r}")
        if kind == "skill":
            require(f"{path.rstrip('/')}/SKILL.md" in files,
                    f"{extension_id}: missing skill directory for {what}: {path}")
        else:
            required_paths.add(path)

    for path in sorted(required_paths):
        require(path in files, f"{extension_id}: manifest-referenced file is absent: {path}")
    for path in sorted(executable_paths):
        info = files.get(path)
        require(info is not None, f"{extension_id}: declared program is absent from the package: {path}")
        require(bool(info.mode & 0o111),
                f"{extension_id}: declared program is not executable: {path}")

    if source_manifest is not None and isinstance(source_runtime, dict):
        retained_paths = set()
        if isinstance(node_command, dict):
            retained_paths.update(node_command.values())
        for skill in source_skills:
            for commands in (skill.get("programs") or {}).values():
                if isinstance(commands, dict):
                    retained_paths.update(commands.values())
        for platform, path in source_runtime.items():
            if platform != target and path not in retained_paths:
                require(path not in files,
                        f"{extension_id}: non-target runtime binary remains at {path} ({platform})")

    runtime_platforms = command_platforms(runtime_command)
    node_platforms = command_platforms(node_command)
    platforms = sorted(set(runtime_platforms) | set(node_platforms) | skill_platforms)
    return {
        "version": packaged.get("version"),
        "platforms": platforms,
        "runtime_platforms": runtime_platforms,
        "node_platforms": node_platforms,
        "skill_platforms": sorted(skill_platforms),
    }


def run_package_script(root, entry, target, dist):
    extension_id = entry["id"]
    env = os.environ.copy()
    env.update({
        "PERSONA_PACKAGE_DIST": str(dist),
        "PERSONA_PACKAGE_TARGET": target,
        "SOURCE_DATE_EPOCH": "0",
        "TZ": "UTC",
        "LC_ALL": "C",
    })
    result = subprocess.run(
        [host_bash.bash(), str(root / "scripts" / "extensions" / "package.sh"), extension_id],
        cwd=root, env=env, capture_output=True, text=True,
    )
    if result.returncode != 0:
        output = (result.stdout + result.stderr).strip()
        raise BundleError(f"package.sh failed for {extension_id}:\n{output[-6000:]}")


def build_bundle(args, root, catalog_path, entries):
    helpers = load_manifest_helpers(root)
    target = args.target
    sources = preflight_sources(root, entries, helpers, target)
    inputs_hash = input_digest(root, catalog_path, target, args.edition, entries)
    if args.input_hash:
        print(inputs_hash)
        return None
    source = git_source(root, inputs_hash)
    validator = make_schema_validator(root) if entries else None

    output = args.output
    require(output is not None, "--output is required for a build")
    if output.exists() and not output.is_dir():
        raise BundleError(f"output exists and is not a directory: {output}")
    output.parent.mkdir(parents=True, exist_ok=True)
    work = pathlib.Path(tempfile.mkdtemp(prefix=".persona-bundle-work-", dir=output.parent))
    try:
        dist = work / "dist"
        dist.mkdir()
        packages = []
        for entry in entries:
            extension_id = entry["id"]
            source_manifest = sources[extension_id]
            version = source_manifest["version"]
            run_package_script(root, entry, target, dist)
            archive = dist / f"{extension_id}-{version}.tar.gz"
            require(archive.is_file(), f"{extension_id}: package.sh did not produce {archive.name}")
            details = inspect_archive(
                archive, extension_id, target, source_manifest, validator, helpers,
            )
            destination = work / archive.name
            shutil.copyfile(archive, destination)
            packages.append({
                "id": extension_id,
                "version": version,
                "file": destination.name,
                "bytes": destination.stat().st_size,
                "sha256": sha256_file(destination),
                "platforms": details["platforms"],
                "runtime_platforms": details["runtime_platforms"],
                "node_platforms": details["node_platforms"],
                "skill_platforms": details["skill_platforms"],
            })
            print(f"built {extension_id} {version}: {destination.stat().st_size} bytes", flush=True)

        require(input_digest(root, catalog_path, target, args.edition, entries) == inputs_hash,
                "the build changed a selected source or packaging input; refusing to bind a stale hash")
        packages.sort(key=lambda package: package["id"])
        bundle = {
            "schema_version": SCHEMA_VERSION,
            "kind": "persona.bundled-extensions",
            "edition": args.edition,
            "manager_platform": target,
            "source": source,
            "selection": [entry["id"] for entry in entries],
            "packages": packages,
            "total_bytes": sum(package["bytes"] for package in packages),
        }
        write_json(work / BUNDLE_FILE, bundle)
        verify_bundle_directory(work, root, validator=validator, helpers=helpers)
        publish_bundle(work, output, bundle)
        verify_bundle_directory(output, root)
        print(f"bundle: {args.edition} {target}, {len(packages)} packages, "
              f"{bundle['total_bytes']} bytes -> {output}")
        return bundle
    finally:
        shutil.rmtree(work, ignore_errors=True)


def read_bundle(directory):
    path = directory / BUNDLE_FILE
    require(path.is_file() and not path.is_symlink(), f"{directory}: missing {BUNDLE_FILE}")
    bundle = read_json(path)
    require(isinstance(bundle, dict), f"{BUNDLE_FILE} must be an object")
    require(bundle.get("kind") == "persona.bundled-extensions", "not a Persona bundled-extensions manifest")
    require(bundle.get("schema_version") == SCHEMA_VERSION, "unsupported bundle schema_version")
    require(bundle.get("edition") in ("full", "core-only"), "invalid bundle edition")
    require(bundle.get("manager_platform") in PLATFORMS, "invalid bundle manager_platform")
    packages = bundle.get("packages")
    require(isinstance(packages, list), "bundle packages must be a list")
    seen = set()
    total = 0
    for package in packages:
        require(isinstance(package, dict), "every bundle package must be an object")
        extension_id = package.get("id")
        require(isinstance(extension_id, str) and ID_RE.fullmatch(extension_id),
                f"invalid package id in bundle: {extension_id!r}")
        require(extension_id not in seen, f"duplicate package in bundle: {extension_id}")
        seen.add(extension_id)
        filename = package.get("file")
        require(isinstance(filename, str) and pathlib.PurePosixPath(filename).name == filename
                and filename not in ("", ".", ".."), f"{extension_id}: invalid package file {filename!r}")
        require(type(package.get("bytes")) is int and package["bytes"] >= 0,
                f"{extension_id}: invalid package byte count")
        require(isinstance(package.get("sha256"), str)
                and re.fullmatch(r"[0-9a-f]{64}", package["sha256"]),
                f"{extension_id}: invalid package sha256")
        total += package["bytes"]
    require(bundle.get("total_bytes") == total, "bundle total_bytes does not match its packages")
    return bundle


def verify_bundle_directory(directory, root, validator=None, helpers=None):
    bundle = read_bundle(directory)
    if not bundle["packages"]:
        return bundle
    validator = validator or make_schema_validator(root)
    helpers = helpers or load_manifest_helpers(root)
    target = bundle["manager_platform"]
    for package in bundle["packages"]:
        extension_id = package["id"]
        archive = directory / package["file"]
        require(archive.is_file() and not archive.is_symlink(),
                f"{extension_id}: package file is missing: {package['file']}")
        require(archive.stat().st_size == package["bytes"],
                f"{extension_id}: byte count mismatch for {package['file']}")
        actual = sha256_file(archive)
        require(actual == package["sha256"],
                f"{extension_id}: SHA-256 mismatch for {package['file']}: "
                f"bundle says {package['sha256']}, file is {actual}")
        details = inspect_archive(archive, extension_id, target, None, validator, helpers)
        require(details["version"] == package["version"],
                f"{extension_id}: archive version does not match bundle manifest")
        require(details["platforms"] == package.get("platforms"),
                f"{extension_id}: archive platform closure does not match bundle manifest")
    return bundle


def publish_bundle(source_directory, output, bundle):
    output.mkdir(parents=True, exist_ok=True)
    require(output.is_dir(), f"output is not a directory: {output}")
    old_files = set()
    old_manifest = output / BUNDLE_FILE
    if old_manifest.is_file() and not old_manifest.is_symlink():
        try:
            old = read_bundle(output)
            old_files = {package["file"] for package in old["packages"]}
        except BundleError:
            old_files = set()  # never delete arbitrary files when the old manifest is unreadable
    new_files = {package["file"] for package in bundle["packages"]}
    for name in sorted(new_files):
        temporary = output / f".{name}.tmp"
        shutil.copyfile(source_directory / name, temporary)
        os.chmod(temporary, 0o644)
        os.replace(temporary, output / name)
    temporary = output / f".{BUNDLE_FILE}.tmp"
    shutil.copyfile(source_directory / BUNDLE_FILE, temporary)
    os.chmod(temporary, 0o644)
    os.replace(temporary, output / BUNDLE_FILE)
    for name in sorted(old_files - new_files):
        path = output / name
        if path.is_file() and not path.is_symlink():
            path.unlink()


def parse_extensions(values):
    requested = []
    for value in values:
        requested.extend(part.strip() for part in value.split(",") if part.strip())
    return requested


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    default_root = pathlib.Path(__file__).resolve().parents[2]
    parser.add_argument("--root", type=pathlib.Path, default=default_root, help="checkout root")
    parser.add_argument("--catalog", type=pathlib.Path, help="catalog path (default <root>/catalog/bundled.json)")
    parser.add_argument("--target", "--platform", dest="target", choices=PLATFORMS)
    parser.add_argument("--edition", choices=("full", "core-only"), default="full")
    parser.add_argument("--output", "--output-dir", dest="output", type=pathlib.Path)
    parser.add_argument("--extension", action="append", default=[],
                        help="explicitly select an active catalog entry; repeatable or comma-separated")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--input-hash", action="store_true", help="print the content-addressed input hash and exit")
    mode.add_argument("--verify-bundle", metavar="DIR", type=pathlib.Path,
                      help="verify an existing bundle manifest, digests and package closures")
    mode.add_argument("--install-bundle", metavar="DIR", type=pathlib.Path,
                      help="verify and copy a cached bundle into --output, then verify the result")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    catalog_path = args.catalog or root / "catalog" / "bundled.json"
    if args.catalog and not catalog_path.is_absolute():
        catalog_path = pathlib.Path.cwd() / catalog_path

    try:
        if args.verify_bundle:
            bundle = verify_bundle_directory(args.verify_bundle, root)
            print(f"verified {len(bundle['packages'])} packages, {bundle['total_bytes']} bytes")
            return 0
        if args.install_bundle:
            require(args.output is not None, "--install-bundle requires --output")
            source = args.install_bundle
            bundle = verify_bundle_directory(source, root)
            if source.resolve() != args.output.resolve():
                publish_bundle(source, args.output, bundle)
                verify_bundle_directory(args.output, root)
            print(f"installed {len(bundle['packages'])} packages -> {args.output}")
            return 0

        require(args.target is not None, "--target is required")
        if not args.input_hash:
            require(args.output is not None, "--output is required")
        if args.output is not None:
            args.output = args.output.resolve()
        catalog = load_catalog(root, catalog_path)
        entries = select_entries(catalog, args.edition, parse_extensions(args.extension))
        build_bundle(args, root, catalog_path, entries)
        return 0
    except BundleError as error:
        print(f"bundled extensions: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
