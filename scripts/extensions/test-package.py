#!/usr/bin/env python3
"""Regression test for scripts/extensions/package.sh: macOS/editor junk already in an extension's source tree must
never land in the package tarball (issue #99). A small declarative extension (no runtime, so no Go toolchain needed)
is staged in a temp directory with copies of the packaging scripts; ._* AppleDouble files, .DS_Store and a
__pycache__ directory are planted under skills/ and assistant/, and the built tarball is inspected.

Run: python3 -I scripts/extensions/test-package.py
"""
import base64
import hashlib
import importlib.util
import json
import os
import pathlib
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

REPO = pathlib.Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "scripts"))
import host_bash  # noqa: E402
_spec = importlib.util.spec_from_file_location('manifest', pathlib.Path(__file__).with_name('manifest.py'))
manifest = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(manifest)
_cf_spec = importlib.util.spec_from_file_location('config_form', pathlib.Path(__file__).with_name('config_form.py'))
config_form = importlib.util.module_from_spec(_cf_spec)
_cf_spec.loader.exec_module(config_form)
_cat_spec = importlib.util.spec_from_file_location('catalog', pathlib.Path(__file__).with_name('catalog.py'))
catalog = importlib.util.module_from_spec(_cat_spec)
_cat_spec.loader.exec_module(catalog)

EXT_ID = 'starter-kit'
# Junk planted in the source tree: every basename here must be filtered out by scripts/package.sh.
JUNK = [
    'skills/._SKILL.md',
    'skills/.DS_Store',
    'skills/weekly-review/._SKILL.md',
    'skills/weekly-review/__pycache__/mod.pyc',
    'assistant/.DS_Store',
    'assistant/._answer-style.md',
    'assets/.DS_Store',
    'assets/._icon.png',
    'l10n/._en.json',
]
# Real files that must still ship despite the exclusions.
KEEP = [
    'skills/weekly-review/SKILL.md',
    'assistant/answer-style.md',
    'l10n/en.json',
]
# Names that look like junk but must NOT be matched by the basename patterns (no prefix/glob over-reach).
NEAR_MISS = [
    'skills/weekly-review/my._keep',
    'skills/.DS_Store.bak',
    'skills/__pycache__old/note.txt',
]


# Independent oracle for tar members: written from the issue text, not from manifest.is_junk, so a shared
# pattern bug cannot make both the exclusion and its test green together.
def _is_junk_entry(part):
    return part == '.DS_Store' or part == '__pycache__' or part.startswith('._')


class PackageJunkTests(unittest.TestCase):
    def setUp(self):
        self.tmp = pathlib.Path(tempfile.mkdtemp())
        (self.tmp / 'scripts' / 'extensions').mkdir(parents=True)
        (self.tmp / 'extensions').mkdir()
        # package.sh invokes manifest.py, which shares version validation with catalog.py.
        for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
            shutil.copy2(REPO / 'scripts' / 'extensions' / name, self.tmp / 'scripts' / 'extensions' / name)
        shutil.copytree(REPO / 'extensions' / EXT_ID, self.tmp / 'extensions' / EXT_ID)
        ext = self.tmp / 'extensions' / EXT_ID
        (ext / 'l10n').mkdir()
        (ext / 'l10n/en.json').write_text(json.dumps({'name': 'Starter kit'}))
        for rel in JUNK + NEAR_MISS:
            p = ext / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(b'junk')
        self.addCleanup(shutil.rmtree, self.tmp)

    def test_junk_planted_in_source_never_lands_in_tarball(self):
        r = subprocess.run([host_bash.bash(), 'scripts/extensions/package.sh', EXT_ID], cwd=self.tmp,
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr + r.stdout)
        version = json.loads((self.tmp / 'extensions' / EXT_ID / manifest.NEW).read_text())['version']
        tarball = self.tmp / 'dist' / ('%s-%s.tar.gz' % (EXT_ID, version))
        self.assertTrue(tarball.is_file())
        with tarfile.open(tarball, 'r:gz') as t:
            names = t.getnames()
            with t.extractfile(f'{EXT_ID}/l10n/en.json') as translation:
                self.assertEqual(json.load(translation), {'name': 'Starter kit'})
        # No path component is a junk name: catches files and excluded directories at every depth.
        for n in names:
            for part in n.split('/'):
                self.assertFalse(_is_junk_entry(part), 'junk entry in tarball: %s' % n)
        members = {n.split('/', 1)[1] for n in names if '/' in n}
        for rel in KEEP + NEAR_MISS + ['persona-extension.json', 'persona-plugin.json']:
            self.assertIn(rel, members)
        # The junk really was in the source tree, so the tar flags did the filtering (not an empty fixture).
        for rel in JUNK:
            self.assertTrue((self.tmp / 'extensions' / EXT_ID / rel).is_file(), rel)


class MontereyPackageTests(unittest.TestCase):
    def test_darwin_hook_manager_and_worker_use_a_monterey_toolchain(self):
        with tempfile.TemporaryDirectory() as work:
            root = pathlib.Path(work)
            (root / 'scripts' / 'extensions').mkdir(parents=True)
            for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
                shutil.copy2(REPO / 'scripts' / 'extensions' / name, root / 'scripts' / 'extensions' / name)
            for extension in ('agent-bypass-allow', 'ats'):
                with self.subTest(extension=extension):
                    src = root / 'extensions' / extension
                    src.mkdir(parents=True)
                    shutil.copy2(REPO / 'extensions' / extension / 'go.mod', src / 'go.mod')
                    (src / 'main.go').write_text('package main\n\nfunc main() {}\n')
                    m = json.loads((REPO / 'extensions' / extension / manifest.NEW).read_text())
                    command = {platform: path for platform, path in m['runtime']['command'].items()
                               if platform.startswith('darwin-')}
                    self.assertEqual(set(command), {'darwin-amd64', 'darwin-arm64'})
                    m['runtime']['command'] = command
                    m['node']['command'] = command
                    (src / manifest.NEW).write_text(json.dumps(m))
                    r = subprocess.run([host_bash.bash(), 'scripts/extensions/package.sh', extension], cwd=root,
                                       capture_output=True, text=True, timeout=300)
                    self.assertEqual(r.returncode, 0, r.stderr + r.stdout)
                    archive = root / 'dist' / f"{extension}-{m['version']}.tar.gz"
                    with tarfile.open(archive, 'r:gz') as package:
                        for path in command.values():
                            binary = root / pathlib.Path(path).name
                            binary.write_bytes(package.extractfile(f'{extension}/{path}').read())
                            version = subprocess.check_output(['go', 'version', str(binary)], text=True)
                            self.assertRegex(version, r'\bgo1\.26\.\d+\b')


class LooksPackageTests(unittest.TestCase):
    """A looks extension's package holds every avatar and status-dot image its manifest names, under looks/."""

    def test_custom_looks_package_has_every_referenced_image(self):
        tmp = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp)
        (tmp / 'scripts' / 'extensions').mkdir(parents=True)
        for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
            shutil.copy2(REPO / 'scripts' / 'extensions' / name, tmp / 'scripts' / 'extensions' / name)
        shutil.copytree(REPO / 'extensions' / 'custom-looks', tmp / 'extensions' / 'custom-looks')
        r = subprocess.run([host_bash.bash(), 'scripts/extensions/package.sh', 'custom-looks'], cwd=tmp, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr + r.stdout)
        m = json.loads((tmp / 'extensions' / 'custom-looks' / manifest.NEW).read_text())
        wanted = {p for _, p, _ in manifest.referenced(m)}
        self.assertEqual(len(wanted - {m.get('icon')}), 54)  # six looks, four avatar sizes and five dot states each
        with tarfile.open(tmp / 'dist' / ('custom-looks-%s.tar.gz' % m['version']), 'r:gz') as t:
            files = {n.name.split('/', 1)[1] for n in t.getmembers() if n.isfile()}
        self.assertLessEqual(wanted, files)
        self.assertFalse([f for f in files if not f.startswith(('looks/', 'assets/')) and f not in (manifest.NEW, manifest.OLD)])


class SkillProgramsPackageTests(unittest.TestCase):
    """A skill's programs (contributes.skills[].programs, nwverse/persona#16265): one Go build per platform the
    manifest names, at the package path it gives, from the module's cmd/<name> when there is one, its root otherwise."""

    TOOL_ID = 'skill-tool'
    PROGRAMS = {'tool': {'linux-amd64': 'bin/tool-linux-amd64', 'windows-amd64': 'bin/tool-windows-amd64.exe'}}

    def package(self, programs, cmd=False):
        tmp = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp)
        (tmp / 'scripts' / 'extensions').mkdir(parents=True)
        for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
            shutil.copy2(REPO / 'scripts' / 'extensions' / name, tmp / 'scripts' / 'extensions' / name)
        src = tmp / 'extensions' / self.TOOL_ID
        (src / 'skills' / 'tool').mkdir(parents=True)
        (src / 'skills' / 'tool' / 'SKILL.md').write_text('---\nname: tool\ndescription: Synthetic.\n---\nRun bin/tool.\n')
        (src / 'go.mod').write_text('module github.com/nwverse/persona-extensions/extensions/%s\n\ngo 1.22\n' % self.TOOL_ID)
        main = 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println(%s) }\n'
        (src / 'main.go').write_text(main % '"root"')
        if cmd:
            (src / 'cmd' / 'tool').mkdir(parents=True)
            (src / 'cmd' / 'tool' / 'main.go').write_text(main % '"cmd"')
        skill = {'id': 'tool', 'dir': 'skills/tool', 'agents': True}
        if programs:
            skill['programs'] = programs
        m = {'manifest_version': 1, 'id': self.TOOL_ID, 'name': 'Skill tool', 'version': '1.0.0', 'publisher': 'nwverse',
             'engines': {'persona': '>=202612021428'}, 'contributes': {'skills': [skill]}}
        (src / manifest.NEW).write_text(json.dumps(m))
        r = subprocess.run([host_bash.bash(), 'scripts/extensions/package.sh', self.TOOL_ID], cwd=tmp, capture_output=True, text=True,
                           timeout=300)
        self.assertEqual(r.returncode, 0, r.stderr + r.stdout)
        tarball = tmp / 'dist' / ('%s-1.0.0.tar.gz' % self.TOOL_ID)
        out = {}
        with tarfile.open(tarball, 'r:gz') as t:
            for member in t.getmembers():
                rel = member.name.split('/', 1)[1] if '/' in member.name else ''
                out[rel] = (member, t.extractfile(member).read() if member.isfile() else None)
        return tmp, out

    def test_each_named_platform_is_built_at_its_path(self):
        tmp, members = self.package(self.PROGRAMS)
        self.assertEqual(sorted(p for p, (m, _) in members.items() if p.startswith('bin/') and m.isfile()),
                         ['bin/tool-linux-amd64', 'bin/tool-windows-amd64.exe'])
        for path in self.PROGRAMS['tool'].values():
            member, _ = members[path]
            self.assertTrue(member.isfile(), path)
            self.assertTrue(member.mode & 0o111, '%s is not executable: %o' % (path, member.mode))
        self.assertTrue(members['bin/tool-linux-amd64'][1].startswith(b'\x7fELF'))
        windows = members['bin/tool-windows-amd64.exe'][1]
        self.assertTrue(windows.startswith(b'MZ'))
        self.assertEqual(windows[int.from_bytes(windows[0x3c:0x40], 'little'):][:4], b'PE\x00\x00')
        self.assertIn('skills/tool/SKILL.md', members)
        self.assertEqual(self.run_linux(tmp, members), 'root')

    def test_a_cmd_package_named_for_the_program_is_built(self):
        tmp, members = self.package(self.PROGRAMS, cmd=True)
        self.assertEqual(self.run_linux(tmp, members), 'cmd')

    def test_no_programs_no_bin(self):
        _, members = self.package(None)
        self.assertFalse([p for p in members if p == 'bin' or p.startswith('bin/')], sorted(members))
        self.assertIn('skills/tool/SKILL.md', members)

    def run_linux(self, tmp, members):
        if (platform.system(), platform.machine()) not in (('Linux', 'x86_64'), ('Linux', 'amd64')):
            self.skipTest('runs the linux-amd64 build')
        binary = tmp / 'tool-linux-amd64'
        binary.write_bytes(members['bin/tool-linux-amd64'][1])
        binary.chmod(0o755)
        return subprocess.check_output([str(binary)], text=True, timeout=30).strip()


def _assert_pre_section_strict_schema(schema):
    """Independent pre-section strict form check matching Persona Hub before nwverse/persona#14833."""
    if not schema:
        return
    allowed_describing = {'type', 'title', 'description', 'default', 'x-confirm'}
    allowed_by_type = {
        'string': {'enum', 'oneOf', 'format', 'x-os', 'pattern', 'minLength', 'maxLength'},
        'integer': {'enum', 'oneOf', 'minimum', 'maximum'},
        'number': {'enum', 'oneOf', 'minimum', 'maximum'},
        'boolean': set(),
        'array': {'items', 'minItems', 'maxItems', 'uniqueItems'},
        'object': {'properties', 'required'},
    }

    def walk(node, path):
        props = node.get('properties') or {}
        for name, spec in props.items():
            t = spec.get('type')
            if t not in allowed_by_type:
                raise ValueError('%s%s: unsupported type %r' % (path, name, t))
            unknown = set(spec) - allowed_describing - allowed_by_type[t]
            if unknown:
                raise ValueError('%s%s: unknown pre-section keys %r' % (path, name, sorted(unknown)))
            if t == 'object':
                walk(spec, path + name + '.')
            elif t == 'array' and isinstance(spec.get('items'), dict):
                item = spec['items']
                item_unknown = set(item) - allowed_describing - allowed_by_type.get(item.get('type'), set())
                if item_unknown:
                    raise ValueError('%s%s.items: unknown pre-section keys %r' % (path, name, sorted(item_unknown)))

    walk(schema, '')


class PreSectionHubCompatibilityTests(unittest.TestCase):
    """Check the published LarkX compatibility manifest and both names of the current package manifest."""

    def test_larkx_package_and_catalog_entry_pass_pre_section_strict_schema(self):
        tmp = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp)
        (tmp / 'scripts' / 'extensions').mkdir(parents=True)
        for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
            shutil.copy2(REPO / 'scripts' / 'extensions' / name, tmp / 'scripts' / 'extensions' / name)
        shutil.copytree(REPO / 'extensions' / 'larkx', tmp / 'extensions' / 'larkx')
        r = subprocess.run([host_bash.bash(), 'scripts/extensions/package.sh', 'larkx'], cwd=tmp, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr + r.stdout)

        source = json.loads((tmp / 'extensions' / 'larkx' / manifest.NEW).read_text())
        catalog_manifest = catalog.source_entry(source)['manifest']
        tarball = tmp / 'dist' / ('larkx-%s.tar.gz' % source['version'])
        with tarfile.open(tarball, 'r:gz') as t:
            ext_manifest = json.loads(t.extractfile('larkx/persona-extension.json').read().decode('utf-8'))
            legacy_manifest = json.loads(t.extractfile('larkx/persona-plugin.json').read().decode('utf-8'))

        self.assertEqual(ext_manifest, catalog_manifest)
        self.assertEqual(legacy_manifest, ext_manifest)
        if catalog.CATALOG.exists():
            _, market = catalog.verified()
            previous = next(entry for entry in market['extensions'] if entry['manifest']['id'] == 'larkx')
            catalog.check_source_release(ext_manifest, previous)
            previous_manifest = previous['manifest']
            compatibility = [previous_manifest]
            if not catalog.needs_fallback(ext_manifest, previous):
                compatibility.extend((ext_manifest, legacy_manifest))
        else:
            # The signed market index is generated during release and intentionally not tracked in the monorepo.
            # There is no previous published manifest to exercise the pre-section fallback against.
            config_form.check(ext_manifest)
            self.skipTest("signed market catalog is absent; no previous LarkX release to compare")
        for item in compatibility:
            config_form.check(item, allow_section=False)
            _assert_pre_section_strict_schema(item['configuration'])

        # Sanity check: injecting section into a copy is caught by both pre-section checks.
        with_section = json.loads(json.dumps(previous_manifest))
        with_section['configuration']['properties']['region']['section'] = 'connection'
        config_form.check(with_section)
        with self.assertRaises(config_form.Refused):
            config_form.check(with_section, allow_section=False)
        with self.assertRaises(ValueError):
            _assert_pre_section_strict_schema(with_section['configuration'])


class WebBundlePackageTests(unittest.TestCase):
    """Deterministic web/static/<id>/ and web/privileged/<id>/ packaging, per-file SHA-256 manifests, and safety checks."""

    EXT_ID = 'web-demo'
    TINY_PNG = (
        b'\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01'
        b'\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\nIDATx\x9cc\x00\x01'
        b'\x00\x00\x05\x00\x01\r\n-\xb4\x00\x00\x00\x00IEND\xaeB`\x82'
    )

    def _stage_ext(self):
        tmp = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp)
        (tmp / 'scripts' / 'extensions').mkdir(parents=True)
        for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
            shutil.copy2(REPO / 'scripts' / 'extensions' / name, tmp / 'scripts' / 'extensions' / name)
        src = tmp / 'extensions' / self.EXT_ID
        (src / 'assets').mkdir(parents=True)
        (src / 'assets' / 'marker.txt').write_text('keep-assets-untouched\n')
        m = {
            'manifest_version': 1,
            'id': self.EXT_ID,
            'name': 'Web Demo',
            'version': '1.0.0',
            'publisher': 'nwverse',
            'engines': {'persona': '>=202612021428'},
            'contributes': {'ui': [
                {'id': self.EXT_ID, 'title': 'Fallback', 'placement': 'nav_page'},
            ]},
        }
        (src / manifest.NEW).write_text(json.dumps(m))
        return tmp, src

    def _run_package(self, tmp):
        return subprocess.run(
            [host_bash.bash(), 'scripts/extensions/package.sh', self.EXT_ID],
            cwd=tmp,
            capture_output=True,
            text=True,
            timeout=120,
        )

    def _declare_bundle(self, src, bundle, clients=('web',)):
        path = src / manifest.NEW
        m = json.loads(path.read_bytes())
        files = []
        for file in sorted(p for p in bundle.rglob('*') if p.is_file()):
            raw = file.read_bytes()
            files.append({
                'path': file.relative_to(bundle).as_posix(),
                'sha256': hashlib.sha256(raw).hexdigest(),
                'bytes': len(raw),
            })
        m['contributes']['ui'].append({
            'id': bundle.name,
            'title': bundle.name.title(),
            'placement': 'nav_page',
            'clients': list(clients),
            'fallback_ui': self.EXT_ID,
            'web_bundle': {'tier': bundle.parent.name, 'entry': 'index.html', 'files': files},
        })
        path.write_text(json.dumps(m))

    def test_packages_exactly_the_static_and_privileged_files_in_the_extension_manifest(self):
        tmp, src = self._stage_ext()
        b64_png = base64.b64encode(self.TINY_PNG).decode('ascii')

        static_dir = src / 'web' / 'static' / 'board'
        static_dir.mkdir(parents=True)
        (static_dir / 'assets').mkdir()
        (static_dir / 'assets/tile.png').write_bytes(self.TINY_PNG)
        (static_dir / 'index.html').write_text(
            '<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="styles.css">'
            '<img src="assets/tile.png"><script src="app.js"></script>'
        )
        (static_dir / 'styles.css').write_text('body { margin: 0; color: #fff; }\n')
        (static_dir / 'app.js').write_text(
            f'const inline = "data:image/png;base64,{b64_png}";\n'
            'const tile = "./assets/tile.png";\n'
        )

        priv_dir = src / 'web' / 'privileged' / 'inspector'
        priv_dir.mkdir(parents=True)
        (priv_dir / 'index.html').write_text('<!doctype html><meta charset="utf-8"><script src="panel.js"></script>')
        (priv_dir / 'panel.js').write_text('const state = { ready: true };\n')
        self._declare_bundle(src, static_dir)
        self._declare_bundle(src, priv_dir)

        r = self._run_package(tmp)
        self.assertEqual(r.returncode, 0, r.stderr + r.stdout)

        tarball = tmp / 'dist' / f'{self.EXT_ID}-1.0.0.tar.gz'
        with tarfile.open(tarball, 'r:gz') as t:
            members = {
                n.name.split('/', 1)[1]: t.extractfile(n).read()
                for n in t.getmembers()
                if n.isfile() and '/' in n.name
            }

        # Assets directory stays completely untouched and free of web bundle files.
        self.assertEqual(
            sorted(k for k in members if k.startswith('assets/')),
            ['assets/marker.txt'],
        )
        self.assertEqual(members[manifest.OLD], members[manifest.NEW])
        packaged = json.loads(members[manifest.NEW])
        self.assertEqual(packaged, json.loads((src / manifest.NEW).read_bytes()))
        expected = {
            'board': ('static', ['app.js', 'assets/tile.png', 'index.html', 'styles.css']),
            'inspector': ('privileged', ['index.html', 'panel.js']),
        }
        for item in packaged['contributes']['ui'][1:]:
            tier, paths = expected[item['id']]
            prefix = f"web/{tier}/{item['id']}/"
            bundle = item['web_bundle']
            self.assertEqual(bundle['tier'], tier)
            self.assertEqual(bundle['entry'], 'index.html')
            self.assertEqual([f['path'] for f in bundle['files']], paths)
            self.assertEqual(sorted(n for n in members if n.startswith(prefix)), [prefix + p for p in paths])
            for entry in bundle['files']:
                raw = members[prefix + entry['path']]
                self.assertEqual(entry['bytes'], len(raw))
                self.assertEqual(entry['sha256'], hashlib.sha256(raw).hexdigest())

    def test_rejects_symlinks_cross_layer_and_forbidden_patterns(self):
        cases = [
            ('symlink', lambda d: os.symlink(d / 'index.html', d / 'link.js'), 'symlink'),
            ('cross-layer traversal', lambda d: (d / 'app.js').write_text('const p = "../other/x.js";\n'), 'cross-layer'),
            ('assets reference', lambda d: (d / 'app.js').write_text('const p = "/assets/icon.png";\n'), 'cross-layer'),
            ('remote url', lambda d: (d / 'index.html').write_text('<script src="https://example.invalid/a.js"></script>'), 'remote URL'),
            ('eval', lambda d: (d / 'app.js').write_text('eval("1+1");\n'), 'eval()'),
            ('form element', lambda d: (d / 'index.html').write_text('<form><button>Go</button></form>'), '<form>'),
            ('password input', lambda d: (d / 'index.html').write_text('<input type="password" />'), 'password'),
            ('canvas drawImage', lambda d: (d / 'app.js').write_text('ctx.drawImage(img, 0, 0);\n'), 'drawImage'),
            ('sync layout read', lambda d: (d / 'app.js').write_text('const r = el.getBoundingClientRect();\n'), 'synchronous layout'),
            ('svg data uri', lambda d: (d / 'app.js').write_text('const u = "data:image/svg+xml;base64,PHN2Zz4=";\n'), 'unverified data URI'),
        ]
        for label, mutate, expected_err in cases:
            with self.subTest(case=label):
                tmp, src = self._stage_ext()
                bundle = src / 'web' / 'static' / 'sample'
                bundle.mkdir(parents=True)
                (bundle / 'index.html').write_text('<!doctype html><meta charset="utf-8"><script src="app.js"></script>')
                (bundle / 'app.js').write_text('const ok = true;\n')
                self._declare_bundle(src, bundle)
                mutate(bundle)
                r = self._run_package(tmp)
                self.assertNotEqual(r.returncode, 0, f'{label} unexpectedly passed')
                self.assertIn(expected_err, r.stderr + r.stdout)

    def test_rejects_drift_between_declarations_and_files(self):
        for case, message in (
            ('undeclared', 'without any web_bundle declaration'),
            ('missing directory', 'missing declared bundle directories'),
            ('extra directory', 'undeclared bundle'),
            ('sidecar', 'unregistered file'),
            ('missing file', 'declared file(s) missing'),
            ('changed contents', 'digest/bytes/order mismatch'),
            ('wrong byte count', 'digest/bytes/order mismatch'),
            ('wrong order', 'digest/bytes/order mismatch'),
        ):
            with self.subTest(case=case):
                tmp, src = self._stage_ext()
                bundle = src / 'web/static/sample'
                bundle.mkdir(parents=True)
                (bundle / 'index.html').write_text('<!doctype html><main>Page</main>')
                (bundle / 'app.js').write_text('const page = 1;\n')
                if case != 'undeclared':
                    self._declare_bundle(src, bundle)
                if case == 'missing directory':
                    shutil.rmtree(bundle)
                if case == 'extra directory':
                    bundle.with_name('other').mkdir()
                if case == 'sidecar':
                    (bundle / 'web-manifest.json').write_text('{}')
                if case == 'missing file':
                    (bundle / 'app.js').unlink()
                if case == 'changed contents':
                    (bundle / 'app.js').write_text('const page = 2;\n')
                if case in ('wrong byte count', 'wrong order'):
                    path = src / manifest.NEW
                    m = json.loads(path.read_bytes())
                    files = m['contributes']['ui'][-1]['web_bundle']['files']
                    if case == 'wrong byte count':
                        files[0]['bytes'] += 1
                    else:
                        files.reverse()
                    path.write_text(json.dumps(m))
                r = self._run_package(tmp)
                self.assertNotEqual(r.returncode, 0)
                self.assertIn(message, r.stderr + r.stdout)

    def test_validates_platform_clients_enum(self):
        tmp, src = self._stage_ext()
        bundle = src / 'web' / 'static' / 'sample'
        bundle.mkdir(parents=True)
        (bundle / 'index.html').write_text('<!doctype html><meta charset="utf-8">')
        schema = json.loads((REPO / 'sdk/go/wire/schema/view.schema.json').read_bytes())
        platforms = schema['$defs']['Platform']['enum']
        self._declare_bundle(src, bundle, platforms)
        path = src / manifest.NEW
        m = json.loads(path.read_bytes())
        r_ok = self._run_package(tmp)
        self.assertEqual(r_ok.returncode, 0, r_ok.stderr + r_ok.stdout)
        with tarfile.open(tmp / 'dist' / f'{self.EXT_ID}-1.0.0.tar.gz', 'r:gz') as t:
            packed = json.load(t.extractfile(f'{self.EXT_ID}/{manifest.NEW}'))
        self.assertEqual(packed['contributes']['ui'][-1]['clients'], platforms)

        for bad_clients in (['desktop'], ['mobile'], ['web', 'desktop'], ['web', 'web'], [], None):
            with self.subTest(clients=bad_clients):
                m['contributes']['ui'][-1]['clients'] = bad_clients
                path.write_text(json.dumps(m))
                r_bad = self._run_package(tmp)
                self.assertNotEqual(r_bad.returncode, 0, f'{bad_clients!r} unexpectedly accepted')
                self.assertIn('invalid clients', r_bad.stderr + r_bad.stdout)
        m['clients'] = ['ios']
        m['contributes']['ui'][-1]['clients'] = ['web']
        path.write_text(json.dumps(m))
        r_bad = self._run_package(tmp)
        self.assertNotEqual(r_bad.returncode, 0)
        self.assertIn('invalid clients', r_bad.stderr + r_bad.stdout)

    def test_extension_without_web_dir_has_zero_web_entries(self):
        tmp, _ = self._stage_ext()
        r = self._run_package(tmp)
        self.assertEqual(r.returncode, 0, r.stderr + r.stdout)
        with tarfile.open(tmp / 'dist' / f'{self.EXT_ID}-1.0.0.tar.gz', 'r:gz') as t:
            names = [n.name for n in t.getmembers()]
        self.assertFalse([n for n in names if '/web/' in n or n.endswith('/web')])


if __name__ == '__main__':
    unittest.main()
