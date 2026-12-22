import fnmatch
import gzip
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
GATE = ROOT / "scripts/ci/desktop-release-gate.sh"
PACKAGE = ROOT / "scripts/ci/desktop-package.sh"
MAC = ("PERSONA_DESKTOP_APP_ID", "MAC_CSC_LINK", "MAC_CSC_KEY_PASSWORD", "APPLE_API_KEY", "APPLE_API_KEY_ID", "APPLE_API_ISSUER")
MAC_LINK = ("PERSONA_LINK_BUNDLE_ID", "MAC_CSC_LINK", "MAC_CSC_KEY_PASSWORD", "APPLE_API_KEY", "APPLE_API_KEY_ID", "APPLE_API_ISSUER", "SPARKLE_EDDSA_PRIVATE_KEY", "SPARKLE_PUBLIC_ED_KEY")
WIN = ("PERSONA_DESKTOP_APP_ID", "WIN_CSC_LINK", "WIN_CSC_KEY_PASSWORD")
DARWIN_CLI = ("MAC_CSC_LINK", "MAC_CSC_KEY_PASSWORD")


class DesktopReleaseGateTests(unittest.TestCase):
    """A version tag attaches desktop packages only when they can be signed, and says why when it does not."""

    def gate(self, tag, present=()):
        with tempfile.TemporaryDirectory() as directory:
            output, summary = Path(directory, "output"), Path(directory, "summary")
            env = {"PATH": os.environ["PATH"], "RELEASE_TAG": tag, "GITHUB_OUTPUT": str(output), "GITHUB_STEP_SUMMARY": str(summary)}
            env.update({f"HAS_{name}": "true" for name in present})
            result = subprocess.run([host_bash.bash(), str(GATE)], cwd=ROOT, env=env, capture_output=True, text=True, check=False)
            self.assertEqual(result.returncode, 0, result.stderr)
            values = dict(line.split("=", 1) for line in output.read_text().splitlines())
            return values, summary.read_text()

    def test_no_secrets_skips_both_platforms_and_names_what_is_missing(self):
        values, summary = self.gate("v1.2.0")
        self.assertEqual(values, {"version": "1.2.0", "mac": "false", "win": "false", "darwin_cli": "false", "mac_link": "false"})
        self.assertIn("macOS desktop packages skipped: Environment secrets not configured: " + " ".join(MAC), summary)
        self.assertIn("Windows desktop package skipped: Environment secrets not configured: " + " ".join(WIN), summary)
        self.assertIn("Darwin CLI signing blocked: Environment secrets not configured: " + " ".join(DARWIN_CLI), summary)
        self.assertIn("Persona Link macOS bundle skipped: Environment secrets not configured: " + " ".join(MAC_LINK), summary)

    def test_each_platform_needs_all_of_its_own_secrets(self):
        values, summary = self.gate("v1.2.0", MAC)
        self.assertEqual((values["mac"], values["win"], values["mac_link"]), ("true", "false", "false"))
        self.assertIn("WIN_CSC_LINK WIN_CSC_KEY_PASSWORD", summary)
        values, _ = self.gate("v1.2.0", WIN)
        self.assertEqual((values["mac"], values["win"], values["mac_link"]), ("false", "true", "false"))
        for absent in MAC:
            with self.subTest(absent=absent):
                values, summary = self.gate("v1.2.0", [name for name in MAC if name != absent])
                self.assertEqual(values["mac"], "false")
                self.assertIn(absent, summary)
        for absent in MAC_LINK:
            with self.subTest(link_absent=absent):
                values, summary = self.gate("v1.2.0", [name for name in MAC_LINK if name != absent])
                self.assertEqual(values["mac_link"], "false")
                self.assertIn(absent, summary)
        values, _ = self.gate("v1.2.0", set(MAC) | set(WIN) | set(MAC_LINK))
        self.assertEqual(values, {"version": "1.2.0", "mac": "true", "win": "true", "darwin_cli": "true", "mac_link": "true"})

    def test_the_version_is_the_tag_and_a_stable_or_beta_semver(self):
        self.assertEqual(self.gate("v10.20.30", set(MAC) | set(WIN) | set(MAC_LINK))[0], {"version": "10.20.30", "mac": "true", "win": "true", "darwin_cli": "true", "mac_link": "true"})
        for tag in ("v1.2", "vnext", "v1.2.0+build", "v1.2.0 x"):
            with self.subTest(tag=tag):
                values, summary = self.gate(tag, set(MAC) | set(WIN) | set(MAC_LINK))
                self.assertEqual((values["mac"], values["win"], values["darwin_cli"], values["mac_link"]), ("false", "false", "false", "false"))
                self.assertIn("is not v<major>.<minor>.<patch>", summary)
        values, summary = self.gate("v1.3.0-rc1", set(MAC) | set(WIN) | set(MAC_LINK))
        self.assertEqual(values, {"version": "1.3.0-rc1", "mac": "false", "win": "false", "darwin_cli": "true", "mac_link": "false"})
        self.assertIn("is not v<major>.<minor>.<patch>", summary)
        for tag in ("v1.3.0-beta.2",):
            values, summary = self.gate(tag, set(MAC) | set(WIN) | set(MAC_LINK))
            self.assertEqual(values, {"version": tag[1:], "mac": "true", "win": "true", "darwin_cli": "true", "mac_link": "true"})
            self.assertIn("beta channel", summary)
            self.assertIn("stable latest.yml is not replaced", summary)

    def test_a_secret_value_never_reaches_the_gate(self):
        release = (ROOT / ".github/workflows/release.yml").read_text()
        gate = release.split("\n  desktop-gate:\n", 1)[1].split("\n  desktop-mac:\n", 1)[0]
        for line in gate.splitlines():
            if "secrets." in line:
                self.assertRegex(line, r"^\s+HAS_[A-Z_]+: \$\{\{ secrets\.[A-Z_]+ != '' \}\}$")

    def test_prerelease_cli_signing_is_available_when_desktop_packages_are_not(self):
        for tag, version in (("v1.3.0", "1.3.0"), ("v1.3.0-beta.1", "1.3.0-beta.1")):
            with self.subTest(tag=tag):
                values, summary = self.gate(tag, DARWIN_CLI)
                self.assertEqual(values["version"], version)
                self.assertEqual((values["mac"], values["win"]), ("false", "false"))
                self.assertEqual(values.get("darwin_cli"), "true")
                if "-" in version:
                    self.assertIn("Desktop prerelease packages use electron-updater's beta channel", summary)
                    self.assertIn("stable latest.yml is not replaced", summary)

    def test_missing_cli_certificate_reports_a_distinct_blocked_result(self):
        for tag in ("v1.3.0", "v1.3.0-beta.1"):
            for absent in DARWIN_CLI:
                with self.subTest(tag=tag, absent=absent):
                    present = [name for name in DARWIN_CLI if name != absent]
                    values, summary = self.gate(tag, present)
                    blocked = [line for line in summary.splitlines() if "Darwin CLI signing blocked" in line]
                    self.assertEqual(len(blocked), 1, summary)
                    self.assertEqual(values.get("darwin_cli"), "false")
                    mentioned = {name for name in set(MAC) | set(WIN) if name in blocked[0]}
                    self.assertEqual(mentioned, {absent})


class DesktopPackageScriptTests(unittest.TestCase):
    def package(self, **env):
        return subprocess.run([host_bash.bash(), str(PACKAGE), "win"], cwd=ROOT, env={"PATH": os.environ["PATH"], **env}, capture_output=True, text=True, check=False)

    def test_a_release_build_refuses_to_fall_back_to_unsigned(self):
        result = self.package(PERSONA_DESKTOP_REQUIRE_SIGNING="1")
        self.assertEqual(result.returncode, 2)
        self.assertIn("no certificate was supplied", result.stderr)

    def test_a_release_build_refuses_the_placeholder_app_id(self):
        for app_id in ("", "com.example.persona.desktop"):
            with self.subTest(app_id=app_id):
                result = self.package(PERSONA_DESKTOP_REQUIRE_SIGNING="1", CSC_LINK="placeholder", PERSONA_DESKTOP_APP_ID=app_id)
                self.assertEqual(result.returncode, 2)
                self.assertIn("not the registered app ID", result.stderr)

    def test_the_version_must_be_semver(self):
        result = self.package(PERSONA_DESKTOP_VERSION="1.2")
        self.assertEqual(result.returncode, 2)
        self.assertIn("not a semantic version", result.stderr)

    def test_beta_packaging_uses_its_own_update_channel_and_prerelease(self):
        script = PACKAGE.read_text()
        self.assertIn('"$PERSONA_DESKTOP_VERSION" == *-beta.*', script)
        self.assertIn('"-c.publish.channel=beta"', script)
        self.assertIn('"-c.publish.releaseType=prerelease"', script)
        self.assertIn("only beta prereleases have a supported update channel", script)
        # The pinned builder derives the metadata filename from publish.channel, not from extraMetadata.version.
        builder = (ROOT / "desktop/node_modules/app-builder-lib/out/publish/updateInfoBuilder.js")
        if builder.is_file():
            self.assertIn('publishConfig.channel || "latest"', builder.read_text())
            self.assertIn('`${channel}${osSuffix}', builder.read_text())

    def test_no_registered_identity_is_written_into_the_repository(self):
        production = yaml.load((ROOT / "desktop/electron-builder.yml").read_text(), Loader=yaml.BaseLoader)
        self.assertEqual(production["appId"], "${env.PERSONA_DESKTOP_APP_ID}")
        self.assertEqual(production["publish"]["provider"], "github")
        self.assertNotIn("update-test", str(production["files"]))


class DesktopReleaseWorkflowTests(unittest.TestCase):
    def setUp(self):
        self.jobs = yaml.load((ROOT / ".github/workflows/release.yml").read_text(), Loader=yaml.BaseLoader)["jobs"]

    def test_the_administrator_gate_stays_in_front_of_every_desktop_job(self):
        self.assertEqual(self.jobs["desktop-gate"]["needs"], "authorize")
        self.assertEqual(self.jobs["desktop-gate"]["if"], "github.event_name == 'push' && github.ref_type == 'tag'")
        # The gate reads only secret presence, but presence is environment-scoped too: without this binding the
        # documented environment-only configuration would always skip both signed platforms.
        self.assertEqual(self.jobs["desktop-gate"]["environment"], "persona-desktop-release")
        for name in ("desktop-mac", "desktop-win"):
            self.assertEqual(self.jobs[name]["needs"], ["authorize", "desktop-gate"])
            self.assertNotIn("permissions", self.jobs[name])
            self.assertEqual(self.jobs[name]["environment"], "persona-desktop-release")
        self.assertEqual(self.jobs["desktop-mac"]["if"], "needs.desktop-gate.outputs.mac == 'true'")
        self.assertEqual(self.jobs["desktop-win"]["if"], "needs.desktop-gate.outputs.win == 'true'")
        self.assertIn("publish", self.jobs["desktop-publish"]["needs"])
        self.assertEqual(self.jobs["desktop-publish"]["permissions"], {"contents": "write"})

    def test_release_packages_are_signed_versioned_from_the_tag_and_verified(self):
        for name, verify in (("desktop-mac", "spctl --assess"), ("desktop-win", "Get-AuthenticodeSignature")):
            steps = self.jobs[name]["steps"]
            build = next(step for step in steps if "desktop-package.sh" in step.get("run", ""))
            self.assertEqual(build["env"]["PERSONA_DESKTOP_REQUIRE_SIGNING"], "1")
            self.assertEqual(build["env"]["PERSONA_DESKTOP_VERSION"], "${{ needs.desktop-gate.outputs.version }}")
            self.assertEqual(build["env"]["PERSONA_DESKTOP_APP_ID"], "${{ secrets.PERSONA_DESKTOP_APP_ID }}")
            index = steps.index(build)
            self.assertIn(verify, steps[index + 1]["run"])
            self.assertIn("upload-artifact", steps[index + 2]["uses"])

    def test_missing_secrets_do_not_fail_the_release(self):
        # Skipped desktop jobs leave the image and Release jobs untouched, and nothing desktop is needed by them.
        for name in ("smoke", "publish"):
            self.assertNotIn("desktop", str(self.jobs[name]["needs"]))
        self.assertIn("needs.publish.result == 'success'", self.jobs["desktop-publish"]["if"])
        self.assertIn("!cancelled()", self.jobs["desktop-publish"]["if"])
        self.assertNotIn("always()", self.jobs["desktop-publish"]["if"])

    def test_update_metadata_is_uploaded_after_the_packages(self):
        steps = self.jobs["desktop-publish"]["steps"]
        upload = next(step for step in steps if '"${packages[@]}" --clobber' in step.get("run", ""))
        script = upload["run"]
        self.assertLess(script.index('"${packages[@]}" --clobber'), script.index('"${metadata[@]}" --clobber'))
        for pattern in ("*.dmg", "*.zip", "*.exe", "*.blockmap", "*.yml", "*.xml"):
            self.assertIn(pattern, script)

    def test_persona_link_mac_job_runs_in_protected_environment_with_isolated_certificate(self):
        job = self.jobs["persona-link-mac"]
        self.assertEqual(job["needs"], ["authorize", "desktop-gate"])
        self.assertEqual(job["if"], "needs.desktop-gate.outputs.mac_link == 'true'")
        self.assertEqual(job["environment"], "persona-desktop-release")
        self.assertNotIn("permissions", job)
        install = next(step for step in job["steps"] if "security import" in step.get("run", ""))
        for name in DARWIN_CLI:
            self.assertEqual(install["env"][name], f"${{{{ secrets.{name} }}}}")
            for step in job["steps"]:
                if step is not install:
                    self.assertNotIn(f"secrets.{name}", str(step))
        self.assertEqual(self.jobs["desktop-gate"]["outputs"].get("mac_link"), "${{ steps.gate.outputs.mac_link }}")
        self.assertIn("persona-link-mac", self.jobs["desktop-publish"]["needs"])
        self.assertIn("needs.persona-link-mac.result == 'success'", self.jobs["desktop-publish"]["if"])

    def test_prerelease_cli_job_uses_cli_availability_version_and_beta_channel(self):
        job = self.jobs["darwin-cli-sign"]
        self.assertEqual(job["needs"], ["authorize", "desktop-gate", "publish"])
        steps = job["steps"]
        build = next(step for step in steps if "scripts/release/publish.sh" in step.get("run", ""))
        manifest = next(step for step in steps if "release manifest" in step.get("run", ""))
        for step in (build, manifest):
            self.assertEqual(step["env"]["VERSION"], "${{ needs.desktop-gate.outputs.version }}")
            self.assertEqual(step["env"]["RELEASE_CHANNEL"], "${{ contains(github.ref_name, '-') && 'beta' || 'release' }}")
        self.assertEqual(build["env"]["PERSONA_RELEASE_BUILD"], "${{ steps.resume.outputs.number }}")
        upload = next(step for step in steps if "gh release upload" in step.get("run", ""))
        self.assertEqual(upload["env"]["RELEASE_TAG"], "${{ github.ref_name }}")
        self.assertEqual(job["if"], "needs.desktop-gate.outputs.darwin_cli == 'true'")

    def test_prerelease_cli_path_signs_verifies_rehashes_and_uploads_all_downloads(self):
        job = self.jobs["darwin-cli-sign"]
        steps = job["steps"]
        build = next(step for step in steps if "scripts/release/publish.sh" in step.get("run", ""))
        install = next(step for step in steps if "security import" in step.get("run", ""))
        sign = next(step for step in steps if "sign_darwin_cli.py" in step.get("run", ""))
        manifest = next(step for step in steps if "release manifest" in step.get("run", ""))
        upload = next(step for step in steps if "gh release upload" in step.get("run", ""))
        self.assertLess(steps.index(build), steps.index(install))
        self.assertLess(steps.index(install), steps.index(sign))
        self.assertLess(steps.index(sign), steps.index(manifest))
        self.assertLess(steps.index(manifest), steps.index(upload))
        self.assertIn("Developer ID Application", install["run"])
        self.assertIn("Darwin CLI signing blocked", install["run"])
        self.assertIn("sign_darwin_cli.py build-publish/bin --identity", sign["run"])
        self.assertIn("shasum -a 256 -- *.gz > ci-SHA256SUMS", manifest["run"])
        self.assertIn("release manifest", manifest["run"])
        self.assertIn("release verify", manifest["run"])
        patterns = re.findall(r'build-publish/bin/[^\s";]+', upload["run"])
        for program in ("personad", "persona-node", "persona-link", "persona-hub", "persona-manager"):
            for architecture in ("amd64", "arm64"):
                archive = f"build-publish/bin/{program}-darwin-{architecture}.gz"
                with self.subTest(archive=archive):
                    self.assertTrue(any(fnmatch.fnmatchcase(archive, pattern) for pattern in patterns), archive)
        for metadata in ("ci-latest.json", "ci-SHA256SUMS", "VERSION"):
            self.assertIn(f"build-publish/bin/{metadata}", upload["run"])
        self.assertIn(".digest", upload["run"])
        # A missing certificate makes the whole build/sign/upload job skip; there is no ad-hoc upload fallback.
        self.assertEqual(job["if"], "needs.desktop-gate.outputs.darwin_cli == 'true'")

    def test_signed_darwin_binaries_are_recompressed_before_hashing(self):
        manifest = next(step for step in self.jobs["darwin-cli-sign"]["steps"] if "release manifest" in step.get("run", ""))
        script = manifest["run"]
        self.assertIn("for program in personad persona-node persona-link persona-hub persona-manager; do", script)
        compress = "for program in " + script.split("for program in ", 1)[1].split("(cd build-publish/bin", 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            binaries = root / "build-publish/bin"
            binaries.mkdir(parents=True)
            expected = {}
            for program in ("personad", "persona-node", "persona-link", "persona-hub", "persona-manager"):
                for architecture in ("amd64", "arm64"):
                    path = binaries / f"{program}-darwin-{architecture}"
                    expected[path.name] = f"Developer ID signed {program} {architecture}".encode()
                    path.write_bytes(expected[path.name])
                    Path(str(path) + ".gz").write_bytes(gzip.compress(b"stale ad-hoc bytes"))
            result = subprocess.run([host_bash.bash(), "-eu", "-o", "pipefail", "-c", compress], cwd=root,
                                    capture_output=True, text=True, check=False)
            self.assertEqual(result.returncode, 0, result.stderr)
            for name, contents in expected.items():
                with self.subTest(archive=name):
                    self.assertEqual(gzip.decompress((binaries / (name + ".gz")).read_bytes()), contents)
        self.assertLess(script.index('gzip -n -9 -c "$bin" > "$bin.gz"'), script.index("shasum -a 256"))

    def test_cli_signing_leaves_stable_desktop_and_latest_policies_unchanged(self):
        self.assertEqual(self.jobs["desktop-mac"]["if"], "needs.desktop-gate.outputs.mac == 'true'")
        self.assertEqual(self.jobs["desktop-win"]["if"], "needs.desktop-gate.outputs.win == 'true'")
        metadata = next(step for step in self.jobs["publish"]["steps"] if step.get("uses") == "docker/metadata-action@v5")
        self.assertEqual(metadata["with"]["flavor"], "latest=false")
        self.assertNotIn("type=raw,value=latest", metadata["with"]["tags"])
        create = next(step for step in self.jobs["publish"]["steps"] if step.get("name") == "Create GitHub Release")
        self.assertIn('if [[ "$RELEASE_TAG" == *-* ]]; then', create["run"])
        self.assertIn("args+=(--prerelease)", create["run"])
        self.assertIn("args=(--latest=false ", create["run"])
        self.assertEqual(self.jobs["darwin-cli-sign"]["if"], "needs.desktop-gate.outputs.darwin_cli == 'true'")

    def test_cli_gate_uses_presence_only_and_signing_stays_in_protected_environment(self):
        gate = self.jobs["desktop-gate"]
        gate_step = next(step for step in gate["steps"] if "desktop-release-gate.sh" in step.get("run", ""))
        for name in DARWIN_CLI:
            self.assertEqual(gate_step["env"][f"HAS_{name}"], f"${{{{ secrets.{name} != '' }}}}")
        job = self.jobs["darwin-cli-sign"]
        self.assertEqual(job["environment"], "persona-desktop-release")
        install = next(step for step in job["steps"] if "security import" in step.get("run", ""))
        for name in DARWIN_CLI:
            self.assertEqual(install["env"][name], f"${{{{ secrets.{name} }}}}")
            for step in job["steps"]:
                if step is not install:
                    self.assertNotIn(f"secrets.{name}", str(step))
        self.assertEqual(gate["outputs"].get("darwin_cli"), "${{ steps.gate.outputs.darwin_cli }}")

    def test_documented_secrets_are_in_their_protected_environment(self):
        text = (ROOT / "docs/desktop/desktop.md").read_text()
        environment = re.search(r"create the `([a-z0-9-]+)` GitHub Environment", text).group(1)
        self.assertEqual(environment, "persona-desktop-release")
        release = yaml.load((ROOT / ".github/workflows/release.yml").read_text(), Loader=yaml.BaseLoader)
        for name in sorted(set(MAC) | set(WIN) | set(MAC_LINK)):
            self.assertIn(f"`{name}`", text)
            self.assertIn(f"secrets.{name}", str(release))
        for name, job in release["jobs"].items():
            if any(f"secrets.{secret}" in str(job) for secret in set(MAC) | set(WIN) | set(MAC_LINK)):
                self.assertEqual(job.get("environment"), environment,
                                 f"{name} must use the documented Environment")

    def test_desktop_ci_never_receives_signing_credentials(self):
        # Signing and notarization are release-only; a manually dispatched branch cannot sign arbitrary code.
        text = (ROOT / ".github/workflows/desktop-test.yml").read_text()
        self.assertNotIn("inputs.signed", text)
        for name in sorted(set(MAC) | set(WIN) | set(MAC_LINK)):
            self.assertNotIn(f"secrets.{name}", text)

    def test_persona_link_uses_rolling_feeds_and_merges_beta_appcast(self):
        mac_link = self.jobs["persona-link-mac"]
        build = next(step for step in mac_link["steps"] if "scripts/app/mac-link.sh release" in step.get("run", ""))
        script = build["run"]
        self.assertIn('PERSONA_LINK_SPARKLE_FEED_URL="https://github.com/$GH_REPO/releases/download/beta-channel/appcast-beta.xml"', script)
        self.assertIn('PERSONA_LINK_SPARKLE_FEED_URL="https://github.com/$GH_REPO/releases/latest/download/appcast.xml"', script)
        self.assertNotIn('PERSONA_LINK_SPARKLE_FEED_URL="https://github.com/$GH_REPO/releases/download/$RELEASE_TAG/', script)
        self.assertIn('PERSONA_LINK_DOWNLOAD_BASE_URL="https://github.com/$GH_REPO/releases/download/$RELEASE_TAG"', script)

        pub_steps = self.jobs["desktop-publish"]["steps"]
        upload_idx = next(i for i, step in enumerate(pub_steps) if '"${packages[@]}" --clobber' in step.get("run", ""))
        merge_idx = next(i for i, step in enumerate(pub_steps) if "sparkle_appcast.py merge" in step.get("run", ""))
        self.assertLess(upload_idx, merge_idx)
        merge_run = pub_steps[merge_idx]["run"]
        self.assertIn("gh release create beta-channel", merge_run)
        self.assertIn("--prerelease", merge_run)
        self.assertNotIn("--latest", merge_run)
        self.assertIn("gh release upload beta-channel", merge_run)
        self.assertNotIn("latest.json", merge_run)
        self.assertNotIn("android.json", merge_run)
        self.assertIn(".digest", merge_run)

    def test_release_publish_ownership_is_resolved_synchronously_and_keychain_cleaned(self):
        publish = self.jobs["publish"]
        self.assertEqual(publish["outputs"]["release_pr"], "${{ steps.create-release.outputs.release_pr }}")
        create = next(step for step in publish["steps"] if step.get("id") == "create-release")
        self.assertIn("find-release-pr", self.jobs["authorize"]["steps"][-1]["run"])
        self.assertIn('--notes "release-pr: $release_pr_number"', create["run"])
        self.assertEqual(create["env"]["release_pr_number"], "${{ needs.authorize.outputs.release_pr_number }}")

        cli_sign = self.jobs["darwin-cli-sign"]
        owner = next(step for step in cli_sign["steps"] if step.get("id") == "owner")
        self.assertEqual(owner["env"]["PUBLISH_RELEASE_PR"], "${{ needs.publish.outputs.release_pr }}")
        self.assertIn("release_body(read_body", create["run"])
        self.assertNotIn("gh release view", owner["run"])
        cleanup = next(step for step in cli_sign["steps"] if "Clean up temporary signing keychain" == step.get("name"))
        self.assertEqual(cleanup["if"], "always()")


if __name__ == "__main__":
    unittest.main()
