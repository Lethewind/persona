"""Keep minimum-Xcode platform preparation ahead of destination validation."""

from pathlib import Path
import os
import json
import plistlib
import re
import shlex
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import yaml


ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/ci/apple.sh"
FLOOR_RUNTIME_BRANCH = 'if [ "$LANE" = ios18 ] || [ "$LANE" = ios-terminal ]; then'
# The regular iPad diagnostic's evidence collection in the readiness step's exit trap, as apple.sh writes it.
DIAGNOSTIC_COLLECTION = (
    '        if [ "$lane" = ios-ipad-diagnostic ]; then\n'
    '          # Bounded by GNU timeout where there is one (coreutils on Linux, gtimeout on macOS), else unbounded under\n'
    '          # the deadline of this step. A failed collection is printed with its exit code; it never changes the verdict.\n'
    '          limit=()\n'
    '          if command -v timeout >/dev/null; then\n'
    '            limit=(timeout --kill-after=5s 180s)\n'
    '          elif command -v gtimeout >/dev/null; then\n'
    '            limit=(gtimeout --kill-after=5s 180s)\n'
    '          fi\n'
    '          ${limit[@]+"${limit[@]}"} python3 "$ci_root/scripts/ci/apple_diagnostics.py" \\\n'
    '            "$output" "$diagnostics" --scope regular \\\n'
    '            || printf "%s\\n" "apple-ci: regular iPad diagnostics failed (exit $?); the readiness verdict stands" >&2\n'
    '        fi\n'
)
sys.path.insert(0, str(ROOT / "scripts/ci"))
import apple_runtime
import apple_result
import apple_diagnostics

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402


class AppleOfflineUnitSchemeTests(unittest.TestCase):
    def setUp(self):
        project = yaml.safe_load((ROOT / 'apple/project.yml').read_text())
        self.schemes = project['schemes']
        self.script = SCRIPT.read_text()

    def test_offline_scheme_excludes_ui_target_and_preserves_default_scheme(self):
        offline = self.schemes['PersonaOfflineUnitTests']
        self.assertEqual(offline['build']['targets'], {'Persona': 'all', 'PersonaTests': ['test']})
        self.assertEqual(offline['test'], {'targets': ['PersonaTests'], 'language': 'zh-Hans', 'region': 'CN'})
        self.assertNotIn('PersonaUITests', str(offline))
        self.assertEqual(offline['run'], {'config': 'Debug'})
        default = self.schemes['Persona']
        self.assertEqual(default['build']['targets'], {
            'Persona': 'all', 'PersonaTests': ['test'], 'PersonaUITests': ['test'],
        })
        self.assertEqual(default['test']['targets'], ['PersonaTests', 'PersonaUITests'])
        self.assertEqual((default['test']['language'], default['test']['region']), ('zh-Hans', 'CN'))

    def test_offline_build_and_execution_share_the_unit_only_scheme(self):
        common = self.script.split('  IOS_COMMON=(', 1)[1].split('\n', 3)[:3]
        self.assertEqual(common[0], 'xcodebuild -project "$OFFLINE_PROJECT" -configuration Debug \\')
        self.assertEqual(common[1], '    -clonedSourcePackagesDirPath "$SPM/SourcePackages" -scheme PersonaOfflineUnitTests -derivedDataPath "$OUTPUT/ios-tests" \\')
        self.assertNotIn('-scheme Persona ', ''.join(common))
        for marker in ('"${IOS_UNIT_SELECTION[@]}" build-for-testing',
                       '"${IOS_UNIT_SELECTION[@]}" \\\n    -resultBundlePath "$OUTPUT/ios-unit.xcresult" test-without-building',
                       '-only-testing:PersonaTests/TypeScaleTests -resultBundlePath "$bundle" test-without-building'):
            self.assertIn(marker, self.script)
        self.assertIn('BUILD_SECONDS=3600', self.script)
        self.assertIn('UNIT_SECONDS=1800', self.script)
        self.assertIn("result ios-unit \"$SIM\" TypeScaleTests IconVocabularyTests TokenRatchetTests StyleSpecTests", self.script)

    def test_offline_project_keeps_the_real_host_without_embedded_watch_or_share(self):
        script = self.script
        self.assertIn('OFFLINE_PROJECT="$SOURCE/apple/PersonaOfflineUnitTests.xcodeproj"', script)
        self.assertIn('ci_run \'Generate iPhone-only offline unit-test project\' 120 bash -c', script)
        self.assertIn('xcodegen dump --spec "$spec" --type json > "$output/Persona.whole.json"', script)
        self.assertIn('python3 "$3" "$output/Persona.whole.json" "$output/PersonaOfflineUnitTests.json" \\', script)
        self.assertIn('--profile "$profile" --source-root "$tests"', script)
        self.assertIn('"$OFFLINE_PROFILE" "$SOURCE/apple/PersonaTests"', script)
        self.assertIn('ci_run \'Generate offline unit-test Xcode project\' 120 xcodegen generate \\\n'
                      '    --spec "$OUTPUT/PersonaOfflineUnitTests.json" --project-root "$SOURCE/apple" \\\n'
                      '    --project "$SOURCE/apple"', script)
        self.assertLess(script.index('Generate iPhone-only offline unit-test project'),
                        script.index("ci_run 'Build iOS offline unit tests'"))
        self.assertIn('IOS_COMMON=(xcodebuild -project "$OFFLINE_PROJECT" -configuration Debug \\\n'
                      '    -clonedSourcePackagesDirPath "$SPM/SourcePackages" -scheme PersonaOfflineUnitTests', script)
        self.assertNotIn('PERSONA_LEAN_DEV_BUILD=YES', script)
        self.assertIn('ci_run \'Generate Apple project\' 120 xcodegen generate --spec "$SOURCE/apple/project.yml" --project "$SOURCE/apple"', script)
        self.assertIn('ci_run \'Unsigned iOS and embedded watch/extensions build\' 2400 "${XCODE[@]}" -scheme Persona', script)
        self.assertIn('ci_run \'Generate offline unit-test Xcode project\'', script)
        self.assertIn('xcodegen dump --spec "$spec"', script)

    def test_only_focused_lanes_narrow_compiled_test_sources(self):
        script = self.script
        generation = script[script.index('  OFFLINE_PROFILE=full'):script.index(
            "  ci_run 'Generate offline unit-test Xcode project'")]
        self.assertEqual(script.count('OFFLINE_PROFILE=focused'), 1)
        self.assertEqual(script.count('OFFLINE_PROFILE=ipad-diagnostic'), 1)
        self.assertIn('if [ "$LANE" = ios-focused ]; then\n    OFFLINE_PROFILE=focused', generation)
        self.assertIn('elif [ "$LANE" = ios-ipad-diagnostic ]; then\n    OFFLINE_PROFILE=ipad-diagnostic', generation)
        self.assertIn('spec="$1"; output="$2"; profile="$4"; tests="$5"', generation)
        self.assertIn('--profile "$profile"', generation)
        # Full ordinary, floor and regression builds retain all test sources.
        self.assertNotIn('ios-regressions ]; then\n    OFFLINE_PROFILE', generation)
        self.assertNotIn('ios18 ]; then\n    OFFLINE_PROFILE', generation)
        self.assertNotIn('LANE" = all', generation)
        self.assertIn('BUILD_SECONDS=3600', script)
        self.assertIn('UNIT_SECONDS=1800', script)
        for deadline in (
                "ci_run 'Verify hosted iOS test readiness' 900",
                "ci_run 'Verify hosted regular iPad test readiness' 900",
                "test_batch ios-html-card 'iOS HTML card tests (separate batch)' 600",
                "test_batch ios-html-security 'iOS bounded HTML security tests (separate batch)' 600"):
            self.assertIn(deadline, script)
        self.assertIn('if [ "$LANE" != ios-focused ]; then', script)
        # Device and simulator products use distinct SDKs, signing and graphs.
        self.assertIn('-derivedDataPath "$OUTPUT/ios-device"', script)
        self.assertIn('-derivedDataPath "$OUTPUT/ios-tests"', script)
        self.assertNotIn('-derivedDataPath "$OUTPUT/ios-device" \\\n    -parallel-testing-enabled NO', script)

    def test_local_ui_test_entry_keeps_default_scheme_and_ui_target(self):
        ui_test = (ROOT / 'scripts/app/ui-test.sh').read_text()
        self.assertIn('xcodebuild test -project Persona.xcodeproj -scheme Persona -destination "id=$SIM"', ui_test)
        self.assertIn('-only-testing:PersonaUITests', ui_test)
        self.assertNotIn('PersonaOfflineUnitTests', ui_test)
        self.assertNotIn('ui-test.sh', self.script)


class AppleCIPreparationTests(unittest.TestCase):
    def test_hosted_runner_initializes_the_same_minimum_system_toolchain(self):
        workflow = (ROOT / '.github/workflows/apple-test.yml').read_text()
        selection = 'ci_run \'Select system Xcode 26.0\' 60 sudo xcode-select --switch "$DEVELOPER_DIR"'
        initialization = 'ci_run \'Initialize Xcode 26.0 platform services\' 900 sudo env DEVELOPER_DIR="$DEVELOPER_DIR" xcodebuild -runFirstLaunch'
        self.assertIn('DEVELOPER_DIR: /Applications/Xcode_26.0.1.app/Contents/Developer', workflow)
        self.assertLess(workflow.index(selection), workflow.index(initialization))
        self.assertLess(workflow.index(initialization), workflow.index('run: scripts/ci/apple.sh'))
        self.assertIn('source scripts/ci/common.sh', workflow)
        # System-wide initialization is limited to the disposable hosted runner.
        self.assertNotIn('sudo', SCRIPT.read_text())

    def test_hosted_initialization_order_and_failures_with_fake_system_tools(self):
        workflow = (ROOT / '.github/workflows/apple-test.yml').read_text()
        lines = workflow.split('      - name: Initialize pinned Xcode\n        run: |\n', 1)[1].splitlines()
        body = []
        for line in lines:
            if not line.startswith('          '):
                break
            body.append(line[10:])
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            tools = {
                'sudo': '#!/bin/bash\nexec "$@"\n',
                'xcode-select': '#!/bin/bash\nprintf "select %s\\n" "$*" >> "$CALL_LOG"\n',
                'xcodebuild': '#!/bin/bash\nprintf "initialize %s %s\\n" "$DEVELOPER_DIR" "$*" >> "$CALL_LOG"\nexit "$INITIALIZE_STATUS"\n',
                # ci_run starts python3. On a Mac that is Xcode's /usr/bin/python3 stub, which asks the Xcode in
                # DEVELOPER_DIR and fails when the pinned one is not installed: run this interpreter instead.
                'python3': '#!/bin/bash\nexec %s "$@"\n' % shlex.quote(sys.executable),
            }
            for name, source in tools.items():
                path = root / name
                path.write_text(source)
                path.chmod(0o755)
            log = root / 'commands.log'
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'],
                       DEVELOPER_DIR='/Applications/Xcode_26.0.1.app/Contents/Developer',
                       CALL_LOG=str(log))
            for status in ('0', '1'):
                with self.subTest(status=status):
                    log.write_text('')
                    env['INITIALIZE_STATUS'] = status
                    result = subprocess.run([host_bash.bash(), '-c', '\n'.join(body)], cwd=ROOT, env=env,
                                            text=True, capture_output=True, timeout=15)
                    self.assertEqual(result.returncode, int(status), result.stdout + result.stderr)
                    expected = [
                        'select --switch ' + env['DEVELOPER_DIR'],
                        'initialize ' + env['DEVELOPER_DIR'] + ' -runFirstLaunch',
                    ]
                    if status == '0':
                        expected.append('select --print-path')
                    self.assertEqual(log.read_text().splitlines(), expected)
                    self.assertIn('PASS' if status == '0' else 'FAIL', result.stdout)

    def test_matching_runtime_is_prepared_before_device_build(self):
        script = SCRIPT.read_text()
        self.assertLess(
            script.index('Download matching $platform 26.0 simulator runtime'),
            script.index("Unsigned iOS and embedded watch/extensions build"),
        )

    def test_vision_smoke_builds_before_boot_and_uses_the_selected_device_type(self):
        script = SCRIPT.read_text()
        steps = ('resolve PersonaVision', 'Build PersonaVision and embedded extensions',
                 '"$vision_device" "$vision_runtime"',
                 'Wait for Vision Pro boot', 'Install PersonaVision',
                 'Launch PersonaVision in demo mode', 'Capture Vision Pro framebuffer')
        self.assertEqual([script.index(step) for step in steps], sorted(script.index(step) for step in steps))
        self.assertIn('-openWelcome YES -demo.on YES', script)
        self.assertIn('read -r vision_runtime vision_device <<< "$vision_selection"', script)

    def test_vision_install_retries_once_and_preserves_failure(self):
        script = SCRIPT.read_text()
        install = script[script.index("  if ! ci_run 'Install PersonaVision'"):script.index("  bundle_id=")]
        stub = """set -eu
SIM=device app=Persona.app attempts=0
ci_run() {
  attempts=$((attempts + 1))
  [[ "$2 $3 $4 $5 $6 $7" == "300 xcrun simctl install device Persona.app" ]] || exit 99
  echo "$attempts"
  [[ "$attempts" -gt "$failures" ]] || return 124
}
"""
        for failures, attempts, code in ((0, 1, 0), (1, 2, 0), (2, 2, 124)):
            with self.subTest(failures=failures):
                result = subprocess.run([host_bash.bash(), "-c", stub + f"failures={failures}\n" + install],
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, code, result.stderr)
                self.assertEqual(len(result.stdout.splitlines()), attempts)
        self.assertIn("'Launch PersonaVision in demo mode' 300 xcrun simctl launch", script)
        self.assertIn("'Capture Vision Pro framebuffer' 120 xcrun simctl io", script)

    def test_hosted_vision_requires_smoke_then_pairing_and_both_artifacts(self):
        workflow = yaml.safe_load((ROOT / '.github/workflows/apple-test.yml').read_text())
        steps = workflow['jobs']['vision']['steps']
        run = next(step for step in steps if step.get('run') == 'scripts/ci/apple.sh vision')
        self.assertEqual(run['env']['PERSONA_TEST_VISION_PAIRING'], '1')
        script = SCRIPT.read_text()
        smoke = script.index("ci_run 'Capture Vision Pro framebuffer'")
        pairing_flag = script.index('if [ "${PERSONA_TEST_VISION_PAIRING:-0}" = 1 ]')
        pairing_call = script.index('\n    vision_pairing\n')
        self.assertLess(smoke, pairing_flag)
        self.assertLess(pairing_flag, pairing_call)
        uploads = [step['with'] for step in steps if step.get('uses') == 'actions/upload-artifact@v4']
        selector = workflow.get('on', workflow.get(True))['workflow_dispatch']['inputs']['vision_journey']
        self.assertEqual(selector['default'], 'pairing')
        self.assertIn('navigation', selector['options'])
        self.assertEqual(workflow['jobs']['vision']['env']['PERSONA_VISION_JOURNEY'],
                         "${{ inputs.vision_journey || 'pairing' }}")
        for suffix in ('/vision-demo.png', '/${{ env.PERSONA_VISION_JOURNEY }}/'):
            self.assertTrue(any(upload['path'].endswith(suffix) and upload['if-no-files-found'] == 'error'
                                for upload in uploads))

    def test_pairing_artifact_requires_four_frames_and_excludes_fixture_files(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'source'
            source.mkdir()
            phases = ['pairing', 'paired', 'restart-reconnected', 'cold-reconnected']
            for phase in phases:
                (source / (phase + '.png')).write_bytes(b'fixture frame')
            (source / 'hub.log').write_text('fixture log')
            dest = root / 'artifact'
            command = [host_bash.bash(), '-c', 'source "$1"; shift; publish_vision_frames "$@"', '--',
                       str(ROOT / 'scripts/ci/vision_pairing.sh'), str(source), str(dest), *phases]
            subprocess.run(command, check=True)
            self.assertEqual(sorted(path.stem for path in dest.iterdir()), sorted(phases))
            for phase in phases:
                frame = source / (phase + '.png')
                frame.write_bytes(b'')
                self.assertNotEqual(subprocess.run(command, capture_output=True).returncode, 0, phase)
                frame.write_bytes(b'fixture frame')

    def test_explicit_unsigned_build_lane_preserves_the_real_build_and_skips_devices(self):
        script = SCRIPT.read_text()
        workflow = (ROOT / '.github/workflows/apple-test.yml').read_text()
        self.assertIn('options: [ios, ios18, ios-terminal, ios-build, ios-core-only, packages, ios-focused, ios-regressions, ios-model-picker, ios-ipad-diagnostic, vision]', workflow)
        self.assertIn("inputs.lane == 'packages' && 'Native package tests (Xcode 26.0)'", workflow)
        self.assertIn("inputs.lane == 'ios-focused' && 'Focused iOS and About tests (Xcode 26.0)'", workflow)
        self.assertIn("inputs.lane == 'ios-regressions' && 'iOS stack and Live Activity regressions (Xcode 26.0)'", workflow)
        self.assertIn("inputs.lane == 'ios-model-picker' && 'iOS Assistant model picker regressions (Xcode 26.0)'", workflow)
        self.assertIn('all|ios|ios18|ios-terminal|packages|ios-build|ios-core-only|ios-focused|ios-regressions|ios-model-picker|ios-ipad-diagnostic', script)
        self.assertIn('[ "$LANE" = all ] || [ "$LANE" = ios ] || [ "$LANE" = ios-build ] || [ "$LANE" = ios-core-only ] || [ "$LANE" = ios-focused ] || [ "$LANE" = ios-regressions ] || [ "$LANE" = ios-model-picker ] || [ "$LANE" = ios-ipad-diagnostic ]', script)
        self.assertIn('[ "$LANE" != packages ] && [ "$LANE" != ios-build ] && [ "$LANE" != ios-core-only ]', script)
        start = script.index('if [ "$LANE" = all ] || [ "$LANE" = ios ] || [ "$LANE" = ios-build ] || [ "$LANE" = ios-core-only ] || [ "$LANE" = ios-focused ] || [ "$LANE" = ios-regressions ]')
        end = script.index(FLOOR_RUNTIME_BRANCH, start)
        device = script[start:end]
        for step in ('Stage resolved packages for Meta configuration',
                     'Build PersonaCore XCFramework before package resolution',
                     'Generate public unsigned Apple config',
                     'Generate Apple project'):
            self.assertLess(script.index(step), start)
        for expected in ('resolve Persona', "-destination 'generic/platform=iOS'",
                         '-disableAutomaticPackageResolution "${UNSIGNED[@]}" build',
                         'No CallKit in the device build', 'Debug view stack frames (device build)',
                         'Download matching $platform 26.0 simulator runtime'):
            self.assertIn(expected, device)
        self.assertNotIn('sim-boot.sh', device)
        self.assertNotIn('PersonaSSH native tunnel integration tests', script[start:])
        self.assertNotIn('Blocking calls on the main actor (isolation lint)', script[start:])

    def test_focused_lane_keeps_real_simulators_and_strict_results(self):
        script = SCRIPT.read_text()
        self.assertIn('if [ "$LANE" = ios-focused ] || [ "$LANE" = ios-ipad-diagnostic ]; then', script)
        for suite in ('PageSearchableTests', 'StarredMessagesTests', 'LauncherModelChoiceTests',
                      'OmpNewAgentTests', 'PaseoPermissionModesTests', 'PaseoProvidersTests'):
            self.assertIn(f'-only-testing:PersonaTests/{suite}', script)
            self.assertIn(suite, script[script.index('result ios-unit "$SIM" PageSearchableTests'):])
        self.assertIn('result ios-unit "$SIM" TypeScaleTests IconVocabularyTests TokenRatchetTests StyleSpecTests', script)
        self.assertNotIn('result ios-unit "$SIM" TypeScaleTests\n  if [ "$LANE" = ios-focused ]; then', script)
        self.assertIn('if [ "$LANE" != ios-focused ]; then', script)
        self.assertIn('TEST_RUNNER_PERSONA_SHOTS="$OUTPUT/shots"', script)
        self.assertIn('Create stock regular-width iPad test simulator', script)
        self.assertIn('Verify hosted iOS test readiness', script)

    def test_regular_ipad_diagnostic_is_explicit_and_does_not_change_ordinary_lanes(self):
        workflow = (ROOT / '.github/workflows/apple-test.yml').read_text()
        data = yaml.safe_load(workflow)
        choices = data[True]['workflow_dispatch']['inputs']['lane']['options']
        self.assertIn('ios-ipad-diagnostic', choices)
        ordinary = yaml.safe_load(subprocess.run(
            ['git', 'show', 'af32ff9d9459e4faafbba63cd93b3901bd487534:.github/workflows/apple-test.yml'], cwd=ROOT,
            check=True, capture_output=True, text=True).stdout)
        self.assertEqual(data['jobs']['apple']['if'], "inputs.lane != 'ios18' && inputs.lane != 'ios-terminal' && inputs.lane != 'ios-build' && inputs.lane != 'ios-core-only' && inputs.lane != 'vision'")
        for lane in ('ios', 'ios-focused', 'ios-regressions'):
            current = dict(data['jobs']['apple'])
            current.pop('steps')
            baseline = dict(ordinary['jobs']['apple'])
            baseline.pop('steps')
            for item in (current, baseline):
                item.pop('name')
                item.pop('if')
            self.assertEqual(current, baseline)
        steps = data['jobs']['apple']['steps']
        upload = next(step for step in steps if step.get('name') == 'Upload regular iPad diagnostic evidence')
        self.assertEqual(upload['if'], "always() && inputs.lane == 'ios-ipad-diagnostic'")
        self.assertEqual(upload['with']['if-no-files-found'], 'error')
        original_steps = ordinary['jobs']['apple']['steps']
        for step in original_steps:
            if step.get('name') == 'Upload Apple failure diagnostics':
                step = dict(step, **{'if': "failure() && inputs.lane != 'ios-ipad-diagnostic'"})
            self.assertIn(step, steps)
        script = SCRIPT.read_text()
        self.assertIn('if [ "$LANE" = ios-ipad-diagnostic ]; then\n      # A deliberate app-host diagnostic stops', script)
        # The iPad diagnostic collects its evidence bounded by GNU timeout (or gtimeout) where there is one; a failed
        # collection is printed with its exit code and never changes the readiness verdict (`exit "$code"` follows).
        self.assertIn(DIAGNOSTIC_COLLECTION + '        exit "$code"\n', script)
        self.assertNotIn('--scope regular || true', script)
        self.assertIn('"$OUTPUT" "$DIAGNOSTICS" "$LANE" "${IOS_COMMON[@]}"', script)
        self.assertIn("ci_run 'Verify hosted regular iPad test readiness' 900", script)
        self.assertNotIn('AboutVersionCompactVisualTests', script)
        self.assertNotIn('AboutVersionRegularVisualTests', script)
        self.assertNotIn("ci_run 'Collect regular iPad diagnostic evidence'", script)
        # The packages lane's PersonaWire tests came later (#12734) and are pinned on their own.
        wire = script[script.index('  # The wire layer every app target links,'):script.index("  ci_run 'PersonaKit unit tests'")]
        self.assertIn("ci_run 'PersonaWire unit tests'", wire)
        self.assertIn("ci_run 'PersonaAppCore unit tests' 300 xcrun swift test "
                      '--package-path "$SOURCE/apple/Packages/PersonaAppCore" '
                      '--scratch-path "$SPM/PersonaAppCore" -Xswiftc -warnings-as-errors', wire)
        # So did the module registry's package tests (#13432), pinned on their own as well.
        modules = script[script.index('  # The module contract and registry (#13432'):script.index("  ci_run 'Persona Input build'")]
        self.assertIn("ci_run 'PersonaModuleAPI unit tests'", modules)
        # The restored menu bar App has its own SwiftPM tests (#15026), outside apple/project.yml.
        link_app = script[script.index('  # The Persona Link menu bar App'):script.index("  ci_run 'Persona Screen build'")]
        self.assertIn("ci_run 'Persona Link menu bar unit tests'", link_app)
        self.assertIn('apple/PersonaLink/App', link_app)
        # And the core-only build without the moved feature modules (#14017), split into its own lane in #14496.
        core_only = script[script.index('  fi\n  if [ "$LANE" = all ] || [ "$LANE" = ios-core-only ]; then'):script.index('fi\n' + FLOOR_RUNTIME_BRANCH)]
        self.assertIn("ci_run 'Generate core-only Apple project' 120 env PERSONA_CORE_ONLY=YES xcodegen generate", core_only)
        self.assertIn("ci_run 'Core-only iOS build' 1800", core_only)
        self.assertIn("ci_run 'Generate Apple project again (whole)' 120 xcodegen generate", core_only)
        # And the domain packages' black-box tests with their symbol graphs, and the client domain guard over them and
        # over the device build's log (docs/server/architecture.md "Domain model", 'Client modules').
        domain = script[script.index('  # Domain packages (docs/server/architecture.md'):
                        script.index('  # Blocking calls on the main actor')]
        self.assertIn('--swift-packages', domain)
        self.assertIn('--disable-testable-imports', domain)
        self.assertIn('PERSONA_DOMAIN_SYMBOL_GRAPHS="$DOMAIN_GRAPHS"', domain)
        domain_log = script[script.index('  # A domain result the app drops'):
                            script.index('  fi\n  if [ "$LANE" = all ] || [ "$LANE" = ios-core-only ]; then')]
        self.assertIn('PERSONA_APP_BUILD_LOGS="$OUTPUT/ios-device.log"', domain_log)
        device_log = ' 2>&1 | tee "$OUTPUT/ios-device.log"'
        self.assertIn('-disableAutomaticPackageResolution "${UNSIGNED[@]}" build' + device_log, script)
        # The ios lane's device build moved to its own parallel ios-build job, and the offline test build gained
        # CI-only compiler settings (#11828); both are pinned on their own.
        device_split = script[script.index('  # The ios lane leaves this build to the ios-build lane'):
                              script.index("  ci_run 'Unsigned iOS and embedded watch/extensions build'")]
        self.assertIn('own parallel job', device_split)
        build_speed = script[script.index('  # CI-only settings for the one offline test build'):
                             script.index('  IOS_COMMON=(xcodebuild')]
        self.assertIn('IOS_BUILD_SPEED=(GCC_GENERATE_DEBUGGING_SYMBOLS=NO COMPILER_INDEX_STORE_ENABLE=NO', build_speed)

    def test_regression_lane_stops_after_two_strict_suites(self):
        script = SCRIPT.read_text()
        selection_start = script.index('if [ "$LANE" = ios-regressions ]; then')
        selection = script[selection_start:script.index('\nfi', selection_start)]
        self.assertEqual(re.findall(r'-only-testing:PersonaTests/(\w+)', selection), [
            'MainPagesStackTests', 'PhoneSystemToolsTests',
        ])
        self.assertNotIn('IOS_EXCLUSIONS', selection)
        readiness = script.index("ci_run 'Verify hosted iOS test readiness' 900")
        batch = script.index("test_batch ios-unit 'iOS offline unit and design/token tests'")
        strict = script.index('result ios-unit "$SIM" MainPagesStackTests PhoneSystemToolsTests')
        stop = script.rindex('if [ "$LANE" = ios-regressions ]; then', batch, strict)
        finish = script.index('if [ "$LANE" != ios-focused ]; then', strict)
        ordinary = script.index('result ios-unit "$SIM" TypeScaleTests IconVocabularyTests TokenRatchetTests StyleSpecTests')
        focused_start = script.index('if [ "$LANE" = ios-focused ] || [ "$LANE" = ios-ipad-diagnostic ]; then', batch)
        focused_result = script.index('result ios-unit "$SIM" PageSearchableTests', focused_start)
        focused = script[focused_start:script.index('\n', focused_result) + 1]
        self.assertLess(readiness, batch)
        self.assertLess(batch, ordinary)
        self.assertLess(ordinary, stop)
        self.assertLess(stop, strict)
        self.assertEqual(script[stop:finish], '''if [ "$LANE" = ios-regressions ]; then
    result ios-unit "$SIM" MainPagesStackTests PhoneSystemToolsTests
    exit "$IOS_FAILED"
  fi
  ''')
        self.assertLess(strict, script.index("test_batch ios-html-card 'iOS HTML card tests"))
        # The focused lane runs its strict unit suites.
        self.assertEqual(focused, '''if [ "$LANE" = ios-focused ] || [ "$LANE" = ios-ipad-diagnostic ]; then
    result ios-unit "$SIM" PageSearchableTests StarredMessagesTests LauncherModelChoiceTests OmpNewAgentTests PaseoPermissionModesTests PaseoProvidersTests
''')
        self.assertIn('elif [ "$LANE" != ios-regressions ] && [ "$LANE" != ios-model-picker ]; then', script[focused_start:ordinary])
        self.assertIn('if [ "$LANE" != ios-focused ]; then', script[finish:])

    def test_model_picker_lane_skips_unrelated_builds_and_stops_after_strict_suites(self):
        script = SCRIPT.read_text()
        selection_start = script.index('  if [ "$LANE" = ios-model-picker ]; then',
                                       script.index('  IOS_EXCLUSIONS='))
        selection_end = script.index('  if [ "$LANE" = ios-regressions ]; then', selection_start)
        selection = script[selection_start:selection_end]
        self.assertEqual(re.findall(r'-only-testing:PersonaTests/(\w+)', selection), [
            'AssistantModelChoiceTests', 'AssistantModelPanelModelTests',
        ])
        self.assertNotIn('IOS_EXCLUSIONS', selection)
        self.assertIn('if [ "$LANE" = ios-model-picker ] && [ "$platform" = watchOS ]; then', script)
        resolve = script.index('  resolve Persona')
        guard = script.index('  if [ "$LANE" != ios-model-picker ] && [ "$LANE" != ios-core-only ] && [ "$LANE" != ios ]; then', resolve)
        unsigned = script.index("ci_run 'Unsigned iOS and embedded watch/extensions build'", resolve)
        core_only_guard = script.index('  if [ "$LANE" = all ] || [ "$LANE" = ios-core-only ]; then', resolve)
        core_only = script.index("ci_run 'Core-only iOS build'", resolve)
        self.assertLess(resolve, guard)
        self.assertLess(guard, unsigned)
        self.assertLess(unsigned, core_only_guard)
        self.assertLess(core_only_guard, core_only)
        readiness = script.index("ci_run 'Verify hosted iOS test readiness' 900")
        batch = script.index("test_batch ios-unit 'iOS offline unit and design/token tests'")
        strict = script.index('result ios-unit "$SIM" AssistantModelChoiceTests AssistantModelPanelModelTests')
        stop = script.rindex('  if [ "$LANE" = ios-model-picker ]; then', batch, strict)
        finish = script.index('  if [ "$LANE" = ios-regressions ]; then', strict)
        self.assertLess(readiness, batch)
        self.assertLess(batch, stop)
        self.assertLess(stop, strict)
        self.assertEqual(script[stop:finish], '''  if [ "$LANE" = ios-model-picker ]; then
    result ios-unit "$SIM" AssistantModelChoiceTests AssistantModelPanelModelTests
    exit "$IOS_FAILED"
  fi
''')
        self.assertLess(strict, script.index("test_batch ios-html-card 'iOS HTML card tests"))
        self.assertLess(strict, script.index('    REGULAR_SIM_STARTED=1'))

    def test_regular_ipad_observer_has_an_independent_scope_and_strict_probe(self):
        script = SCRIPT.read_text()
        regular = script[script.index('    REGULAR_SIM=$(simulator_udid'):script.index("  ci_run 'Verify token baseline")]
        self.assertIn('--record "$OUTPUT/regular-readiness-context.json" --udid "$REGULAR_SIM" --bundle-id "$CI_BUNDLE_ID"', regular)
        self.assertIn('"$OUTPUT/diagnostics/live-regular-readiness" "$REGULAR_SIM"', regular)
        self.assertNotIn('app_host_readiness', script[script.index("test_batch() {"):script.index('if [ "$LANE" = all ]')])
        self.assertNotIn('app_host_readiness', regular)
        self.assertIn('bash -c "exec python3 \\"\\$@\\"" -- "$ci_root/scripts/ci/apple_readiness_watch.py"', regular)
        self.assertIn('python3 "$checker" "$bundle" TypeScaleTests', regular)
        self.assertIn("-only-testing:PersonaTests/TypeScaleTests", regular)
        self.assertIn("ci_run 'Verify hosted regular iPad test readiness' 900", regular)
        readiness = regular
        self.assertIn('--app "$output/ios-tests/Build/Products/Debug-iphonesimulator/Persona.app/Persona"', readiness)
        self.assertIn('--test-bundle "$output/ios-tests/Build/Products/Debug-iphonesimulator/Persona.app/PlugIns/PersonaTests.xctest/PersonaTests"', readiness)


    def test_native_ssh_failure_evidence_has_a_timeline_and_a_redacted_server_snapshot(self):
        package = ROOT / 'apple/Packages/PersonaSSH'
        diagnostics = (package / 'Sources/PersonaSSH/Diagnostics.swift').read_text()
        tunnel = (package / 'Sources/PersonaSSH/SSHTunnel.swift').read_text()
        handlers = (package / 'Sources/PersonaSSH/Handlers.swift').read_text()
        harness = (package / 'Tests/PersonaSSHTests/Harness.swift').read_text()
        test = (package / 'Tests/PersonaSSHTests/SSHTunnelTests.swift').read_text()
        self.assertIn('includingFractionalSeconds: true', diagnostics)
        self.assertIn('guard let path = ProcessInfo.processInfo.environment["PERSONA_SSH_TRACE"] else { return }', diagnostics)
        self.assertIn('func trace(_ message: @autoclosure () -> String)', diagnostics)
        self.assertIn('guard ProcessInfo.processInfo.environment["PERSONA_SSH_TRACE"] != nil else { return nil }', diagnostics)
        self.assertIn('traceID: "\\(self.traceID) \\(attemptID)"', tunnel)
        self.assertIn('private func dial(_ attemptID: String?)', tunnel)
        connection = tunnel.split('private func connection() -> EventLoopFuture<Channel> {', 1)[1].split('private func dial(', 1)[0]
        self.assertIn('let attemptID = PersonaSSH.traceID("dial")', connection)
        # Brace-scan the real function body instead of merely forbidding the identifier file-wide.
        opening = tunnel.index('private func open(on session: Channel, joining inbound: Channel?) -> EventLoopFuture<Void> {')
        opening = tunnel.index('{', opening)
        depth, end, quoted, escaped = 0, opening, False, False
        for index in range(opening, len(tunnel)):
            char = tunnel[index]
            if quoted:
                if escaped:
                    escaped = False
                elif char == '\\':
                    escaped = True
                elif char == '"':
                    quoted = False
                continue
            if tunnel.startswith('//', index):
                newline = tunnel.find('\n', index)
                if newline < 0:
                    break
                # Keep newlines in the slice; skip this comment's contents.
                tunnel = tunnel[:index] + ' ' * (newline - index) + tunnel[newline:]
                continue
            if char == '"':
                quoted = True
            elif char == '{':
                depth += 1
            elif char == '}':
                depth -= 1
                if depth == 0:
                    end = index + 1
                    break
        self.assertEqual(depth, 0)
        opened = tunnel[opening:end]
        self.assertTrue(opened.endswith('}'))
        self.assertNotIn('attemptID', opened)
        self.assertIn('trace("\\(self.traceID) channel open timed out', opened)
        self.assertIn('result.fail(SSHTunnelError.timedOut)\n            session.close(promise: nil)', opened)
        for event in ('connection requested', 'dial start', 'session authenticated',
                      'close observed', 'current owner cleared', 'channel open timed out'):
            self.assertIn(event, tunnel)
        for event in ('session viability', 'session error', 'session inactive'):
            self.assertIn('trace("\\(traceID) ' + event, handlers)
        forwarding = test.split('@Test func forwardsRequestsToTheHub() async throws {', 1)[1].split('@Test func', 1)[0]
        self.assertLess(forwarding.index('forwarding test begin'), forwarding.index('forwarding health complete'))
        self.assertLess(forwarding.index('forwarding health complete'), forwarding.index('forwarding session count'))
        self.assertIn('if accepted != 1 { sshd.traceFailure() }', forwarding)
        self.assertIn('#expect(accepted == 1, "unexpected SSH sessions; server log: \\(log)")', forwarding)
        self.assertNotIn('repeat', forwarding)
        self.assertIn('let limit = 65_536', harness)
        self.assertIn('if index == 1000 {', harness)
        self.assertIn('let size = redacted.utf8.count', harness)
        self.assertIn('if bytes + size > limit {', harness)
        self.assertIn('if truncated { trace("sshd failure | snapshot truncated at 1000 lines or \\(limit) bytes") }', harness)
        self.assertIn('.replacingOccurrences(of: user, with: "<test-user>")', harness)
        self.assertIn('"SHA256:[A-Za-z0-9+/=]+", with: "<key-id>"', harness)
        # No new file or upload path: the existing failure collector retains the same opt-in trace.
        self.assertIn('trace("sshd failure | \\(redacted)")', harness)
        self.assertIn('ci_run \'PersonaSSH native tunnel integration tests\' 900 env PERSONA_SSH_TRACE="$OUTPUT/native-ssh-trace.log"', SCRIPT.read_text())
        self.assertIn('"regular-readiness.log", "native-ssh-trace.log",', (ROOT / 'scripts/ci/apple_diagnostics.py').read_text())

    def test_native_ssh_tests_run_before_the_app_and_fail_the_lane_on_error(self):
        script = SCRIPT.read_text()
        packages = script.split('if [ "$LANE" = all ] || [ "$LANE" = ios ] || [ "$LANE" = packages ]; then\n', 1)[1].split('\nfi', 1)[0]
        commands = [line.strip() for line in packages.splitlines() if "ci_run 'PersonaSSH " in line]
        self.assertEqual(len(commands), 1)
        command = commands[0]
        self.assertIn('900 env PERSONA_SSH_TRACE="$OUTPUT/native-ssh-trace.log" xcrun swift test', command)
        self.assertLess(script.index(command), script.index('Unsigned iOS and embedded watch/extensions build'))
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            output = root / 'output directory'
            output.mkdir()
            xcrun = root / 'xcrun'
            xcrun.write_text('#!/bin/bash\nprintf "%s\\n" "$@" > "$CALL_LOG"\n'
                             'printf "synthetic SSH trace\\n" > "$PERSONA_SSH_TRACE"\nexit "$SSH_STATUS"\n')
            xcrun.chmod(0o755)
            log = root / 'commands.log'
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'],
                       SOURCE=str(root / 'source snapshot'), SPM=str(root / 'spm cache'),
                       OUTPUT=str(output), CALL_LOG=str(log))
            shell = 'source scripts/ci/common.sh\n' + command + '\nprintf "ssh-lane-continued\\n"\n'
            for status in (0, 42):
                with self.subTest(status=status):
                    env['SSH_STATUS'] = str(status)
                    result = subprocess.run([host_bash.bash(), '-c', shell], cwd=ROOT, env=env,
                                            text=True, capture_output=True, timeout=15)
                    self.assertEqual(result.returncode, status, result.stdout + result.stderr)
                    # The complete native suite runs from the disposable snapshot, with no filters or skips.
                    self.assertEqual(log.read_text().splitlines(), [
                        'swift', 'test', '--package-path', env['SOURCE'] + '/apple/Packages/PersonaSSH',
                        '--scratch-path', env['SPM'] + '/PersonaSSH',
                    ])
                    self.assertEqual((output / 'native-ssh-trace.log').read_text(), 'synthetic SSH trace\n')
                    self.assertEqual('ssh-lane-continued' in result.stdout, status == 0)
                    self.assertIn('PASS' if status == 0 else 'FAIL', result.stdout)

    def test_persona_wire_tests_run_with_warnings_as_errors(self):
        # #12734: -warnings-as-errors on a swift test line also applies to the package's dependencies, so the wire
        # layer the app targets and later packages build on runs its own tests that way in the packages lane.
        script = SCRIPT.read_text()
        packages = script.split('if [ "$LANE" = all ] || [ "$LANE" = ios ] || [ "$LANE" = packages ]; then\n', 1)[1].split('\nfi', 1)[0]
        commands = [line.strip() for line in packages.splitlines() if "ci_run 'PersonaWire " in line]
        self.assertEqual(commands, [
            "ci_run 'PersonaWire unit tests' 300 xcrun swift test --package-path \"$SOURCE/apple/Packages/PersonaWire\" "
            "--scratch-path \"$SPM/PersonaWire\" -Xswiftc -warnings-as-errors"])
        sources = ROOT / 'apple/Packages/PersonaWire/Sources/PersonaWire'
        importing = sorted(f.name for f in sources.glob('*.swift')
                           if re.search(r'^\s*import\s+PersonaWire\b', f.read_text(encoding='utf-8'), re.M))
        self.assertEqual(importing, [], 'a file inside PersonaWire imports its own module, a warning (an error in CI)')

    def test_persona_input_unit_tests_run_in_packages_lane(self):
        # The PersonaInput regression tests live beside the PersonaInput release build in the packages lane and
        # compile with warnings as errors, like the other package test steps.
        script = SCRIPT.read_text()
        packages = script.split('if [ "$LANE" = all ] || [ "$LANE" = ios ] || [ "$LANE" = packages ]; then\n', 1)[1].split('\nfi', 1)[0]
        commands = [line.strip() for line in packages.splitlines() if "ci_run 'Persona Input unit tests'" in line]
        self.assertEqual(commands, [
            "ci_run 'Persona Input unit tests' 300 xcrun swift test "
            '--package-path "$SOURCE/apple/PersonaLink/Input" '
            '--scratch-path "$SPM/PersonaInput" -Xswiftc -warnings-as-errors'])
        command = commands[0]
        self.assertIn('apple/PersonaLink/Input', command)
        self.assertIn('--scratch-path "$SPM/PersonaInput"', command)
        self.assertIn("'Persona Input unit tests' 300 ", command)
        self.assertTrue(command.endswith('-Xswiftc -warnings-as-errors'))
        self.assertLess(script.index("ci_run 'PersonaModuleAPI unit tests'"),
                        script.index("ci_run 'Persona Input unit tests'"))
        self.assertLess(script.index("ci_run 'Persona Input unit tests'"),
                        script.index("ci_run 'Persona Input build'"))

    def test_existing_integration_exclusions_use_exact_swift_testing_selectors(self):
        script = SCRIPT.read_text()
        block = script.split('IOS_EXCLUSIONS=(', 1)[1].split('\n  )', 1)[0]
        actual = {line.strip().strip('"') for line in block.splitlines() if line.strip()}
        self.assertEqual(actual, {
            '-skip-testing:PersonaTests/OldHubCompatibilityIntegrationTests',
            '-skip-testing:PersonaTests/NotificationServiceTests/opensWhatTheRelayDelivered()',
            '-skip-testing:PersonaTests/VideoFileTests/nativeVideoPlaysSeeksAndCleansUp()',
            '-skip-testing:PersonaTests/VideoFileResourceTests/realHTTPReadsMiddleTailAndRejectsChangedRevision()',
        })
        self.assertIn('-skip-testing:PersonaTests/AssistantHTMLSecurityTests/aRealInfiniteLoopCanBeDiscardedWithoutBlockingANewCard()', script)

    def test_cold_ios_build_does_not_consume_readiness_or_execution_deadlines(self):
        script = SCRIPT.read_text()
        build = script.index("ci_run 'Build iOS offline unit tests' ")
        create = script.index('ci_run "Create stock iOS $IOS_VERSION test simulator" 100')
        readiness = script.index("ci_run 'Verify hosted iOS test readiness' 900")
        execution = script.index("test_batch ios-unit 'iOS offline unit and design/token tests'")
        self.assertIn('BUILD_SECONDS=3600', script)
        self.assertIn('UNIT_SECONDS=1800', script)
        self.assertLess(build, create)
        self.assertLess(create, readiness)
        self.assertLess(readiness, execution)
        self.assertIn("-destination 'generic/platform=iOS Simulator'", script[build:create])
        self.assertIn('"${IOS_UNIT_SELECTION[@]}" build-for-testing', script[build:create])
        self.assertIn('"${IOS_UNIT_SELECTION[@]}"', script[execution:])
        self.assertIn('IOS_TESTS=("${IOS_COMMON[@]}"', script)

    def test_callkit_is_checked_before_any_build_and_in_both_built_apps(self):
        # #9290: the source guard in every lane before anything compiles; the binary check on each app right after
        # its build, the device one before the simulator build, the simulator one before a simulator is created.
        script = SCRIPT.read_text()
        source = script.index(
            "ci_run 'No CallKit in Apple sources and build settings' 120 python3 \"$CI_ROOT/scripts/test/test_apple_no_callkit.py\"")
        self.assertLess(script.index('trap cleanup EXIT'), source)
        self.assertLess(source, script.index("ci_run 'Build PersonaCore XCFramework before package resolution'"))
        self.assertLess(source, script.index('if [ "$LANE" = all ] || [ "$LANE" = ios ] || [ "$LANE" = packages ]'))
        device_build = script.index("ci_run 'Unsigned iOS and embedded watch/extensions build' 2400")
        device_check = script.index("ci_run 'No CallKit in the device build' 300")
        simulator_build = script.index("ci_run 'Build iOS offline unit tests' ")
        simulator_check = script.index("ci_run 'No CallKit in the simulator build' 300")
        create = script.index('ci_run "Create stock iOS $IOS_VERSION test simulator" 100')
        self.assertLess(device_build, device_check)
        self.assertLess(device_check, simulator_build)
        self.assertLess(simulator_build, simulator_check)
        self.assertLess(simulator_check, create)
        # Each check reads the products of the build before it.
        self.assertIn('-derivedDataPath "$OUTPUT/ios-device"', script[device_build:device_check])
        self.assertIn('python3 "$CI_ROOT/scripts/release/check_no_callkit.py" \\\n'
                      '    "$OUTPUT/ios-device/Build/Products/Debug-iphoneos/Persona.app"', script[device_check:simulator_build])
        self.assertIn('IOS_COMMON=(xcodebuild -project "$OFFLINE_PROJECT" -configuration Debug \\', script)
        self.assertIn('python3 "$CI_ROOT/scripts/release/check_no_callkit.py" \\\n'
                      '    "$OUTPUT/ios-tests/Build/Products/Debug-iphonesimulator/Persona.app"', script[simulator_check:create])
        guards = (ROOT / 'scripts/ci/guards.sh').read_text()
        self.assertIn("ci_run 'No CallKit in Apple sources and build settings' 120 python3 scripts/test/test_apple_no_callkit.py",
                      guards)

    def test_native_mac_lane_is_removed_and_ios_excludes_the_old_hub_lab(self):
        script = SCRIPT.read_text()
        self.assertNotIn('macOS offline unit tests', script)
        self.assertNotIn('PersonaMacTests', script)
        self.assertIn('-skip-testing:PersonaTests/OldHubCompatibilityIntegrationTests', script)

    def test_reminder_round_trip_is_enabled_with_owned_simulator_permission(self):
        script = SCRIPT.read_text()
        self.assertIn('xcrun simctl privacy "$2" grant reminders "$3"', script)
        self.assertIn('"$1" --start-only --profile stock "$2"', script)
        # One attempt, with room for a slow first grant on a fresh stock simulator (#1402), never a retry loop.
        self.assertIn("ci_run 'Grant Reminders access to the owned test app' 300 bash -c", script)
        self.assertEqual(script.count('grant reminders'), 1)
        self.assertIn('export TEST_RUNNER_PERSONA_EVENTKIT_ROUNDTRIP=1', script)
        self.assertLess(script.index('Grant Reminders access'), script.index('iOS offline unit and design/token tests'))
        self.assertNotIn('skip-testing:PersonaTests/PlaceReminderTests', script)

    def test_ios18_lane_does_not_create_an_unused_regular_ipad_simulator(self):
        script = SCRIPT.read_text()
        self.assertNotIn("AboutVersionCompactVisualTests", script)
        self.assertNotIn("AboutVersionRegularVisualTests", script)
        guard = script.index('  if [ "$LANE" != ios18 ]; then')
        regular_start = script.index('    REGULAR_SIM_STARTED=1')
        regular_create = script.index("    ci_run 'Create stock regular-width iPad test simulator'")
        regular_udid = script.index('    REGULAR_SIM=$(simulator_udid')
        self.assertLess(guard, regular_start)
        self.assertLess(regular_start, regular_create)
        self.assertLess(regular_create, regular_udid)

    def test_native_mac_profile_preparation_is_gone_and_ios_tests_use_ad_hoc_signing(self):
        script = SCRIPT.read_text()
        self.assertNotIn('Prepare profile-free Mac offline test entitlements', script)
        self.assertNotIn('macOS offline unit tests', script)
        self.assertNotIn('PersonaMac.entitlements', script)
        self.assertNotIn('PersonaMacNotify.entitlements', script)
        self.assertIn('TEST_SIGNING=(CODE_SIGNING_ALLOWED=YES CODE_SIGN_IDENTITY=-', script)
        self.assertNotIn('ENABLE_HARDENED_RUNTIME=NO', script)

    def test_runtime_remains_pinned_to_minimum_compiler(self):
        script = SCRIPT.read_text()
        self.assertIn('for platform in iOS watchOS; do', script)
        helper = (ROOT / 'scripts/ci/apple_runtime.py').read_text()
        self.assertIn('apple_runtime.py" --platform "$platform" --download', script)
        self.assertIn('["xcodebuild", "-downloadPlatform", platform, "-architectureVariant", "universal"]', helper)
        self.assertIn('--platform "$platform"', script)
        self.assertNotIn("-buildVersion 26.0", script)
        self.assertIn('--profile stock --runtime "$4"', script)
        self.assertIn('"$OUTPUT/simulator.log" "$IOS_RUNTIME" "$OUTPUT/simulator-boot.log" "$IOS_PHONE"', script)
        self.assertIn('"$OUTPUT/regular-simulator.log" "$IOS_RUNTIME" "$OUTPUT/regular-simulator-boot.log" "$IOS_TABLET"', script)
        self.assertIn("FAIL select Xcode 26.0.x explicitly", script)


class AppleFloorResultsTests(unittest.TestCase):
    suite_start = "Test Suite 'All tests' started at 2026-01-01."
    marker = "Restarting after unexpected exit, crash, or test timeout"
    suite = "PersonaCoreContinuityTests"
    known = "testEveryContinuityFixtureAgainstNativeChatStore"

    def verify(self, *lines):
        apple_result.verify_restarts([self.suite_start, *lines])

    def test_clean_and_two_exact_continuity_restarts(self):
        self.verify()
        for case in apple_result.KNOWN_RESTARTS:
            cls, method = case.split("/")
            self.verify(f"{self.marker} in -[PersonaTests.{cls} {method}]; summary will include totals")
        self.verify(f"Test Case '-[PersonaTests.{self.suite} {self.known}]' started.", self.marker)

    def test_passed_summary_cannot_hide_a_missing_restarted_case(self):
        case = f"{self.suite}/{self.known}()"
        started = f"Test Case '-[PersonaTests.{self.suite} {self.known}]' started."
        other = [("OtherTests/testOther()", "Passed")]
        for lines in ([f"{self.marker} in PersonaTests.{case}"], [started, self.marker],
                      [started, "malloc: pointer being freed was not allocated", self.marker]):
            with self.subTest(lines=lines):
                code, output = self.run_results([], other, lines=lines)
                self.assertEqual(1, code, output)
                self.assertIn(case, output)

    def test_each_restarted_case_needs_its_own_passing_result(self):
        first, second = sorted(apple_result.KNOWN_RESTARTS)
        lines = [f"{self.marker} in {case}()" for case in (first, second)]
        passed = [(first + "()", "Passed"), ("PersonaTests/" + second + "()", "Passed")]
        for cases, expected in ((passed, 0), (passed[:1], 1), (passed + [("PersonaTests/" + first, "Passed")], 1),
                                (passed[:1] + [(second, "Skipped")], 1), (passed[:1] + [(second, "Failed")], 1)):
            with self.subTest(cases=cases):
                code, output = self.run_results([], cases, lines=lines)
                self.assertEqual(expected, code, output)

    def test_confirmed_abort_accounts_only_for_its_own_failed_case(self):
        case = f"{self.suite}/{self.known}()"
        other = next(name for name in apple_result.KNOWN_RESTARTS if name + "()" != case)
        lines = [f"Test Case '-[PersonaTests.{self.suite} {self.known}]' started.",
                 "malloc: pointer being freed was not allocated", self.marker, f"{self.marker} in {other}"]
        failure = dict(targetName="PersonaTests", testIdentifierString=case, failureText="Test crashed with signal abrt.")
        summary = dict(result="Failed", failedTests=1, testFailures=[failure])
        cases = [("OtherTests/testOther()", "Passed"), (case, "Failed")]
        code, output = self.run_results([], cases, lines=lines, summary_changes=summary, status=65)
        self.assertEqual(1, code, output)
        self.assertIn(other, output)
        cases.append((other, "Passed"))
        code, output = self.run_results([], cases, lines=lines, summary_changes=summary, status=65)
        self.assertEqual(0, code, output)
        self.assertIn("2 passed, 1 known ABRTs", output)

    def test_new_unattributed_repeated_and_unreadable_restarts_fail(self):
        started = f"Test Case '-[PersonaTests.{self.suite} {self.known}]' started."
        ended = started.replace("started", "passed")
        known = f"{self.marker} in PersonaTests.{self.suite}.{self.known}(); summary will include totals"
        for lines in ([self.marker], [started, ended, self.marker], [started, "◇ Test run started.", self.marker], [known, known],
                      [started, f"{self.marker} in -[PersonaTests.VideoAttachTests export]"],
                      [f"{self.marker} in -[PersonaTests.{self.suite} testNewCrash]"],
                      [started, f"{self.marker} in unidentified runner"]):
            with self.subTest(lines=lines), self.assertRaisesRegex(ValueError, "unexpected test-host"):
                self.verify(*lines)
        with self.assertRaisesRegex(ValueError, "missing XCTest"):
            apple_result.verify_restarts(["xcodebuild finished"])

    def test_xcresult_destination_and_assertions_are_independent_of_known_restarts(self):
        device = dict(platform="iOS Simulator", osVersion="18.6", deviceId="phone",
                      modelName="iPhone 16 Pro", osBuildNumber="22G86")
        summary = dict(devicesAndConfigurations=[dict(device=device)], result="Passed",
                       failedTests=0, skippedTests=0, testFailures=[])

        def run(_command, **_kwargs):
            return subprocess.CompletedProcess([], 0, json.dumps(summary), "")

        apple_result.verify_destination("test.xcresult", "phone", run)
        with self.assertRaisesRegex(ValueError, "requested iOS 18.6"):
            apple_result.verify_destination("test.xcresult", "other-phone", run)
        for field, value in (("osVersion", "26.3"), ("platform", "iOS")):
            with self.subTest(field=field), patch.dict(device, {field: value}), self.assertRaises(ValueError):
                apple_result.verify_destination("test.xcresult", "phone", run)
        with patch.dict(summary, result="Failed", failedTests=1, testFailures=[{"testName": self.known}]), \
                self.assertRaisesRegex(ValueError, "1 failed"):
            apple_result.verify_destination("test.xcresult", "phone", run)

    def test_exit_65_is_allowed_only_for_the_observed_allocator_abort(self):
        case = f"{self.suite}/{self.known}()"
        started = f"Test Case '-[PersonaTests.{self.suite} {self.known}]' started."
        allocator = "Persona(pid,tid) malloc: *** error for object ptr: pointer being freed was not allocated"
        restarted, known = apple_result.verify_restarts([self.suite_start, started, allocator, self.marker])
        self.assertEqual(restarted, {case})
        self.assertEqual(known, {case})
        self.assertEqual(apple_result.verify_restarts([self.suite_start, started, self.marker]), ({case}, set()))
        device = dict(platform="iOS Simulator", osVersion="18.6", deviceId="phone")
        failure = dict(targetName="PersonaTests", testIdentifierString=case, failureText="Test crashed with signal abrt.")
        summary = dict(devicesAndConfigurations=[dict(device=device)], result="Failed",
                       failedTests=1, skippedTests=0, testFailures=[failure])

        def check(status=65, known_aborts=known):
            def run(_command, **_kwargs):
                return subprocess.CompletedProcess([], 0, json.dumps(summary), "")
            return apple_result.verify_destination("test.xcresult", "phone", run,
                                                  known_aborts=known_aborts, xcode_status=status)

        self.assertEqual(check(), {case})
        with self.assertRaises(ValueError):
            check(124)
        with self.assertRaises(ValueError):
            check(known_aborts=set())
        for changes in (dict(failureText="XCTAssertEqual failed"), dict(targetName="AnotherTarget"),
                        dict(testIdentifierString="AnotherSuite/testNewCrash()")):
            with self.subTest(changes=changes), patch.dict(failure, changes), self.assertRaises(ValueError):
                check()
        assertion = dict(failure, failureText="XCTAssertEqual failed")
        with patch.dict(summary, testFailures=[failure, assertion]), self.assertRaises(ValueError):
            check()
        with patch.dict(summary, skippedTests=1), self.assertRaises(ValueError):
            check()
        with patch.dict(summary, result="Passed", failedTests=0, testFailures=[]), self.assertRaises(ValueError):
            check()

    def test_exact_cases_allow_bundle_prefix_and_print_each_passed_case(self):
        first = "TerminalFeedTests/framesApplyInOrder()"
        second = "TerminalFeedTests/theScreenEndsAtItsLastTextOrTheCursor()"
        cases = [(first, "Passed"), ("PersonaTests/" + second, "Passed")]
        code, output = self.run_results([first, second], cases)
        self.assertEqual(code, 0)
        self.assertIn(f"passed case: {first}", output)
        self.assertIn(f"passed case: {second}", output)
        self.assertIn("2 exact test cases passed, zero failures/skips/restarts", output)

    def test_exact_cases_reject_inventory_mismatches_and_non_passes(self):
        first = "TerminalFeedTests/framesApplyInOrder()"
        second = "TerminalFeedTests/theScreenEndsAtItsLastTextOrTheCursor()"
        passed = [(first, "Passed"), (second, "Passed")]
        for cases, failure in (
            (passed[:1], "missing"),
            (passed + [("OtherTests/extra()", "Passed")], "extra"),
            ([(first, "Passed"), ("PersonaTests/" + first, "Passed")], "duplicate test status"),
            ([(first, "Passed"), (second, "Failed")], "non-passing cases"),
            ([(first, "Passed"), (second, "Skipped")], "non-passing cases"),
            ([(first, "Passed"), (second, "Expected Failure")], "non-passing cases"),
        ):
            with self.subTest(cases=cases):
                code, output = self.run_results([first, second], cases)
                self.assertEqual(code, 1)
                self.assertIn(failure, output)
                self.assertNotIn("passed case:", output)

    def test_exact_cases_reject_known_restarts_and_inconsistent_summary(self):
        case = "TerminalFeedTests/framesApplyInOrder()"
        known_restart = f"{self.marker} in -[PersonaTests.{self.suite} {self.known}]"
        for changes, failure in (
            (dict(lines=[known_restart]), "unexpected test-host"),
            (dict(lines=[self.marker]), "unexpected test-host"),
            (dict(summary_changes={"passedTests": 2}), "required exactly 1 passing cases"),
            (dict(summary_changes={"expectedFailures": 1}), "1 expected failures"),
            (dict(summary_changes={"totalTestCount": 2}), "passed of 2"),
            (dict(summary_changes={"skippedTests": 1}), "1 skipped"),
            (dict(status=65), "xcodebuild exit 65"),
        ):
            with self.subTest(changes=changes):
                code, output = self.run_results([case], [(case, "Passed")], **changes)
                self.assertEqual(code, 1)
                self.assertIn(failure, output)
                self.assertNotIn("passed case:", output)

    def test_exact_cases_require_audited_destination_and_canonical_unique_requests(self):
        case = "TerminalFeedTests/framesApplyInOrder()"
        for args in (
            ["--exact-case", case],
            ["--ios18", "phone", "xcode.log", "--exact-case", "PersonaTests/" + case],
            ["--ios18", "phone", "xcode.log", "--exact-case", case, "--exact-case", case],
        ):
            with self.subTest(args=args), patch("sys.stderr"), self.assertRaises(SystemExit) as error:
                apple_result.main(["test.xcresult", *args])
            self.assertEqual(error.exception.code, 2)

    def run_results(self, expected, cases, *, lines=(), summary_changes=None, status=0):
        device = dict(platform="iOS Simulator", osVersion="18.6", deviceId="phone")
        summary = dict(devicesAndConfigurations=[dict(device=device)], result="Passed", failedTests=0, skippedTests=0,
                       testFailures=[], passedTests=len(expected) or sum(result == "Passed" for _, result in cases),
                       totalTestCount=len(expected) or len(cases), expectedFailures=0)
        summary.update(summary_changes or {})
        tests = {"testNodes": [dict(nodeType="Test Case", nodeIdentifier=name, result=result) for name, result in cases]}

        def run(command, **_kwargs):
            data = {"summary": summary, "tests": tests}[command[4]]
            return subprocess.CompletedProcess(command, 0, json.dumps(data), "")

        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory) / "xcode.log"
            log.write_text("\n".join(["Test run started", *lines]))
            args = ["test.xcresult", "--ios18", "phone", str(log), "--xcode-status", str(status)]
            for case in expected:
                args.extend(["--exact-case", case])
            with patch("builtins.print") as output:
                code = apple_result.main(args, run)
        return code, "\n".join(call.args[0] for call in output.call_args_list)



class AppleFailureDiagnosticsTests(unittest.TestCase):
    def test_only_diagnostics_leave_output_and_result_symlinks_are_not_followed(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            output, destination = root / 'output', root / 'artifacts'
            output.mkdir()
            for name in ('simulator.log', 'simulator-boot.log', 'simulator-readiness.log', 'runtimes-iOS-before.json',
                         'regular-simulator.log', 'regular-simulator-boot.log', 'regular-readiness.log', 'native-ssh-trace.log'):
                (output / name).write_text('diagnostic fixture')
            (output / 'config.json').write_text('configuration must stay in output')
            (output / 'private.key').write_text('key fixture must stay in output')
            (output / 'native-ssh-trace-private.log').write_text('unlisted trace must stay in output')
            result = output / 'ios-unit.xcresult'
            result.mkdir()
            (result / 'summary.json').write_text('test results')
            (result / 'external-key').symlink_to(output / 'private.key')
            for name in ("live-readiness", "live-regular-readiness"):
                observer = output / "diagnostics" / name
                observer.mkdir(parents=True)
                (observer / "observer.status.txt").write_text(name)
                (observer / "private.key").write_text("must stay in output")
                (observer / "external.json").symlink_to(output / "private.key")
            calls = []
            def runner(command, **kwargs):
                calls.append((command, kwargs))
                if command[0] == 'df':
                    return subprocess.CompletedProcess(command, 0, 'disk space diagnostic', '')
                return subprocess.CompletedProcess(command, 0, '{"devices":{}}', '')
            apple_diagnostics.collect(output, destination, runner)
            self.assertEqual(calls[0][0], ['xcrun', 'simctl', 'list', '--json'])
            self.assertEqual(calls[0][1]['timeout'], 120)
            self.assertEqual(calls[1][0], ['df', '-h', str(output)])
            self.assertEqual(calls[1][1]['timeout'], 30)
            self.assertEqual((destination / 'disk-space.txt').read_text(), 'disk space diagnostic')
            self.assertEqual({path.name for path in destination.iterdir()}, {
                'simulator.log', 'simulator-boot.log', 'simulator-readiness.log', 'runtimes-iOS-before.json',
                'regular-simulator.log', 'regular-simulator-boot.log', 'regular-readiness.log', 'native-ssh-trace.log',
                'ios-unit.xcresult', 'simctl-list.json', 'simctl-list.stderr.txt', 'simctl-list.status.txt',
                'live-readiness', 'live-regular-readiness',
                'disk-space.txt', 'disk-space.stderr.txt', 'disk-space.status.txt',
                'simulator-launch.status.txt',
            })
            self.assertEqual((destination / 'ios-unit.xcresult/summary.json').read_text(), 'test results')
            self.assertEqual((destination / 'native-ssh-trace.log').read_text(), 'diagnostic fixture')
            self.assertFalse((destination / 'ios-unit.xcresult/external-key').exists())

    def test_regular_diagnostic_scope_excludes_other_suite_artifacts(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            output = root / 'output'
            destination = root / 'artifacts'
            for name in ('regular-simulator.log', 'regular-simulator-boot.log', 'regular-readiness.log',
                         'simulator.log', 'simulator-readiness.log', 'native-ssh-trace.log'):
                output.mkdir(exist_ok=True)
                (output / name).write_text(name)
            for name in ('ios-regular-readiness.xcresult', 'ios-readiness.xcresult', 'ios-unit.xcresult'):
                (output / name).mkdir()
                (output / name / 'tests.json').write_text(name)
            for name in ('live-readiness', 'live-regular-readiness'):
                observer = output / 'diagnostics' / name
                observer.mkdir(parents=True)
                (observer / 'observer.status.txt').write_text(name)
            (output / 'regular-readiness-context.json').write_text('{"scope":"regular"}')
            (output / 'simulator-readiness-context.json').write_text('phone scope')
            (output / 'simulator.log').write_text('phone-device')
            apple_diagnostics.collect(output, destination, lambda command, **kwargs: subprocess.CompletedProcess(command, 0, '', ''), scope='regular')
            self.assertEqual({path.name for path in destination.iterdir()}, {
                'regular-simulator.log', 'regular-simulator-boot.log', 'regular-readiness.log',
                'ios-regular-readiness.xcresult', 'regular-readiness-context.json', 'live-regular-readiness',
                'simctl-list.json', 'simctl-list.stderr.txt', 'simctl-list.status.txt',
                'disk-space.txt', 'disk-space.stderr.txt', 'disk-space.status.txt',
            })
            self.assertEqual((destination / 'live-regular-readiness/observer.status.txt').read_text(), 'live-regular-readiness')
            self.assertEqual(json.loads((destination / 'regular-readiness-context.json').read_text()), {'scope': 'regular'})

    def test_regular_diagnostic_scope_is_deterministic_before_context_publication(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / 'output'
            output.mkdir()
            (output / 'regular-readiness.log').write_text('probe failed before context')
            destination = Path(directory) / 'artifacts'
            apple_diagnostics.collect(output, destination, lambda command, **kwargs: subprocess.CompletedProcess(command, 0, '', ''), scope='regular')
            context = json.loads((destination / 'regular-readiness-context.json').read_text())
            self.assertEqual(context, {'unavailable': 'regular iPad probe did not publish an owned regular-file context'})
            self.assertFalse((destination / 'simulator-launch.status.txt').exists())
            self.assertTrue((destination / 'regular-readiness.log').is_file())

    def test_regular_context_symlink_is_rejected_without_reading_its_target(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / 'output'
            output.mkdir()
            (output / 'private.json').write_text('private target must not be exported')
            (output / 'regular-readiness-context.json').symlink_to(output / 'private.json')
            destination = Path(directory) / 'artifacts'
            apple_diagnostics.collect(output, destination, lambda command, **kwargs: subprocess.CompletedProcess(command, 0, '', ''), scope='regular')
            context = json.loads((destination / 'regular-readiness-context.json').read_text())
            self.assertEqual(context, {'unavailable': 'regular iPad probe did not publish an owned regular-file context'})
            self.assertNotIn('private target', (destination / 'regular-readiness-context.json').read_text())
            self.assertFalse((destination / 'regular-readiness-context.json').is_symlink())
            for name, contents in (('oversize', 'x' * 1025), ('invalid', 'not-json')):
                with self.subTest(case=name):
                    (output / 'regular-readiness-context.json').unlink()
                    (output / 'regular-readiness-context.json').write_text(contents)
                    apple_diagnostics.collect(output, destination, lambda command, **kwargs: subprocess.CompletedProcess(command, 0, '', ''), scope='regular')
                    self.assertEqual(json.loads((destination / 'regular-readiness-context.json').read_text()), context)

    def test_unavailable_simctl_still_retains_existing_logs(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / 'output'
            output.mkdir()
            (output / 'simulator-boot.log').write_text('boot failed')
            destination = Path(directory) / 'artifacts'
            def unavailable(*args, **kwargs):
                raise OSError('simctl unavailable')
            apple_diagnostics.collect(output, destination, unavailable)
            self.assertEqual((destination / 'simulator-boot.log').read_text(), 'boot failed')
            self.assertEqual((destination / 'simctl-list.status.txt').read_text(), 'unavailable\n')

    def test_upload_is_failure_only_and_boot_limits_and_cleanup_remain_strict(self):
        script = SCRIPT.read_text()
        workflow = (ROOT / '.github/workflows/apple-test.yml').read_text()
        helper = (ROOT / 'scripts/app/sim-boot.sh').read_text()
        self.assertIn('ci_run "Create stock iOS $IOS_VERSION test simulator" 100', script)
        self.assertIn("ci_run 'Verify hosted iOS test readiness' 900", script)
        self.assertIn('--create-only --profile stock', script)
        self.assertIn('2> >(tee "$5" >&2)', script)
        self.assertIn('if [ "$code" -ne 0 ]; then', script)
        cleanup = script[script.index('cleanup() {'):script.index('trap cleanup EXIT')]
        self.assertLess(cleanup.index("ci_run 'Collect Apple failure diagnostics'"), cleanup.index('cleanup_device "$SIM"'))
        cleanup_helper = script[script.index('cleanup_device() {'):script.index('simulator_udid() {')]
        self.assertIn("ci_run 'Shut down owned simulator'", cleanup_helper)
        self.assertIn("ci_run 'Delete owned simulator'", cleanup_helper)
        self.assertEqual(cleanup.count('cleanup_device "$SIM"'), 1)
        self.assertEqual(cleanup.count('cleanup_device "$REGULAR_SIM"'), 1)
        self.assertIn('exit "$code"', script)
        self.assertIn('if: failure()\n        uses: actions/upload-artifact@v4', workflow)
        self.assertIn('CI_APPLE_DIAGNOSTICS: ${{ runner.temp }}/persona-apple-diagnostics-${{ inputs.lane }}-${{ github.run_id }}-${{ github.run_attempt }}', workflow)
        self.assertIn('path: ${{ runner.temp }}/persona-apple-diagnostics-${{ inputs.lane }}-${{ github.run_id }}-${{ github.run_attempt }}', workflow)
        self.assertNotIn('for attempt in', helper)
        self.assertNotIn('restarting once', helper)


class AppleRuntimeTests(unittest.TestCase):
    def runtime(self, version, available=True, name=None, platform="iOS"):
        return {"version": version, "isAvailable": available,
                "name": name or platform + " " + version,
                "identifier": "com.apple.CoreSimulator.SimRuntime." + platform + "-" + version.replace(".", "-")}

    def test_exact_and_patch_versions_are_compatible(self):
        for version in ("26.0", "26.0.1"):
            runtime = self.runtime(version)
            self.assertEqual(apple_runtime.select([runtime]), runtime["identifier"])

    def test_newer_minors_unavailable_beta_and_other_platforms_are_rejected(self):
        for runtime in (self.runtime("26.1"), self.runtime("26.5"),
                        self.runtime("26.0", available=False),
                        self.runtime("26.0", name="iOS 26.0 beta"),
                        self.runtime("26.0", platform="watchOS")):
            with self.subTest(runtime=runtime):
                self.assertIsNone(apple_runtime.select([runtime]))
        self.assertIsNone(apple_runtime.select([]))

    def test_floor_requires_exactly_available_stable_ios_18_6(self):
        exact = self.runtime("18.6")
        others = [self.runtime("18.5"), self.runtime("18.6.1"), self.runtime("26.0"),
                  self.runtime("18.6", False), self.runtime("18.6", name="iOS 18.6 beta"),
                  self.runtime("18.6", platform="watchOS")]
        self.assertIsNone(apple_runtime.select(others, version="18.6"))
        self.assertEqual(apple_runtime.select(others + [exact], version="18.6"), exact["identifier"])

    def test_watch_runtime_is_selected_separately_from_ios(self):
        ios = self.runtime("26.0.1")
        watch = self.runtime("26.0", platform="watchOS")
        self.assertEqual(apple_runtime.select([ios, watch], "watchOS"), watch["identifier"])
        self.assertIsNone(apple_runtime.select([ios], "watchOS"))

    def test_vision_uses_xros_identifier_and_only_the_requested_runtime(self):
        old = self.runtime("26.0.1", name="visionOS 26.0.1", platform="xrOS")
        new = self.runtime("27.2", name="visionOS 27.2", platform="xrOS")
        other = self.runtime("26.0.2", name="visionOS 26.0.2", platform="visionOS")
        beta = self.runtime("26.0.2", name="visionOS 26.0.2 Beta", platform="xrOS")
        self.assertEqual(apple_runtime.select([old, new, other, beta], "visionOS"), old["identifier"])
        self.assertEqual(apple_runtime.select([old, new], "visionOS", "27.2"), new["identifier"])
        self.assertIsNone(apple_runtime.select([new, other, beta], "visionOS"))

    def test_vision_download_pins_the_build_version(self):
        calls = []

        def run(command, timeout):
            calls.append((command, timeout))
            return subprocess.CompletedProcess(command, 0)

        self.assertEqual(apple_runtime.download("visionOS", runner=run, clock=lambda: 0), 0)
        self.assertEqual(calls, [(["xcodebuild", "-downloadPlatform", "visionOS", "-architectureVariant",
                                   "arm64", "-buildVersion", "26.0"], 1200)])

    def test_vision_device_is_selected_from_the_requested_runtimes_supported_types(self):
        original = "com.apple.CoreSimulator.SimDeviceType.Apple-Vision-Pro"
        high_resolution = "com.apple.CoreSimulator.SimDeviceType.Apple-Vision-Pro-4K"
        old = self.runtime("26.0", platform="xrOS")
        new = self.runtime("27.2", platform="xrOS")
        old["supportedDeviceTypes"] = [{"identifier": original}]
        new["supportedDeviceTypes"] = [{"identifier": high_resolution}]
        self.assertEqual(apple_runtime.select([old, new], "visionOS", include_device=True),
                         (old["identifier"], original))
        self.assertEqual(apple_runtime.select([old, new], "visionOS", "27.2", include_device=True),
                         (new["identifier"], high_resolution))
        self.assertIsNone(apple_runtime.select([new], "visionOS", include_device=True))
        self.assertIsNone(apple_runtime.select([{**old, "supportedDeviceTypes": []}], "visionOS", include_device=True))

    def test_runtime_download_retries_within_the_existing_budget(self):
        calls = []
        sleeps = []
        now = iter([0, 0, 5, 5, 15, 15])
        responses = iter([subprocess.CompletedProcess([], 70), subprocess.CompletedProcess([], 0)])
        def run(command, timeout):
            calls.append((command, timeout))
            return next(responses)
        self.assertEqual(apple_runtime.download("watchOS", runner=run, sleeper=sleeps.append, clock=lambda: next(now)), 0)
        self.assertEqual(len(calls), 2)
        self.assertEqual(sleeps, [10])
        self.assertEqual(calls[0][0], ["xcodebuild", "-downloadPlatform", "watchOS", "-architectureVariant", "universal"])
        self.assertEqual(calls[0][1], 1200)
        self.assertEqual(calls[1][1], 1195)
        self.assertEqual(apple_runtime.select([self.runtime("26.0", platform="watchOS")], "watchOS"),
                         "com.apple.CoreSimulator.SimRuntime.watchOS-26-0")
        self.assertIsNone(apple_runtime.select([self.runtime("26.1", platform="watchOS")], "watchOS"))

    def test_runtime_download_preserves_persistent_failure_and_timeout(self):
        calls = []
        def fail(command, timeout):
            calls.append(command)
            return subprocess.CompletedProcess(command, 70)
        self.assertEqual(apple_runtime.download("watchOS", runner=fail, sleeper=lambda _: None,
                                                clock=iter([0, 0, 0, 0, 0, 0]).__next__), 70)
        self.assertEqual(len(calls), 3)
        def timeout(command, timeout):
            raise subprocess.TimeoutExpired(command, timeout)
        self.assertEqual(apple_runtime.download("iOS", runner=timeout, sleeper=lambda _: None,
                                                clock=iter([0, 0]).__next__), 124)

        self.assertIsNone(apple_runtime.select([self.runtime("26.2", platform="watchOS")], "watchOS"))

    def test_highest_compatible_patch_wins_without_selecting_newer_minor(self):
        expected = self.runtime("26.0.10")
        self.assertEqual(apple_runtime.select([self.runtime("26.0"), self.runtime("26.0.2"),
                                               self.runtime("26.5"), expected]), expected["identifier"])


class MacOSDeploymentFloorTests(unittest.TestCase):
    AFFECTED_PACKAGES = {
        "BeautifulUI": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaAppCore": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaAssistant": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaChat": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaClientInfo": [".iOS(.v18)", ".visionOS(.v26)", ".watchOS(.v10)"],
        "PersonaCore": [".iOS(.v18)"],
        "PersonaKit": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaSettings": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaSSH": [".iOS(.v18)", ".visionOS(.v26)"],
        "PersonaWire": [".iOS(.v18)", ".visionOS(.v26)", ".watchOS(.v10)"],
    }

    def test_every_tracked_swift_package_with_macos_support_has_a_15_or_older_floor(self):
        listed = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, capture_output=True,
                                text=True).stdout
        packages = {name for name in listed.split("\0")
                    if name == "Package.swift" or name.endswith("/Package.swift")}
        required = {f"apple/Packages/{name}/Package.swift" for name in self.AFFECTED_PACKAGES}
        self.assertTrue(required <= packages, f"package inventory is incomplete: {sorted(required - packages)}")
        for name in sorted(packages):
            with self.subTest(package=name):
                manifest = (ROOT / name).read_text()
                declarations = re.findall(r"\.macOS\(\s*([^()]+?)\s*\)", manifest)
                if not declarations and re.search(r"\bplatforms\s*:", manifest):
                    continue  # An explicit platform list without macOS does not claim Mac support.
                self.assertEqual(len(declarations), 1, f"{name} must declare one explicit macOS floor")
                match = re.fullmatch(r"\.v(\d+)(?:_\d+)?", declarations[0])
                self.assertIsNotNone(match, f"{name} has an unrecognized macOS floor: {declarations[0]}")
                self.assertLessEqual(int(match.group(1)), 15,
                                     f"{name} must support macOS 15, not {declarations[0]}")

    def test_lowering_macos_floors_preserves_the_other_apple_platform_floors(self):
        for package, expected in self.AFFECTED_PACKAGES.items():
            with self.subTest(package=package):
                manifest = (ROOT / f"apple/Packages/{package}/Package.swift").read_text()
                actual = [f".{platform}({version})" for platform, version in
                          re.findall(r"\.(iOS|visionOS|watchOS|tvOS)\((\.[^)]+)\)", manifest)]
                self.assertCountEqual(actual, expected)


class AppleCoreOnlySplitTests(unittest.TestCase):
    """Issue #14496: split Core-only iOS build into its own parallel job and lane."""

    WORKFLOW = ROOT / ".github/workflows/apple-test.yml"
    CI_WORKFLOW = ROOT / ".github/workflows/ci.yml"
    PINNED_DEVELOPER_DIR = "/Applications/Xcode_26.0.1.app/Contents/Developer"
    CORE_ONLY_STEPS = (
        "Generate core-only Apple project",
        "Core-only iOS build",
        "Generate Apple project again (whole)",
    )
    PACKAGE_STEPS = (
        "PersonaSSH native tunnel integration tests",
        "PersonaCore strict-concurrency tests and C-binding fixture replay",
        "PersonaTerminalVT strict-concurrency tests and C-binding fixture replay",
        "PersonaWire unit tests",
        "PersonaClientInfo unit tests",
        "PersonaAppCore unit tests",
        "PersonaSettings unit tests",
        "PersonaChat unit tests",
        "PersonaAssistant unit tests",
        "PersonaKit unit tests",
        "PersonaScreenCore unit tests",
        "PersonaScreenKit unit tests",
        "PersonaInputKit unit tests",
        "PersonaModuleAPI unit tests",
        "Persona Input unit tests",
        "Persona Input build",
        "Persona Screen build",
        "Stage isolation lint package",
        "Isolation lint unit tests",
        "Blocking calls on the main actor (isolation lint)",
    )
    ORDINARY_DEVICE_STEPS = (
        "Unsigned iOS and embedded watch/extensions build",
        "No CallKit in the device build",
        "Debug view stack frames (device build)",
    )
    SIMULATOR_AND_UNIT_STEPS = (
        "Generate iPhone-only offline unit-test project",
        "Generate offline unit-test Xcode project",
        "Build iOS offline unit tests",
        "No CallKit in the simulator build",
        "Create stock iOS 26.0 test simulator",
        "Verify hosted iOS test readiness",
        "Grant Reminders access to the owned test app",
        "iOS offline unit and design/token tests",
        "iOS HTML card tests (separate batch)",
        "iOS bounded HTML security tests (separate batch)",
        "Create stock regular-width iPad test simulator",
        "Verify hosted regular iPad test readiness",
        "Verify token baseline was not rewritten",
        "Shut down owned simulator",
        "Delete owned simulator",
    )

    @classmethod
    def _eval_gha_expr(cls, expr, context):
        text = str(expr).strip()
        if text.startswith("${{") and text.endswith("}}"):
            text = text[3:-2].strip()
        token_re = re.compile(
            r"\s*(?:(\|\||&&|==|!=|[!()])|'([^']*)'|([A-Za-z_][A-Za-z0-9_.]*(?:\(\))?))"
        )
        tokens = []
        pos = 0
        while pos < len(text):
            match = token_re.match(text, pos)
            if not match:
                raise AssertionError(f"Unsupported GitHub Actions expression syntax near: {text[pos:]!r}")
            op, string_lit, ident = match.groups()
            if op is not None:
                tokens.append(("OP", op))
            elif string_lit is not None:
                tokens.append(("STR", string_lit))
            else:
                tokens.append(("ID", ident))
            pos = match.end()
        index = [0]

        def peek():
            return tokens[index[0]] if index[0] < len(tokens) else (None, None)

        def consume():
            tok = tokens[index[0]]
            index[0] += 1
            return tok

        def parse_or():
            left = parse_and()
            while peek() == ("OP", "||"):
                consume()
                right = parse_and()
                left = left if left else right
            return left

        def parse_and():
            left = parse_eq()
            while peek() == ("OP", "&&"):
                consume()
                right = parse_eq()
                left = right if left else left
            return left

        def parse_eq():
            left = parse_unary()
            while peek()[0] == "OP" and peek()[1] in ("==", "!="):
                op = consume()[1]
                right = parse_unary()
                left = (left == right) if op == "==" else (left != right)
            return left

        def parse_unary():
            if peek() == ("OP", "!"):
                consume()
                return not parse_unary()
            return parse_primary()

        def parse_primary():
            kind, value = peek()
            if kind == "OP" and value == "(":
                consume()
                inner = parse_or()
                if peek() != ("OP", ")"):
                    raise AssertionError(f"Unclosed '(' in expression: {expr!r}")
                consume()
                return inner
            if kind == "STR":
                consume()
                return value
            if kind == "ID":
                consume()
                if value == "true":
                    return True
                if value == "false":
                    return False
                if value not in context:
                    raise AssertionError(f"Unknown identifier {value!r} in expression: {expr!r}")
                return context[value]
            raise AssertionError(f"Unexpected token {(kind, value)!r} in expression: {expr!r}")

        result = parse_or()
        if index[0] != len(tokens):
            raise AssertionError(f"Trailing tokens {tokens[index[0]:]!r} in expression: {expr!r}")
        return result

    @classmethod
    def _eval_gha_if(cls, expr, lane, event_name="workflow_dispatch", failed=False):
        if expr is None:
            return not failed
        context = {
            "inputs.lane": lane,
            "github.event_name": event_name,
            "always()": True,
            "failure()": failed,
            "success()": not failed,
        }
        return bool(cls._eval_gha_expr(expr, context))

    @classmethod
    def _expand_gha_template(cls, template, context):
        return re.sub(
            r"\$\{\{\s*(.*?)\s*\}\}",
            lambda m: str(cls._eval_gha_expr(m.group(1), context)),
            str(template),
        )

    def _run_apple_lane(self, lane=None, xcode_version="Xcode 26.0.1\nBuild version 17A400\n"):
        """Execute scripts/ci/apple.sh with stubbed tools and ci_run recording."""
        runtimes = {
            "runtimes": [
                {
                    "version": "26.0.1",
                    "isAvailable": True,
                    "name": "iOS 26.0.1",
                    "identifier": "com.apple.CoreSimulator.SimRuntime.iOS-26-0-1",
                },
                {
                    "version": "26.0",
                    "isAvailable": True,
                    "name": "watchOS 26.0",
                    "identifier": "com.apple.CoreSimulator.SimRuntime.watchOS-26-0",
                },
                {
                    "version": "18.6",
                    "isAvailable": True,
                    "name": "iOS 18.6",
                    "identifier": "com.apple.CoreSimulator.SimRuntime.iOS-18-6",
                },
            ]
        }
        with tempfile.TemporaryDirectory(prefix="persona-apple-lane-") as directory:
            root = Path(directory)
            bin_dir = root / "bin"
            bin_dir.mkdir()
            runner_temp = root / "runner-temp"
            runner_temp.mkdir()
            spm_cache = root / "spm-cache"
            spm_cache.mkdir()
            runtimes_json = root / "runtimes.json"
            runtimes_json.write_text(json.dumps(runtimes))
            step_log = root / "steps.log"
            step_log.write_text("")

            py_exec = shlex.quote(sys.executable)
            python_shim = (
                "#!/bin/bash\n"
                'case "${1:-}" in\n'
                "  */scripts/ci/run.py)\n"
                "    shift\n"
                '    label=""\n'
                '    timeout=""\n'
                '    while [ "$#" -gt 0 ]; do\n'
                '      case "$1" in\n'
                '        --label) label="$2"; shift 2 ;;\n'
                '        --timeout) timeout="$2"; shift 2 ;;\n'
                "        --) shift; break ;;\n"
                "        *) shift ;;\n"
                "      esac\n"
                "    done\n"
                '    printf \'%s\\0%s\\0%s\\0\' "$label" "$timeout" "${PERSONA_CORE_ONLY:-}" >> "$CI_STEP_LOG"\n'
                '    for arg in "$@"; do\n'
                '      printf \'%s\\0\' "$arg" >> "$CI_STEP_LOG"\n'
                "    done\n"
                "    printf '\\036' >> \"$CI_STEP_LOG\"\n"
                '    if [ "${1:-}" = rsync ]; then\n'
                '      dest="${!#}"\n'
                '      case "$dest" in\n'
                "        */source/)\n"
                '          mkdir -p "${dest}apple/PersonaTests"\n'
                '          printf \'{"fixture":true}\\n\' > "${dest}apple/PersonaTests/TokenBaseline.json"\n'
                "          ;;\n"
                "      esac\n"
                "    fi\n"
                '    case "$*" in\n'
                '      *"simctl list runtimes -j"*)\n'
                '        dest="${!#}"\n'
                '        cp "$FAKE_RUNTIMES_JSON" "$dest"\n'
                "        ;;\n"
                '      *"--create-only"*"sim-boot.sh"*|*"sim-boot.sh"*"--create-only"*)\n'
                '        for arg in "$@"; do\n'
                '          case "$arg" in\n'
                '            */regular-simulator.log) printf \'22222222-2222-2222-2222-222222222222\\n\' > "$arg" ;;\n'
                '            */simulator.log) printf \'11111111-1111-1111-1111-111111111111\\n\' > "$arg" ;;\n'
                "          esac\n"
                "        done\n"
                "        ;;\n"
                "    esac\n"
                "    exit 0\n"
                "    ;;\n"
                "esac\n"
                f'exec {py_exec} "$@"\n'
            )
            stubs = {
                "uname": (
                    "#!/bin/bash\n"
                    'if [ "${1:-}" = "-m" ]; then printf "arm64\\n"; else printf "Darwin\\n"; fi\n'
                ),
                "sw_vers": "#!/bin/bash\nprintf '26.0\\n'\n",
                "xcodebuild": "#!/bin/bash\nprintf '%s' \"$FAKE_XCODE_VERSION\"\n",
                "xcrun": "#!/bin/bash\nprintf 'Swift version 6.2\\n'\n",
                "xcodegen": "#!/bin/bash\nprintf 'Version: 2.42.0\\n'\n",
                "rsync": "#!/bin/bash\nexit 0\n",
                "git": (
                    "#!/bin/bash\n"
                    'if [ "${1:-}" = "ls-files" ]; then\n'
                    "  printf 'apple/PersonaTests/TokenBaseline.json\\0'\n"
                    "  exit 0\n"
                    "fi\n"
                    "exit 0\n"
                ),
                "python3": python_shim,
            }
            for name, content in stubs.items():
                path = bin_dir / name
                path.write_text(content)
                path.chmod(0o755)

            env = {
                k: v for k, v in os.environ.items()
                if k != "DEVELOPER_DIR" and not k.startswith("PERSONA_")
            }
            env.update({
                "PATH": str(bin_dir) + os.pathsep + env.get("PATH", ""),
                "RUNNER_TEMP": str(runner_temp),
                "CI_SPM_CACHE": str(spm_cache),
                "CI_APPLE_DIAGNOSTICS": str(root / "diagnostics"),
                "FAKE_RUNTIMES_JSON": str(runtimes_json),
                "FAKE_XCODE_VERSION": xcode_version,
                "CI_STEP_LOG": str(step_log),
            })
            cmd = [host_bash.bash(), str(SCRIPT)]
            if lane is not None:
                cmd.append(lane)
            result = subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True, text=True, timeout=30)

            steps = []
            raw = step_log.read_bytes()
            for record in raw.split(b"\x1e"):
                if not record:
                    continue
                parts = [p.decode("utf-8", errors="replace") for p in record.split(b"\x00")]
                if parts and parts[-1] == "":
                    parts = parts[:-1]
                if len(parts) < 3:
                    continue
                steps.append({
                    "label": parts[0],
                    "timeout": int(parts[1]),
                    "persona_core_only": parts[2],
                    "command": parts[3:],
                })
            return result, steps

    @staticmethod
    def _step_has_core_only(step):
        return (
            step["persona_core_only"] == "YES"
            or "PERSONA_CORE_ONLY=YES" in step["command"]
        )

    @staticmethod
    def _extract_script_budgets(text):
        """Extract all ci_run/test_batch literal timeouts, BUILD/UNIT_SECONDS, and watcher --seconds."""
        step_budgets = []
        variable_steps = []
        build_seconds = []
        unit_seconds = []
        watcher_seconds = []
        for raw_line in text.splitlines():
            stripped = raw_line.strip()
            if not stripped or stripped.startswith("#"):
                continue
            for var_name, bucket in (("BUILD_SECONDS", build_seconds), ("UNIT_SECONDS", unit_seconds)):
                m_var = re.match(rf"^{var_name}=(\d+)\b", stripped)
                if m_var:
                    bucket.append(int(m_var.group(1)))
            for m_watch in re.finditer(r"--seconds\s+(\d+)\b", stripped):
                watcher_seconds.append(int(m_watch.group(1)))
            m_ci = re.search(r"""\bci_run\s+(?:'([^']+)'|"([^"]+)")\s+(\S+)""", stripped)
            if m_ci:
                label = m_ci.group(1) or m_ci.group(2)
                if label == "$@":
                    continue
                tok = m_ci.group(3)
                if tok.isdigit():
                    step_budgets.append((label, int(tok)))
                else:
                    variable_steps.append((label, tok))
            m_tb = re.search(r"""\btest_batch\s+\S+\s+(?:'([^']+)'|"([^"]+)")\s+(\S+)""", stripped)
            if m_tb:
                label = m_tb.group(1) or m_tb.group(2)
                tok = m_tb.group(3)
                if tok.isdigit():
                    step_budgets.append((label, int(tok)))
                else:
                    variable_steps.append((label, tok))
        return {
            "steps": step_budgets,
            "variable_steps": variable_steps,
            "BUILD_SECONDS": build_seconds,
            "UNIT_SECONDS": unit_seconds,
            "watcher_seconds": watcher_seconds,
        }

    def test_apple_test_workflow_splits_core_only_into_parallel_job(self):
        workflow = yaml.safe_load(self.WORKFLOW.read_text())
        options = workflow[True]["workflow_dispatch"]["inputs"]["lane"]["options"]
        self.assertIn("ios-core-only", options)

        jobs = workflow["jobs"]
        self.assertIn("apple", jobs)
        self.assertIn("ios-core-only", jobs)
        self.assertIn("ios18", jobs)

        apple_job = jobs["apple"]
        core_job = jobs["ios-core-only"]
        ios18_job = jobs["ios18"]

        # Parallel execution: neither job waits on the other.
        self.assertFalse(core_job.get("needs"), "ios-core-only must run in parallel without needs:")
        self.assertFalse(apple_job.get("needs"), "apple must not wait on ios-core-only")

        # Runner, timeout, Xcode pin, and strict failure propagation.
        self.assertEqual(core_job.get("runs-on"), "macos-26")
        self.assertIsInstance(core_job.get("timeout-minutes"), int)
        self.assertGreater(core_job["timeout-minutes"], 0)
        self.assertLessEqual(core_job["timeout-minutes"], 60)
        self.assertEqual(apple_job.get("timeout-minutes"), 120)
        self.assertEqual(core_job.get("env", {}).get("DEVELOPER_DIR"), self.PINNED_DEVELOPER_DIR)

        for job_name, job in (("apple", apple_job), ("ios-core-only", core_job)):
            self.assertFalse(job.get("continue-on-error"), f"{job_name} must not set continue-on-error")
            for step in job.get("steps", []):
                self.assertFalse(
                    step.get("continue-on-error"),
                    f"step {step.get('name')!r} in {job_name} must not set continue-on-error",
                )

        # Verify ios-core-only job steps: checkout, pinned Xcode init, xcodegen, apple.sh ios-core-only, upload on failure.
        core_steps = core_job.get("steps", [])
        self.assertTrue(any(s.get("uses", "").startswith("actions/checkout@") for s in core_steps))
        self.assertTrue(
            any('xcode-select --switch "$DEVELOPER_DIR"' in s.get("run", "") for s in core_steps),
            "ios-core-only must select pinned system Xcode",
        )
        self.assertTrue(
            any("xcodebuild -runFirstLaunch" in s.get("run", "") for s in core_steps),
            "ios-core-only must initialize pinned Xcode platform services",
        )
        self.assertTrue(
            any("brew install xcodegen" in s.get("run", "") for s in core_steps),
            "ios-core-only must install xcodegen",
        )

        run_steps = [s for s in core_steps if "scripts/ci/apple.sh" in s.get("run", "")]
        self.assertEqual(len(run_steps), 1, "ios-core-only must invoke scripts/ci/apple.sh once")
        run_step = run_steps[0]
        run_cmd = run_step["run"]
        job_lane_env = run_step.get("env", {}).get("APPLE_CI_LANE") or core_job.get("env", {}).get("APPLE_CI_LANE")
        invokes_core_only = (
            "scripts/ci/apple.sh ios-core-only" in run_cmd
            or (
                job_lane_env == "ios-core-only"
                and 'scripts/ci/apple.sh "$APPLE_CI_LANE"' in run_cmd
            )
        )
        self.assertTrue(invokes_core_only, f"expected scripts/ci/apple.sh ios-core-only, got: {run_cmd!r}")

        # Failure diagnostics upload on failure() with non-colliding artifact name.
        core_uploads = [s for s in core_steps if s.get("uses", "").startswith("actions/upload-artifact@")]
        self.assertEqual(len(core_uploads), 1, "ios-core-only must upload failure diagnostics")
        core_upload = core_uploads[0]
        self.assertIn("if", core_upload, "ios-core-only diagnostics upload must be failure-gated")
        self.assertTrue(self._eval_gha_if(core_upload["if"], lane="ios", failed=True))
        self.assertFalse(self._eval_gha_if(core_upload["if"], lane="ios", failed=False))
        self.assertTrue(self._eval_gha_if(core_upload["if"], lane="ios-core-only", failed=True))
        self.assertFalse(self._eval_gha_if(core_upload["if"], lane="ios-core-only", failed=False))

        apple_failure_upload = next(
            s for s in apple_job["steps"]
            if s.get("uses", "").startswith("actions/upload-artifact@")
            and self._eval_gha_if(s.get("if"), lane="ios", failed=True)
        )
        ios18_failure_upload = next(
            s for s in ios18_job["steps"]
            if s.get("uses", "").startswith("actions/upload-artifact@")
            and self._eval_gha_if(s.get("if"), lane="ios18", failed=True)
        )
        template_ctx = {
            "inputs.lane": "ios",
            "github.run_id": "999",
            "github.run_attempt": "1",
            "runner.temp": "/tmp/runner",
        }
        core_artifact = self._expand_gha_template(core_upload["with"]["name"], template_ctx)
        apple_artifact = self._expand_gha_template(apple_failure_upload["with"]["name"], template_ctx)
        ios18_artifact = self._expand_gha_template(ios18_failure_upload["with"]["name"],
                                                 dict(template_ctx, **{"inputs.lane": "ios18"}))
        self.assertNotEqual(
            core_artifact,
            apple_artifact,
            "ios-core-only artifact name must not collide with apple's when inputs.lane == 'ios'",
        )
        self.assertNotEqual(core_artifact, ios18_artifact)
        core_diag_env = (
            run_step.get("env", {}).get("CI_APPLE_DIAGNOSTICS")
            or core_job.get("env", {}).get("CI_APPLE_DIAGNOSTICS")
        )
        self.assertTrue(core_diag_env, "ios-core-only run step must set CI_APPLE_DIAGNOSTICS")
        self.assertEqual(
            self._expand_gha_template(core_diag_env, template_ctx),
            self._expand_gha_template(core_upload["with"]["path"], template_ctx),
        )

        # Truth table of job if: conditions across every lane option and trigger event.
        for lane in options:
            for event_name in ("workflow_call", "workflow_dispatch"):
                with self.subTest(lane=lane, event=event_name):
                    runs_apple = self._eval_gha_if(apple_job.get("if"), lane=lane, event_name=event_name)
                    runs_core = self._eval_gha_if(core_job.get("if"), lane=lane, event_name=event_name)
                    runs_ios18 = self._eval_gha_if(ios18_job.get("if"), lane=lane, event_name=event_name)
                    # The ios lane's device build runs in its own parallel ios-build job (#11828).
                    runs_build = self._eval_gha_if(jobs["ios-build"].get("if"), lane=lane, event_name=event_name)
                    self.assertEqual(runs_build, lane in ("ios", "ios-build"))
                    vision_job = jobs["vision"]
                    self.assertEqual(self._eval_gha_if(vision_job["if"], lane=lane, event_name=event_name), lane == "vision")
                    if lane == "ios":
                        self.assertEqual((runs_apple, runs_core, runs_ios18), (True, True, False))
                    elif lane == "ios-core-only":
                        self.assertEqual((runs_apple, runs_core, runs_ios18), (False, True, False))
                    elif lane == "ios-build":
                        self.assertEqual((runs_apple, runs_core, runs_ios18), (False, False, False))
                    elif lane in ("ios18", "ios-terminal"):
                        self.assertEqual(
                            (runs_apple, runs_core, runs_ios18),
                            (False, False, event_name == "workflow_dispatch"),
                        )
                    elif lane == "vision":
                        self.assertEqual((runs_apple, runs_core, runs_ios18), (False, False, False))
                        self.assertEqual(vision_job["env"]["DEVELOPER_DIR"], "/Applications/Xcode_26.0.1.app/Contents/Developer")
                        self.assertTrue(any(step.get("run") == "scripts/ci/apple.sh vision" for step in vision_job["steps"]))
                    else:
                        self.assertEqual((runs_apple, runs_core, runs_ios18), (True, False, False))

    def test_ci_workflow_and_required_gate_aggregate_both_parallel_apple_jobs(self):
        import required as ci_required

        ci = yaml.safe_load(self.CI_WORKFLOW.read_text())
        apple_wf = yaml.safe_load(self.WORKFLOW.read_text())

        ci_apple = ci["jobs"]["apple"]
        ci_req = ci["jobs"]["required"]
        self.assertEqual(ci_apple.get("uses"), "./.github/workflows/apple-test.yml")
        self.assertEqual(ci_apple.get("with", {}).get("lane"), "ios")
        self.assertEqual(ci_apple.get("if"), "needs.changes.outputs.apple == 'true'")
        apple_needs = ci_apple.get("needs")
        self.assertTrue(
            apple_needs == "changes" or (isinstance(apple_needs, list) and "changes" in apple_needs),
            f"unexpected apple needs: {apple_needs!r}",
        )
        self.assertFalse(ci_apple.get("continue-on-error"))

        self.assertEqual(ci_req.get("name"), "CI required")
        self.assertIn("apple", ci_req.get("needs", []))
        self.assertEqual(ci_req.get("if"), "always()")
        self.assertFalse(ci_req.get("continue-on-error"))

        # Confirm the lane ci.yml passes activates BOTH parallel jobs in apple-test.yml.
        called_lane = ci_apple["with"]["lane"]
        self.assertIn("ios-core-only", apple_wf["jobs"])
        self.assertTrue(self._eval_gha_if(apple_wf["jobs"]["apple"].get("if"), lane=called_lane, event_name="workflow_call"))
        self.assertTrue(self._eval_gha_if(apple_wf["jobs"]["ios-core-only"].get("if"), lane=called_lane, event_name="workflow_call"))
        self.assertFalse(apple_wf["jobs"]["apple"].get("continue-on-error"))
        self.assertFalse(apple_wf["jobs"]["ios-core-only"].get("continue-on-error"))
        self.assertTrue(self._eval_gha_if(apple_wf["jobs"]["ios-build"].get("if"), lane=called_lane, event_name="workflow_call"))
        self.assertFalse(apple_wf["jobs"]["ios-build"].get("continue-on-error"))

        # Confirm scripts/ci/required.py fails CI required when apple fails/cancels and skips cleanly when unselected.
        all_platforms = ("server", "web", "android", "apple", "core", "runtimes", "desktop", "scripts")

        def make_needs(apple_selected, apple_result_state):
            outputs = {p: "false" for p in all_platforms}
            outputs["apple"] = "true" if apple_selected else "false"
            needs = {
                "changes": {"result": "success", "outputs": outputs},
                "guards": {"result": "success"},
            }
            for p in all_platforms:
                needs[p] = {"result": apple_result_state if p == "apple" else "skipped"}
            return needs

        self.assertEqual(ci_required.failures(make_needs(True, "success")), [])
        for bad_state in ("failure", "cancelled", "skipped"):
            with self.subTest(apple_selected=True, apple_result=bad_state):
                errs = ci_required.failures(make_needs(True, bad_state))
                self.assertEqual(errs, [f"apple: selected but {bad_state}"])
        self.assertEqual(ci_required.failures(make_needs(False, "skipped")), [])
        self.assertEqual(
            ci_required.failures(make_needs(False, "failure")),
            ["apple: not selected but failure"],
        )

    def test_ios_lane_skips_core_only_and_device_builds_and_keeps_unit_tests(self):
        result, steps = self._run_apple_lane("ios")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        labels = [step["label"] for step in steps]

        # Both run in their own parallel jobs of the same workflow call (#14496, #11828).
        for forbidden in self.CORE_ONLY_STEPS + self.ORDINARY_DEVICE_STEPS:
            self.assertNotIn(forbidden, labels, f"ios lane must not run {forbidden!r}")
        self.assertFalse(
            any(self._step_has_core_only(s) for s in steps),
            "ios lane must not invoke any step with PERSONA_CORE_ONLY=YES",
        )

        expected_in_order = [
            "No CallKit in Apple sources and build settings",
            "Build PersonaCore XCFramework before package resolution",
            "Build PersonaTerminalVT XCFramework before package resolution",
            "Generate Apple project",
            "PersonaSSH native tunnel integration tests",
            "PersonaTerminalVT strict-concurrency tests and C-binding fixture replay",
            "PersonaAppCore unit tests",
            "PersonaSettings unit tests",
            "PersonaChat unit tests",
            "PersonaAssistant unit tests",
            "PersonaKit unit tests",
            "Blocking calls on the main actor (isolation lint)",
            "Resolve Swift packages (Persona)",
            "Generate iPhone-only offline unit-test project",
            "Build iOS offline unit tests",
            "No CallKit in the simulator build",
            "Create stock iOS 26.0 test simulator",
            "Verify hosted iOS test readiness",
            "iOS offline unit and design/token tests",
            "iOS HTML card tests (separate batch)",
            "iOS bounded HTML security tests (separate batch)",
            "Create stock regular-width iPad test simulator",
            "Verify hosted regular iPad test readiness",
            "Verify token baseline was not rewritten",
        ]
        positions = []
        for label in expected_in_order:
            self.assertIn(label, labels, f"ios lane lost expected step {label!r}")
            positions.append(labels.index(label))
        self.assertEqual(positions, sorted(positions), "ios lane steps ran out of order")

    def test_ios_core_only_lane_runs_only_core_only_build_and_its_prerequisites(self):
        result, steps = self._run_apple_lane("ios-core-only")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        labels = [step["label"] for step in steps]
        by_label = {step["label"]: step for step in steps}

        # Required prerequisites and core-only steps.
        required_prerequisites = (
            "No CallKit in Apple sources and build settings",
            "Stage resolved packages for Meta configuration",
            "Build PersonaCore XCFramework before package resolution",
            "Generate public unsigned Apple config",
            "Require iphoneos SDK",
            "Require watchos SDK",
            "List iOS simulator runtimes",
            "List watchOS simulator runtimes",
            "Resolve Swift packages (Persona)",
            "Generate core-only Apple project",
            "Core-only iOS build",
        )
        for label in required_prerequisites:
            self.assertIn(label, labels, f"ios-core-only lane missing prerequisite/step {label!r}")

        core_build_idx = labels.index("Core-only iOS build")
        self.assertLess(
            labels.index("Build PersonaCore XCFramework before package resolution"),
            labels.index("Resolve Swift packages (Persona)"),
        )
        self.assertLess(labels.index("Build PersonaCore XCFramework before package resolution"), core_build_idx)
        self.assertLess(labels.index("List iOS simulator runtimes"), core_build_idx)
        self.assertLess(labels.index("List watchOS simulator runtimes"), core_build_idx)
        self.assertLess(labels.index("Resolve Swift packages (Persona)"), core_build_idx)
        self.assertLess(labels.index("Generate core-only Apple project"), core_build_idx)
        self.assertNotIn(
            "--simulator",
            by_label["Build PersonaCore XCFramework before package resolution"]["command"],
        )

        # Verify Generate core-only Apple project passes PERSONA_CORE_ONLY=YES to xcodegen generate.
        gen_step = by_label["Generate core-only Apple project"]
        self.assertTrue(self._step_has_core_only(gen_step), f"missing PERSONA_CORE_ONLY=YES: {gen_step}")
        self.assertIn("xcodegen", gen_step["command"])
        self.assertIn("generate", gen_step["command"])

        # Verify Core-only iOS build uses generic/platform=iOS unsigned device build.
        build_cmd = by_label["Core-only iOS build"]["command"]
        self.assertEqual(build_cmd[0], "xcodebuild")
        self.assertIn("-scheme", build_cmd)
        self.assertEqual(build_cmd[build_cmd.index("-scheme") + 1], "Persona")
        self.assertIn("-destination", build_cmd)
        self.assertEqual(build_cmd[build_cmd.index("-destination") + 1], "generic/platform=iOS")
        self.assertIn("-disableAutomaticPackageResolution", build_cmd)
        self.assertIn("CODE_SIGNING_ALLOWED=NO", build_cmd)
        self.assertIn("CODE_SIGNING_REQUIRED=NO", build_cmd)
        self.assertIn("build", build_cmd)

        # Must NOT run package tests, ordinary device build/checks, whole regeneration, offline unit tests, or simulators.
        forbidden_labels = (
            self.PACKAGE_STEPS
            + self.ORDINARY_DEVICE_STEPS
            + ("Generate Apple project again (whole)",)
            + self.SIMULATOR_AND_UNIT_STEPS
        )
        for forbidden in forbidden_labels:
            self.assertNotIn(forbidden, labels, f"ios-core-only must not run {forbidden!r}")

        # Must not regenerate any Xcode project after Core-only iOS build or invoke any simulator/test commands.
        for step in steps[core_build_idx + 1:]:
            self.assertNotIn(
                "xcodegen",
                step["command"],
                f"ios-core-only must not run xcodegen after Core-only iOS build: {step}",
            )
        for step in steps:
            joined = " ".join(step["command"])
            self.assertNotIn("sim-boot.sh", joined, f"ios-core-only must not touch simulators: {step}")
            self.assertNotIn("build-for-testing", step["command"])
            self.assertNotIn("test-without-building", step["command"])

        # Must enforce Xcode 26.0.x just like the other Xcode 26.0 lanes.
        wrong_xcode, _ = self._run_apple_lane("ios-core-only", xcode_version="Xcode 26.3\nBuild version 17E100\n")
        self.assertNotEqual(wrong_xcode.returncode, 0)
        self.assertIn("select Xcode 26.0.x explicitly", wrong_xcode.stderr)

    def test_all_lane_still_runs_core_only_build_and_regenerates_whole_project(self):
        for lane in ("all", None):
            with self.subTest(lane=lane):
                result, steps = self._run_apple_lane(lane)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                labels = [step["label"] for step in steps]
                by_label = {step["label"]: step for step in steps}

                expected_order = [
                    "Unsigned iOS and embedded watch/extensions build",
                    "Generate core-only Apple project",
                    "Core-only iOS build",
                    "Generate Apple project again (whole)",
                    "Generate iPhone-only offline unit-test project",
                    "Build iOS offline unit tests",
                ]
                positions = []
                for label in expected_order:
                    self.assertIn(label, labels, f"lane {lane!r} missing {label!r}")
                    positions.append(labels.index(label))
                self.assertEqual(positions, sorted(positions), f"lane {lane!r} core-only steps out of order")
                self.assertTrue(self._step_has_core_only(by_label["Generate core-only Apple project"]))
                self.assertFalse(self._step_has_core_only(by_label["Generate Apple project again (whole)"]))

    def test_other_lanes_do_not_run_core_only_build(self):
        other_lanes = (
            "ios-build",
            "ios-focused",
            "ios-regressions",
            "ios-model-picker",
            "ios-ipad-diagnostic",
            "packages",
            "ios18",
            "ios-terminal",
        )
        for lane in other_lanes:
            with self.subTest(lane=lane):
                result, steps = self._run_apple_lane(lane)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                labels = [step["label"] for step in steps]
                for forbidden in self.CORE_ONLY_STEPS:
                    self.assertNotIn(forbidden, labels, f"lane {lane!r} must not run {forbidden!r}")
                self.assertFalse(
                    any(self._step_has_core_only(s) for s in steps),
                    f"lane {lane!r} must not pass PERSONA_CORE_ONLY=YES",
                )
                if lane == "ios-build":
                    self.assertIn("Unsigned iOS and embedded watch/extensions build", labels)
                    self.assertNotIn("Build iOS offline unit tests", labels)
                elif lane == "packages":
                    self.assertIn("PersonaSSH native tunnel integration tests", labels)
                    self.assertIn("PersonaClientInfo unit tests", labels)
                    for package in ("PersonaAppCore", "PersonaSettings", "PersonaChat", "PersonaAssistant"):
                        with self.subTest(package=package):
                            label = f"{package} unit tests"
                            self.assertEqual(labels.count(label), 1)
                            command = steps[labels.index(label)]["command"]
                            self.assertEqual(command[:4], ["xcrun", "swift", "test", "--package-path"])
                            self.assertTrue(command[4].endswith(f"/source/apple/Packages/{package}"))
                            self.assertEqual(command[5], "--scratch-path")
                            self.assertTrue(command[6].endswith(f"/spm-cache/{package}"))
                            self.assertEqual(command[7:], ["-Xswiftc", "-warnings-as-errors"])
                    self.assertIn("PersonaKit unit tests", labels)
                    self.assertNotIn("Unsigned iOS and embedded watch/extensions build", labels)

    def test_terminal_lane_builds_and_runs_one_suite_on_the_owned_floor_simulator(self):
        result, steps = self._run_apple_lane("ios-terminal", xcode_version="Xcode 26.3\nBuild version 17E100\n")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        by_label = {step["label"]: step for step in steps}
        ordered = (
            "Build PersonaCore for the simulator",
            "Build PersonaTerminalVT for the simulator",
            "Generate iPhone-only offline unit-test project",
            "Build iOS offline unit tests",
            "No CallKit in the simulator build",
            "Create stock iOS 18.6 test simulator",
            "Run TerminalFeedTests on the hosted iOS 18.6 simulator",
            "Verify exact TerminalFeedTests results",
            "Collect terminal simulator results",
            "Delete owned simulator",
        )
        self.assertEqual([step["label"] for step in steps if step["label"] in ordered], list(ordered))
        for label in self.CORE_ONLY_STEPS + self.ORDINARY_DEVICE_STEPS + self.PACKAGE_STEPS:
            self.assertNotIn(label, by_label)
        for label in ("Verify hosted iOS test readiness", "Grant Reminders access to the owned test app",
                      "iOS offline unit and design/token tests", "iOS HTML card tests (separate batch)",
                      "Create stock regular-width About test simulator"):
            self.assertNotIn(label, by_label)
        self.assertIn("terminal-feed", by_label[ordered[2]]["command"])
        build, test = (by_label[label]["command"] for label in (ordered[3], ordered[6]))
        selector = "-only-testing:PersonaTests/TerminalFeedTests"
        for command in (build, test):
            self.assertIn("PersonaOfflineUnitTests", command)
            self.assertEqual([arg for arg in command if arg.startswith(("-only-testing:", "-skip-testing:"))],
                             [selector])
        self.assertIn("build-for-testing", build)
        self.assertIn("test-without-building", test)
        self.assertIn("platform=iOS Simulator,id=11111111-1111-1111-1111-111111111111", test)
        verification = by_label[ordered[7]]["command"]
        self.assertEqual(verification[verification.index("--ios18") + 1], "11111111-1111-1111-1111-111111111111")
        self.assertCountEqual(
            [verification[i + 1] for i, arg in enumerate(verification) if arg == "--exact-case"],
            ["TerminalFeedTests/" + method + "()" for method in (
                "framesApplyInOrder", "theScreenEndsAtItsLastTextOrTheCursor", "shadowIsOffByDefault",
                "optedInShadowKeepsRenderedRowsCursorAndScrollback",
                "shadowFailureLeavesTheFeedLiveUntilTheNextWholeFrame",
            )],
        )

    def test_terminal_workflow_publishes_only_verified_test_results_on_success(self):
        steps = yaml.safe_load(self.WORKFLOW.read_text())["jobs"]["ios18"]["steps"]
        full = next(step for step in steps if step.get("run") == "scripts/ci/apple.sh ios18")
        terminal = next(step for step in steps if step.get("run") == "scripts/ci/apple.sh ios-terminal")
        self.assertEqual(full["if"], "inputs.lane == 'ios18'")
        self.assertEqual(terminal["if"], "inputs.lane == 'ios-terminal'")
        upload = next(step for step in steps if step.get("name") == "Upload terminal test results")
        self.assertEqual(upload["if"], "success() && inputs.lane == 'ios-terminal'")
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        directory = terminal["env"]["CI_APPLE_DIAGNOSTICS"]
        self.assertEqual(upload["with"]["path"].splitlines(),
                         [directory + "/ios-unit.xcresult", directory + "/ios-unit.log"])

    def test_ios_build_job_runs_the_device_build_in_parallel(self):
        workflow = yaml.safe_load(self.WORKFLOW.read_text())
        jobs = workflow["jobs"]
        build_job, core_job = jobs["ios-build"], jobs["ios-core-only"]
        self.assertFalse(build_job.get("needs"), "ios-build must run in parallel without needs:")
        self.assertFalse(build_job.get("continue-on-error"))
        self.assertEqual(build_job["runs-on"], "macos-26")
        self.assertEqual(build_job["timeout-minutes"], 60)
        self.assertEqual(build_job["env"]["DEVELOPER_DIR"], self.PINNED_DEVELOPER_DIR)
        # The same preparation as ios-core-only; only the lane, its diagnostics and the step names differ.
        same = [dict(step, name=None) for step in core_job["steps"]]
        for step in same:
            for key in ("env", "with", "run"):
                if isinstance(step.get(key), dict):
                    step[key] = {k: v.replace("ios-core-only", "ios-build") if isinstance(v, str) else v
                                 for k, v in step[key].items()}
                elif isinstance(step.get(key), str):
                    step[key] = step[key].replace("ios-core-only", "ios-build")
        self.assertEqual([dict(step, name=None) for step in build_job["steps"]], same)
        runs = [step["run"] for step in build_job["steps"] if "apple.sh" in step.get("run", "")]
        self.assertEqual(runs, ["scripts/ci/apple.sh ios-build"])

        result, steps = self._run_apple_lane("ios-build")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        labels = [step["label"] for step in steps]
        for label in self.ORDINARY_DEVICE_STEPS + ("The app keeps the domain results (AppleDomain)",):
            self.assertIn(label, labels)
        for label in self.PACKAGE_STEPS + self.CORE_ONLY_STEPS + ("Build iOS offline unit tests",):
            self.assertNotIn(label, labels)

    def test_only_the_offline_test_build_uses_the_ci_compiler_settings(self):
        script = SCRIPT.read_text()
        settings = ("GCC_GENERATE_DEBUGGING_SYMBOLS=NO COMPILER_INDEX_STORE_ENABLE=NO\n"
                    "    'OTHER_SWIFT_FLAGS=$(inherited) -driver-batch-size-limit 100')")
        self.assertIn("  IOS_BUILD_SPEED=(" + settings, script)
        self.assertEqual(script.count('"${IOS_BUILD_SPEED[@]}"'), 1)
        build = script.index("ci_run 'Build iOS offline unit tests'")
        self.assertLess(build, script.index('"${IOS_BUILD_SPEED[@]}"'))
        self.assertLess(script.index('"${IOS_BUILD_SPEED[@]}"'), script.index('build-for-testing', build))
        # Local and release builds keep the project's settings.
        for path in ("apple/project.yml", "scripts/app/sim.sh", "scripts/release/release.sh"):
            text = (ROOT / path).read_text()
            self.assertNotIn("driver-batch-size-limit", text, path)
            self.assertNotIn("driver-batch-count", text, path)
            self.assertNotIn("COMPILER_INDEX_STORE_ENABLE", text, path)

    def test_budgets_respect_pre_split_baseline_and_reviewed_unsigned_build_limit(self):
        # Compare .github/workflows/apple-test.yml job timeouts and inline ci_run timeouts against the pre-#14496 commit.
        baseline_ref = "6d8f97f71faf6e370bbbcafbbec3deece631c9d3"
        base_wf_text = subprocess.run(
            ["git", "show", f"{baseline_ref}:.github/workflows/apple-test.yml"],
            cwd=ROOT, check=True, capture_output=True, text=True,
        ).stdout
        curr_wf_text = self.WORKFLOW.read_text()
        base_wf = yaml.safe_load(base_wf_text)
        curr_wf = yaml.safe_load(curr_wf_text)

        for job_name, base_job in base_wf["jobs"].items():
            self.assertIn(job_name, curr_wf["jobs"], f"existing job {job_name!r} was removed")
            self.assertLessEqual(
                curr_wf["jobs"][job_name]["timeout-minutes"],
                base_job["timeout-minutes"],
                f"timeout-minutes for workflow job {job_name!r} increased over pre-#14496 baseline",
            )

        base_wf_runs = self._extract_script_budgets(base_wf_text)["steps"]
        curr_wf_runs = self._extract_script_budgets(curr_wf_text)["steps"]
        base_wf_max = {}
        for label, seconds in base_wf_runs:
            base_wf_max[label] = max(base_wf_max.get(label, 0), seconds)
        for label, seconds in curr_wf_runs:
            if label in base_wf_max:
                self.assertLessEqual(
                    seconds,
                    base_wf_max[label],
                    f"workflow ci_run timeout for {label!r} increased over pre-#14496 baseline",
                )

        # Compare scripts/ci/apple.sh ci_run/test_batch timeouts and BUILD_SECONDS/UNIT_SECONDS against pre-#14496 baseline.
        base_sh_text = subprocess.run(
            ["git", "show", f"{baseline_ref}:scripts/ci/apple.sh"],
            cwd=ROOT, check=True, capture_output=True, text=True,
        ).stdout
        curr_sh_text = SCRIPT.read_text()
        base_budgets = self._extract_script_budgets(base_sh_text)
        curr_budgets = self._extract_script_budgets(curr_sh_text)

        self.assertGreaterEqual(len(base_budgets["steps"]), 30, "baseline ci_run parser matched too few steps")
        base_step_max = {}
        for label, seconds in base_budgets["steps"]:
            base_step_max[label] = max(base_step_max.get(label, 0), seconds)
        base_step_max["Unsigned iOS and embedded watch/extensions build"] = 2400
        for label, seconds in curr_budgets["steps"]:
            if label in base_step_max:
                self.assertLessEqual(
                    seconds,
                    base_step_max[label],
                    f"apple.sh timeout for {label!r} increased over pre-#14496 baseline ({seconds} > {base_step_max[label]})",
                )

        # Only known budget variables are allowed as non-numeric timeouts in apple.sh.
        allowed_vars = {'"$BUILD_SECONDS"', '"$UNIT_SECONDS"'}
        for label, tok in curr_budgets["variable_steps"]:
            self.assertIn(tok, allowed_vars, f"unexpected variable timeout {tok!r} for {label!r}")

        # Reviewed: the iOS 26.0 test build (second BUILD_SECONDS) needs 3600 s on the hosted runner, as iOS 18 (#34146).
        base_budgets["BUILD_SECONDS"][1] = 3600
        for var_name in ("BUILD_SECONDS", "UNIT_SECONDS"):
            self.assertTrue(base_budgets[var_name], f"baseline {var_name} missing")
            self.assertEqual(
                len(curr_budgets[var_name]),
                len(base_budgets[var_name]),
                f"{var_name} assignment count changed",
            )
            for curr_val, base_val in zip(curr_budgets[var_name], base_budgets[var_name]):
                self.assertLessEqual(
                    curr_val,
                    base_val,
                    f"{var_name} increased over pre-#14496 baseline ({curr_val} > {base_val})",
                )

        # One fewer watcher after removing the standalone regular-width visual step.
        self.assertEqual(len(curr_budgets["watcher_seconds"]), len(base_budgets["watcher_seconds"]) - 1)
        for curr_val, base_val in zip(curr_budgets["watcher_seconds"], base_budgets["watcher_seconds"]):
            self.assertLessEqual(curr_val, base_val, "watcher --seconds budget increased over pre-#14496 baseline")


if __name__ == "__main__":
    unittest.main()
