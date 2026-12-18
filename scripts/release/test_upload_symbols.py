#!/usr/bin/env python3
"""upload_symbols.py: when it uploads an archive's dSYMs, how it hands sentry-cli the configuration, and that a release
never stops for its symbols (#34878). A stand-in sentry-cli records what it was given."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent / "test"))
import fake_exe  # noqa: E402
import upload_symbols as symbols  # noqa: E402

URL = "https://symbols.example.com"
TOKEN = "example-upload-token"

FAKE_CLI = """import json, os, sys
keep = {k: v for k, v in os.environ.items() if k.startswith(("SENTRY_", "PERSONA_SYMBOLS_"))}
with open(os.environ["FAKE_CLI_LOG"], "w") as f:
    json.dump({"argv": sys.argv[1:], "env": keep}, f)
if os.environ.get("FAKE_CLI_FAIL"):
    # What sentry-cli prints when it cannot reach the server (curl's words), naming the host in another case too.
    from urllib.parse import urlsplit
    url = os.environ["SENTRY_URL"]
    parts = urlsplit(url)
    print("error: API request failed", file=sys.stderr)
    print("  caused by: [7] Couldn't connect to server (Failed to connect to %s port %s after 0 ms: Connection refused)"
          % (parts.hostname, parts.port), file=sys.stderr)
    print("  while asking %s/api/0/organizations/acme/chunk-upload/ (%s) with %s" % (url.rstrip("/"), parts.netloc.upper(),
          os.environ["SENTRY_AUTH_TOKEN"]), file=sys.stderr)
    sys.exit(1)
print("Uploaded to " + os.environ["SENTRY_URL"])
"""


class UploadTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp(prefix="upload-symbols-"))
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(self.dir)], check=False))
        self.archive = self.dir / "Persona 42.xcarchive"
        (self.archive / "dSYMs" / "Persona.app.dSYM").mkdir(parents=True)
        (self.archive / "dSYMs" / "PersonaWidgets.appex.dSYM").mkdir()
        self.cli = fake_exe.write(self.dir / "sentry-cli", fake_exe.PYTHON + FAKE_CLI)
        self.log = self.dir / "cli.json"
        self.lines = []

    def env(self, **extra):
        env = {"PATH": os.environ.get("PATH", ""), "FAKE_CLI_LOG": str(self.log), "PERSONA_SYMBOLS_URL": URL,
               "PERSONA_SYMBOLS_ORG": "acme", "PERSONA_SYMBOLS_PROJECT": "persona-ios", "PERSONA_SYMBOLS_TOKEN": TOKEN,
               "PERSONA_SYMBOLS_CLI": str(self.cli), "SENTRY_PROJECT": "left-over"}
        env.update(extra)
        return {k: v for k, v in env.items() if v is not None}

    def run_upload(self, env):
        return symbols.upload(self.archive, env, out=self.lines.append)

    def called(self):
        return json.loads(self.log.read_text()) if self.log.exists() else None

    def test_not_configured_skips_and_succeeds(self):
        for missing in ("PERSONA_SYMBOLS_URL", "PERSONA_SYMBOLS_ORG", "PERSONA_SYMBOLS_PROJECT", "PERSONA_SYMBOLS_TOKEN"):
            with self.subTest(missing=missing):
                self.lines.clear()
                self.assertEqual(self.run_upload(self.env(**{missing: None})), 0)
                self.assertIsNone(self.called())
                self.assertEqual(self.lines, ["symbols: no Sentry-compatible backend configured (PERSONA_SYMBOLS_*); not uploaded"])
        self.assertEqual(self.run_upload(self.env(PERSONA_SYMBOLS_URL="  ")), 0)
        self.assertIsNone(self.called())

    def test_no_cli_or_no_dsyms_skips_and_succeeds(self):
        self.assertEqual(self.run_upload(self.env(PERSONA_SYMBOLS_CLI=str(self.dir / "missing"))), 0)
        self.assertEqual(self.run_upload(self.env(PERSONA_SYMBOLS_CLI=None, PATH=str(self.dir / "empty"))), 0)
        subprocess.run(["rm", "-rf", str(self.archive / "dSYMs")], check=True)
        self.assertEqual(self.run_upload(self.env()), 0)
        self.assertIsNone(self.called())
        self.assertEqual(self.lines, ["symbols: sentry-cli not found; not uploaded", "symbols: sentry-cli not found; not uploaded",
                                      "symbols: no dSYMs in Persona 42.xcarchive; not uploaded"])

    def test_an_upload_hands_the_configuration_through_the_environment(self):
        self.assertEqual(self.run_upload(self.env()), 0)
        called = self.called()
        self.assertEqual(called["argv"], ["debug-files", "upload", "--wait", str(self.archive / "dSYMs")])
        self.assertEqual(called["env"], {"SENTRY_URL": URL, "SENTRY_AUTH_TOKEN": TOKEN, "SENTRY_ORG": "acme",
                                         "SENTRY_PROJECT": "persona-ios"})
        self.assertEqual(self.lines, ["symbols: uploading 2 dSYM(s) of Persona 42.xcarchive", "symbols: uploaded"])

    def test_the_token_may_come_from_a_file(self):
        secret = self.dir / "token"
        secret.write_text(TOKEN + "\n")
        self.assertEqual(self.run_upload(self.env(PERSONA_SYMBOLS_TOKEN=None, PERSONA_SYMBOLS_TOKEN_FILE=str(secret))), 0)
        self.assertEqual(self.called()["env"]["SENTRY_AUTH_TOKEN"], TOKEN)
        self.log.unlink()
        self.assertEqual(self.run_upload(self.env(PERSONA_SYMBOLS_TOKEN=None, PERSONA_SYMBOLS_TOKEN_FILE=str(self.dir / "none"))), 0)
        self.assertIsNone(self.called())

    def test_an_unreachable_backend_is_reported_without_its_host_address_or_token(self):
        cases = {"https://symbols.example.com:7180/": "symbols.example.com",
                 "http://203.0.113.7:7180": "203.0.113.7",
                 "https://uploader:hunter2@Symbols.Example.com": "symbols.example.com"}
        for url, host in cases.items():
            with self.subTest(url=url):
                self.lines.clear()
                self.assertEqual(self.run_upload(self.env(FAKE_CLI_FAIL="1", PERSONA_SYMBOLS_URL=url)), 1)
                text = "\n".join(self.lines)
                self.assertIn("symbols: upload failed (sentry-cli exit 1)", text)
                self.assertIn("Failed to connect to <host> port", text)
                self.assertIn("while asking <backend>/api/0/organizations/acme/chunk-upload/ (<host>) with <token>", text)
                for leak in (host, host.upper(), TOKEN, "hunter2", "uploader", ":7180"):
                    self.assertNotIn(leak.lower(), text.lower())

    def test_the_hidden_values_are_the_configurations_own(self):
        env = {"SENTRY_URL": "https://ops:pw@Symbols.Example.com:8443/", "SENTRY_AUTH_TOKEN": TOKEN}
        hidden = symbols.secrets(env, resolve=lambda host: ["198.51.100.4", "2001:db8::4"] if host == "symbols.example.com" else [])
        self.assertEqual(dict(hidden), {
            TOKEN: "<token>", "https://ops:pw@Symbols.Example.com:8443": "<backend>", "ops": "<credentials>",
            "pw": "<credentials>", "ops:pw@Symbols.Example.com:8443": "<host>", "Symbols.Example.com:8443": "<host>",
            "symbols.example.com": "<host>", "198.51.100.4": "<host>", "2001:db8::4": "<host>"})
        self.assertEqual([len(v) for v, _ in hidden], sorted((len(v) for v, _ in hidden), reverse=True))
        line = "connect 198.51.100.4 / [2001:db8::4] / SYMBOLS.EXAMPLE.COM:8443 refused (token " + TOKEN + ")"
        self.assertEqual(symbols.scrub(line, hidden), "connect <host> / [<host>] / <host> refused (token <token>)")
        # A host without a scheme is still a host; nothing configured hides nothing.
        self.assertIn(("203.0.113.7:7180", "<host>"), symbols.secrets({"SENTRY_URL": "203.0.113.7:7180"}, resolve=lambda h: []))
        self.assertEqual(symbols.secrets({}, resolve=lambda h: ["x"]), [])

    def test_the_command_line_needs_one_archive(self):
        done = subprocess.run([sys.executable, str(HERE / "upload_symbols.py")], capture_output=True, text=True)
        self.assertEqual(done.returncode, 2)
        env = {k: v for k, v in os.environ.items() if not k.startswith("PERSONA_SYMBOLS_")}
        done = subprocess.run([sys.executable, str(HERE / "upload_symbols.py"), str(self.archive)], capture_output=True,
                              text=True, env=env)
        self.assertEqual((done.returncode, done.stdout.strip()),
                         (0, "symbols: no Sentry-compatible backend configured (PERSONA_SYMBOLS_*); not uploaded"))


class ReleaseScriptTest(unittest.TestCase):
    def test_release_sh_runs_it_after_the_archive_checks_and_goes_on_when_it_fails(self):
        text = (HERE / "release.sh").read_text()
        lines = [line.strip() for line in text.splitlines() if "upload_symbols.py" in line and not line.strip().startswith("#")]
        self.assertEqual(len(lines), 1, lines)
        self.assertIn('"$ARCHIVE"', lines[0])
        self.assertIn("||", lines[0])
        self.assertLess(text.index("check_swift_conformances.py \"$APP/Persona\""), text.index(lines[0]))
        self.assertLess(text.index(lines[0]), text.index("xcodebuild -exportArchive"))


if __name__ == "__main__":
    unittest.main()
