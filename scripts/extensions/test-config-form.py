#!/usr/bin/env python3
"""Tests for scripts/config_form.py: the configuration a hub accepts (#494), with the hub's own cases
(nwverse/persona server/internal/extension/schema_test.go). Run: python3 -I scripts/test-config-form.py."""
import importlib.util
import json
import pathlib
import unittest

spec = importlib.util.spec_from_file_location('config_form', pathlib.Path(__file__).with_name('config_form.py'))
config_form = importlib.util.module_from_spec(spec)
spec.loader.exec_module(config_form)

FORM = json.loads('''{"type": "object", "properties": {
  "url": {"type": "string", "title": "地址", "format": "uri"},
  "mode": {"type": "string", "oneOf": [{"const": "fast", "title": "快"}, {"const": "safe", "title": "稳"}], "default": "safe"},
  "count": {"type": "integer", "minimum": 1, "maximum": 10, "default": 3},
  "ratio": {"type": "number", "minimum": 0, "maximum": 1},
  "on": {"type": "boolean"},
  "mail": {"type": "string", "format": "email"},
  "host": {"type": "string", "format": "hostname"},
  "code": {"type": "string", "pattern": "^[A-Z]{3}$", "minLength": 3, "maxLength": 3},
  "tags": {"type": "array", "items": {"type": "string", "enum": ["a", "b", "c"]}, "uniqueItems": true, "maxItems": 2},
  "proxy": {"type": "object", "properties": {"host": {"type": "string"}, "port": {"type": "integer", "default": 8080}}, "required": ["host"]},
  "machines": {"type": "array", "items": {"type": "string", "format": "machine", "x-os": ["darwin"]}, "x-confirm": "Sure?"}
}, "required": ["url"]}''')


def refused(schema, manifest=None):
    m = dict(manifest or {})
    m["configuration"] = schema
    try:
        config_form.check(m)
    except config_form.Refused as e:
        return str(e)
    return ""


class SubsetTests(unittest.TestCase):
    def test_the_hubs_form_is_accepted(self):
        self.assertEqual(refused(FORM), "")
        self.assertEqual(refused(None), "")
        self.assertEqual(refused({}), "")

    def test_what_the_hub_refuses_is_refused(self):
        # The hub's TestSchemaRefusesOutsideTheSubset, minus the duplicate-key case (manifest.load refuses that).
        for raw in (
            '{"type": "array"}',
            '{"type": "object", "properties": {}, "additionalProperties": true}',
            '{"type": "object", "properties": {"a": {"type": "string", "$ref": "#/x"}}}',
            '{"type": "object", "properties": {"a": {"anyOf": []}}}',
            '{"type": "object", "properties": {"a": {"type": "null"}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "minimum": 1}}}',
            '{"type": "object", "properties": {"a": {"type": "array", "items": {"type": "object", "properties": {}}}}}',
            '{"type": "object", "properties": {"a": {"type": "object", "properties": {"b": {"type": "object", "properties": {}}}}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "format": "date"}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "enum": [1]}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "default": 1}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "oneOf": [{"const": "x", "if": {}}]}}}',
            '{"type": "object", "properties": {"a": {"type": "string"}}, "required": ["b"]}',
            '{"type": "object", "properties": {"a b": {"type": "string"}}}',
            '{"type": "object", "properties": {"on": {"type": "boolean", "x-confirm": true}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "x-os": ["darwin"]}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "format": "machine", "x-os": ["beos"]}}}',
            '{"type": "object", "properties": {"n": {"type": "integer", "default": 1.5}}}',
            '{"type": "object", "properties": {"n": {"type": "integer", "minimum": 2, "default": 1}}}',
            '{"type": "object", "properties": {"t": {"type": "array", "items": {"type": "string"}, "maxItems": 1, "default": ["a", "b"]}}}',
        ):
            self.assertTrue(refused(json.loads(raw)), raw)

    def test_x_speech_provider_root_directive_is_accepted_like_the_hub(self):
        # The Hub's ParseSchema root allowlist names x-speech-provider (nwverse/persona#31168); the volc package
        # binds the speech provider there. The modern/release mirror accepts the same root key.
        speech = {
            "type": "object",
            "x-speech-provider": {"credential": "key", "meeting_transcription": "volc"},
            "properties": {"read_answers": {"type": "boolean"}},
        }
        self.assertEqual(refused(speech), "")
        self.assertIsNone(config_form.check({"configuration": speech}, allow_section=True))
        # The pre-#14833 top-level compatibility mode mirrors an older Hub whose root allowlist lacks the key:
        # a top-level manifest carrying it must not pass the legacy schema gate.
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": speech}, allow_section=False)
        # An unknown root annotation stays refused in both modes.
        self.assertTrue(refused({"type": "object", "properties": {}, "x-unknown": {}}))
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": {"type": "object", "properties": {}, "x-unknown": {}}},
                              allow_section=False)

    def test_a_flat_object_list_is_accepted_like_the_hub_allows(self):
        # The Hub widened the subset in nwverse/persona#26303: one flat object item on a top-level list is a
        # plain object list (validateObjectList in kv_migration.go). larkx guest_dm_visitor_rules uses this shape.
        rules = {"type": "object", "properties": {"visitor_rules": {
            "type": "array", "maxItems": 32, "default": [],
            "items": {"type": "object", "required": ["sender_id", "rules"], "properties": {
                "sender_id": {"type": "string", "maxLength": 128},
                "chat_id": {"type": "string", "maxLength": 128},
                "rules": {"type": "string", "maxLength": 2000}}}}}}
        self.assertEqual(refused(rules), "")
        # The legacy pre-#14833 gate (allow_section=False) mirrors an older Hub that also predates object lists.
        legacy = dict(rules)
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": legacy}, allow_section=False)
        # The same field with a list-level default of objects still passes the Hub's default value check.
        with_default = json.loads(json.dumps(rules))
        with_default["properties"]["visitor_rules"]["default"] = [
            {"sender_id": "ou_a", "chat_id": "", "rules": "be brief"}]
        self.assertEqual(refused(with_default), "")

    def test_an_unbounded_or_nested_object_list_says_where(self):
        # weather up to 0.2.0 (#493) was refused because its object list had no maxItems; the Hub still refuses that.
        weather = {"type": "object", "properties": {"cities": {"type": "array", "items": {"type": "object", "properties": {
            "name": {"type": "string"}}}, "default": [{"name": "上海"}]}}}
        msg = refused(weather)
        self.assertIn("cities", msg)
        self.assertIn("maxItems", msg)
        # A nested object inside an item stays outside the subset and keeps the items path in the message.
        nested = {"type": "object", "properties": {"cities": {"type": "array", "maxItems": 8, "items": {"type": "object", "properties": {
            "geo": {"type": "object", "properties": {"lat": {"type": "string"}}}}}}}}
        msg = refused(nested)
        self.assertIn("cities.items", msg)
        self.assertIn("object only", msg)
        # The old string-list fix remains accepted.
        fixed = {"type": "object", "properties": {"cities": {"type": "array", "items": {"type": "string", "minLength": 1},
                                                            "maxItems": 8, "default": ["上海"]}}}
        self.assertEqual(refused(fixed), "")

    def test_object_list_bounds_match_the_hub(self):
        def schema_for(field):
            return {"type": "object", "properties": {"rows": field}}

        base_item = {"type": "object", "properties": {"name": {"type": "string"}}}
        # maxItems is required and bounded to 1..64.
        self.assertIn("maxItems", refused(schema_for({"type": "array", "items": base_item})))
        self.assertIn("maxItems", refused(schema_for({"type": "array", "maxItems": 0, "items": base_item})))
        self.assertIn("maxItems", refused(schema_for({"type": "array", "maxItems": 65, "items": base_item})))
        # Item fields must be scalar: an array field inside the object entry is refused.
        with_array = {"type": "array", "maxItems": 4, "items": {"type": "object", "properties": {
            "tags": {"type": "array", "items": {"type": "string"}}}}}
        self.assertIn("scalar fields only", refused(schema_for(with_array)))
        # Item defaults are forbidden by the Hub.
        item_default = {"type": "array", "maxItems": 4, "items": {"type": "object", "default": {"name": "x"},
                                                                  "properties": {"name": {"type": "string"}}}}
        self.assertIn("item", refused(schema_for(item_default)))
        # Between 1 and 16 item fields; an empty properties object is refused.
        empty_props = {"type": "array", "maxItems": 4, "items": {"type": "object", "properties": {}}}
        self.assertTrue(refused(schema_for(empty_props)))
        too_many = {"type": "array", "maxItems": 4, "items": {"type": "object", "properties": {
            "f%02d" % i: {"type": "string"} for i in range(17)}}}
        self.assertIn("16", refused(schema_for(too_many)))

    def test_an_invalid_pattern_only_go_reads_is_left_to_the_hub(self):
        self.assertEqual(refused({"type": "object", "properties": {"a": {"type": "string", "pattern": r"^\p{Han}+$"}}}), "")

    def test_section_hints_accept_valid_values_and_refuse_invalid_ones(self):
        valid = {"type": "object", "properties": {
            "url": {"type": "string", "format": "uri", "section": "connection"},
            "rules": {"type": "string", "section": "inbox"},
            "mention": {"type": "boolean", "section": "channel"},
            "retries": {"type": "integer", "section": "advanced"},
            "empty": {"type": "string", "section": ""},
            "nested": {"type": "object", "section": "advanced", "properties": {
                "host": {"type": "string", "section": "connection"},
                "plain": {"type": "string"},
            }},
        }}
        # The form parser checks the keyword itself. Catalog publishing checks the Hub build floor.
        self.assertEqual(refused(valid), "")
        self.assertEqual(refused({"type": "object", "properties": {"a": {"type": "string", "section": ""}}}), "")
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": valid}, allow_section=False)
        for bad in ("general", "unknown", "Connection", "ADVANCED", " connection", "inbox "):
            err = refused({"type": "object", "properties": {"a": {"type": "string", "section": bad}}})
            self.assertIn("connection, channel, inbox or advanced", err, bad)
        for bad in (None, 123, True, False, [], {}):
            err = refused({"type": "object", "properties": {"a": {"type": "string", "section": bad}}})
            self.assertIn("section: a string", err, repr(bad))
        err = refused({"type": "object", "properties": {"g": {"type": "object", "properties": {
            "n": {"type": "string", "section": "bogus"}}}}})
        self.assertIn("g.n", err)
        self.assertIn("connection, channel, inbox or advanced", err)


class ConfiguredTests(unittest.TestCase):
    def schema(self, **field):
        return {"type": "object", "properties": {"url": dict({"type": "string", "format": "uri"}, **field)}}

    def test_a_config_network_entry_needs_a_uri_field_without_default(self):
        self.assertEqual(refused(self.schema(), {"permissions": {"network": ["config:url", "example.com"]}}), "")
        self.assertEqual(refused(self.schema(), {"permissions": {"network": ["config:url:http"]}}), "")
        self.assertIn("has a default", refused(self.schema(default="https://example.com"), {"permissions": {"network": ["config:url"]}}))
        self.assertIn("no field", refused(self.schema(), {"permissions": {"network": ["config:other"]}}))
        self.assertIn("format uri", refused({"type": "object", "properties": {"url": {"type": "string"}}},
                                             {"permissions": {"network": ["config:url"]}}))
        self.assertIn("config:<field>", refused(self.schema(), {"permissions": {"network": ["config:"]}}))

    def test_a_secret_hint_is_one_the_hub_knows(self):
        self.assertEqual(refused(None, {"secrets": [{"name": "key", "hint": "last4"}]}), "")
        self.assertIn("hint", refused(None, {"secrets": [{"name": "key", "hint": "first4"}]}))


if __name__ == '__main__':
    unittest.main()
