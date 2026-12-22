#!/usr/bin/env python3
"""Run Go guard suites once. Only failing tests need a comparison with the merge base."""
import argparse
from collections import Counter, defaultdict
from dataclasses import dataclass
import importlib.util
import itertools
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

# Isolated invocations must load only the helper staged beside this script.
_spec = importlib.util.spec_from_file_location("_proc", Path(__file__).resolve().parent / "_proc.py")
_proc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_proc)

run_command = _proc.run
SERVER_MODULE_PREFIX = "github.com/nwverse/persona/server/"
PANIC_SENTINEL = "__archguard_delta_panic__\n"
PANIC_FOLLOW_UP_ROUNDS = 3
GOROUTINE_PANIC_RE = re.compile(r"panic:\s+(?:Fail|Log|Skip)\s+in goroutine after\s+(\S+)\s+has completed")


@dataclass(frozen=True)
class Target:
    name: str
    packages: tuple
    run: str = ""
    tags: tuple = ()
    goflags: tuple = ()
    include_continuations: bool = False


ARCHGUARD_TARGET = Target(
    name="archguard",
    packages=("./internal/archguard/...",),
)

CROSS_CUTTING_TARGETS = (
    Target(
        name="whole-guards",
        packages=(
            "./internal/i18n",
            "./internal/lazyre",
            "./internal/tzguard",
            "./internal/hub/storeguard",
            "./plugins",
            "./internal/prompts",
            "./internal/mcptoolgolden",
            "./internal/extension/conformance",
            "./internal/assistant/tooltelemetry",
        ),
        include_continuations=True,
    ),
    Target(
        name="depguard",
        packages=(
            "./cmd/persona-hub",
            "./cmd/persona-manager",
            "./cmd/persona-node",
            "./cmd/personad",
            "./internal/update",
            "./internal/upgrade",
            "./internal/hubcli",
        ),
        run=(
            "^(TestPersonaHubDoesNotLinkTheManager"
            "|TestPersonaManagerDoesNotLinkTheHub"
            "|TestPersonaManagerDoesNotLinkTheNodeAgentExecRoot"
            "|TestPersonaNodeDoesNotLinkTheHubOrTheManager"
            "|TestPersonadDoesNotLinkTelegram"
            "|TestOneBuild"
            "|TestPublishedHubPolicy"
            "|TestBridgePolicy.*"
            "|TestPreflightExportsCompiledDeclaration)$"
        ),
        include_continuations=True,
    ),
    Target(
        name="lark-inventory",
        packages=("./internal/modules/lark",),
        run="^TestLarkMigrationInventory$",
        include_continuations=True,
    ),
    Target(
        name="hub-guards",
        packages=("./internal/hub",),
        run=(
            "^(TestHubAnswersOnlyItsOwnRoutes"
            "|TestHubDoesNotImportTheManager"
            "|TestHubCallsNoModel"
            "|TestHubStoreStaysSmall"
            "|TestTheHubOpensNoneOfTheManagersFiles"
            "|TestGoldenMCPTools"
            "|TestNoWholeListMCPToolGoldens"
            "|TestRouteScopes"
            "|TestEveryExtensionRouteIsBounded)$"
        ),
        goflags=(
            "-gcflags=github.com/nwverse/persona/server/internal/hub=-dwarf=false",
            "-ldflags=-w",
        ),
        include_continuations=True,
    ),
    Target(
        name="assistant-prompt-guards",
        packages=("./internal/assistant",),
        tags=(
            "assistant_shard",
            "assistant_tools_prompts",
            "assistant_supervise",
            "assistant_approvals_asks",
        ),
        run=(
            "^(TestPromptSizeRatchet"
            "|TestSupervisionPolicySizeBudget"
            "|TestOutboundPromptsFitExistingBudget"
            "|TestGoldenSupervisionInstructions"
            "|TestGoldenMCPDiscoveryLanguages"
            "|TestGoldenAssistantClaudeMD"
            "|TestGoldenAssistantClaudeMDLanguage"
            "|TestGoldenMainHandoff"
            "|TestGoldenAssistantViewRepair"
            "|TestGoldenAssistantVisualReplies)$"
        ),
        goflags=(
            "-gcflags=github.com/nwverse/persona/server/internal/assistant=-dwarf=false",
            "-ldflags=-w",
        ),
        include_continuations=True,
    ),
)

SUITES = {
    "archguard": (ARCHGUARD_TARGET,),
    "cross-cutting": CROSS_CUTTING_TARGETS,
}


def _module_path(root):
    go_mod = Path(root) / "server/go.mod"
    if go_mod.is_file():
        match = re.search(r"^module\s+(\S+)", go_mod.read_text(encoding="utf-8"), re.M)
        if match:
            return match.group(1)
    return SERVER_MODULE_PREFIX[:-1]


def _relative_package(pkg, module_path=None):
    mod = module_path or SERVER_MODULE_PREFIX[:-1]
    if pkg == mod:
        return "."
    prefix = mod + "/"
    if pkg.startswith(prefix):
        return "./" + pkg[len(prefix):]
    return pkg


def _target_packages(root, target, only, module_path=None):
    if not only:
        return list(target.packages)
    # Narrow the base rerun to only the packages that actually failed on HEAD when they map cleanly to directories.
    server_dir = Path(root) / "server"
    narrowed = []
    for pkg in sorted({pkg for pkg, _ in only}):
        rel = _relative_package(pkg, module_path)
        if not rel.startswith("./") and rel != ".":
            return list(target.packages)
        pkg_dir = server_dir if rel == "." else server_dir / rel[2:]
        if pkg_dir.is_dir():
            narrowed.append(rel)
    return narrowed


def _exact_run_pattern(only):
    # Go splits -run at unescaped slashes. Match each subtest component exactly.
    names = sorted({name for _, name in only})
    return "|".join("/".join("^" + re.escape(part) + "$" for part in name.split("/"))
                    for name in names)


def _is_escaped_at(text, index):
    backslashes = 0
    i = index - 1
    while i >= 0 and text[i] == "\\":
        backslashes += 1
        i -= 1
    return (backslashes % 2) == 1


def _split_top_level(pattern, sep):
    """Split pattern on unescaped `sep` outside (...) and [...]."""
    parts = []
    buf = []
    depth = 0
    in_class = False
    i = 0
    while i < len(pattern):
        ch = pattern[i]
        if ch == "\\":
            if i + 1 >= len(pattern):
                raise ValueError(f"dangling escape in -run pattern {pattern!r}")
            buf.append(pattern[i:i + 2])
            i += 2
            continue
        if in_class:
            buf.append(ch)
            if ch == "]":
                in_class = False
            i += 1
            continue
        if ch == "[":
            in_class = True
            buf.append(ch)
        elif ch == "(":
            depth += 1
            buf.append(ch)
        elif ch == ")":
            depth -= 1
            if depth < 0:
                raise ValueError(f"unbalanced parentheses in -run pattern {pattern!r}")
            buf.append(ch)
        elif ch == sep and depth == 0:
            parts.append("".join(buf))
            buf = []
        else:
            buf.append(ch)
        i += 1
    if in_class or depth != 0:
        raise ValueError(f"unbalanced group or class in -run pattern {pattern!r}")
    parts.append("".join(buf))
    return parts


def _is_single_wrapped_group(text):
    if not (text.startswith("(") and text.endswith(")")) or text.startswith("(?"):
        return False
    depth = 0
    in_class = False
    i = 0
    while i < len(text):
        ch = text[i]
        if ch == "\\":
            i += 2
            continue
        if in_class:
            if ch == "]":
                in_class = False
            i += 1
            continue
        if ch == "[":
            in_class = True
        elif ch == "(":
            depth += 1
        elif ch == ")":
            depth -= 1
            if depth == 0 and i != len(text) - 1:
                return False
        i += 1
    return depth == 0


def _has_unescaped_outside_class(text, chars):
    in_class = False
    i = 0
    while i < len(text):
        ch = text[i]
        if ch == "\\":
            i += 2
            continue
        if in_class:
            if ch == "]":
                in_class = False
            i += 1
            continue
        if ch == "[":
            in_class = True
        elif ch in chars:
            return True
        i += 1
    return False


def _validate_run_leaf(expr, raw_pattern):
    if not expr:
        raise ValueError(f"empty alternative in -run pattern {raw_pattern!r}")
    if _has_unescaped_outside_class(expr, "|^$"):
        raise ValueError(f"unsupported -run alternative {expr!r} in {raw_pattern!r}")
    try:
        re.compile(expr)
    except re.error as err:
        raise ValueError(f"invalid -run alternative {expr!r} in {raw_pattern!r}: {err}") from err


def _parse_run_segment(segment, raw_pattern):
    if not segment:
        raise ValueError(f"empty segment in -run pattern {raw_pattern!r}")
    alternatives = []
    for branch in _split_top_level(segment, "|"):
        if not branch:
            raise ValueError(f"empty alternative in -run pattern {raw_pattern!r}")
        has_start = branch.startswith("^")
        has_end = branch.endswith("$") and not _is_escaped_at(branch, len(branch) - 1)
        if has_start != has_end:
            raise ValueError(f"unsupported half-anchored -run alternative {branch!r} in {raw_pattern!r}")
        anchored = has_start and has_end
        inner = branch[1:-1] if anchored else branch
        if not inner:
            raise ValueError(f"empty alternative in -run pattern {raw_pattern!r}")
        if _is_single_wrapped_group(inner):
            for sub in _split_top_level(inner[1:-1], "|"):
                _validate_run_leaf(sub, raw_pattern)
                alternatives.append((sub, anchored))
        else:
            _validate_run_leaf(inner, raw_pattern)
            alternatives.append((inner, anchored))
    return alternatives


def _parse_run_branches(pattern):
    """Parse a Go -run filter following Go's testing.splitRegexp order: top-level `|` first, then `/` per branch.

    Returns a list of branches; each branch is a list of slash-separated segments, and each segment is a list of
    (regex, anchored) alternatives.
    """
    branches = []
    for raw_branch in _split_top_level(pattern, "|"):
        if not raw_branch:
            raise ValueError(f"empty alternative in -run pattern {pattern!r}")
        segments = _split_top_level(raw_branch, "/")
        branches.append([_parse_run_segment(seg, pattern) for seg in segments])
    return branches


def _follow_up_run_pattern(target, remaining):
    """Build a follow-up -run pattern for remaining top-level tests, preserving subtest `/` suffixes from target.run."""
    default = "^(" + "|".join(re.escape(name) for name in remaining) + ")$"
    if not target.run:
        return default
    try:
        raw_branches = _split_top_level(target.run, "|")
        parsed = []
        for raw_branch in raw_branches:
            raw_segs = _split_top_level(raw_branch, "/")
            parsed.append((_parse_run_segment(raw_segs[0], target.run), raw_segs[1:]))
    except ValueError:
        return default
    clauses = []
    seen = set()
    for name in remaining:
        matched_branches = [
            sub_segs for top_alts, sub_segs in parsed
            if any((re.fullmatch if anchored else re.search)(alt, name) for alt, anchored in top_alts)
        ]
        if not matched_branches:
            continue
        exact_top = "^" + re.escape(name) + "$"
        if any(not sub_segs for sub_segs in matched_branches):
            if exact_top not in seen:
                seen.add(exact_top)
                clauses.append(exact_top)
        else:
            for sub_segs in matched_branches:
                clause = "/".join([exact_top, *sub_segs])
                if clause not in seen:
                    seen.add(clause)
                    clauses.append(clause)
    return "|".join(clauses) if clauses else default


def _go_test_cmd(target, packages, *, parallel=0, run_pattern=""):
    cmd = ["go", "test", "-json", "-count=1", "-trimpath"]
    if parallel > 0:
        cmd += ["-p", str(parallel)]
    if target.tags:
        cmd += ["-tags", ",".join(target.tags)]
    if target.goflags:
        cmd += list(target.goflags)
    cmd += list(packages)
    if run_pattern:
        cmd += ["-run", run_pattern]
    return cmd


def _new_parse_state():
    return {
        "output": defaultdict(list),
        "errors": defaultdict(Counter),
        "failed_tests": set(),
        "packages_started": set(),
        "packages_finished": set(),
        "incomplete_packages": set(),
        "packages_failed": set(),
        "build_failed_pkgs": set(),
        "ran_top_tests": defaultdict(set),
        "ran_tests": defaultdict(set),
        "unfinished_tests": set(),
        "panicked_tests": set(),
        "panicked_packages": set(),
        "unattributed_pkg_crashes": set(),
    }


def _parse_json_events(stdout, target, root_prefix, state):
    accepted_types = ("error", "error-continue") if target.include_continuations else ("error",)
    run_started = defaultdict(set)
    run_finished = defaultdict(set)
    run_pkg_started = set()
    run_pkg_finished = set()
    run_pkg_failed = set()
    run_pkg_panic = set()
    run_test_panic = set()
    run_late_panic = defaultdict(set)

    for line in stdout.splitlines():
        if not line.startswith("{"):
            continue
        event = json.loads(line)
        action = event.get("Action")
        pkg, test = event.get("Package"), event.get("Test")
        if action == "build-fail" or event.get("FailedBuild"):
            state["build_failed_pkgs"].add(pkg or event.get("ImportPath") or "<build>")
        if action in ("start", "run") and pkg:
            run_pkg_started.add(pkg)
            state["packages_started"].add(pkg)
        if not test and pkg and action in ("pass", "fail", "skip"):
            run_pkg_finished.add(pkg)
            state["packages_finished"].add(pkg)
        if "Output" in event:
            text = event["Output"]
            state["output"][pkg, test].append(text)
            # Go runtime panics and unrecoverable throws (direct panic, timeout, late-goroutine panic,
            # fatal error: concurrent map writes / deadlock) have no OutputType and begin at column 0.
            # Structured test logs/errors carry an OutputType and indent continuation lines, so literals
            # like t.Log("...\npanic: ...") are not misclassified.
            if not event.get("OutputType"):
                for raw_line in text.splitlines():
                    if raw_line.startswith(("panic:", "fatal error:")):
                        if pkg:
                            run_pkg_panic.add(pkg)
                        if pkg and test:
                            run_test_panic.add((pkg, test))
                        match = GOROUTINE_PANIC_RE.match(raw_line)
                        if match and pkg:
                            run_late_panic[pkg].add(match.group(1))
        # Go 1.27 identifies the first line of each error separately from logs,
        # continuations (fix and rerun advice) and timing information.
        # Non-archguard guards such as TestHardcodedChineseBaseline and TestDefaultIdentityPromptsUnchanged
        # emit a static first line and put each offending file or hash on error-continue lines, so targets
        # with include_continuations=True keep both types.
        if event.get("OutputType") in accepted_types:
            message = re.sub(r"^\s*.*?_test\.go:\d+: ", "", event["Output"]).replace(root_prefix, "")
            state["errors"][pkg, test][message] += 1
        if action == "run" and test:
            run_started[pkg].add(test)
            state["ran_tests"][pkg].add(test)
            if "/" not in test:
                state["ran_top_tests"][pkg].add(test)
        elif action in ("pass", "fail", "skip") and test:
            run_finished[pkg].add(test)
            state["ran_tests"][pkg].add(test)
            if "/" not in test:
                state["ran_top_tests"][pkg].add(test)
        if action == "fail":
            if test:
                state["failed_tests"].add((pkg, test))
            elif pkg:
                run_pkg_failed.add(pkg)
                state["packages_failed"].add(pkg)

    for pkg in run_pkg_started - run_pkg_finished - state["build_failed_pkgs"]:
        state["incomplete_packages"].add(pkg)

    for pkg in set(run_started) - state["build_failed_pkgs"]:
        unfinished = run_started[pkg] - run_finished[pkg]
        if pkg not in run_pkg_failed:
            for name in unfinished:
                state["unfinished_tests"].add((pkg, name))

    for pkg in run_pkg_failed - state["build_failed_pkgs"]:
        unfinished = run_started[pkg] - run_finished[pkg]
        pkg_test_panics = {p_test for p_pkg, p_test in run_test_panic if p_pkg == pkg}
        if pkg in run_pkg_panic or unfinished or run_late_panic[pkg]:
            state["panicked_packages"].add(pkg)
            for name in unfinished:
                state["failed_tests"].add((pkg, name))
                state["panicked_tests"].add((pkg, name))
            for name in run_late_panic[pkg]:
                state["failed_tests"].add((pkg, name))
                state["panicked_tests"].add((pkg, name))
            for p_test in pkg_test_panics:
                state["failed_tests"].add((pkg, p_test))
                state["panicked_tests"].add((pkg, p_test))
            if pkg in run_pkg_panic and not (unfinished or run_late_panic[pkg] or pkg_test_panics):
                state["unattributed_pkg_crashes"].add(pkg)


def _list_package_tests(root, target, pkg_arg, base):
    list_pattern = "."
    if target.run:
        try:
            top_parts = [_split_top_level(branch, "/")[0] for branch in _split_top_level(target.run, "|")]
            list_pattern = "|".join(part for part in top_parts if part) or "."
        except ValueError:
            list_pattern = target.run
    cmd = ["go", "test", "-list", list_pattern]
    if target.tags:
        cmd += ["-tags", ",".join(target.tags)]
    cmd.append(pkg_arg)
    result = run_command(cmd, cwd=Path(root) / "server", env=dict(os.environ, CI_BASE_SHA=base),
                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if result.returncode != 0:
        raise RuntimeError(f"{target.name}: go test -list failed for {pkg_arg}: {result.stderr.strip()}")
    return [line.strip() for line in result.stdout.splitlines() if re.fullmatch(r"Test\S*", line.strip())]


def _check_complete_run(target, packages, module_path, state, *, check_concrete_packages):
    incomplete_pkgs = set(state["incomplete_packages"]) | (state["packages_started"] - state["packages_finished"])
    if check_concrete_packages:
        for rel in packages:
            if rel.endswith("/...") or rel == "...":
                continue
            expected = module_path if rel == "." else (f"{module_path}/{rel[2:]}" if rel.startswith("./") else rel)
            if expected not in state["packages_finished"]:
                incomplete_pkgs.add(expected)
    incomplete_pkgs -= state["build_failed_pkgs"]
    unfinished_tests = sorted(state["unfinished_tests"])
    if incomplete_pkgs or unfinished_tests:
        for lines in state["output"].values():
            print("".join(lines), end="", file=sys.stderr)
        details = []
        if incomplete_pkgs:
            details.append("unfinished package(s): " + ", ".join(sorted(incomplete_pkgs)))
        if unfinished_tests:
            details.append("unfinished test(s): " + ", ".join(f"{pkg} {name}" for pkg, name in unfinished_tests))
        raise RuntimeError(f"{target.name}: interrupted or incomplete go test run ({'; '.join(details)})")


def _verify_ran_tests(target, packages, module_path, ran_top_tests, ran_tests):
    all_ran_top = {name for names in ran_top_tests.values() for name in names}
    all_ran_full = {name for names in ran_tests.values() for name in names}
    if target.run:
        try:
            branches = _parse_run_branches(target.run)
        except ValueError as err:
            raise RuntimeError(f"{target.name}: {err}") from err
        missing_top = []
        missing_sub = []
        for branch in branches:
            if len(branch) == 1:
                for alt, anchored in branch[0]:
                    if not any((re.fullmatch if anchored else re.search)(alt, name) for name in all_ran_top):
                        missing_top.append(alt)
            else:
                for combo in itertools.product(*branch):
                    matched = False
                    for name in all_ran_full:
                        parts = name.split("/")
                        if len(parts) < len(branch):
                            continue
                        if all((re.fullmatch if anchored else re.search)(alt, parts[i])
                               for i, (alt, anchored) in enumerate(combo)):
                            matched = True
                            break
                    if not matched:
                        missing_sub.append("/".join(alt for alt, _ in combo))
        if missing_top and not missing_sub:
            raise RuntimeError(
                f"{target.name}: -run filter matched no top-level test(s) on HEAD: {', '.join(missing_top)}"
            )
        if missing_top or missing_sub:
            missing = missing_top + missing_sub
            raise RuntimeError(
                f"{target.name}: -run subtest filter matched no test(s) on HEAD: {', '.join(missing)}"
            )
        return

    missing_pkgs = []
    for rel in packages:
        if rel.endswith("/...") or rel == "...":
            continue
        expected = module_path if rel == "." else (f"{module_path}/{rel[2:]}" if rel.startswith("./") else rel)
        if not ran_top_tests.get(expected):
            missing_pkgs.append(rel)
    if missing_pkgs:
        raise RuntimeError(
            f"{target.name}: package(s) ran no top-level tests on HEAD: {', '.join(missing_pkgs)}"
        )
    if not all_ran_top:
        raise RuntimeError(f"{target.name}: ran no top-level tests on HEAD")


def failures(root, base, only=(), *, target=None, parallel=0):
    target = target or ARCHGUARD_TARGET
    mod_path = _module_path(root)
    packages = _target_packages(root, target, only, mod_path)
    if only and not packages:
        # None of the packages that failed on HEAD exist on the merge base, so every failure is new.
        return {}

    run_pattern = _exact_run_pattern(only) if only else target.run
    cmd = _go_test_cmd(target, packages, parallel=parallel, run_pattern=run_pattern)
    result = run_command(cmd, cwd=Path(root) / "server", env=dict(os.environ, CI_BASE_SHA=base),
                         stdout=subprocess.PIPE, text=True)
    if result.returncode < 0:
        if result.stdout:
            print(result.stdout, end="", file=sys.stderr)
        raise RuntimeError(f"{target.name}: go test terminated by signal {-result.returncode}")
    if only and not result.returncode:
        return {}

    state = _new_parse_state()
    root_prefix = str(root) + "/"
    _parse_json_events(result.stdout, target, root_prefix, state)
    any_nonzero = bool(result.returncode)

    if not only:
        if state["build_failed_pkgs"]:
            for lines in state["output"].values():
                print("".join(lines), end="", file=sys.stderr)
            raise RuntimeError(f"{target.name} did not report a complete set of named test failures")
        _check_complete_run(target, packages, mod_path, state, check_concrete_packages=True)

        # After a panic on HEAD, run any remaining top-level tests in the panicked package in fresh processes
        # so a pre-existing or new panic cannot hide failures in tests that were never reached.
        for pkg in sorted(state["panicked_packages"]):
            if not state["ran_top_tests"][pkg]:
                for lines in state["output"].values():
                    print("".join(lines), end="", file=sys.stderr)
                raise RuntimeError(f"{target.name}: {pkg} panicked before running any top-level test")
            pkg_arg = _relative_package(pkg, mod_path)
            listed = _list_package_tests(root, target, pkg_arg, base)
            if not listed:
                raise RuntimeError(f"{target.name}: go test -list returned no tests for panicked package {pkg}")
            remaining = [name for name in listed if name not in state["ran_top_tests"][pkg]]
            for _ in range(PANIC_FOLLOW_UP_ROUNDS):
                if not remaining:
                    break
                before_ran = set(state["ran_top_tests"][pkg])
                follow_run = _follow_up_run_pattern(target, remaining)
                follow_cmd = _go_test_cmd(target, (pkg_arg,), parallel=parallel, run_pattern=follow_run)
                follow = run_command(follow_cmd, cwd=Path(root) / "server",
                                     env=dict(os.environ, CI_BASE_SHA=base),
                                     stdout=subprocess.PIPE, text=True)
                if follow.returncode < 0:
                    if follow.stdout:
                        print(follow.stdout, end="", file=sys.stderr)
                    raise RuntimeError(
                        f"{target.name}: panic follow-up for {pkg} terminated by signal {-follow.returncode}"
                    )
                any_nonzero = any_nonzero or bool(follow.returncode)
                _parse_json_events(follow.stdout, target, root_prefix, state)
                if state["build_failed_pkgs"]:
                    for lines in state["output"].values():
                        print("".join(lines), end="", file=sys.stderr)
                    raise RuntimeError(f"{target.name}: build failure during panic follow-up for {pkg}")
                _check_complete_run(target, (pkg_arg,), mod_path, state, check_concrete_packages=True)
                remaining = [name for name in listed if name not in state["ran_top_tests"][pkg]]
                if state["ran_top_tests"][pkg] == before_ran:
                    break
            if remaining:
                for lines in state["output"].values():
                    print("".join(lines), end="", file=sys.stderr)
                raise RuntimeError(
                    f"{target.name}: {pkg} left {len(remaining)} test(s) unrun after panic follow-ups: "
                    f"{', '.join(remaining[:5])}"
                )

        if state["unattributed_pkg_crashes"]:
            for lines in state["output"].values():
                print("".join(lines), end="", file=sys.stderr)
            crashed = ", ".join(sorted(state["unattributed_pkg_crashes"]))
            raise RuntimeError(
                f"{target.name}: package(s) crashed with runtime panic/fatal error outside any test: {crashed}"
            )

        if not any_nonzero:
            _verify_ran_tests(target, packages, mod_path, state["ran_top_tests"], state["ran_tests"])
            return {}
    else:
        _check_complete_run(target, packages, mod_path, state, check_concrete_packages=False)
        if state["unattributed_pkg_crashes"]:
            for lines in state["output"].values():
                print("".join(lines), end="", file=sys.stderr)
            crashed = ", ".join(sorted(state["unattributed_pkg_crashes"]))
            raise RuntimeError(
                f"{target.name}: package(s) crashed with runtime panic/fatal error outside any test: {crashed}"
            )

    for key in state["panicked_tests"]:
        state["errors"][key][PANIC_SENTINEL] += 1

    if (
        state["build_failed_pkgs"]
        or not state["failed_tests"]
        or state["packages_failed"] != {pkg for pkg, _ in state["failed_tests"]}
    ):
        # A build error or an interrupted test run cannot prove a pre-existing failure.
        for lines in state["output"].values():
            print("".join(lines), end="", file=sys.stderr)
        raise RuntimeError(f"{target.name} did not report a complete set of named test failures")

    if not only:
        _verify_ran_tests(target, packages, mod_path, state["ran_top_tests"], state["ran_tests"])

    parents = {(pkg, name.rsplit("/", 1)[0]) for pkg, name in state["failed_tests"] if "/" in name}
    return {
        key: (state["errors"][key], "".join(state["output"][key]))
        for key in state["failed_tests"]
        if key not in parents or state["errors"][key]
    }


def over_limit(test, message):
    """Match whole count diagnostics. Named additions and baseline edits stay literal."""
    # guardDiagnostic in server/internal/archguard/archguard_test.go cuts at ". FIX " and ". WHY ".
    # Go 1.27 marks only the resulting "Violated: ..." line as OutputType == "error".
    if test == "TestAssistantRootOnlyShrinks":
        match = re.fullmatch(
            r"Violated: RULE assistant-root-((?:test-)?files|fields|(?:src|test)-lines) internal/assistant "
            r"has ([0-9]+) ((?:source|test) (?:files|lines)|Service fields), above its limit ([0-9]+): "
            r"baseline [0-9]+ \+ [0-9]+ allowances in the tree; ([0-9]+) at the merge base\n?", message)
        if match:
            rule, actual, unit, limit, base = match.groups()
            metric = rule, unit, base
    elif test in ("TestRootPackageSizeOnlyShrinks/hub", "TestRootPackageSizeOnlyShrinks/node"):
        pkg = test.split("/")[1]
        match = re.fullmatch(
            rf"Violated: RULE {pkg}-root internal/{pkg} ((?:src|test)_(?:files|lines)) "
            r"is ([0-9]+), above its limit ([0-9]+)\n?", message)
        if match:
            metric, actual, limit = match.groups()
    elif test == "TestAssistantHostWidthOnlyShrinks":
        match = re.fullmatch(
            r"Violated: RULE assistant-host-width internal/assistant/([\w/]+'s Host|platform\.\w+) "
            r"declares ([0-9]+) methods, above the ([0-9]+) it may \(baseline [0-9]+; "
            r"([0-9]+) at the merge base\)\n?", message)
        if match:
            subject, actual, limit, base = match.groups()
            metric = subject, base
    elif test == "TestPromptSizeRatchet":
        match = re.fullmatch(
            r"(\S+) grew from ([0-9]+) to ([0-9]+) bytes; .*\n?", message)
        if match:
            piece, limit, actual = match.groups()
            metric = ("prompt_size", piece)
    else:
        return None
    if match and int(actual) > int(limit):
        return metric, int(actual), int(limit)


def inherited(test, before, head):
    # A test ending in a panic on HEAD is never inherited from the base.
    if PANIC_SENTINEL in head:
        return False
    added = head - before
    if not added:
        return True
    available = defaultdict(list)
    for message in (before - head).elements():
        old = over_limit(test, message)
        if old:
            metric, actual, limit = old
            available[metric].append((limit, actual))
    # Match largest counts first, spending the smallest compatible limit only once.
    needed = [over_limit(test, message) for message in added.elements()]
    if None in needed:
        return False
    for metric, actual, limit in sorted(needed, reverse=True):
        match = min((pair for pair in available[metric] if pair[0] >= limit and pair[1] >= actual), default=None)
        if match is None:
            return False
        available[metric].remove(match)
    return True


def _run_target_failures(root, base, target, only=(), parallel=0):
    if target == ARCHGUARD_TARGET and parallel == 0:
        # Preserve the two/three-positional-argument call signature for callers and unit tests patching failures().
        return failures(root, base, only) if only else failures(root, base)
    return failures(root, base, only, target=target, parallel=parallel)


def check(root, base, *, suite="archguard", targets=None, parallel=0):
    selected = tuple(targets) if targets is not None else SUITES[suite]
    head_by_target = []
    for target in selected:
        started = time.monotonic()
        head = _run_target_failures(root, base, target, parallel=parallel)
        elapsed = time.monotonic() - started
        if head:
            head_by_target.append((target, head))
            if suite != "archguard" or len(selected) > 1:
                print(f"[{suite}] {target.name}: {len(head)} failing test(s) on HEAD ({elapsed:.1f}s); comparing with base")
        elif suite != "archguard" or len(selected) > 1:
            print(f"[{suite}] {target.name}: passed on HEAD ({elapsed:.1f}s)")

    if not head_by_target:
        if suite == "archguard" and targets is None:
            print("archguard passed on HEAD")
        else:
            print(f"{suite} passed on HEAD")
        return 0

    base_targets = [
        (target, {k: v for k, v in head.items() if PANIC_SENTINEL not in v[0]})
        for target, head in head_by_target
    ]
    before_by_target = {target.name: {} for target, _ in head_by_target}
    if any(only for _, only in base_targets):
        with tempfile.TemporaryDirectory(prefix=f"{suite}-") as temp:
            tree = Path(temp) / "base"
            git = ["git", "-C", str(root), "-c", "core.hooksPath=" + os.devnull, "worktree"]
            subprocess.run([*git, "add", "--quiet", "--detach", str(tree), base], check=True)
            try:
                for target, only in base_targets:
                    if only:
                        before_by_target[target.name] = _run_target_failures(tree, base, target, only, parallel=parallel)
            finally:
                subprocess.run([*git, "remove", "--force", str(tree)], check=True)

    new = False
    for target, head in head_by_target:
        before = before_by_target[target.name]
        for key, (errors, log) in sorted(head.items()):
            name = " ".join(key)
            if key in before and inherited(key[1], before[key][0], errors):
                print(f"::warning::{name} already fails on the base")
            else:
                print(f"::error::{name} adds a failure on HEAD")
                new = True
            print(log, end="")
    return int(new)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True)
    parser.add_argument("--suite", choices=tuple(SUITES), default="archguard")
    parser.add_argument("--parallel", type=int, default=0,
                        help="optional go test -p value (0 leaves Go's default)")
    args = parser.parse_args()
    try:
        sys.exit(check(Path.cwd(), args.base, suite=args.suite, parallel=args.parallel))
    except (OSError, RuntimeError, subprocess.CalledProcessError, ValueError) as error:
        sys.exit(f"::error::Cannot compare {args.suite} results: {error}")
