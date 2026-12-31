"""Release PR and protected publication workflow boundaries."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
PR = ROOT / ".github/workflows/release-pr.yml"
ANDROID_RELEASE = ROOT / ".github/workflows/android-release.yml"
IOS_RELEASE = ROOT / ".github/workflows/ios-release.yml"
PUBLISH = ROOT / ".github/workflows/release-publish.yml"
SCHEDULE = ROOT / ".github/workflows/release-schedule.yml"
CLI_WEB_RELEASE = ROOT / ".github/workflows/cli-web-release.yml"


class ReleaseWorkflowTests(unittest.TestCase):
    def setUp(self):
        self.pr = yaml.load(PR.read_text(), Loader=yaml.BaseLoader)
        self.android_release = yaml.load(ANDROID_RELEASE.read_text(), Loader=yaml.BaseLoader)
        self.ios_release = yaml.load(IOS_RELEASE.read_text(), Loader=yaml.BaseLoader)
        self.publish = yaml.load(PUBLISH.read_text(), Loader=yaml.BaseLoader)

    def test_only_explicit_admin_same_repository_release_prs_run(self):
        text = PR.read_text()
        self.assertIn("pull_request:", text)
        self.assertNotIn("pull_request_target:", text)
        self.assertIn("startsWith(github.event.pull_request.title, 'release:')", text)
        self.assertIn("github.event.pull_request.head.repo.full_name == github.repository", text)
        self.assertIn("github.event.pull_request.user.login == 'chyroc'", text)
        self.assertIn("github.event.pull_request.merge_commit_sha", text)
        self.assertEqual(self.pr["permissions"], {"actions": "read", "contents": "read"})
        for job in ("plan", "verify"):
            self.assertEqual(self.pr["jobs"][job]["permissions"]["checks"], "write")

    def test_all_platforms_feed_the_one_verified_plan(self):
        jobs = self.pr["jobs"]
        self.assertEqual(jobs["verify"]["needs"], ["plan", "cli-web", "android", "apple", "windows"])
        self.assertEqual(jobs["apple"]["needs"], ["plan", "cli-web", "android"])
        self.assertEqual(jobs["windows"]["needs"], ["plan", "cli-web", "android"])
        self.assertEqual(jobs["android"]["environment"], "persona-release")
        self.assertEqual(jobs["apple"]["environment"], "persona-release")
        self.assertEqual(jobs["windows"]["environment"], "persona-release")
        for name in ("android", "apple", "windows"):
            self.assertIn("release-pr-" + name + "-", str(jobs[name]))
        self.assertNotIn("cli-web", jobs["cli-web"].get("environment", ""))
        self.assertNotIn("secrets.", str(jobs["cli-web"]))
        upload = next(step for step in jobs["cli-web"]["steps"] if step.get("uses") == "actions/upload-artifact@v4")
        self.assertEqual(upload["if"], "always()")
        self.assertIn("unverified artifacts are diagnostic only", str(jobs["cli-web"]))
        self.assertEqual(jobs["android"]["steps"][2]["with"]["packages"], "platform-tools")
        # The December typed-web graph outgrew 4096 MB (beta.2 run 47659820187 tsc OOM, #24594);
        # every release-path web build shares the 8192 MB old-space cap.
        self.assertEqual(jobs["cli-web"]["steps"][5]["env"]["NODE_OPTIONS"], "--max-old-space-size=8192")
        self.assertIn('--receipt "$RUNNER_TEMP/android-receipt.json"', str(jobs["android"]))
        self.assertEqual(jobs["android"]["steps"][4]["with"]["path"], "${{ runner.temp }}/release-plan")
        self.assertIn('RUNNER_TEMP', str(jobs["android"]))
        self.assertNotIn("Path('release/plan.json')", str(jobs["android"]))
        self.assertIn('release-pr-plan-${{ needs.plan.outputs.pr }}', str(jobs))
        self.assertIn('release-pr-plan-${{ steps.source.outputs.number }}', str(jobs["plan"]))
        self.assertNotIn('release-pr-plan-${{ steps.plan.outputs.pr }}-${{ steps.plan.outputs.commit }}', str(jobs["plan"]))
        self.assertNotIn('release-pr-plan-${{ needs.plan.outputs.pr }}-${{ needs.plan.outputs.commit }}', str(jobs))

    def test_exact_merge_result_check_and_failure_propagation(self):
        jobs = self.pr["jobs"]
        self.assertEqual(jobs["plan"]["outputs"]["check_run_id"], "${{ steps.merge-check.outputs.id }}")
        plan_script = str(jobs["plan"]["steps"])
        self.assertIn("release_merge_check.py", plan_script)
        self.assertIn('test "$COMMIT" = "${{ github.event.pull_request.merge_commit_sha || github.sha }}"', plan_script)
        verify_script = str(jobs["verify"]["steps"])
        self.assertEqual(jobs["verify"]["steps"][0]["uses"], "actions/checkout@v4")
        gate = next(step for step in jobs["verify"]["steps"]
                    if step.get("name") == "Require every platform job to succeed before verification")
        self.assertEqual(gate["env"], {
            "CLI_WEB": "${{ needs.cli-web.result }}",
            "ANDROID": "${{ needs.android.result }}",
            "APPLE": "${{ needs.apple.result }}",
            "WINDOWS": "${{ needs.windows.result }}",
        })
        for failed in ("failure", "skipped", "cancelled"):
            with self.subTest(platform_result=failed):
                result = subprocess.run([host_bash.bash(), "-c", gate["run"]],
                                        env=dict(os.environ, CLI_WEB=failed, ANDROID="success", APPLE="success", WINDOWS="success"),
                                        capture_output=True, text=True, timeout=10)
                self.assertNotEqual(result.returncode, 0)
        self.assertEqual(subprocess.run([host_bash.bash(), "-c", gate["run"]],
                                        env=dict(os.environ, CLI_WEB="success", ANDROID="success", APPLE="success", WINDOWS="success"),
                                        capture_output=True, text=True, timeout=10).returncode, 0)
        self.assertIn('test "$result" = success', verify_script)
        self.assertIn("--conclusion success", verify_script)
        # GitHub skips the whole aggregate after a failed or skipped dependency by default. That would also skip
        # its failure-conclusion step and leave the exact merge-result check in_progress forever.
        self.assertEqual(jobs["verify"]["if"],
                         "always() && needs.plan.outputs.pr != '0' && needs.plan.outputs.version != ''")
        self.assertTrue(any(step.get("if") == "failure()" and "--conclusion failure" in step["run"]
                            for step in jobs["verify"]["steps"]))
        verified_upload = next(step for step in jobs["verify"]["steps"]
                               if step.get("uses") == "actions/upload-artifact@v4")
        self.assertEqual(verified_upload["if"], "success()")

    def test_cli_web_collection_uses_the_rendered_installer_and_stops_on_missing_outputs(self):
        step = next(step for step in self.pr["jobs"]["cli-web"]["steps"]
                    if step.get("name") == "Bind the verified downloads to the release plan")
        script = re.sub(r"\$\{\{.*?\}\}", "fixture", step["run"])
        required = ("install.sh", "bin/personad-linux-amd64.gz", "bin/VERSION",
                    "bin/SHA256SUMS", "bin/latest.json")
        for missing in (None, *required):
            with self.subTest(missing=missing), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                build = root / "build-publish"
                (build / "bin").mkdir(parents=True)
                for name in required:
                    if name != missing:
                        (build / name).write_text("rendered installer" if name == "install.sh" else name)
                # A stale file in bin must never replace the rendered build-root installer.
                (build / "bin/install.sh").write_text("stale installer")
                commands = root / "commands"
                commands.mkdir()
                python = commands / "python3"
                python.write_text('#!/bin/sh\nprintf called > bind-called\nexit "${BIND_EXIT:-0}"\n')
                python.chmod(0o755)
                env = dict(os.environ, PATH=str(commands) + os.pathsep + os.environ["PATH"])
                result = subprocess.run([host_bash.bash(), "-c", script], cwd=root, env=env,
                                        capture_output=True, text=True, timeout=20)
                if missing:
                    self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertFalse((root / "bind-called").exists())
                    continue
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual((root / "release/downloads/install.sh").read_text(), "rendered installer")
                self.assertTrue((root / "bind-called").exists())
                failed = subprocess.run([host_bash.bash(), "-c", script], cwd=root, env=dict(env, BIND_EXIT="37"),
                                        capture_output=True, text=True, timeout=20)
                self.assertEqual(failed.returncode, 37)
                self.assertIn("unverified artifacts are diagnostic only", failed.stderr)

    def test_android_release_reuses_exact_source_shards_before_signing(self):
        workflow = (ROOT / ".github/workflows/android-test.yml").read_text()
        release = PR.read_text()
        self.assertIn("required: true", workflow)
        self.assertEqual(yaml.load((ROOT / ".github/workflows/ci.yml").read_text(), Loader=yaml.BaseLoader)["jobs"]["android"]["with"]["commit"], "${{ github.sha }}")
        self.assertIn("ref: ${{ inputs.commit || github.sha }}", workflow)
        self.assertIn("lane: [lint-core-module, lint-feature-heavy, lint-feature-other, lint-app, lint-platform-spacepro, build-apk, build-guards, test-feature-chat-shots, test-feature-chat-core, test-feature-settings, test-feature-assistant, test-feature-agents, test-feature-other, test-core-hub, test-core-other, test-modules, test-app-debug, test-app-release, test-platform-spacepro, core-alone-test, core-alone-lint, hub-edition-core-only, hub-edition-full]", workflow)
        self.assertIn("android-source-receipt-${{ inputs.commit || github.sha }}-${{ matrix.lane }}-${{ github.run_id }}-${{ github.run_attempt }}", workflow)
        self.assertIn("JOB_STATUS: ${{ job.status }}", workflow)
        self.assertIn("scripts/ci/android_result.py bind", workflow)
        self.assertIn("scripts/ci/android_result.py verify", workflow)
        self.assertIn("uses: ./.github/workflows/android-test.yml", release)
        self.assertIn("commit: ${{ needs.plan.outputs.commit }}", release)
        self.assertIn("name: android-source-result-${{ needs.plan.outputs.commit }}-${{ github.run_id }}-${{ github.run_attempt }}", release)
        self.assertIn("--release-only", release)
        self.assertIn("Android test evidence belongs to another commit", release)
        self.assertIn("Android test evidence belongs to another workflow run", release)
        self.assertIn("Android test evidence belongs to another workflow attempt", release)
        self.assertEqual(self.pr["jobs"]["android"]["needs"], ["plan", "android-tests"])

    def test_apple_export_keychain_is_visible_to_xcode(self):
        steps = self.pr["jobs"]["apple"]["steps"]
        install = next(step for step in steps if step.get("name") == "Install the Apple Distribution identity and provisioning profiles")
        script = install["run"]
        # Importing into a temporary file and finding the identity there is not enough: xcodebuild searches the
        # default keychain domain. Add the temporary keychain without discarding the user's existing search list.
        self.assertIn('subprocess.check_output(["security", "list-keychains", "-d", "user"], text=True).splitlines()', script)
        self.assertIn('subprocess.run(["security", "list-keychains", "-d", "user", "-s", sys.argv[1], *paths], check=True)', script)
        self.assertIn('security list-keychains -d user | grep -F "$PERSONA_SIGNING_KEYCHAIN"', script)
        self.assertNotIn('security list-keychains -d user -s "$PERSONA_SIGNING_KEYCHAIN" $existing', script)

    def test_both_apple_release_jobs_pass_the_push_relay_to_the_release_config(self):
        # The hosted TestFlight build shipped an empty PersonaPushRelay because no protected value reached
        # ci_release_config.py (#25892); release.sh refuses one, so a job that drops it fails before the archive.
        for name, job in (("release-pr", self.pr["jobs"]["apple"]),
                          ("ios-release", self.ios_release["jobs"]["ios-testflight-release"])):
            with self.subTest(workflow=name):
                self.assertEqual(job["environment"], "persona-release")
                prepare = next(step for step in job["steps"]
                               if "ci_release_config.py apple" in step.get("run", ""))
                self.assertEqual(prepare["env"]["PERSONA_PUSH_RELAY"], "${{ secrets.PERSONA_PUSH_RELAY }}")
                self.assertNotIn("PERSONA_RELEASE_WITHOUT_PUSH_RELAY", str(job))

    def test_apple_archive_stages_exact_source_and_resolved_input(self):
        text = PR.read_text()
        for required in ('scripts/ci/apple_release_source.py', '--source "$GITHUB_WORKSPACE"',
                         '--destination "$RUNNER_TEMP/apple-release-source"', '--meta "$meta"',
                         'PERSONA_RELEASE_SOURCE'):
            self.assertIn(required, text)
        release = (ROOT / 'scripts/release/release.sh').read_text()
        self.assertIn('cd "$PERSONA_RELEASE_SOURCE"', release)
        self.assertLess(release.index('cd "$PERSONA_RELEASE_SOURCE"'), release.index('python3 scripts/persona_config.py xcconfig'))

    def test_windows_requires_native_execution_and_authenticode(self):
        text = PR.read_text()
        for program in ("persona-link", "personad", "persona-node"):
            self.assertIn(program + "-windows-amd64.exe.gz", text)
        self.assertIn("PERSONA_DESKTOP_REQUIRE_SIGNING", text)
        self.assertIn("Get-AuthenticodeSignature", text)
        self.assertIn("beta.yml", text)
        self.assertIn("latest.yml", text)
        # Native Windows checks must still run when Apple signing fails. Apple is a separate dependency of the
        # final aggregate, not an input to the Windows executables or desktop package.
        windows = self.pr["jobs"]["windows"]
        self.assertNotIn("apple", windows["needs"])
        self.assertNotIn("release-pr-apple", str(windows))
        self.assertEqual(self.pr["jobs"]["verify"]["needs"], ["plan", "cli-web", "android", "apple", "windows"])

    def test_pr_metadata_survives_the_clean_source_checkout(self):
        text = PR.read_text()
        self.assertIn("PR_JSON: ${{ runner.temp }}/release-pr.json", text)
        self.assertIn("PR_LIST_JSON: ${{ runner.temp }}/release-pr-list.json", text)
        self.assertIn("PR_REST_JSON: ${{ runner.temp }}/release-pr-rest.json", text)
        self.assertNotIn("json.load(open(\"release-pr.json\"))", text)
        self.assertNotIn("Path('release-pr.json')", text)
        self.assertNotIn("> release-pr.json", text)
        self.assertNotIn("> release-pr-list.json", text)
        self.assertNotIn("> release-pr-rest.json", text)
        self.assertIn('verify-pr --pr-json "$PR_JSON"', text)
        self.assertIn("GIT_COMMIT: ${{ github.event.pull_request.merge_commit_sha || github.sha }}", text)
        self.assertIn("COMMIT=\"$commit\" python3", text)
        self.assertIn("--json number,title,state,isDraft,baseRefName", text)
        self.assertNotIn("open(os.environ['PR_JSON'])", text)
        self.assertIn('json.load(open(sys.argv[1]))', text)

    def test_main_without_a_merged_release_pr_has_no_build_plan(self):
        text = PR.read_text()
        self.assertIn("Path(os.environ['PR_JSON']).write_text('{}')", text)
        self.assertNotIn("raise SystemExit(78)", text)
        self.assertIn("steps.source.outputs.number != '0'", str(self.pr["jobs"]["plan"]["steps"]))
        for name, job in self.pr["jobs"].items():
            if name != "plan":
                self.assertIn("needs.plan.outputs.version != ''", str(job["if"]), name)

    def test_merge_publication_is_protected_and_binds_the_actual_merge(self):
        text = PUBLISH.read_text()
        self.assertIn("github.event.workflow_run.conclusion == 'success'", text)
        self.assertIn("github.event.workflow_run.head_sha", text)
        self.assertIn('git fetch --no-tags origin main', text)
        self.assertIn('git merge-base --is-ancestor "$COMMIT" FETCH_HEAD', text)
        self.assertNotIn('refs/heads/main | cut -f1', text)
        self.assertIn("release/merged-pr.json", text)
        self.assertIn("mergeCommit", text)
        self.assertIn("github.actor == 'chyroc'", text)
        self.assertIn("github.triggering_actor == 'chyroc'", text)
        self.assertIn("authorize --pr-json", text)
        self.assertIn("github.event.workflow_run.head_branch == 'main'", text)
        self.assertEqual(self.publish["jobs"]["authorize"]["environment"], "persona-release")
        self.assertEqual(self.publish["jobs"]["cli-web"]["environment"], "persona-release")
        source = self.publish["jobs"]["source"]
        self.assertNotIn("environment", source)
        self.assertIn("release:", str(source))
        self.assertIn("needs.source.outputs.pr != ''", self.publish["jobs"]["authorize"]["if"])
        self.assertIn("needs.source.outputs.pr", str(self.publish["jobs"]["authorize"]["outputs"]))
        self.assertNotIn("pull_request_target:", text)

    def test_immutable_tag_and_download_verification_precede_beta_pointer(self):
        text = PUBLISH.read_text()
        self.assertIn("tag --plan release/plan.json", text)
        self.assertIn("Independently download every uploaded artifact", text)
        self.assertLess(text.index("independent_download_verified"), text.index("beta_channel_release.py"))
        self.assertIn("check_windows_artifacts", text)
        self.assertIn("check_android_index", text)
        self.assertNotIn("--no-verify", text)

    def test_schedule_opens_only_release_prs_and_never_publishes_directly(self):
        text = SCHEDULE.read_text()
        self.assertIn("- cron: '0 4 * * *'", text)
        self.assertIn("- cron: '0 */2 * * *'", text)
        self.assertNotIn("*/2 * * * *", text)
        self.assertIn("RELEASE_PR_TOKEN", text)
        self.assertIn("environment: persona-release", text)
        self.assertIn("create_release_pr.py", text)
        self.assertIn("RELEASE_PR_TOKEN", text)
        self.assertIn("missing RELEASE_PR_TOKEN", text)
        self.assertIn("git diff --cached --quiet", text)
        schedule = yaml.load(text, Loader=yaml.BaseLoader)
        self.assertEqual(schedule["concurrency"]["group"], "release-schedule-${{ inputs.channel || 'automatic' }}")
        self.assertEqual(schedule["concurrency"]["cancel-in-progress"], "${{ github.event_name == 'schedule' }}")
        self.assertEqual(schedule["jobs"]["plan"]["needs"], "channel")
        self.assertIn("release_candidate.py", text)
        select = next(step for step in schedule["jobs"]["plan"]["steps"]
                      if step.get("id") == "select")["run"]
        self.assertLess(select.index("release_candidate.py"), select.index("git fetch --no-tags origin main"))
        self.assertIn("An open release PR already owns this channel", select)
        self.assertNotIn("gh pr close", text)
        self.assertNotIn("gh pr edit", text)
        for step in schedule["jobs"]["plan"]["steps"]:
            if "env" in step and "CHANNEL" in step["env"]:
                self.assertEqual(step["env"]["CHANNEL"], "${{ needs.channel.outputs.name }}")
        channel_script = schedule["jobs"]["channel"]["steps"][0]["run"]
        self.assertIn('channel="$REQUESTED"', channel_script)
        self.assertIn('[[ "$EVENT" = schedule ]]', channel_script)
        self.assertNotIn("inputs.channel || (github.event.schedule", text)
        self.assertIn("git config user.email", text)
        self.assertIn('git switch -C "$BRANCH"', text)
        self.assertIn('candidate="$branch-r$suffix"', text)
        select = next(step for step in yaml.load(text, Loader=yaml.BaseLoader)["jobs"]["plan"]["steps"]
                      if step.get("id") == "select")["run"]
        self.assertLess(select.index("git fetch --no-tags origin main"), select.index('commit="$(git rev-parse HEAD)"'))
        self.assertLess(select.index("git switch --detach FETCH_HEAD"), select.index('commit="$(git rev-parse HEAD)"'))
        self.assertNotIn("gh pr create", text)
        self.assertIn("refs/heads/$branch", text)
        self.assertIn("preserve its failed source", text)
        self.assertIn("release-reserved.txt", text)
        self.assertIn("--reserved", text)
        self.assertLess(text.index('refs/heads/release/*'), text.index('schedule-version'))
        self.assertIn('releases/latest', text)
        self.assertIn('pulls?state=open&base=main&per_page=100" --paginate > release-open-prs.json', text)
        self.assertIn('pulls?state=open&base=main&per_page=100" --paginate > release-open-prs-current.json', text)
        self.assertIn('cp scripts/operations/release_candidate.py scripts/operations/release_pr.py "$RUNNER_TEMP/release-ops/"', text)
        self.assertLess(
            select.index('git switch --detach FETCH_HEAD'),
            select.index('cp scripts/operations/release_candidate.py scripts/operations/release_pr.py "$RUNNER_TEMP/release-ops/"'),
        )
        self.assertLess(
            select.index('cp scripts/operations/release_candidate.py scripts/operations/release_pr.py "$RUNNER_TEMP/release-ops/"'),
            select.index('git switch --detach "$green_commit"'),
        )
        self.assertIn('"$RUNNER_TEMP/release-ops/release_candidate.py" --repository "$REPOSITORY" --channel "$CHANNEL" --pulls release-open-prs-current.json', text)
        self.assertIn('"$RUNNER_TEMP/release-ops/release_candidate.py" --repository "$REPOSITORY" --branch "$branch" --pulls release-open-prs-current.json', text)
        self.assertNotIn('scripts/operations/release_candidate.py --repository "$REPOSITORY" --branch', text)
        self.assertNotIn("--jq --arg", text)
        self.assertNotIn("--force", text)
        self.assertNotIn('refs/tags/$TAG', text)
        self.assertNotIn("gh release create", text)

    def test_schedule_replacement_candidates_keep_the_old_source_and_allocate_a_fresh_branch(self):
        schedule = yaml.load(SCHEDULE.read_text(), Loader=yaml.BaseLoader)
        lines = schedule["jobs"]["plan"]["steps"][1]["run"].splitlines()
        start = next(index for index, line in enumerate(lines) if line.strip() == "suffix=0")
        end = next(index for index in range(start, len(lines)) if lines[index].strip() == 'branch="$candidate"')
        fragment = "\n".join(lines[start:end + 1]) + '\nprintf \'%s\\n\' "$branch"\n'
        for refs, expected in (("", "release/0.10.0"),
                               ("a" * 40 + "\trefs/heads/release/0.10.0\n", "release/0.10.0-r1"),
                               ("a" * 40 + "\trefs/heads/release/0.10.0\n"
                                + "b" * 40 + "\trefs/heads/release/0.10.0-r1\n", "release/0.10.0-r2")):
            with self.subTest(branch=expected), tempfile.TemporaryDirectory() as directory:
                fixture = Path(directory)
                fake = fixture / "git"
                fake.write_text("#!/bin/sh\n"
                                "[ \"$1\" = ls-remote ] || exit 2\n"
                                "case \"$REFS\" in *\"$4\"*) exit 0 ;; *) exit 1 ;; esac\n")
                fake.chmod(0o755)
                result = subprocess.run([host_bash.bash(), "-c", fragment], cwd=fixture,
                                        env=dict(os.environ, PATH=str(fixture) + os.pathsep + os.environ["PATH"],
                                                 branch="release/0.10.0", REFS=refs, REPOSITORY="nwverse/persona"), capture_output=True, text=True, timeout=20)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout.strip(), expected)
                # A failed candidate's old ref is never overwritten: -rN advances until no remote branch owns it.

    def test_schedule_reserved_versions_are_safe_and_remain_separate_arguments(self):
        text = SCHEDULE.read_text()
        schedule = yaml.load(text, Loader=yaml.BaseLoader)
        lines = schedule["jobs"]["plan"]["steps"][1]["run"].splitlines()
        first = next(index for index, line in enumerate(lines) if "planner=(python3" in line)
        end = next(index for index in range(first, len(lines)) if lines[index].startswith("selection="))
        fragment = "\n".join(lines[first:end + 1])
        prefix = ["./release-ops/release_pr.py", "--repository", "nwverse/persona", "--channel", "beta",
                  "schedule-version", "--bridge", "auto", "--stable-tag", "v0.9.1", "--commit", "c" * 40, "--previous-commit",
                  "d" * 40, "--subjects", "release-subjects.txt", "--reserved"]
        for name, refs, expected in (("multiple", "0.9.1-beta.9\n0.9.1-beta.10\n", ["0.9.1-beta.9", "0.9.1-beta.10"]),
                                     ("unterminated", "0.9.1-beta.9\n0.9.1-beta.10", ["0.9.1-beta.9", "0.9.1-beta.10"]),
                                     ("empty", "", [])):
            with self.subTest(case=name), tempfile.TemporaryDirectory() as directory:
                fixture = Path(directory)
                (fixture / "release-reserved.txt").write_text(refs)
                (fixture / "release-subjects.txt").write_text("fix: example\n")
                python = fixture / "python3"
                python.write_text("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PYTHON_ARGV_LOG\"\nprintf '0.9.1-beta.11\\n'\n")
                python.chmod(0o755)
                argv_log = fixture / "python-argv.txt"
                env = {"PATH": str(fixture) + os.pathsep + os.environ["PATH"], "PYTHON_ARGV_LOG": str(argv_log),
                       "REPOSITORY": "nwverse/persona", "CHANNEL": "beta", "stable": "v0.9.1",
                       "commit": "c" * 40, "previous": "d" * 40, "REQUESTED_BRIDGE": "auto", "RUNNER_TEMP": "."}
                result = subprocess.run([host_bash.bash(), "-c", "set -euo pipefail\n" + fragment], cwd=fixture, env=env,
                                        capture_output=True, text=True, timeout=20)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(argv_log.read_text().splitlines(), prefix + expected)
        reserved_command = next(line for line in lines if "--reserved" in line)
        self.assertNotRegex(reserved_command, r"--reserved\s+\$\(",
                            "reserved versions must not use an unquoted command substitution (SC2046)")

    def test_schedule_uses_selected_policy_and_retries_on_the_same_beta_base(self):
        schedule = yaml.load(SCHEDULE.read_text(), Loader=yaml.BaseLoader)
        select, create = schedule["jobs"]["plan"]["steps"][1:3]
        self.assertEqual(schedule["on"]["workflow_dispatch"]["inputs"]["bridge"]["default"], "auto")
        self.assertEqual(select["env"]["REQUESTED_BRIDGE"], "${{ inputs.bridge || 'auto' }}")
        self.assertEqual(create["env"]["BRIDGE"], "${{ steps.select.outputs.bridge }}")
        script = select["run"]
        start = script.index("planner=(python3")
        self.assertLess(script.index('git switch --detach "$green_commit"'), start)
        fragment = script[start:script.index('gh api "repos/$REPOSITORY/pulls', start)]
        fragment += script[script.rindex("{\n  printf 'version="):]
        for channel, requested, floor, expected, role in (
            ("beta", "auto", 2, "0.21.0-beta.7", "required"),
            ("beta", "auto", 0, "0.20.0-beta.7", "none"),
            ("beta", "none", 2, "0.20.0-beta.7", "none"),
            ("beta", "required", 0, "0.21.0-beta.7", "required"),
            ("release", "auto", 2, "0.21.0", "required"),
            ("release", "self", 0, "0.21.0", "self"),
        ):
            with self.subTest(channel=channel, requested=requested, floor=floor), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                planner = root / "release-ops/release_pr.py"
                planner.parent.mkdir()
                planner.write_bytes((ROOT / "scripts/operations/release_pr.py").read_bytes())
                policy = root / "server/internal/upgrade/testdata/release-policy.json"
                policy.parent.mkdir(parents=True)
                track = {"read": [1, 2], "write": [1, 2], "from": 0}
                policy.write_text(json.dumps(dict(min_client_protocol=floor, min_app_build=0, hub=track,
                                                  manager=track, recommended_bridge="v0.20.0")))
                (root / "release-subjects.txt").write_text("feat: change\n")
                (root / "release-reserved.txt").write_text("0.20.0-beta.5-r1\n")
                git = root / "git"
                git.write_text("#!/bin/sh\nprintf '%s\\trefs/tags/v0.20.0-beta.4\\n' " + "a"*40 + "\n")
                git.chmod(0o755)
                out = root / "outputs"
                env = dict(os.environ, PATH=directory + os.pathsep + os.environ["PATH"], RUNNER_TEMP=directory,
                           GITHUB_OUTPUT=str(out), CHANNEL=channel, REQUESTED_BRIDGE=requested, REPOSITORY="nwverse/persona",
                           stable="v0.20.0", previous="d"*40, commit="c"*40, ci_run_id="121")
                # GitHub reports the first choice taken even though the tag listing has not caught up.
                result = subprocess.run([host_bash.bash(), "-c", "set -euo pipefail\ngh() { return 0; }\n" + fragment],
                                        cwd=root, env=env, text=True, capture_output=True, timeout=20)
                self.assertEqual(result.returncode, 0, result.stderr)
                outputs = dict(line.split("=", 1) for line in out.read_text().splitlines())
                self.assertEqual((outputs["version"], outputs["bridge"]), (expected, role))

    def test_verified_pr_merges_then_main_is_reverified_before_publication(self):
        text = PR.read_text()
        self.assertIn("merge:\n    name: Merge the verified release PR", text)
        self.assertIn("needs: [plan, verify]", text)
        self.assertIn("needs.plan.outputs.source_commit", text)
        self.assertIn("--match-head-commit \"$HEAD\"", text)
        merge = self.pr["jobs"]["merge"]
        self.assertEqual(merge["environment"], "persona-release")
        self.assertEqual(merge["if"], "needs.plan.outputs.pr != '0' && needs.plan.outputs.version != '' && github.event_name == 'pull_request'")
        self.assertEqual(merge["steps"][1]["env"]["GH_TOKEN"], "${{ secrets.RELEASE_PR_TOKEN }}")
        self.assertIn("missing RELEASE_PR_TOKEN", merge["steps"][1]["run"])
        self.assertIn('merged_by != "chyroc"', (ROOT / 'scripts/operations/release_pr.py').read_text())
        self.assertIn("github.event.workflow_run.conclusion == 'success'", PUBLISH.read_text())
        self.assertIn("github.event.workflow_run.head_branch == 'main'", PUBLISH.read_text())
        self.assertIn("authorize --pr-json", PUBLISH.read_text())
        self.assertIn("Create the immutable tag only after the merged source passed every platform check", PUBLISH.read_text())
        tag = next(step for step in self.publish["jobs"]["authorize"]["steps"]
                   if step.get("name") == "Create the immutable tag only after the merged source passed every platform check")
        self.assertEqual(tag["env"]["GH_TOKEN"], "${{ secrets.RELEASE_PR_TOKEN }}")
        self.assertIn("missing RELEASE_PR_TOKEN", tag["run"])
        self.assertIn('mkdir -p release', merge["steps"][1]["run"])
        self.assertIn('release_merge_gate.py "$PR_NUMBER" "$HEAD" "$title" "$MERGE_COMMIT" "$GITHUB_RUN_ID"',
                      merge["steps"][1]["run"])

    def test_verified_upload_precedes_success_and_cross_run_downloads_have_a_checked_source(self):
        steps = self.pr["jobs"]["verify"]["steps"]
        upload = next(step for step in steps if step.get("id") == "upload")
        self.assertIn("outputs.merge_commit", upload["with"]["name"])
        success = next(step for step in steps if "--conclusion success" in step.get("run", ""))
        self.assertLess(steps.index(upload), steps.index(success))
        self.assertEqual(success["if"], "success()")
        self.assertIn("steps.upload.outputs.artifact-id", success["env"]["ARTIFACT_ID"])
        self.assertNotIn("actions", self.publish["jobs"]["source"]["permissions"])
        for job in ("authorize", "darwin-sign", "cli-web"):
            item = self.publish["jobs"][job]
            self.assertEqual(item["permissions"]["actions"], "read")
            downloads = [step["with"] for step in item["steps"] if step.get("uses") == "actions/download-artifact@v4"]
            verified = [d for d in downloads if d["name"].startswith("release-pr-verified-")]
            self.assertEqual(len(verified), 1)
            self.assertIn("outputs.merge_commit", verified[0]["name"])
            self.assertIn("outputs.run_id", verified[0]["run-id"])
            self.assertEqual(verified[0]["github-token"], "${{ github.token }}")
            for d in downloads:
                if d["name"].startswith("release-pr-signed-"):
                    self.assertNotIn("run-id", d)

    def test_review_regressions_checkout_sources_and_upload_order(self):
        pr = PR.read_text()
        publish = PUBLISH.read_text()
        self.assertIn('ref: ${{ needs.plan.outputs.commit }}\n          fetch-depth: 0', pr)
        self.assertIn('ref: ${{ github.sha }}', publish)
        self.assertLess(publish.index('actions/checkout@v4'), publish.index('authorize --pr-json'))
        self.assertLess(pr.index('actions/checkout@v4', pr.index('name: All available release-PR checks passed')), pr.index('verify-artifacts --plan', pr.index('name: All available release-PR checks passed')))
        self.assertIn('GITHUB_WORKSPACE', pr)
        self.assertIn('ci_release_config.py public', pr)
        self.assertIn('releases/latest/download', (ROOT / 'scripts/operations/ci_release_config.py').read_text())
        self.assertNotIn('targetCommitish', publish)
        self.assertLess(publish.index('for name in VERSION SHA256SUMS android.json latest.json'), publish.index('Independently download every uploaded artifact'))
        self.assertLess(publish.index('latest.json|SHA256SUMS|VERSION|android.json|appcast.xml|appcast-beta.xml'), publish.index('for name in appcast.xml appcast-beta.xml'))
        self.assertLess(publish.index('for name in appcast.xml appcast-beta.xml'), publish.index('Independently download every uploaded artifact'))
        self.assertLess(publish.index('Wait for the tag-triggered container and Release workflow'), publish.index('Upload verified downloads'))
        self.assertIn('github.event.workflow_run.actor.login', publish)
        self.assertIn('PERSONA_APPLE_DISTRIBUTION_P12_BASE64', pr)
        self.assertIn('PERSONA_APPLE_PROFILE_6_BASE64', pr)

    def test_old_darwin_job_cannot_overwrite_release_pr_artifacts(self):
        text = (ROOT / '.github/workflows/release.yml').read_text()
        self.assertIn('release_body(read_body', text)
        self.assertIn("steps.owner.outputs.release_pr == 'false'", text)
        self.assertIn('release-publish owns its exact artifacts', text)
        self.assertIn('for name in VERSION SHA256SUMS android.json latest.json', PUBLISH.read_text())

    def test_darwin_sign_gate_checks_only_secret_presence_and_skips_gracefully(self):
        required_secrets = (
            "MAC_CSC_LINK",
            "MAC_CSC_KEY_PASSWORD",
            "APPLE_API_KEY",
            "APPLE_API_KEY_ID",
            "APPLE_API_ISSUER",
        )
        gate_job = self.publish["jobs"]["darwin-sign-gate"]
        self.assertEqual(gate_job["needs"], ["source", "authorize"])
        self.assertEqual(gate_job["runs-on"], "persona-linux-fast")
        self.assertEqual(gate_job["timeout-minutes"], "5")
        self.assertEqual(gate_job["environment"], "persona-desktop-release")
        self.assertEqual(gate_job["outputs"], {"enabled": "${{ steps.gate.outputs.enabled }}"})
        self.assertEqual(len(gate_job["steps"]), 1)

        gate_step = gate_job["steps"][0]
        self.assertEqual(gate_step["id"], "gate")
        self.assertEqual(
            gate_step["env"],
            {f"HAS_{name}": f"${{{{ secrets.{name} != '' }}}}" for name in required_secrets},
        )
        gate_yaml = PUBLISH.read_text().split("\n  darwin-sign-gate:\n", 1)[1].split("\n  darwin-sign:\n", 1)[0]
        for line in gate_yaml.splitlines():
            if "secrets." in line:
                self.assertRegex(line, r"^\s+HAS_[A-Z_]+: \$\{\{ secrets\.[A-Z_]+ != '' \}\}$")

        def run_gate(present_flags):
            with tempfile.TemporaryDirectory() as directory:
                output = Path(directory, "github-output")
                summary = Path(directory, "github-summary")
                env = {
                    "PATH": os.environ["PATH"],
                    "GITHUB_OUTPUT": str(output),
                    "GITHUB_STEP_SUMMARY": str(summary),
                    **present_flags,
                }
                result = subprocess.run(
                    [host_bash.bash(), "-c", gate_step["run"]],
                    cwd=ROOT,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=10,
                )
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
                return outputs, result.stdout, summary.read_text()

        outputs, stdout, summary = run_gate({f"HAS_{name}": "true" for name in required_secrets})
        enabled_msg = "Darwin CLI signing enabled: persona-desktop-release credentials configured."
        self.assertEqual(outputs, {"enabled": "true"})
        self.assertIn(f"::notice title=Darwin CLI signing::{enabled_msg}", stdout)
        self.assertIn(enabled_msg, summary)

        for label, flags in (
            ("all-false", {f"HAS_{name}": "false" for name in required_secrets}),
            ("all-unset", {}),
        ):
            with self.subTest(case=label):
                outputs, stdout, summary = run_gate(flags)
                skipped_all = (
                    "Darwin CLI signing skipped: Environment secrets not configured: "
                    + " ".join(required_secrets)
                    + "."
                )
                self.assertEqual(outputs, {"enabled": "false"})
                self.assertIn(f"::notice title=Darwin CLI signing::{skipped_all}", stdout)
                self.assertIn(skipped_all, summary)

        for absent in required_secrets:
            with self.subTest(absent=absent):
                flags = {
                    f"HAS_{name}": ("false" if name == absent else "true")
                    for name in required_secrets
                }
                outputs, stdout, summary = run_gate(flags)
                skipped_one = f"Darwin CLI signing skipped: Environment secrets not configured: {absent}."
                self.assertEqual(outputs, {"enabled": "false"})
                self.assertIn(f"::notice title=Darwin CLI signing::{skipped_one}", stdout)
                self.assertIn(skipped_one, summary)

    def test_formal_release_pr_signs_darwin_clis_in_protected_darwin_sign_job(self):
        pr_cli_web = self.pr["jobs"]["cli-web"]
        self.assertNotIn("environment", pr_cli_web)
        self.assertNotIn("secrets.", str(pr_cli_web))

        darwin_sign = self.publish["jobs"]["darwin-sign"]
        self.assertEqual(darwin_sign["needs"], ["source", "authorize", "darwin-sign-gate"])
        self.assertEqual(darwin_sign["if"], "needs.darwin-sign-gate.outputs.enabled == 'true'")
        self.assertEqual(darwin_sign["environment"], "persona-desktop-release")
        self.assertEqual(darwin_sign["runs-on"], "macos-latest")

        steps = darwin_sign["steps"]
        install = next(step for step in steps if "security import" in step.get("run", ""))
        sign = next(step for step in steps if "sign_darwin_cli.py" in step.get("run", ""))
        rebind = next(step for step in steps if "rebind-signed-darwin" in step.get("run", ""))
        cleanup = next(step for step in steps if step.get("name") == "Clean up temporary signing keychain")
        upload = next(step for step in steps if step.get("uses") == "actions/upload-artifact@v4")

        self.assertEqual(install["env"]["MAC_CSC_LINK"], "${{ secrets.MAC_CSC_LINK }}")
        self.assertEqual(install["env"]["MAC_CSC_KEY_PASSWORD"], "${{ secrets.MAC_CSC_KEY_PASSWORD }}")
        for step in steps:
            if step is not install:
                self.assertNotIn("secrets.MAC_CSC_", str(step))
        self.assertEqual(sign["env"]["APPLE_API_KEY"], "${{ secrets.APPLE_API_KEY }}")
        self.assertEqual(sign["env"]["APPLE_API_KEY_ID"], "${{ secrets.APPLE_API_KEY_ID }}")
        self.assertEqual(sign["env"]["APPLE_API_ISSUER"], "${{ secrets.APPLE_API_ISSUER }}")
        self.assertIn("--notarize", sign["run"])
        self.assertEqual(cleanup["if"], "always()")
        self.assertIn("release manifest", rebind["run"])
        self.assertIn("release verify", rebind["run"])
        self.assertIn("rebind-signed-darwin", rebind["run"])
        self.assertTrue(upload["with"]["name"].startswith("release-pr-signed-"))
        self.assertLess(steps.index(install), steps.index(sign))
        self.assertLess(steps.index(sign), steps.index(rebind))
        self.assertLess(steps.index(rebind), steps.index(upload))

        cli_web = self.publish["jobs"]["cli-web"]
        self.assertEqual(cli_web["needs"], ["source", "authorize", "darwin-sign-gate", "darwin-sign"])
        self.assertIn("!cancelled()", cli_web["if"])
        self.assertNotIn("always()", cli_web["if"])
        self.assertIn("needs.authorize.result == 'success'", cli_web["if"])
        self.assertIn("needs.darwin-sign-gate.result == 'success'", cli_web["if"])
        self.assertIn(
            "(needs.darwin-sign.result == 'success' || (needs.darwin-sign.result == 'skipped' && needs.darwin-sign-gate.outputs.enabled == 'false'))",
            cli_web["if"],
        )
        downloads = [step for step in cli_web["steps"] if step.get("uses") == "actions/download-artifact@v4"]
        self.assertEqual(len(downloads), 2)
        self.assertEqual(downloads[0]["if"], "needs.darwin-sign-gate.outputs.enabled == 'true'")
        self.assertTrue(downloads[0]["with"]["name"].startswith("release-pr-signed-"))
        self.assertEqual(downloads[0]["with"]["path"], "release")
        self.assertEqual(downloads[1]["if"], "needs.darwin-sign-gate.outputs.enabled != 'true'")
        self.assertTrue(downloads[1]["with"]["name"].startswith("release-pr-verified-"))
        self.assertEqual(downloads[1]["with"]["path"], "release")

        verify_step = next(step for step in cli_web["steps"] if "verify-artifacts" in step.get("run", ""))
        self.assertEqual(verify_step["env"]["DARWIN_SIGN_ENABLED"], "${{ needs.darwin-sign-gate.outputs.enabled }}")
        self.assertIn(
            "if os.environ.get('DARWIN_SIGN_ENABLED') == 'true':\n    assert plan.get('darwin_cli_signed') is True",
            verify_step["run"],
        )
        self.assertIn("hashlib.sha256((Path('release/downloads')/name).read_bytes()).hexdigest()==by_name[name]", verify_step["run"])

    def test_stable_latest_promotion_follows_independent_artifact_verification(self):
        text = PUBLISH.read_text()
        self.assertLess(text.index('Independently download every uploaded artifact'), text.index('stable_release.py'))
        self.assertLess(text.index('stable_release.py'), text.index('beta_channel_release.py'))
        stable = next(step for step in self.publish['jobs']['cli-web']['steps']
                      if step.get('name') == 'Advance only the verified stable Latest pointer')
        self.assertEqual(stable['if'], "needs.authorize.outputs.channel == 'release'")
        self.assertIn('--manifest release/downloads/latest.json', stable['run'])

    def test_beta_pointer_publication_keeps_ancestry_history_and_origin_main(self):
        steps = self.publish["jobs"]["cli-web"]["steps"]
        checkout = next(step for step in steps if step.get("uses") == "actions/checkout@v4")
        self.assertEqual(checkout["with"].get("fetch-depth"), "0")
        self.assertEqual(checkout["with"].get("filter"), "blob:none")
        beta = next(step for step in steps
                    if step.get("name") == "Advance only the authenticated beta pointer")
        self.assertEqual(beta["if"], "needs.authorize.outputs.channel == 'beta'")
        self.assertIn("git fetch --no-tags origin main", beta["run"])
        self.assertLess(beta["run"].index("git fetch --no-tags origin main"),
                        beta["run"].index("beta_channel_release.py"))

    def test_schedule_pins_newest_full_green_ci_commit_and_keeps_merge_vs_target_distinct(self):
        schedule_text = SCHEDULE.read_text()
        schedule = yaml.load(schedule_text, Loader=yaml.BaseLoader)
        self.assertEqual(schedule["permissions"]["actions"], "read")
        select = next(step for step in schedule["jobs"]["plan"]["steps"]
                      if step.get("id") == "select")
        self.assertEqual(select["env"]["ACTIONS_TOKEN"], "${{ secrets.GITHUB_TOKEN }}")
        self.assertIn("scripts/operations/select_green_commit.py", select["run"])
        self.assertIn('GH_TOKEN="$ACTIONS_TOKEN" python3 scripts/operations/select_green_commit.py', select["run"])
        self.assertIn('git switch --detach "$green_commit"', select["run"])
        self.assertLess(select["run"].index("select_green_commit.py"), select["run"].index('git switch --detach "$green_commit"'))
        self.assertLess(select["run"].index('git switch --detach "$green_commit"'), select["run"].index('\ncommit="$(git rev-parse HEAD)"'))
        self.assertIn("No newer full green CI commit found on main", select["run"])
        self.assertIn("'ci_run_id':int(os.environ['CI_RUN_ID'])", schedule_text)

        pr_text = PR.read_text()
        self.assertEqual(self.pr["jobs"]["plan"]["outputs"]["merge_commit"], "${{ steps.plan.outputs.merge_commit }}")
        self.assertIn("resolve-target --dir .github/release-prs", pr_text)
        merge_check = next(step for step in self.pr["jobs"]["plan"]["steps"]
                           if step.get("id") == "merge-check")
        self.assertEqual(merge_check["env"]["COMMIT"], "${{ steps.plan.outputs.merge_commit }}")
        self.assertIn('--merge-commit "$MERGE_COMMIT"', pr_text)
        self.assertIn("--merge-commit '${{ needs.plan.outputs.merge_commit }}'", pr_text)

        publish_text = PUBLISH.read_text()
        self.assertEqual(self.publish["jobs"]["authorize"]["outputs"]["merge_commit"], "${{ steps.source.outputs.merge_commit }}")
        self.assertIn("authorize --pr-json", publish_text)
        self.assertNotIn('os.environ["TITLE"]', publish_text)
        self.assertIn('git merge-base --is-ancestor "$MERGE_COMMIT" FETCH_HEAD', publish_text)
        self.assertIn('git merge-base --is-ancestor "$COMMIT" "$MERGE_COMMIT"', publish_text)
        self.assertIn('verify-artifacts --plan release/plan.json --commit "$COMMIT" --merge-commit "$MERGE_COMMIT"', publish_text)

    def test_ios_testflight_release_workflows_use_xcode_27_for_duo_sdk(self):
        self.assertEqual(self.pr["jobs"]["cli-web"]["runs-on"], "macos-latest")
        cases = (
            (
                "release-pr.yml",
                self.pr["jobs"]["apple"],
                "Archive and export the formal iPhone/Watch IPA",
                "Persist the exported signed IPA before ASC upload",
                "Upload the formal iPhone/Watch IPA to TestFlight",
            ),
            (
                "ios-release.yml",
                self.ios_release["jobs"]["ios-testflight-release"],
                "Archive and export the formal iPhone/Watch IPA",
                "Persist the exported signed IPA before ASC upload",
                "Upload the signed iPhone/Watch IPA to TestFlight",
            ),
        )
        for workflow_name, job, archive_step_name, persist_step_name, upload_step_name in cases:
            with self.subTest(workflow=workflow_name):
                self.assertEqual(job["runs-on"], "xcode-27")
                steps = job["steps"]
                select_step = next(
                    step for step in steps if step.get("name") == "Select and verify Xcode 27 for native iPhone Duo SDK"
                )
                archive_step = next(step for step in steps if step.get("name") == archive_step_name)
                persist_step = next(step for step in steps if step.get("name") == persist_step_name)
                upload_step = next(step for step in steps if step.get("name") == upload_step_name)
                self.assertLess(steps.index(select_step), steps.index(archive_step))
                self.assertLess(steps.index(archive_step), steps.index(persist_step))
                self.assertLess(steps.index(persist_step), steps.index(upload_step))
                script = select_step["run"]
                self.assertIn("/Applications/Xcode_27.2.app/Contents/Developer", script)
                self.assertIn("/Applications/Xcode.app/Contents/Developer", script)
                self.assertIn('sudo xcode-select --switch "$DEVELOPER_DIR"', script)
                self.assertIn('printf \'DEVELOPER_DIR=%s\\n\' "$DEVELOPER_DIR" >> "$GITHUB_ENV"', script)

                for fake_version, should_pass in (
                    ("Xcode 27.2\nBuild version 27B52", True),
                    ("Xcode 26.3\nBuild version 26C123", False),
                ):
                    with self.subTest(workflow=workflow_name, version=fake_version.splitlines()[0]), tempfile.TemporaryDirectory() as directory:
                        root = Path(directory)
                        bin_dir = root / "bin"
                        bin_dir.mkdir()
                        sudo_log = root / "sudo.log"
                        github_env = root / "github.env"
                        (bin_dir / "sudo").write_text(
                            "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$SUDO_LOG\"\n"
                        )
                        (bin_dir / "sudo").chmod(0o755)
                        (bin_dir / "xcodebuild").write_text(
                            "#!/bin/sh\nprintf '%s\\n' \"$FAKE_XCODE_VERSION\"\n"
                        )
                        (bin_dir / "xcodebuild").chmod(0o755)
                        env = {
                            "PATH": str(bin_dir) + os.pathsep + os.environ["PATH"],
                            "SUDO_LOG": str(sudo_log),
                            "GITHUB_ENV": str(github_env),
                            "FAKE_XCODE_VERSION": fake_version,
                        }
                        result = subprocess.run(
                            [host_bash.bash(), "-c", script],
                            cwd=root,
                            env=env,
                            capture_output=True,
                            text=True,
                            timeout=10,
                        )
                        if should_pass:
                            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                            self.assertIn("xcode-select --switch ", sudo_log.read_text())
                            self.assertRegex(github_env.read_text(), r"^DEVELOPER_DIR=/Applications/Xcode(_27\.2)?\.app/Contents/Developer$")
                        else:
                            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
                            self.assertIn("Expected Xcode 27.x", result.stderr)

        # Verify ci_release_config.prepare_apple + persona_config.env preserves the selected DEVELOPER_DIR.
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            probe = subprocess.run(
                [
                    "python3",
                    "-c",
                    (
                        "import json, os, sys; from pathlib import Path; "
                        "sys.path.insert(0, 'scripts'); sys.path.insert(0, 'scripts/operations'); "
                        "import ci_release_config, persona_config; "
                        "cfg_path = ci_release_config.prepare_apple(Path(sys.argv[1]), {"
                        "'GITHUB_REPOSITORY': 'nwverse/persona', 'PERSONA_APPLE_API_KEY': 'k', "
                        "'PERSONA_APPLE_API_KEY_ID': 'kid', 'PERSONA_APPLE_API_ISSUER': 'iss', "
                        "'PERSONA_APPLE_APP_ID': '1', 'PERSONA_APPLE_TEAM_ID': 'T', "
                        "'PERSONA_APP_BUNDLE_ID': 'org.example.app', "
                        "'PERSONA_TESTFLIGHT_FEEDBACK_EMAIL': 'me@example.com', "
                        "'PERSONA_TESTFLIGHT_EXTERNAL_JSON': '{}', "
                        "'PERSONA_PUSH_RELAY': 'https://relay.example.com/relay'}); "
                        "cfg = json.loads(cfg_path.read_text()); "
                        "assert cfg['xcode'] == ''; "
                        "os.environ['DEVELOPER_DIR'] = '/Applications/Xcode_27.2.app/Contents/Developer'; "
                        "out = persona_config.env(cfg); "
                        "assert 'DEVELOPER_DIR' not in out"
                    ),
                    str(root),
                ],
                cwd=ROOT,
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertEqual(probe.returncode, 0, probe.stdout + probe.stderr)

    def test_post_merge_steps_use_real_receipt_and_exact_download_bytes(self):
        """Run the actual shell and Python with GitHub responses recorded by endpoint."""
        steps = self.publish["jobs"]["authorize"]["steps"]
        authorize = next(s for s in steps if s.get("id") == "source")["run"]
        verify = next(s for s in steps if s.get("name", "").startswith("Verify plan identity"))["run"]
        report = next(s for s in self.pr["jobs"]["verify"]["steps"]
                      if "--conclusion success" in s.get("run", ""))["run"]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "scripts").symlink_to(ROOT / "scripts", target_is_directory=True)
            gh = root / "gh"
            gh.write_text("""#!/usr/bin/env python3
import json,sys
from pathlib import Path
if '--input' in sys.argv:
    Path('check.json').write_text(sys.stdin.read())
else:
    endpoint='pr' if sys.argv[1]=='pr' else sys.argv[2]
    print(json.dumps(json.loads(Path('api.json').read_text())[endpoint]))
""")
            gh.chmod(0o755)
            head, merge, target = (c * 40 for c in "abc")
            repo = "example/project"
            output = root / "output"
            digest = "sha256:" + hashlib.sha256(b"verified artifact archive").hexdigest()
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"], GH_TOKEN="fixture",
                       GITHUB_ACTOR="chyroc", GITHUB_RUN_ID="91", REPOSITORY=repo, PR_NUMBER="17",
                       GITHUB_OUTPUT=str(output), CHECK_RUN_ID="19", ARTIFACT_ID="73", DIGEST=digest)
            env.pop("TITLE", None)
            def execute(script, **values):
                return subprocess.run([host_bash.bash(), "-euo", "pipefail", "-c", script], cwd=root, text=True,
                                      capture_output=True, env=dict(env, **values), timeout=15)

            directory = root / "release"
            (directory / "downloads").mkdir(parents=True)
            manifest = directory / "downloads/latest.json"
            manifest.write_bytes(b"verified bytes")
            descriptor = dict(version="1.0.0", commit=target, channel="release", bridge="self")
            stores = dict(iphone_watch=dict(build="202612150810", processing="VALID", groups=["Internal", "Friends"],
                                            external="IN_BETA_TESTING"))
            (directory / "store-verified.json").write_text(json.dumps(stores))
            (directory / "previous-policy.json").write_bytes(b"prior")
            plan = dict(descriptor, schema=1, pr=17, repository=repo, tag="v1.0.0", build=202612150810, stores=stores,
                        source_commit=head, merge_commit=merge, policy_sha256=hashlib.sha256(b"candidate").hexdigest(),
                        previous_stable=dict(policy="previous-policy.json", sha256=hashlib.sha256(b"prior").hexdigest()),
                        artifacts=[dict(name="latest.json", path="release/downloads/latest.json",
                                        sha256=hashlib.sha256(manifest.read_bytes()).hexdigest())])
            plan_file = directory / "plan.json"
            plan_file.write_text(json.dumps(plan, indent=2) + "\n")
            report = report.replace("${{ github.repository }}", repo)
            for invalid in ("", "sha256:" + digest, digest.replace("sha256:", "sha512:"),
                            digest.replace("sha256:", "SHA256:"), "sha256:" + "F" * 64,
                            digest[:-1], digest + "0", digest + "\n"):
                with self.subTest(digest=invalid):
                    self.assertNotEqual(execute(report, DIGEST=invalid).returncode, 0)
                    self.assertFalse((root / "check.json").exists())
            self.assertNotEqual(execute(report, ARTIFACT_ID="").returncode, 0)
            self.assertFalse((root / "check.json").exists())
            result = execute(report)
            self.assertEqual(result.returncode, 0, result.stderr)
            check = json.loads((root / "check.json").read_text())
            self.assertEqual(json.loads(check["output"]["summary"])["digest"], digest)
            check.update(name="All available release-PR checks passed", head_sha=merge, app={"slug": "github-actions"},
                         external_id=f"release-pr/17/{merge}")
            actor = dict(login="chyroc")
            run = dict(id=91, event="push", head_sha=merge, head_branch="main", repository=dict(full_name=repo),
                       head_repository=dict(full_name=repo), status="completed", conclusion="success",
                       path=".github/workflows/release-pr.yml", actor=actor, triggering_actor=actor)
            artifact = dict(id=73, name=f"release-pr-verified-17-{merge}", expired=False,
                            workflow_run=dict(id=91), digest=digest)
            api = {
                "pr": dict(number=17, headRefOid=head, mergeCommit=dict(oid=merge), author=actor, mergedBy=actor,
                           baseRefName="main", state="MERGED", isDraft=False, headRepository=dict(nameWithOwner=repo),
                           title="release: v1.0.0"),
                f"repos/{repo}/commits/{merge}/check-runs?per_page=100": dict(check_runs=[check]),
                f"repos/{repo}/actions/artifacts?name={artifact['name']}&per_page=100": dict(artifacts=[artifact]),
                f"repos/{repo}/actions/runs/91": run,
                f"repos/{repo}/contents/.github/release-prs/1.0.0.json?ref={merge}":
                    dict(content=base64.b64encode(json.dumps(descriptor).encode()).decode()),
                f"repos/{repo}/contents/server/internal/upgrade/testdata/release-policy.json?ref={target}":
                    dict(content=base64.b64encode(b"candidate").decode()),
            }
            (root / "api.json").write_text(json.dumps(api))
            self.assertNotEqual(execute(authorize, RUN_ID="92").returncode, 0)
            for source in ("0", "91"):
                output.write_text("")
                result = execute(authorize, RUN_ID=source)
                self.assertEqual(result.returncode, 0, result.stderr)
                data = dict(line.split("=", 1) for line in output.read_text().splitlines())
                self.assertEqual((data["run_id"], data["merge_commit"], data["commit"]), ("91", merge, target))
                values = dict(PLAN_SHA=data["plan_sha256"], COMMIT=target, MERGE_COMMIT=merge, CHANNEL="release")
                result = execute(verify, **values)
                self.assertEqual(result.returncode, 0, result.stderr)
            for path in (plan_file, manifest, directory / "previous-policy.json"):
                original = path.read_bytes()
                path.write_bytes(original + b" ")
                self.assertNotEqual(execute(verify, **values).returncode, 0, path.name)
                path.write_bytes(original)

    def test_only_verified_stable_publication_can_advance_docker_latest(self):
        self.assertIn("'stable'", self.publish["concurrency"]["group"])
        steps = self.publish["jobs"]["cli-web"]["steps"]
        promotion = next(s for s in steps if 'imagetools create' in s.get("run", ""))
        self.assertEqual(promotion["if"], "needs.authorize.outputs.channel == 'release'")
        self.assertLess(promotion["run"].index("stable_release.py"), promotion["run"].index("imagetools create"))
        self.assertLess(next(i for i, s in enumerate(steps) if "finalize-body" in s.get("run", "")),
                        steps.index(promotion))

    def test_publish_requires_a_plan_for_releases_but_accepts_site_builds(self):
        source = (ROOT / "scripts/release/publish.sh").read_text()
        script = source[source.index("# The build number orders releases"):source.index('COMMIT="$(git rev-parse HEAD)"')]
        script = 'git() { echo v1.2.3; }\n' + script + '\necho "$VERSION"'

        def run(**env):
            return subprocess.run([host_bash.bash(), "-eu", "-c", script], text=True, capture_output=True,
                                  env=dict(PERSONA_RELEASE_BUILD="202612151001", **env))

        for env in (dict(VERSION="v1.2.3"), dict(VERSION="v1.2.3-beta.2"),
                    dict(VERSION="v1.2.3-beta.2", NO_DEPLOY="1"),
                    dict(VERSION="1.2.3"), dict(VERSION="1.2.3-beta.2"),
                    # The independent cli-web dispatch passes a bare semver with NO_DEPLOY=1: it must still
                    # supply the verified plan rather than riding the old deploy exemption (#32401).
                    dict(VERSION="1.2.3", NO_DEPLOY="1"),
                    dict(VERSION="1.2.3-beta.2", NO_DEPLOY="1"),
                    dict(PERSONA_RELEASE_TAG="v1.2.3", NO_DEPLOY="1"),
                    dict(PERSONA_RELEASE_VERSION="1.2.3", NO_DEPLOY="1")):
            with self.subTest(env=env):
                result = run(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("PERSONA_RELEASE_PLAN", result.stderr)
                self.assertEqual(run(**env, PERSONA_RELEASE_PLAN="plan.json").returncode, 0)

        for env, version in (({}, "v1.2.3-202612151001"),
                             (dict(VERSION="v1.2.3-4-gabcdef0-123"), "v1.2.3-4-gabcdef0-123"),
                             # Build-suffixed local/site versions stay plan-free even with NO_DEPLOY=1.
                             (dict(VERSION="v1.2.3-202612151001", NO_DEPLOY="1"), "v1.2.3-202612151001"),
                             (dict(VERSION="v1.2.3-4-gabcdef0-123", NO_DEPLOY="1"), "v1.2.3-4-gabcdef0-123")):
            with self.subTest(env=env):
                result = run(**env)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout.strip(), version)

    def test_cli_web_release_dispatches_a_plan_and_passes_it_to_publish(self):
        workflow = yaml.load(CLI_WEB_RELEASE.read_text(), Loader=yaml.BaseLoader)
        inputs = workflow["on"]["workflow_dispatch"]["inputs"]
        # The existing source_ref/version inputs stay compatible; bridge is an optional constrained choice.
        self.assertEqual(inputs["source_ref"]["required"], "true")
        self.assertEqual(inputs["version"]["required"], "true")
        bridge = inputs["bridge"]
        self.assertEqual(bridge["type"], "choice")
        self.assertEqual(bridge["options"], ["auto", "none", "self", "required"])
        self.assertEqual(bridge["default"], "auto")
        steps = workflow["jobs"]["cli-web-build"]["steps"]
        build = next(i for i, step in enumerate(steps)
                     if step.get("name") == "Resolve the 12-digit UTC build number")
        plan_step = steps[build + 1]
        self.assertIn("dispatch-plan", plan_step["run"])
        self.assertIn("--version \"${{ inputs.version }}\"", plan_step["run"])
        self.assertIn("--commit \"$(git rev-parse HEAD)\"", plan_step["run"])
        self.assertIn("--build \"${{ steps.build.outputs.build }}\"", plan_step["run"])
        self.assertIn("--root \"$GITHUB_WORKSPACE\"", plan_step["run"])
        self.assertIn("--bridge \"${{ inputs.bridge }}\"", plan_step["run"])
        self.assertIn("--out \"$RUNNER_TEMP/plan.json\"", plan_step["run"])
        self.assertEqual(plan_step["env"]["GH_TOKEN"], "${{ secrets.GITHUB_TOKEN }}")
        publish = next(step for step in steps if step.get("run") == "scripts/release/publish.sh")
        self.assertEqual(publish["env"]["VERSION"], "${{ inputs.version }}")
        self.assertEqual(publish["env"]["NO_DEPLOY"], "1")
        self.assertEqual(publish["env"]["PERSONA_RELEASE_PLAN"], "${{ runner.temp }}/plan.json")
        # The old exemption wording is gone.
        text = (ROOT / ".github/workflows/cli-web-release.yml").read_text()
        self.assertNotIn("passes no --plan", text)

    def test_full_core_darwin_and_served_retry_pass_one_plan_and_raw_changelog(self):
        """Execute the manifest commands with a recording personad on the runner's PATH."""
        publish = (ROOT / "scripts/release/publish.sh").read_text()
        core = (ROOT / "scripts/release/core_edition.sh").read_text()
        tag = yaml.load((ROOT / ".github/workflows/release.yml").read_text(), Loader=yaml.BaseLoader)
        for name, source, count in (
            ("full", publish, 3), ("core", core, 2),
            ("darwin", next(step["run"] for step in self.publish["jobs"]["darwin-sign"]["steps"]
                            if "release manifest" in step.get("run", "")), 2),
            ("tag", next(step["run"] for step in tag["jobs"]["darwin-cli-sign"]["steps"]
                         if "release manifest" in step.get("run", "")), 2),
        ):
            with self.subTest(name=name), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                plan = root / "release/plan.json"
                plan.parent.mkdir()
                plan.write_text(json.dumps({"bridge": "self", "changelog": "Updates\n\nSecond paragraph"}))
                host = root / "personad"
                host.write_text("#!/usr/bin/env python3\nimport sys,json\nprint(json.dumps(sys.argv[1:]))\n")
                host.chmod(0o755)
                env = dict(os.environ, PERSONA_RELEASE_PLAN=str(plan), RUNNER_TEMP=str(plan.parent), host=str(host),
                           host_bin=str(host), OUT=tmp, out=tmp, VERSION="1.0.0", version="1.0.0",
                           BUILD="202612151001", build="202612151001", COMMIT="c"*40, commit="c"*40,
                           CHANNEL="release", RELEASE_CHANNEL="release", channel="release")
                lines = [line for line in source.splitlines()
                         if line.strip().startswith(('notes="$(', '"$host" release ', '"$host_bin" release '))
                         and "check-next" not in line]
                result = subprocess.run([host_bash.bash(), "-eu", "-c", "\n".join(lines)], cwd=root, env=env,
                                        text=True, capture_output=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                commands = [json.loads(line) for line in result.stdout.splitlines()]
                self.assertEqual(len(commands), count)
                for args in commands:
                    self.assertEqual((root / args[args.index("--plan")+1]).resolve(), plan)
                    if args[1] == "manifest":
                        self.assertEqual(args[args.index("--notes")+1], "Updates\n\nSecond paragraph")
                    else:
                        self.assertEqual(args[1], "verify")

    def test_ios_evidence_captures_upload_table_and_authoritative_checkout(self):
        # The closure must not depend on re-downloading a full job log after
        # the run: the upload output is teed into the evidence artifact and
        # merged into ios-testflight.json (#34601).
        steps = self.ios_release["jobs"]["ios-testflight-release"]["steps"]
        upload = next(s for s in steps if s.get("name") == "Upload the signed iPhone/Watch IPA to TestFlight")
        self.assertIn("tee release-evidence/asc-upload.log", upload["run"])
        self.assertIn("pipefail", upload["run"])
        record = next(s for s in steps if s.get("name") == "Record the store verification evidence")
        run = record["run"]
        self.assertIn("ios_upload_evidence", run)
        self.assertIn("merge_into_evidence", run)
        # The checkout is inputs.source_ref, which may predate the new helper;
        # enrichment must degrade to the raw log instead of failing an
        # already-uploaded build's evidence step (ma-review P2 on #34606).
        self.assertIn("except ImportError", run)
        self.assertIn("asc-upload.log", run)
        # GITHUB_SHA is the dispatch-ref head and can be newer than the pinned
        # source_ref; record the actual checkout HEAD as authoritative.
        self.assertIn("git', 'rev-parse', 'HEAD'", run)
        self.assertIn("checkout_sha", run)
        artifact = next(s for s in steps if s.get("uses") == "actions/upload-artifact@v4"
                        and "ios-testflight-evidence" in str(s.get("with", {}).get("name", "")))
        paths = artifact["with"]["path"]
        self.assertIn("release-evidence/asc-upload.log", paths)

    def test_android_release_workflows_resolve_rustup_from_cargo_home_and_path(self):
        targets = (
            ("android-release.yml", self.android_release["jobs"]["android-signed-release"]),
            ("release-pr.yml", self.pr["jobs"]["android"]),
        )
        bash_exe = shutil.which(host_bash.bash()) or host_bash.bash()
        rustup_stub = (
            f"#!{bash_exe}\n"
            "set -euo pipefail\n"
            "printf '%s\\n' \"$*\" >> \"$MOCK_RUSTUP_LOG\"\n"
            "if [[ \"${1:-}\" == 'toolchain' && \"${2:-}\" == 'list' ]]; then\n"
            "  printf '%s' \"${MOCK_TOOLCHAINS:-}\"\n"
            "fi\n"
        )
        scenarios = (
            ("custom_cargo_home_preinstalled", True, False, "1.98.0-x86_64-unknown-linux-gnu (default)\n", False, False),
            ("custom_cargo_home_missing_toolchain", True, False, "stable-x86_64-unknown-linux-gnu (default)\n", False, True),
            ("default_home_on_path", False, True, "1.98.0-x86_64-unknown-linux-gnu (default)\n", False, False),
            ("default_home_fresh_install", False, False, "1.98.0-x86_64-unknown-linux-gnu (default)\n", True, False),
        )
        for workflow_name, job in targets:
            step = next(s for s in job["steps"]
                        if s.get("name") == "Install the reviewed Android SDK, NDK and Rust targets")
            script = step["run"]
            self.assertNotIn('"$HOME/.cargo/bin/rustup"', script, workflow_name)
            self.assertNotIn('printf \'%s\\n\' "$HOME/.cargo/bin"', script, workflow_name)
            self.assertIn('CARGO_BIN="${CARGO_HOME:-$HOME/.cargo}/bin"', script, workflow_name)

            for name, use_custom_cargo, on_path, toolchains, expect_curl, expect_install in scenarios:
                with self.subTest(workflow=workflow_name, scenario=name), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    fake_home = root / "home"
                    fake_home.mkdir()
                    android_home = root / "android-sdk"
                    ndk_dir = android_home / "ndk/29.0.14206865"
                    ndk_dir.mkdir(parents=True)
                    (ndk_dir / "source.properties").write_text("Pkg.Revision = 29.0.14206865\n")

                    stub_bin = root / "stub-bin"
                    stub_bin.mkdir()
                    (stub_bin / "bash").symlink_to(bash_exe)
                    for cmd in ("cat", "chmod", "cp", "dirname", "env", "grep", "mkdir", "sh"):
                        found = shutil.which(cmd)
                        self.assertIsNotNone(found, f"missing host command {cmd}")
                        (stub_bin / cmd).symlink_to(found)
                    sdkmanager = stub_bin / "sdkmanager"
                    sdkmanager.write_text(f"#!{bash_exe}\nexit 0\n")
                    sdkmanager.chmod(0o755)

                    cargo_home = (root / "opt-cargo") if use_custom_cargo else (fake_home / ".cargo")
                    expected_bin = cargo_home / "bin"
                    curl_log = root / "curl.log"
                    rustup_log = root / "rustup.log"
                    github_env = root / "github.env"
                    github_path = root / "github.path"
                    github_env.write_text("")
                    github_path.write_text("")

                    curl_stub = stub_bin / "curl"
                    curl_stub.write_text(
                        f"#!{bash_exe}\n"
                        "set -euo pipefail\n"
                        "printf '%s\\n' \"$*\" >> \"$MOCK_CURL_LOG\"\n"
                        "cat <<'INSTALLER'\n"
                        "set -eu\n"
                        "mkdir -p \"${CARGO_HOME:-$HOME/.cargo}/bin\"\n"
                        "cp \"$MOCK_RUSTUP_TEMPLATE\" \"${CARGO_HOME:-$HOME/.cargo}/bin/rustup\"\n"
                        "chmod +x \"${CARGO_HOME:-$HOME/.cargo}/bin/rustup\"\n"
                        "INSTALLER\n"
                    )
                    curl_stub.chmod(0o755)

                    rustup_template = root / "rustup-template"
                    rustup_template.write_text(rustup_stub)
                    rustup_template.chmod(0o755)

                    if not expect_curl:
                        expected_bin.mkdir(parents=True)
                        rustup_path = expected_bin / "rustup"
                        rustup_path.write_text(rustup_stub)
                        rustup_path.chmod(0o755)

                    path_entries = [str(stub_bin)]
                    if on_path:
                        path_entries.insert(0, str(expected_bin))

                    env = {
                        "HOME": str(fake_home),
                        "PATH": ":".join(path_entries),
                        "ANDROID_HOME": str(android_home),
                        "GITHUB_ENV": str(github_env),
                        "GITHUB_PATH": str(github_path),
                        "MOCK_CURL_LOG": str(curl_log),
                        "MOCK_RUSTUP_LOG": str(rustup_log),
                        "MOCK_RUSTUP_TEMPLATE": str(rustup_template),
                        "MOCK_TOOLCHAINS": toolchains,
                    }
                    if use_custom_cargo:
                        env["CARGO_HOME"] = str(cargo_home)

                    result = subprocess.run(
                        [bash_exe, "-e", "-c", script],
                        cwd=root,
                        env=env,
                        capture_output=True,
                        text=True,
                        timeout=20,
                    )
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertEqual(curl_log.exists(), expect_curl)
                    rustup_calls = rustup_log.read_text().splitlines()
                    if expect_install:
                        self.assertIn("toolchain install 1.98.0 --profile minimal", rustup_calls)
                    else:
                        self.assertNotIn("toolchain install 1.98.0 --profile minimal", rustup_calls)
                    self.assertIn(
                        "target add --toolchain 1.98.0 aarch64-linux-android x86_64-linux-android",
                        rustup_calls,
                    )
                    self.assertIn(str(expected_bin), github_path.read_text().splitlines())

    def test_workflows_lint(self):
        result = subprocess.run(["actionlint", str(PR), str(ANDROID_RELEASE), str(IOS_RELEASE), str(PUBLISH),
                                 str(SCHEDULE), str(CLI_WEB_RELEASE)], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
