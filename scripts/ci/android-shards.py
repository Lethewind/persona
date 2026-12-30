#!/usr/bin/env python3
"""Map literal Gradle project includes to seventeen balanced CI lanes with disjoint, exhaustive lint and unit tests."""
import argparse
from pathlib import Path
import re
import sys

# Each lane is one Gradle invocation, so the upstream tasks its parts share run once per lane. The parts are
# balanced by measured task time across seventeen concurrent lanes to keep the warm critical path <=5 minutes:
# five disjoint Android lint lanes, debug APK plus module guard and parallel Python checkers, seven disjoint
# unit-test lanes isolating the heaviest Robolectric modules, split empty-module-list test and lint lanes, and
# two parallel disposable real-hub client lanes (core-only and full).
PARTS = {
    "lint-core-module": ("lint-core", "lint-module"),
    "lint-feature-heavy": ("lint-feature-heavy",),
    "lint-feature-other": ("lint-feature-other",),
    "lint-app": ("lint-app",),
    "lint-platform-spacepro": ("lint-platform-other",),
    "build-checks": ("build",),
    "test-feature-chat": ("feature-chat",),
    "test-feature-settings": ("feature-settings",),
    "test-feature-assistant-agents": ("feature-assistant-agents",),
    "test-feature-other": ("feature-other",),
    "test-core-module": ("core", "module"),
    "test-app": ("app",),
    "test-platform-spacepro": ("platform-other",),
    "core-alone-test": (),
    "core-alone-lint": (),
    "hub-edition-core-only": (),
    "hub-edition-full": (),
}
LANES = ("full", *PARTS)
HEAVY_LINT_FEATURES = (":feature:chat", ":feature:settings")
DEDICATED_TEST_FEATURES = {
    "feature-chat": (":feature:chat",),
    "feature-settings": (":feature:settings",),
    "feature-assistant-agents": (":feature:agents", ":feature:assistant"),
}
ANDROID_LINT_PLUGIN = re.compile(
    r'id\(\s*"(?:persona\.android\.(?:application|library)|com\.android\.(?:application|library|lint))"\s*\)'
)
JVM_ONLY_PLUGIN = re.compile(r'id\(\s*"persona\.jvm\.library"\s*\)')
TOKEN = re.compile(r'"(?:\\.|[^"\\])*"|[A-Za-z_][A-Za-z_0-9]*|\S')
GUARD = ":app:moduleGuard"
PROJECT = re.compile(r":[A-Za-z0-9_-]+(?::[A-Za-z0-9_-]+)*\Z")


def tokens(source):
    """Skip Kotlin comments without mistaking comment markers inside strings."""
    index = 0
    while index < len(source):
        if source[index].isspace():
            index += 1
        elif source.startswith("//", index):
            end = source.find("\n", index)
            index = len(source) if end < 0 else end + 1
        elif source.startswith("/*", index):
            depth = 1
            index += 2
            while depth and index < len(source):
                if source.startswith("/*", index):
                    depth += 1
                    index += 2
                elif source.startswith("*/", index):
                    depth -= 1
                    index += 2
                else:
                    index += 1
            if depth:
                raise ValueError("Unterminated Kotlin comment")
        elif source.startswith('"""', index):
            end = source.find('"""', index + 3)
            if end < 0:
                raise ValueError("Unterminated Kotlin raw string")
            yield source[index:end + 3]
            index = end + 3
        else:
            match = TOKEN.match(source, index)
            yield match.group()
            index = match.end()


def modules(source):
    """Accept literal include lists; fail closed on computed project declarations.

    This is not a Kotlin evaluator. Expressions, interpolation and malformed include
    lists must be supported explicitly before sharded CI can claim full coverage.
    includeBuild is intentionally separate, as in the original root `test` selector.
    """
    parts = list(tokens(source))
    projects = []
    for index, token in enumerate(parts):
        if token != "include":
            continue
        cursor = index + 1
        if cursor >= len(parts) or parts[cursor] != "(":
            raise ValueError("Expected a literal include(...) project declaration")
        cursor += 1
        count = 0
        while cursor < len(parts) and parts[cursor] != ")":
            literal = parts[cursor]
            if not (literal.startswith('"') and literal.endswith('"')):
                raise ValueError("Computed include declarations are not supported")
            project = literal[1:-1]
            if not PROJECT.fullmatch(project):
                raise ValueError("Invalid or computed project path in include declaration")
            projects.append(project)
            count += 1
            cursor += 1
            if cursor < len(parts) and parts[cursor] == ",":
                cursor += 1
            elif cursor >= len(parts) or parts[cursor] != ")":
                raise ValueError("Expected comma or closing parenthesis in include declaration")
        if cursor >= len(parts) or not count:
            raise ValueError("Empty or unterminated include declaration")
    if not projects:
        raise ValueError("No included Android projects found")
    return sorted(set(projects))


def lintable_modules(projects, android_root=None):
    """Return every included project that defines an Android lint task; fail closed on unknown build scripts."""
    if android_root is None:
        return list(projects)
    android_root = Path(android_root)
    result = []
    for project in projects:
        build_file = android_root.joinpath(*project.lstrip(":").split(":")) / "build.gradle.kts"
        if not build_file.is_file():
            raise ValueError(f"Missing build.gradle.kts for included project {project}")
        text = build_file.read_text()
        if ANDROID_LINT_PLUGIN.search(text):
            result.append(project)
        elif JVM_ONLY_PLUGIN.search(text):
            continue
        else:
            raise ValueError(f"Cannot determine whether {project} defines an Android lint task")
    return result


def test_part(project):
    if project.startswith(":core:"):
        return "core"
    if project.startswith(":feature:"):
        return "feature"
    if project.startswith(":module:"):
        return "module"
    # App, platform and every new top-level module belong to this fallback part.
    return "platform-app"


def part_tasks(projects, part, *, lint_projects=None):
    if part.startswith("lint-"):
        targets = projects if lint_projects is None else lint_projects
        if part == "lint-feature-heavy":
            return [project + ":lint" for project in targets if project in HEAVY_LINT_FEATURES]
        if part == "lint-feature-other":
            return [
                project + ":lint"
                for project in targets
                if test_part(project) == "feature" and project not in HEAVY_LINT_FEATURES
            ]
        if part == "lint-app":
            return [":app:lint"] if ":app" in targets else []
        if part == "lint-platform-other":
            return [
                project + ":lint"
                for project in targets
                if test_part(project) == "platform-app" and project != ":app"
            ]
        bucket = part[len("lint-"):]
        return [project + ":lint" for project in targets if test_part(project) == bucket]
    if part == "build":
        # The debug APK proves the app still assembles; the module guard keeps core projects off :module:*
        # (docs/android/android.md "Modules").
        return [":app:assembleDebug", GUARD]
    if part in DEDICATED_TEST_FEATURES:
        wanted = set(DEDICATED_TEST_FEATURES[part])
        return [project + ":test" for project in projects if project in wanted]
    if part == "feature-other":
        dedicated = {project for group in DEDICATED_TEST_FEATURES.values() for project in group}
        return [
            project + ":test"
            for project in projects
            if test_part(project) == "feature" and project not in dedicated
        ]
    if part == "app":
        return [":app:test"] if ":app" in projects else []
    if part == "platform-other":
        return [
            project + ":test"
            for project in projects
            if test_part(project) == "platform-app" and project != ":app"
        ]
    # The per-project test lifecycle task includes all variants (not only Debug),
    # and works for JVM modules too. No test filters or exclusions are introduced.
    return [project + ":test" for project in projects if test_part(project) == part]


def tasks(source, lane, android_root=None):
    if lane not in LANES:
        raise ValueError("Unknown Android CI lane: " + lane)
    projects = modules(source)
    if lane == "full":
        return ["lint", "test", ":app:assembleDebug", GUARD]
    needs_lint = any(part.startswith("lint-") for part in PARTS[lane])
    lint_projects = lintable_modules(projects, android_root) if needs_lint else None
    return [
        task
        for part in PARTS[lane]
        for task in part_tasks(projects, part, lint_projects=lint_projects)
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--settings", type=Path, default=Path(__file__).resolve().parents[2] / "android/settings.gradle.kts")
    parser.add_argument("--lane", choices=LANES, required=True)
    args = parser.parse_args()
    try:
        selected = tasks(args.settings.read_text(), args.lane, android_root=args.settings.parent)
    except (OSError, ValueError) as error:
        parser.exit(1, "Android CI shards: FAILED (" + str(error) + ")\n")
    for task in selected:
        print(task)


if __name__ == "__main__":
    main()
