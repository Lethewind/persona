#!/usr/bin/env python3
"""Run a `go test` command with the partitioned packages split (scripts/test/test-server.sh on the hub machine,
scripts/test/check-fast.sh's Go checks).

    python3 go_test_partitioned.py go test -count=1 -p 1 [flags] [packages]

internal/node's and internal/assistant's serial runs outgrew Go's ten-minute -timeout (#5328, #5594, #7644). When the
packages are the whole module (`./...`), name one of go_partitions.PACKAGES, or include a `./<dir>/...` that covers one
the runner splits (#12765: check-fast's `./internal/assistant/...`), and no -run narrows the tests, the other packages
run in one `go test` as before and each partitioned package's tests in the partitions go_partitions.py makes for CI's
shards and the release build, all at once. A `./<dir>/...` is expanded with `go list`; a package found there that
splits itself (go_partitions.SPLITS_ITSELF, internal/node) stays with the other packages, where its own TestMain splits
it. Every command keeps the caller's flags (a deploy's -skip, -v, -timeout). Anything else runs exactly as given: this
process becomes that command.

Only this process writes the output: the other packages' lines as they come, each partition's whole when it ends, so
lines never mix and `FAIL <package>` / `--- FAIL` read as in a serial run. The exit status is non-zero when any fails.

A test that hangs ends its partition's process with a panic (internal/assistant's testkit.LimitEachTest, or Go's own
-timeout), and every test queued after it in that process never runs and leaves no line (#26111: 900 to 3,400 of
internal/assistant's 12,000 tests a round on the test machine, 12-06 to 12-08). So a partition whose output has a
timeout panic runs again, in a fresh process, with only its tests that left no result, less those the panic named,
which stay the failures (the exit status stays non-zero); up to FOLLOW_UPS rounds while some are left. Without -v or
-json a passing test prints nothing, so there every test of the partition that did not fail runs again.
"""
import json
import os
import posixpath
import re
import subprocess
import sys
import tempfile
import threading

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))  # go_partitions sits beside it; -I leaves it off the path
import go_partitions  # noqa: E402

WHOLE_MODULE = "./..."


def is_package(token):
    """A package argument as this repository writes them, used for concise command descriptions."""
    return token.startswith(("./", "../")) or token == "." or token.startswith("github.com/")


# cmd/go/internal/test/testflag.go registers these test flags and their test. aliases. Build flags come from
# cmd/go/internal/work.AddBuildFlags. Only their arity is needed here: bool flags never consume the next argv token,
# while every other known flag does unless its value follows '='. Unknown flags run the original command unchanged.
TEST_VALUE_FLAGS = {
    "bench", "benchtime", "blockprofile", "blockprofilerate", "count", "coverprofile", "cpu", "cpuprofile",
    "fuzz", "fuzzminimizetime", "fuzztime", "list", "memprofile", "memprofilerate", "mutexprofile",
    "mutexprofilefraction", "outputdir", "parallel", "run", "shuffle", "skip", "timeout", "trace",
}
TEST_BOOL_FLAGS = {"artifacts", "benchmem", "failfast", "fullpath", "short", "v"}
VALUE_FLAGS = TEST_VALUE_FLAGS | {
    "asmflags", "buildmode", "compiler", "covermode", "coverpkg", "exec", "gccgoflags", "gcflags",
    "installsuffix", "ldflags", "mod", "modfile", "o", "overlay", "p", "pgo", "pkgdir", "tags", "toolexec", "vet",
    "debug-actiongraph", "debug-runtime-trace", "debug-trace",
}
BOOL_FLAGS = TEST_BOOL_FLAGS | {
    "a", "asan", "buildvcs", "c", "cover", "json", "linkshared", "modcacherw", "msan", "n", "race", "trimpath",
    "work", "x",
}
VALUE_FLAGS |= {"test." + name for name in TEST_VALUE_FLAGS}
BOOL_FLAGS |= {"test." + name for name in TEST_BOOL_FLAGS}
COVERPROFILE_FLAGS = {"coverprofile", "test.coverprofile"}
RUN_FLAGS = {"run", "test.run"}
# Build-affecting flags safe to forward to `go test -list .*` so discovery compiles with the exact same build action
# ID and build constraints as the fanned-out partitions (warm GOCACHE, accurate tag-gated test lists).
BUILD_VALUE_FLAGS = {
    "asmflags", "buildmode", "compiler", "covermode", "coverpkg", "gccgoflags", "gcflags",
    "installsuffix", "ldflags", "mod", "modfile", "overlay", "pgo", "pkgdir", "tags", "toolexec",
}
BUILD_BOOL_FLAGS = {"asan", "buildvcs", "cover", "linkshared", "modcacherw", "msan", "race", "trimpath"}


class ParsedTestArgs:
    def __init__(self):
        self.flags = []
        self.packages = []
        self.trailing = []
        self.passthrough = False
        self.coverprofile = ""
        self.run = ""
        self.valid = True


def split_goflags(value):
    """cmd/internal/quoted.Split: quotes are special only at the start of a field and have no escape syntax."""
    fields = []
    i = 0
    while i < len(value):
        while i < len(value) and value[i] in " \t\n\r":
            i += 1
        if i == len(value):
            break
        if value[i] in "'\"":
            quote = value[i]
            i += 1
            end = value.find(quote, i)
            if end < 0:
                raise ValueError("unterminated %s string" % quote)
            fields.append(value[i:end])
            i = end + 1
        else:
            end = i
            while end < len(value) and value[end] not in " \t\n\r":
                end += 1
            fields.append(value[i:end])
            i = end
    return fields


def flag_token(token):
    """cmd/go/internal/cmdflag.ParseOne's syntax: (name, value, has_value), or None for a non-flag."""
    arg = token[1:] if token.startswith("--") else token
    if len(arg) < 2 or arg[0] != "-" or arg[1] in "-=":
        return None
    name, equals, value = arg[1:].partition("=")
    return name, value, bool(equals)


def apply_flag(parsed, name, value):
    if name in COVERPROFILE_FLAGS:
        parsed.coverprofile = value
    if name in RUN_FLAGS:
        parsed.run = value


def parse_test_args(args, goflags=""):
    """Parse like go test, retaining normalized command pieces and the effective profile/run values.

    The terminator and -args retain their following test-binary arguments. Unknown or malformed flags are marked
    invalid so the caller can conservatively run argv unchanged instead of guessing which token is a flag value.
    """
    parsed = ParsedTestArgs()
    try:
        for token in split_goflags(goflags):
            flag = flag_token(token)
            if flag is None:
                raise ValueError("non-flag %r in GOFLAGS" % token)
            name, value, has_value = flag
            if name not in VALUE_FLAGS | BOOL_FLAGS or name in VALUE_FLAGS and not has_value:
                raise ValueError("unknown flag or missing GOFLAGS value: %s" % token)
            apply_flag(parsed, name, value if has_value else "true")
    except ValueError:
        parsed.valid = False
        return parsed

    i = 0
    while i < len(args):
        token = args[i]
        if token == "--":
            parsed.trailing = list(args[i:])
            break
        if token in ("-args", "--args"):
            # cmd/go removes this marker, so the test binary parses later -test.* flags. Replicating those flags in
            # partitions would repeat selections and make every partition write the same profile.
            parsed.passthrough = True
            parsed.trailing = list(args[i:])
            break
        flag = flag_token(token)
        if flag is None:
            parsed.packages.append(token)
            i += 1
            continue
        name, value, has_value = flag
        if name not in VALUE_FLAGS | BOOL_FLAGS:
            parsed.valid = False
            return parsed
        parsed.flags.append(token)
        if name in VALUE_FLAGS and not has_value:
            if i + 1 == len(args):
                parsed.valid = False
                return parsed
            i += 1
            value = args[i]
            parsed.flags.append(value)
        elif not has_value:
            value = "true"
        apply_flag(parsed, name, value)
        i += 1
    return parsed


def build_flags(flags):
    """Build-affecting flags from parsed.flags to forward to go test -list so GOCACHE and build tags match."""
    result = []
    i = 0
    while i < len(flags):
        token = flags[i]
        flag = flag_token(token)
        if flag is None:
            i += 1
            continue
        name, _, has_value = flag
        if name in VALUE_FLAGS and not has_value:
            if name in BUILD_VALUE_FLAGS and i + 1 < len(flags):
                result.extend((token, flags[i + 1]))
            i += 2
            continue
        if name in BUILD_VALUE_FLAGS or name in BUILD_BOOL_FLAGS:
            result.append(token)
        i += 1
    return result


def split(args):
    """The go test flags with their values (in order) and package arguments, parsed with Go's flag semantics."""
    parsed = parse_test_args(args)
    return parsed.flags + parsed.trailing, parsed.packages


def has_coverage_profile(args, goflags=""):
    """Conservatively reject commands whose coverage or test-binary flags make partitioning unsafe."""
    parsed = parse_test_args(args, goflags)
    return not parsed.valid or parsed.passthrough or bool(parsed.coverprofile)


def subtree(token):
    """The directory a `./<dir>/...` package argument names, normalized ("internal" for ./internal/...), or None for
    any other argument. ./... itself is the whole module, planned on its own."""
    if token == WHOLE_MODULE or not token.startswith("./") or not token.endswith("/..."):
        return None
    directory = posixpath.normpath(token[:-len("/...")])
    return None if "..." in directory or directory.startswith("../") or directory == ".." else directory


def covers(token):
    """Whether a `./<dir>/...` argument covers a partitioned package that does not split itself."""
    directory = subtree(token)
    if directory is None:
        return False
    for name in go_partitions.PACKAGES:
        package = posixpath.normpath(name)
        if name not in go_partitions.SPLITS_ITSELF and (directory == "." or package == directory or
                                                         package.startswith(directory + "/")):
            return True
    return False


def plan(argv, list_packages, list_patterns, goflags=""):
    """The commands to run for argv: [argv] unchanged, or the other packages' command and one per partition.
    list_packages(patterns) is what `go list <patterns>` prints (the module's packages for ./...), list_patterns(package)
    a partitioned package's -run patterns. goflags is injected by main so pure planner tests never depend on the
    process environment."""
    if argv[:2] != ["go", "test"]:
        return [argv]
    parsed = parse_test_args(argv[2:], goflags)
    if parsed.passthrough:
        return [argv]
    packages = parsed.packages
    whole = WHOLE_MODULE in packages
    subtrees = [p for p in packages if covers(p)]
    if (not parsed.valid or parsed.coverprofile or parsed.run or
            not (whole or subtrees or any(map(go_partitions.is_partitioned, packages)))):
        return [argv]
    named = [p for p in packages if p != WHOLE_MODULE and p not in subtrees]
    listed, own = [], []  # own: the packages a subtree has that split themselves, left to their TestMain
    if whole:
        listed = list_packages([WHOLE_MODULE])  # the subtrees are in it
    elif subtrees:
        for package in list_packages(subtrees):
            (own if go_partitions.partitioned(package) in go_partitions.SPLITS_ITSELF else listed).append(package)
    rest, parts = go_partitions.split(listed + named)
    if not parts:  # go list found no partitioned package under the subtrees: nothing to split
        return [argv]
    rest += [package for package in own if go_partitions.partitioned(package) not in parts]
    commands = [["go", "test", *parsed.flags, *rest, *parsed.trailing]] if rest else []
    return commands + [["go", "test", *parsed.flags, "-run", pattern, package, *parsed.trailing]
                       for package in parts for pattern in list_patterns(package)]


def describe(command):
    """A short line for a command: a partition's -run list is thousands of names."""
    if "-run" in command and command[-1] in go_partitions.PACKAGES:
        pattern = command[command.index("-run") + 1]
        return "%s partition (%d tests)" % (command[-1], pattern.count("|") + 1)
    return "%d package(s)" % sum(map(is_package, command))


FOLLOW_UPS = 3
PANIC_MARKER = "panic: "
TIMEOUT_PANIC = "panic: test timed out"
_HUNG = re.compile(r"panic: test timed out: ((?:Test|Example|Fuzz)\w*)")  # testkit.LimitEachTest
_GOROUTINE_PANIC = re.compile(r"panic: (?:Fail|Log|Skip)(?:f|Now)? in goroutine after ((?:Test|Example|Fuzz)\w*)")
_RUNNING = re.compile(r"^\s+((?:Test|Example|Fuzz)\w*) \(")  # under Go's "running tests:" after a -timeout panic
_RUN_START = re.compile(r"^=== RUN\s+((?:Test|Example|Fuzz)\w*)\s*$")
_RESULT = re.compile(r"^--- (?:PASS|FAIL|SKIP): ((?:Test|Example|Fuzz)\w*) \(")  # a top-level test's end, -v or a fail


def partition_tests(command):
    """An exact-list -run command's test names, or None for any other command."""
    if "-run" not in command:
        return None
    i = command.index("-run")
    if i + 2 >= len(command) or not command[i + 2] or command[i + 2].startswith("-"):  # plan writes -run <pattern> <package>
        return None
    pattern = command[i + 1]
    if not (pattern.startswith("^(") and pattern.endswith(")$")):
        return None
    return pattern[2:-2].split("|")


def _extract_panic_state(output):
    """Parse done, started, culprits, and per-package panic indicators from go test text or -json output."""
    done, started, culprits, running = set(), set(), set(), False
    saw_panic = PANIC_MARKER in output
    culprits.update(_HUNG.findall(output))
    culprits.update(_GOROUTINE_PANIC.findall(output))
    for line in output.splitlines():
        if line.startswith("{"):  # -json
            try:
                event = json.loads(line)
            except ValueError:
                continue
            test = event.get("Test", "")
            action = event.get("Action", "")
            if test and "/" not in test:
                if action == "run":
                    started.add(test)
                elif action in ("pass", "fail", "skip"):
                    done.add(test)
            text = event.get("Output", "")
            if PANIC_MARKER in text:
                saw_panic = True
            culprits.update(_HUNG.findall(text))
            culprits.update(_GOROUTINE_PANIC.findall(text))
            if "running tests:" in text:
                running = True
            elif running and _RUNNING.match(text):
                culprits.add(_RUNNING.match(text).group(1))
            continue
        start_match = _RUN_START.match(line)
        if start_match:
            started.add(start_match.group(1))
        match = _RESULT.match(line)
        if match:
            done.add(match.group(1))
        if "running tests:" in line:
            running = True
        elif running and _RUNNING.match(line):
            culprits.add(_RUNNING.match(line).group(1))
    culprits.update(started - done)
    return saw_panic, done, culprits


def unfinished(command, output):
    """After any panic in an exact-list command's output (timeout, late goroutine t.Error/Log, or runtime panic),
    return its tests that left no result, less the culprits; None when the command has no exact -run list or no
    panic occurred."""
    names = partition_tests(command)
    if names is None:
        return None
    saw_panic, done, culprits = _extract_panic_state(output)
    if not saw_panic and not culprits:
        return None
    return [name for name in names if name not in done and name not in culprits]


def _panicked_unpartitioned_packages(command, output):
    """For a multi-package go test -json command without -run, return {pkg: (done, culprits)} for each package whose
    binary panicked (excluding compile failures)."""
    if command[:2] != ["go", "test"] or "-run" in command:
        return {}
    per_pkg = {}
    for line in output.splitlines():
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except ValueError:
            continue
        pkg = event.get("Package", "")
        if not pkg:
            continue
        state = per_pkg.setdefault(pkg, {
            "started": set(), "done": set(), "culprits": set(),
            "saw_panic": False, "running": False, "failed": False, "build_failed": False,
        })
        test = event.get("Test", "")
        action = event.get("Action", "")
        if test and "/" not in test:
            if action == "run":
                state["started"].add(test)
            elif action in ("pass", "fail", "skip"):
                state["done"].add(test)
        elif action == "fail" and not test:
            state["failed"] = True
            if event.get("FailedBuild"):
                state["build_failed"] = True
        text = event.get("Output", "")
        if PANIC_MARKER in text:
            state["saw_panic"] = True
        state["culprits"].update(_HUNG.findall(text))
        state["culprits"].update(_GOROUTINE_PANIC.findall(text))
        if "running tests:" in text:
            state["running"] = True
        elif state["running"] and _RUNNING.match(text):
            state["culprits"].add(_RUNNING.match(text).group(1))
    panicked = {}
    for pkg, state in per_pkg.items():
        if not state["failed"] or state["build_failed"]:
            continue
        unfinished_started = state["started"] - state["done"]
        if not state["saw_panic"] and not unfinished_started:
            continue
        culprits = state["culprits"] | unfinished_started
        panicked[pkg] = (state["done"], culprits)
    return panicked


def with_tests(command, names):
    """The partition command with -run narrowed to names."""
    i = command.index("-run")
    return command[:i + 1] + ["^(%s)$" % "|".join(names)] + command[i + 2:]


def _follow_up_commands_for_package(command, package, remaining):
    """Build exact-list -run follow-up command(s) for a panicked unpartitioned package."""
    parsed = parse_test_args(command[2:], os.environ.get("GOFLAGS", ""))
    if not parsed.valid or parsed.passthrough:
        return []
    count = 1
    while True:
        try:
            pats = go_partitions.patterns(remaining, count, package)
            break
        except ValueError as err:
            if "too long" not in str(err) or count >= len(remaining):
                raise
            count += 1
    return [["go", "test", *parsed.flags, "-run", pat, package, *parsed.trailing] for pat in pats]


def _default_list_pkg_tests(command, package):
    parsed = parse_test_args(command[2:], os.environ.get("GOFLAGS", ""))
    dflags = build_flags(parsed.flags) if parsed.valid else []
    return go_partitions.list_names(os.getcwd(), package, flags=dflags)


def run(commands, run_once=None, list_pkg_tests=None):
    """Run the commands (run_once), then, up to FOLLOW_UPS rounds, each partition or package a panic cut short again
    with its tests that never ran. The worst exit status."""
    run_once = run_once or run_commands
    list_pkg_tests = list_pkg_tests or _default_list_pkg_tests
    status, outputs = run_once(commands)
    for _ in range(FOLLOW_UPS):
        again = []
        for command, output in zip(commands, outputs):
            left = unfinished(command, output)
            if left:
                again.append(with_tests(command, left))
                continue
            for pkg, (done, culprits) in sorted(_panicked_unpartitioned_packages(command, output).items()):
                try:
                    listed = list_pkg_tests(command, pkg)
                except (subprocess.CalledProcessError, subprocess.TimeoutExpired, ValueError):
                    continue
                remaining = [name for name in listed if name not in done and name not in culprits]
                if remaining:
                    again.extend(_follow_up_commands_for_package(command, pkg, remaining))
        if not again:
            break
        sys.stdout.write("go_test_partitioned: a panic ended %d package run(s) early; running their %d test(s) "
                         "that never ran in fresh processes\n" % (len(again), sum(len(partition_tests(c)) for c in again)))
        sys.stdout.flush()
        more, outputs = run_once(again)
        status = max([status, more], key=lambda value: value != 0)
        commands = again
    return status


def run_commands(commands):
    """Run the commands at once; the first streams, the others print whole when they end. The worst exit status, and
    each command's output (to find the tests a timeout panic kept from running)."""
    lock = threading.Lock()

    def emit(text):
        with lock:
            sys.stdout.write(text)
            sys.stdout.flush()

    for command in commands:
        emit("== go test: %s\n" % describe(command))
    first = subprocess.Popen(commands[0], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    rest = []
    for command in commands[1:]:
        out = tempfile.TemporaryFile(mode="w+", errors="replace")
        rest.append((command, subprocess.Popen(command, stdout=out, stderr=subprocess.STDOUT, text=True), out))

    texts = {}

    def finish(command, process, out):
        status = process.wait()
        out.seek(0)
        text = out.read()
        texts[id(command)] = text
        emit("== go test: %s, exit %d\n%s" % (describe(command), status, text))
        out.close()

    threads = [threading.Thread(target=finish, args=item) for item in rest]
    for thread in threads:
        thread.start()
    streamed = []
    try:
        with first.stdout:
            for line in first.stdout:
                streamed.append(line)
                emit(line)
        statuses = [first.wait()]
        for thread in threads:
            thread.join()
    except KeyboardInterrupt:
        for process in [first] + [process for _, process, _ in rest]:
            process.terminate()
        raise
    statuses += [process.returncode for _, process, _ in rest]
    outputs = ["".join(streamed)] + [texts.get(id(command), "") for command, _, _ in rest]
    return max(statuses, key=lambda status: status != 0), outputs


def go_list(patterns):
    return subprocess.check_output(["go", "list", *patterns], text=True, timeout=600).split()


def main(argv):
    if not argv:
        print("usage: go_test_partitioned.py go test [flags] [packages]", file=sys.stderr)
        return 2
    try:
        goflags = os.environ.get("GOFLAGS", "")
        parsed = parse_test_args(argv[2:], goflags) if argv[:2] == ["go", "test"] else ParsedTestArgs()
        discovery_flags = build_flags(parsed.flags) if parsed.valid else []
        # An explicit empty command-line profile can cancel GOFLAGS. Discovery must not recreate the canceled file:
        # go_partitions.list_patterns runs its own go test without the caller's command-line profile flag.
        discovery_env = None
        if parse_test_args([], goflags).coverprofile:
            discovery_env = os.environ.copy()
            discovery_env["GOFLAGS"] = (goflags + " -coverprofile=").strip()
        commands = plan(argv, go_list,
                        lambda package: go_partitions.list_patterns(os.getcwd(), package, env=discovery_env,
                                                                    flags=discovery_flags),
                        goflags=goflags)
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired, ValueError) as err:
        # A package does not build or list (its error is above): run the command as given, which reports it.
        print("go_test_partitioned: could not split %s (%s); running it whole" % (", ".join(go_partitions.PACKAGES),
                                                                                  err), flush=True)
        commands = [argv]
    if len(commands) == 1:
        # Become the command, as if it had been run without this runner: callers see its process, its signals and its
        # exit status (check-fast's timeout and heavy slot wrap go itself).
        sys.stdout.flush()
        os.execvp(commands[0][0], commands[0])
    return run(commands)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
