#!/bin/bash
# The port's fidelity check: every file port.json lists is the Persona file at the commit it names, byte for byte,
# once its imports are given their port.json paths; every Go file of the module is either such a file or listed as
# new; every file of the source directories at that commit is either ported or listed as dropped. Run from anywhere:
#   extensions/office/tools/portcheck/check.sh [persona checkout]
# The checkout needs the commit (any branch is fine: files are read with git show). Without one,
# github.com/nwverse/persona is fetched at that commit into a temporary directory.
set -euo pipefail
cd "$(dirname "$0")/../.."
src="${1:-}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
rev=$(python3 -I -c 'import json; print(json.load(open("port.json"))["source"])')
if [ -z "$src" ]; then
  src="$tmp/persona"
  git init -q "$src"
  git -C "$src" fetch -q --depth=1 https://github.com/nwverse/persona.git "$rev"
fi
git -C "$src" cat-file -e "$rev^{commit}" 2>/dev/null || { echo "portcheck: failed; $src does not have commit $rev" >&2; exit 1; }
python3 -I - "$src" "$rev" <<'PY'
import difflib, json, os, posixpath, subprocess, sys

checkout, rev = sys.argv[1], sys.argv[2]
port = json.load(open("port.json", encoding="utf-8"))
problems = []

def show(path):
    r = subprocess.run(["git", "-C", checkout, "show", f"{rev}:{path}"], capture_output=True)
    return r.stdout if r.returncode == 0 else None

def rewrite(data):
    for old, new in port.get("imports", {}).items():
        data = data.replace(f'"{old}"'.encode(), f'"{new}"'.encode())
    return data

ported = set()
for m in port["files"]:
    ported.add(m["dst"])
    want = show(m["src"])
    if want is None:
        problems.append(f'{m["src"]}: not in {rev}')
        continue
    if m["src"].endswith(".go"):
        want = rewrite(want)
    try:
        got = open(m["dst"], "rb").read()
    except OSError as e:
        problems.append(f'{m["dst"]}: {e.strerror}')
        continue
    if got != want:
        diff = difflib.unified_diff(want.decode(errors="replace").splitlines(), got.decode(errors="replace").splitlines(),
                                    m["src"] + " (rewritten)", m["dst"], lineterm="", n=1)
        problems.append(f'{m["dst"]}: differs from {m["src"]}\n' + "\n".join(diff))

# Every Go file of the module (but this tool and test data) is ported or new.
new = {n["dst"] for n in port.get("new", [])}
for top, dirs, files in os.walk("."):
    dirs[:] = sorted(d for d in dirs if d not in ("testdata", "dist") and not (top == "." and d == "tools"))
    for f in sorted(files):
        p = os.path.relpath(os.path.join(top, f))
        if f.endswith(".go") and p not in ported and p not in new:
            problems.append(f"{p}: neither ported nor listed as new in port.json")
for p in sorted(new):
    if not os.path.isfile(p):
        problems.append(f"{p}: listed as new but missing")
    if p in ported:
        problems.append(f"{p}: listed as both ported and new")

# Every file of the source directories is ported or dropped: a file the hub adds there is noticed.
sources = {m["src"] for m in port["files"]} | {d["src"] for d in port.get("dropped", [])}
for d in sorted({posixpath.dirname(s) for s in sources}):
    r = subprocess.run(["git", "-C", checkout, "ls-tree", "--name-only", f"{rev}:{d}"], capture_output=True, text=True)
    for name in r.stdout.split():
        s = posixpath.join(d, name)
        if s not in sources and subprocess.run(["git", "-C", checkout, "cat-file", "-t", f"{rev}:{s}"],
                                               capture_output=True, text=True).stdout.strip() == "blob":
            problems.append(f"{s}: in the source directory but neither ported nor dropped in port.json")

for p in problems:
    print(p)
if problems:
    print(f"portcheck: failed; {len(problems)} problem(s) against nwverse/persona {rev[:12]}")
    sys.exit(1)
print(f"portcheck: ok; {len(port['files'])} files are nwverse/persona {rev[:12]}'s with {len(port.get('imports', {}))} import(s) rewritten, {len(new)} new, {len(port.get('dropped', []))} dropped")
PY
