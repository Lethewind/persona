#!/usr/bin/env python3
"""Fail when a web source file grows its hard-coded pixel font sizes.

Counts, per file under web/src (tests excluded), the arbitrary Tailwind sizes (`text-[13px]`,
`text-[length:13px]`), inline `fontSize: 13` / `fontSize: "13px"` and CSS `font-size: 13px`.
The committed counts (scripts/ci/web_font_baseline.json) may stay or go down, never up, and a
file with no entry starts at zero, so a new file cannot add one. Sizes come from the named
roles in the `@theme` block of web/src/styles.css (`text-submeta` 11 px, `text-label` 12, `text-meta` 13,
`text-body` 14, `text-card-title` 15; docs/design/task-cards.md section 4.1), listed in every failure.

Three stricter counts (#51485) sit in scripts/ci/web_font_strict_baseline.json, one flat entry per kind and file
(`"small:web/src/a.tsx": 2`), held the same way, never up:
- `small`: a pixel size under 11 px, the floor for text (`text-[10.5px]`, `fontSize: 10`, `font-size: 9px`).
- `rem`: a `rem` font size (`text-[0.8rem]`, `fontSize: "0.75rem"`, `font-size: .8rem`), a magic number that a
  token names better and that the px counts above do not see.
- `phantom`: a `text-*` class in a class string that nothing defines: not a Tailwind default, not a `--text-*` or
  `--color-*` in an `@theme` block, not a `.text-*` rule or `@utility` in the web's CSS. Such a class draws nothing
  (`text-danger` once left error text uncolored). This kind has no allowance: the baseline takes no `phantom:` entry.

Only a rise fails. Where a base is given (--base, else CI_BASE_SHA; scripts/ci/ratchet_base.py), a
file the change touches is also held to its count at the merge base, so a change cannot add sizes
back into room a lower count left under the baseline; an entry the merge base's baseline does not
have yet (a moved file --update recorded) is held to the baseline. With neither, as on main, only
the baseline holds.
A file under its baseline passes with a notice: lowering the baseline is tidying anyone can do, with
--update here or scripts/ci/lower_baselines.py for every count ratchet (docs/operations/testing.md,
"Count ratchets"). --update rewrites the baseline downward and drops files that no longer have any.
It refuses to raise a count, lets a file with no entry take only the sizes that left other files in
the same change (a split or a move), and will not create a baseline (that would record what is
already in the tree).
"""
import argparse
import json
import os
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ratchet_base  # noqa: E402

ROOT = ratchet_base.source_root(__file__)
SOURCE = "web/src"
BASELINE_REL = "scripts/ci/web_font_baseline.json"
STRICT_BASELINE_REL = "scripts/ci/web_font_strict_baseline.json"
STYLES_REL = "web/src/styles.css"
SUFFIXES = (".ts", ".tsx", ".css")
PATTERNS = (
    re.compile(r"text-\[(?:length:)?\d+(?:\.\d+)?px\]"),
    re.compile(r"\bfontSize\s*:\s*(?:\d+(?:\.\d+)?|[\"']\d+(?:\.\d+)?px[\"'])"),
    re.compile(r"(?<![\w-])font-size\s*:\s*\d+(?:\.\d+)?px"),
)
# The same three forms with the number captured, for the sizes under the 11 px floor.
PX_VALUES = (
    re.compile(r"text-\[(?:length:)?(\d+(?:\.\d+)?)px\]"),
    re.compile(r"\bfontSize\s*:\s*(?:(\d+(?:\.\d+)?)|[\"'](\d+(?:\.\d+)?)px[\"'])"),
    re.compile(r"(?<![\w-])font-size\s*:\s*(\d+(?:\.\d+)?)px"),
)
FLOOR_PX = 11
REM_PATTERNS = (
    re.compile(r"text-\[(?:length:)?\d*\.?\d+rem\]"),
    re.compile(r"\bfontSize\s*:\s*[\"']\d*\.?\d+rem[\"']"),
    re.compile(r"(?<![\w-])font-size\s*:\s*\d*\.?\d+rem\b"),
)
KINDS = ("small", "rem", "phantom")
# Tailwind's own text-* utilities: the sizes, alignment, wrapping and overflow, and the plain colors.
TAILWIND_TEXT = {"xs", "sm", "base", "lg", "xl"} | {"{0}xl".format(n) for n in range(2, 10)} | {
    "left", "center", "right", "justify", "start", "end", "wrap", "nowrap", "balance", "pretty", "clip", "ellipsis",
    "black", "white", "transparent", "current", "inherit"}
TAILWIND_PALETTE = re.compile(
    r"(?:red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose|slate|"
    r"gray|zinc|neutral|stone)-(?:50|[1-9]00|950)")
THEME_BLOCK = re.compile(r"@theme(?:\s+inline)?\s*\{([^}]*)\}")
THEME_SIZE = re.compile(r"--text-([a-z][a-z0-9-]*?)\s*:\s*([^;]+);")
THEME_COLOR = re.compile(r"--color-([a-z][a-z0-9-]*?)\s*:")
CSS_TEXT_CLASS = re.compile(r"\.text-([a-z][a-z0-9-]*)|@utility\s+text-([a-z][a-z0-9-]*)")
STRING = re.compile(r"\"(?:[^\"\\\n]|\\.)*\"|'(?:[^'\\\n]|\\.)*'|`(?:[^`\\]|\\.)*`")
CLASS_ATTRIBUTE = re.compile(r"\bclass(?:Name)?\s*=\s*\{?\s*$")
# One class: variants (`sm:`, `dark:`, `[&>p]:`), an optional `!`, `text-<name>`, an optional `/<modifier>`.
TEXT_CLASS = re.compile(r"^(?:[^\s:]+:)*!?text-([a-z][a-z0-9-]*)(?:/[\w.\[\]-]+)?!?$")


class FontError(Exception):
    """The check could not be run (broken baseline)."""


def is_test(name):
    return ".test." in name or ".spec." in name or name.endswith(".d.ts")


def count_sizes(text):
    """How many hard-coded pixel font sizes text has."""
    return sum(len(pattern.findall(text)) for pattern in PATTERNS)


def small_sizes(text):
    """How many pixel font sizes text has under the 11 px floor."""
    found = 0
    for pattern in PX_VALUES:
        for match in pattern.finditer(text):
            value = next(group for group in match.groups() if group is not None)
            if float(value) < FLOOR_PX:
                found += 1
    return found


def rem_sizes(text):
    """How many rem font sizes text has."""
    return sum(len(pattern.findall(text)) for pattern in REM_PATTERNS)


def theme_sizes(root):
    """The named sizes in web/src/styles.css's @theme blocks, in order: [("submeta", "11px"), ...]."""
    path = Path(root) / STYLES_REL
    if not path.is_file():
        return []
    sizes = []
    for block in THEME_BLOCK.findall(path.read_text(encoding="utf-8", errors="replace")):
        for name, value in THEME_SIZE.findall(block):
            if "--" not in name and name != "scale":
                sizes.append((name, value.strip()))
    return sorted(sizes, key=lambda item: (float(re.sub(r"[^\d.]", "", item[1]) or 0), item[0]))


def defined_text_names(root):
    """Every text-<name> something defines: Tailwind's own, the @theme sizes and colors, and the web CSS's rules."""
    names = set(TAILWIND_TEXT)
    base = Path(root) / SOURCE
    if base.is_dir():
        for path in sorted(base.rglob("*.css")):
            if "node_modules" in path.parts:
                continue
            text = path.read_text(encoding="utf-8", errors="replace")
            for block in THEME_BLOCK.findall(text):
                names.update(name for name, _ in THEME_SIZE.findall(block) if "--" not in name)
                names.update(THEME_COLOR.findall(block))
            for rule, utility in CSS_TEXT_CLASS.findall(text):
                names.add(rule or utility)
    return names


def phantom_classes(text, defined):
    """The text-* classes in text's class strings that nothing defines, in order.

    A class string is a quoted string with two or more words, or one right after `className=` / `class=`: a lone
    word elsewhere ("text-size" as a setting's id, `data-testid="text-lookup"`) is a name, not a class."""
    found = []
    for match in STRING.finditer(text):
        body = match.group(0)[1:-1]
        words = [word for word in re.split(r"\s+|\$\{[^}]*\}", body) if word]
        if len(words) < 2 and not CLASS_ATTRIBUTE.search(text[max(0, match.start() - 40):match.start()]):
            continue
        for word in words:
            hit = TEXT_CLASS.match(word)
            if not hit:
                continue
            name = hit.group(1)
            if name in defined or TAILWIND_PALETTE.fullmatch(name) or name.startswith("shadow"):
                continue
            found.append("text-" + name)
    return found


def strict_counts(text, path, defined):
    """The strict kinds' counts for one file's text: {"small": n, "rem": n, "phantom": n}, zeros left out."""
    counts = {"small": small_sizes(text), "rem": rem_sizes(text)}
    if not path.endswith(".css"):
        counts["phantom"] = len(phantom_classes(text, defined))
    return {kind: n for kind, n in counts.items() if n}


def scan_strict(root):
    """The strict counts keyed "<kind>:<path>", positive ones only."""
    root = Path(root)
    defined = defined_text_names(root)
    counts = {}
    base = root / SOURCE
    if not base.is_dir():
        return counts
    for path in sorted(base.rglob("*")):
        if not path.is_file() or path.suffix not in SUFFIXES or is_test(path.name) or "node_modules" in path.parts:
            continue
        rel = path.relative_to(root).as_posix()
        for kind, n in strict_counts(path.read_text(encoding="utf-8", errors="replace"), rel, defined).items():
            counts["{0}:{1}".format(kind, rel)] = n
    return counts


def token_hint(root):
    """The named sizes to use instead, from the @theme block."""
    sizes = theme_sizes(root)
    listed = ", ".join("text-{0} {1}".format(name, value) for name, value in sizes) or "text-xs, text-sm"
    return "use a named size from the @theme block in {0} ({1}; docs/design/task-cards.md 4.1)".format(STYLES_REL, listed)


def scan(root):
    """Positive counts keyed by repo-relative path. Files with none are absent."""
    root = Path(root)
    counts = {}
    base = root / SOURCE
    if not base.is_dir():
        return counts
    for path in sorted(base.rglob("*")):
        if not path.is_file() or path.suffix not in SUFFIXES or is_test(path.name):
            continue
        if "node_modules" in path.parts:
            continue
        found = count_sizes(path.read_text(encoding="utf-8", errors="replace"))
        if found:
            counts[path.relative_to(root).as_posix()] = found
    return counts


def render(counts):
    kept = {path: count for path, count in sorted(counts.items()) if count > 0}
    return json.dumps(kept, indent=1, sort_keys=True) + "\n"


def parse_baseline(text, label):
    try:
        data = json.loads(text)
    except json.JSONDecodeError as error:
        raise FontError("web font ratchet: {0} is not valid JSON ({1})".format(label, error.msg))
    if not isinstance(data, dict):
        raise FontError("web font ratchet: {0} must be a JSON object of file to count".format(label))
    counts = {}
    for key, value in data.items():
        if not isinstance(key, str) or not key.startswith(SOURCE + "/"):
            raise FontError("web font ratchet: {0} has a key outside {1}: {2!r}".format(label, SOURCE, key))
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            raise FontError("web font ratchet: {0} count for {1} must be a non-negative integer".format(label, key))
        if value > 0:
            counts[key] = value
    return counts


def violations(actual, baseline, hint=None):
    """Files over the baseline. Missing on either side counts as zero; a file under it passes (lowerable)."""
    hint = hint or token_hint(ROOT)
    found = []
    for path in sorted(actual):
        got = actual[path]
        allowed = baseline.get(path, 0)
        if got > allowed:
            found.append(
                "{0}: {1} hard-coded px font size(s), baseline {2}; {3}. "
                "If the sizes moved here from another file, run --update: a new file may take what other files lost".format(path, got, allowed, hint))
    return found


STRICT_WHAT = {
    "small": "font size(s) under the {0} px floor".format(FLOOR_PX),
    "rem": "rem font size(s)",
    "phantom": "undefined text-* class(es), which draw nothing",
}


def parse_strict_baseline(text, label):
    """The strict baseline: flat "<kind>:<path>" keys to counts; no phantom allowance."""
    try:
        data = json.loads(text)
    except json.JSONDecodeError as error:
        raise FontError("web font ratchet: {0} is not valid JSON ({1})".format(label, error.msg))
    if not isinstance(data, dict):
        raise FontError("web font ratchet: {0} must be a JSON object of \"<kind>:<file>\" to count".format(label))
    counts = {}
    for key, value in data.items():
        kind, _, path = key.partition(":") if isinstance(key, str) else ("", "", "")
        if kind not in KINDS or not path.startswith(SOURCE + "/"):
            raise FontError("web font ratchet: {0} key {1!r} is not \"<{2}>:{3}/...\"".format(label, key, "|".join(KINDS), SOURCE))
        if kind == "phantom":
            raise FontError("web font ratchet: {0} may not allow phantom classes ({1}); define the class or use a defined one".format(label, key))
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            raise FontError("web font ratchet: {0} count for {1} must be a non-negative integer".format(label, key))
        if value > 0:
            counts[key] = value
    return counts


def read_strict_baseline(root):
    """The committed strict counts; none committed allows none."""
    path = Path(root) / STRICT_BASELINE_REL
    return parse_strict_baseline(path.read_text(encoding="utf-8"), STRICT_BASELINE_REL) if path.is_file() else {}


def strict_violations(actual, baseline, root, defined=None):
    """Strict kinds over their baseline, a phantom class named with where it is."""
    hint = token_hint(root)
    found = []
    for key in sorted(actual):
        got, allowed = actual[key], baseline.get(key, 0)
        if got <= allowed:
            continue
        kind, _, path = key.partition(":")
        line = "{0}: {1} {2}, baseline {3}".format(path, got, STRICT_WHAT[kind], allowed)
        if kind == "phantom":
            names = phantom_classes((Path(root) / path).read_text(encoding="utf-8", errors="replace"),
                                    defined if defined is not None else defined_text_names(root))
            line += " ({0}); use a defined class or add the token to an @theme block first".format(", ".join(sorted(set(names))))
        elif kind == "small":
            line += "; text is never under text-submeta (11 px): " + hint
        else:
            line += "; " + hint
        found.append(line)
    return found


def lowerable(actual, baseline):
    """Notice lines for files under the baseline, which lowering it would tidy."""
    return ["{0}: {1} hard-coded px font size(s), baseline {2}".format(path, actual.get(path, 0), allowed)
            for path, allowed in sorted(baseline.items()) if actual.get(path, 0) < allowed]


def covers(path):
    """Whether scan counts the file: a source under web/src, tests and node_modules excluded."""
    parts = path.split("/")
    return (path.startswith(SOURCE + "/") and os.path.splitext(path)[1] in SUFFIXES and not is_test(parts[-1])
            and "node_modules" not in parts)


def base_violations(actual, baseline, merge_base):
    """Files the change took above their merge-base count while the baseline still has room (ratchet_base.held)."""
    if merge_base is None:
        return []
    paths = sorted(path for path in merge_base.changed()
                   if covers(path) and 0 < actual.get(path, 0) <= baseline.get(path, 0))
    if not paths:
        return []  # nothing the change touches has room left to rise into
    text = merge_base.texts([BASELINE_REL]).get(BASELINE_REL)
    if text is None:
        return []  # the base predates the baseline
    entries = parse_baseline(text, merge_base.label + ":" + BASELINE_REL)
    texts = merge_base.texts(paths)
    found = []
    for path in paths:
        was = count_sizes(texts[path]) if path in texts else 0
        if actual[path] > ratchet_base.held(path, baseline[path], entries, was):
            found.append(
                "{0}: {1} hard-coded px font size(s), {2} at the merge base {3} (baseline {4}); a count may not rise, "
                "even where the baseline still has room; {5}".format(path, actual[path], was, merge_base.label, baseline[path],
                                                                     token_hint(ROOT)))
    return found


def plan_update(old, actual):
    """The lowered baseline, or (None, refusals) when a count would rise or a file would take more than moved to it.

    A file with no entry may be given sizes that left other files in the same change (a component split out of, or
    moved from, a file): what a file lost, by a lowered count or by being gone, is a pool the new files draw on, so the
    total still never goes up."""
    pool = sum(max(0, allowed - actual.get(path, 0)) for path, allowed in old.items())
    refusals = []
    for path in sorted(actual):
        got = actual[path]
        allowed = old.get(path, 0)
        if got <= allowed:
            continue
        if allowed:
            refusals.append("web font ratchet: refusing to raise {0} from {1} to {2}".format(path, allowed, got))
        elif got <= pool:
            pool -= got
        else:
            refusals.append(
                "web font ratchet: refusing to add {0} with {1} px font size(s); only {2} left other files in this change "
                "(a moved file's sizes may follow it, new ones may not)".format(path, got, pool))
    if refusals:
        return None, refusals
    return {path: count for path, count in actual.items() if count > 0}, []


def check(root, base=None, env=None, notes=None):
    """Failure lines: files over the baseline, or above their merge-base count. notes receives the lowerable ones."""
    path = Path(root) / BASELINE_REL
    if not path.is_file():
        return ["web font ratchet: baseline missing ({0}); refusing to invent counts for existing sizes".format(BASELINE_REL)]
    actual, baseline = scan(root), parse_baseline(path.read_text(encoding="utf-8"), BASELINE_REL)
    strict_actual, strict_baseline = scan_strict(root), read_strict_baseline(root)
    if notes is not None:
        notes.extend(lowerable(actual, baseline))
        notes.extend("{0}: {1} {2}, baseline {3}".format(key.partition(":")[2], strict_actual.get(key, 0),
                                                         STRICT_WHAT[key.partition(":")[0]], allowed)
                     for key, allowed in sorted(strict_baseline.items()) if strict_actual.get(key, 0) < allowed)
    problems = violations(actual, baseline, token_hint(root)) + strict_violations(strict_actual, strict_baseline, root)
    try:
        merge_base = ratchet_base.resolve(root, base, env)
        return problems + base_violations(actual, baseline, merge_base)
    except ratchet_base.BaseError as error:
        raise FontError("web font ratchet: " + str(error))


def update(root):
    path = Path(root) / BASELINE_REL
    if not path.is_file():
        raise FontError("web font ratchet: no baseline at {0}; refusing to create one".format(BASELINE_REL))
    planned, refusals = plan_update(parse_baseline(path.read_text(encoding="utf-8"), BASELINE_REL), scan(root))
    strict_path = Path(root) / STRICT_BASELINE_REL
    strict_old, strict_new = read_strict_baseline(root), scan_strict(root)
    # the strict kinds only fall: a count above its entry (a new file's included) is a failure for check, not an update
    refusals += ["web font ratchet: refusing to raise {0} from {1} to {2}".format(key, strict_old.get(key, 0), n)
                 for key, n in sorted(strict_new.items()) if n > strict_old.get(key, 0)]
    if refusals:
        return refusals
    # no strict baseline: nothing to lower (and none is created: with none, nothing is allowed)
    targets = ((path, planned, "baseline"),) + (((strict_path, strict_new, "strict baseline"),) if strict_path.is_file() else ())
    for target, counts, label in targets:
        rendered = render(counts)
        if target.read_text(encoding="utf-8") != rendered:
            target.write_text(rendered, encoding="utf-8")
            print("web font ratchet: lowered the {0} to {1} entr(ies)".format(label, len(counts)))
        else:
            print("web font ratchet: {0} already matches ({1} entr(ies))".format(label, len(counts)))
    return []


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(ROOT), help="repository root (default: this checkout)")
    parser.add_argument("--base", help="base ref for the merge-base limit (default: CI_BASE_SHA; with neither, "
                                       "only the baseline holds)")
    parser.add_argument("--update", action="store_true", help="lower the baseline; refuses to raise or to add a file")
    parser.add_argument("--init", action="store_true", help="write the first baseline from the tree (only when none exists)")
    args = parser.parse_args(argv)
    try:
        if args.init:
            path = Path(args.root) / BASELINE_REL
            if path.exists():
                raise FontError("web font ratchet: {0} exists; use --update".format(BASELINE_REL))
            path.write_text(render(scan(args.root)), encoding="utf-8")
            strict = Path(args.root) / STRICT_BASELINE_REL
            if not strict.exists():
                strict.write_text(render({k: n for k, n in scan_strict(args.root).items() if not k.startswith("phantom:")}),
                                  encoding="utf-8")
            print("web font ratchet: wrote the first baseline")
            return 0
        notes = []
        problems = update(args.root) if args.update else check(args.root, args.base, notes=notes)
    except FontError as error:
        print(error, file=sys.stderr)
        return 2
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 1
    if not args.update:
        ratchet_base.print_notice("web font ratchet", notes, "python3 scripts/ci/web_font_ratchet.py --update")
        total = sum(parse_baseline((Path(args.root) / BASELINE_REL).read_text(encoding="utf-8"), BASELINE_REL).values())
        strict = read_strict_baseline(args.root)
        by_kind = {kind: sum(n for key, n in strict.items() if key.startswith(kind + ":")) for kind in KINDS}
        print("web font ratchet: {0} hard-coded px font size(s) in the baseline, {1} under {2} px, {3} in rem, "
              "no undefined text-* class; none above it".format(total, by_kind["small"], FLOOR_PX, by_kind["rem"]))
    return 0


if __name__ == "__main__":
    sys.exit(main())
