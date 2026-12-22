"""Repository MA skills stay discoverable with valid metadata and checked rule references."""
from pathlib import Path
import re
import subprocess
import unittest


ROOT = Path(__file__).resolve().parents[2]
SKILLS = ("ma-review", "ma-merge")


def git(*args):
    return subprocess.run(["git", "-C", str(ROOT), *args], check=True, capture_output=True,
                          text=True, timeout=30).stdout


class ManagedAgentSkillsTests(unittest.TestCase):
    def test_frontmatter_and_english_single_source(self):
        for name in SKILLS:
            with self.subTest(skill=name):
                source = (ROOT / ".claude/skills" / name / "SKILL.md").read_text(encoding="utf-8")
                match = re.match(r"\A---\nname: ([\w-]+)\ndescription: ([^\n]+)\n---\n", source)
                self.assertIsNotNone(match, "Expected standard name/description YAML frontmatter")
                self.assertEqual(name, match.group(1))
                self.assertGreater(len(match.group(2).strip()), 20)
                self.assertIsNone(re.search(r"[぀-ヿ㐀-鿿]", source))

    def test_agents_skill_alias_discovers_both_sources(self):
        entry = git("ls-files", "-s", "--", ".agents/skills").split()
        self.assertEqual("120000", entry[0])
        self.assertEqual("../.claude/skills", git("cat-file", "-p", entry[1]))
        alias = ROOT / ".agents/skills"
        if not alias.is_symlink():
            self.assertEqual("../.claude/skills", alias.read_text(encoding="utf-8"))
            return  # Git's no-symlink checkout still records the canonical alias.
        for name in SKILLS:
            with self.subTest(skill=name):
                self.assertEqual((ROOT / ".claude/skills" / name / "SKILL.md").resolve(),
                                 (alias / name / "SKILL.md").resolve(strict=True))

    def test_existing_doc_guards_discover_both_skills(self):
        # The shared discovery also feeds section checks; no second path index is needed.
        import test_doc_paths as paths
        discovered = set(paths.agent_instructions())
        for name in SKILLS:
            with self.subTest(skill=name):
                self.assertIn(f".claude/skills/{name}/SKILL.md", discovered)


if __name__ == "__main__":
    unittest.main()
