"""redact_transcript.py runs on macOS's own Python 3.9 (#579): its datetime.fromisoformat takes only 3 or 6 fraction
digits, while Go writes RFC 3339 times with 0 to 9 (trailing zeros dropped)."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "test"))
import file_modes  # noqa: E402

spec = importlib.util.spec_from_file_location("redact_transcript", Path(__file__).with_name("redact_transcript.py"))
redact = importlib.util.module_from_spec(spec)
spec.loader.exec_module(redact)


class TimestampTests(unittest.TestCase):
    def test_any_number_of_fraction_digits(self):
        r = redact.Redactor()
        self.assertEqual(r.ts("2026-03-01T10:00:01Z"), "2026-01-01T00:00:00.000Z")  # the first time moves to 2026-01-01
        for stamp, shifted in [("2026-03-01T10:00:01.5Z", "2026-01-01T00:00:00.500Z"),
                               ("2026-03-01T10:00:01.12Z", "2026-01-01T00:00:00.120Z"),
                               ("2026-03-01T10:00:01.1234Z", "2026-01-01T00:00:00.123Z"),
                               ("2026-03-01T10:00:01.123456789Z", "2026-01-01T00:00:00.123Z")]:
            with self.subTest(stamp=stamp):
                self.assertEqual(r.ts(stamp), shifted)

    def test_offset_rfc3339_timestamps_shift_to_utc_without_leaking_timezone(self):
        r = redact.Redactor()
        out = r.obj({
            "timestamp": "2026-03-01T18:00:01+08:00",
            "created_at": "2026-03-01T18:00:03.25+08:00",
            "message": {
                "content": "started 2026-03-01T03:00:06.5-07:00 finished 2026-03-01T10:00:11z",
            },
        })
        self.assertEqual(out["timestamp"], "2026-01-01T00:00:00.000Z")
        self.assertEqual(out["created_at"], "2026-01-01T00:00:02.250Z")
        self.assertIn("2026-01-01T00:00:05.500Z", out["message"]["content"])
        self.assertIn("2026-01-01T00:00:10.000Z", out["message"]["content"])
        self.assertNotIn("+08:00", json.dumps(out))
        self.assertNotIn("-07:00", json.dumps(out))

    def test_image_content_blocks_replace_base64_payload_with_1x1_png(self):
        r = redact.Redactor()
        raw_b64 = "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo="
        out = r.obj({
            "content": [
                {"type": "image", "mimeType": "image/png", "data": raw_b64},
                {"type": "image", "media_type": "image/jpeg", "data": raw_b64},
                {"kind": "image", "image": {"mime": "image/webp", "data": raw_b64}},
                {"type": "progress", "data": "still running"},
            ],
        })
        self.assertEqual(out["content"][0]["data"], redact.PNG_1x1)
        self.assertEqual(out["content"][1]["data"], redact.PNG_1x1)
        self.assertEqual(out["content"][2]["image"]["data"], redact.PNG_1x1)
        self.assertNotEqual(out["content"][3]["data"], redact.PNG_1x1)


class KeptAsIsTests(unittest.TestCase):
    """`--words` is the review step before a fixture is committed, so it lists every string the output keeps as is."""

    def test_every_verbatim_string_is_listed_with_its_reason(self):
        r = redact.Redactor()
        out = r.obj({"type": "user", "version": "2.1.0", "model": "claude-placeholder", "name": "mcp__srv__tool",
                     "filePath": "/home/someone/notes.cfgx",
                     "message": {"content": '<example_note kind="x">hello</example_note>'},
                     "toolUseResult": {"example_key": {"ok": True}}})
        self.assertEqual(out["toolUseResult"], {"example_key": {"ok": True}})
        for why, kept in [("key", "example_key"), ("key", "toolUseResult"), ("enum", "user"), ("version", "2.1.0"),
                          ("model", "claude-placeholder"), ("tool", "mcp"), ("tag", "example_note"), ("tag", "kind"),
                          ("ext", ".cfgx")]:
            with self.subTest(kept=kept):
                self.assertIn(kept, r.kept.get(why, set()))
        report = r.kept_report()
        self.assertTrue(report.startswith("kept as is: "), report)
        self.assertIn("kept as is (key): ", report)
        self.assertIn("example_note", report)

    def test_an_enum_value_naming_a_host_or_url_is_redacted(self):
        r = redact.Redactor()
        for key, value in [("source", "git.example.invalid:team/repo"), ("channel", "https://example.invalid/x"),
                           ("action", "host.example.invalid/path")]:
            with self.subTest(value=value):
                out = r.value(key, value)
                self.assertNotEqual(out, value)
                self.assertNotIn("invalid", out)
                self.assertNotIn(value, r.kept.get("enum", set()))
        for key, value in [("media_type", "image/png"), ("type", "user"), ("type", "response.completed")]:
            with self.subTest(value=value):
                self.assertEqual(r.value(key, value), value)
                self.assertIn(value, r.kept["enum"])

    def test_an_id_prefix_word_followed_by_letters_is_not_kept(self):
        # Ids keep only their known prefix (msg_, toolu_, ws, ...): a word that merely starts with one gets a new body.
        r = redact.Redactor()
        self.assertEqual(r.new_id("toolu_01AbCdEfGh")[:6], "toolu_")
        for word in ["requirements", "wsplaceholder"]:
            with self.subTest(word=word):
                self.assertNotIn(word, r.text(f"see {word} here"))

    def test_longer_remapped_ips_and_ids_are_not_truncated_by_shorter_prefixes(self):
        r = redact.Redactor()
        ips = [f"10.0.0.{i}" for i in range(1, 105)]
        redacted = r.text(" ".join(ips))
        tokens = redacted.split()
        self.assertEqual(tokens, [r.ids[ip] for ip in ips])
        self.assertNotIn("0", r.kept.get("word", set()))

        r2 = redact.Redactor()
        r2.ids["msg_12345678"] = "msg_ABCDEFGH"
        r2.ids["msg_1234567890"] = "msg_ABCDEFGHIJ"
        self.assertEqual(r2.text("msg_12345678 msg_1234567890"), "msg_ABCDEFGH msg_ABCDEFGHIJ")

    def test_later_fields_reuse_mappings_without_scanning_session_history(self):
        class LookupOnly(dict):
            def values(self):
                raise AssertionError("scanned all previous replacements")

        r = redact.Redactor()
        stamp = "2026-03-01T10:00:01Z"
        message = r.obj({"id": "msg_12345678", "timestamp": stamp})
        address = r.text("192.0.2.99")
        r.ids = LookupOnly(r.ids)
        self.assertEqual(r.text("Read"), "Read")
        self.assertEqual(r.text(f'<note at="{stamp}">msg_12345678 192.0.2.99 192.0.2.98</note>'),
                         f'<note at="{message["timestamp"]}">{message["id"]} {address} 192.0.2.2</note>')

    def test_remapped_uuid_starting_with_fc_is_not_corrupted_by_prefixed_id_pass(self):
        r = redact.Redactor()
        orig = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
        mapped = "11111111-2222-3333-4444-fc0123456789"
        r.ids[orig] = mapped
        out = r.obj({"uuid": orig, "message": {"content": f"session {orig} ok"}})
        self.assertEqual(out["uuid"], mapped)
        self.assertEqual(out["message"]["content"].split()[1], mapped)
        self.assertIsNotNone(redact.UUID_RE.fullmatch(out["message"]["content"].split()[1]))

    def test_malformed_rfc3339_timestamps_are_redacted_without_crashing(self):
        r = redact.Redactor()
        text = r.text("bad 0000-00-00T00:00:00Z and 2026-02-30T12:00:00Z and 2026-01-01T00:00:00+25:00")
        self.assertNotIn("2026-02-30", text)
        self.assertNotIn("+25:00", text)
        out = r.obj({"timestamp": "2026-02-30T12:00:00Z", "created_at": "0000-00-00T00:00:00Z"})
        self.assertNotIn("2026-02-30", out["timestamp"])
        self.assertNotIn("0000-00-00", out["created_at"])


class RangeTests(unittest.TestCase):
    def test_utf8_bom_keeps_the_first_selected_line(self):
        with tempfile.TemporaryDirectory() as directory:
            source, output = Path(directory) / "source.jsonl", Path(directory) / "output.jsonl"
            original = '{"type":"user","line":1}\r\n{"type":"assistant","line":2}\r\n'.encode("utf-8-sig")
            source.write_bytes(original)
            output.write_bytes(b"previous\n")
            run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output), f"{source}:1"],
                                 capture_output=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertEqual(json.loads(output.read_text(encoding="utf-8")), {"type": "user", "line": 1})
            self.assertEqual(source.read_bytes(), original)

    def test_parse_keeps_sorted_intervals(self):
        path, ranges = redact.parse_spec("fixture.jsonl:8000,1-5000,2-7")
        self.assertEqual(path, "fixture.jsonl")
        self.assertEqual(ranges, [range(1, 5001), range(2, 8), range(8000, 8001)])

    def test_range_selection_preserves_source_order_without_duplicates(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, output = root / "source.jsonl", root / "output.jsonl"
            source.write_text("".join(json.dumps({"line": i}) + "\n" for i in range(1, 12)))
            selection = str(source) + ":7,4-5,2-4,3,10-200"
            run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output), selection],
                                 capture_output=True, text=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertEqual([json.loads(line)["line"] for line in output.read_text().splitlines()],
                             [2, 3, 4, 5, 7, 10, 11])

    def test_invalid_selection_is_reported_before_replacing_existing_output(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            first, second, output = root / "first.jsonl", root / "second.jsonl", root / "output.jsonl"
            first.write_text('{"line":1}\n')
            second.write_text('{"line":2}\n')
            for suffix in ("4-2", "0", "0-2", "1,4-2", "1,,2", "1-", "-2", "1--2"):
                with self.subTest(suffix=suffix):
                    output.write_text("existing output\n")
                    run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output),
                                          str(first), f"{second}:{suffix}"], capture_output=True, text=True, timeout=10)
                    self.assertEqual((run.returncode, output.read_text()), (2, "existing output\n"), run.stderr)
                    self.assertIn("invalid line selection", run.stderr)
                    self.assertNotIn("Traceback", run.stderr)

    def test_colon_in_a_filename_is_not_itself_a_selector(self):
        self.assertEqual(redact.parse_spec("fixture:copy.jsonl"), ("fixture:copy.jsonl", None))
        self.assertEqual(redact.parse_spec("fixture:copy.jsonl:1"), ("fixture:copy.jsonl", [range(1, 2)]))


class OutputTests(unittest.TestCase):
    def test_selection_entirely_past_eof_does_not_replace_output(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            first, source, output = (root / name for name in ("first.jsonl", "short.jsonl", "output.jsonl"))
            first.write_text('{"line":1}\n')
            command = [sys.executable, "-B", redact.__file__, "-o", str(output), str(first), f"{source}:4,3-6"]
            for data, lines, existing in (("", 0, False), ('{"line":1}\ninvalid', 2, True)):
                with self.subTest(lines=lines):
                    source.write_text(data)
                    output.unlink(missing_ok=True)
                    if existing:
                        output.write_text("keep this output\n")
                    before = set(root.iterdir())
                    run = subprocess.run(command, capture_output=True, text=True, timeout=10)
                    self.assertEqual(run.returncode, 2, run.stderr)
                    self.assertIn(f"has {lines} physical lines", run.stderr)
                    self.assertIn("starts at line 3", run.stderr)
                    self.assertEqual(set(root.iterdir()), before)
                    if existing:
                        self.assertEqual(output.read_text(), "keep this output\n")

    def test_selection_of_a_physical_line_can_produce_no_records(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, output = root / "input.jsonl", root / "output.jsonl"
            source.write_text('{"line":1}\ninvalid')
            run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output), f"{source}:2-3"],
                                 capture_output=True, text=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertEqual(output.read_text(), "")

    def test_failed_later_source_never_publishes_a_partial_fixture(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, invalid = root / "valid.jsonl", root / "not-a-transcript"
            output = root / "output.jsonl"
            original = '{"line":1}\n'
            source.write_text(original)
            invalid.mkdir()
            command = [sys.executable, "-B", redact.__file__, "-o", str(output), str(source), str(invalid)]
            for exists in (True, False):
                with self.subTest(existing_output=exists):
                    output.unlink(missing_ok=True)
                    if exists:
                        output.write_text("keep this output\n")
                    before = set(root.iterdir())
                    run = subprocess.run(command, capture_output=True, text=True, timeout=10)
                    self.assertNotEqual(run.returncode, 0)
                    self.assertEqual(set(root.iterdir()), before)
                    if exists:
                        self.assertEqual(output.read_text(), "keep this output\n")
                    self.assertEqual(source.read_text(), original)

    def test_replacing_a_separate_symlink_target_keeps_link_and_mode(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, target, link = (root / name for name in ("source.jsonl", "target.jsonl", "link.jsonl"))
            source.write_text('{"line":1}\n')
            target.write_text("old output")
            target.chmod(0o600)
            link.symlink_to(target.name)
            run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(link), str(source)],
                                 capture_output=True, text=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertTrue(link.is_symlink())
            file_modes.assert_mode(self, target, 0o600)
            self.assertEqual(json.loads(target.read_text()), {"line": 1})

    def test_skips_non_record_lines_and_keeps_later_valid_entries(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, output = root / "source.jsonl", root / "output.jsonl"
            rows = ['{"type":"user","line":1}', "null", "[]", "42", '"text"', "{",
                    '{"type":"api-request","line":7}', '{"type":"assistant","line":8}']
            original = "\n".join(rows) + "\n"
            source.write_text(original)
            run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output), str(source)],
                                 capture_output=True, text=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertEqual([json.loads(line) for line in output.read_text().splitlines()],
                             [{"type": "user", "line": 1}, {"type": "assistant", "line": 8}])
            self.assertEqual(source.read_text(), original)

    def test_refuses_output_alias_of_an_input(self):
        transcript = b'{"type":"user","signature":"synthetic fixture"}\n'
        for alias in ("direct", "symlink", "hardlink"):
            with self.subTest(alias=alias), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                first, source = root / "first.jsonl", root / "source.jsonl"
                first.write_bytes(transcript)
                source.write_bytes(transcript)
                output = root / "output.jsonl"
                if alias == "direct":
                    output = source
                elif alias == "symlink":
                    output.symlink_to(source.name)
                else:
                    os.link(source, output)
                run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output),
                                      str(first), str(source) + ":1"], capture_output=True, text=True, timeout=10)
                self.assertEqual(source.read_bytes(), transcript)
                self.assertEqual(first.read_bytes(), transcript)
                self.assertTrue(output.samefile(source))
                self.assertEqual(run.returncode, 2, run.stderr)
                self.assertIn("output must not refer to an input transcript", run.stderr)

    def test_overwrites_existing_separate_output(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, output = root / "source.jsonl", root / "output.jsonl"
            transcript = '{"type":"user","signature":"synthetic fixture"}\n'
            source.write_text(transcript)
            output.write_text("old output")
            run = subprocess.run([sys.executable, "-B", redact.__file__, "-o", str(output), str(source)],
                                 capture_output=True, text=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
            self.assertEqual(json.loads(output.read_text()), {"type": "user", "signature": ""})
            self.assertEqual(source.read_text(), transcript)


if __name__ == "__main__":
    unittest.main()
