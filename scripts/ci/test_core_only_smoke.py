import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
CI_DIR = ROOT / "scripts" / "ci"


def _load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


smoke = _load("core_only_smoke_for_test", CI_DIR / "core-only-smoke.py")
module_e2e = _load("module_e2e_for_test", CI_DIR / "module-e2e.py")


class CoreOnlySmokeDiscoveryTests(unittest.TestCase):
    def test_module_extensions_finds_standard_programs(self):
        extensions = smoke.module_extensions()
        self.assertEqual(extensions.get("imessage"), ["imessage"])
        self.assertEqual(extensions.get("mail"), ["mail"])
        self.assertEqual(extensions.get("volc"), ["volc"])

    def test_module_connectors_finds_standard_github_and_mail(self):
        self.assertEqual(smoke.module_connectors(), {"github": ["github"], "mail": ["mail"]})

    def test_mail_uses_the_existing_accounts_route(self):
        for present in (True, False):
            ids = ["mail"] if present else []
            features = {"modules", "module.mail"} if present else {"modules"}
            with self.subTest(present=present), patch.object(smoke, "observe", return_value=(features, ids, ids)), \
                    patch.object(smoke, "http", return_value=(200 if present else 404, "")) as http:
                smoke.expect("", "token", ids, ids, [] if present else ["mail"], {},
                             smoke.module_connectors(), smoke.module_extensions())
                http.assert_called_once_with("/api/v1/mail/accounts", "token")

    def test_module_ids_match_all_builtin_kernel_modules(self):
        ids = set(smoke.module_ids())
        self.assertIn("imessage", ids)
        self.assertIn("github", ids)
        self.assertIn("volc", ids)
        default_on = ids - set(smoke.opt_in_ids())
        self.assertEqual(
            default_on,
            {
                "captures",
                "computer-use",
                "engines-extra",
                "github",
                "health",
                "imessage",
                "lark",
                "mail",
                "office",
                "phone-extra",
                "recording",
                "screen-share",
                "voice",
                "volc",
            },
        )

    def test_module_e2e_server_checks_assert_manager_loaded_for_imessage(self):
        class FakeHub:
            checkout = ROOT

            def features(self):
                return {"modules", "module.imessage"}

            def request(self, method, path, body=None):
                if path == "/api/v1/managers":
                    return 200, "{}"
                if path == "/api/v1/extensions":
                    return 200, json.dumps({"extensions": [{"id": "imessage"}]})
                if path == "/api/v1/connectors?all=1":
                    return 200, json.dumps({"connectors": []})
                return 404, ""

        rep = module_e2e.Report()
        module_e2e.server_checks(rep, "on", FakeHub(), ["imessage"], {"imessage": True}, "github, imessage, voice")
        checks = [row["check"] for row in rep.lines if row["module"] == "imessage"]
        self.assertTrue(
            any("the manager loads the module" in label for label in checks),
            f"expected manager loaded assertion for imessage, got: {checks}",
        )
        self.assertTrue(all(row["ok"] for row in rep.lines), f"unexpected failure rows: {rep.lines}")

    def test_module_e2e_core_only_default_list_includes_imessage(self):
        compiled = [*smoke.module_ids(), *(name for name, row in module_e2e.SERVER.items() if row.get("hot_alias"))]
        self.assertIn("imessage", compiled)
        self.assertIn("volc", compiled)

    def test_standard_modules_rejects_unparsed_register_standard_call(self):
        with tempfile.TemporaryDirectory() as work:
            server = Path(work)
            all_dir = server / "internal/modules/all"
            all_dir.mkdir(parents=True)
            (all_dir / "broken.go").write_text(
                "//go:build !persona_without_broken && !persona_core_only\n"
                "package all\n"
                "func init() { builtinext.RegisterStandard(otherDescriptor()) }\n"
            )
            with self.assertRaises(smoke.Failed):
                smoke.module_extensions(server)


if __name__ == "__main__":
    unittest.main()
