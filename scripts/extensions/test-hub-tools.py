#!/usr/bin/env python3
"""Tests for scripts/hub_tools.py: the hub's install rules for an extension's mcp_tools (the id-derived prefix and the
hub's own tool families), the committed list of the hub's tool names, and scripts/manifest.py check refusing what a hub
would refuse. Run: python3 -I scripts/test-hub-tools.py."""
import importlib.util
import io
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import hub_tools  # noqa: E402

spec = importlib.util.spec_from_file_location('manifest', HERE / 'manifest.py')
manifest = importlib.util.module_from_spec(spec)
spec.loader.exec_module(manifest)


def tool(name):
    return {'id': name, 'description': 'A synthetic tool.', 'access': 'read', 'input_schema': {'type': 'object'}}


def with_tools(extension_id, *names):
    return {'id': extension_id, 'version': '0.1.0', 'contributes': {'mcp_tools': [tool(n) for n in names]}}


# The published persona 0.1.0's tools, which every current hub refused with HTTP 400.
PERSONA_010 = ('persona_get', 'persona_scan', 'persona_preview', 'persona_save', 'persona_proposals')
HUB = ['ask_user', 'kb_search', 'page', 'persona_settings', 'persona_tool_call', 'persona_tools_search',
       'personal_todo_list']


class RulesTests(unittest.TestCase):
    def test_family_and_prefix_are_the_hubs(self):
        # MCPToolFamily and MCPToolPrefix in nwverse/persona server/internal/extension/mcp_tools.go.
        for name, fam in (('kb_search', 'kb_'), ('ask_user_withdraw', 'ask_'), ('page', 'page_'),
                          ('persona_settings', 'persona_'), ('personacards_get', 'personacards_')):
            self.assertEqual(hub_tools.family(name), fam, name)
        for extension_id, want in (('example-notes', 'examplenotes_'), ('persona', 'persona_'),
                                   ('persona-cards', 'personacards_'), ('volc-video', 'volcvideo_')):
            self.assertEqual(hub_tools.prefix(extension_id), want, extension_id)

    def test_reserved_names_the_smallest_tool_of_each_family(self):
        self.assertEqual(hub_tools.reserved(HUB)['persona_'], 'persona_settings')
        self.assertEqual(hub_tools.reserved(HUB)['page_'], 'page')
        self.assertNotIn('personacards_', hub_tools.reserved(HUB))

    def test_persona_010_is_refused_as_the_hub_refused_it(self):
        bad = hub_tools.check_manifest('persona', with_tools('persona', *PERSONA_010), HUB)
        self.assertIn("the id 'persona' gives the tool prefix persona_, a family the hub reserves (persona_settings)",
                      bad[0])
        self.assertIn('the extension id must change', bad[0])
        clashes = bad[1:]
        self.assertEqual(len(clashes), len(PERSONA_010), bad)
        for name, line in zip(PERSONA_010, clashes):
            self.assertIn("%r starts like the hub's own tools (persona_settings)" % name, line)

    def test_the_renamed_extension_passes(self):
        names = ('personacards_get', 'personacards_scan', 'personacards_preview', 'personacards_save',
                 'personacards_proposals')
        self.assertEqual(hub_tools.check_manifest('persona-cards', with_tools('persona-cards', *names), HUB), [])

    def test_a_sibling_of_a_hub_tool_is_refused(self):
        # The hub's own example (TestMCPToolsManagerReservesHubFamilies): id ask declaring ask_more beside ask_user.
        bad = hub_tools.check_manifest('ask', with_tools('ask', 'ask_more'), HUB)
        self.assertTrue(any("'ask_more' starts like the hub's own tools (ask_user)" in b for b in bad), bad)
        bad = hub_tools.check_manifest('kb', with_tools('kb', 'kb_newthing'), HUB)
        self.assertTrue(any("'kb_newthing' starts like the hub's own tools (kb_search)" in b for b in bad), bad)

    def test_a_family_that_only_shares_letters_passes(self):
        # personal_ and persona_ are the hub's; personas_ or personacards_ are other families.
        self.assertEqual(hub_tools.check_manifest('personas', with_tools('personas', 'personas_get'), HUB), [])
        self.assertEqual(hub_tools.check_manifest('pagex', with_tools('pagex', 'pagex_open'), HUB), [])

    def test_the_prefix_rule(self):
        bad = hub_tools.check_manifest('notes', with_tools('notes', 'notes_', 'other_find', 'notesfind'), HUB)
        self.assertEqual(len(bad), 3, bad)
        for name in ('notes_', 'other_find', 'notesfind'):
            self.assertTrue(any("%r must start with the extension prefix notes_" % name in b for b in bad), (name, bad))
        self.assertEqual(hub_tools.check_manifest('example-notes', with_tools('example-notes', 'examplenotes_find'), HUB), [])

    def test_no_tools_or_a_malformed_list_is_left_to_the_schema(self):
        for m in ({'id': 'x'}, {'contributes': {}}, {'contributes': {'mcp_tools': {}}}, {'contributes': []},
                  {'contributes': {'mcp_tools': [{'description': 'no id'}, 'x', None]}}):
            self.assertEqual(hub_tools.check_manifest('x', m, HUB), [], m)


class ListTests(unittest.TestCase):
    def write(self, data):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        p = d / 'hub-tools.json'
        p.write_text(json.dumps(data))
        return str(p)

    def test_the_committed_list(self):
        tools = hub_tools.load()
        # Pin the premises the checks and their messages rely on.
        for name in ('persona_settings', 'persona_tool_call', 'persona_tools_search', 'ask_user', 'kb_search'):
            self.assertIn(name, tools)
        self.assertEqual(tools, sorted(set(tools)))
        with open(hub_tools.PATH, encoding='utf-8') as f:
            raw = f.read()
        data = json.loads(raw)
        self.assertEqual(raw, hub_tools.dumps(data['revision'], tools), 'write it with scripts/hub_tools.py update')
        self.assertEqual(data['source'], hub_tools.SOURCE)

    def test_a_bad_list_is_refused(self):
        good = {'source': hub_tools.SOURCE, 'revision': 'a' * 40, 'tools': ['a_b', 'c_d']}
        self.assertEqual(hub_tools.load(self.write(good)), ['a_b', 'c_d'])
        for bad in (dict(good, tools=['c_d', 'a_b']), dict(good, tools=['a_b', 'a_b']), dict(good, tools=[]),
                    dict(good, tools=['A_b']), dict(good, tools='a_b'), dict(good, revision='main'),
                    {'tools': ['a_b']}, dict(good, extra=1)):
            with self.assertRaises(ValueError, msg=bad):
                hub_tools.load(self.write(bad))

    def test_scan_reads_the_hubs_tool_files(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        top = d / hub_tools.PROMPTS_MCP
        for rel in ('assistant/kb_search.md', 'assistant/persona_settings.md', 'files/page.md', 'agents/ask_user.md'):
            (top / rel).parent.mkdir(parents=True, exist_ok=True)
            (top / rel).write_text('A tool.\n')
        (top / 'README.txt').write_text('not a tool')
        self.assertEqual(hub_tools.scan(str(d)), ['ask_user', 'kb_search', 'page', 'persona_settings'])
        (top / 'files' / 'kb_search.md').write_text('twice')
        with self.assertRaisesRegex(ValueError, 'defined twice'):
            hub_tools.scan(str(d))
        with self.assertRaisesRegex(ValueError, 'not a checkout'):
            hub_tools.scan(str(d / 'nowhere'))

    def test_update_writes_the_list_and_the_commit(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        top = d / hub_tools.PROMPTS_MCP / 'assistant'
        top.mkdir(parents=True)
        for name in ('persona_settings', 'kb_search'):
            (top / (name + '.md')).write_text('A tool.\n')
        env = {'PATH': os.environ.get('PATH', os.defpath), 'GIT_CONFIG_GLOBAL': os.devnull, 'GIT_CONFIG_NOSYSTEM': '1',
               'GIT_AUTHOR_NAME': 'Test', 'GIT_AUTHOR_EMAIL': 'test@example.com',
               'GIT_COMMITTER_NAME': 'Test', 'GIT_COMMITTER_EMAIL': 'test@example.com'}
        for args in (['init', '-q'], ['add', '.'], ['commit', '-q', '-m', 'tools']):
            subprocess.run(['git', '-C', str(d), *args], check=True, env=env, capture_output=True)
        head = subprocess.run(['git', '-C', str(d), 'rev-parse', 'HEAD'], check=True, env=env, capture_output=True,
                              text=True).stdout.strip()
        out = d / 'hub-tools.json'
        old = hub_tools.PATH
        hub_tools.PATH = str(out)
        self.addCleanup(setattr, hub_tools, 'PATH', old)
        with redirect_stdout(io.StringIO()) as stdout:
            hub_tools.update(str(d))
        self.assertIn('2 tools at %s' % head, stdout.getvalue())
        self.assertEqual(hub_tools.load(str(out)), ['kb_search', 'persona_settings'])
        self.assertEqual(json.loads(out.read_text())['revision'], head)


class RepositoryTests(unittest.TestCase):
    def make_ext(self, extension_id, m):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        ext = d / 'extensions' / extension_id
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text(json.dumps(m))
        old = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old)

    def test_every_extension_here_passes(self):
        tools = hub_tools.load()
        for extension_id in manifest.ids():
            self.assertEqual(hub_tools.check_manifest(extension_id, manifest.load(extension_id), tools), [],
                             extension_id)

    def test_manifest_check_refuses_a_hub_family(self):
        # What #1807 merged: scripts/manifest.py check (run by scripts/ci.sh) now fails on it.
        self.make_ext('persona', with_tools('persona', *PERSONA_010))
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertFalse(manifest.check())
        err = stderr.getvalue()
        for name in PERSONA_010:
            self.assertIn("extensions/persona: mcp_tools: %r starts like the hub's own tools (persona_settings)" % name,
                          err)

    def test_manifest_check_takes_a_tool_a_hub_takes(self):
        self.make_ext('persona-cards', with_tools('persona-cards', 'personacards_get'))
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertTrue(manifest.check(), stderr.getvalue())

    def test_cli(self):
        r = subprocess.run([sys.executable, '-I', str(HERE / 'hub_tools.py'), 'check'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        r = subprocess.run([sys.executable, '-I', str(HERE / 'hub_tools.py'), 'families'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('persona_\tpersona_settings', r.stdout.splitlines())
        r = subprocess.run([sys.executable, '-I', str(HERE / 'hub_tools.py'), 'nonsense'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 2)


if __name__ == '__main__':
    unittest.main()
