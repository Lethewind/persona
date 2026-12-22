"""Section names quoted after a doc path must name a section of that doc.

Code and docs point at a part of a doc by name: `docs/protocol/protocol.md` ("Error body"),
docs/apple/mac.md「Main window」. Headings get renamed, merged and translated, and a name left behind sends the reader
looking for a section that is not there. test_doc_paths.py checks that the file exists; this checks the name.

A reference is a path ending in .md followed by one or more quoted names on the same line. The path may be backticked
or the target of a Markdown link. The quote can touch the path or follow a section number, as in 4.2 "Name",
§11 (“Name”) or section 5「Name」. A quoted "Name" starts with a capital letter, a digit, a backtick or a Chinese
character: lower-case text in quotes is prose. The name resolves when it matches a heading, a **bold** label or an
<a id> anchor of the doc, after dropping leading section numbers (3.2, 1b., IV ·, E.), backticks and a trailing
parenthetical, and ignoring the kind of quotes and dashes, case and extra spaces. A shorter name may stand for a longer
target if it ends at a word boundary. It also resolves when it is the whole opening phrase of a list item, up to " ("
or the end of the first sentence: the lessons files name each entry that way. Files under docs/archive are never
scanned but stay valid targets.

The sources are the docs test_doc_paths.py checks plus the tracked files under SOURCE_DIRS, except translation
catalogs (their text follows the UI strings it translates) and the released files pinned by hash. A source without
".md" in it holds no reference, so the tracked files git vouches lack it are not opened at all (without_reference).
Names that drifted in lines other open work was editing, or inside UI strings, are listed in doc_sections_known.txt
(source, doc, name). The list only shrinks: a new miss fails, and so does an entry that no longer misses.

Sections move out of the largest docs into domain docs (test_doc_paths.py, DocMoves). A name quoted after the old doc
also resolves in the docs that took sections out of it, so the citations need not all change in the move. A known
entry's source also stands for those docs, since the lines with its miss may have moved too.
"""
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import os
import re
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_doc_paths  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
KNOWN = Path(__file__).resolve().with_name("doc_sections_known.txt")

SOURCE_DIRS = ("server", "web/src", "web/e2e", "scripts", "sdk", "apple", "android", "integrations", "spec",
               "schema", "CLAUDE.md", "README.md")
# Translation catalogs, and copies of released files that test_deployment_rolling_compat.py pins by hash.
NOT_SOURCES = re.compile(r"\.xcstrings$|/res/values[^/]*/|^server/internal/i18n/locales/"
                         r"|^scripts/test/fixtures/deployment/")
READERS = 16  # threads opening sources ahead of the scan

# Up to three levels or a single range. Keep years, ISO dates and IPv4 addresses out of the section number.
NUMBER = r"(?:§[ \t]*|section[ \t]+)?\d{1,3}(?:-\d{1,3}|(?:\.\d{1,3}){1,2})?"
SECTION = (rf"(?:{NUMBER}[,:]?[ \t]*)?(?:[(（][ \t]*)?"
           r'(?:["“]([A-Z0-9`][^"”\n]{2,89}|[\u3400-\u9fff][^"”\n]{1,89})["”]|「([^」\n]{1,60})」)')
# The regex starts at the literal .md so it skips most text quickly; the path is read backwards from there.
REFERENCE = re.compile(r"\.md\b(?:`|\]\([^)\s]*\))?\)?,?[ \t]*" + SECTION)
NEXT_SECTION = re.compile(r"[ \t]*(?:[,/及和][ \t]*)?(?:and[ \t]*)?" + SECTION)
PATH_CHAR = frozenset("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./-")

HEADING = re.compile(r"^#{1,6}\s+(.*?)\s*#*\s*$", re.M)
BOLD = re.compile(r"\*\*([^*\n]{2,160})\*\*")
ANCHOR = re.compile(r"<a\s+(?:id|name)=\"([^\"]+)\"")
# A list item's opening phrase ends at " (" or with its first sentence. docs/lessons has few headings and names each
# entry that way: "- `opacity(0)` cannot hide a button inside a glass container (2026-11-05, #1337). The ...".
LIST_ITEM = re.compile(r"^[ \t]*(?:[-*+]|\d+\.)[ \t]+(.+)", re.M)
LEAD_END = re.compile(r" \(|[.。](?:\s|$)")
# Quotes inside a name are written either way: a heading's "open" becomes 'open' inside a "…" reference.
PUNCTUATION = str.maketrans("‘’“”\"–—", "'''''--")


strip_parenthetical = test_doc_paths.strip_parenthetical


def normalize(name):
    name = re.sub(r"[`*_]", "", name).strip()
    name = re.sub(r"^\d+[a-z]?(?:\.\d+)*\.?\s+", "", name)  # 3.2 Name, 1b. Name
    name = re.sub(r"^(?:[IVX]+\s*[·.]\s*(?:\d+\.?\s*)?|[A-Z]\.\s+)", "", name)  # IV · Name, II. 3. Name, E. Name
    name = strip_parenthetical(name).translate(PUNCTUATION)
    return re.sub(r"\s+", " ", name).strip(" .:,'").lower()


def targets(text):
    """The headings, **bold** labels and <a id> anchors, and apart from them the list items' opening phrases."""
    # A line starting with # inside a fenced block is a shell comment, not a heading.
    unfenced = "\n".join(line for _, line in test_doc_paths.outside_fences(text))
    names = HEADING.findall(unfenced) + BOLD.findall(text) + ANCHOR.findall(text)
    leads = (LEAD_END.split(item, 1)[0] for item in LIST_ITEM.findall(unfenced))
    return {normalize(name) for name in names} - {""}, {normalize(lead) for lead in leads} - {""}


def resolves(name, names, leads=frozenset()):
    """An exact match, the start of a target up to a word boundary, or a whole opening phrase of a list item.

    List items are many and their phrases long, so a mere start of one does not count."""
    return name in names or name in leads or any(
        t.startswith(name) and not (t[len(name)].isalnum() and name[-1].isalnum())
        for t in names if len(t) > len(name))


class Docs:
    """The tracked Markdown files indexed by file name, each read once when first named."""

    def __init__(self, root, paths):
        self.root, self.by_name, self.cache, self.answers = root, defaultdict(list), {}, {}
        for path in paths:
            self.by_name[path.rsplit("/", 1)[-1]].append(path)
        self.moves = test_doc_paths.DocMoves.read(Path(root), paths)

    def candidates(self, written):
        found = self.by_name.get(written.rsplit("/", 1)[-1], [])
        tail = re.sub(r"^(?:\.{1,2}/)+", "", written)
        return [p for p in found if p == tail or p.endswith("/" + tail)] or found

    def names(self, path):
        if path not in self.cache:
            self.cache[path] = targets((self.root / path).read_text(encoding="utf-8", errors="replace"))
        return self.cache[path]

    def has(self, written, name):
        """None when no such doc is tracked, else whether the name resolves in one of the docs the path can mean or in
        a doc that took sections out of one of them."""
        if (written, name) not in self.answers:
            paths = self.candidates(written)
            paths = [doc for path in paths for doc in (path, *self.moves.split_from(path))]
            self.answers[written, name] = any(resolves(name, *self.names(p)) for p in paths) if paths else None
        return self.answers[written, name]


def references(text):
    """Yield (line, written path, name) for each quoted section name in the text."""
    line, counted = 1, 0
    for match in REFERENCE.finditer(text):
        start = match.start()
        while start > 0 and text[start - 1] in PATH_CHAR:
            start -= 1
        written = text[start:match.start()] + ".md"
        if written.rsplit("/", 1)[-1] == ".md":
            continue
        # A ")" after the path ends a Markdown link's target; ending a parenthetical, the quote after it is prose.
        if ")" in text[match.start():match.start() + 5] and text[start - 2:start] != "](":
            continue
        line += text.count("\n", counted, start)
        counted = start
        while match:
            yield line, written, match.group(1) or match.group(2)
            match = NEXT_SECTION.match(text, match.end())


def mentioning_md(path):
    """The file's bytes when ".md" is in them, else None."""
    with open(path, "rb") as file:
        data = file.read()
    return data if b".md" in data else None


def unresolved(root, sources, markdown):
    """(source, line, written path, name) for each reference to an existing doc that names none of its sections."""
    docs, misses = Docs(root, markdown), []
    # Threads open the files ahead of the scan: an open waiting on the disk or a virus scanner does not hold the GIL.
    with ThreadPoolExecutor(max_workers=READERS) as pool:
        texts = pool.map(mentioning_md, [os.path.join(root, source) for source in sources])
        for source, data in zip(sources, texts):
            if data is None:
                continue
            for line, written, name in references(data.decode("utf-8", errors="replace")):
                key = normalize(name)
                if key and docs.has(written, key) is False:
                    misses.append((source, line, written, name))
    return misses


def git_files(root, *pathspecs):
    listed = subprocess.run(["git", "ls-files", "-z", "--", *pathspecs], cwd=root, check=True,
                            capture_output=True, encoding="utf-8").stdout
    return [name for name in listed.split("\0") if name]


def git_names(root, *args, found=(0,)):
    """The NUL-separated names a git command prints; found lists the exit codes that are not a failure."""
    run = subprocess.run(["git", *args], cwd=root, capture_output=True, encoding="utf-8")
    if run.returncode not in found:
        raise subprocess.CalledProcessError(run.returncode, run.args, run.stdout, run.stderr)
    return {name for name in run.stdout.split("\0") if name}


def without_reference(root):
    """The tracked files git vouches hold no ".md", and so no reference, found without opening any of them.

    That is a regular file git sees unchanged in the checkout, with neither assume-unchanged nor skip-worktree set,
    whose staged text lacks ".md": git grep reads that text from the object store. On Windows the first open of a
    freshly checked-out file takes about 8 ms (virus scanning), and merge_docs_checks.py runs this test in a worktree it
    has just made: opening all 41,000 sources there took 333 of 345 s, past its 300 s limit (#32633). Four in five
    sources lack ".md"."""
    clean = set()
    for entry in git_names(root, "ls-files", "-s", "-v", "-z"):
        meta, name = entry.split("\t", 1)
        tag, mode, _, stage = meta.split(" ")
        # Tag H: cached, no bit that hides a change. git grep skips symlinks, so their text is never vouched for.
        if tag == "H" and mode in ("100644", "100755") and stage == "0":
            clean.add(name)
    clean -= git_names(root, "ls-files", "-m", "-z")  # changed or deleted in the checkout
    return clean - git_names(root, "grep", "--cached", "--no-color", "-l", "-z", "-F", "-e", ".md", found=(0, 1))


def repository_sources():
    docs = {doc.relative_to(ROOT).as_posix() for doc in test_doc_paths.doc_files()}
    # A symlink's target is scanned under its own name.
    return sorted(name for name in docs.union(git_files(ROOT, *SOURCE_DIRS)) - without_reference(ROOT)
                  if not NOT_SOURCES.search(name) and os.path.isfile(ROOT / name) and not os.path.islink(ROOT / name))


def read_known(path):
    return {tuple(line.split("\t")) for line in path.read_text(encoding="utf-8").splitlines()
            if line and not line.startswith("#")}


def compare(misses, known, moves=None):
    """The misses not in the known list, and the known entries that no longer miss. With moves (a DocMoves), an
    entry's source also stands for the docs that took sections out of it."""
    def sources(source):
        return [source, *moves.sources_of(source)] if moves else [source]

    new = [m for m in misses if not any((source, m[2], m[3]) in known for source in sources(m[0]))]
    still = {(each, written, name) for source, _, written, name in misses for each in sources(source)}
    return new, sorted(known - still)


class DocSectionTests(unittest.TestCase):
    def test_numbered_sections_and_quotes_touching_the_path(self):
        for suffix in (' 5 "Pairing"', ' 4.2 "Pairing"', ' 4.5.2「Pairing」', ' 11-21, “Pairing”',
                       ' §11 ("Pairing")', ' section 4.7, "Pairing"', ' 4.4: "Pairing"', '"Pairing"'):
            with self.subTest(suffix=suffix):
                self.assertEqual([(1, "guide.md", "Pairing")], list(references("guide.md" + suffix)))

    def test_each_quoted_name_belongs_to_the_same_path_and_line(self):
        for joiner in ("", " ", ", ", " / ", " and ", ", and ", "及", "和"):
            with self.subTest(joiner=joiner):
                text = f'\n[guide](docs/sample-guide.md)「First」{joiner}「Second」, "Third"\nother.md "Last"'
                self.assertEqual([(2, "docs/sample-guide.md", "First"), (2, "docs/sample-guide.md", "Second"),
                                  (2, "docs/sample-guide.md", "Third"), (3, "other.md", "Last")],
                                 list(references(text)))

    def test_lookalikes_are_not_section_references(self):
        for text in ('guide.md 4.2', 'guide.md 4.2 says "Pairing"', '["guide.md", "Pairing"]',
                     'guide.md 2026-01-02 "Pairing"', 'guide.md 2026.01.02 "Pairing"', 'guide.md 192.0.2.1 "Pairing"',
                     'guide.md 4.2\n"Pairing"', '(guide.md) "Pairing"', 'guide.md5 "Pairing"'):
            with self.subTest(text=text):
                self.assertEqual([], list(references(text)))

    def test_quoted_section_names_exist(self):
        misses = unresolved(ROOT, repository_sources(), git_files(ROOT, "*.md"))
        new, stale = compare(misses, read_known(KNOWN), test_doc_paths.DocMoves.read(ROOT))
        self.assertEqual([], [f"{s}:{n}: {w} \"{name}\"" for s, n, w, name in new],
                         "these names match no heading, **bold** label, <a id> or list item's opening phrase of the "
                         "doc: change each to the section's current heading, or drop the name and keep the path")
        self.assertEqual([], ["\t".join(entry) for entry in stale],
                         f"these entries resolve now or are gone: delete them from {KNOWN.relative_to(ROOT)}")

    def test_reference_forms_and_the_known_list(self):
        doc = "\n".join(["# Sample guide", "## 2. Pairing and tokens (QR (v2))", "**Hold to talk**: the button",
                         '<a id="wire-names"></a>', "## Hub’s address",
                         "- Panel kept the old look (2026-11-03, #956). Rebuild it.", ""])
        cases = [  # (source line, reported as a miss)
            ('docs/sample-guide.md "Pairing and tokens"', False),
            ('`docs/sample-guide.md` ("Pairing (old (nested) name)")', False),  # a prefix at a word boundary
            ("[guide](docs/sample-guide.md) “Hold to talk”", False),  # a bold label
            ("docs/sample-guide.md「wire-names」", False),  # an <a id>
            ('docs/sample-guide.md, "Hub\'s address"', False),
            ("docs/sample-guide.md（「配对」）", True),  # a retired heading
            ('docs/sample-guide.md "Pair"', True),  # not at a word boundary
            ('docs/sample-guide.md "lower case is prose, not a name"', False),
            ('docs/no-such-guide.md "Gone"', False),  # test_doc_paths.py reports a missing file
            ('docs/sample-guide.md, "Panel kept the old look"', False),  # a list item's opening phrase
            ('docs/sample-guide.md "Panel kept"', True),  # only the whole phrase of a list item counts
            ('docs/sample-guide.md "旧的配对"', True),  # a Chinese name in quotes is checked too
            ('`docs/sample-guide.md` 2 ("Pairing and tokens", "Old name")', True),
        ]
        with tempfile.TemporaryDirectory(prefix="doc-sections-") as directory:
            root = Path(directory)
            (root / "docs").mkdir()
            (root / "docs/sample-guide.md").write_text(doc, encoding="utf-8")
            for number, (line, missed) in enumerate(cases):
                (root / f"case{number}.go").write_text(f"// see {line}\n", encoding="utf-8")
                with self.subTest(line=line):
                    self.assertEqual(missed, bool(unresolved(root, [f"case{number}.go"], ["docs/sample-guide.md"])))
            misses = unresolved(root, [f"case{number}.go" for number in range(len(cases))], ["docs/sample-guide.md"])
            known = {("case5.go", "docs/sample-guide.md", "配对"), ("case0.go", "docs/sample-guide.md", "Gone")}
            new, stale = compare(misses, known)
            self.assertEqual([("case6.go", 1, "docs/sample-guide.md", "Pair"),
                              ("case10.go", 1, "docs/sample-guide.md", "Panel kept"),
                              ("case11.go", 1, "docs/sample-guide.md", "旧的配对"),
                              ("case12.go", 1, "docs/sample-guide.md", "Old name")], new)
            self.assertEqual([("case0.go", "docs/sample-guide.md", "Gone")], stale)

    def test_names_resolve_in_the_docs_that_took_sections_out_of_a_doc(self):
        big = "# Big\n\n## Kept\n\n## Moved part\n\nMoved to [part.md](part.md).\n"
        part = "# Part\n\n## Moved part\n\n### Steps\n\n**Retry**: again\n"
        later = "<!-- moved-from: docs/protocol/part.md -->\n# Later\n\n## Deeper\n"
        cases = [  # (source line, reported as a miss once part.md says it took sections out of big.md)
            ('docs/protocol/big.md "Kept"', False),
            ('docs/protocol/big.md "Moved part"', False),  # the pointer heading stays in big.md
            ('docs/protocol/big.md "Steps"', False),
            ("[big](docs/protocol/big.md) “Retry”", False),
            ('`big.md` ("Steps")', False),  # a path written from its own directory
            ('docs/protocol/big.md "Deeper"', False),  # later.md took sections out of part.md in turn
            ('docs/protocol/big.md "Gone"', True),
            ('docs/protocol/part.md "Kept"', True),  # a redirect leads from the old doc to the new one only
        ]
        markdown = ["docs/protocol/big.md", "docs/protocol/part.md", "docs/protocol/later.md"]
        with tempfile.TemporaryDirectory(prefix="doc-sections-moved-") as directory:
            root = Path(directory)
            (root / "docs/protocol").mkdir(parents=True)
            (root / "docs/protocol/big.md").write_text(big, encoding="utf-8")
            (root / "docs/protocol/later.md").write_text(later, encoding="utf-8")
            # Without its moved-from line, part.md's sections and later.md's after it do not count for big.md.
            moved_from = "<!-- moved-from: docs/protocol/big.md -->\n"
            with_marker = {number for number, (_, missed) in enumerate(cases) if missed}
            for marker, missed in (("", {2, 3, 4, 5, 6, 7}), (moved_from, with_marker)):
                (root / "docs/protocol/part.md").write_text(marker + part, encoding="utf-8")
                for number, (line, _) in enumerate(cases):
                    (root / f"case{number}.go").write_text(f"// see {line}\n", encoding="utf-8")
                    with self.subTest(marker=marker, line=line):
                        self.assertEqual(number in missed, bool(unresolved(root, [f"case{number}.go"], markdown)))

    def test_known_entries_follow_their_lines_to_the_doc_that_took_them(self):
        with tempfile.TemporaryDirectory(prefix="doc-sections-known-") as directory:
            root = Path(directory)
            (root / "docs").mkdir()
            (root / "docs/big.md").write_text("# Big\n\n## Moved part\n\nMoved to [part.md](part.md).\n", encoding="utf-8")
            (root / "docs/part.md").write_text('<!-- moved-from: docs/big.md "Moved part" -->\n'
                                               "# Part\n\n## Moved part\n", encoding="utf-8")
            moves = test_doc_paths.DocMoves.read(root, ["docs/big.md", "docs/part.md"])
            # A drifted name inside the lines that moved: reported from part.md, listed under big.md.
            misses = [("docs/part.md", 7, "docs/other.md", "Old name")]
            known = {("docs/big.md", "docs/other.md", "Old name"), ("docs/big.md", "docs/other.md", "Fixed name")}
            self.assertEqual(([], [("docs/big.md", "docs/other.md", "Fixed name")]), compare(misses, known, moves))
            self.assertEqual((misses, sorted(known)), compare(misses, known))
            # Not the other way round: an entry listed under the new doc does not cover a miss in the old one.
            self.assertEqual(([("docs/big.md", 3, "docs/other.md", "Old name")],
                              [("docs/part.md", "docs/other.md", "Old name")]),
                             compare([("docs/big.md", 3, "docs/other.md", "Old name")],
                                     {("docs/part.md", "docs/other.md", "Old name")}, moves))

    def test_headings_inside_fences_do_not_count(self):
        doc = "\n".join(["# Guide", "```sh", "# a shell comment", "```",
                         "  ```` ```mermaid ```` starts a line but is an inline span", "## After the span",
                         "````md", "```", "# still inside the longer fence", "````", "## After the long fence",
                         "~~~", "# inside tildes", "~~~", "## Last", "```", "# an unclosed fence runs to the end", ""])
        self.assertEqual({"guide", "after the span", "after the long fence", "last"}, targets(doc)[0])

    def test_only_files_git_vouches_lack_md_go_unread(self):
        with tempfile.TemporaryDirectory(prefix="doc-sections-git-") as directory:
            root = Path(directory)
            test_doc_paths.write_tree(root, {
                "plain.go": "// no doc named\n",  # not opened: staged without .md and unchanged
                "cites.go": '// docs/sample-guide.md "Name"\n',
                "edited.go": "// no doc named\n",  # the checkout adds a reference below
                "hidden.go": "// no doc named\n",  # likewise, behind assume-unchanged
                "gone.go": "// no doc named\n",
                "run.sh": "#!/bin/sh\n",
            })
            (root / "run.sh").chmod(0o755)
            test_doc_paths.git_repository(root)
            env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")

            def git(*args, text=None):
                return subprocess.run(["git", *args], cwd=root, env=env, input=text, check=True, capture_output=True,
                                      encoding="utf-8").stdout.strip()

            git("update-index", "--chmod=+x", "run.sh")  # where git ignores the file mode (Windows)
            git("update-index", "--assume-unchanged", "hidden.go")
            for name in ("edited.go", "hidden.go"):
                (root / name).write_text('// docs/sample-guide.md "Other name"\n', encoding="utf-8")
            (root / "gone.go").unlink()
            # A symlink as Git for Windows checks one out without symlink support: a file holding the target.
            git("update-index", "--add", "--cacheinfo",
                "120000,{0},link.go".format(git("hash-object", "-w", "--stdin", text="a.go")))
            (root / "link.go").write_text("a.go", encoding="utf-8")
            with mock.patch.dict(os.environ, env, clear=True):
                self.assertEqual({"plain.go", "run.sh"}, without_reference(root))

    def test_known_list_is_sorted_and_unique(self):
        lines = [line for line in KNOWN.read_text(encoding="utf-8").splitlines() if not line.startswith("#")]
        self.assertEqual(sorted(set(lines)), lines, f"keep {KNOWN.name} sorted with one line per entry")
        self.assertTrue(all(line.count("\t") == 2 for line in lines), "each entry is source<TAB>doc<TAB>name")


if __name__ == "__main__":
    unittest.main()
