#!/usr/bin/env python3
"""Unit tests for scripts/extensions/check-isolation.py.

Run: python3 -I scripts/extensions/test-isolation.py
"""
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().with_name("check-isolation.py")
_spec = importlib.util.spec_from_file_location("check_isolation", SCRIPT)
iso = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(iso)


class ExtensionIsolationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="ext-iso-test-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def write(self, rel: str, content: str):
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")

    def scan(self):
        problems, _ = iso.scan_root(self.root)
        return problems

    def test_allowed_sdk_pluginkit_and_self_imports_pass(self):
        self.write(
            "extensions/alpha/go.mod",
            "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
            "go 1.27.1\n\n"
            "require (\n"
            "\tgithub.com/nwverse/persona/sdk/go v0.0.0\n"
            "\tgithub.com/nwverse/persona-extensions/pluginkit v0.0.0\n"
            ")\n\n"
            "replace github.com/nwverse/persona/sdk/go => ../../sdk/go\n"
            "replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit\n",
        )
        self.write(
            "extensions/alpha/main.go",
            'package main\n\nimport (\n'
            '\t"github.com/nwverse/persona/sdk/go/ext"\n'
            '\t"github.com/nwverse/persona-extensions/pluginkit"\n'
            '\t"github.com/nwverse/persona-extensions/extensions/alpha/internal/sub"\n'
            ')\n'
            '// comment mentioning "github.com/nwverse/persona/server/internal/hub"\n',
        )
        self.write(
            "extensions/beta/package.json",
            json.dumps({"name": "@persona-extensions/beta", "dependencies": {"@persona/extension": "file:../../sdk/ts"}}),
        )
        self.write(
            "extensions/beta/scripts/build.mjs",
            'import { check } from "../../../sdk/ts/scripts/check-source-bundle.mjs";\n'
            'import local from "../src/index.ts";\n'
            '// import bad from "../../alpha/src/index.ts";\n',
        )
        self.write(
            "extensions/gamma/tests/test_app.py",
            'import os, sys\n'
            'sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))\n'
            'from ..src import app\n',
        )
        self.assertEqual(self.scan(), [])

    def test_go_outer_folder_import_rejected(self):
        self.write(
            "extensions/alpha/main.go",
            'package main\nimport "github.com/nwverse/persona/server/internal/hub"\n',
        )
        self.write(
            "extensions/alpha/other.go",
            'package main\nimport "github.com/nwverse/persona/integrations/runtime-sdk-go"\n',
        )
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertIn("server/internal/hub", probs[0])
        self.assertIn("integrations/runtime-sdk-go", probs[1])

    def test_go_sibling_extension_import_rejected(self):
        self.write(
            "extensions/alpha/main.go",
            'package main\nimport (\n'
            '\t"github.com/nwverse/persona-extensions/extensions/beta/pkg"\n'
            '\t"github.com/nwverse/persona/extensions/gamma"\n'
            ')\n',
        )
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertIn("sibling extension 'beta'", probs[0])
        self.assertIn("sibling extension 'gamma'", probs[1])

    def test_gomod_replace_outer_and_sibling_rejected(self):
        self.write(
            "extensions/alpha/go.mod",
            "module github.com/nwverse/persona-extensions/extensions/alpha\n\n"
            "replace (\n"
            "\tgithub.com/nwverse/persona/server => ../../server\n"
            "\tgithub.com/nwverse/persona-extensions/extensions/beta => ../beta\n"
            "\texample.com/tools => ../../tools\n"
            ")\n",
        )
        probs = self.scan()
        self.assertTrue(any("server" in p for p in probs), probs)
        self.assertTrue(any("sibling extension 'beta'" in p for p in probs), probs)
        self.assertTrue(any("outer directory 'tools'" in p for p in probs), probs)

    def test_js_ts_outer_and_sibling_imports_rejected(self):
        self.write(
            "extensions/alpha/src/index.ts",
            'import { x } from "../../../web/src/lib/api";\n'
            'import { y } from "../../beta/src/helper";\n'
            'const z = require("@persona-extensions/beta");\n',
        )
        probs = self.scan()
        self.assertEqual(len(probs), 3, probs)
        self.assertIn("web/src/lib/api", probs[0])
        self.assertIn("sibling extension 'beta'", probs[1])
        self.assertIn("@persona-extensions/beta", probs[2])

    def test_package_json_and_tsconfig_escapes_rejected(self):
        self.write(
            "extensions/alpha/package.json",
            json.dumps({
                "dependencies": {
                    "@persona-extensions/beta": "file:../beta",
                    "web-internal": "file:../../web",
                }
            }),
        )
        self.write(
            "extensions/alpha/tsconfig.json",
            json.dumps({
                "extends": "../../web/tsconfig.json",
                "compilerOptions": {"paths": {"@beta/*": ["../beta/src/*"]}},
            }),
        )
        probs = self.scan()
        self.assertTrue(any("sibling extension '@persona-extensions/beta'" in p for p in probs), probs)
        self.assertTrue(any("outer path 'web'" in p for p in probs), probs)
        self.assertTrue(any("web/tsconfig.json" in p for p in probs), probs)
        self.assertTrue(any("sibling extension 'beta'" in p for p in probs), probs)

    def test_python_outer_and_sibling_imports_rejected(self):
        self.write(
            "extensions/alpha/mod.py",
            "from ..beta import helper\n"
            "import extensions.beta.helper\n"
            "import os, sys\n"
            'sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "beta"))\n'
            'sys.path.append(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "scripts"))\n',
        )
        self.write("extensions/alpha/requirements.txt", "-e ../beta\n")
        probs = self.scan()
        self.assertEqual(len(probs), 5, probs)

    def test_symlink_escape_rejected(self):
        self.write("server/secret.go", "package server\n")
        link = self.root / "extensions/alpha/linked.go"
        link.parent.mkdir(parents=True, exist_ok=True)
        os.symlink("../../server/secret.go", link)
        probs = self.scan()
        self.assertEqual(len(probs), 1, probs)
        self.assertIn("escapes extensions/alpha/", probs[0])

    def test_gowork_outer_and_sibling_rejected(self):
        self.write(
            "extensions/alpha/go.work",
            "go 1.27.1\n\nuse (\n\t.\n\t../beta\n\t../../server\n)\n",
        )
        probs = self.scan()
        self.assertEqual(len(probs), 2, probs)
        self.assertIn("extensions/beta", probs[0])
        self.assertIn("server", probs[1])

    def test_incremental_files_from_mode(self):
        self.write("extensions/alpha/bad.go", 'package a\nimport "github.com/nwverse/persona/server/cmd"\n')
        self.write("extensions/beta/good.go", 'package b\nimport "fmt"\n')
        list_file = self.root / "changed.nul"
        list_file.write_bytes(b"extensions/beta/good.go\0")
        self.assertEqual(iso.main(["--root", str(self.root), "--files-from", str(list_file)]), 0)
        list_file.write_bytes(b"extensions/alpha/bad.go\0")
        self.assertEqual(iso.main(["--root", str(self.root), "--files-from", str(list_file)]), 1)


if __name__ == "__main__":
    unittest.main()
