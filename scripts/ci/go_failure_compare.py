#!/usr/bin/env python3
"""Shared Go test failure parsing and base-comparison helpers for pr_watch_repair and merge_verify."""
from collections import Counter
import hashlib
import json
from pathlib import Path
import re
import tempfile

HARD_FAILURE_RE = re.compile(
    r"(?:\[build failed\]|\[setup failed\]|build constraints exclude all Go files|"
    r"^vet:\s|^# \S+ \[)",
    re.M,
)
TIMEOUT_PANIC_RE = re.compile(r"panic:\s+test timed out", re.I)
TOOLCHAIN_MISMATCH_RE = re.compile(
    r"(?:requires go >=|cannot find toolchain|GOTOOLCHAIN=local|go: go\.mod requires go)",
    re.I,
)
FAIL_TEST_RE = re.compile(r"^\s*--- FAIL:\s+(\S+)", re.M)
PARTITIONED_FAIL_RE = re.compile(r"^--- FAIL:\s+([^\s]+)\s+\(([^,]+),")
# A real package summary line of standard `go test` output. Go pads the first column to four characters
# (`ok  \t<pkg>\t<time>`, `?   \t<pkg>\t[no test files]`) and prints `FAIL\t<pkg>\t<time>` or
# `FAIL\t<pkg> [build failed]` / `[setup failed]`. Anything else (`ok\tfoo`, `ok \trow1`, `FAIL\tfoo`) is a line a
# test printed.
PKG_SUMMARY_RE = re.compile(r"^(?:(ok)  \t(\S+)\t|(FAIL)\t(\S+)(?:\t| \[)|(\?)   \t(\S+)\t)")
PANIC_LINE_RE = re.compile(r"^(?:panic|fatal error):\s+", re.M)
# Worktrees, the shared sandbox tmp/home, and merge_verify's per-run `t<N>`/`h<N>` TMPDIR/HOME directories.
# Either separator (and the doubled backslash of a %q-quoted Windows path), so a path a test prints compares equal
# between the merged and base trees on Windows hosts too.
TEMP_WORKTREE_RE = re.compile(r"merge-verify-[A-Za-z0-9_-]+[\\/]+(?:base-tree|tree|tmp|home|[th]\d+)")
TEST_DURATION_RE = re.compile(r"\s+\(\d+(?:\.\d+)?s\)\s*$")
HEX_NUMBER_RE = re.compile(r"0x[0-9a-fA-F]+")
DIGITS_RE = re.compile(r"\d+")
TEST_FRAME_PREFIXES = ("--- FAIL:", "--- PASS:", "--- SKIP:", "=== ")

BASE_CACHE_VERSION = 4
MAX_CACHED_FAILURE_LINES = 2000


def failed_test_names(text):
    """Extract sorted top-level Go test names from `go test` output."""
    names = set()
    for match in FAIL_TEST_RE.finditer(text or ""):
        names.add(match.group(1).split("/")[0])
    return sorted(names)


def failed_full_test_names(text):
    """Extract sorted full Go test names (including subtests) from `go test` output."""
    names = set()
    for match in FAIL_TEST_RE.finditer(text or ""):
        names.add(match.group(1))
    return sorted(names)


def is_hard_compile_or_setup_failure(text):
    """True when Go output contains build/setup/vet failures that must never be base-exempted."""
    return bool(HARD_FAILURE_RE.search(text or ""))


def is_timeout_panic(text):
    """True when `go test` hit its internal `-timeout` panic."""
    return bool(TIMEOUT_PANIC_RE.search(text or ""))


def is_toolchain_mismatch(text):
    """True when the host Go toolchain version does not satisfy go.mod."""
    return bool(TOOLCHAIN_MISMATCH_RE.search(text or ""))


def has_test_panic(text):
    """True when a Go test panicked (which can abort later tests in the same package)."""
    return bool(PANIC_LINE_RE.search(text or ""))


def failed_go_tests(worktree, text, mod_dir="server", import_to_rel=None):
    """Map each failing package to its sorted top-level failed test names.

    Supports both:
    - Partitioned output (`--- FAIL: TestName (/path/server/pkg, ...)`) used by pr_watch_repair.
    - Standard `go test` output (`--- FAIL: TestName (0.01s)` followed by `FAIL\\t<import_path>\\t...`).

    When `import_to_rel` is provided, keys are relative Go package paths (`./pkg/...`); otherwise keys are
    paths relative to `<worktree>/<mod_dir>` without leading `./` (matching pr_watch_repair's convention).
    Package boundaries come from _text_package_failures (real summary lines only).
    """
    result = {}
    for pkg_key, names in _text_package_failures(text, mod_dir, import_to_rel).items():
        if names and _package_dir_has_go(worktree, mod_dir, pkg_key):
            result[pkg_key] = sorted({name.split("/")[0] for name in names})
    return result


def package_summary(line):
    """(kind, import path) for a real `go test` package summary line, kind "ok", "FAIL" or "?"; else None."""
    match = PKG_SUMMARY_RE.match(line or "")
    if not match:
        return None
    if match.group(1):
        return "ok", match.group(2)
    if match.group(3):
        return "FAIL", match.group(4)
    return "?", match.group(6)


def _package_dir_has_go(worktree, mod_dir, pkg_key):
    mod_root = Path(worktree) if mod_dir == "." else Path(worktree) / mod_dir
    rel_dir = pkg_key[2:] if pkg_key.startswith("./") else ("" if pkg_key == "." else pkg_key)
    pkg_dir = mod_root if not rel_dir else mod_root / rel_dir
    return pkg_dir.is_dir() and any(pkg_dir.glob("*.go"))


def _text_package_failures(text, mod_dir, import_to_rel):
    """{package key: full failed test names} from standard or partitioned `go test` text output (F2, #33612).

    `--- FAIL:` lines collect until the next real package summary line (package_summary) of a package of the module:
    a FAIL summary gives them to that package, an `ok` or `?` summary drops them. With import_to_rel, a summary naming
    any other path is a line a test printed and changes nothing; without it (pr_watch_repair) packages are matched
    below `/<mod_dir>/` and a summary outside it still ends the block.
    """
    marker = f"/{mod_dir}/" if mod_dir != "." else "/"
    failures = {}
    pending = set()
    for line in (text or "").splitlines():
        pm = PARTITIONED_FAIL_RE.match(line)
        if pm and marker in pm.group(2):
            pkg = pm.group(2).split(marker, 1)[1].strip()
            if import_to_rel is not None:
                pkg_key = "." if pkg in ("", ".") else ("./" + pkg.lstrip("./"))
            else:
                pkg_key = pkg
            failures.setdefault(pkg_key, set()).add(pm.group(1))
            continue
        tm = FAIL_TEST_RE.match(line)
        if tm:
            pending.add(tm.group(1))
            continue
        summary = package_summary(line)
        if summary is None:
            continue
        kind, imp = summary
        pkg_key = _package_key(imp, marker, import_to_rel)
        if pkg_key is None and import_to_rel is not None:
            continue
        if pkg_key is not None and kind == "FAIL" and pending:
            failures.setdefault(pkg_key, set()).update(pending)
        pending = set()
    return failures


def _package_key(imp, marker, import_to_rel):
    """Key of import path imp: its import_to_rel entry when a map is given (only those count then, so a path a test
    printed never matches), else the path below marker (pr_watch_repair's convention); None for other paths."""
    if import_to_rel is not None:
        return import_to_rel.get(imp)
    if marker in ("/" + imp):
        return ("/" + imp).split(marker, 1)[1]
    return None


def failed_go_full_tests(worktree, text, mod_dir="server", import_to_rel=None):
    """Map each failing package to {top_level_test: sorted full failure names (including subtests)}."""
    result = {}
    for pkg_key, full_names in _text_package_failures(text, mod_dir, import_to_rel).items():
        if not full_names or not _package_dir_has_go(worktree, mod_dir, pkg_key):
            continue
        by_top = {}
        for full in sorted(full_names):
            by_top.setdefault(full.split("/")[0], []).append(full)
        result[pkg_key] = by_top
    return result


def failed_go_packages(text, mod_dir="server", import_to_rel=None):
    """Return sorted package keys for EVERY `FAIL\\t<pkg>` line in `go test` output.

    Unmapped import paths are kept verbatim so unattributed package failures (e.g., goroutine panics,
    TestMain os.Exit(1), or crashes with no `--- FAIL:` line) are never silently dropped.
    """
    marker = f"/{mod_dir}/" if mod_dir != "." else "/"
    pkgs = set()
    for line in (text or "").splitlines():
        summary = package_summary(line)
        if summary is None or summary[0] != "FAIL":
            continue
        imp = summary[1]
        if import_to_rel is not None and imp in import_to_rel:
            pkgs.add(import_to_rel[imp])
        elif marker in ("/" + imp):
            tail = ("/" + imp).split(marker, 1)[1]
            pkgs.add(("./" + tail) if import_to_rel is not None else tail)
        else:
            pkgs.add(imp)
    return sorted(pkgs)


def _normalize_diagnostic_line(line):
    text = TEMP_WORKTREE_RE.sub("<worktree>", line.strip())
    text = TEST_DURATION_RE.sub("", text)
    return text


def normalize_failure_line(line):
    """Normalize one `go test` diagnostic line for comparing failure output across runs and trees (P2-2b).

    Strips indentation, replaces merge_verify worktree/sandbox prefixes, hex numbers and digit runs (line numbers,
    counts, ports, durations, temp-dir suffixes) so a base-red test's output compares equal between the merged tree
    and base when only positions or counters moved. Returns "" for blank lines and test framing lines
    (`--- FAIL:`, `--- PASS:`, `--- SKIP:`, `=== RUN` ...).
    """
    text = (line or "").strip()
    if not text or text.startswith(TEST_FRAME_PREFIXES):
        return ""
    text = TEMP_WORKTREE_RE.sub("<worktree>", text)
    text = HEX_NUMBER_RE.sub("0xN", text)
    return DIGITS_RE.sub("N", text)


def failure_line_key(normalized):
    """Short stable digest of a normalized failure line (cache-friendly multiset key)."""
    return hashlib.sha256(normalized.encode("utf-8")).hexdigest()[:16]


def _count_line(counts, samples, top, raw):
    norm = normalize_failure_line(raw)
    if not norm:
        return
    key = failure_line_key(norm)
    counts.setdefault(top, Counter())[key] += 1
    samples.setdefault(top, {}).setdefault(key, raw.strip())


def max_line_counts(*counters):
    """Per-key maximum across Counters/dicts (the most occurrences any single run printed)."""
    merged = Counter()
    for counter in counters:
        for key, count in (counter or {}).items():
            if count > merged[key]:
                merged[key] = count
    return merged


def _parse_go_test_json(text):
    """[(package, test, action, output)] for each `go test -json` event; other lines are (None, None, None, line).

    Only objects with a string Action are events: any other line, JSON or not, is kept as text (R2-F3). A failed
    build (a `build-fail` event, or a package `fail` naming FailedBuild) adds a (None, None, "build-fail", None)
    marker, so GoTestJSONRun.build_failed() does not depend on the `[build failed]` text (R2-F2).
    """
    events = []
    for raw in (text or "").splitlines(keepends=True):
        stripped = raw.strip()
        event = None
        if stripped.startswith("{"):
            try:
                event = json.loads(stripped)
            except ValueError:
                event = None
        if not isinstance(event, dict) or not isinstance(event.get("Action"), str):
            events.append((None, None, None, raw if raw.endswith("\n") else raw + "\n"))
            continue
        fields = [event.get(key) for key in ("Package", "Test", "Action", "Output")]
        events.append(tuple(value if isinstance(value, str) and value else None for value in fields))
        failed_build = event.get("FailedBuild")
        if event.get("Action") == "build-fail" or (isinstance(failed_build, str) and failed_build):
            events.append((None, None, "build-fail", None))
    return events


class GoTestJSONRun:
    """Parsed `go test -json` output, attributed by package and test from go's own events (#33612).

    go names each event's Package, and test2json only takes framing lines the testing package marks as framing, so a
    line a test prints that looks like a package summary or framing (`ok  \\t<pkg>\\t...`, `FAIL\\t<pkg>`,
    `--- FAIL: TestX`) stays output of that test, and a panic inside a test is reported as that test's output.
    Test-level data assumes one package; on multi-package output use for_package(import_path) first.

    - text: every event's Output plus non-JSON lines (go command errors), in order;
    - failure_text(): like non-verbose `go test` output: no `=== ` framing and no output of tests that passed or were
      skipped; non-JSON lines and build output first, then each package's lines;
    - failed_packages(): import paths that failed or did not finish (R2-F2): a package-level `fail`, a failed or
      unfinished test, or a package with events but no package-level result (a cut-off stream);
    - panicked_outside_tests(): a `panic:` line printed outside any test (TestMain, init) in a failed run;
    - build_failed(): a `build-fail` event or a package result naming FailedBuild;
    - status: {full test name: "pass" | "fail" | "skip"} from terminal test actions;
    - started: full test names that emitted a `run` action (a started test without a terminal action never
      finished: the binary exited mid-test through a panic in another goroutine, os.Exit, or a crash);
    - failed_tops(), failed_full(): failed top-level tests, and {top: failed full names under it};
    - line_counts(top, exclude), failure_lines(): Counters of normalized output lines printed by FAILED tests,
      mirroring non-verbose `go test` (passing subtests' logs are not counted);
    - signatures(): {top: digest of its first 16 failure lines}, checked against base-failure cache entries.
    """

    def __init__(self, text=None, events=None):
        self._events = _parse_go_test_json(text) if events is None else events
        self.status = {}
        self.started = set()
        self._test_status = {}
        self._started_tests = set()
        self._package_status = {}
        self._packages = set()
        for pkg, test, action, _ in self._events:
            if pkg:
                self._packages.add(pkg)
            if test:
                if action == "run":
                    self.started.add(test)
                    self._started_tests.add((pkg, test))
                elif action in ("pass", "fail", "skip"):
                    self.status[test] = action
                    self._test_status[(pkg, test)] = action
            elif pkg and action in ("pass", "fail", "skip"):
                self._package_status[pkg] = action
        self.text = "".join(output for _, _, _, output in self._events if output)

    def for_package(self, import_path):
        """The events of one package, as their own run."""
        return GoTestJSONRun(events=[event for event in self._events if event[0] == import_path])

    def failed_packages(self):
        failed = {pkg for pkg, action in self._package_status.items() if action == "fail"}
        failed |= {pkg for (pkg, _), action in self._test_status.items() if pkg and action == "fail"}
        failed |= {pkg for pkg, test in self._started_tests if pkg and (pkg, test) not in self._test_status}
        failed |= {pkg for pkg in self._packages if pkg not in self._package_status}
        return sorted(failed)

    def panicked_outside_tests(self):
        return any(pkg and not test and action == "output" and output and PANIC_LINE_RE.search(output)
                   for pkg, test, action, output in self._events)

    def build_failed(self):
        return any(action == "build-fail" for _, _, action, _ in self._events)

    def failed(self):
        return {name for name, state in self.status.items() if state == "fail"}

    def unfinished(self):
        return sorted(self.started - set(self.status))

    def failed_tops(self):
        return sorted({name.split("/")[0] for name in self.failed()})

    def failed_full(self):
        by_top = {}
        for name in sorted(self.failed()):
            by_top.setdefault(name.split("/")[0], []).append(name)
        return by_top

    def _failed_lines(self):
        """(top, test, line) for every output line of a failed test, in event order."""
        for pkg, test, action, output in self._events:
            if action != "output" or not test or not output or self._test_status.get((pkg, test)) != "fail":
                continue
            for line in output.splitlines():
                yield test.split("/")[0], test, line

    def line_counts(self, top, exclude=()):
        counts = {}
        samples = {}
        excluded = set(exclude)
        for test_top, name, line in self._failed_lines():
            if test_top == top and name not in excluded:
                _count_line(counts, samples, top, line)
        return counts.get(top, Counter())

    def failure_lines(self):
        """(counts, samples): {top: Counter({line_key: occurrences})} for each failed top-level test (subtests
        included) and {top: {line_key: first raw line}}."""
        counts = {top: Counter() for top in self.failed_tops()}
        samples = {}
        for top, _, line in self._failed_lines():
            _count_line(counts, samples, top, line)
        return counts, samples

    def signatures(self):
        """{top: digest} of each failed top-level test's first 16 failure lines (worktree paths and durations
        normalized; framing lines dropped), so a base-failure cache hit needs the same failure mode, not just the
        same name."""
        bodies = {top: [] for top in self.failed_tops()}
        for top, _, line in self._failed_lines():
            norm = _normalize_diagnostic_line(line)
            if norm and not norm.startswith(TEST_FRAME_PREFIXES):
                bodies.setdefault(top, []).append(norm)
        return {
            top: hashlib.sha256("\n".join(body[:16] or [f"--- FAIL: {top}"]).encode("utf-8")).hexdigest()[:16]
            for top, body in bodies.items()
        }

    def failure_text(self):
        head = []
        per_package = {}
        for pkg, test, _, output in self._events:
            if not output:
                continue
            if test and (output.startswith("=== ") or self._test_status.get((pkg, test)) in ("pass", "skip")):
                continue
            (per_package.setdefault(pkg, []) if pkg else head).append(output)
        return "".join(head + [chunk for chunks in per_package.values() for chunk in chunks])


def _valid_cache_entry(val):
    if not isinstance(val, dict) or not isinstance(val.get("sig"), str):
        return None
    full = val.get("full")
    lines = val.get("lines")
    if not isinstance(full, list) or not all(isinstance(name, str) for name in full):
        return None
    if not isinstance(lines, dict) or len(lines) > MAX_CACHED_FAILURE_LINES:
        return None
    if not all(isinstance(k, str) and isinstance(v, int) and not isinstance(v, bool) and v > 0
               for k, v in lines.items()):
        return None
    return {"sig": val["sig"], "full": sorted(set(full)), "lines": dict(lines)}


def load_base_failures_cache(cache_dir, base_sha):
    """Load the validated v4 base-failure cache stored outside any worktree.

    Shape: {cache_key: {top_test: {"sig": signature, "full": [failing full names seen on base, union of runs],
    "lines": {failure_line_key: max occurrences in one base run}}}}. Older versions and invalid entries are ignored.
    """
    path = Path(cache_dir) / f"{base_sha}.json"
    if not path.is_file():
        return {}
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    if not isinstance(data, dict) or data.get("base_sha") != base_sha or data.get("version") != BASE_CACHE_VERSION:
        return {}
    entries = data.get("failures")
    if not isinstance(entries, dict):
        return {}
    validated = {}
    for key, val in entries.items():
        if isinstance(key, str) and isinstance(val, dict):
            cleaned = {}
            for test, entry in val.items():
                entry = _valid_cache_entry(entry) if isinstance(test, str) else None
                if entry is not None:
                    cleaned[test] = entry
            if cleaned:
                validated[key] = cleaned
    return validated


def save_base_failures_cache(cache_dir, base_sha, failures_map):
    """Atomically save the v4 base-failure cache keyed by base_sha outside any worktree."""
    cache_path = Path(cache_dir)
    cache_path.mkdir(parents=True, exist_ok=True)
    target = cache_path / f"{base_sha}.json"
    payload = {"base_sha": base_sha, "version": BASE_CACHE_VERSION, "failures": failures_map}
    tmp = None
    try:
        with tempfile.NamedTemporaryFile(
            mode="w", encoding="utf-8", dir=cache_path,
            prefix=f".{base_sha}.", suffix=".tmp", delete=False,
        ) as handle:
            tmp = Path(handle.name)
            handle.write(json.dumps(payload, indent=2, sort_keys=True) + "\n")
        tmp.replace(target)
    except OSError:
        if tmp is not None:
            try:
                tmp.unlink(missing_ok=True)
            except OSError:
                pass
