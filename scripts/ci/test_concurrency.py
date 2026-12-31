import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'test'))  # scripts/test/, for fake_exe
import fake_exe  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
REPO = "${{ github.repository }}"
BRANCH = "${{ github.ref_name }}"
FULL = "${{ inputs.full }}"
CI_LANE = "${{ inputs.lanes }}"
CI_KEY = (
    "${{ github.event_name == 'pull_request' && format('pr-{0}', github.event.pull_request.number)"
    " || (github.event_name == 'push' && format('push-{0}', github.ref_name)"
    " || format('{0}-{1}-{2}', github.ref_name, inputs.full, inputs.lanes)) }}"
)
APPLE_LANE = "${{ inputs.lane || 'ios' }}"
# The vision lane runs one UI journey per dispatch (#19877); each journey is its own group.
# server-test.yml's compile-only runs (tests: false) are a group of their own (#28208).
SERVER_TESTS = "${{ !inputs.tests && '-build' || '' }}"
VISION_JOURNEY = "${{ inputs.lane == 'vision' && format('-{0}', inputs.vision_journey || 'pairing') || '' }}"


def workflow(filename):
    return yaml.load((ROOT / '.github/workflows' / filename).read_text(), Loader=yaml.BaseLoader)


def group(filename, repo='example/project', branch='main', full='true', lanes='auto', lane='ios', journey='pairing',
          tests='true', event='workflow_dispatch', pr_number='42'):
    template = workflow(filename)['concurrency']['group']
    if event == 'pull_request':
        ci_key = f'pr-{pr_number}'
    elif event == 'push':
        ci_key = f'push-{branch}'
    else:
        ci_key = f'{branch}-{full}-{lanes}'
    return (template.replace(REPO, repo).replace(CI_KEY, ci_key).replace(BRANCH, branch).replace(FULL, full)
            .replace(CI_LANE, lanes).replace(VISION_JOURNEY, '-' + journey if lane == 'vision' else '')
            .replace(APPLE_LANE, lane).replace(SERVER_TESTS, '' if tests == 'true' else '-build'))


class ConcurrencyTests(unittest.TestCase):
    def test_all_manual_entry_points_cancel_same_branch_lane_not_same_commit_key(self):
        for filename, prefix in [('ci.yml', 'ci'), ('apple-test.yml', 'apple'),
                                 ('server-test.yml', 'server'), ('android-test.yml', 'android'),
                                 ('scripts-tests.yml', 'scripts'), ('web-ui-e2e.yml', 'web-ui-e2e')]:
            with self.subTest(filename=filename):
                config = workflow(filename)['concurrency']
                if filename == 'ci.yml':
                    self.assertEqual(config['cancel-in-progress'], "${{ github.event_name != 'push' }}")
                else:
                    self.assertEqual(config['cancel-in-progress'], 'true')
                self.assertTrue(config['group'].startswith(prefix + '-'))
                self.assertIn(REPO, config['group'])
                self.assertIn('github.ref_name', config['group'])
                self.assertNotIn('github.sha', config['group'])
                self.assertNotIn('github.run_id', config['group'])
                self.assertNotIn('${{', group(filename))
                self.assertNotEqual(group(filename, repo='example/project'), group(filename, repo='another/project'))
                self.assertNotEqual(group(filename, branch='main'), group(filename, branch='feature'))

    def test_lanes_and_caller_groups_remain_independent(self):
        self.assertNotEqual(group('ci.yml', full='false', lanes='server'),
                            group('ci.yml', full='false', lanes='android'))
        self.assertNotEqual(group('ci.yml', full='true', lanes='auto'),
                            group('ci.yml', full='false', lanes='auto'))
        self.assertNotEqual(group('ci.yml', event='pull_request', pr_number='10'),
                            group('ci.yml', event='pull_request', pr_number='11'))
        self.assertNotEqual(group('ci.yml', event='push', branch='main'),
                            group('ci.yml', event='workflow_dispatch', branch='main'))
        self.assertNotEqual(group('ci.yml', event='pull_request', pr_number='10'),
                            group('ci.yml', event='push', branch='main'))
        self.assertNotEqual(group('apple-test.yml', lane='ios'), group('apple-test.yml', lane='macos'))
        self.assertNotEqual(group('apple-test.yml', lane='vision', journey='pairing'),
                            group('apple-test.yml', lane='vision', journey='navigation'))
        self.assertEqual(group('apple-test.yml', lane='ios', journey='pairing'),
                         group('apple-test.yml', lane='ios', journey='navigation'))
        self.assertNotEqual(group('ci.yml', lanes='apple'), group('apple-test.yml', lane='ios'))
        # A compile-only server run never cancels one with the test shards, nor the other way round.
        self.assertNotEqual(group('server-test.yml', tests='true'), group('server-test.yml', tests='false'))
        # Stable file prefixes deduplicate direct/reusable lane dispatches without
        # reusing the caller's github.workflow group, which would cancel the caller.
        for filename in ('apple-test.yml', 'server-test.yml', 'android-test.yml', 'scripts-tests.yml'):
            self.assertNotIn('github.workflow', workflow(filename)['concurrency']['group'])
        self.assertEqual(set(workflow('ci.yml')['on']), {'pull_request', 'push', 'workflow_dispatch'})
        self.assertIn('workflow_call', workflow('apple-test.yml')['on'])
        self.assertIn('workflow_dispatch', workflow('apple-test.yml')['on'])

    def test_web_matrix_shards_full_and_core_only_suites(self):
        jobs = workflow('web-test.yml')['jobs']
        self.assertIn('build', jobs)
        self.assertEqual(jobs['build']['env']['PERSONA_WEB_MODE'], 'build-only')
        self.assertEqual(jobs['build']['env']['PERSONA_TYPECHECK_JOBS'], '8')
        self.assertEqual(jobs['build']['env']['PERSONA_WEB_LINT_CONCURRENCY'], '6')
        build_steps = jobs['build']['steps']
        restore_tsc = next(s for s in build_steps if s.get('name') == 'Restore Web TypeScript incremental cache')
        self.assertEqual(restore_tsc['with']['path'], 'web/node_modules/.cache/tsc')
        self.assertIn('web-tsc-v1-', restore_tsc['with']['key'])
        save_tsc = next(s for s in build_steps if s.get('name') == 'Save Web TypeScript incremental cache')
        self.assertIn("github.ref == 'refs/heads/main'", save_tsc['if'])
        self.assertIn("github.event_name == 'push'", save_tsc['if'])
        job = jobs['web']
        self.assertIn('strategy', job)
        strategy = job['strategy']
        self.assertEqual(int(strategy['max-parallel']), 20)
        self.assertEqual(strategy['fail-fast'], 'false')
        self.assertEqual(strategy['matrix']['shard'], [f'{i}/20' for i in range(1, 21)])
        self.assertEqual(job['env']['PERSONA_WEB_TEST_SHARD'], '${{ matrix.shard }}')
        self.assertEqual(job['env']['PERSONA_WEB_SKIP_BUILD_ON_SHARD'], '1')

    def test_heavy_matrices_keep_all_shards_with_bounded_parallelism(self):
        for filename, job, maximum, size in [('server-test.yml', 'server', 8, 8),
                                              ('android-test.yml', 'android', 23, 23),
                                              ('scripts-tests.yml', 'scripts', 8, 8),
                                              ('runtimes-test.yml', 'runtimes', 6, 6)]:
            with self.subTest(filename=filename):
                strategy = workflow(filename)['jobs'][job]['strategy']
                self.assertEqual(int(strategy['max-parallel']), maximum)
                self.assertEqual(strategy['fail-fast'], 'false')
                self.assertEqual(len(next(iter(strategy['matrix'].values()))), size)
        runtimes_entries = workflow('runtimes-test.yml')['jobs']['runtimes']['strategy']['matrix']['include']
        self.assertEqual(
            [entry['shard'] for entry in runtimes_entries],
            ['antigravity-1', 'antigravity-2', 'antigravity-3', 'opencode-1', 'opencode-2', 'sdk-and-integrations'],
        )
        for entry in runtimes_entries:
            if entry['shard'].startswith('antigravity-'):
                self.assertLessEqual(int(entry['test_concurrency']), 3)
        server_build = workflow('server-test.yml')['jobs']['build']['strategy']
        self.assertEqual(int(server_build['max-parallel']), 45)
        self.assertEqual(server_build['fail-fast'], 'false')

    def test_core_workflow_saves_cargo_cache_on_main_push_and_dispatch(self):
        steps = workflow('core-test.yml')['jobs']['core']['steps']
        save = next(step for step in steps if step.get('name') == 'Save Cargo caches')
        cond = save['if']
        self.assertIn("github.event_name == 'workflow_dispatch'", cond)
        self.assertIn("github.event_name == 'push'", cond)
        self.assertIn("github.ref == 'refs/heads/main'", cond)
        self.assertIn("steps.cargo-cache.outputs.cache-hit != 'true'", cond)

    def test_no_linux_workflows_remain_on_ubuntu_latest(self):
        # Container smoke/publish jobs in release.yml intentionally stay on ubuntu-latest (#50648) for DinD/QEMU binfmt.
        allowed = {'release.yml:smoke', 'release.yml:publish'}
        remaining = []
        for path in sorted((ROOT / '.github/workflows').glob('*.yml')):
            data = yaml.load(path.read_text(), Loader=yaml.BaseLoader)
            for job_name, job in (data.get('jobs') or {}).items():
                if job.get('runs-on') == 'ubuntu-latest':
                    remaining.append(f'{path.name}:{job_name}')
                matrix = (job.get('strategy') or {}).get('matrix') or {}
                for entry in matrix.get('include') or []:
                    if isinstance(entry, dict) and 'ubuntu-latest' in entry.values():
                        remaining.append(f'{path.name}:{job_name}:matrix')
                if 'ubuntu-latest' in (matrix.get('os') or []):
                    remaining.append(f'{path.name}:{job_name}:matrix.os')
        self.assertEqual([item for item in remaining if item not in allowed], [])

    def test_scripts_sh_runs_shared_checks_on_unsharded_and_shard_zero_only(self):
        with tempfile.TemporaryDirectory(prefix='persona-scripts-sh-') as tmp:
            root = Path(tmp)
            (root / 'scripts/ci').mkdir(parents=True)
            (root / 'scripts/release').mkdir(parents=True)
            (root / 'scripts/extensions').mkdir(parents=True)
            (root / 'browser-extension/test').mkdir(parents=True)
            (root / 'bin').mkdir()
            for name in ('scripts.sh', 'common.sh', 'run.py'):
                shutil.copyfile(ROOT / 'scripts/ci' / name, root / 'scripts/ci' / name)
            for rel in (
                'scripts/release/site_language_check.sh',
                'scripts/release/publish.sh',
                'scripts/extensions/package.sh',
            ):
                (root / rel).write_text('#!/usr/bin/env bash\nexit 0\n')
            (root / 'browser-extension/test/sample.test.mjs').write_text('')
            log = root / 'cmd-log.txt'
            fake_exe.write(root / 'bin/node', '#!/usr/bin/env bash\nprintf \'node %s\\n\' "$*" >> "$MOCK_CMD_LOG"\n')
            fake_exe.write(root / 'bin/actionlint', '#!/usr/bin/env bash\nprintf \'actionlint\\n\' >> "$MOCK_CMD_LOG"\n')
            fake_exe.write(
                root / 'bin/python3',
                '#!/usr/bin/env bash\n'
                'if [[ "$1" == */run.py ]]; then\n'
                '  exec ' + sys.executable + ' "$@"\n'
                'fi\n'
                'printf \'python3 %s\\n\' "$*" >> "$MOCK_CMD_LOG"\n',
            )
            base_env = dict(
                os.environ,
                MOCK_CMD_LOG=str(log),
                PATH=str(root / 'bin') + os.pathsep + os.environ.get('PATH', ''),
            )
            base_env.pop('CI_PYTHON_SHARD_INDEX', None)
            base_env.pop('CI_PYTHON_SHARD_COUNT', None)

            group_a = (
                'node scripts/test/pr_needs_issue_test.mjs',
                'python3 scripts/i18n/apple_l10n.py check',
                'actionlint',
                'node --test site/worker.test.mjs site/releases.test.mjs site/i18n.test.mjs site/home-layout.test.mjs',
                'node --test browser-extension/test/sample.test.mjs',
            )
            group_b = (
                'python3 scripts/app/android_i18n_check.py',
                'python3 scripts/app/android_token_baseline.py',
                'python3 scripts/app/android_motion_baseline.py',
                'python3 scripts/app/android_slot_order.py',
                'python3 scripts/app/android_compose_budget.py',
                'python3 scripts/app/android_nested_throwables.py',
            )
            for shard, count, expect_a, expect_b in (
                (None, None, True, True),
                ('0', '1', True, True),
                ('0', '8', True, False),
                ('1', '8', False, True),
                ('2', '8', False, False),
                ('7', '8', False, False),
            ):
                with self.subTest(shard=shard, count=count):
                    log.unlink(missing_ok=True)
                    env = dict(base_env)
                    if shard is not None:
                        env['CI_PYTHON_SHARD_INDEX'] = shard
                        env['CI_PYTHON_SHARD_COUNT'] = count
                    proc = subprocess.run(
                        [host_bash.bash(), str(root / 'scripts/ci/scripts.sh')],
                        cwd=root,
                        env=env,
                        capture_output=True,
                        text=True,
                        timeout=30,
                    )
                    self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                    calls = [line.replace(str(root) + '/', '') for line in log.read_text().splitlines()]
                    self.assertIn('python3 scripts/ci/python-tests.py', calls)
                    for shared_cmd in group_a:
                        self.assertEqual(shared_cmd in calls, expect_a, (shard, shared_cmd, calls))
                    for shared_cmd in group_b:
                        self.assertEqual(shared_cmd in calls, expect_b, (shard, shared_cmd, calls))

    def test_web_sh_runs_shared_checks_on_unsharded_and_balances_across_first_three_shards(self):
        with tempfile.TemporaryDirectory(prefix='persona-web-sh-') as tmp:
            root = Path(tmp)
            (root / 'scripts/ci').mkdir(parents=True)
            (root / 'web').mkdir()
            (root / 'bin').mkdir()
            for name in ('web.sh', 'common.sh', 'run.py'):
                shutil.copyfile(ROOT / 'scripts/ci' / name, root / 'scripts/ci' / name)
            log = root / 'npm-log.txt'
            fake_exe.write(root / 'bin/npm', '#!/usr/bin/env bash\nprintf \'%s\\n\' "$*" >> "$MOCK_NPM_LOG"\n')
            fake_exe.write(root / 'bin/node', '#!/usr/bin/env bash\nprintf \'node %s\\n\' "$*" >> "$MOCK_NPM_LOG"\n')
            base_env = dict(
                os.environ,
                MOCK_NPM_LOG=str(log),
                PATH=str(root / 'bin') + os.pathsep + os.environ.get('PATH', ''),
            )
            base_env.pop('PERSONA_WEB_TEST_SHARD', None)

            cases = (
                (None, True, True, True),
                ('1/1', True, True, True),
                ('1/2', True, True, False),
                ('2/2', False, False, True),
                ('1/12', False, True, False),
                ('2/12', False, False, True),
                ('3/12', True, False, False),
                ('4/12', False, False, False),
                ('12/12', False, False, False),
            )
            for shard, expect_lint, expect_build, expect_core_build in cases:
                with self.subTest(shard=shard):
                    log.unlink(missing_ok=True)
                    env = dict(base_env)
                    if shard is not None:
                        env['PERSONA_WEB_TEST_SHARD'] = shard
                    proc = subprocess.run(
                        [host_bash.bash(), str(root / 'scripts/ci/web.sh')],
                        cwd=root,
                        env=env,
                        capture_output=True,
                        text=True,
                        timeout=30,
                    )
                    self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                    calls = log.read_text().splitlines()
                    self.assertEqual(calls[0], 'ci --no-audit --no-fund')
                    self.assertTrue(any(c == 'test' or c.startswith('test -- ') for c in calls), (shard, calls))
                    self.assertTrue(any(c == 'run test:core-only' or c.startswith('run test:core-only -- ') for c in calls), (shard, calls))
                    self.assertEqual('run lint' in calls, expect_lint, (shard, calls))
                    self.assertEqual('run typecheck' in calls, expect_build, (shard, 'run typecheck', calls))
                    if expect_build:
                        if shard in (None, '1/1'):
                            self.assertIn('run build', calls, (shard, calls))
                        else:
                            self.assertIn('run prebuild', calls, (shard, calls))
                            self.assertIn('node scripts/heap.mjs vite build', calls, (shard, calls))
                            self.assertIn('node scripts/build-subapps.mjs', calls, (shard, calls))
                    else:
                        self.assertNotIn('run build', calls, (shard, calls))
                        self.assertNotIn('run prebuild', calls, (shard, calls))
                    self.assertEqual('run build:core-only' in calls, expect_core_build, (shard, calls))


    def test_web_sh_reuses_preinstalled_node_modules_when_signaled(self):
        with tempfile.TemporaryDirectory(prefix='persona-web-sh-cached-') as tmp:
            root = Path(tmp)
            (root / 'scripts/ci').mkdir(parents=True)
            (root / 'web/node_modules/.bin').mkdir(parents=True)
            (root / 'web/node_modules/vitest').mkdir(parents=True)
            (root / 'web/node_modules/vitest/vitest.mjs').write_text('')
            (root / 'bin').mkdir()
            for name in ('web.sh', 'common.sh', 'run.py'):
                shutil.copyfile(ROOT / 'scripts/ci' / name, root / 'scripts/ci' / name)
            log = root / 'npm-log.txt'
            fake_exe.write(root / 'bin/npm', '#!/usr/bin/env bash\nprintf \'%s\\n\' "$*" >> "$MOCK_NPM_LOG"\n')
            env = dict(
                os.environ,
                MOCK_NPM_LOG=str(log),
                PATH=str(root / 'bin') + os.pathsep + os.environ.get('PATH', ''),
                PERSONA_WEB_TEST_SHARD='4/12',
                CI_WEB_NODE_MODULES_READY='1',
            )
            proc = subprocess.run(
                [host_bash.bash(), str(root / 'scripts/ci/web.sh')],
                cwd=root,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            calls = log.read_text().splitlines()
            self.assertEqual(calls, ['test', 'run test:core-only'])

            # Dedicated build-only mode runs typecheck + prebuild + vite build + subapps + core-only build, no tests.
            log.unlink(missing_ok=True)
            fake_exe.write(root / 'bin/node', '#!/usr/bin/env bash\nprintf \'node %s\\n\' "$*" >> "$MOCK_NPM_LOG"\n')
            build_env = dict(env, PERSONA_WEB_MODE='build-only')
            build_env.pop('PERSONA_WEB_TEST_SHARD', None)
            proc = subprocess.run(
                [host_bash.bash(), str(root / 'scripts/ci/web.sh')],
                cwd=root,
                env=build_env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            build_calls = log.read_text().splitlines()
            self.assertIn('run lint', build_calls)
            self.assertIn('run typecheck', build_calls)
            self.assertIn('run prebuild', build_calls)
            self.assertIn('node scripts/heap.mjs vite build', build_calls)
            self.assertIn('node scripts/build-subapps.mjs', build_calls)
            self.assertIn('run build:core-only', build_calls)
            self.assertNotIn('test', build_calls)
            self.assertNotIn('run test:core-only', build_calls)

    def test_desktop_linux_reuses_shared_caches_for_web_bundle(self):
        desktop_wf = workflow('desktop-test.yml')
        linux_steps = desktop_wf['jobs']['linux']['steps']
        node_step = next(s for s in linux_steps if str(s.get('uses', '')).startswith('actions/setup-node@'))
        self.assertIn('desktop/package-lock.json', node_step['with']['cache-dependency-path'])
        self.assertIn('web/package-lock.json', node_step['with']['cache-dependency-path'])
        go_step = next(s for s in linux_steps if str(s.get('uses', '')).startswith('actions/setup-go@'))
        self.assertEqual(go_step['with'].get('cache'), 'false')
        restore_keys = [s['with']['key'] for s in linux_steps if s.get('uses') == 'actions/cache/restore@v4']
        self.assertTrue(any('server-go-mod-v2-' in k for k in restore_keys), restore_keys)
        self.assertTrue(any('web-node-modules-v1-' in k for k in restore_keys), restore_keys)
        desktop_step = next(s for s in linux_steps if s.get('name') == 'Desktop checks')
        self.assertEqual(desktop_step['run'], 'scripts/ci/desktop.sh')
        web_step = next(s for s in linux_steps if s.get('name') == 'Build the web client for the desktop smoke')
        self.assertEqual(web_step['run'], 'scripts/ci/desktop-web.sh')
        self.assertIn('CI_WEB_NODE_MODULES_READY', web_step['env'])
        upload_dist = next(
            s for s in linux_steps
            if str(s.get('uses', '')).startswith('actions/upload-artifact@')
            and s.get('with', {}).get('name') == 'persona-desktop-web-dist'
        )
        self.assertIn('!inputs.linux_only', upload_dist['if'])

    def test_desktop_web_sh_reuses_preinstalled_node_modules_and_builds_bundle_directly(self):
        with tempfile.TemporaryDirectory(prefix='persona-desktop-web-sh-') as tmp:
            root = Path(tmp)
            (root / 'scripts/ci').mkdir(parents=True)
            (root / 'web/node_modules/.bin').mkdir(parents=True)
            (root / 'web/node_modules/vite/bin').mkdir(parents=True)
            (root / 'web/node_modules/vite/bin/vite.js').write_text('')
            (root / 'bin').mkdir()
            for name in ('desktop-web.sh', 'common.sh', 'run.py'):
                shutil.copyfile(ROOT / 'scripts/ci' / name, root / 'scripts/ci' / name)
            log = root / 'calls.txt'
            fake_exe.write(root / 'bin/npm', '#!/usr/bin/env bash\nprintf \'npm %s\\n\' "$*" >> "$MOCK_LOG"\n')
            fake_exe.write(root / 'bin/node', '#!/usr/bin/env bash\nprintf \'node %s\\n\' "$*" >> "$MOCK_LOG"\n')
            base_env = dict(
                os.environ,
                MOCK_LOG=str(log),
                PATH=str(root / 'bin') + os.pathsep + os.environ.get('PATH', ''),
            )

            # With CI_WEB_NODE_MODULES_READY=1 and vite present, npm ci is skipped and only prebuild + vite + subapps run.
            proc = subprocess.run(
                [host_bash.bash(), str(root / 'scripts/ci/desktop-web.sh')],
                cwd=root,
                env=dict(base_env, CI_WEB_NODE_MODULES_READY='1'),
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            calls = log.read_text().splitlines()
            self.assertEqual(
                calls,
                [
                    'npm run prebuild',
                    'npm exec -c node scripts/heap.mjs vite build',
                    'npm exec -c node scripts/build-subapps.mjs',
                ],
            )

            # Without CI_WEB_NODE_MODULES_READY=1 (e.g. cache miss or local run), npm ci runs first.
            log.unlink(missing_ok=True)
            proc = subprocess.run(
                [host_bash.bash(), str(root / 'scripts/ci/desktop-web.sh')],
                cwd=root,
                env=base_env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            calls = log.read_text().splitlines()
            self.assertEqual(
                calls,
                [
                    'npm --prefix web ci --no-audit --no-fund',
                    'npm run prebuild',
                    'npm exec -c node scripts/heap.mjs vite build',
                    'npm exec -c node scripts/build-subapps.mjs',
                ],
            )

            # First-screen budget warning fallback still passes when all required bundle files exist.
            log.unlink(missing_ok=True)
            (root / 'web/dist/pake').mkdir(parents=True)
            (root / 'web/dist/assets').mkdir(parents=True)
            (root / 'web/dist/index.html').write_text('<html/>')
            (root / 'web/dist/sw.js').write_text('self')
            (root / 'web/dist/pake/client.wasm').write_bytes(b'wasm')
            (root / 'web/dist/assets/main-abc.js').write_text('main')
            fake_exe.write(
                root / 'bin/npm',
                '#!/usr/bin/env bash\n'
                'printf \'npm %s\\n\' "$*" >> "$MOCK_LOG"\n'
                'if [[ "$*" == *"vite build"* ]]; then\n'
                '  echo "error during build:"\n'
                '  echo "the ja first screen is over its budget of 480000 B (ja 480100 B; over by 100 B)"\n'
                '  exit 1\n'
                'fi\n',
            )
            proc = subprocess.run(
                [host_bash.bash(), str(root / 'scripts/ci/desktop-web.sh')],
                cwd=root,
                env=dict(base_env, CI_WEB_NODE_MODULES_READY='1'),
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertIn('::warning title=Web first-screen budget::', proc.stdout)
            self.assertIn('desktop-web: PASS with a warning:', proc.stdout)


if __name__ == '__main__':
    unittest.main()
