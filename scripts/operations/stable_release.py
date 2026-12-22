#!/usr/bin/env python3
"""Advance a stable GitHub Release only after its immutable manifest and newest-stable status verify."""
import argparse
import hashlib
import json
from pathlib import Path

from tag_release import advance_latest


def promote_stable(repository, tag, manifest_path, plan_path, gh="gh"):
    plan = json.loads(plan_path.read_text())
    digests = {item["name"]: item["sha256"] for item in plan["artifacts"]}
    if not plan["pr"] or digests.get("latest.json") != hashlib.sha256(manifest_path.read_bytes()).hexdigest():
        raise ValueError("stable manifest differs from the verified publication plan")
    return advance_latest(repository, tag, manifest_path, plan, gh)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--manifest", required=True)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--gh", default="gh")
    args = parser.parse_args()
    if not promote_stable(args.repository, args.tag, Path(args.manifest), args.plan, args.gh):
        raise SystemExit("cannot advance Docker latest for an older stable release")


if __name__ == "__main__":
    main()
