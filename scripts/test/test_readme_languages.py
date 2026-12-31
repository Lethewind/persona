"""The bilingual README: reciprocal switches, the same shape in both languages, and valid local links."""
from pathlib import Path
import importlib.util
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/assets/make_readme_assets.py"
SPEC = importlib.util.spec_from_file_location("readme_assets", SCRIPT)
ASSETS = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ASSETS)
READMES = {"en": ROOT / "README.md", "zh-CN": ROOT / "README.zh-CN.md"}
FEATURES = 8
ROW_LABELS = {
    "en": ("Clients:", "Agents:", "Engines:"),
    "zh-CN": ("客户端：", "Agent：", "引擎："),
}


def read(lang):
    return READMES[lang].read_text(encoding="utf-8")


def section(text, index):
    """The body of the index-th "## " section."""
    return re.split(r"^## .*$", text, flags=re.M)[index + 1]


def details_rows(text, labels):
    rows = []
    for label in labels:
        matches = [ln for ln in text.splitlines() if ln.startswith(f"- **{label}** ")]
        rows.append(matches)
    return rows


class ReadmeLanguageTests(unittest.TestCase):
    def test_readmes_switch_languages_at_the_top(self):
        en, zh = read("en"), read("zh-CN")
        self.assertIn("[简体中文](README.zh-CN.md)", "\n".join(en.splitlines()[:12]))
        self.assertIn("[English](README.md)", "\n".join(zh.splitlines()[:12]))

    def test_both_languages_have_the_same_shape(self):
        en, zh = read("en"), read("zh-CN")
        heads = lambda s: re.findall(r"^(#{1,6}) ", s, re.M)  # noqa: E731
        self.assertEqual(heads(en), heads(zh))
        for lang in READMES:
            with self.subTest(lang=lang):
                video, features = section(read(lang), 0), section(read(lang), 1)
                self.assertRegex(video, r"(?m)^https://github\.com/user-attachments/assets/\S+$", "the video tour comes first")
                features = re.findall(r"^- \*\*", features, re.M)
                self.assertEqual(FEATURES, len(features), "the section after the video tour lists the eight features")

    def test_readmes_do_not_reference_docs_assets(self):
        for lang in READMES:
            with self.subTest(lang=lang):
                self.assertNotIn("docs/assets/", read(lang))

    def test_clients_agents_and_engines_list_one_row_per_kind(self):
        kinds = list(dict.fromkeys(kind for _, kind, _ in ASSETS.BADGES))  # client, agent, engine
        for lang in READMES:
            text = read(lang)
            grouped = details_rows(text, ROW_LABELS[lang])
            with self.subTest(lang=lang):
                self.assertEqual(len(kinds), len(grouped))
                for kind, lines in zip(kinds, grouped):
                    self.assertEqual(1, len(lines), f"expected one {kind} row in {lang}")
                    found = re.findall(r"\[([^\]]+)\]\(([^)]+)\)", lines[0])
                    expected_products = [product for _, k, product in ASSETS.BADGES if k == kind]
                    self.assertEqual(expected_products, [label for label, _ in found])
                    for label, target in found:
                        path = target.split("#", 1)[0]
                        self.assertTrue(path.startswith("docs/"), label)
                        self.assertNotRegex(path, r"^docs/(plans|archive)/", label)
                        self.assertTrue((ROOT / path).is_file(), target)

    def test_clients_agents_and_engines_links_match_across_languages(self):
        en_rows = [lines[0] for lines in details_rows(read("en"), ROW_LABELS["en"])]
        zh_rows = [lines[0] for lines in details_rows(read("zh-CN"), ROW_LABELS["zh-CN"])]
        for en_line, zh_line in zip(en_rows, zh_rows):
            self.assertEqual(
                re.findall(r"\[([^\]]+)\]\(([^)]+)\)", en_line),
                re.findall(r"\[([^\]]+)\]\(([^)]+)\)", zh_line),
            )

    def test_superagent_is_spelled_superagent(self):
        for lang in READMES:
            with self.subTest(lang=lang):
                spellings = set(re.findall(r"(?i)super[ -]?agent", read(lang)))
                self.assertEqual({"SuperAgent"}, spellings)
        for lang in ASSETS.LANGS:
            self.assertIn("SuperAgent", ASSETS.TAGLINE[lang][0])

    def test_local_links_and_pictures_exist(self):
        for lang in READMES:
            text = read(lang)
            targets = re.findall(r"\]\(([^)#]+)(?:#[^)]*)?\)", text) + re.findall(r'(?:src|srcset)="([^"]+)"', text)
            for target in targets:
                if re.match(r"https?://", target):
                    continue
                with self.subTest(lang=lang, target=target):
                    self.assertTrue((ROOT / target).exists(), target)


if __name__ == "__main__":
    unittest.main()
