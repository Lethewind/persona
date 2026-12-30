#!/usr/bin/env python3
"""Fetch pinned inputs and build the static Ghostty VT archive without network access."""
import argparse
from contextlib import contextmanager
from functools import cached_property
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import platform
import plistlib
import re
import shutil
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit
import zipfile

WINDOWS = os.name == "nt"
if WINDOWS:
    import msvcrt
else:
    import fcntl

ROOT = Path(__file__).resolve().parents[1]
BUILD_DIR = ROOT / "build"
MANIFEST_PATH = ROOT / "upstream.json"
MANIFEST = json.loads(MANIFEST_PATH.read_text())
PATCHES = sorted((ROOT / "patches").glob("*.patch"))
SHA256_NAME = re.compile(r"[0-9a-f]{64}")
APPLE_SDK_ENV = "PERSONA_TERMINAL_VT_APPLE_SDK"
APPLE_TARGET = re.compile(r"^[^-]+-(?:driverkit|ios|maccatalyst|macos|tvos|visionos|watchos)(?:[.-]|$)")
WINDOWS_TARGET = re.compile(r"^[^-]+-windows(?:[.-]|$)")


def say(message):
    print(f"terminal-vt: {message}", file=sys.stderr, flush=True)


def sha256(path):
    with path.open("rb") as stream:
        digest = hashlib.sha256()
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def apple_sdk_identity(sdk):
    system_version = sdk / "System/Library/CoreServices/SystemVersion.plist"
    version = None
    if system_version.is_file():
        version = plistlib.loads(system_version.read_bytes()).get("ProductBuildVersion")
    return str(sdk.resolve()), version or sha256(sdk / "SDKSettings.json")


def key_for_files(files, *values):
    inputs = [(str(path.relative_to(ROOT)), sha256(path)) for path in sorted(files)]
    return hashlib.sha256(json.dumps([inputs, values]).encode()).hexdigest()


def content_key(*values):
    files = [MANIFEST_PATH, *PATCHES]
    for directory in ("c", "jni", "scripts"):
        files.extend(path for path in (ROOT / directory).iterdir() if path.is_file())
    return key_for_files(files, *values)


def host():
    cpu = {"arm64": "aarch64", "aarch64": "aarch64", "x86_64": "x86_64", "AMD64": "x86_64"}.get(platform.machine())
    system = {"Darwin": "macos", "Linux": "linux", "Windows": "windows"}.get(platform.system())
    if cpu is None or system is None:
        raise ValueError(f"unsupported build host {platform.system()} {platform.machine()}")
    return f"{cpu}-{system}"


def unzip_without_top_directory(archive, destination):
    """Unpack a zip like tar --strip-components 1: Zig ships zips for Windows hosts, which GNU tar cannot read."""
    with zipfile.ZipFile(archive) as bundle:
        for member in bundle.infolist():
            relative = PurePosixPath(*PurePosixPath(member.filename).parts[1:])
            if not relative.parts:
                continue
            if relative.is_absolute() or ".." in relative.parts:
                raise ValueError(f"unsafe path {member.filename} in {archive}")
            target = destination.joinpath(*relative.parts)
            if member.is_dir():
                target.mkdir(parents=True, exist_ok=True)
                continue
            target.parent.mkdir(parents=True, exist_ok=True)
            with bundle.open(member) as source, target.open("wb") as output:
                shutil.copyfileobj(source, output)


@contextmanager
def cache_lock(directory):
    directory.mkdir(parents=True, exist_ok=True)
    with (directory / ".lock").open("a") as lock:
        if not WINDOWS:
            fcntl.flock(lock, fcntl.LOCK_EX)
            yield
            return
        # Windows has no flock: lock the file's first byte and wait as flock does (msvcrt's own wait gives up in 10 s).
        lock.seek(0)
        while True:
            try:
                msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
                break
            except PermissionError:
                time.sleep(0.2)
        try:
            yield
        finally:
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_UNLCK, 1)


def command(arguments, **kwargs):
    subprocess.run(arguments, check=True, stdout=sys.stderr, **kwargs)


MAX_JOBS = 16


def parse_jobs(raw):
    text = str(raw).strip()
    if not text.isdigit():
        raise ValueError(f"PERSONA_TERMINAL_VT_JOBS must be an integer between 1 and {MAX_JOBS}")
    count = int(text)
    if count < 1 or count > MAX_JOBS:
        raise ValueError(f"PERSONA_TERMINAL_VT_JOBS must be an integer between 1 and {MAX_JOBS}")
    return str(count)


class Build:
    def __init__(self, tmp=None, archives=None):
        self.parent_tmp = tmp
        self.archives = archives
        self.offline = os.environ.get("PERSONA_TERMINAL_VT_OFFLINE") == "1"
        jobs = os.environ.get("PERSONA_TERMINAL_VT_JOBS", str(MANIFEST["defaults"]["jobs"]))
        self.jobs = parse_jobs(jobs)
        custom_cache = os.environ.get("PERSONA_TERMINAL_VT_CACHE")
        if custom_cache == "0":
            self.cache = None
        elif custom_cache:
            self.cache = Path(custom_cache).expanduser().resolve()
        else:
            if WINDOWS:
                parent = Path(os.environ.get("LOCALAPPDATA") or Path.home() / "AppData/Local")
            else:
                parent = (Path.home() / "Library/Caches" if platform.system() == "Darwin"
                          else Path(os.environ.get("XDG_CACHE_HOME") or Path.home() / ".cache"))
            self.cache = (parent / "persona/terminal-vt").resolve()

    def __enter__(self):
        if self.parent_tmp is None:
            parent = Path(os.environ.get("TMPDIR") or BUILD_DIR)
            parent.mkdir(parents=True, exist_ok=True)
            self.temporary = tempfile.TemporaryDirectory(prefix="persona-terminal-vt.", dir=parent)
            self.tmp = Path(self.temporary.name).resolve()
        else:
            self.temporary = None
            self.tmp = Path(self.parent_tmp).resolve()
        return self

    def __exit__(self, *unused):
        if self.temporary is not None:
            self.temporary.cleanup()

    def asset(self, label, pin, patches=()):
        """Keep verified archives and immutable extractions for cold offline builds."""
        base = (self.cache if self.cache is not None else self.tmp) / "inputs"
        digest = pin["sha256"]
        archive = base / "downloads" / digest
        # The official archive can also serve newer local patches in an offline build.
        extraction_key = key_for_files(patches, digest, "strip-top-directory-v1")
        entry = base / "unpacked" / f"{label}-{extraction_key}"
        contents = entry / "contents"
        ready = entry / ".ready"

        def verified(path):
            return (path.is_file() and path.stat().st_size == pin["size"]
                    and sha256(path) == pin["sha256"])

        with cache_lock(base):
            if verified(archive):
                if ready.is_file() and contents.is_dir():
                    return contents
            else:
                if self.offline and self.archives is None:
                    raise ValueError(f"offline: no verified {label} archive in {base}")
                with tempfile.TemporaryDirectory(dir=self.tmp, prefix="download.") as staging:
                    download = Path(staging) / "archive"
                    if self.archives is None:
                        say(f"fetching {pin['url']}")
                        command(["curl", "-q", "--fail", "--location", "--silent", "--show-error",
                                 "--proto", "=https", "--proto-redir", "=https",
                                 "--retry", "2", "--connect-timeout", "30", "--max-time", "600",
                                 "--output", download, pin["url"]])
                    else:
                        supplied = self.archives / Path(urlsplit(pin["url"]).path).name
                        shutil.copyfile(supplied, download)
                    if not verified(download):
                        raise ValueError(f"SHA-256 or size mismatch for {label} ({pin['url']})")
                    ready.unlink(missing_ok=True)
                    archive.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(download, archive)

            say(f"unpacking verified {label} ({digest})")
            entry.mkdir(parents=True, exist_ok=True)
            ready.unlink(missing_ok=True)
            with tempfile.TemporaryDirectory(dir=self.tmp, prefix="unpack.") as staging:
                if pin["url"].endswith(".zip"):
                    unzip_without_top_directory(archive, Path(staging))
                else:
                    # On Windows this is the system's tar.exe (bsdtar): Windows looks in its system directory before
                    # PATH, so not Git Bash's GNU tar, which would take C:\ for a remote host.
                    command(["tar", "-xf", archive, "--strip-components", "1", "-C", staging])
                for patch in patches:
                    command(["patch", "--batch", "--forward", "--fuzz=0", "-p1", "-i", patch], cwd=staging)
                if contents.exists():
                    shutil.rmtree(contents)
                shutil.move(staging, contents)
            ready.touch()
        return contents

    @cached_property
    def zig(self):
        return self.asset("zig", MANIFEST["zig"]["hosts"][host()]) / ("zig.exe" if WINDOWS else "zig")

    @cached_property
    def source(self):
        return self.asset("ghostty", MANIFEST["ghostty"]["source"], PATCHES)

    @cached_property
    def deps(self):
        return self.asset("deps", MANIFEST["ghostty"]["deps"])

    @cached_property
    def environment(self):
        return {
            **os.environ, "TMPDIR": str(self.tmp),
            "ZIG_GLOBAL_CACHE_DIR": str(self.tmp / "zig-global"),
            "ZIG_LOCAL_CACHE_DIR": str(self.tmp / "zig-local"),
            "CLANG_MODULE_CACHE_PATH": str(self.tmp / "clang-cache"),
        }

    def cached_artifact(self, namespace, key, producer):
        """Use a complete cached result or build into a private directory and publish it."""
        result = self.tmp / "artifacts" / namespace / key
        if result.is_dir():
            return result
        result.parent.mkdir(parents=True, exist_ok=True)
        base = self.cache / "artifacts" / namespace if self.cache is not None else None
        if base is not None:
            entry = base / key
            try:
                with cache_lock(base):
                    if (entry / ".ready").is_file():
                        shutil.copytree(entry / "files", result)
                        entry.touch()
                        say(f"reused {namespace} cache {key}")
                        return result
            except OSError as error:
                say(f"could not read {namespace} cache ({error})")
                if result.exists():
                    shutil.rmtree(result)
        with tempfile.TemporaryDirectory(dir=self.tmp, prefix="artifact.") as staging:
            files = Path(staging) / "files"
            files.mkdir()
            producer(files)
            shutil.move(files, result)
        if base is None:
            return result
        try:
            with cache_lock(base):
                if not (entry / ".ready").is_file():
                    if entry.exists():
                        shutil.rmtree(entry)
                    shutil.copytree(result, entry / "files")
                    (entry / ".ready").touch()
                entry.touch()
                keys = sorted((p for p in base.iterdir() if SHA256_NAME.fullmatch(p.name)),
                              key=lambda p: p.stat().st_mtime_ns, reverse=True)
                for old in keys[3:]:
                    shutil.rmtree(old)
        except OSError as error:
            say(f"could not save {namespace} cache ({error})")
        return result

    def ghostty(self, target, strip=None, *, apple_sdk=None):
        defaults = MANIFEST["defaults"]
        strip = defaults["strip"] if strip is None else strip
        zig = self.zig
        source = self.source
        deps = self.deps
        build_host = host()
        macos_host = build_host.endswith("-macos")
        # The Darwin post-process uses the selected Xcode tools; never share it with a Linux cross build.
        apple_tools = ""
        if macos_host and any(os_name in target for os_name in ("macos", "ios")):
            apple_tools = subprocess.check_output(["xcodebuild", "-version"], text=True).strip()
        env = self.environment.copy()
        env.pop(APPLE_SDK_ENV, None)
        sdk_identity = ()
        if apple_sdk is not None and not macos_host and APPLE_TARGET.match(target):
            env[APPLE_SDK_ENV] = str(apple_sdk)
            sdk_identity = apple_sdk_identity(apple_sdk)
        key = key_for_files([MANIFEST_PATH, Path(__file__).resolve(), *PATCHES],
                            build_host, target, strip, apple_tools, *sdk_identity)

        def compile_archive(output):
            say(f"building Ghostty VT {target} offline (-j{self.jobs}, strip={str(strip).lower()})")
            staging_root = output.parent
            compile_env = env.copy()
            compile_env["ZIG_GLOBAL_CACHE_DIR"] = str(staging_root / "zig-global")
            compile_env["ZIG_LOCAL_CACHE_DIR"] = str(staging_root / "zig-local")
            compile_env["CLANG_MODULE_CACHE_PATH"] = str(staging_root / "clang-cache")
            command([
                zig, "build", "install-vt-static", "--system", deps, "--prefix", output,
                "-j" + self.jobs, "-Demit-lib-vt", "-Demit-xcframework=false",
                "-Dlib-version-string=" + MANIFEST["ghostty"]["version"],
                "-Dtarget=" + target, "-Doptimize=" + defaults["optimize"],
                "-Dsimd=" + str(defaults["simd"]).lower(), "-Dstrip=" + str(strip).lower(),
            ], cwd=source, env=compile_env)

        # Zig names a static library for Windows targets <name>.lib; Ghostty's is ghostty-vt-static.
        archive = "lib/ghostty-vt-static.lib" if WINDOWS_TARGET.match(target) else "lib/libghostty-vt.a"
        return self.cached_artifact("ghostty-" + target, key, compile_archive) / archive


def main():
    # The shell scripts read these lines: end them with LF on every host, not CRLF as Windows' text mode would.
    sys.stdout.reconfigure(newline="\n")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tmp", type=Path)
    sub = parser.add_subparsers(dest="action", required=True)
    prefetch = sub.add_parser("prefetch")
    prefetch.add_argument("--archives", type=Path, help="seed from official tarballs in this directory")
    sub.add_parser("paths")
    sub.add_parser("host")
    sub.add_parser("manifest").add_argument("key")
    archive = sub.add_parser("archive")
    archive.add_argument("target")
    archive.add_argument("--strip", choices=("true", "false"))
    args = parser.parse_args()
    if args.action == "manifest":
        value = MANIFEST
        for part in args.key.split("."):
            value = value[part]
        print(value)
        return
    if args.action == "host":
        print(host())
        return
    if args.action != "prefetch" and args.tmp is None:
        parser.error("--tmp is required when returning build paths")
    with Build(args.tmp, getattr(args, "archives", None)) as build:
        if args.action in ("prefetch", "paths"):
            paths = (build.zig, build.source, build.deps)
            if args.action == "paths":
                for path in paths:
                    print(path)
            else:
                say("pinned Zig, Ghostty source and dependency archives are ready")
        else:
            strip = None if args.strip is None else args.strip == "true"
            print(build.ghostty(args.target, strip))


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        sys.exit(f"terminal-vt: {error}")
