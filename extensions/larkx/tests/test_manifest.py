import json
import sys
import unittest
from pathlib import Path


class ManifestTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        root = Path(__file__).resolve().parents[1]
        src = str(root / "src")
        if src not in sys.path:
            sys.path.insert(0, src)
        path = root / "persona-extension.json"
        cls.manifest = json.loads(path.read_text(encoding="utf-8"))

    def test_release_version(self):
        self.assertEqual(self.manifest["version"], "0.32.1")

    def test_persona_floor_supports_configuration_sections(self):
        requirement = self.manifest["engines"].get("persona", "")
        self.assertRegex(requirement, r"\A>=[0-9]{12}\Z")
        self.assertGreaterEqual(int(requirement[2:]), 202611250000)

    def test_local_file_args_require_a_supporting_hub(self):
        items = self.manifest["contributes"]["connectors"]
        self.assertEqual(
            [arg for item in items for arg in item.get("local_file_args", [])],
            ["image", "file"],
        )
        requirement = int(self.manifest["engines"]["persona"][2:])
        self.assertGreaterEqual(requirement, 202612281734)

    def test_agent_tools_is_an_explicit_read_only_allowlist(self):
        connectors = self.manifest["contributes"]["connectors"]
        tools = connectors[0]["agent_tools"]
        self.assertEqual(
            tools,
            [
                "larkx_status",
                "larkx_chats",
                "larkx_messages",
                "larkx_pinned",
                "larkx_history",
                "larkx_context",
                "larkx_search_messages",
                "larkx_message_emotions",
                "larkx_members",
                "larkx_search_docs",
                "larkx_read_doc",
                "larkx_thread",
                "larkx_search",
            ],
        )
        self.assertNotIn("*", tools)
        self.assertFalse(any("*" in name for name in tools))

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
            "bot_mention_wake": "channel",
            "agent_trusted_rules": "channel",
            "reaction_triggers": "channel",
            "guest_dm_plain": "advanced",
            "guest_group_scope": "advanced",
            "guest_groups": "advanced",
            "guest_excluded_groups": "advanced",
            "guest_topic_allow": "advanced",
            "guest_topic_deny": "advanced",
            "guest_topic_overrides": "advanced",
            "guest_sender_rules": "advanced",
            "guest_group_rules": "advanced",
            "guest_dm_enabled": "channel",
            "guest_dm_allowed_senders": "channel",
            "guest_dm_allowed_chats": "channel",
            "guest_dm_reply_suffix": "channel",
            "guest_dm_progress": "advanced",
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
            "guest_reply_delay_seconds": "advanced",
            "guest_owner_takeover_cooldown_seconds": "advanced",
            "guest_followup_debounce_seconds": "advanced",
            "agent_group_topics": "channel",
            "agent_reply_in_thread": "channel",
            "agent_quoted_reply_target": "channel",
            "command_hooks": "advanced",
            "command_hook_url": "advanced",
            "command_hook_targets": "advanced",
            "mention_hook_targets": "advanced",
            "command_hook_context": "advanced",
            "command_hook_quote": "advanced",
            "message_retention_days": "advanced",
            "keep_recalled_messages": "advanced",
            "perspective_enabled": "advanced",
            "perspective_mode": "advanced",
            "perspective_profile_file": "advanced",
            "perspective_inline_notes": "advanced",
            "perspective_use_memory_hints": "advanced",
        }
        self.assertEqual(actual, expected)

    def test_guest_dm_progress_is_off_by_default_and_localized(self):
        field = self.manifest["configuration"]["properties"]["guest_dm_progress"]
        self.assertEqual(field["type"], "boolean")
        self.assertIs(field["default"], False)
        for language in ("en", "zh-Hans", "ja"):
            with self.subTest(language=language):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                labels = json.loads(path.read_text(encoding="utf-8"))["configuration"]["guest_dm_progress"]
                self.assertTrue(labels["title"])
                self.assertTrue(labels["description"])

    def test_bot_mention_settings_are_localized(self):
        properties = self.manifest["configuration"]["properties"]
        self.assertIs(properties["bot_mention_wake"]["default"], False)
        targets = properties["mention_hook_targets"]
        self.assertEqual(targets["default"], [])
        self.assertEqual(targets["items"], properties["command_hook_targets"]["items"])
        for language in ("en", "zh-Hans", "ja"):
            path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
            settings = json.loads(path.read_text(encoding="utf-8"))["configuration"]
            for name in ("bot_mention_wake", "mention_hook_targets"):
                with self.subTest(language=language, name=name):
                    self.assertTrue(settings[name]["title"])
                    self.assertTrue(settings[name]["description"])

    def test_guest_reply_suffix_is_optional_and_localized(self):
        properties = self.manifest["configuration"]["properties"]
        field = properties["guest_dm_reply_suffix"]
        self.assertEqual(field["type"], "string")
        self.assertEqual(field["default"], "")
        self.assertEqual(field["maxLength"], properties["agent_reply_suffix"]["maxLength"])
        for language in ("en", "zh-Hans", "ja"):
            with self.subTest(language=language):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                labels = json.loads(path.read_text(encoding="utf-8"))["configuration"]["guest_dm_reply_suffix"]
                self.assertTrue(labels["title"])
                self.assertTrue(labels["description"])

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
        scripts_dir = Path(__file__).resolve().parents[3] / "scripts" / "extensions"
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

    def test_agent_trusted_rules_matches_persona_object_list_contract(self):
        rules = self.manifest["configuration"]["properties"]["agent_trusted_rules"]
        self.assertEqual(rules["type"], "array")
        self.assertEqual(rules["section"], "channel")
        self.assertEqual(rules["default"], [])
        self.assertEqual(rules["maxItems"], 64)
        item = rules["items"]
        self.assertEqual(item["type"], "object")
        self.assertNotIn("default", item)
        self.assertEqual(item["required"], ["sender_id", "scope"])
        props = item["properties"]
        self.assertEqual(
            set(props),
            {"sender_id", "scope", "chat_id", "prefixes", "allow_mention", "require_mention", "allow_bot"},
        )
        for sub_name, sub_field in props.items():
            with self.subTest(subfield=sub_name):
                self.assertIn(sub_field["type"], ("string", "boolean", "integer", "number"))
        self.assertEqual(props["sender_id"]["type"], "string")
        self.assertEqual(props["sender_id"]["minLength"], 1)
        self.assertEqual(props["sender_id"]["maxLength"], 200)
        import re
        sender_re = re.compile(props["sender_id"]["pattern"])
        self.assertIsNotNone(sender_re.fullmatch("*"))
        self.assertIsNotNone(sender_re.fullmatch("u_trusted_1"))
        for bad_sender in ("", "ou_*", "*123", "**", "bad id", " * "):
            self.assertIsNone(sender_re.fullmatch(bad_sender), bad_sender)
        self.assertEqual([choice["const"] for choice in props["scope"]["oneOf"]], ["chat", "dm", "group", "all"])
        self.assertEqual(props["chat_id"]["type"], "string")
        self.assertEqual(props["chat_id"]["maxLength"], 200)
        self.assertEqual(props["prefixes"]["type"], "string")
        self.assertEqual(props["prefixes"]["maxLength"], 500)
        self.assertEqual(props["allow_mention"]["type"], "boolean")
        self.assertEqual(props["require_mention"]["type"], "boolean")
        self.assertEqual(props["allow_bot"]["type"], "boolean")
        for language in ("en", "zh-Hans", "ja"):
            with self.subTest(language=language):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                labels = json.loads(path.read_text(encoding="utf-8"))["configuration"]["agent_trusted_rules"]
                self.assertTrue(labels["title"])
                self.assertTrue(labels["description"])
                self.assertEqual(set(labels["properties"]), set(props))
                self.assertIn("*", labels["properties"]["sender_id"]["description"])
                self.assertTrue(labels["properties"]["allow_bot"]["title"])
                self.assertTrue(labels["properties"]["allow_bot"]["description"])
        import sys
        scripts_dir = Path(__file__).resolve().parents[3] / "scripts" / "extensions"
        if str(scripts_dir) not in sys.path:
            sys.path.insert(0, str(scripts_dir))
        import config_form
        config_form.check(self.manifest)

    def test_reaction_triggers_are_off_by_default_and_localized(self):
        import sys
        sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))
        from larkx_persona import reaction_triggers as rt
        rules = self.manifest["configuration"]["properties"]["reaction_triggers"]
        self.assertEqual((rules["type"], rules["default"], rules["maxItems"]), ("array", [], rt.RULES_MOST))
        self.assertEqual(rules["items"]["required"], ["emoji"])
        props = rules["items"]["properties"]
        self.assertEqual(set(props), rt.RULE_FIELDS)
        self.assertEqual([c["const"] for c in props["scope"]["oneOf"]], list(rt.SCOPES))
        self.assertEqual([c["const"] for c in props["reply_target"]["oneOf"]], list(rt.REPLY_TARGETS))
        self.assertEqual((props["context_messages"]["minimum"], props["context_messages"]["maximum"]), (0, rt.CONTEXT_MOST))
        self.assertEqual(props["prompt"]["maxLength"], rt.PROMPT_MOST)
        for language in ("en", "zh-Hans", "ja"):
            with self.subTest(language=language):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                data = json.loads(path.read_text(encoding="utf-8"))
                labels = data["configuration"]["reaction_triggers"]
                self.assertTrue(labels["title"] and labels["description"])
                self.assertEqual(set(labels["properties"]), set(props))
                for name in ("scope", "reply_target"):
                    self.assertEqual(set(labels["properties"][name]["choices"]),
                                     {c["const"] for c in props[name]["oneOf"]})
                self.assertNotIn("larkx_reaction", data.get("channel") or {})

    def test_legacy_reaction_trigger_configs_pass_base_and_head_schema_validation(self):
        import subprocess
        import sys
        scripts_dir = Path(__file__).resolve().parents[3] / "scripts" / "extensions"
        if str(scripts_dir) not in sys.path:
            sys.path.insert(0, str(scripts_dir))
        import config_form

        repo_root = Path(__file__).resolve().parents[3]
        base_manifest = None
        proc = subprocess.run(
            ["git", "-C", str(repo_root), "show", "21ccba7d2:extensions/larkx/persona-extension.json"],
            capture_output=True, text=True, check=False,
        )
        if proc.returncode == 0 and proc.stdout.strip():
            base_manifest = json.loads(proc.stdout)

        head_fields = {f["name"]: f for f in config_form.parse(self.manifest["configuration"])}
        head_field = head_fields["reaction_triggers"]
        base_field = (
            {f["name"]: f for f in config_form.parse(base_manifest["configuration"])}["reaction_triggers"]
            if base_manifest is not None else None
        )
        legacy_configs = (
            [],
            [{"emoji": "Pin"}],
            [{"emoji": "Pin", "prompt": "check", "scope": "group", "context_messages": 6}],
            [{"emoji": "Pin", "reply_target": "private"}],
            [{"emoji": "VRHeadset", "reply_target": "self_chat", "prompt": "follow up"}],
            [{"emoji": "Pin"}, {"emoji": "LGTM", "reply_target": "private"}, {"emoji": "OK", "reply_target": "self_chat"}],
        )
        for cfg in legacy_configs:
            with self.subTest(cfg=cfg):
                if base_field is not None:
                    self.assertEqual(config_form.value_error(base_field, cfg), "")
                self.assertEqual(config_form.value_error(head_field, cfg), "")
        for active_cfg in (
            [{"emoji": "Pin", "reply_target": "source_chat"}],
            [{"emoji": "Typing", "reply_target": "source_chat", "prompt": "follow up"}],
        ):
            self.assertEqual(config_form.value_error(head_field, active_cfg), "")

    def test_reaction_triggers_share_the_main_larkx_channel(self):
        channels = {c["id"]: c for c in self.manifest["contributes"]["channel"]}
        self.assertEqual(set(channels), {"larkx"})
        channel = channels["larkx"]
        self.assertEqual((channel["kind"], channel["connector"]), ("im", "larkx"))
        self.assertTrue(channel["capabilities"].get("threads"))
        self.assertTrue(channel["capabilities"].get("push"))
        folder = Path(__file__).resolve().parents[1] / "l10n"
        descriptions = set()
        for language in ("en", "ja", "zh-Hans"):
            data = json.loads((folder / (language + ".json")).read_text(encoding="utf-8"))
            self.assertNotIn("larkx_reaction", data.get("channel") or {})
            entry = data["channel"]["larkx"]
            self.assertTrue(entry["name"] and entry["description"])
            self.assertLessEqual(len(entry["name"]), 40)
            descriptions.add(entry["description"])
        self.assertEqual(len(descriptions), 3)

    def test_guest_rules_are_optional_localized_scalar_rows(self):
        for key, identity in (("guest_sender_rules", "sender_id"), ("guest_group_rules", "chat_id")):
            field = self.manifest["configuration"]["properties"][key]
            self.assertEqual(field["default"], [])
            self.assertEqual(field["items"]["required"], [identity])
            props = field["items"]["properties"]
            self.assertEqual(props["mode"]["enum"], ["inherit", "off", "shadow", "all_confirm", "auto"])
            for language in ("en", "zh-Hans", "ja"):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                labels = json.loads(path.read_text(encoding="utf-8"))["configuration"][key]
                self.assertTrue(labels["description"])
                self.assertEqual(set(labels["properties"]), set(props))
                self.assertTrue(all(item["title"] for item in labels["properties"].values()))

    def test_guest_pacing_is_off_by_default_bounded_and_localized(self):
        from larkx_persona import guest_pace
        properties = self.manifest["configuration"]["properties"]
        for name, default, maximum in (
                ("guest_reply_delay_seconds", 0, guest_pace.DELAY_MOST),
                ("guest_owner_takeover_cooldown_seconds", guest_pace.COOLDOWN_SECONDS, guest_pace.COOLDOWN_MOST),
                ("guest_followup_debounce_seconds", 0, guest_pace.DEBOUNCE_MOST)):
            with self.subTest(name=name):
                field = properties[name]
                self.assertEqual((field["type"], field["minimum"], field["default"], field["maximum"]),
                                 ("integer", 0, default, maximum))
                for language in ("en", "zh-Hans", "ja"):
                    path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                    labels = json.loads(path.read_text(encoding="utf-8"))["configuration"][name]
                    self.assertTrue(labels["title"] and labels["description"])
                    if language == "zh-Hans":
                        self.assertEqual(labels, {key: field[key] for key in ("title", "description")})

    def test_keep_recalled_messages_is_default_off_advanced_and_localized(self):
        field = self.manifest["configuration"]["properties"]["keep_recalled_messages"]
        self.assertEqual(field["type"], "boolean")
        self.assertEqual(field["section"], "advanced")
        self.assertIs(field["default"], False)
        for language in ("en", "zh-Hans", "ja"):
            with self.subTest(language=language):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                labels = json.loads(path.read_text(encoding="utf-8"))["configuration"]["keep_recalled_messages"]
                self.assertTrue(labels["title"])
                self.assertTrue(labels["description"])

    def test_perspective_options_are_default_off_bounded_and_localized(self):
        props = self.manifest["configuration"]["properties"]
        self.assertEqual(props["perspective_enabled"]["type"], "boolean")
        self.assertIs(props["perspective_enabled"]["default"], False)
        self.assertEqual(props["perspective_enabled"]["section"], "advanced")

        mode = props["perspective_mode"]
        self.assertEqual(mode["type"], "string")
        self.assertEqual(mode["default"], "draft_confirm")
        self.assertEqual(mode["section"], "advanced")
        self.assertEqual([choice["const"] for choice in mode["oneOf"]], ["draft_confirm", "direct"])

        profile_file = props["perspective_profile_file"]
        self.assertEqual(profile_file["type"], "string")
        self.assertEqual(profile_file["default"], "")
        self.assertEqual(profile_file["maxLength"], 200)
        self.assertEqual(profile_file["section"], "advanced")

        inline_notes = props["perspective_inline_notes"]
        self.assertEqual(inline_notes["type"], "string")
        self.assertEqual(inline_notes["default"], "")
        self.assertEqual(inline_notes["maxLength"], 4000)
        self.assertEqual(inline_notes["section"], "advanced")

        memory_hints = props["perspective_use_memory_hints"]
        self.assertEqual(memory_hints["type"], "boolean")
        self.assertIs(memory_hints["default"], True)
        self.assertEqual(memory_hints["section"], "advanced")

        keys = (
            "perspective_enabled",
            "perspective_mode",
            "perspective_profile_file",
            "perspective_inline_notes",
            "perspective_use_memory_hints",
        )
        for language in ("en", "zh-Hans", "ja"):
            with self.subTest(language=language):
                path = Path(__file__).resolve().parents[1] / "l10n" / (language + ".json")
                cfg = json.loads(path.read_text(encoding="utf-8"))["configuration"]
                for key in keys:
                    self.assertIn(key, cfg)
                    self.assertTrue(cfg[key]["title"])
                    self.assertTrue(cfg[key]["description"])
                self.assertEqual(set(cfg["perspective_mode"]["choices"]), {"draft_confirm", "direct"})
                self.assertTrue(all(cfg["perspective_mode"]["choices"].values()))

        import sys
        scripts_dir = Path(__file__).resolve().parents[3] / "scripts" / "extensions"
        if str(scripts_dir) not in sys.path:
            sys.path.insert(0, str(scripts_dir))
        import config_form
        config_form.check(self.manifest)
