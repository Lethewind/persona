"""Tests for the format checker of spec/features.yaml."""
import copy
import datetime
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import feature_registry as registry  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "gen"))
import feature_registry_go as generator  # noqa: E402


def _beta(fid="sample_beta", **changes):
    entry = {
        "id": fid,
        "summary": "A sample feature being tried.",
        "stage": "beta",
        "audience": "agents",
        "scope": "manager",
        "clients": ["web"],
        "stored": {"field": fid},
        "beta_since": datetime.date(2026, 12, 17),
        "refs": [12345],
    }
    entry.update(changes)
    return entry


def _stable(fid="sample_stable", **changes):
    entry = _beta(fid, stage="stable", scope="device", stored={"local": f"persona.labs.{fid}"},
                  beta_since=datetime.date(2026, 11, 19),
                  stable_since={"date": datetime.date(2026, 12, 9), "release": "v0.14.0"})
    entry.update(changes)
    return entry


def _dev(fid="sample_dev", **changes):
    entry = {"id": fid, "summary": "A sample feature still being built.", "stage": "dev", "audience": "assistant",
             "scope": "manager", "clients": ["server"], "lock": {"env": "PERSONA_SAMPLE"}, "refs": [23456]}
    entry.update(changes)
    return entry


def _removed(fid="sample_removed", **changes):
    entry = {"id": fid, "summary": "A sample feature that graduated.", "stage": "removed",
             "removed": {"graduated": True, "ledger": ["assistant.sample-boolean"]}}
    entry.update(changes)
    return entry


def _doc(*features):
    return {"schema_version": 1, "features": list(features) or [_beta(), _stable(), _dev(), _removed()]}


class RepositoryRegistryTest(unittest.TestCase):
    def test_the_repository_registry_is_well_formed(self):
        errors, count = registry.check_file(ROOT / registry.DEFAULT_SPEC)
        self.assertEqual(errors, [])
        self.assertGreater(count, 0)

    def test_main_reports_the_count(self):
        self.assertEqual(registry.main(["--spec", str(ROOT / registry.DEFAULT_SPEC)]), 0)


class FormatTest(unittest.TestCase):
    def assertError(self, doc, fragment):
        errors = registry.validate(doc)
        self.assertTrue(any(fragment in error for error in errors), f"{fragment!r} not in {errors}")

    def test_a_sample_of_every_stage_is_valid(self):
        self.assertEqual(registry.validate(_doc()), [])
        deprecated = _stable("sample_deprecated", stage="deprecated")
        self.assertEqual(registry.validate(_doc(deprecated)), [])

    def test_top_level_shape(self):
        self.assertTrue(registry.validate([]))
        self.assertError({"schema_version": 1, "features": [], "extra": 1}, "exactly")
        self.assertError({"schema_version": 2, "features": [_beta()]}, "schema_version must be 1")
        self.assertError({"schema_version": 1, "features": []}, "non-empty list")

    def test_ids_are_snake_case_and_unique(self):
        self.assertError(_doc(_beta("Sample-Beta")), "snake_case")
        self.assertError(_doc(_beta(), _beta()), "duplicate id")

    def test_closed_sets(self):
        self.assertError(_doc(_beta(stage="canary")), "stage must be one of")
        self.assertError(_doc(_beta(audience="everyone")), "audience must be one of")
        self.assertError(_doc(_beta(scope="hub")), "scope must be one of")
        self.assertError(_doc(_beta(clients=["android"])), "clients must be")
        self.assertError(_doc(_beta(clients=["web", "web"])), "clients must be")
        self.assertError(_doc(_beta(kind="new")), "kind must be one of")
        self.assertError(_doc(_beta(cost="tokens")), "cost must be one of")
        self.assertError(_doc(_beta(data_when_off="lost")), "data_when_off must be one of")

    def test_required_and_unknown_keys(self):
        entry = _beta()
        del entry["refs"]
        self.assertError(_doc(entry), "missing refs")
        self.assertError(_doc(_beta(owner="someone")), "unknown keys owner")
        self.assertError(_doc(_beta(summary="two\nlines")), "summary must be one non-empty line")

    def test_dates_follow_the_stage(self):
        entry = _beta()
        del entry["beta_since"]
        self.assertError(_doc(entry), "a beta feature needs beta_since")
        self.assertError(_doc(_dev(beta_since=datetime.date(2026, 12, 17))), "a dev feature has no beta_since")
        self.assertError(_doc(_beta(stable_since={"date": datetime.date(2026, 12, 18), "release": "v1.0.0"})),
                         "a beta feature has no stable_since")
        entry = _stable()
        del entry["stable_since"]
        self.assertError(_doc(entry), "a stable feature needs stable_since")
        self.assertError(_doc(_beta(beta_since="2026-12-17 soon")), "beta_since must be a date")
        self.assertError(_doc(_stable(stable_since={"date": datetime.date(2026, 11, 1), "release": "v0.14.0"})),
                         "before beta_since")
        self.assertError(_doc(_stable(stable_since={"date": datetime.date(2026, 12, 9), "release": "0.14"})),
                         "stable release tag")
        self.assertError(_doc(_stable(stable_since={"date": datetime.date(2026, 12, 9)})), "date and release")

    def test_where_a_choice_is_stored_matches_the_scope(self):
        self.assertError(_doc(_beta(stored={"local": "persona.labs.sample"})), "stores its choice under field")
        self.assertError(_doc(_stable(stored={"field": "sample"})), "stores its choice under local")
        self.assertError(_doc(_beta(stored={"field": "a", "local": "b"})), "exactly one of field, local")
        self.assertError(_doc(_beta(stored={"field": "has space"})), "without spaces")
        self.assertError(_doc(_beta("one", stored={"field": "same"}), _beta("two", stored={"field": "same"})),
                         "also used by one")

    def test_locks_and_file_defaults(self):
        self.assertError(_doc(_dev(lock={"env": "SAMPLE"})), "PERSONA_ environment variable")
        self.assertError(_doc(_dev(lock={"manager_json": "flat"})), "dotted manager.json key")
        self.assertError(_doc(_dev(lock={"file": "x"})), "exactly one of manager_json, env")
        self.assertError(_doc(_dev(file_default={"manager_json": "assistant.sample"})), "never used")
        self.assertError(_doc(_stable(lock={"env": "PERSONA_SAMPLE"})), "device feature has no")
        self.assertError(_doc(_dev("one"), _dev("two")), "also used by one")

    def test_requires(self):
        self.assertEqual(registry.validate(_doc(_beta("base"), _beta(requires={"features": ["base"],
                                                                                "modules": ["health"]}))), [])
        self.assertError(_doc(_beta(requires={"features": ["missing"]})), "is not in the registry")
        self.assertError(_doc(_beta(requires={"features": ["sample_beta"]})), "names the feature itself")
        self.assertError(_doc(_removed(), _beta(requires={"features": ["sample_removed"]})), "is removed")
        self.assertError(_doc(_beta(requires={"modules": ["Health"]})), "is not a module id")
        self.assertError(_doc(_beta(requires={"plugins": ["x"]})), "features and/or modules")
        self.assertError(_doc(_beta(requires={"modules": []})), "non-empty list")

    def test_refs(self):
        self.assertError(_doc(_beta(refs=[])), "refs must be")
        self.assertError(_doc(_beta(refs=[0])), "refs must be")
        self.assertError(_doc(_beta(refs=[True])), "refs must be")
        self.assertError(_doc(_beta(refs=[1, 1])), "refs must be")

    def test_removed_entries(self):
        self.assertError(_doc(_removed(audience="agents")), "a removed feature takes no audience")
        self.assertError(_doc(_removed(removed={"ledger": []})), "graduated and an optional ledger")
        self.assertError(_doc(_removed(removed={"graduated": "yes"})), "graduated must be true or false")
        self.assertError(_doc(_removed(removed={"graduated": True, "ledger": ["Bad Id"]})), "distinct retirement ids")
        entry = _removed()
        del entry["removed"]
        self.assertError(_doc(entry), "missing removed")

    def test_duplicate_yaml_keys_are_refused(self):
        text = "schema_version: 1\nschema_version: 1\nfeatures: []\n"
        with self.assertRaises(ValueError):
            registry.load_text(text)

    def test_check_file_reports_a_bad_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "features.yaml"
            path.write_text("schema_version: 1\nfeatures:\n  - id: x\n", encoding="utf-8")
            errors, _ = registry.check_file(path)
            self.assertTrue(errors)
            self.assertEqual(registry.main(["--spec", str(path)]), 1)

    def test_validate_does_not_change_its_input(self):
        doc = _doc()
        before = copy.deepcopy(doc)
        registry.validate(doc)
        self.assertEqual(doc, before)



class GeneratorTest(unittest.TestCase):
    def test_the_committed_go_registry_is_up_to_date(self):
        self.assertEqual(generator.main(["--check"]), 0, "run python3 scripts/gen/feature_registry_go.py")

    def test_go_names(self):
        self.assertEqual(generator.camel("review_report"), "ReviewReport")
        self.assertEqual(generator.camel("intelligent_ui_v1"), "IntelligentUIV1")
        self.assertEqual(generator.camel("terminal_webgl"), "TerminalWebGL")
        self.assertEqual(generator.camel("execution-pools"), "ExecutionPools")

    def test_render_writes_constructors_and_needs(self):
        doc = _doc(_beta("base"), _beta("dependent", requires={"features": ["base"], "modules": ["health"]}), _removed())
        text = generator.render(doc)
        self.assertIn('func FeatureDependent() Feature {\n\treturn Feature{feature: "dependent"}\n}', text)
        self.assertIn('func ModuleHealth() Module {\n\treturn Module{module: "health"}\n}', text)
        self.assertIn("r = r.With(NewEntry(FeatureDependent(), StageBeta()).Needing(FeatureBase()).NeedingModule(ModuleHealth()))",
                      text)
        self.assertIn("r = r.With(NewEntry(FeatureSampleRemoved(), StageRemoved(ToggleOn())))", text)
        self.assertTrue(text.startswith("// Code generated by scripts/gen/feature_registry_go.py"))

    def test_a_cycle_of_needs_is_refused(self):
        doc = _doc(_beta("one", requires={"features": ["two"]}), _beta("two", requires={"features": ["one"]}))
        self.assertEqual(sorted(generator.cycles(doc)), ["one", "two"])
        self.assertEqual(generator.cycles(_doc()), [])

if __name__ == "__main__":
    unittest.main()
