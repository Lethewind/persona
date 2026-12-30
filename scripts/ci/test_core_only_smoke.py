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

    def test_unclaimed_health_must_not_announce_its_flag(self):
        def expect(features, loaded, present, absent):
            with patch.object(smoke, "observe", return_value=(features, [], [])):
                smoke.expect("", "token", loaded, present, absent, {}, {}, {})

        ids = ["captures", "health"]
        expect({"modules", "module.captures"}, ids, ids, [])
        expect({"modules", "module.captures"}, ["captures"], ["captures"], ["health"])
        with self.assertRaisesRegex(smoke.Failed, "module.health present"):
            expect({"modules", "module.captures", "module.health"}, ids, ids, [])
        with self.assertRaisesRegex(smoke.Failed, "module.captures missing"):
            expect({"modules"}, ids, ids, [])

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
                "imessage",
                "lark",
                "mail",
                "message-reactions",
                "phone-extra",
                "screen-share",
                "voice",
                "volc",
            },
        )
        self.assertEqual(
            set(smoke.opt_in_ids()),
            {
                "execution-pools",
                "external-review",
                "health",
                "personal-todos",
                "recording",
                "task-workspace",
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

    def test_module_e2e_health_reflects_retired_builtin_module(self):
        self.assertEqual(module_e2e.SERVER["health"], {})
        self.assertNotIn("health", module_e2e.WEB)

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

    def test_opt_in_ids_combines_modapi_and_settings_and_rejects_unresolvable_entries(self):
        with tempfile.TemporaryDirectory() as work:
            server = Path(work)
            (server / "internal/modapi").mkdir(parents=True)
            (server / "internal/assistant/settings").mkdir(parents=True)
            (server / "internal/modules/all").mkdir(parents=True)
            (server / "internal/modapi/modapi.go").write_text(
                'package modapi\nfunc OptInModules() []string { return []string{"health"} }\n',
                encoding="utf-8",
            )
            (server / "internal/modules/all/externalreview.go").write_text(
                "//go:build !persona_without_external_review && !persona_core_only\n"
                "package all\nfunc init() { modules = append(modules, externalReviewMetadata{}) }\n",
                encoding="utf-8",
            )
            (server / "internal/assistant/settings/module_switch.go").write_text(
                'package settings\nconst (\n\tweeklyAlias = "weekly-review"\n\texternalReviewID = "external-review"\n)\n'
                "func ModuleOptIns(extra []string) []string {\n"
                "\tout := append([]string{weeklyAlias, externalReviewID}, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            self.assertEqual(smoke.opt_in_ids(server), ["external-review", "health"])

            (server / "internal/assistant/settings/module_switch.go").write_text(
                "package settings\n"
                "func ModuleOptIns(extra []string) []string {\n"
                "\tout := append([]string{unknownHelper()}, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            with self.assertRaises(smoke.Failed):
                smoke.opt_in_ids(server)

    def test_opt_in_ids_parses_legacy_alias_loop_and_rejects_unresolvable_append(self):
        # Verify against real repo modapi.ExtensionAliases() which carries nested []string{...} literals.
        self.assertEqual(smoke._legacy_opt_in_alias_ids(), {"weekly-review", "cache-monitor"})
        self.assertEqual(smoke._settings_opt_in_ids(), {"weekly-review", "cache-monitor", "external-review"})

        with tempfile.TemporaryDirectory() as work:
            server = Path(work)
            (server / "internal/modapi").mkdir(parents=True)
            (server / "internal/assistant/settings").mkdir(parents=True)
            (server / "internal/modules/all").mkdir(parents=True)
            (server / "internal/modapi/modapi.go").write_text(
                'package modapi\n'
                'func OptInModules() []string { return []string{"health"} }\n'
                'func ExtensionAliases() []ExtensionModule {\n'
                '\treturn []ExtensionModule{\n'
                '\t\t{ID: "weekly-review", Contributions: []string{"ui/reviews"}, RequiresHTTP: true, LegacyOptIn: true},\n'
                '\t\t{ID: "briefing", Contributions: []string{"api/briefing"}, RequiresHTTP: true},\n'
                '\t}\n'
                '}\n',
                encoding="utf-8",
            )
            (server / "internal/modules/all/externalreview.go").write_text(
                "//go:build !persona_without_external_review && !persona_core_only\n"
                "package all\nfunc init() { modules = append(modules, externalReviewMetadata{}) }\n",
                encoding="utf-8",
            )
            (server / "internal/modules/all/weeklyreview.go").write_text(
                "//go:build !persona_without_weekly_review && !persona_core_only\n"
                "package all\nfunc init() { modules = append(modules, weeklyReviewMetadata{}) }\n",
                encoding="utf-8",
            )
            (server / "internal/assistant/settings/module_switch.go").write_text(
                'package settings\nconst externalReviewID = "external-review"\n'
                "func ModuleOptIns(extra []string) []string {\n"
                "\tvar legacy []string\n"
                "\tfor _, alias := range modapi.ExtensionAliases() {\n"
                "\t\tif alias.LegacyOptIn {\n"
                "\t\t\tlegacy = append(legacy, string(alias.ID))\n"
                "\t\t}\n"
                "\t}\n"
                "\tlegacy = append(legacy, externalReviewID)\n"
                "\tout := append(legacy, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            self.assertEqual(smoke.opt_in_ids(server), ["external-review", "health", "weekly-review"])

            (server / "internal/assistant/settings/module_switch.go").write_text(
                "package settings\n"
                "func ModuleOptIns(extra []string) []string {\n"
                "\tvar legacy []string\n"
                "\tlegacy = append(legacy, unknownHelper())\n"
                "\tout := append(legacy, modapi.OptInModules()...)\n"
                "\treturn out\n}\n",
                encoding="utf-8",
            )
            with self.assertRaises(smoke.Failed):
                smoke.opt_in_ids(server)

    def test_postgres_readiness_retries_transient_docker_exec_timeout(self):
        from unittest.mock import MagicMock

        calls = []

        def fake_run(args, timeout, **kw):
            calls.append((list(args), timeout))
            if args[1] == "run":
                return MagicMock(returncode=0, stdout="cid\n", stderr="")
            if args[1] == "port":
                return MagicMock(returncode=0, stdout="127.0.0.1:54321\n", stderr="")
            if "pg_isready" in args and sum("pg_isready" in c[0] for c in calls) == 1:
                raise smoke.TimedOut("docker exec test-pg")
            return MagicMock(returncode=0, stdout="1\n", stderr="")

        with patch.object(smoke, "run", side_effect=fake_run), patch.object(smoke.time, "sleep"):
            url = smoke.postgres("test-pg")

        self.assertEqual(url, "postgres://persona:smoke-only@127.0.0.1:54321/persona?sslmode=disable")
        self.assertEqual(sum("pg_isready" in c[0] for c in calls), 2)
        self.assertEqual(sum("psql" in c[0] for c in calls), 1)


if __name__ == "__main__":
    unittest.main()
