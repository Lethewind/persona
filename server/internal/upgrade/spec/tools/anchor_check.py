#!/usr/bin/env python3
"""Verify the UnifiedCutover source anchors still exist in the checked-out tree.

The TLA+ spec models facts decided by named Go declarations. Line numbers move
as main advances, so the durable anchor is the (file, symbol) pair in
anchors.tsv; this checker confirms every symbol pattern is still present. It is
a drift gate: a rename/removal that the model must follow fails here. The
README records the exact origin/main revision the model was fused against.

Usage: anchor_check.py [--server-dir DIR] [--json OUT]
Exit 0 when every anchor resolves, 1 otherwise.
"""
from __future__ import annotations

import argparse
import csv
import json
import re
import sys
from pathlib import Path


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--server-dir", type=Path, default=None)
    ap.add_argument("--json", type=Path, default=None)
    args = ap.parse_args()

    tools_dir = Path(__file__).resolve().parent
    server_dir = args.server_dir or tools_dir.parents[3]  # .../server
    manifest = tools_dir / "anchors.tsv"
    rows = list(csv.DictReader(manifest.read_text(encoding="utf-8").splitlines(),
                               delimiter="\t"))

    results = []
    failed = 0
    for row in rows:
        rel = row["file"]
        pattern = row["symbol"]
        path = server_dir / rel
        entry = {"area": row["area"], "file": rel, "symbol": pattern,
                 "meaning": row["meaning"]}
        if not path.is_file():
            entry["ok"] = False
            entry["reason"] = "file missing"
            failed += 1
        else:
            text = path.read_text(encoding="utf-8", errors="replace")
            try:
                m = re.search(pattern, text)
            except re.error as exc:
                entry["ok"] = False
                entry["reason"] = f"bad regex: {exc}"
                failed += 1
            else:
                entry["ok"] = bool(m)
                entry["line"] = text[:m.start()].count("\n") + 1 if m else None
                if not m:
                    entry["reason"] = "symbol not found"
                    failed += 1
        results.append(entry)
        flag = "OK  " if entry["ok"] else "MISS"
        line = entry.get("line", "?")
        print(f"  [{flag}] {row['area']:16s} {rel}:{line}  {row['meaning']}")

    if args.json:
        args.json.write_text(json.dumps(
            {"server_dir": str(server_dir), "anchors": len(rows),
             "failed": failed, "results": results}, indent=2), encoding="utf-8")

    print(f"anchor check: {len(rows) - failed}/{len(rows)} resolve")
    if failed:
        print("FAIL: source anchors drifted; update UnifiedCutover.tla and anchors.tsv",
              file=sys.stderr)
        return 1
    print("PASS: every modeled fact still has its production anchor")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
