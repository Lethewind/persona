import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parent / "make_site_assets.py"
SPEC = importlib.util.spec_from_file_location("make_site_assets", SCRIPT)
SITE_ASSETS = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SITE_ASSETS)


class SiteAssetsTests(unittest.TestCase):
    def test_default_recording_dir_is_outside_docs(self):
        out = Path(SITE_ASSETS.DEFAULT_RECORDING_DIR).resolve()
        docs = (Path(SITE_ASSETS.ROOT) / "docs").resolve()
        self.assertNotIn(docs, (out, *out.parents))

    @patch.object(SITE_ASSETS, "serif")
    @patch.object(SITE_ASSETS, "recording")
    @patch.object(SITE_ASSETS, "mascot")
    @patch.object(SITE_ASSETS.sys, "argv", ["make_site_assets.py"])
    def test_default_run_skips_recording_without_recording_dir(self, mascot, recording, serif):
        SITE_ASSETS.main()
        mascot.assert_called_once_with()
        recording.assert_not_called()
        serif.assert_called_once_with(None, 0)

    @patch.object(SITE_ASSETS, "serif")
    @patch.object(SITE_ASSETS, "recording")
    @patch.object(SITE_ASSETS, "mascot")
    @patch.object(SITE_ASSETS.sys, "argv", ["make_site_assets.py", "--recording-dir", "/tmp/hero-out", "recording"])
    def test_recording_step_uses_explicit_recording_dir(self, mascot, recording, serif):
        SITE_ASSETS.main()
        mascot.assert_not_called()
        recording.assert_called_once_with("/tmp/hero-out")
        serif.assert_not_called()

    def test_recording_copies_both_languages_from_recording_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            src = root / "src"
            site = root / "site"
            (src).mkdir()
            (site / "img").mkdir(parents=True)
            (src / "hero-dark.zh-CN.webp").write_bytes(b"zh-webp")
            (src / "hero-dark.webp").write_bytes(b"en-webp")
            with patch.object(SITE_ASSETS, "SITE", str(site)):
                SITE_ASSETS.recording(str(src))
            self.assertEqual((site / "img/recording.webp").read_bytes(), b"zh-webp")
            self.assertEqual((site / "img/recording-en.webp").read_bytes(), b"en-webp")

    def test_recording_fails_with_helpful_message_when_sources_missing(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(SystemExit) as ctx:
                SITE_ASSETS.recording(tmp)
            self.assertIn("--recording-dir", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
