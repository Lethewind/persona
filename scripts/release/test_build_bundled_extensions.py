#!/usr/bin/env python3
"""Focused tests for the bundled extension release builder and development sync script.

The fixture uses tiny synthetic manifests and a deterministic fake `go` command, so the tests cover selection,
pruning, archive closure and caching without compiling the real extensions. The real four-target offline builds are
run separately and recorded in the Phase A1 pull request.
"""
from __future__ import annotations

import hashlib
import importlib.util
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

REAL = pathlib.Path(__file__).resolve().parents[2]
BUILD = pathlib.Path(__file__).with_name("build_bundled_extensions.py")
SYNC = REAL / "scripts" / "dev" / "sync-bundled-extensions.sh"
sys.path.insert(0, str(REAL / "scripts"))
import host_bash  # noqa: E402
sys.path.insert(0, str(REAL / "scripts" / "test"))
import fake_exe  # noqa: E402
PACKAGING_FILES = ("package.sh", "manifest.py", "catalog.py", "config_form.py", "icons.py")
PLATFORMS = ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")
HAVE_JSONSCHEMA = (importlib.util.find_spec("jsonschema") is not None
                   and importlib.util.find_spec("referencing") is not None)
requires_jsonschema = unittest.skipUnless(
    HAVE_JSONSCHEMA, "needs jsonschema and referencing from scripts/ci/requirements.txt")


def digest_tree(root):
    result = {}
    for path in sorted(p for p in root.rglob("*") if p.is_file()):
        result[path.relative_to(root).as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
    return result


class BundleFixture(unittest.TestCase):
    def setUp(self):
        self.temp = pathlib.Path(tempfile.mkdtemp(prefix="persona-a1-test-"))
        self.addCleanup(shutil.rmtree, self.temp, True)
        self.root = self.temp / "checkout"
        (self.root / "scripts" / "extensions").mkdir(parents=True)
        (self.root / "scripts" / "release").mkdir(parents=True)
        (self.root / "scripts" / "dev").mkdir(parents=True)
        (self.root / "catalog").mkdir()
        for name in PACKAGING_FILES:
            shutil.copy2(REAL / "scripts" / "extensions" / name,
                         self.root / "scripts" / "extensions" / name)
        shutil.copy2(BUILD, self.root / "scripts" / "release" / BUILD.name)
        shutil.copy2(SYNC, self.root / "scripts" / "dev" / SYNC.name)
        shutil.copy2(REAL / "scripts" / "host_bash.py", self.root / "scripts" / "host_bash.py")
        shutil.copytree(REAL / "sdk" / "go" / "wire" / "schema",
                        self.root / "sdk" / "go" / "wire" / "schema")
        self.go_log = self.temp / "go-builds.log"
        fake_bin = self.temp / "bin"
        fake_bin.mkdir()
        fake_exe.write(fake_bin / "go", """#!/bin/bash
set -euo pipefail
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift 2; else shift; fi
done
[ -n "$out" ] || { echo "fake go: no -o" >&2; exit 2; }
mkdir -p "$(dirname "$out")"
printf 'fake-go:%s:%s\\n' "$GOOS" "$GOARCH" > "$out"
chmod 755 "$out"
if [ -n "${FAKE_GO_LOG:-}" ]; then printf '%s-%s %s\\n' "$GOOS" "$GOARCH" "$out" >> "$FAKE_GO_LOG"; fi
""")
        python_dir = str(pathlib.Path(sys.executable).resolve().parent)
        self.env = dict(os.environ)
        self.env.update({
            "PATH": os.pathsep.join((str(fake_bin), python_dir, "/usr/local/bin", "/usr/bin", "/bin")),
            "PYTHON": sys.executable,
            "PERSONA_BASH": str(host_bash.bash_path()),
            "FAKE_GO_LOG": str(self.go_log),
            "GOPROXY": "off",
            "GOSUMDB": "off",
        })
        self.write_catalog()
        self.make_reader()
        self.make_office()

    def entry(self, extension_id, status="active", selected=True):
        return {
            "id": extension_id,
            "default_enabled": extension_id != "pending",
            "status": status,
            "selected": selected,
            "source": f"extensions/{extension_id}" if status == "active"
                      else f"server/extensions/{extension_id}",
        }

    def write_catalog(self):
        catalog = {
            "schema_version": 1,
            "manager_platforms": list(PLATFORMS),
            "rules": {"core-only": "empty"},
            "full": [
                self.entry("reader"),
                self.entry("office"),
                self.entry("pending", "staged", False),
                {**self.entry("recording", "blocked", False),
                 "blocked_by": "Wave C cutover"},
            ],
            "core-only": [],
        }
        (self.root / "catalog" / "bundled.json").write_text(json.dumps(catalog, indent=2) + "\n")

    def write_manifest(self, extension_id, manifest, skill=False):
        source = self.root / "extensions" / extension_id
        source.mkdir(parents=True)
        (source / "go.mod").write_text(f"module example.invalid/{extension_id}\n\ngo 1.22\n")
        (source / "main.go").write_text(f"package main\n\n// {extension_id}\nfunc main() {{}}\n")
        if skill:
            skill_dir = source / "skills" / "tool"
            skill_dir.mkdir(parents=True)
            (skill_dir / "SKILL.md").write_text("---\nname: tool\ndescription: Synthetic.\n---\nRun the tool.\n")
        (source / "persona-extension.json").write_text(json.dumps(manifest, indent=2) + "\n")
        return source

    def make_reader(self):
        runtime = {platform: f"bin/reader-{platform}" for platform in PLATFORMS}
        node = {platform: f"bin/reader-{platform}" for platform in ("darwin-amd64", "darwin-arm64")}
        manifest = {
            "manifest_version": 1,
            "id": "reader",
            "name": "Reader",
            "version": "1.0.0",
            "publisher": "nwverse",
            "engines": {"persona": ">=202612021428", "extension_protocol": 1},
            "runtime": {"command": runtime, "rpc": "stdio"},
            "node": {"command": node, "machines": "machines", "rpc": "stdio"},
        }
        return self.write_manifest("reader", manifest)

    def make_office(self):
        platforms = list(PLATFORMS) + ["windows-amd64", "windows-arm64"]
        programs = {platform: f"bin/office-{platform}" for platform in platforms}
        for platform in ("windows-amd64", "windows-arm64"):
            programs[platform] += ".exe"
        manifest = {
            "manifest_version": 1,
            "id": "office",
            "name": "Office",
            "version": "1.0.0",
            "publisher": "nwverse",
            "engines": {"persona": ">=202612021428", "extension_protocol": 1},
            "contributes": {"skills": [{                "id": "persona-office",
                "dir": "skills/tool",
                "agents": True,
                "programs": {"persona-office": programs},
            }]},
        }
        return self.write_manifest("office", manifest, skill=True)

    def run_builder(self, *arguments, check=True):
        result = subprocess.run(
            [sys.executable, "-B", str(BUILD), "--root", str(self.root), *map(str, arguments)],
            cwd=self.temp, env=self.env, capture_output=True, text=True, timeout=180,
        )
        if check:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return result

    def run_sync(self, *arguments, check=True):
        result = subprocess.run(
            [host_bash.bash(), str(SYNC), "--root", str(self.root), *map(str, arguments)],
            cwd=self.temp, env=self.env, capture_output=True, text=True, timeout=180,
        )
        if check:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return result

    def build(self, output, *extra, target="linux-amd64", edition="full", check=True):
        return self.run_builder("--target", target, "--edition", edition, "--output", output, *extra,
                                check=check)

    def package_manifest(self, archive, extension_id):
        with tarfile.open(archive, "r:gz") as package:
            raw = package.extractfile(f"{extension_id}/persona-extension.json").read()
        return json.loads(raw)

    def go_build_count(self, basename=None):
        if not self.go_log.exists():
            return 0
        lines = self.go_log.read_text().splitlines()
        if basename is None:
            return len(lines)
        return sum(pathlib.Path(line.split()[-1]).name == basename for line in lines)


class BuilderTests(BundleFixture):
    def test_core_only_is_empty_and_ignores_missing_full_sources(self):
        shutil.rmtree(self.root / "extensions" / "reader")
        output = self.temp / "core-only"
        self.build(output, edition="core-only")
        bundle = json.loads((output / "bundle.json").read_text())
        self.assertEqual(bundle["packages"], [])
        self.assertEqual(bundle["selection"], [])
        self.assertEqual(bundle["total_bytes"], 0)
        self.assertEqual(sorted(p.name for p in output.iterdir()), ["bundle.json"])
        self.run_builder("--verify-bundle", output)

    def test_missing_selected_package_fails_closed_before_building(self):
        shutil.rmtree(self.root / "extensions" / "reader")
        output = self.temp / "must-not-build"
        result = self.build(output, check=False)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("selected extension reader is missing", result.stderr)
        self.assertFalse(output.exists())
        self.assertEqual(self.go_build_count(), 0)

    @requires_jsonschema
    def test_mixed_platform_closure_and_non_target_exclusion(self):
        output = self.temp / "bundle"
        self.build(output)
        bundle = json.loads((output / "bundle.json").read_text())
        packages = {package["id"]: package for package in bundle["packages"]}
        self.assertEqual(set(packages), {"reader", "office"})

        reader = packages["reader"]
        self.assertEqual(reader["runtime_platforms"], ["linux-amd64"])
        self.assertEqual(reader["node_platforms"], ["darwin-amd64", "darwin-arm64"])
        self.assertEqual(reader["platforms"], ["darwin-amd64", "darwin-arm64", "linux-amd64"])
        office = packages["office"]
        self.assertEqual(office["skill_platforms"],
                         ["darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64",
                          "windows-amd64", "windows-arm64"])

        with tarfile.open(output / reader["file"], "r:gz") as package:
            files = {member.name for member in package.getmembers() if member.isfile()}
        self.assertIn("reader/bin/reader-linux-amd64", files)
        self.assertIn("reader/bin/reader-darwin-amd64", files)
        self.assertIn("reader/bin/reader-darwin-arm64", files)
        self.assertNotIn("reader/bin/reader-linux-arm64", files)
        reader_manifest = self.package_manifest(output / reader["file"], "reader")
        self.assertEqual(reader_manifest["runtime"]["command"],
                         {"linux-amd64": "bin/reader-linux-amd64"})
        self.assertEqual(set(reader_manifest["node"]["command"]),
                         {"darwin-amd64", "darwin-arm64"})

        with tarfile.open(output / office["file"], "r:gz") as package:
            office_files = {member.name for member in package.getmembers() if member.isfile()}
        for platform in office["skill_platforms"]:
            suffix = ".exe" if platform.startswith("windows-") else ""
            self.assertIn(f"office/bin/office-{platform}{suffix}", office_files)
        self.assertIn("office/skills/tool/SKILL.md", office_files)

        # Runtime and Node declarations share the two Darwin paths; the build job is deduplicated.
        self.assertEqual(self.go_build_count("reader-darwin-amd64"), 1)
        self.assertEqual(self.go_build_count("reader-darwin-arm64"), 1)
        self.assertEqual(self.go_build_count("reader-linux-amd64"), 1)
        self.run_builder("--verify-bundle", output)

    @requires_jsonschema
    def test_same_inputs_with_different_mtimes_build_byte_identically(self):
        first = self.temp / "first"
        second = self.temp / "second"
        self.build(first)
        before = digest_tree(first)
        for path in (self.root / "extensions").rglob("*"):
            if path.is_file():
                os.utime(path, (1_700_000_000, 1_700_000_000))
        self.build(second)
        self.assertEqual(digest_tree(second), before)
        self.assertEqual((first / "bundle.json").read_bytes(), (second / "bundle.json").read_bytes())

        bundle = json.loads((first / "bundle.json").read_text())
        for package in bundle["packages"]:
            with tarfile.open(first / package["file"], "r:gz") as archive:
                for member in archive.getmembers():
                    self.assertEqual(member.mtime, 0)
                    self.assertEqual((member.uid, member.gid), (0, 0))
                    self.assertEqual((member.uname, member.gname), ("", ""))

    @requires_jsonschema
    def test_verify_rejects_a_same_size_archive_change(self):
        output = self.temp / "bundle"
        self.build(output, "--extension", "reader")
        bundle = json.loads((output / "bundle.json").read_text())
        archive = output / bundle["packages"][0]["file"]
        data = bytearray(archive.read_bytes())
        data[len(data) // 2] ^= 0x01
        archive.write_bytes(data)
        result = self.run_builder("--verify-bundle", output, check=False)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("SHA-256 mismatch", result.stderr)

    def test_real_catalog_has_the_reviewed_fourteen_and_excludes_recording(self):
        catalog = json.loads((REAL / "catalog" / "bundled.json").read_text())
        expected = {
            "briefing", "github", "knowledge-history", "mail", "office", "second-opinion",
            "web-publishing", "recording", "voice", "volc", "openai-speech", "deepseek-speech",
            "imessage", "weekly-review",
        }
        self.assertEqual(len(catalog["full"]), 14)
        self.assertEqual({entry["id"] for entry in catalog["full"]}, expected)
        self.assertEqual(catalog["core-only"], [])
        by_id = {entry["id"]: entry for entry in catalog["full"]}
        recording = by_id["recording"]
        self.assertEqual(recording["status"], "blocked")
        self.assertFalse(recording["selected"])
        self.assertIn("Wave C", recording["blocked_by"])
        for entry in catalog["full"]:
            self.assertIs(type(entry["default_enabled"]), bool)
            if entry["selected"]:
                self.assertEqual(entry["status"], "active")
                self.assertTrue((REAL / "extensions" / entry["id"] / "persona-extension.json").is_file())


class SyncTests(BundleFixture):
    def sync(self, output, cache, *extra, check=True):
        return self.run_sync("--target", "linux-amd64", "--output", output, "--cache", cache,
                             "--extension", "reader", *extra, check=check)

    @requires_jsonschema
    def test_cache_hit_source_invalidation_and_corrupt_cache_refusal(self):
        output = self.temp / "dev-output"
        cache = self.temp / "cache"
        first = self.sync(output, cache)
        self.assertIn("rebuilt changed inputs", first.stdout)
        builds_after_first = self.go_build_count()
        self.assertGreater(builds_after_first, 0)
        self.assertTrue((output / "bundle.json").is_file())

        second = self.sync(output, cache)
        self.assertIn("cache hit", second.stdout)
        self.assertEqual(self.go_build_count(), builds_after_first)

        with (self.root / "extensions" / "reader" / "main.go").open("a", encoding="utf-8") as stream:
            stream.write("// an input change\n")
        third = self.sync(output, cache)
        self.assertIn("rebuilt changed inputs", third.stdout)
        self.assertGreater(self.go_build_count(), builds_after_first)

        bundle = json.loads((output / "bundle.json").read_text())
        inputs_hash = bundle["source"]["inputs_sha256"]
        cache_entry = cache / inputs_hash
        self.assertTrue(cache_entry.is_dir())
        package = bundle["packages"][0]
        archived = cache_entry / package["file"]
        data = bytearray(archived.read_bytes())
        data[len(data) // 2] ^= 0x01
        archived.write_bytes(data)
        before_corrupt_run = self.go_build_count()

        refused = self.sync(output, cache, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("SHA-256 mismatch", refused.stderr + refused.stdout)
        self.assertIn("failed digest or manifest verification", refused.stderr)
        self.assertEqual(self.go_build_count(), before_corrupt_run)
        self.run_builder("--verify-bundle", output)

    def test_build_local_output_is_refused(self):
        output = self.root / "build-local" / "bundled"
        result = self.run_sync("--target", "linux-amd64", "--edition", "core-only",
                               "--output", output, "--cache", self.temp / "cache", check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("refusing to use build-local", result.stderr)
        self.assertFalse(output.exists())


if __name__ == "__main__":
    unittest.main()
