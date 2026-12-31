#!/usr/bin/env python3
"""Run server 'Builds without each module' with bounded parallelism and optional sharding.

Compiles the module-free server and executes ./internal/modules/all/... for every
server/internal/modules/<id>/module.json with tag persona_without_<id> (hyphens
mapped to underscores), then runs the untagged ./internal/archguard suite once.

When CI_SERVER_MODULE_SHARD (or --shard) is set to `<index>/<total>` (1-based),
only that shard's disjoint slice of modules runs, and shard `1/<total>` (or
`--archguard=only`) runs the untagged `./internal/archguard` suite so hosted CI
can fan the 10 module builds across parallel runners while preserving 100% coverage.
"""
from __future__ import annotations

import argparse
import concurrent.futures
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time


DEFAULT_JOBS = 2
DEFAULT_GO_PROCS = 4
DEFAULT_SINGLE_MODULE_GO_PROCS = 12
DEFAULT_SINGLE_MODULE_OVERLAP_GO_PROCS = 6
DEFAULT_PHASE_GO_PROCS = 16
MIN_SHM_FREE_BYTES = 1 * 1024 * 1024 * 1024
PHASE_BOTH = "both"
PHASE_BUILD = "build"
PHASE_TEST = "test"
VALID_PHASES = (PHASE_BOTH, PHASE_BUILD, PHASE_TEST)


def _shm_test_tmpdir() -> str | None:
    """Return a newly created directory under /dev/shm when tmpfs has >= 1 GiB free, else None.

    The recording property tests in ./internal/modules/all write thousands of small JSON/markdown files inside
    t.TempDir(); under concurrent CI host disk pressure (io_psi) that stalls on ext4/overlayfs, whereas tmpfs cuts
    test execution from ~60-190s down to ~20-45s while keeping 100% of assertions intact.
    """
    shm = Path("/dev/shm")
    if not shm.is_dir() or not os.access(shm, os.W_OK | os.X_OK):
        return None
    try:
        free_bytes = shutil.disk_usage(shm).free
    except OSError:
        return None
    if free_bytes < MIN_SHM_FREE_BYTES:
        return None
    try:
        # Keep the TMPDIR prefix ultra-short so Go's t.TempDir() unix domain sockets stay well under Linux's 108-byte sun_path limit.
        return tempfile.mkdtemp(prefix="pm", dir=str(shm))
    except OSError:
        return None


def parse_positive_int(raw, name, default):
    value = default if raw is None or not str(raw).strip() else raw
    text = str(value).strip()
    if not text.isdigit() or int(text) < 1:
        raise ValueError(f"{name} must be a positive integer; got {raw!r}")
    return int(text)


def parse_shard(raw: str | None) -> tuple[int, int] | None:
    if raw is None or not str(raw).strip():
        return None
    text = str(raw).strip()
    parts = text.split("/")
    if len(parts) != 2 or not parts[0].isdigit() or not parts[1].isdigit():
        raise ValueError(f"CI_SERVER_MODULE_SHARD must be <index>/<total> (1-based); got {raw!r}")
    index, total = int(parts[0]), int(parts[1])
    if total < 1 or index < 1 or index > total:
        raise ValueError(f"CI_SERVER_MODULE_SHARD out of range: {raw!r}")
    return index, total


def select_shard(modules: list[str], shard: tuple[int, int] | None) -> list[str]:
    if shard is None:
        return list(modules)
    index, total = shard
    return [m for pos, m in enumerate(modules) if pos % total == index - 1]


def discover_modules(server_dir: Path) -> list[str]:
    modules_dir = server_dir / "internal" / "modules"
    if not modules_dir.is_dir():
        return []
    return sorted(path.parent.name for path in modules_dir.glob("*/module.json"))


def tag_for_module(module_id: str) -> str:
    return "persona_without_" + module_id.replace("-", "_")


def run_module_check(
    server_dir: Path,
    module_id: str,
    go_procs: int,
    *,
    overlap_build_and_test: bool = False,
    phase: str = PHASE_BOTH,
) -> tuple[str, int, float, str]:
    if phase not in VALID_PHASES:
        raise ValueError(f"phase must be one of {', '.join(VALID_PHASES)}; got {phase!r}")
    tag = tag_for_module(module_id)
    started = time.monotonic()
    phase_note = "" if phase == PHASE_BOTH else f", phase={phase}"
    chunks: list[str] = [f"=== module without {module_id} (tag={tag}, -p {go_procs}{phase_note}) ===\n"]
    build_cmd = ["go", "build", "-p", str(go_procs), "-ldflags=-w", "-tags", tag, "./..."]
    test_cmd = [
        "go",
        "test",
        "-p",
        str(go_procs),
        "-ldflags=-w",
        "-tags",
        tag,
        "-count=1",
        "-timeout=4m",
        "./internal/modules/all/...",
    ]
    shm_tmpdir = _shm_test_tmpdir() if phase != PHASE_BUILD else None
    test_env = dict(os.environ, TMPDIR=shm_tmpdir) if shm_tmpdir else None

    def _run_cmd(cmd: list[str], env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        kwargs: dict[str, object] = {
            "cwd": str(server_dir),
            "stdout": subprocess.PIPE,
            "stderr": subprocess.STDOUT,
            "text": True,
        }
        if env is not None:
            kwargs["env"] = env
        return subprocess.run(cmd, **kwargs)

    rc = 0
    try:
        if phase == PHASE_BUILD:
            steps = ((build_cmd, None),)
        elif phase == PHASE_TEST:
            steps = ((test_cmd, test_env),)
        else:
            steps = ((build_cmd, None), (test_cmd, test_env))

        if overlap_build_and_test and len(steps) == 2:
            # Overlap the module-omission binary link (`go build ./...`) with the `./internal/modules/all/...`
            # test compile+execution: Go coordinates shared GOCACHE writes safely via atomic temp-file renames,
            # and overlapping the two hides the ~30-90s build behind the test run.
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as subpool:
                build_fut = subpool.submit(_run_cmd, build_cmd)
                test_fut = subpool.submit(_run_cmd, test_cmd, test_env)
                for cmd, proc in ((build_cmd, build_fut.result()), (test_cmd, test_fut.result())):
                    if proc.stdout:
                        chunks.append(proc.stdout)
                    if proc.returncode != 0:
                        if rc == 0:
                            rc = proc.returncode
                        chunks.append(f"FAILED ({module_id}): {' '.join(cmd)} exited {proc.returncode}\n")
        else:
            for cmd, env in steps:
                proc = _run_cmd(cmd, env)
                if proc.stdout:
                    chunks.append(proc.stdout)
                if proc.returncode != 0:
                    rc = proc.returncode
                    chunks.append(f"FAILED ({module_id}): {' '.join(cmd)} exited {rc}\n")
                    break
    finally:
        if shm_tmpdir:
            shutil.rmtree(shm_tmpdir, ignore_errors=True)
    elapsed = time.monotonic() - started
    return module_id, rc, elapsed, "".join(chunks)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--shard", default=None, help="Optional 1-based shard spec <index>/<total>")
    parser.add_argument(
        "--phase",
        default=None,
        choices=VALID_PHASES,
        help="Run 'build' (`go build ./...`), 'test' (`go test ./internal/modules/all/...`), or 'both' (default)",
    )
    parser.add_argument(
        "--skip-archguard",
        action="store_true",
        help="Skip running untagged ./internal/archguard after module checks",
    )
    parser.add_argument(
        "--archguard-only",
        action="store_true",
        help="Run only untagged ./internal/archguard without module builds",
    )
    args = parser.parse_args(argv)

    server_dir = Path("server").resolve()
    raw_go_procs = os.environ.get("CI_SERVER_MODULE_GO_PROCS")
    try:
        jobs = parse_positive_int(os.environ.get("CI_SERVER_MODULE_JOBS"), "CI_SERVER_MODULE_JOBS", DEFAULT_JOBS)
        go_procs_override = (
            parse_positive_int(raw_go_procs, "CI_SERVER_MODULE_GO_PROCS", DEFAULT_GO_PROCS)
            if raw_go_procs is not None and str(raw_go_procs).strip()
            else None
        )
        shard_spec = args.shard if args.shard is not None else os.environ.get("CI_SERVER_MODULE_SHARD")
        shard = parse_shard(shard_spec)
        phase = args.phase if args.phase is not None else (os.environ.get("CI_SERVER_MODULE_PHASE") or PHASE_BOTH).strip()
        if phase not in VALID_PHASES:
            raise ValueError(f"CI_SERVER_MODULE_PHASE must be one of {', '.join(VALID_PHASES)}; got {phase!r}")
    except ValueError as error:
        print(f"server-module-builds: {error}", file=sys.stderr)
        return 2

    started = time.monotonic()
    if args.archguard_only:
        arch_started = time.monotonic()
        print("=== untagged ./internal/archguard ===", flush=True)
        arch = subprocess.run(
            ["go", "test", "-count=1", "-timeout=4m", "./internal/archguard"],
            cwd=str(server_dir),
        )
        if arch.returncode != 0:
            print(f"server-module-builds: ./internal/archguard failed (exit {arch.returncode})", file=sys.stderr)
            return arch.returncode
        print(f"server-module-builds: archguard passed ({time.monotonic() - arch_started:.1f}s)", flush=True)
        return 0

    all_modules = discover_modules(server_dir)
    if not all_modules:
        print("server-module-builds: no server/internal/modules/*/module.json found", file=sys.stderr)
        return 1

    modules = select_shard(all_modules, shard)
    run_archguard = (not args.skip_archguard) and (shard is None or shard[0] == 1)

    if modules:
        workers = min(jobs, len(modules))
        overlap_build_and_test = workers == 1 and phase == PHASE_BOTH
        if go_procs_override is not None:
            go_procs = go_procs_override
        elif workers == 1:
            if phase != PHASE_BOTH:
                go_procs = DEFAULT_PHASE_GO_PROCS
            else:
                go_procs = DEFAULT_SINGLE_MODULE_OVERLAP_GO_PROCS if overlap_build_and_test else DEFAULT_SINGLE_MODULE_GO_PROCS
        else:
            go_procs = DEFAULT_GO_PROCS
        shard_note = f" [shard {shard[0]}/{shard[1]}]" if shard is not None else ""
        phase_note = f" [phase {phase}]" if phase != PHASE_BOTH else ""
        print(
            f"server-module-builds: checking {len(modules)}/{len(all_modules)} modules{shard_note}{phase_note} "
            f"with {workers} workers (-p {go_procs} each)",
            flush=True,
        )

        results: dict[str, tuple[int, float, str]] = {}
        with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as pool:
            future_to_module = {
                pool.submit(
                    run_module_check,
                    server_dir,
                    module_id,
                    go_procs,
                    overlap_build_and_test=overlap_build_and_test,
                    phase=phase,
                ): module_id
                for module_id in modules
            }
            for future in concurrent.futures.as_completed(future_to_module):
                module_id, rc, elapsed, output = future.result()
                results[module_id] = (rc, elapsed, output)

        failures: list[str] = []
        for module_id in modules:
            rc, elapsed, output = results[module_id]
            sys.stdout.write(output)
            verdict = "PASS" if rc == 0 else f"FAIL (exit {rc})"
            print(f"--- {verdict} module without {module_id} ({elapsed:.1f}s) ---", flush=True)
            if rc != 0:
                failures.append(module_id)

        if failures:
            print(
                f"server-module-builds: {len(failures)} module build(s) failed: {' '.join(failures)}",
                file=sys.stderr,
            )
            return 1

    if run_archguard:
        arch_started = time.monotonic()
        print("=== untagged ./internal/archguard ===", flush=True)
        arch = subprocess.run(
            ["go", "test", "-count=1", "-timeout=4m", "./internal/archguard"],
            cwd=str(server_dir),
        )
        if arch.returncode != 0:
            print(f"server-module-builds: ./internal/archguard failed (exit {arch.returncode})", file=sys.stderr)
            return arch.returncode
        print(
            f"server-module-builds: all {len(modules)} module-omission checks + archguard passed "
            f"(archguard {time.monotonic() - arch_started:.1f}s, total {time.monotonic() - started:.1f}s)",
            flush=True,
        )
    else:
        print(
            f"server-module-builds: all {len(modules)} module-omission checks passed "
            f"(total {time.monotonic() - started:.1f}s)",
            flush=True,
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
