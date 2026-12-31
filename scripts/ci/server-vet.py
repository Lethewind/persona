#!/usr/bin/env python3
"""Run `go vet -ldflags=` over the server module's packages, optionally partitioned into balanced shards.

When `--shard <index>/<total>` (1-based) is given, all packages returned by `go list -json ./...` (for the active
`GOOS`/`GOARCH` environment) are deterministically assigned to `<total>` disjoint buckets using Longest Processing Time
First (LPT) bin packing weighted by source+test `.go` file count, so giant packages (`internal/assistant`,
`internal/node`, `internal/extmgr`, `internal/hub`) land on separate runners while their union covers 100% of `./...`.
"""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import time


ROOT = Path(__file__).resolve().parents[2]


def parse_shard(raw: str | None) -> tuple[int, int] | None:
    if raw is None or not str(raw).strip():
        return None
    text = str(raw).strip()
    parts = text.split("/")
    if len(parts) != 2 or not parts[0].isdigit() or not parts[1].isdigit():
        raise ValueError(f"--shard must be <index>/<total> (1-based); got {raw!r}")
    index, total = int(parts[0]), int(parts[1])
    if total < 1 or index < 1 or index > total:
        raise ValueError(f"--shard out of range: {raw!r}")
    return index, total


def parse_go_list_json(stream: str) -> list[tuple[str, int]]:
    """Parse `go list -json ./...` output into `(import_path, weight)` pairs."""
    decoder = json.JSONDecoder()
    pos = 0
    length = len(stream)
    packages: list[tuple[str, int]] = []
    while pos < length:
        while pos < length and stream[pos].isspace():
            pos += 1
        if pos >= length:
            break
        obj, pos = decoder.raw_decode(stream, pos)
        import_path = obj.get("ImportPath")
        if not import_path:
            continue
        src_files = len(obj.get("GoFiles") or ()) + len(obj.get("CgoFiles") or ())
        test_files = len(obj.get("TestGoFiles") or ()) + len(obj.get("XTestGoFiles") or ())
        # Test files trigger uncached test-variant compilation on top of the build-only cache, so weight them 2x.
        weight = src_files + 2 * test_files
        packages.append((import_path, max(1, weight)))
    return packages


def partition_packages(packages: list[tuple[str, int]], total: int) -> list[list[str]]:
    """Deterministically partition `(import_path, weight)` pairs into `total` balanced, disjoint buckets via LPT."""
    if total < 1:
        raise ValueError(f"total must be >= 1; got {total!r}")
    buckets: list[list[str]] = [[] for _ in range(total)]
    loads = [0] * total
    for import_path, weight in sorted(packages, key=lambda item: (-item[1], item[0])):
        target = min(range(total), key=lambda idx: (loads[idx], idx))
        buckets[target].append(import_path)
        loads[target] += weight
    for bucket in buckets:
        bucket.sort()
    return buckets


def list_server_packages(server_dir: Path, env: dict[str, str]) -> list[tuple[str, int]]:
    proc = subprocess.run(
        ["go", "list", "-json", "./..."],
        cwd=server_dir,
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode != 0:
        sys.stderr.write(proc.stderr or proc.stdout)
        raise SystemExit(proc.returncode)
    return parse_go_list_json(proc.stdout)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--shard", default=os.environ.get("CI_SERVER_VET_SHARD", ""),
                        help="optional 1-based shard selector <index>/<total>")
    parser.add_argument("--server-dir", default=str(ROOT / "server"),
                        help="path to the Go server module directory")
    parser.add_argument("--goos", default="", help="optional GOOS override (e.g. windows)")
    parser.add_argument("--goarch", default="", help="optional GOARCH override (e.g. amd64)")
    parser.add_argument("--list-only", action="store_true",
                        help="print the selected packages (one per line) without running go vet")
    args = parser.parse_args(argv)

    shard = parse_shard(args.shard)
    server_dir = Path(args.server_dir)
    env = dict(os.environ)
    if args.goos:
        env["GOOS"] = args.goos
    if args.goarch:
        env["GOARCH"] = args.goarch

    if shard is None and not args.list_only:
        targets = ["./..."]
    else:
        packages = list_server_packages(server_dir, env)
        if shard is None:
            targets = sorted(pkg for pkg, _ in packages)
        else:
            index, total = shard
            buckets = partition_packages(packages, total)
            targets = buckets[index - 1]
            total_weight = sum(w for _, w in packages)
            weight_map = dict(packages)
            shard_weight = sum(weight_map[p] for p in targets)
            target_label = f"{env.get('GOOS', 'host')}/{env.get('GOARCH', 'host')}"
            if not args.list_only:
                print(
                    f"server-vet: shard {index}/{total} ({target_label}): "
                    f"{len(targets)}/{len(packages)} packages, weight {shard_weight}/{total_weight}",
                    flush=True,
                )

    if args.list_only:
        for pkg in targets:
            print(pkg)
        return 0
    if not targets:
        print("server-vet: no packages in this shard", flush=True)
        return 0

    started = time.monotonic()
    proc = subprocess.run(["go", "vet", "-ldflags=", *targets], cwd=server_dir, env=env, check=False)
    elapsed = time.monotonic() - started
    if proc.returncode == 0:
        print(f"server-vet: passed ({len(targets)} target(s), {elapsed:.1f}s)", flush=True)
    return proc.returncode


if __name__ == "__main__":
    raise SystemExit(main())
