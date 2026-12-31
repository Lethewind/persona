"""The offline simulator graph retains the real test host and only reachable targets."""

from copy import deepcopy
import json
import os
from pathlib import Path
import plistlib
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / 'scripts/ci/apple_offline_project.py'
sys.path.insert(0, str(ROOT / 'scripts/ci'))
import apple_offline_project

# What a built checkout keeps under apple/ besides its sources (#19107): Xcode's DerivedData in apple/build (gigabytes
# after one build), SwiftPM's .build, the Rust core's XCFramework in Packages/PersonaCore/build, test results and caches.
# xcodegen needs none of it; staged with the sources, it filled a Mac's disk. The project files are left out as before.
STAGING_IGNORE = shutil.ignore_patterns('*.xcodeproj', 'Config.xcconfig', 'build', '.build', 'DerivedData',
                                        '*.xcresult', 'xcuserdata', '__pycache__')
# What staged apple/ may weigh: its tracked files are tens of megabytes, so past this build output came along under a
# name STAGING_IGNORE does not know yet.
STAGING_LIMIT = 512 * 1024 * 1024


def staged_weight(source, ignore=STAGING_IGNORE):
    """The bytes copytree(source, …, ignore=ignore) would copy, and the heaviest top-level entries, heaviest first."""
    source = Path(source)
    by_entry = {}
    for directory, names, files in os.walk(source):
        skipped = ignore(directory, [*names, *files])
        names[:] = [name for name in names if name not in skipped]
        for name in files:
            if name in skipped:
                continue
            path = Path(directory) / name
            top = path.relative_to(source).parts[0]
            by_entry[top] = by_entry.get(top, 0) + path.stat().st_size
    return sum(by_entry.values()), sorted(by_entry.items(), key=lambda entry: -entry[1])[:5]


def stage_apple(destination, source=ROOT / 'apple', limit=STAGING_LIMIT):
    """Copies source to destination without build output, after checking what it would copy is no more than limit."""
    total, heaviest = staged_weight(source)
    if total > limit:
        listed = ', '.join(f'{name} {size >> 20} MB' for name, size in heaviest)
        raise AssertionError(f'staging {source} would copy {total >> 20} MB (limit {limit >> 20} MB): {listed}; '
                             'leave the build output out in STAGING_IGNORE')
    shutil.copytree(source, destination, ignore=STAGING_IGNORE)


def project_objects(project):
    data = subprocess.check_output(['plutil', '-convert', 'json', '-o', '-', str(project / 'project.pbxproj')],
                                   text=True, timeout=30)
    return json.loads(data)['objects']


def compiled_sources(objects, target):
    native = next(obj for obj in objects.values() if obj['isa'] == 'PBXNativeTarget' and obj['name'] == target)
    phase = next(objects[ref] for ref in native['buildPhases'] if objects[ref]['isa'] == 'PBXSourcesBuildPhase')
    return [objects[objects[ref]['fileRef']]['path'] for ref in phase['files']]


class AppleOfflineProjectTests(unittest.TestCase):
    def setUp(self):
        self.base = yaml.safe_load((ROOT / 'apple/project.yml').read_text())
        self.project = deepcopy(self.base)
        self.project.pop('include')
        modules = yaml.safe_load((ROOT / 'apple/modules.yml').read_text())['targets']['Persona']
        self.module_sources = modules['sources']
        self.project['targets']['Persona']['sources'] = [
            *self.module_sources, *self.project['targets']['Persona']['sources'],
        ]
        self.project['targets']['Persona']['settings']['base']['SWIFT_ACTIVE_COMPILATION_CONDITIONS'] = \
            modules['settings']['base']['SWIFT_ACTIVE_COMPILATION_CONDITIONS']
        self.project['schemes'] = {name: self.base['schemes'][name] for name in (
            'Persona', 'PersonaOfflineUnitTests', 'PersonaWatch', 'PersonaVision')}
        self.project['targets']['Persona']['dependencies'] = [
            {'target': 'PersonaWatch'}, {'target': 'PersonaShare'},
            *self.project['targets']['Persona']['dependencies'],
        ]
        self.result = apple_offline_project.filtered(self.project)

    def test_real_host_dependencies_survive_but_watch_and_share_do_not(self):
        dependencies = self.result['targets']['Persona']['dependencies']
        self.assertEqual(self.result['targets']['Persona']['sources'],
                         self.project['targets']['Persona']['sources'])
        self.assertEqual(self.result['targets']['Persona']['sources'][:len(self.module_sources)],
                         self.module_sources)
        self.assertEqual(self.result['targets']['Persona']['settings'],
                         self.project['targets']['Persona']['settings'])
        expected = self.project['targets']['Persona']['dependencies'][2:]
        self.assertEqual(dependencies, expected)
        self.assertIn({'target': 'PersonaWidgets'}, dependencies)
        self.assertIn({'target': 'PersonaNotify'}, dependencies)
        self.assertIn({'package': 'PersonaTerminalVT'}, dependencies)
        for target in ('Persona', 'PersonaTests', 'PersonaWidgets'):
            self.assertIn({'package': 'PersonaClientInfo'}, self.result['targets'][target]['dependencies'])
        self.assertEqual(set(self.result['targets']), {
            'Persona', 'PersonaTests', 'PersonaWidgets', 'PersonaNotify',
        })
        self.assertEqual(set(self.result['schemes']), {'PersonaOfflineUnitTests'})
        self.assertEqual(self.result['schemes']['PersonaOfflineUnitTests'],
                         self.project['schemes']['PersonaOfflineUnitTests'])
        for name in ('PersonaWatch', 'PersonaWatchWidgets', 'PersonaShare', 'PersonaUITests'):
            self.assertNotIn(name, self.result['targets'])
            self.assertNotIn(name, dependencies)

    def test_app_core_is_linked_only_by_the_hosts_and_hosted_tests(self):
        for project, expected in ((self.base, {'Persona', 'PersonaVision', 'PersonaTests'}),
                                  (self.result, {'Persona', 'PersonaTests'})):
            self.assertEqual(project['packages']['PersonaAppCore'], {'path': 'Packages/PersonaAppCore'})
            linked = {name for name, target in project['targets'].items()
                      if any(d.get('package') == 'PersonaAppCore' for d in target.get('dependencies', []))}
            self.assertEqual(linked, expected)

    def test_only_hosts_rendering_fields_and_charts_link_settings(self):
        for project, hosts in ((self.base, {'Persona', 'PersonaVision'}), (self.result, {'Persona'})):
            self.assertEqual(project['packages']['PersonaSettings'], {'path': 'Packages/PersonaSettings'})
            linked = {name for name, target in project['targets'].items()
                      if any(d.get('package') == 'PersonaSettings' for d in target.get('dependencies', []))}
            self.assertEqual(linked, hosts)
            for host in hosts:
                self.assertIn({'package': 'PersonaWire', 'product': 'PersonaExtensionWire'},
                              project['targets'][host]['dependencies'], host)

    def test_only_composer_hosts_link_persona_chat(self):
        for project, expected in ((self.base, {'Persona', 'PersonaVision'}), (self.result, {'Persona'})):
            self.assertEqual(project['packages']['PersonaChat'], {'path': 'Packages/PersonaChat'})
            consumers = {name for name, target in project['targets'].items()
                         if any(d.get('package') == 'PersonaChat' for d in target.get('dependencies', []))}
            self.assertEqual(consumers, expected)

    def test_assistant_logic_is_linked_only_by_its_hosts_and_tests(self):
        for project, expected in ((self.base, {'Persona', 'PersonaVision', 'PersonaTests'}),
                                  (self.result, {'Persona', 'PersonaTests'})):
            self.assertEqual(project['packages']['PersonaAssistant'], {'path': 'Packages/PersonaAssistant'})
            linked = {name for name, target in project['targets'].items()
                      if any(dep.get('package') == 'PersonaAssistant' for dep in target.get('dependencies', []))}
            self.assertEqual(linked, expected)

    def test_test_host_and_loader_are_canonical(self):
        tests = self.result['targets']['PersonaTests']
        self.assertEqual(tests, self.base['targets']['PersonaTests'])
        self.assertIn({'target': 'Persona'}, tests['dependencies'])
        self.assertIn({'package': 'PersonaTerminalVT'}, tests['dependencies'])
        self.assertEqual(tests['settings']['base']['TEST_HOST'], '$(BUILT_PRODUCTS_DIR)/Persona.app/Persona')
        self.assertEqual(tests['settings']['base']['BUNDLE_LOADER'], '$(TEST_HOST)')
        self.assertEqual(self.result['packages'], self.project['packages'])

    def test_host_or_selection_changes_fail_closed(self):
        changed = deepcopy(self.project)
        changed['targets']['PersonaTests']['settings']['base']['TEST_HOST'] = 'another.app/Another'
        with self.assertRaisesRegex(ValueError, 'bundle loader'):
            apple_offline_project.filtered(changed)
        changed = deepcopy(self.project)
        changed['targets']['PersonaTests']['dependencies'] = []
        with self.assertRaisesRegex(ValueError, 'host dependency'):
            apple_offline_project.filtered(changed)
        changed = deepcopy(self.project)
        changed['schemes']['PersonaOfflineUnitTests']['test']['targets'] = []
        with self.assertRaisesRegex(ValueError, 'test selection'):
            apple_offline_project.filtered(changed)
        changed = deepcopy(self.project)
        changed['schemes']['PersonaOfflineUnitTests']['build']['targets']['Persona'] = 'none'
        with self.assertRaisesRegex(ValueError, 'build must retain'):
            apple_offline_project.filtered(changed)

    def test_retained_sources_dependencies_and_packages_fail_closed(self):
        cases = {
            'Widgets host dependency': lambda project: project['targets']['Persona']['dependencies'].remove(
                {'target': 'PersonaWidgets'}),
            'Notify host dependency': lambda project: project['targets']['Persona']['dependencies'].remove(
                {'target': 'PersonaNotify'}),
            'test sources': lambda project: project['targets']['PersonaTests'].__setitem__('sources', []),
            'test source path': lambda project: project['targets']['PersonaTests']['sources'][0].__setitem__(
                'path', 'PersonaTests/TypeScaleTests.swift'),
            'test source excludes': lambda project: project['targets']['PersonaTests']['sources'][0]['excludes'].append(
                'TypeScale*'),
            'chat host dependency': lambda project: project['targets']['Persona']['dependencies'].remove(
                {'package': 'PersonaChat'}),
            'host package dependency': lambda project: project['targets']['Persona']['dependencies'].remove(
                {'package': 'PersonaCore'}),
            'settings package dependency': lambda project: project['targets']['Persona']['dependencies'].remove(
                {'package': 'PersonaSettings'}),
            'test package dependency': lambda project: project['targets']['PersonaTests']['dependencies'].remove(
                {'package': 'PersonaCore', 'product': 'PersonaCoreTestSupport'}),
            'package declaration': lambda project: project['packages']['MarkdownUI'].__setitem__('from', '1.0.0'),
            'host sources': lambda project: project['targets']['Persona'].__setitem__('sources', []),
            'module compilation conditions': lambda project: project['targets']['Persona']['settings']['base'].pop(
                'SWIFT_ACTIVE_COMPILATION_CONDITIONS'),
            'test assertions': lambda project: project['schemes']['PersonaOfflineUnitTests']['test'].__setitem__(
                'gatherCoverageData', False),
        }
        for name, mutate in cases.items():
            with self.subTest(name=name):
                changed = deepcopy(self.project)
                mutate(changed)
                with self.assertRaisesRegex(ValueError, 'canonical'):
                    apple_offline_project.filtered(changed)

    def test_cli_refuses_to_materialize_a_reduced_test_graph(self):
        changed = deepcopy(self.project)
        changed['targets']['PersonaTests']['sources'] = []
        with tempfile.TemporaryDirectory() as directory:
            dump, output = Path(directory) / 'dump.json', Path(directory) / 'offline.json'
            dump.write_text(json.dumps(changed))
            generated = subprocess.run([sys.executable, '-I', str(SCRIPT), str(dump), str(output)],
                                       capture_output=True, text=True, timeout=30)
            self.assertNotEqual(generated.returncode, 0)
            self.assertIn('canonical', generated.stderr)
            self.assertFalse(output.exists())

    def test_cli_preserves_target_graph_in_the_generated_json(self):
        with tempfile.TemporaryDirectory() as directory:
            dump, output = Path(directory) / 'dump.json', Path(directory) / 'offline.json'
            dump.write_text(json.dumps(self.project))
            subprocess.run([sys.executable, '-I', str(SCRIPT), str(dump), str(output)],
                           check=True, capture_output=True, text=True, timeout=30)
            self.assertEqual(json.loads(output.read_text()), self.result)

    def test_focused_profile_retains_every_executed_suite_and_shared_helper(self):
        focused = apple_offline_project.filtered(self.project, profile='focused')
        sources = focused['targets']['PersonaTests']['sources']
        self.assertEqual(len(sources), 1)
        self.assertEqual(sources[0], {
            'path': 'PersonaTests',
            'includes': list(apple_offline_project.FOCUSED_FILES),
        })
        self.assertEqual(set(sources[0]['includes']), {
            'FakeHub.swift',
            'LauncherModelChoiceTests.swift', 'OmpNewAgentTests.swift', 'PageSearchableTests.swift',
            'PaseoPermissionModesTests.swift', 'PaseoProvidersTests.swift', 'StarredMessagesTests.swift',
            'TypeScaleTests.swift',
        })
        self.assertNotIn('AssistantHTMLCardTests.swift', sources[0]['includes'])
        self.assertNotIn('AssistantHTMLSecurityTests.swift', sources[0]['includes'])
        unchanged = deepcopy(focused)
        unchanged['targets']['PersonaTests']['sources'] = self.base['targets']['PersonaTests']['sources']
        self.assertEqual(unchanged, self.result)
        # A new selected-suite declaration must be paired with a reviewed source
        # entry, not silently omitted from the compiled fixture.
        root = ROOT / 'apple/PersonaTests'
        for name, suites in apple_offline_project.FOCUSED_SUITES.items():
            self.assertTrue((root / name).is_file())
            source = (root / name).read_text()
            for suite in suites:
                self.assertRegex(source, rf'\b(class|struct|enum|actor)\s+{suite}\b')

    def test_ipad_diagnostic_profile_also_compiles_its_later_html_batches(self):
        diagnostic = apple_offline_project.filtered(self.project, profile='ipad-diagnostic')
        focused = apple_offline_project.filtered(self.project, profile='focused')
        includes = diagnostic['targets']['PersonaTests']['sources'][0]['includes']
        self.assertEqual(includes, [
            *focused['targets']['PersonaTests']['sources'][0]['includes'],
            'AssistantHTMLCardTests.swift', 'AssistantHTMLSecurityTests.swift',
        ])
        for suite in ('AssistantHTMLCardTests', 'AssistantHTMLSecurityTests'):
            self.assertIn(f'struct {suite}', (ROOT / f'apple/PersonaTests/{suite}.swift').read_text())
        with self.assertRaisesRegex(ValueError, 'unknown offline test source profile'):
            apple_offline_project.filtered(self.project, profile='ios')

    def test_terminal_feed_profile_changes_only_the_test_source_membership(self):
        terminal = apple_offline_project.filtered(self.project, profile='terminal-feed')
        tests = terminal['targets']['PersonaTests']
        self.assertEqual(tests['sources'], [{'path': 'PersonaTests', 'includes': ['TerminalGridTests.swift']}])
        tests['sources'] = self.base['targets']['PersonaTests']['sources']
        self.assertEqual(terminal, self.result)

    def test_terminal_feed_profile_requires_the_source_and_suite(self):
        with tempfile.TemporaryDirectory() as directory:
            with self.assertRaisesRegex(ValueError, 'TerminalGridTests.swift is missing'):
                apple_offline_project.filtered(self.project, profile='terminal-feed', source_root=directory)
            (Path(directory) / 'TerminalGridTests.swift').write_text('struct TerminalGridTests {}\n')
            with self.assertRaisesRegex(ValueError, 'TerminalFeedTests is missing from TerminalGridTests.swift'):
                apple_offline_project.filtered(self.project, profile='terminal-feed', source_root=directory)

    def test_focused_sources_fail_closed_when_a_suite_or_helper_drifts(self):
        root = ROOT / 'apple/PersonaTests'
        with tempfile.TemporaryDirectory() as directory:
            with self.assertRaisesRegex(ValueError, 'missing'):
                apple_offline_project.focused_sources(self.project, source_root=directory)
            staged = Path(directory) / 'staged'
            shutil.copytree(root, staged)
            suite = staged / 'TypeScaleTests.swift'
            original = suite.read_text()
            suite.write_text(original.replace('struct TypeScaleTests', 'struct MovedTypeScaleTests'))
            with self.assertRaisesRegex(ValueError, 'TypeScaleTests'):
                apple_offline_project.focused_sources(self.project, source_root=staged)
            suite.unlink()
            with self.assertRaisesRegex(ValueError, 'TypeScaleTests.swift is missing'):
                apple_offline_project.focused_sources(self.project, source_root=staged)
            self.assertTrue(apple_offline_project.focused_sources(self.project, source_root=root))
        # Keep the real fixture immutable; malformed profiles and moved suites
        # are diagnosed before any reduced Xcode project can be materialized.
        self.assertIn('final class FakeHub', (root / 'FakeHub.swift').read_text())
        self.assertIn('let hub = FakeHub()', (root / 'StarredMessagesTests.swift').read_text())

    def test_cli_materializes_the_selected_source_profile(self):
        with tempfile.TemporaryDirectory() as directory:
            dump = Path(directory) / 'dump.json'
            dump.write_text(json.dumps(self.project))
            for profile in ('focused', 'ipad-diagnostic', 'terminal-feed'):
                with self.subTest(profile=profile):
                    output = Path(directory) / f'{profile}.json'
                    subprocess.run([sys.executable, '-I', str(SCRIPT), str(dump), str(output), '--profile', profile],
                                   check=True, capture_output=True, text=True, timeout=30)
                    self.assertEqual(json.loads(output.read_text()),
                                     apple_offline_project.filtered(self.project, profile=profile))

    def test_staging_leaves_build_output_behind_and_stops_past_its_limit(self):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory) / 'apple'
            for path, size in (('Persona/App.swift', 10), ('project.yml', 5), ('Persona.xcodeproj/project.pbxproj', 7),
                               ('Config.xcconfig', 3), ('build/DerivedData/Build/Persona.o', 4000),
                               ('build/dev/PersonaDev.xcodeproj/project.pbxproj', 9),
                               ('Packages/PersonaCore/build/PersonaCoreC.xcframework/Info.plist', 900),
                               ('Packages/PersonaSSH/.build/debug.yaml', 800), ('DerivedData/info.plist', 700),
                               ('PersonaTests/__pycache__/x.pyc', 600), ('PersonaTests/Fake.swift', 20),
                               ('Run.xcresult/Info.plist', 500), ('Persona.xcworkspace/xcuserdata/me.plist', 400)):
                (source / path).parent.mkdir(parents=True, exist_ok=True)
                (source / path).write_bytes(b'x' * size)
            total, heaviest = staged_weight(source)
            self.assertEqual(total, 10 + 5 + 20)
            self.assertEqual(heaviest, [('PersonaTests', 20), ('Persona', 10), ('project.yml', 5)])
            staged = Path(directory) / 'staged'
            stage_apple(staged, source=source)
            self.assertEqual(sorted(p.relative_to(staged).as_posix() for p in staged.rglob('*') if p.is_file()),
                             ['Persona/App.swift', 'PersonaTests/Fake.swift', 'project.yml'])
            with self.assertRaisesRegex(AssertionError, r'would copy 0 MB \(limit 0 MB\): PersonaTests 0 MB'):
                stage_apple(Path(directory) / 'again', source=source, limit=34)
            self.assertFalse((Path(directory) / 'again').exists(), 'it copied before it checked')
        # The real tree, built or not, stays far under the limit once its build output is left out.
        self.assertLess(staged_weight(ROOT / 'apple')[0], STAGING_LIMIT)

    @unittest.skipUnless(shutil.which('xcodegen'), 'needs xcodegen')
    def test_xcodegen_materializes_only_the_real_host_and_its_two_extensions(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            stage_apple(root / 'source/apple')
            (root / 'source/apple/Config.xcconfig').write_text('')
            # Exercise the XcodeGen header preparation without staging binaries or running a native build.
            framework = root / 'source/apple/Packages/PersonaTerminalVT/build/PersonaTerminalVTC.xcframework'
            vt_headers = framework / 'ios-arm64-simulator/Headers'
            vt_headers.mkdir(parents=True)
            (framework / 'Info.plist').write_bytes(plistlib.dumps({
                'AvailableLibraries': [{'LibraryIdentifier': 'ios-arm64-simulator', 'HeadersPath': 'Headers'}],
            }))
            (vt_headers / 'persona_terminal_vt.h').write_text('')
            (vt_headers / 'module.modulemap').write_text('module PersonaTerminalVTC {}\n')
            environment = dict(os.environ, USER='fixture', PERSONA_CONFIG=str(root / 'config.json'))
            whole = root / 'whole.json'
            with whole.open('w') as output:
                subprocess.run(['xcodegen', 'dump', '--spec', str(root / 'source/apple/project.yml'),
                                '--type', 'json'], env=environment, check=True, stderr=subprocess.PIPE,
                               text=True, timeout=60, stdout=output)
            spec = root / 'offline.json'
            original = json.loads(whole.read_text())
            self.assertGreaterEqual(set(original['targets']), {
                'Persona', 'PersonaTests', 'PersonaWidgets', 'PersonaNotify', 'PersonaWatch',
                'PersonaWatchWidgets', 'PersonaShare', 'PersonaVision', 'PersonaUITests',
            })
            self.assertEqual(original['targets']['Persona']['dependencies'][:2], [
                {'target': 'PersonaWatch'}, {'target': 'PersonaShare'},
            ])
            self.assertEqual(original['schemes']['Persona']['build']['targets'], {
                'Persona': 'all', 'PersonaTests': ['test'], 'PersonaUITests': ['test'],
            })
            subprocess.run([sys.executable, '-I', str(SCRIPT), str(whole), str(spec)],
                           env=environment, check=True, capture_output=True, text=True, timeout=30)
            generate_offline = ['xcodegen', 'generate', '--spec', str(spec), '--project-root',
                                str(root / 'source/apple'), '--project', str(root / 'source/apple')]
            generated = subprocess.run(generate_offline,
                                      env=environment, capture_output=True, text=True, timeout=60)
            self.assertEqual(generated.returncode, 0, generated.stdout + generated.stderr)
            self.assertTrue((vt_headers / 'PersonaTerminalVTC/persona_terminal_vt.h').is_file())
            self.assertTrue((vt_headers / 'PersonaTerminalVTC/module.modulemap').is_file())
            self.assertFalse((vt_headers / 'module.modulemap').exists())
            project = root / 'source/apple/PersonaOfflineUnitTests.xcodeproj'
            pbx = (project / 'project.pbxproj').read_text()
            native = pbx.split('/* Begin PBXNativeTarget section */', 1)[1].split(
                '/* End PBXNativeTarget section */', 1)[0]
            targets = re.findall(r'/\* (Persona\w*) \*/ = \{\n\s*isa = PBXNativeTarget;', native)
            self.assertEqual(sorted(targets), ['Persona', 'PersonaNotify', 'PersonaTests', 'PersonaWidgets'])
            self.assertNotIn('ComposerBannerCoordinator.swift', pbx)
            self.assertNotIn('ComposerBannerCoordinatorTests.swift', pbx)
            copy = pbx.split('/* Begin PBXCopyFilesBuildPhase section */', 1)[1].split(
                '/* End PBXCopyFilesBuildPhase section */', 1)[0]
            for required in ('PersonaWidgets', 'PersonaNotify'):
                self.assertIn(required, copy)
            for excluded in ('PersonaWatch', 'PersonaShare'):
                self.assertNotIn(excluded, copy)
            self.assertIn('TEST_HOST = "$(BUILT_PRODUCTS_DIR)/Persona.app/Persona";', pbx)
            self.assertIn('BUNDLE_LOADER = "$(TEST_HOST)";', pbx)
            objects = project_objects(project)
            host = {Path(source).name for source in compiled_sources(objects, 'Persona')}
            for name in ('ExtensionChartV17', 'ExtensionComponents', 'DataChart'):
                self.assertIn(f'{name}.swift', host)
            self.assertNotIn('ExtensionChartGeometry.swift', host)
            tests = {Path(source).name for source in compiled_sources(objects, 'PersonaTests')}
            self.assertIn('DataChartSelectionTests.swift', tests)
            self.assertNotIn('ExtensionChartGeometryTests.swift', tests)
            scheme = (project / 'xcshareddata/xcschemes/PersonaOfflineUnitTests.xcscheme').read_text()
            self.assertIn('BuildableName = "Persona.app"', scheme)
            self.assertIn('BuildableName = "PersonaTests.xctest"', scheme)
            self.assertNotIn('PersonaWatch', scheme)
            self.assertNotIn('PersonaUITests', scheme)
            subprocess.run([sys.executable, '-I', str(SCRIPT), str(whole), str(spec), '--profile', 'terminal-feed',
                            '--source-root', str(root / 'source/apple/PersonaTests')],
                           env=environment, check=True, capture_output=True, text=True, timeout=30)
            generated_terminal = subprocess.run(generate_offline, env=environment, capture_output=True,
                                                text=True, timeout=60)
            self.assertEqual(generated_terminal.returncode, 0, generated_terminal.stdout + generated_terminal.stderr)
            objects = project_objects(project)
            self.assertEqual(compiled_sources(objects, 'PersonaTests'), ['TerminalGridTests.swift'])
            chat_hosts = sorted(obj['name'] for obj in objects.values() if obj['isa'] == 'PBXNativeTarget'
                                for ref in obj.get('packageProductDependencies', [])
                                if objects[ref].get('productName') == 'PersonaChat')
            self.assertEqual(chat_hosts, ['Persona'])
            whole_project = root / 'source/apple/Persona.xcodeproj'
            generated_whole = subprocess.run(['xcodegen', 'generate', '--spec',
                                              str(root / 'source/apple/project.yml'), '--project-root',
                                              str(root / 'source/apple'), '--project', str(root / 'source/apple')],
                                             env=environment, capture_output=True, text=True, timeout=60)
            self.assertEqual(generated_whole.returncode, 0, generated_whole.stdout + generated_whole.stderr)
            whole_pbx = (whole_project / 'project.pbxproj').read_text()
            whole_native = whole_pbx.split('/* Begin PBXNativeTarget section */', 1)[1].split(
                '/* End PBXNativeTarget section */', 1)[0]
            whole_targets = re.findall(r'/\* (Persona\w*) \*/ = \{\n\s*isa = PBXNativeTarget;',
                                       whole_native)
            self.assertGreaterEqual(set(whole_targets), {
                'Persona', 'PersonaTests', 'PersonaWidgets', 'PersonaNotify', 'PersonaWatch',
                'PersonaWatchWidgets', 'PersonaShare', 'PersonaVision', 'PersonaUITests',
            })
            whole_copy = whole_pbx.split('/* Begin PBXCopyFilesBuildPhase section */', 1)[1].split(
                '/* End PBXCopyFilesBuildPhase section */', 1)[0]
            for required in ('PersonaWatch', 'PersonaShare', 'PersonaWidgets', 'PersonaNotify'):
                self.assertIn(required, whole_copy)


if __name__ == '__main__':
    unittest.main()
