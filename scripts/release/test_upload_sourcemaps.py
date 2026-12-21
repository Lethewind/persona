#!/usr/bin/env python3
"""upload_sourcemaps.py: when it uploads a web build's source maps, under which release and names, how it hands
sentry-cli the configuration, and that a deploy never stops for them. A stand-in for sentry-cli records each call."""
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import upload_sourcemaps as maps  # noqa: E402

URL = "https://symbols.example.com"
TOKEN = "example-upload-token"


class Calls:
    """A stand-in for subprocess.run that records each call and answers as told."""

    def __init__(self, fail_on: str = ""):
        self.calls: list[tuple[list[str], dict[str, str]]] = []
        self.fail_on = fail_on

    def __call__(self, args, env, capture_output, text, timeout):
        self.calls.append((list(args), dict(env)))
        if self.fail_on and self.fail_on in args:
            return subprocess.CompletedProcess(args, 1, "", f"error: could not reach {env['SENTRY_URL']} with {env['SENTRY_AUTH_TOKEN']}\n")
        return subprocess.CompletedProcess(args, 0, "ok", "")


class UploadTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.maps = self.dir / "maps"
        (self.maps / "assets").mkdir(parents=True)
        (self.maps / "assets" / "main-P3jYeJwi.js").write_text("x")
        (self.maps / "assets" / "main-P3jYeJwi.js.map").write_text("{}")
        self.dist = self.dir / "dist"
        self.dist.mkdir()
        (self.dist / "index.html").write_text('<script type="module" src="./assets/main-P3jYeJwi.js"></script>')
        self.cli = self.dir / "sentry-cli"
        self.cli.write_text("")
        self.env = {"PERSONA_SYMBOLS_URL": URL, "PERSONA_SYMBOLS_ORG": "acme", "PERSONA_WEB_SYMBOLS_PROJECT": "web",
                    "PERSONA_SYMBOLS_PROJECT": "ios", "PERSONA_SYMBOLS_TOKEN": TOKEN, "PERSONA_SYMBOLS_CLI": str(self.cli),
                    "SENTRY_PROJECT": "stale", "HOME": "/home/me"}
        self.lines: list[str] = []

    def test_the_release_is_the_one_the_page_reports(self):
        self.assertEqual("persona-web@P3jYeJwi", maps.release(self.dist))
        (self.dist / "index.html").write_text("<p>no script</p>")
        self.assertEqual("", maps.release(self.dist))

    def test_not_configured_no_cli_or_no_maps_skips_and_succeeds(self):
        run = Calls()
        for env in ({k: v for k, v in self.env.items() if k != "PERSONA_WEB_SYMBOLS_PROJECT"},
                    {**self.env, "PERSONA_SYMBOLS_CLI": str(self.dir / "missing")}):
            self.assertEqual(0, maps.upload(self.maps, self.dist, env, self.lines.append, run))
        self.assertEqual(0, maps.upload(self.dir / "none", self.dist, self.env, self.lines.append, run))
        self.assertEqual([], run.calls)
        self.assertTrue(all("not uploaded" in line for line in self.lines), self.lines)

    def test_an_upload_names_the_release_and_the_served_paths_and_keeps_the_token_off_the_command_line(self):
        run = Calls()
        self.assertEqual(0, maps.upload(self.maps, self.dist, self.env, self.lines.append, run))
        (new, new_env), (up, up_env) = run.calls
        self.assertEqual([str(self.cli), "releases", "new", "persona-web@P3jYeJwi"], new)
        self.assertEqual([str(self.cli), "sourcemaps", "upload", "--release", "persona-web@P3jYeJwi", "--url-prefix", "~/assets",
                          str(self.maps / "assets")], up)
        self.assertNotIn(TOKEN, " ".join(new + up))
        for env in (new_env, up_env):
            self.assertEqual({"SENTRY_URL": URL, "SENTRY_AUTH_TOKEN": TOKEN, "SENTRY_ORG": "acme", "SENTRY_PROJECT": "web"},
                             {k: env[k] for k in ("SENTRY_URL", "SENTRY_AUTH_TOKEN", "SENTRY_ORG", "SENTRY_PROJECT")})
            self.assertFalse([k for k in env if k.startswith("PERSONA_")], env)
        self.assertEqual("sourcemaps: uploaded", self.lines[-1])

    def test_a_failure_is_reported_without_the_address_or_the_token(self):
        run = Calls(fail_on="sourcemaps")
        self.assertEqual(1, maps.upload(self.maps, self.dist, self.env, self.lines.append, run))
        said = "\n".join(self.lines)
        self.assertNotIn(TOKEN, said)
        self.assertNotIn("symbols.example.com", said)
        self.assertIn("upload failed (sentry-cli sourcemaps exit 1)", said)

    def test_the_command_line_needs_two_paths(self):
        self.assertEqual(2, maps.main(["upload_sourcemaps.py", str(self.maps)]))


if __name__ == "__main__":
    unittest.main()
