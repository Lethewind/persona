#!/usr/bin/env python3
"""Publisher identity, cleaned archive provenance, saved-plan resume and public gates (synthetic only)."""
import argparse
import copy
import importlib.util
import os
import pathlib
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import oci
from test_support import CatalogFixture, archive, isolated_environ


def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, pathlib.Path(__file__).with_name(filename))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


publisher = load("publish_oci", "publish-oci.py")
fake_oci = load("test_oci", "test-oci.py")
SHA = "1" * 40


class ManagedSecretsCompatibilityTests(unittest.TestCase):
    def setUp(self):
        self.old = {"id": "demo", "version": "1.0.0", "engines": {"persona": ">=202612071708"},
                    "permissions": {"secrets": {"keys": ["example"]}}}
        self.fixed = dict(self.old, version="1.0.1", engines={"persona": ">=202612141557"})

    def test_new_sources_must_declare_the_managed_secrets_build(self):
        for engines in ({}, {"persona": ">=202612141556"}, {"persona": "<202701010000"}):
            with self.subTest(engines=engines), self.assertRaisesRegex(ValueError, "permissions.secrets"):
                catalog.check_source_release(dict(self.old, engines=engines), None)
        catalog.check_source_release(self.fixed, None)
        # Top-level user-supplied secrets predate the managed permission.
        catalog.check_source_release({"version": "1.0.0", "secrets": [{"name": "example"}]}, None)

    def test_repair_does_not_retain_an_unreadable_rename_as_the_baseline(self):
        previous = {"manifest": self.old, "packages": ["old"], "replaces": "former"}
        current = {"manifest": self.fixed, "packages": ["new"], "replaces": "former"}
        catalog.check_source_release(self.fixed, previous)
        self.assertEqual(publisher.published_entry(current, previous), current)
        with self.assertRaisesRegex(ValueError, "strictly newer"):
            catalog.check_source_release(dict(self.fixed, version="1.0.0"), previous)

    def test_readable_baselines_keep_their_packages_and_translations(self):
        legacy = dict(self.old)
        del legacy["permissions"]
        for base in (legacy, self.fixed):
            previous = {"manifest": base, "packages": ["old"], "l10n": {"en": {"name": "Demo"}}}
            current = {"manifest": dict(self.fixed, version="1.1.0", engines={"persona": ">=202612142114"}),
                       "packages": ["new"], "replaces": "former"}
            entry = publisher.published_entry(current, previous)
            self.assertEqual(catalog.release_fields(entry), previous)
            self.assertEqual(entry["releases"], [catalog.release_fields(current)])
            self.assertEqual(entry["replaces"], "former")


class SpeechProviderCompatibilityTests(unittest.TestCase):
    def setUp(self):
        # The live signed baseline is volc 1.0.0: the old floor and neither the root directive nor the permission.
        self.old = {"id": "volc", "version": "1.0.0", "engines": {"persona": ">=202611272113"},
                    "permissions": {"network": ["openspeech.bytedance.com"]}}
        self.current = {
            "id": "volc", "version": "1.0.2", "engines": {"persona": ">=202612131627"},
            "permissions": {"hub": ["speech.provide"], "network": ["openspeech.bytedance.com"]},
            "configuration": {"type": "object", "x-speech-provider": {
                "credential": "key", "meeting_transcription": "volc"},
                "properties": {"read_answers": {"type": "boolean", "default": True}}},
        }

    def test_new_sources_must_declare_the_speech_provider_build(self):
        # Either binding alone (the root configuration directive or the hub permission) requires the build.
        for manifest in (
            dict(self.current, engines={"persona": ">=202612131626"}),
            dict(self.current, configuration={"type": "object", "x-speech-provider": {}},
                 engines={"persona": ">=202612131626"}),
            dict(self.current, configuration=None,
                 permissions={"hub": ["speech.provide"]}, engines={"persona": ">=202612131626"}),
            dict(self.current, engines={"persona": "<202701010000"}),
        ):
            with self.subTest(engines=manifest.get("engines")), \
                    self.assertRaisesRegex(ValueError, "x-speech-provider / speech.provide"):
                catalog.check_source_release(manifest, None)
        # The exact first supporting build clears the floor guard; the real 1.0.0 -> 1.0.2 pair is checked below.
        catalog.check_source_release(self.current, {"manifest": self.old})

    def test_volc_1_0_2_keeps_1_0_0_as_the_top_level_baseline(self):
        previous = {"manifest": self.old, "packages": ["old"], "l10n": {"en": {"name": "Volc"}}}
        current = {"manifest": self.current, "packages": ["new"]}
        catalog.check_source_release(self.current, previous)
        entry = publisher.published_entry(current, previous)
        # The old clean manifest stays the top-level release every Hub parses first; 1.0.2 is the alternative.
        self.assertEqual(entry["manifest"]["version"], "1.0.0")
        self.assertEqual(entry["manifest"]["engines"]["persona"], ">=202611272113")
        self.assertEqual(entry["packages"], ["old"])
        self.assertEqual(entry["l10n"], {"en": {"name": "Volc"}})
        self.assertEqual(len(entry["releases"]), 1)
        release = entry["releases"][0]
        self.assertEqual(release["manifest"]["version"], "1.0.2")
        self.assertEqual(release["manifest"]["engines"]["persona"], ">=202612131627")
        self.assertEqual(release["packages"], ["new"])
        # The retained top-level manifest passes the pre-#14833 schema, the alternative the modern one.
        catalog.check_manifest_schema(entry["manifest"], compatibility=True)
        catalog.check_manifest_schema(release["manifest"], compatibility=False)

    def test_an_understated_speech_previous_is_not_retained_as_baseline(self):
        # A previous top-level that already binds speech below the supporting build is itself unreadable by old
        # Hubs, so it must not be retained verbatim as the compatibility baseline.
        bad_previous = {"manifest": dict(self.current, version="1.0.1",
                                         engines={"persona": ">=202611272113"})}
        self.assertFalse(catalog.needs_fallback(self.current, bad_previous))
        clean_previous = {"manifest": self.old}
        self.assertTrue(catalog.needs_fallback(self.current, clean_previous))
        # The low-floor declaration is rejected outright even when supplied as the source manifest.
        with self.assertRaisesRegex(ValueError, "x-speech-provider / speech.provide"):
            catalog.check_source_release(bad_previous["manifest"], None)


class PublisherTests(CatalogFixture, unittest.TestCase):
    def setUp(self):
        super().setUp()
        self.candidate = copy.deepcopy(self.entry)
        self.candidate["manifest"]["version"] = "2.0.0"
        self.entry["packages"][0]["url"] = "oci:ghcr.io/" + oci.repository("demo") + "@sha256:" + "1" * 64
        self.write_signed(self.body)
        for name, value in (("ids", ["demo"]), ("packaged", self.candidate["manifest"]), ("tags", self.candidate["tags"])):
            patch = mock.patch.object(publisher.manifests, name, return_value=value)
            patch.start()
            self.addCleanup(patch.stop)
        self.server = fake_oci.FakeRegistry()
        self.candidate["packages"] = [self.registry_package(self.candidate["manifest"])]
        raw, _ = catalog.verified(self.catalog_path)
        self.plan = {"repository_id": publisher.CLEANED_REPOSITORY_ID, "head_sha": SHA, "mode": "versions",
                     "base_payload_sha256": oci.digest(raw), "entries": [self.candidate], "release_receipts": [],
                     "removed_ids": [], "catalog_update_required": True}

    def registry_package(self, manifest):
        data = archive(manifest)
        extension_id, version = manifest["id"], manifest["version"]
        encoded = oci.manifest_bytes(oci.manifest(extension_id, version, oci.digest(data), len(data)))
        ref = oci.digest(encoded)
        self.server.blobs.update({oci.digest(data): data, oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
        self.server.manifests.update({version: encoded, ref: encoded})
        return {"url": oci.package_url(extension_id, ref), "sha256": oci.digest(data)[7:], "size": len(data)}

    def args(self, **changes):
        values = dict(repository=publisher.FINAL_REPOSITORY, repository_id=publisher.CLEANED_REPOSITORY_ID,
                      ref="refs/heads/main", head_sha=SHA, confirm_cutover=True, run_id="123")
        values.update(changes)
        return argparse.Namespace(**values)

    def test_cutover_identity_gate_before_api_or_credentials(self):
        for args in (self.args(repository="nwverse/persona-extensions-next"), self.args(repository_id=123),
                     self.args(ref="untrusted"), self.args(ref="main"), self.args(ref="refs/tags/main"),
                     self.args(confirm_cutover=False)):
            with mock.patch.object(publisher, "gh") as gh:
                with self.assertRaises(ValueError):
                    publisher.cutover_gate(args)
                gh.assert_not_called()

    def test_cutover_gate_requires_actual_remote_id(self):
        with mock.patch.object(publisher, "gh", return_value=catalog.encode({"full_name": publisher.FINAL_REPOSITORY, "id": 123})):
            with self.assertRaisesRegex(ValueError, "cutover"):
                publisher.cutover_gate(self.args())
        for ref in publisher.TRUSTED_BRANCHES:
            publisher.identity(publisher.FINAL_REPOSITORY, publisher.CLEANED_REPOSITORY_ID, "refs/heads/" + ref)

    def test_cleaned_release_checksum_mismatch_fails(self):
        package = {"sha256": oci.digest(b"cleaned")[7:], "size": 7}
        publisher.archive_matches(b"cleaned", package)
        for data in (b"former repository bytes", b"cleaned "):
            with self.assertRaisesRegex(ValueError, "checksum"):
                publisher.archive_matches(data, package)

    def test_release_metadata_mismatch_never_downloads(self):
        package = dict(self.entry["packages"][0], url="release:demo-v1.2.3/demo-1.2.3.tar.gz")
        remote = {"id": 1, "tag_name": "demo-v1.2.3", "assets": [{"id": 2, "name": "demo-1.2.3.tar.gz", "digest": "sha256:" + "2" * 64, "size": 3}]}
        with mock.patch.object(publisher, "gh", return_value=catalog.encode(remote)) as gh:
            with self.assertRaisesRegex(ValueError, "metadata"):
                publisher.cleaned_archive("synthetic/source", self.entry, package, self.directory)
            self.assertEqual(gh.call_count, 1)

    def test_cleaned_descriptive_drift_is_reported_not_rebuilt(self):
        manifest = dict(self.entry["manifest"], description="Scrubbed description")
        data = archive(manifest)
        self.assertEqual(publisher.check_archive(data, self.entry["manifest"]), ["description"])
        with self.assertRaisesRegex(ValueError, "new-version"):
            publisher.check_archive(data, self.entry["manifest"], strict=True)

    def test_archive_identity_and_missing_platform_binary_fail(self):
        with self.assertRaisesRegex(ValueError, "identity"):
            publisher.check_archive(archive(dict(self.entry["manifest"], version="9.0.0")), self.entry["manifest"])
        m = dict(self.entry["manifest"], runtime={"command": {"linux-amd64": "bin/demo-linux-amd64"}})
        with self.assertRaisesRegex(ValueError, "binary"):
            publisher.check_archive(archive(m), m)

    def test_string_runtime_launcher_is_verified_on_every_package_platform(self):
        m = dict(self.entry["manifest"], runtime={"command": "bin/demo"})
        data = archive(m, [("bin/demo", b"#!/bin/sh\n", 0o755)])
        for platform in ("any", "linux-amd64", "darwin-arm64"):
            with self.subTest(platform=platform):
                self.assertEqual(publisher.check_archive(data, m, strict=True, platform=platform), [])

    def test_string_runtime_launcher_must_be_a_safe_executable_regular_file(self):
        m = dict(self.entry["manifest"], runtime={"command": "bin/demo"})
        for files in ([], [("bin/demo", b"launcher", 0o644)]):
            with self.subTest(files=files), self.assertRaisesRegex(ValueError, "binary"):
                publisher.check_archive(archive(m, files), m)
        for command in ("", "../outside", "/absolute"):
            invalid = dict(m, runtime={"command": command})
            with self.subTest(command=command), self.assertRaisesRegex(ValueError, "binary"):
                publisher.check_archive(archive(invalid), invalid)

    def test_skill_programs_must_all_be_executable_regular_files(self):
        programs = {"tool": {"linux-amd64": "bin/tool-linux-amd64", "windows-amd64": "bin/tool-windows-amd64.exe"}}
        m = dict(self.entry["manifest"], contributes={"skills": [
            {"id": "demo-skill", "dir": "skills/demo", "agents": True, "programs": programs}]})
        skill = ("skills/demo/SKILL.md", b"# Demo\n", 0o644)
        linux = ("bin/tool-linux-amd64", b"\x7fELF", 0o755)
        windows = ("bin/tool-windows-amd64.exe", b"MZ", 0o755)
        # Programs ship to other computers: every declared build is checked whatever the package's platform.
        for platform in ("any", "linux-amd64", "darwin-arm64"):
            with self.subTest(platform=platform):
                self.assertEqual(publisher.check_archive(archive(m, [skill, linux, windows]), m, strict=True,
                                                         platform=platform), [])
        for files in ([skill, linux], [skill, windows], [skill, linux, ("bin/tool-windows-amd64.exe", b"MZ", 0o644)]):
            with self.subTest(files=[f[0] for f in files]), self.assertRaisesRegex(ValueError, "binary"):
                publisher.check_archive(archive(m, files), m)
        unsafe = dict(m, contributes={"skills": [dict(m["contributes"]["skills"][0],
                                                     programs={"tool": {"linux-amd64": "../tool"}})]})
        with self.assertRaisesRegex(ValueError, "binary"):
            publisher.check_archive(archive(unsafe, [skill, linux]), unsafe)
        for shape in (["bin/tool"], {"tool": "bin/tool"}):
            bad = dict(m, contributes={"skills": [dict(m["contributes"]["skills"][0], programs=shape)]})
            with self.subTest(shape=shape), self.assertRaisesRegex(ValueError, "programs"):
                publisher.check_archive(archive(bad, [skill, linux, windows]), bad)

    def test_invalid_runtime_command_shapes_fail_closed(self):
        for command in (None, ["bin/demo"], 123):
            m = dict(self.entry["manifest"], runtime={"command": command})
            with self.subTest(command=command), self.assertRaisesRegex(ValueError, "runtime command"):
                publisher.check_archive(archive(m), m)

    def test_saved_plan_anonymous_gate_outputs_digest_pinned_payload(self):
        calls = []
        def factory(path):
            calls.append(path)
            return oci.Registry(path, transport=self.server)
        with mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic-unused", GH_TOKEN="synthetic-unused"), clear=True):
            result = catalog.loads(publisher.generate_payload(self.plan, self.catalog_path, SHA, factory))
        self.assertEqual(result["extensions"], [self.candidate])
        self.assertEqual(calls, [oci.repository("demo")])
        token_call = next(c for c in self.server.calls if "/token?" in c[1])
        self.assertNotIn("Authorization", token_call[2])

    def test_publish_preserves_one_signed_baseline_until_the_floor_returns(self):
        old = self.entry["manifest"]
        old["engines"] = {"persona": ">=202611230000"}
        self.entry["packages"] = [self.registry_package(old)]
        self.entry["l10n"] = {"en": {"name": "Compatible demo"}}
        baseline = copy.deepcopy(catalog.release_fields(self.entry))
        body = self.body
        factory = lambda path: oci.Registry(path, transport=self.server)
        for version, requirement, fallback in (
            ("2.0.0", ">=202611260000", True),
            ("2.1.0", ">=202611260000", True),
            ("2.2.0", ">=202611250000 <202701010000", True),
            ("3.0.0", ">=202611230000", False),
            ("3.1.0", None, False),
        ):
            with self.subTest(version=version):
                raw, _ = self.write_signed(body)
                manifest = self.candidate["manifest"]
                manifest["version"] = version
                if requirement:
                    manifest["engines"] = {"persona": requirement}
                else:
                    manifest.pop("engines")
                if fallback:
                    manifest["configuration"] = {"type": "object", "properties": {
                        "example": {"type": "string", "section": "advanced"},
                    }}
                else:
                    manifest.pop("configuration", None)
                self.candidate["packages"] = [self.registry_package(manifest)]
                plan = dict(self.plan, base_payload_sha256=oci.digest(raw))
                body = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA, factory))
                entry = body["extensions"][0]
                if fallback:
                    self.assertEqual(catalog.release_fields(entry), baseline)
                    self.assertEqual(entry["releases"], [catalog.release_fields(self.candidate)])
                else:
                    self.assertEqual(entry, self.candidate)
                raw, _ = self.write_signed(body)
                self.assertEqual(publisher.desired_entries(body, "versions"), [])
                unchanged = dict(plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False)
                self.server.calls.clear()
                self.assertEqual(publisher.unchanged_catalog(unchanged, self.catalog_path, SHA, factory),
                                 self.catalog_path.read_bytes())
                if fallback:
                    old_digest = "sha256:" + baseline["packages"][0]["sha256"]
                    new_digest = "sha256:" + self.candidate["packages"][0]["sha256"]
                    for ref in (old_digest, new_digest):
                        self.assertTrue(any(call[1].endswith("/blobs/" + ref) for call in self.server.calls))

    def test_new_extension_with_a_floor_stays_single(self):
        self.candidate["manifest"]["engines"] = {"persona": ">=202611260000"}
        self.candidate["packages"] = [self.registry_package(self.candidate["manifest"])]
        raw, _ = self.write_signed(dict(self.body, extensions=[]))
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw))
        body = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA,
            lambda path: oci.Registry(path, transport=self.server)))
        self.assertEqual(body["extensions"], [self.candidate])

    def test_nested_metadata_update_reuses_current_package_and_translations(self):
        current = self.candidate["manifest"]
        current["engines"] = {"persona": ">=202611260000"}
        release = dict(catalog.release_fields(self.candidate), l10n={"en": {"name": "New demo"}})
        self.entry["releases"] = [release]
        with mock.patch.object(publisher.manifests, "tags", return_value=["new"]):
            self.assertEqual(publisher.desired_entries(self.body, "versions"), [dict(release, tags=["new"])])

    def test_image_capture_does_not_raise_the_json_gate_limit(self):
        payload = b" " * (publisher.MANIFEST_MOST + 1)
        data = archive(self.candidate["manifest"], [("assistant/gate.png", payload, 0o644), ("assets/icon.png", payload, 0o644)])
        _, _, saved = publisher.scan_archive(data, "demo", capture={"assistant/gate.png"}, image_capture={"assets/icon.png"})
        self.assertNotIn("assistant/gate.png", saved)
        self.assertIn("assets/icon.png", saved)

    def test_anonymous_archive_icon_matches_trusted_source_bytes(self):
        icon_tests = load("test_icons", "test-icons.py")
        expected = icon_tests.png()
        source = self.directory / "extensions/demo/assets"
        source.mkdir(parents=True)
        (source / "icon.png").write_bytes(expected)
        entry = dict(self.candidate, icon="assets/icon.png")
        with mock.patch.object(catalog, "ROOT", self.directory):
            publisher.check_entry_archive(archive(entry["manifest"], [("assets/icon.png", expected, 0o644)]), entry, strict=True)
            with self.assertRaisesRegex(ValueError, "missing its icon"):
                publisher.check_entry_archive(archive(entry["manifest"]), entry)
            with self.assertRaisesRegex(ValueError, "differs from trusted source"):
                publisher.check_entry_archive(archive(entry["manifest"], [("assets/icon.png", icon_tests.png(512, 512), 0o644)]), entry)

    def test_changed_publication_adds_exact_signed_download_snapshot(self):
        metadata = {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"demo": 456}}
        result = catalog.loads(publisher.generate_payload(self.plan, self.catalog_path, SHA,
            lambda p: oci.Registry(p, transport=self.server), metadata=metadata))
        self.assertEqual(result["extensions"][0]["downloads"], 456)
        self.assertEqual(result["downloads_updated_at"], metadata["downloads_updated_at"])
        self.assertEqual(result["generation"]["source_inventory_hash"],
                         catalog.inventory_hash([catalog.entry_inventory(self.candidate)]))

    def test_metadata_only_refresh_reuses_packages_and_generates_new_payload(self):
        demo_l10n = {"demo": {"en": {"name": "Demo", "description": "Synthetic English copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "合成の日本語コピー。", "tags": ["デモ"]}}}
        # The signed catalog already carries the registry text, so the l10n drift signal is false and the
        # empty plan stays catalog_update_required=False; refresh_metadata still forces generation.
        self.candidate["l10n"] = copy.deepcopy(demo_l10n["demo"])
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False)
        args = self.args(plan=str(self.directory / "plan.json"), output=str(self.directory / "refreshed"),
                         catalog=str(self.catalog_path), refresh_metadata=True)
        pathlib.Path(args.plan).write_bytes(catalog.encode(plan))
        metadata = {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"demo": 123}}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.downloads, "snapshot", return_value=metadata):
            publisher.catalog_phase(args, lambda p: oci.Registry(p, transport=self.server))
        result = catalog.loads((self.directory / "refreshed/payload.json").read_bytes())
        self.assertEqual(result["extensions"][0]["downloads"], 123)
        self.assertEqual(result["extensions"][0]["packages"], self.candidate["packages"])
        self.assertEqual(result["extensions"][0]["l10n"], demo_l10n["demo"])
        self.assertFalse((self.directory / "refreshed/catalog.json").exists())
        self.assertFalse(any(c[0] in ("POST", "PUT", "DELETE") for c in self.server.calls))

    def test_l10n_registry_only_drift_empty_plan_still_generates_payload(self):
        # A registry-only translation change has no version entries or removed ids, but must still
        # regenerate the catalog; the plan flag is set as push() computes it.
        demo_l10n = {"demo": {"en": {"name": "Demo EN", "description": "New English marketplace copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "新しい日本語の説明。", "tags": ["デモ"]}}}
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], removed_ids=[],
                    catalog_update_required=True)
        args = self.args(plan=str(self.directory / "plan-l10n.json"),
                         output=str(self.directory / "l10n-out"), catalog=str(self.catalog_path))
        pathlib.Path(args.plan).write_bytes(catalog.encode(plan))
        metadata = {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"demo": 9}}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.downloads, "snapshot", return_value=metadata), \
             mock.patch.object(publisher, "generate_payload", wraps=publisher.generate_payload) as generate:
            publisher.catalog_phase(args, lambda p: oci.Registry(p, transport=self.server))
        self.assertTrue(generate.called, "catalog_phase must call generate_payload for l10n-only drift")
        payload_path = self.directory / "l10n-out" / "payload.json"
        self.assertTrue(payload_path.exists())
        result = catalog.loads(payload_path.read_bytes())
        self.assertEqual(result["extensions"][0]["l10n"], demo_l10n["demo"])
        self.assertEqual(result["extensions"][0]["downloads"], 9)

    def test_validate_plan_rejects_l10n_drift_signal_mismatch(self):
        # The empty version plan must really be empty: sign the candidate (the same 2.0.0 manifest the
        # source mocks return) so desired_entries() has no version difference. The only drift is the
        # registry translations absent from the signed catalog.
        demo_l10n = {"demo": {"en": {"name": "Demo EN", "description": "New copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "新しい説明。", "tags": ["デモ"]}}}
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        _, raw_body = catalog.verified(self.catalog_path)
        with mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n):
            self.assertEqual(publisher.desired_entries(raw_body, "versions"), [])
            plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], removed_ids=[],
                        catalog_update_required=False)
            with self.assertRaisesRegex(ValueError, "catalog-update signal"):
                publisher.validate_plan(plan, raw, raw_body, SHA)

    def test_push_plan_flag_includes_registry_l10n_drift_with_empty_versions(self):
        # push() itself must compute the l10n drift signal when the version plan is empty; it must not
        # construct a registry client because there are no package entries to publish or verify.
        demo_l10n = {"demo": {"en": {"name": "Demo EN", "description": "New copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "新しい説明。", "tags": ["デモ"]}}}
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        self.write_signed(self.body)
        output = self.directory / "push-l10n"
        args = self.args(mode="versions", output=str(output), catalog=str(self.catalog_path))
        env = {**os.environ, "GHCR_TOKEN": "synthetic-token", "GITHUB_ACTOR": "synthetic-user"}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.oci, "Registry") as registry_cls, \
             mock.patch.dict(os.environ, env, clear=True):
            publisher.push(args)
        plan = catalog.loads((output / "plan.json").read_bytes())
        self.assertEqual(plan["entries"], [])
        self.assertEqual(plan["removed_ids"], [])
        self.assertIs(plan["catalog_update_required"], True)
        registry_cls.assert_not_called()

    def test_downloads_failure_prevents_payload_output(self):
        args = self.args(plan=str(self.directory / "plan.json"), output=str(self.directory / "failed"), catalog=str(self.catalog_path))
        pathlib.Path(args.plan).write_bytes(catalog.encode(self.plan))
        demo_l10n = {"demo": {"en": {"name": "Demo", "description": "Synthetic English copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "合成の日本語コピー。", "tags": ["デモ"]}}}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.downloads, "snapshot", side_effect=ValueError("synthetic unavailable")):
            with self.assertRaisesRegex(ValueError, "unavailable"):
                publisher.catalog_phase(args, lambda p: oci.Registry(p, transport=self.server))
        self.assertFalse((self.directory / "failed/payload.json").exists())

    def test_tags_only_platform_catalog_update_verifies_without_reupload(self):
        m = dict(self.entry["manifest"], runtime={"command": {"linux-amd64": "bin/linux", "darwin-arm64": "bin/mac"}})
        packages = []
        for platform, path in m["runtime"]["command"].items():
            data = archive(m, [(path, b"binary", 0o755)])
            obj = oci.manifest("demo", m["version"], oci.digest(data), len(data), platform)
            encoded = oci.manifest_bytes(obj)
            ref = oci.digest(encoded)
            self.server.blobs[oci.digest(data)] = data
            self.server.manifests[ref] = encoded
            packages.append({"url": oci.package_url("demo", ref), "sha256": oci.digest(data)[7:],
                             "size": len(data), "platforms": [platform]})
        self.entry.update(manifest=m, packages=packages)
        raw, _ = self.write_signed(self.body)
        changed = dict(copy.deepcopy(self.entry), tags=["new"])
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[changed])
        with mock.patch.object(publisher.manifests, "packaged", return_value=m), \
             mock.patch.object(publisher.manifests, "tags", return_value=["new"]):
            result = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA,
                                                             lambda p: oci.Registry(p, transport=self.server)))
        self.assertEqual(result["extensions"], [changed])
        self.assertEqual(result["extensions"][0]["packages"], packages)
        self.assertEqual(result["generation"]["base_catalog_hash"], oci.digest(raw))
        self.assertEqual(result["generation"]["source_commit"], SHA)
        self.assertFalse(any(c[0] in ("POST", "PUT", "DELETE") for c in self.server.calls))

    def test_actual_remote_gate_rejects_wrong_checkout_before_credentials(self):
        remote = {"full_name": publisher.FINAL_REPOSITORY, "id": publisher.CLEANED_REPOSITORY_ID}
        with mock.patch.object(publisher, "gh", return_value=catalog.encode(remote)), \
             mock.patch.object(publisher.index, "git", return_value=("2" * 40).encode()):
            with self.assertRaisesRegex(ValueError, "checkout"):
                publisher.cutover_gate(self.args())

    def test_private_registry_blocks_payload_generation(self):
        self.server.failure = 403
        with self.assertRaisesRegex(ValueError, "403"):
            publisher.generate_payload(self.plan, self.catalog_path, SHA, lambda p: oci.Registry(p, transport=self.server))

    def test_partial_stale_or_foreign_plan_fails_before_registry(self):
        for change in ({"entries": []}, {"head_sha": "2" * 40}, {"repository_id": 123},
                       {"base_payload_sha256": "sha256:" + "2" * 64}, {"mode": "unknown"}):
            plan = dict(self.plan, **change)
            factory = mock.Mock()
            with self.assertRaises(ValueError):
                publisher.generate_payload(plan, self.catalog_path, SHA, factory)
            factory.assert_not_called()

    def test_plan_manifest_tampering_fails(self):
        plan = copy.deepcopy(self.plan)
        plan["entries"][0]["manifest"]["name"] = "Tampered"
        raw, body = catalog.verified(self.catalog_path)
        with self.assertRaisesRegex(ValueError, "manifest"):
            publisher.validate_plan(plan, raw, body, SHA)

    def test_existing_version_resumes_without_rebuilding(self):
        registry = oci.Registry(oci.repository("demo"), "synthetic", "synthetic", transport=self.server)
        package = publisher.reuse_version(registry, self.candidate)
        self.assertEqual(package, self.candidate["packages"][0])
        self.assertFalse(any(c[0] in ("POST", "PUT") for c in self.server.calls))

    def test_unchanged_catalog_reverifies_and_reuses_exact_signature(self):
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False)
        with mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic-unused"), clear=True):
            result = publisher.unchanged_catalog(plan, self.catalog_path, SHA,
                                                 lambda path: oci.Registry(path, transport=self.server))
        self.assertEqual(result, self.catalog_path.read_bytes())
        self.assertEqual(catalog.verified(self.catalog_path)[0], raw)
        self.assertFalse(any(c[0] in ("POST", "PUT", "DELETE") for c in self.server.calls))
        for invalid in (dict(plan, entries=[self.candidate]), dict(plan, removed_ids=["demo"]),
                        dict(plan, base_payload_sha256="sha256:" + "2" * 64)):
            factory = mock.Mock()
            with self.assertRaises(ValueError):
                publisher.unchanged_catalog(invalid, self.catalog_path, SHA, factory)
            factory.assert_not_called()

    def test_unchanged_catalog_writes_verified_payload_and_envelope(self):
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        args = self.args(plan=str(self.directory / "plan.json"), output=str(self.directory / "result"), catalog=str(self.catalog_path))
        import json
        with open(args.plan, "w") as stream:
            json.dump(dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False), stream)
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic-unused"), clear=True):
            publisher.catalog_phase(args, lambda path: oci.Registry(path, transport=self.server))
        self.assertEqual((self.directory / "result/catalog.json").read_bytes(), self.catalog_path.read_bytes())
        self.assertEqual((self.directory / "result/payload.json").read_bytes(), catalog.verified(self.catalog_path)[0])

    def test_same_version_is_a_noop_preventing_catalog_pr_loops(self):
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        self.assertEqual(publisher.desired_entries(self.body, "versions"), [])
        self.body["extensions"][0]["manifest"]["name"] = "Unversioned change"
        with self.assertRaisesRegex(ValueError, "same-version"):
            publisher.desired_entries(self.body, "versions")

    def test_new_versions_cannot_publish_before_bootstrap_catalog(self):
        self.entry["packages"][0]["url"] = "release:demo-v1.2.3/demo-1.2.3.tar.gz"
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            publisher.desired_entries(self.body, "versions")

    def test_bootstrap_requires_all_fourteen_any_packages(self):
        with self.assertRaisesRegex(ValueError, "14"):
            publisher.desired_entries(self.body, "bootstrap")
        entries = []
        for i in range(14):
            entry = copy.deepcopy(self.entry)
            entry["manifest"]["id"] = "demo-" + str(i)
            entries.append(entry)
        body = dict(self.body, extensions=entries)
        self.assertEqual(len(publisher.desired_entries(body, "bootstrap")), 14)
        body["extensions"][0]["packages"][0]["platforms"] = ["linux-amd64"]
        with self.assertRaisesRegex(ValueError, "any"):
            publisher.desired_entries(body, "bootstrap")

    def test_artifact_run_provenance_fail_closed(self):
        run = {"repository": {"id": publisher.CLEANED_REPOSITORY_ID}, "head_sha": SHA, "head_branch": "main",
               "conclusion": None, "status": "in_progress", "path": ".github/workflows/ci.yml", "event": "push"}
        jobs = {"total_count": 1, "jobs": [{"name": "packages", "status": "completed", "conclusion": "success"}]}
        with mock.patch.object(publisher, "cutover_gate"):
            with mock.patch.object(publisher, "gh", side_effect=[catalog.encode(run), catalog.encode(jobs)]):
                publisher.validate_run(self.args())
            for change in ({"event": "pull_request"}, {"head_branch": "untrusted"},
                           {"head_sha": "2" * 40}, {"repository": {"id": 123}}, {"path": "other.yml"}):
                with mock.patch.object(publisher, "gh", return_value=catalog.encode(dict(run, **change))):
                    with self.assertRaises(ValueError):
                        publisher.validate_run(self.args())
            # A rerun may have completed packages successfully even though a later visibility gate failed.
            manual = dict(run, event="workflow_dispatch", conclusion="failure")
            with mock.patch.object(publisher, "gh", side_effect=[catalog.encode(manual), catalog.encode(jobs)]):
                publisher.validate_run(self.args())
            for bad_jobs in ({"total_count": 0, "jobs": []},
                             {"total_count": 1, "jobs": [{"name": "packages", "status": "completed", "conclusion": "failure"}]},
                             {"total_count": 1, "jobs": [{"name": "packages", "status": "completed", "conclusion": "skipped"}]},
                             {"total_count": 101, "jobs": [jobs["jobs"][0]]}):
                with mock.patch.object(publisher, "gh", side_effect=[catalog.encode(manual), catalog.encode(bad_jobs)]):
                    with self.assertRaises(ValueError):
                        publisher.validate_run(self.args())

    def test_workflow_and_ci_never_mutate_releases_or_default_branch(self):
        root = pathlib.Path(__file__).resolve().parent.parent
        text = "\n".join((root / p).read_text() for p in (".github/workflows/ci.yml", "scripts/ci.sh", "scripts/release.sh", "scripts/publish-oci.py"))
        for prohibited in ("gh release create", "gh release delete", "git tag ", "git push", "git rebase", "INDEX_DEPLOY_KEY", "::warning::no EXTENSION_MARKET_SIGNING_KEY"):
            self.assertNotIn(prohibited, text)
        self.assertIn("dedicated catalog-update issue", text)
        self.assertNotIn("PERSONA_OCI_CUTOVER_READY", text)
        self.assertIn("verified-unsigned-payload", text)
        self.assertIn("signed-oci-catalog", text)


if __name__ == "__main__":
    unittest.main()
