#!/usr/bin/env python3
"""Choose the web build's privacy scope without rescanning unrelated history.

With no explicit scope this preserves privacy_check.py's full tracked-tree scan. A range from
PRIVACY_CHECK_RANGE, PRIVACY_GATE_RANGE or CI_BASE_SHA limits committed-content scanning to that
range. PRIVACY_GATE=pass selects origin/main..HEAD (or another known main ref) when it resolves;
if no range can be established, the conservative full scan remains in force.

A ranged run also scans the index and the unstaged worktree separately, so local edits cannot
slip past a clean committed range. Arguments after this script's name are forwarded verbatim to
privacy_check.py and bypass the environment policy.
"""
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]
SCANNER = ROOT / "scripts" / "privacy_check.py"
MAIN_REFS = ("origin/main", "origin/master", "origin/HEAD", "main", "master")


def run_scanner(args):
    return subprocess.call([sys.executable, str(SCANNER), *args], cwd=str(ROOT))


def ref_exists(ref):
    result = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "--verify", "-q",
                             ref + "^{commit}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return result.returncode == 0


def selected_range():
    for name in ("PRIVACY_CHECK_RANGE", "PRIVACY_GATE_RANGE"):
        value = os.environ.get(name, "").strip()
        if value:
            return value
    base = os.environ.get("CI_BASE_SHA", "").strip()
    if base:
        return base + "..HEAD"
    if os.environ.get("PRIVACY_GATE", "").strip().lower() == "pass":
        for ref in MAIN_REFS:
            if ref_exists(ref):
                return ref + "..HEAD"
    return None


def main():
    if len(sys.argv) > 1:
        return run_scanner(sys.argv[1:])
    span = selected_range()
    if not span:
        staged = run_scanner(["--staged"])
        return staged or run_scanner(["--unstaged"])
    print("web prebuild privacy: scanning the selected range plus staged and unstaged edits")
    for args in (["--range", span], ["--staged"], ["--unstaged"]):
        code = run_scanner(args)
        if code:
            return code
    return 0


if __name__ == "__main__":
    sys.exit(main())
