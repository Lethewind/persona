import json
import unittest
from pathlib import Path


class ManifestTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = Path(__file__).resolve().parents[1] / "persona-extension.json"
        cls.manifest = json.loads(path.read_text(encoding="utf-8"))

    def test_persona_floor_supports_configuration_sections(self):
        requirement = self.manifest["engines"].get("persona", "")
        self.assertRegex(requirement, r"\A>=[0-9]{12}\Z")
        self.assertGreaterEqual(int(requirement[2:]), 202611250000)

    def test_every_configuration_property_has_the_expected_section(self):
        properties = self.manifest["configuration"]["properties"]
        actual = {name: field.get("section") for name, field in properties.items()}
        expected = {
            "region": "connection",
            "triage_rules": "inbox",
            "agent_prefix": "channel",
            "agent_command_threads": "channel",
            "inbox_triage_chats": "inbox",
            "inbox_exclude_chats": "inbox",
            "inbox_exclude_direct_chats": "inbox",
            "auto_react_enabled": "inbox",
            "auto_react_emoji": "inbox",
            "agent_reply_suffix": "channel",
            "agent_mention": "channel",
            "guest_dm_enabled": "channel",
            "guest_dm_allowed_senders": "channel",
            "guest_dm_allowed_chats": "channel",
            "guest_dm_mode": "advanced",
            "guest_dm_project_summaries": "advanced",
            "guest_dm_topic_summaries": "advanced",
            "guest_dm_memory_files": "advanced",
            "guest_dm_main_chat_summaries": "advanced",
            "guest_dm_owner_note": "advanced",
            "guest_dm_readonly_tools": "channel",
            "guest_dm_full_session": "advanced",
            "guest_dm_visitor_rules": "advanced",
            "guest_dm_review": "advanced",
            "guest_dm_on_review_error": "advanced",
            "guest_dm_review_prompt": "advanced",
            "guest_dm_prompt": "advanced",
            "guest_dm_hold_notice": "advanced",
            "guest_dm_per_sender_hourly": "advanced",
            "guest_dm_per_sender_daily": "advanced",
            "guest_dm_question_max_chars": "advanced",
            "guest_dm_max_answer_chars": "advanced",
            "guest_dm_conversation_idle_hours": "advanced",
            "agent_group_topics": "channel",
            "agent_reply_in_thread": "channel",
            "agent_quoted_reply_target": "channel",
            "command_hooks": "advanced",
            "command_hook_url": "advanced",
            "command_hook_targets": "advanced",
            "command_hook_context": "advanced",
            "command_hook_quote": "advanced",
            "message_retention_days": "advanced",
        }
        self.assertEqual(actual, expected)

    def test_guest_hub_policy_settings_match_the_declared_contract(self):
        properties = self.manifest["configuration"]["properties"]
        strings = {
            "guest_dm_mode": (["off", "shadow", "all_confirm", "auto"], "off"),
            "guest_dm_review": (["rules", "model_and_rules"], "model_and_rules"),
            "guest_dm_on_review_error": (["confirm", "block"], "confirm"),
        }
        for name, (values, default) in strings.items():
            with self.subTest(name=name):
                field = properties[name]
                self.assertEqual(field["type"], "string")
                self.assertEqual(field["enum"], values)
                self.assertEqual(field["default"], default)

        arrays = {
            "guest_dm_project_summaries": (32, 200),
            "guest_dm_topic_summaries": (32, 200),
            "guest_dm_memory_files": (32, 200),
            "guest_dm_main_chat_summaries": (8, 12000),
        }
        for name, (max_items, max_length) in arrays.items():
            with self.subTest(name=name):
                field = properties[name]
                self.assertEqual(field["type"], "array")
                self.assertEqual(field["default"], [])
                self.assertEqual(field["maxItems"], max_items)
                self.assertEqual(field["items"], {"type": "string", "maxLength": max_length})

        self.assertEqual(properties["guest_dm_owner_note"]["default"], "")
        self.assertEqual(properties["guest_dm_owner_note"]["maxLength"], 2000)
        self.assertEqual(properties["guest_dm_review_prompt"]["type"], "string")
        self.assertEqual(properties["guest_dm_review_prompt"]["default"], "")
        self.assertEqual(properties["guest_dm_review_prompt"]["maxLength"], 4000)
        self.assertEqual(properties["guest_dm_prompt"]["type"], "string")
        self.assertEqual(properties["guest_dm_prompt"]["default"], "")
        self.assertEqual(properties["guest_dm_prompt"]["maxLength"], 4000)
        self.assertEqual(properties["guest_dm_hold_notice"]["type"], "string")
        self.assertEqual(properties["guest_dm_hold_notice"]["default"], "")
        self.assertEqual(properties["guest_dm_hold_notice"]["maxLength"], 500)
        self.assertEqual(properties["guest_dm_full_session"]["type"], "boolean")
        self.assertEqual(properties["guest_dm_full_session"]["default"], False)

        # The Hub decodes this key as []visitorRule (nwverse/persona larkxdm.receive); a string array would fail
        # that decode and silently drop every per-visitor rule. It is therefore a top-level flat object list, which
        # the Hub's schema accepts (plain object lists, nwverse/persona#26303) and scripts/config_form.py mirrors.
        rules = properties["guest_dm_visitor_rules"]
        self.assertEqual(rules["type"], "array")
        self.assertEqual(rules["maxItems"], 32)
        self.assertEqual(rules["default"], [])
        item = rules["items"]
        self.assertEqual(item["type"], "object")
        self.assertEqual(item["required"], ["sender_id", "rules"])
        self.assertEqual(set(item["properties"]), {"sender_id", "chat_id", "rules"})
        self.assertEqual(item["properties"]["sender_id"]["maxLength"], 128)
        self.assertEqual(item["properties"]["chat_id"]["maxLength"], 128)
        self.assertEqual(item["properties"]["rules"]["maxLength"], 2000)
        # The repository mirror must accept the shipped shape (the exact == manifests gate).
        import sys
        scripts_dir = Path(__file__).resolve().parents[3] / "scripts"
        sys.path.insert(0, str(scripts_dir))
        import config_form
        config_form.check(self.manifest)
        integers = {
            "guest_dm_per_sender_hourly": (1, 60, 8),
            "guest_dm_per_sender_daily": (1, 200, 30),
            "guest_dm_question_max_chars": (200, 4000, 2000),
            "guest_dm_max_answer_chars": (200, 3500, 3000),
            "guest_dm_conversation_idle_hours": (1, 168, 24),
        }
        for name, (minimum, maximum, default) in integers.items():
            with self.subTest(name=name):
                field = properties[name]
                self.assertEqual(field["type"], "integer")
                self.assertEqual((field["minimum"], field["maximum"], field["default"]),
                                 (minimum, maximum, default))
